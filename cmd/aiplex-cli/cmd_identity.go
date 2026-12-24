package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

var (
	identityBrowserOpener       = openBrowser
	identityDiscoveryHTTPClient = authHTTPClient
)

func identityCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "identity",
		Short: "Discover sign-in providers and manage delegated OAuth sessions",
		Long: `Inspect public AIPlex login discovery metadata and manage delegated user OAuth
profiles and sessions.

Examples:
  aiplex identity discover
  aiplex identity oauth-profiles list
  aiplex identity authorize google-ws
  aiplex identity status google-ws`,
		Example: "  aiplex identity discover\n  aiplex identity oauth-profiles list\n  aiplex identity authorize google-ws",
	}
	cmd.AddCommand(
		identityUserProvidersCmd(),
		identityDiscoverCmd(),
		identityOAuthProfilesCmd(),
		identityAuthorizeCmd(),
		identityStatusCmd(),
		identityRevokeCmd(),
		identityReconcileSessionsCmd(),
	)
	return cmd
}

func identityDiscoverCmd() *cobra.Command {
	var tenantID string
	cmd := &cobra.Command{
		Use:     "discover",
		Short:   "Show public login discovery methods for this AIPlex instance",
		Example: "  aiplex identity discover\n  aiplex identity discover --tenant acme -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path := "/.well-known/aiplex-auth"
			if tenantID != "" {
				path += "?tenant=" + url.QueryEscape(tenantID)
			}
			var disc identityplex.LoginDiscovery
			if err := identityRequest(cmd.Context(), http.MethodGet, path, nil, &disc, nil, false); err != nil {
				return fmt.Errorf("discover login methods: %w", err)
			}
			if spStructured(cmd, disc) {
				return nil
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Tenant:        %s\n", spDash(disc.Tenant))
			fmt.Fprintf(out, "Hydra enabled: %t\n", disc.HydraEnabled)
			if disc.DeviceEndpoint != "" {
				fmt.Fprintf(out, "Device URL:    %s\n", disc.DeviceEndpoint)
			}
			if len(disc.Providers) == 0 {
				fmt.Fprintln(out, "\nNo public sign-in providers configured.")
				return nil
			}
			fmt.Fprintln(out)
			rows := make([][]string, 0, len(disc.Providers))
			for _, p := range disc.Providers {
				rows = append(rows, []string{
					p.ProviderID,
					spDash(p.Preset),
					spDash(string(p.Shape)),
					spDash(p.TokenUse),
					spDash(p.ClientID),
					spDash(p.Issuer),
					spDash(p.HostedDomain),
				})
			}
			spTable(out, []string{"PROVIDER", "PRESET", "SHAPE", "TOKEN USE", "CLIENT ID", "ISSUER", "DOMAIN"}, rows)
			return nil
		},
	}
	cmd.Flags().StringVar(&tenantID, "tenant", "", "Optional tenant slug to query")
	return cmd
}

func identityOAuthProfilesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "oauth-profiles",
		Aliases: []string{"oauth-profile"},
		Short:   "Manage delegated OAuth client profiles",
		Example: "  aiplex identity oauth-profiles list\n  aiplex identity oauth-profiles get google-ws\n  aiplex identity oauth-profiles set google-ws --file profile.yaml",
	}
	cmd.AddCommand(
		identityOAuthProfilesListCmd(),
		identityOAuthProfilesGetCmd(),
		identityOAuthProfilesSetCmd(),
		identityOAuthProfilesDeleteCmd(),
	)
	return cmd
}

func identityOAuthProfilesListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List delegated OAuth profiles",
		Example: "  aiplex identity oauth-profiles list\n  aiplex identity oauth-profiles list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var recs []resources.Record
			if err := identityRequest(cmd.Context(), http.MethodGet, "/api/v1/identity/oauth-profiles", nil, &recs, nil, true); err != nil {
				return fmt.Errorf("list oauth profiles: %w", err)
			}
			if recs == nil {
				recs = []resources.Record{}
			}
			if spStructured(cmd, recs) {
				return nil
			}
			if len(recs) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No delegated OAuth profiles. Add one with: aiplex identity oauth-profiles set <id> --file <file>")
				return nil
			}
			rows := make([][]string, 0, len(recs))
			for _, rec := range recs {
				var prof identityplex.OAuthProfile
				_ = json.Unmarshal(rec.Spec, &prof)
				rows = append(rows, []string{
					rec.ID,
					spDash(prof.Preset),
					spDash(prof.Issuer),
					spDash(prof.ClientID),
					spDash(prof.ClientSecretRef),
					strconv.FormatUint(rec.Revision, 10),
				})
			}
			spTable(cmd.OutOrStdout(), []string{"ID", "PRESET", "ISSUER", "CLIENT ID", "SECRET REF", "REV"}, rows)
			return nil
		},
	}
}

func identityOAuthProfilesGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Show one delegated OAuth profile",
		Example: "  aiplex identity oauth-profiles get google-ws\n  aiplex identity oauth-profiles get google-ws -o yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if err := validateIdentityProfileArg(id); err != nil {
				return err
			}
			var rec resources.Record
			if err := identityRequest(cmd.Context(), http.MethodGet, "/api/v1/identity/oauth-profiles/"+url.PathEscape(id), nil, &rec, nil, true); err != nil {
				return fmt.Errorf("get oauth profile: %w", err)
			}
			if spStructured(cmd, rec) {
				return nil
			}
			var prof identityplex.OAuthProfile
			if err := json.Unmarshal(rec.Spec, &prof); err != nil {
				return fmt.Errorf("decode oauth profile %q: %w", id, err)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "OAuth profile %s (revision %d)\n", rec.ID, rec.Revision)
			if prof.DisplayName != "" {
				fmt.Fprintf(out, "  Display name:  %s\n", prof.DisplayName)
			}
			fmt.Fprintf(out, "  Preset:        %s\n", spDash(prof.Preset))
			fmt.Fprintf(out, "  Issuer:        %s\n", prof.Issuer)
			fmt.Fprintf(out, "  Auth URL:      %s\n", prof.AuthorizationEndpoint)
			fmt.Fprintf(out, "  Token URL:     %s\n", prof.TokenEndpoint)
			if prof.RevocationEndpoint != "" {
				fmt.Fprintf(out, "  Revoke URL:    %s\n", prof.RevocationEndpoint)
			}
			fmt.Fprintf(out, "  Client ID:     %s\n", prof.ClientID)
			if prof.ClientSecretRef != "" {
				fmt.Fprintf(out, "  Secret ref:    %s\n", prof.ClientSecretRef)
			}
			fmt.Fprintf(out, "  PKCE required: %t\n", prof.PKCERequired)
			if prof.HostedDomain != "" {
				fmt.Fprintf(out, "  Hosted domain: %s\n", prof.HostedDomain)
			}
			fmt.Fprintf(out, "  Scopes:        %s\n", spJoin(prof.Scopes))
			fmt.Fprintf(out, "  Redirect URIs: %s\n", spJoin(prof.RedirectURIs))
			return nil
		},
	}
}

