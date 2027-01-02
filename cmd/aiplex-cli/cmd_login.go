package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/userfederation"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

var (
	loginBrowserOpener     = openBrowser
	loginHTTPClientFactory = authHTTPClient
	loginCallbackTimeout   = 5 * time.Minute
)

func loginCmd() *cobra.Command {
	var (
		contextName string
		providerID  string
		useDevice   bool
		tokenStdin  bool
	)

	cmd := &cobra.Command{
		Use:   "login",
		Short: "Authenticate with your AIPlex instance",
		Long: `Login using your organization's configured OAuth/OIDC provider (PKCE S256)
discovered from /.well-known/aiplex-auth, or fall back to OAuth 2.0 Device
Authorization Grant (RFC 8628).

This opens a browser for you to approve the CLI, then stores credentials
in ~/.aiplex/credentials.json. No browser? Use --device or pipe a raw bearer token to --token-stdin.

Examples:
  aiplex login                      # login to current context
  aiplex login --context prod       # login to specific context
  aiplex login --provider okta      # select a specific discovered provider
  aiplex login --device             # force device authorization grant
  aiplex login --token-stdin < /run/secrets/aiplex-token`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := cliconfig.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			// Resolve which context to use
			ctxName := firstNonEmpty(contextName, os.Getenv("AIPLEX_CONTEXT"), cfg.CurrentContext)
			if ctxName == "" {
				return fmt.Errorf("no context set — run: aiplex config set-context <name> --url <url>")
			}
			cliCtx, ok := cfg.Contexts[ctxName]
			if !ok {
				return fmt.Errorf("context %q not found", ctxName)
			}

			if tokenStdin {
				if cmd.Flags().Changed("token") || useDevice || providerID != "" {
					return usageError("--token-stdin cannot be combined with --token, --device or --provider")
				}
				return loginFromPipe(cmd.InOrStdin(), ctxName)
			}
			// If --token was passed globally, just store it
			if token != "" {
				return storeToken(ctxName, token, "", 0, nil)
			}
			if useDevice && providerID != "" {
				return usageError("--provider cannot be combined with --device")
			}

			choose := func(disc identityplex.LoginDiscovery) (*identityplex.LoginProviderMethod, error) {
				return selectInteractiveLoginProvider(disc, providerID)
			}
			return signIn(cmd, ctxName, cliCtx.URL, signInOptions{device: useDevice, provider: providerID, choose: choose})
		},
	}

	cmd.Flags().StringVar(&contextName, "context", "", "Context to login to (default: current)")
	cmd.Flags().StringVar(&providerID, "provider", "", "Identity provider ID from /.well-known/aiplex-auth")
	cmd.Flags().BoolVar(&tokenStdin, "token-stdin", false, "Store a single raw token from a pipe or redirected file (up to 64 KiB)")
	cmd.Flags().BoolVar(&useDevice, "device", false, "Use OAuth 2.0 Device Authorization Grant instead of PKCE discovery")
	return cmd
}

// signInOptions says how a person signs in. choose picks one of the published
// providers, or none (nil) for the device flow.
type signInOptions struct {
	device   bool
	provider string // named by the person; "" when choose decides
	choose   func(identityplex.LoginDiscovery) (*identityplex.LoginProviderMethod, error)
}

