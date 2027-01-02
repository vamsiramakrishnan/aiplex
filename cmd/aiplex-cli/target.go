package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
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
	RenewErr    error // why an expiring stored token could not be renewed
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

// onboardingConfig distinguishes a fresh workstation from an invalid saved
// selection. Never silently diagnose or configure localhost for a broken
// profile. Validate the endpoint before any credential refresh can run.
func onboardingConfig() (*cliconfig.Config, error) {
	cfg, err := cliconfig.Load()
	if err != nil {
		return nil, usageError("cannot read CLI settings", "Run aiplex config check.")
	}
	ctx, _ := cfg.Current()
	if cfg.CurrentContext != "" && ctx == nil {
		return nil, usageError(fmt.Sprintf("The current context %q is not defined in config.json", cfg.CurrentContext), "Select an existing context with aiplex config use-context <name>.")
	}
	url, source := targetURL(ctx, cfg.CurrentContext)
	if ctx != nil && source == "default" {
		return nil, usageError("the selected context has no API URL", "Set its URL with aiplex config set-context <name> --url <url>.")
	}
	if !validAPIBase(url) {
		return nil, usageError("invalid API URL", apiBaseHint, "Inspect the selected source with: aiplex config check")
	}
	return cfg, nil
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
		if refresh {
			reqCtx, cancel := context.WithTimeout(context.Background(), renewalTimeout)
			defer cancel()
			renewed, err := currentSession(reqCtx, authHTTPClient(10*time.Second), t.Context, ctx.URL, time.Now, "")
			if err != nil {
				t.RenewErr = err
				break
			}
			t.Token, t.ExpiresAt = renewed.AccessToken, storedEntryExpiry(renewed)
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
	claims := unverifiedClaims(tok)
	if claims.Exp == 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}

// jwtIssuer reads the iss claim of a JWT without verifying it ("" when the
// token is not a JWT). It tells apart the person's own stored sign-ins.
func jwtIssuer(tok string) string { return unverifiedClaims(tok).Iss }

type tokenClaims struct {
	Exp      int64  `json:"exp"`
	Iss      string `json:"iss"`
	ClientID string `json:"client_id"`
}

func unverifiedClaims(tok string) (claims tokenClaims) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return claims
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(raw, &claims) != nil {
		return tokenClaims{}
	}
	return claims
}