func identityOAuthProfilesSetCmd() *cobra.Command {
	var (
		file    string
		ifMatch string
	)
	cmd := &cobra.Command{
		Use:   "set <id> --file <path>",
		Short: "Create or replace a delegated OAuth profile from a JSON or YAML file",
		Long: `Create or replace a delegated OAuth profile from a JSON or YAML file.
Secrets are configured only by reference (client_secret_ref), never by value.

Examples:
  aiplex identity oauth-profiles set google-ws --file profile.yaml
  aiplex identity oauth-profiles set google-ws --file profile.yaml --if-match 1`,
		Example: "  aiplex identity oauth-profiles set google-ws --file profile.yaml\n  aiplex identity oauth-profiles set google-ws --file profile.yaml --if-match 1",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if err := validateIdentityProfileArg(id); err != nil {
				return err
			}
			if strings.TrimSpace(file) == "" {
				return usageError("--file is required")
			}
			raw, err := spReadSpec(file, cmd.InOrStdin())
			if err != nil {
				return usageError(err.Error())
			}
			recFile, err := spSplitRecord(raw)
			if err != nil {
				return usageError("invalid oauth profile file: " + err.Error())
			}
			if recFile.record && recFile.id != "" && recFile.id != id {
				return usageError(fmt.Sprintf("record id %q does not match command id %q", recFile.id, id))
			}
			var prof identityplex.OAuthProfile
			if err := spStrictDecode(recFile.spec, &prof); err != nil {
				return usageError("invalid oauth profile specification: " + err.Error())
			}
			if prof.ID != "" && prof.ID != id {
				return usageError(fmt.Sprintf("profile id %q does not match command id %q", prof.ID, id))
			}
			prof.ID = id

			headers := map[string]string{}
			if strings.TrimSpace(ifMatch) != "" {
				pre, err := resources.ParseIfMatch([]string{strings.TrimSpace(ifMatch)})
				if err != nil {
					return usageError("invalid --if-match revision: " + err.Error())
				}
				headers["If-Match"] = strconv.FormatUint(pre.ExpectedRevision(), 10)
			} else if recFile.revision != nil && *recFile.revision > 0 {
				markRevisionPinned(cmd)
				headers["If-Match"] = strconv.FormatUint(*recFile.revision, 10)
			}

			var saved resources.Record
			if err := identityRequest(cmd.Context(), http.MethodPut, "/api/v1/identity/oauth-profiles/"+url.PathEscape(id), prof, &saved, headers, true); err != nil {
				return spExplain("save oauth profile", err)
			}
			if spStructured(cmd, saved) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Saved OAuth profile %s (revision %d)\n", saved.ID, saved.Revision)
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "JSON or YAML profile file, or - for stdin")
	cmd.Flags().StringVar(&ifMatch, "if-match", "", "Expected revision for optimistic concurrency")
	return cmd
}

func identityOAuthProfilesDeleteCmd() *cobra.Command {
	var ifMatch string
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete a delegated OAuth profile",
		Example: "  aiplex identity oauth-profiles delete google-ws --if-match 1",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if err := validateIdentityProfileArg(id); err != nil {
				return err
			}
			var expected uint64
			if strings.TrimSpace(ifMatch) != "" {
				pre, err := resources.ParseIfMatch([]string{strings.TrimSpace(ifMatch)})
				if err != nil || pre.ExpectedRevision() == 0 {
					return usageError("invalid --if-match revision: positive numeric revision required")
				}
				expected = pre.ExpectedRevision()
			} else {
				var cur resources.Record
				if err := identityRequest(cmd.Context(), http.MethodGet, "/api/v1/identity/oauth-profiles/"+url.PathEscape(id), nil, &cur, nil, true); err != nil {
					return fmt.Errorf("read oauth profile: %w", err)
				}
				expected = cur.Revision
			}
			headers := map[string]string{"If-Match": strconv.FormatUint(expected, 10)}
			if err := identityRequest(cmd.Context(), http.MethodDelete, "/api/v1/identity/oauth-profiles/"+url.PathEscape(id), nil, nil, headers, true); err != nil {
				return spExplain("delete oauth profile", err)
			}
			if spStructured(cmd, map[string]any{"id": id, "deleted": true}) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted OAuth profile %s\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&ifMatch, "if-match", "", "Expected revision (defaults to current)")
	return cmd
}

type oauthStartResp struct {
	AuthorizationURL string    `json:"authorization_url"`
	State            string    `json:"state"`
	ExpiresAt        time.Time `json:"expires_at"`
	RedirectURI      string    `json:"redirect_uri"`
}

