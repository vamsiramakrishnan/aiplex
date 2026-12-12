package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
)

// target is where a command talks to and as whom. Every command resolves it
// the same way, in this order:
//
//	URL:   --url, $AIPLEX_URL, the context's URL, http://localhost:8080
//	token: --token, $AIPLEX_TOKEN, the context's stored token
//	context: --context, $AIPLEX_CONTEXT, the current context
type target struct {
	URL         string
	URLSource   string // "--url", "AIPLEX_URL", "context <name>", "default"
	Token       string
	TokenSource string // "--token", "AIPLEX_TOKEN", "context <name>", ""
	Context     string // the context consulted (may be empty)
	ExpiresAt   time.Time
}

// defaultAPIURL is used when nothing else names the API.
const defaultAPIURL = "http://localhost:8080"

// contextFlag is the global --context flag.
var contextFlag string

func targetURL(ctx *cliconfig.Context, name string) (string, string) {
	switch {
	case apiURL != "":
		return apiURL, "--url"
	case os.Getenv("AIPLEX_URL") != "":
		return os.Getenv("AIPLEX_URL"), "AIPLEX_URL"
	case ctx != nil && ctx.URL != "":
		return ctx.URL, "context " + name
	default:
		return defaultAPIURL, "default"
	}
}

func resolveTarget() target { return resolveTargetOpts(true) }

// resolveTargetOpts is resolveTarget; refresh says whether an expired token may
// be refreshed, which contacts the API and rewrites the stored credentials.
// Shell completion passes false: it must never write a file.
func resolveTargetOpts(refresh bool) target {
	cfg, _ := cliconfig.Load()
	t, _ := resolveConfigTarget(cfg, refresh)
	return t
}

// An API base path may identify a different deployment on the same host.
func matchesContextURL(ctx *cliconfig.Context, base string) bool {
	return ctx != nil && ctx.URL != "" && strings.TrimRight(ctx.URL, "/") == strings.TrimRight(base, "/")
}

// Resolve against one configuration snapshot. Offline diagnostics also need
// the credential read error, which ordinary anonymous requests can ignore.
func resolveConfigTarget(cfg *cliconfig.Config, refresh bool) (target, error) {
	var t target
	var ctx *cliconfig.Context
	if cfg != nil {
		t.Context = cfg.CurrentContext
		ctx, _ = cfg.Current()
	}
	t.URL, t.URLSource = targetURL(ctx, t.Context)
	switch {
	case token != "":
		t.Token, t.TokenSource = token, "--token"
	case os.Getenv("AIPLEX_TOKEN") != "":
		t.Token, t.TokenSource = os.Getenv("AIPLEX_TOKEN"), "AIPLEX_TOKEN"
	case t.Context != "" && matchesContextURL(ctx, t.URL):
		creds, err := cliconfig.LoadCredentials()
		if err != nil {
			return t, err
		}
		entry := creds.GetToken(t.Context)
		if entry == nil || entry.AccessToken == "" {
			break
		}
		t.Token, t.TokenSource = entry.AccessToken, "context "+t.Context
		if exp, err := time.Parse(time.RFC3339, entry.ExpiresAt); err == nil {
			t.ExpiresAt = exp
		}
		// Refresh a token that has expired or expires within five minutes.
		if refresh && entry.RefreshToken != "" && !t.ExpiresAt.IsZero() && time.Now().After(t.ExpiresAt.Add(-5*time.Minute)) {
			if tr, err := refreshToken(ctx.URL, entry.RefreshToken); err == nil && tr.AccessToken != "" {
				// A token endpoint need not rotate the refresh token: keep
				// the stored one when the answer carries none.
				kept := tr.RefreshToken
				if kept == "" {
					kept = entry.RefreshToken
				}
				_, _ = saveToken(t.Context, tr.AccessToken, kept, tr.ExpiresIn)
				t.Token, t.ExpiresAt = tr.AccessToken, tokenExpiry(tr.AccessToken, tr.ExpiresIn, time.Now())
			}
		}
	}
	return t, nil
}

// resolveAPIURL returns the API URL from flags, env, or config.
func resolveAPIURL() string { return resolveTarget().URL }

// resolveToken returns the auth token from flags, env, or config.
func resolveToken() string { return resolveTarget().Token }

// jwtExpiry reads the exp claim of a JWT without verifying it (for messages
// only; the server decides).
func jwtExpiry(tok string) (time.Time, bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil || claims.Exp == 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}