// signIn signs the person in to the API at baseURL and stores the session
// under the context ctxName.
func signIn(cmd *cobra.Command, ctxName, baseURL string, o signInOptions) error {
	reqCtx := cmd.Context()
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Logging in to %s (%s)...\n\n", ctxName, baseURL)

	if !o.device {
		disc, discErr := discoverLoginMethods(reqCtx, loginHTTPClientFactory(10*time.Second), baseURL)
		if discErr == nil {
			selected, selErr := o.choose(disc)
			if selErr != nil {
				return selErr
			}
			if selected != nil {
				return loginWithPKCE(reqCtx, cmd, ctxName, *selected)
			}
		} else if o.provider != "" {
			return fmt.Errorf("cannot discover login provider %q at %s: %w", o.provider, baseURL, discErr)
		} else if !errors.Is(discErr, errNoLoginDiscovery) {
			return newCLIError(exitUnreachable, fmt.Sprintf("cannot find out how to sign in at %s: %v", baseURL, discErr),
				"Check the address and your network, then try again. If it goes on, tell whoever runs the deployment.")
		}
	}

	// Fallback: Request device code from Hydra
	deviceResp, err := requestDeviceCode(baseURL)
	if err != nil {
		if _, writeErr := fmt.Fprintf(out, "Device sign-in is unavailable. To sign in manually, open %s/auth/login in your browser.\n"+
			"Pipe the access token to aiplex login --context %s --token-stdin.\n", baseURL, shellQuoteArg(ctxName)); writeErr != nil {
			return fmt.Errorf("write sign-in instructions: %w", writeErr)
		}
		return newCLIError(exitAuth, "device sign-in unavailable; credentials were not updated")
	}

	// Show user the code
	fmt.Fprintln(out, "To authorize this CLI, visit:")
	fmt.Fprintf(out, "  %s\n\n", deviceResp.VerificationURIComplete)
	fmt.Fprintf(out, "  Or go to: %s\n", deviceResp.VerificationURI)
	fmt.Fprintf(out, "  Enter code: %s\n", deviceResp.UserCode)
	fmt.Fprintln(out)

	// Auto-open browser
	if err := loginBrowserOpener(deviceResp.VerificationURIComplete); err == nil {
		fmt.Fprintln(out, "  Browser opened automatically.")
	} else {
		fmt.Fprintln(out, "  Open the URL above in your browser.")
	}

	fmt.Fprintln(out)
	fmt.Fprintln(out, "Waiting for authorization...")

	// Poll for token
	tokenResp, err := pollForToken(baseURL, deviceResp.DeviceCode, deviceResp.Interval)
	if err != nil {
		return fmt.Errorf("authorization failed: %w", err)
	}

	// Store credentials
	if err := storeToken(ctxName, tokenResp.AccessToken, tokenResp.RefreshToken, tokenResp.ExpiresIn, gatewayRenewal(baseURL)); err != nil {
		return err
	}

	fmt.Fprintln(out)
	fmt.Fprintf(out, "Logged in to %s.\n", ctxName)
	return nil
}

// Keep credentials out of argv, shell history, and error strings. Reject
// extra lines so the output of a failed credential helper cannot be saved.
func loginFromPipe(in io.Reader, ctxName string) error {
	if f, ok := in.(*os.File); ok && f == os.Stdin && stdinIsTerminal() {
		return usageError("--token-stdin requires a pipe or redirected file")
	}
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(in, limit+3))
	if err != nil {
		return usageError("could not read token from standard input")
	}
	raw := strings.TrimSuffix(string(data), "\n")
	if len(raw) < len(data) {
		raw = strings.TrimSuffix(raw, "\r")
	}
	if len(raw) == 0 || len(raw) > limit || strings.IndexFunc(raw, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return usageError("expected one non-empty token of at most 64 KiB without whitespace")
	}
	return storeToken(ctxName, raw, "", 0, nil)
}

// errDiscoveryBusy is an answer of 429 or 503 with the wait that the deployment
// asks for.
type errDiscoveryBusy struct {
	status int
	wait   time.Duration
}

func (e errDiscoveryBusy) Error() string {
	return fmt.Sprintf("the deployment is busy (HTTP %d)", e.status)
}