func identityAuthorizeCmd() *cobra.Command {
	var (
		redirectURI string
		code        string
		state       string
		noBrowser   bool
		noListen    bool
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "authorize <profile-id>",
		Short: "Complete a delegated OAuth PKCE authorization for a profile",
		Long: `Starts a delegated OAuth PKCE S256 authorization flow for the named profile,
opens a browser (or prints the authorization URL), receives the loopback callback,
and exchanges the code server-side without ever printing tokens.

Examples:
  aiplex identity authorize google-ws
  aiplex identity authorize google-ws --redirect-uri http://127.0.0.1:9123/callback
  aiplex identity authorize google-ws --code <code> --state <state>`,
		Example: "  aiplex identity authorize google-ws\n  aiplex identity authorize google-ws --redirect-uri http://127.0.0.1:9123/callback",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if err := validateIdentityProfileArg(id); err != nil {
				return err
			}
			if timeout <= 0 {
				return usageError("--timeout must be positive")
			}
			if (code != "" && state == "") || (code == "" && state != "") {
				return usageError("--code and --state must be provided together")
			}
			if code != "" && state != "" {
				return completeIdentityCallback(cmd, id, code, state)
			}

			var ln net.Listener
			var listenPath string
			if redirectURI != "" && !noListen {
				if addr, p, ok := parseLoopbackListenerRedirect(redirectURI); ok {
					var err error
					ln, err = net.Listen("tcp", addr)
					if err != nil {
						return fmt.Errorf("listen on callback address %s: %w", addr, err)
					}
					defer ln.Close()
					listenPath = p
					redirectURI = replaceLoopbackPort(redirectURI, ln.Addr().String())
				}
			}

			reqBody := map[string]string{}
			if redirectURI != "" {
				reqBody["redirect_uri"] = redirectURI
			}
			var startResp oauthStartResp
			if err := identityRequest(cmd.Context(), http.MethodPost, "/api/v1/identity/oauth-profiles/"+url.PathEscape(id)+"/authorize", reqBody, &startResp, nil, true); err != nil {
				return fmt.Errorf("start oauth authorization: %w", err)
			}

			if ln == nil && !noListen && startResp.RedirectURI != "" {
				if addr, p, ok := parseLoopbackListenerRedirect(startResp.RedirectURI); ok && !strings.HasSuffix(addr, ":0") {
					var err error
					ln, err = net.Listen("tcp", addr)
					if err == nil {
						defer ln.Close()
						listenPath = p
					}
				}
			}

			promptOut := cmd.OutOrStdout()
			if machineOutput() {
				promptOut = cmd.ErrOrStderr()
			}
			if ln == nil {
				if !noBrowser {
					_ = identityBrowserOpener(startResp.AuthorizationURL)
				}
				if spStructured(cmd, startResp) {
					return nil
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Open this URL in your browser to authorize profile %s:\n  %s\n\n", id, startResp.AuthorizationURL)
				fmt.Fprintf(cmd.OutOrStdout(), "Then complete authorization with:\n  aiplex identity authorize %s --code <code> --state <state>\n", id)
				return nil
			}

			fmt.Fprintf(promptOut, "To authorize profile %s, visit:\n  %s\n\n", id, startResp.AuthorizationURL)
			if !noBrowser {
				if err := identityBrowserOpener(startResp.AuthorizationURL); err == nil {
					fmt.Fprintln(promptOut, "Browser opened automatically.")
				} else {
					fmt.Fprintln(promptOut, "Open the URL above in your browser.")
				}
			}
			fmt.Fprintln(promptOut, "Waiting for authorization callback...")

			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()
			cbCode, cbState, err := waitForOAuthCallback(ctx, ln, listenPath, startResp.State)
			if err != nil {
				return err
			}
			return completeIdentityCallback(cmd, id, cbCode, cbState)
		},
	}
	cmd.Flags().StringVar(&redirectURI, "redirect-uri", "", "Registered OAuth redirect URI")
	cmd.Flags().StringVar(&code, "code", "", "Authorization code for manual callback completion")
	cmd.Flags().StringVar(&state, "state", "", "Authorization state for manual callback completion")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "Do not attempt to open a browser automatically")
	cmd.Flags().BoolVar(&noListen, "no-listen", false, "Do not start a local loopback callback listener")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Timeout waiting for loopback callback")
	return cmd
}

