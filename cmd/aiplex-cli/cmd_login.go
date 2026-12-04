package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func loginCmd() *cobra.Command {
	var contextName string

	cmd := &cobra.Command{
		Use:   "login",
		Short: "Authenticate with your AIPlex instance",
		Long: `Login using OAuth 2.0 Device Authorization Grant (RFC 8628).

This opens a browser for you to approve the CLI, then stores credentials
in ~/.aiplex/credentials.json. No browser? Use the displayed code.

Examples:
  aiplex login                      # login to current context
  aiplex login --context prod       # login to specific context
  aiplex login --token <token>      # store a token directly`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := cliconfig.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			// Resolve which context to use
			ctxName := contextName
			if ctxName == "" {
				ctxName = cfg.CurrentContext
			}
			if ctxName == "" {
				return fmt.Errorf("no context set — run: aiplex config set-context <name> --url <url>")
			}
			ctx, ok := cfg.Contexts[ctxName]
			if !ok {
				return fmt.Errorf("context %q not found", ctxName)
			}

			// If --token was passed globally, just store it
			if token != "" {
				return storeToken(ctxName, token, "", 0)
			}

			fmt.Printf("Logging in to %s (%s)...\n\n", ctxName, ctx.URL)

			// Step 1: Request device code from Hydra
			deviceResp, err := requestDeviceCode(ctx.URL)
			if err != nil {
				fmt.Println("Device flow not available. Falling back to manual token entry.")
				fmt.Println()
				fmt.Println("To get a token:")
				fmt.Printf("  1. Open %s/auth/login in your browser\n", ctx.URL)
				fmt.Println("  2. Copy the access token from the response")
				fmt.Println("  3. Run: aiplex login --token <your-token>")
				return nil
			}

			// Step 2: Show user the code
			fmt.Println("To authorize this CLI, visit:")
			fmt.Printf("  %s\n\n", deviceResp.VerificationURIComplete)
			fmt.Printf("  Or go to: %s\n", deviceResp.VerificationURI)
			fmt.Printf("  Enter code: %s\n", deviceResp.UserCode)
			fmt.Println()

			// Auto-open browser
			if err := openBrowser(deviceResp.VerificationURIComplete); err == nil {
				fmt.Println("  Browser opened automatically.")
			} else {
				fmt.Println("  Open the URL above in your browser.")
			}

			fmt.Println()
			fmt.Println("Waiting for authorization...")

			// Step 3: Poll for token
			tokenResp, err := pollForToken(ctx.URL, deviceResp.DeviceCode, deviceResp.Interval)
			if err != nil {
				return fmt.Errorf("authorization failed: %w", err)
			}

			// Step 4: Store credentials
			if err := storeToken(ctxName, tokenResp.AccessToken, tokenResp.RefreshToken, tokenResp.ExpiresIn); err != nil {
				return err
			}

			fmt.Println()
			fmt.Printf("Logged in to %s.\n", ctxName)
			return nil
		},
	}

	cmd.Flags().StringVar(&contextName, "context", "", "Context to login to (default: current)")
	return cmd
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

func storeToken(contextName, accessToken, refreshTok string, expiresIn int) error {
	dir, err := saveToken(contextName, accessToken, refreshTok, expiresIn)
	if err != nil {
		return err
	}
	fmt.Printf("Credentials stored in %s/credentials.json\n", dir)
	return nil
}

// saveToken stores a token for a context without printing anything, so a
// refresh in the middle of a command cannot add a line to its output. It
// returns the configuration directory.
func saveToken(contextName, accessToken, refreshTok string, expiresIn int) (string, error) {
	creds, err := cliconfig.LoadCredentials()
	if err != nil {
		return "", fmt.Errorf("load credentials: %w", err)
	}

	entry := &cliconfig.TokenEntry{
		AccessToken: accessToken,
		TokenType:   "bearer",
		ExpiresAt:   tokenExpiry(accessToken, expiresIn, time.Now()).Format(time.RFC3339),
	}
	if refreshTok != "" {
		entry.RefreshToken = refreshTok
	}

	creds.SetToken(contextName, entry)

	if err := creds.Save(); err != nil {
		return "", fmt.Errorf("save credentials: %w", err)
	}

	dir, _ := cliconfig.Dir()
	return dir, nil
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
			creds, err := cliconfig.LoadCredentials()
			if err != nil {
				return fmt.Errorf("load credentials: %w", err)
			}
			delete(creds.Tokens, cfg.CurrentContext)
			if err := creds.Save(); err != nil {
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

// refreshToken attempts to exchange a refresh token for a new access token.
func refreshToken(baseURL, refreshTok string) (*tokenResponse, error) {
	data := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
		"client_id":     {"aiplex-cli"},
	}

	resp, err := authHTTPClient(10*time.Second).PostForm(baseURL+"/oauth2/token", data)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := aiplex.RefusedRedirect(resp.Request.URL, resp); err != nil {
		return nil, err
	}

	var tr tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tr); err != nil {
		return nil, err
	}
	if tr.Error != "" {
		return nil, fmt.Errorf("refresh failed: %s", tr.Error)
	}
	return &tr, nil
}