// discoverLoginMethods reads how to sign in. A deployment counts the requests
// of people who have not signed in by their address, which an office shares:
// when a whole team joins at once, this waits for its turn.
func discoverLoginMethods(ctx context.Context, client *http.Client, baseURL string) (identityplex.LoginDiscovery, error) {
	for turn := 1; ; turn++ {
		disc, err := fetchLoginMethods(ctx, client, baseURL)
		var busy errDiscoveryBusy
		if !errors.As(err, &busy) || turn == discoveryTurns {
			return disc, err
		}
		// Everybody who waits is told the same time: spread them out after it.
		wait := busy.wait + mathrand.N(busy.wait+time.Second)
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
			return disc, err
		}
		fmt.Fprintf(os.Stderr, "The deployment is busy. Trying again in %s.\n", wait.Round(time.Second))
		select {
		case <-ctx.Done():
			return disc, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// discoveryTurns is how often discoverLoginMethods asks a busy deployment.
const discoveryTurns = 10

func fetchLoginMethods(ctx context.Context, client *http.Client, baseURL string) (identityplex.LoginDiscovery, error) {
	u := strings.TrimRight(baseURL, "/") + "/.well-known/aiplex-auth"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return identityplex.LoginDiscovery{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return identityplex.LoginDiscovery{}, err
	}
	defer resp.Body.Close()
	if rerr := aiplex.RefusedRedirect(req.URL, resp); rerr != nil {
		return identityplex.LoginDiscovery{}, rerr
	}
	switch resp.StatusCode {
	case http.StatusNotFound:
		return identityplex.LoginDiscovery{}, errNoLoginDiscovery
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		retryAfter := resp.Header.Get("Retry-After")
		if resp.StatusCode == http.StatusServiceUnavailable && retryAfter == "" {
			break // it is down, and not only busy
		}
		seconds, err := strconv.Atoi(retryAfter)
		if err != nil || seconds < 1 || seconds > 60 {
			seconds = 5
		}
		return identityplex.LoginDiscovery{}, errDiscoveryBusy{resp.StatusCode, time.Duration(seconds) * time.Second}
	}
	if resp.StatusCode != http.StatusOK {
		return identityplex.LoginDiscovery{}, fmt.Errorf("discovery returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return identityplex.LoginDiscovery{}, fmt.Errorf("discovery response unreadable or too large")
	}
	var disc identityplex.LoginDiscovery
	if err := json.Unmarshal(raw, &disc); err != nil {
		return identityplex.LoginDiscovery{}, fmt.Errorf("invalid discovery JSON: %w", err)
	}
	return disc, nil
}

func isInteractiveLoginProvider(p identityplex.LoginProviderMethod) bool {
	if p.AuthorizationEndpoint == "" || p.TokenEndpoint == "" || p.ClientID == "" {
		return false
	}
	return p.TokenUse != "delegated_oauth"
}

func selectInteractiveLoginProvider(disc identityplex.LoginDiscovery, providerID string) (*identityplex.LoginProviderMethod, error) {
	if providerID != "" {
		for i := range disc.Providers {
			p := disc.Providers[i]
			if p.ProviderID != providerID {
				continue
			}
			if !isInteractiveLoginProvider(p) {
				return nil, fmt.Errorf("provider %q is not an interactive AIPlex sign-in provider", providerID)
			}
			return &p, nil
		}
		return nil, fmt.Errorf("login provider %q not found in discovery", providerID)
	}
	for i := range disc.Providers {
		if isInteractiveLoginProvider(disc.Providers[i]) {
			p := disc.Providers[i]
			return &p, nil
		}
	}
	return nil, nil
}

func validateLoginEndpointURL(raw, label string) (*url.URL, error) {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "*\\ \t\r\n") {
		return nil, fmt.Errorf("invalid %s URL", label)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("invalid %s URL", label)
	}
	host := u.Hostname()
	switch u.Scheme {
	case "https":
		return u, nil
	case "http":
		if host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost") {
			return u, nil
		}
		return nil, fmt.Errorf("%s requires https (http allowed only on loopback)", label)
	default:
		return nil, fmt.Errorf("%s requires https", label)
	}
}

func randomPKCE32() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func loginWithPKCE(ctx context.Context, cmd *cobra.Command, ctxName string, provider identityplex.LoginProviderMethod) error {
	authBase, err := validateLoginEndpointURL(provider.AuthorizationEndpoint, "authorization_endpoint")
	if err != nil {
		return err
	}
	if _, err := validateLoginEndpointURL(provider.TokenEndpoint, "token_endpoint"); err != nil {
		return err
	}
	verifier, err := randomPKCE32()
	if err != nil {
		return fmt.Errorf("generate PKCE verifier: %w", err)
	}
	state, err := randomPKCE32()
	if err != nil {
		return fmt.Errorf("generate OAuth state: %w", err)
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("listen on loopback callback: %w", err)
	}
	defer ln.Close()
	redirectURI := "http://" + ln.Addr().String() + "/callback"

	authURL := *authBase
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", provider.ClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	scopes := provider.Scopes
	if len(scopes) == 0 {
		scopes = []string{"openid", "email", "profile"}
	}
	q.Set("scope", strings.Join(scopes, " "))
	if provider.HostedDomain != "" {
		q.Set("hd", provider.HostedDomain)
	}
	if provider.Preset == userfederation.PresetGoogleWorkspace {
		// Google has no offline_access scope, and issues a refresh token again
		// only after a new consent.
		q.Set("access_type", "offline")
		q.Set("prompt", "consent")
	}
	authURL.RawQuery = q.Encode()

	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Using provider %s (%s)\n", provider.ProviderID, provider.Issuer)
	fmt.Fprintln(out, "To authorize this CLI, visit:")
	fmt.Fprintf(out, "  %s\n\n", authURL.String())
	if err := loginBrowserOpener(authURL.String()); err == nil {
		fmt.Fprintln(out, "  Browser opened automatically.")
	} else {
		fmt.Fprintln(out, "  Open the URL above in your browser.")
	}
	fmt.Fprintln(out, "\nWaiting for authorization...")

	cbCtx, cancel := context.WithTimeout(ctx, loginCallbackTimeout)
	defer cancel()
	code, _, err := waitForOAuthCallback(cbCtx, ln, "/callback", state)
	if err != nil {
		return err
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {provider.ClientID},
		"code_verifier": {verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("construct token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := loginHTTPClientFactory(15 * time.Second).Do(req)
	if err != nil {
		return fmt.Errorf("token exchange failed: %w", err)
	}
	defer resp.Body.Close()
	if rerr := aiplex.RefusedRedirect(req.URL, resp); rerr != nil {
		return rerr
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		return fmt.Errorf("token response unreadable or exceeded size limit")
	}

	var tr struct {
		AccessToken  string `json:"access_token"`
		IDToken      string `json:"id_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int    `json:"expires_in"`
		Error        string `json:"error"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&tr); err != nil || dec.Decode(new(any)) != io.EOF {
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("token endpoint returned HTTP %d", resp.StatusCode)
		}
		return fmt.Errorf("malformed token response")
	}
	if resp.StatusCode != http.StatusOK || tr.Error != "" {
		if tr.Error != "" {
			return fmt.Errorf("token exchange rejected: %s", sanitizeOAuthErrorParam(tr.Error))
		}
		return fmt.Errorf("token endpoint returned HTTP %d", resp.StatusCode)
	}
	if tr.TokenType != "" && !strings.EqualFold(tr.TokenType, "Bearer") {
		return fmt.Errorf("token endpoint did not return a Bearer token")
	}
	if tr.ExpiresIn < 0 || tr.ExpiresIn > 365*24*3600 {
		return fmt.Errorf("token response contained invalid expires_in")
	}

	chosen := tr.AccessToken
	if provider.TokenUse == "id_token" {
		chosen = tr.IDToken
	}
	if strings.TrimSpace(chosen) == "" || strings.ContainsAny(chosen, "\x00\r\n") {
		return errors.New("token response missing required token")
	}
	if exp, ok := jwtExpiry(chosen); ok {
		if !exp.After(time.Now()) {
			return errors.New("token response returned an already-expired JWT")
		}
	} else if tr.ExpiresIn <= 0 {
		return errors.New("token response missing valid expires_in")
	}

	renewal := &cliconfig.Renewal{TokenEndpoint: provider.TokenEndpoint, ClientID: provider.ClientID, TokenUse: provider.TokenUse, ProviderID: provider.ProviderID}
	if err := storeToken(ctxName, chosen, tr.RefreshToken, tr.ExpiresIn, renewal); err != nil {
		return err
	}
	fmt.Fprintln(out)
	if tr.RefreshToken == "" {
		fmt.Fprintf(out, "Note: this sign-in ends at %s and cannot be renewed, so you will have to sign in again then.\n", tokenExpiry(chosen, tr.ExpiresIn, time.Now()).Local().Format("15:04"))
		fmt.Fprintf(out, "An administrator can change that: let provider %s issue refresh tokens, and add the scope offline_access to its login scopes.\n", provider.ProviderID)
	}
	fmt.Fprintf(out, "Logged in to %s.\n", ctxName)
	return nil
}

// authHTTPClient is the client for the sign-in requests, which carry a device
// code or a refresh token. It does not follow redirects: a 307 or 308 would
// replay the request body at the redirect target. It is the SDK's client, so a
// Location that does not parse is dropped instead of being quoted in an error.
func authHTTPClient(timeout time.Duration) *http.Client {
	return aiplex.NewNoRedirectHTTPClient(timeout)
}

type deviceCodeResponse struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresIn    int    `json:"expires_in,omitempty"`
	TokenType    string `json:"token_type"`
	Error        string `json:"error,omitempty"`
}

func requestDeviceCode(baseURL string) (*deviceCodeResponse, error) {
	resp, err := authHTTPClient(10*time.Second).PostForm(baseURL+"/oauth2/device/auth", url.Values{
		"client_id": {"aiplex-cli"},
		"scope":     {"openid offline_access"},
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := aiplex.RefusedRedirect(resp.Request.URL, resp); err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("device auth returned %d", resp.StatusCode)
	}
	var dr deviceCodeResponse
	if err := json.NewDecoder(resp.Body).Decode(&dr); err != nil {
		return nil, err
	}
	return &dr, nil
}

func pollForToken(baseURL, deviceCode string, interval int) (*tokenResponse, error) {
	if interval < 1 {
		interval = 5
	}
	client := authHTTPClient(10 * time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("timed out waiting for authorization")
		case <-time.After(time.Duration(interval) * time.Second):
		}

		resp, err := client.PostForm(baseURL+"/oauth2/token", url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"client_id":   {"aiplex-cli"},
			"device_code": {deviceCode},
		})
		if err != nil {
			continue
		}
		// A redirect would replay the device code at its target: stop.
		if rerr := aiplex.RefusedRedirect(resp.Request.URL, resp); rerr != nil {
			resp.Body.Close()
			return nil, rerr
		}

		var tr tokenResponse
		json.NewDecoder(resp.Body).Decode(&tr)
		resp.Body.Close()

		switch tr.Error {
		case "authorization_pending":
			continue
		case "slow_down":
			interval += 1
			continue
		case "":
			if tr.AccessToken != "" {
				return &tr, nil
			}
			continue
		default:
			return nil, fmt.Errorf("%s", tr.Error)
		}
	}
}

func storeToken(contextName, accessToken, refreshTok string, expiresIn int, renewal *cliconfig.Renewal) error {
	entry := newTokenEntry(accessToken, refreshTok, expiresIn, renewal, time.Now())
	if err := updateCredentials(func(c *cliconfig.Credentials) { c.SetToken(contextName, entry) }); err != nil {
		return fmt.Errorf("save credentials: %w", err)
	}
	dir, _ := cliconfig.Dir()
	fmt.Printf("Credentials stored in %s/credentials.json\n", dir)
	return nil
}

// tokenExpiry is the expiry the CLI records for a token, which decides when
// it is refreshed: the token's own exp claim when it is a JWT (read without
// verifying it; the API decides), else expires_in from the token response,
// else 24 hours from now, the CLI's assumption when nothing states a lifetime.
func tokenExpiry(accessToken string, expiresIn int, now time.Time) time.Time {
	if exp, ok := jwtExpiry(accessToken); ok {
		return exp.UTC()
	}
	if expiresIn > 0 {
		return now.Add(time.Duration(expiresIn) * time.Second).UTC()
	}
	return now.Add(24 * time.Hour).UTC()
}

func logoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Remove stored credentials for the current context",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := cliconfig.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}
			if cfg.CurrentContext == "" {
				return newCLIError(exitUsage, "no context is selected, so there is no stored token to remove",
					"A token in AIPLEX_TOKEN is not stored by the CLI; unset it with: unset AIPLEX_TOKEN")
			}
			if err := updateCredentials(func(c *cliconfig.Credentials) { delete(c.Tokens, cfg.CurrentContext) }); err != nil {
				return fmt.Errorf("save credentials: %w", err)
			}
			fmt.Printf("Logged out of %s.\n", cfg.CurrentContext)
			return nil
		},
	}
}

// init registers logout alongside login — but it's unused in this file.
// We add it via the init import pattern if needed.
func init() {
	// logoutCmd is added in main.go via root.AddCommand
}