func completeIdentityCallback(cmd *cobra.Command, profileID, code, state string) error {
	var status identityplex.OAuthSessionStatus
	err := identityRequest(cmd.Context(), http.MethodPost, "/api/v1/identity/oauth-profiles/"+url.PathEscape(profileID)+"/callback", map[string]string{
		"code":  code,
		"state": state,
	}, &status, nil, true)
	if err != nil {
		return fmt.Errorf("complete oauth authorization: %w", err)
	}
	if spStructured(cmd, status) {
		return nil
	}
	printOAuthSessionStatus(cmd.OutOrStdout(), status)
	return nil
}

func identityStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "status <profile-id>",
		Short:   "Show delegated OAuth session status for a profile",
		Example: "  aiplex identity status google-ws\n  aiplex identity status google-ws -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if err := validateIdentityProfileArg(id); err != nil {
				return err
			}
			var status identityplex.OAuthSessionStatus
			if err := identityRequest(cmd.Context(), http.MethodGet, "/api/v1/identity/oauth-profiles/"+url.PathEscape(id)+"/status", nil, &status, nil, true); err != nil {
				return fmt.Errorf("get oauth session status: %w", err)
			}
			if spStructured(cmd, status) {
				return nil
			}
			printOAuthSessionStatus(cmd.OutOrStdout(), status)
			return nil
		},
	}
}

func identityRevokeCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "revoke <profile-id>",
		Short:   "Revoke your delegated OAuth session for a profile",
		Example: "  aiplex identity revoke google-ws",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			if err := validateIdentityProfileArg(id); err != nil {
				return err
			}
			if err := identityRequest(cmd.Context(), http.MethodDelete, "/api/v1/identity/oauth-profiles/"+url.PathEscape(id)+"/session", nil, nil, nil, true); err != nil {
				return fmt.Errorf("revoke oauth session: %w", err)
			}
			if spStructured(cmd, map[string]any{"profile_id": id, "revoked": true}) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Revoked delegated OAuth session for profile %s\n", id)
			return nil
		},
	}
}

func printOAuthSessionStatus(out io.Writer, status identityplex.OAuthSessionStatus) {
	fmt.Fprintf(out, "Profile:       %s\n", status.ProfileID)
	fmt.Fprintf(out, "Connected:     %t\n", status.Connected)
	if status.Connected {
		fmt.Fprintf(out, "Refresh token: %t\n", status.HasRefreshToken)
		if !status.ExpiresAt.IsZero() {
			fmt.Fprintf(out, "Expires at:    %s\n", status.ExpiresAt.UTC().Format(time.RFC3339))
		}
		if len(status.Scopes) > 0 {
			fmt.Fprintf(out, "Scopes:        %s\n", strings.Join(status.Scopes, ", "))
		}
	} else if status.Reason != "" {
		_, _ = fmt.Fprintf(out, "Reason:        %s\n", status.Reason)
	}
}

func validateIdentityProfileArg(id string) error {
	if id == "" || len(id) > 128 || strings.ContainsAny(id, "/\\?#@ \t\r\n") || strings.Contains(id, "..") {
		return usageError(fmt.Sprintf("invalid oauth profile id %q", id))
	}
	return nil
}

func parseLoopbackListenerRedirect(raw string) (hostPort, path string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return "", "", false
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "::1" && !strings.EqualFold(host, "localhost") {
		return "", "", false
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	p := u.Path
	if p == "" {
		p = "/"
	}
	bindHost := host
	if strings.EqualFold(host, "localhost") {
		bindHost = "127.0.0.1"
	}
	return net.JoinHostPort(bindHost, port), p, true
}

func replaceLoopbackPort(raw, boundAddr string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	_, port, err := net.SplitHostPort(boundAddr)
	if err != nil || port == "" {
		return raw
	}
	host := u.Hostname()
	u.Host = net.JoinHostPort(host, port)
	return u.String()
}

type callbackResult struct {
	code  string
	state string
	err   error
}

func waitForOAuthCallback(ctx context.Context, ln net.Listener, callbackPath, expectedState string) (string, string, error) {
	if callbackPath == "" {
		callbackPath = "/callback"
	}
	resCh := make(chan callbackResult, 1)
	mux := http.NewServeMux()
	mux.HandleFunc(callbackPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		if errCode := q.Get("error"); errCode != "" {
			safeErr := sanitizeOAuthErrorParam(errCode)
			http.Error(w, "Authorization failed: "+html.EscapeString(safeErr), http.StatusBadRequest)
			select {
			case resCh <- callbackResult{err: fmt.Errorf("authorization failed: %s", safeErr)}:
			default:
			}
			return
		}
		gotState := q.Get("state")
		if gotState == "" || subtle.ConstantTimeCompare([]byte(gotState), []byte(expectedState)) != 1 {
			http.Error(w, "Invalid OAuth state", http.StatusBadRequest)
			select {
			case resCh <- callbackResult{err: errors.New("OAuth state mismatch (CSRF verification failed)")}:
			default:
			}
			return
		}
		gotCode := q.Get("code")
		if gotCode == "" {
			http.Error(w, "Missing authorization code", http.StatusBadRequest)
			select {
			case resCh <- callbackResult{err: errors.New("authorization callback missing code")}:
			default:
			}
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, "<!doctype html><html><body><p>Authorization complete. You may close this window.</p></body></html>")
		select {
		case resCh <- callbackResult{code: gotCode, state: gotState}:
		default:
		}
	})

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	select {
	case <-ctx.Done():
		return "", "", fmt.Errorf("timed out waiting for OAuth callback: %w", ctx.Err())
	case err := <-errCh:
		return "", "", fmt.Errorf("callback listener failed: %w", err)
	case res := <-resCh:
		if res.err != nil {
			return "", "", res.err
		}
		return res.code, res.state, nil
	}
}

func sanitizeOAuthErrorParam(raw string) string {
	if len(raw) > 64 {
		raw = raw[:64]
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "access_denied"
	}
	return b.String()
}

func identityRequest(ctx context.Context, method, path string, body, out any, headers map[string]string, authenticated bool) error {
	var baseURL string
	var httpClient *http.Client
	var bearer string

	if authenticated {
		t := resolveTarget()
		c := newClient()
		baseURL = strings.TrimRight(c.BaseURL, "/")
		httpClient = c.HTTPClient
		bearer = t.Token
	} else {
		t := resolveTarget()
		baseURL = strings.TrimRight(t.URL, "/")
		httpClient = identityDiscoveryHTTPClient(10 * time.Second)
	}
	if httpClient == nil {
		httpClient = aiplex.NewNoRedirectHTTPClient(15 * time.Second)
	}

	var reqBody io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("aiplex: marshal request: %w", err)
		}
		reqBody = bytes.NewReader(b)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, reqBody)
	if err != nil {
		return fmt.Errorf("aiplex: create request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if authenticated && bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("aiplex: request failed: %w", err)
	}
	defer resp.Body.Close()

	if rerr := aiplex.RefusedRedirect(req.URL, resp); rerr != nil {
		return rerr
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil {
		return fmt.Errorf("aiplex: read response: %w", err)
	}
	if len(raw) > 1<<20 {
		return fmt.Errorf("aiplex: response exceeded 1 MiB limit")
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return parseCLIAPIError(resp, raw)
	}
	if out != nil && resp.StatusCode != http.StatusNoContent && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("aiplex: decode response: %w", err)
		}
	}
	return nil
}

func parseCLIAPIError(resp *http.Response, raw []byte) *aiplex.Error {
	var apiErr aiplex.Error
	if json.Unmarshal(raw, &apiErr) != nil || (apiErr.Code == "" && apiErr.Message == "") {
		apiErr = aiplex.Error{
			Code:    "unknown",
			Message: strings.TrimSpace(resp.Status),
		}
		if txt := strings.TrimSpace(string(raw)); txt != "" && len(txt) <= 256 && !strings.ContainsAny(txt, "\r\n") {
			apiErr.Message = txt
		}
	}
	apiErr.StatusCode = resp.StatusCode
	if apiErr.Code == "" {
		apiErr.Code = "unknown"
	}
	if apiErr.RequestID == "" {
		if rid := strings.TrimSpace(resp.Header.Get("X-Request-Id")); rid != "" {
			apiErr.RequestID = rid
		}
	}
	apiErr.ETag = resp.Header.Get("ETag")
	return &apiErr
}
