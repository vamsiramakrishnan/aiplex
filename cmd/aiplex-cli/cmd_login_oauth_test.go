package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
)

func setupLoginTestContext(t *testing.T, serverURL string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	oldURL, oldToken := apiURL, token
	apiURL, token = "", ""
	t.Cleanup(func() { apiURL, token = oldURL, oldToken })

	cfg, err := cliconfig.Load()
	if err != nil {
		t.Fatalf("cliconfig.Load: %v", err)
	}
	cfg.SetContext("testctx", serverURL, "", "", "")
	if err := cfg.Save(); err != nil {
		t.Fatalf("cfg.Save: %v", err)
	}
}

func makeTestUnsignedJWT(exp time.Time, sub string) string {
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT"})
	c, _ := json.Marshal(map[string]any{"sub": sub, "exp": exp.Unix()})
	return base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c) + ".sig"
}

func TestLoginPKCEDiscoveryFlowAndCSRFRejection(t *testing.T) {
	var mu sync.Mutex
	var expectedChallenge string
	var tokenHits atomic.Int32
	var srvURL string
	idJWT := makeTestUnsignedJWT(time.Now().Add(time.Hour), "alice@acme.example.com")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/aiplex-auth":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(identityplex.LoginDiscovery{
				Tenant: "acme",
				Providers: []identityplex.LoginProviderMethod{
					{
						ProviderID:            "drive-delegated",
						Preset:                "google-workspace",
						Shape:                 identityplex.ShapeDelegatedOAuth,
						Issuer:                "https://accounts.google.com",
						AuthorizationEndpoint: srvURL + "/auth",
						TokenEndpoint:         srvURL + "/token",
						ClientID:              "delegated-cid",
						TokenUse:              "delegated_oauth",
						PKCERequired:          true,
					},
					{
						ProviderID:            "corp-google",
						Preset:                "google-workspace",
						Shape:                 identityplex.ShapeGoogleWorkspace,
						Issuer:                "https://accounts.google.com",
						AuthorizationEndpoint: srvURL + "/auth",
						TokenEndpoint:         srvURL + "/token",
						ClientID:              "web-cid",
						Scopes:                []string{"openid", "email"},
						TokenUse:              "id_token",
						PKCERequired:          true,
						HostedDomain:          "acme.example.com",
					},
					{
						ProviderID:            "corp-okta",
						Preset:                "okta",
						Shape:                 identityplex.ShapeOkta,
						Issuer:                "https://acme.okta.com/oauth2/default",
						AuthorizationEndpoint: srvURL + "/okta-auth",
						TokenEndpoint:         srvURL + "/token",
						ClientID:              "okta-cid",
						Scopes:                []string{"openid"},
						TokenUse:              "access_token",
						PKCERequired:          true,
					},
				},
			})
		case "/token":
			tokenHits.Add(1)
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			wantChal := expectedChallenge
			mu.Unlock()
			verifier := r.PostForm.Get("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			gotChal := base64.RawURLEncoding.EncodeToString(sum[:])
			if r.PostForm.Get("grant_type") != "authorization_code" ||
				r.PostForm.Get("code") != "code-ok" ||
				verifier == "" ||
				gotChal != wantChal {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if r.PostForm.Get("client_id") == "okta-cid" {
				_, _ = io.WriteString(w, `{"access_token":"okta-access-tok","refresh_token":"okta-rt","token_type":"Bearer","expires_in":1800}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "upstream-google-access",
				"id_token":      idJWT,
				"refresh_token": "google-rt",
				"token_type":    "Bearer",
				"expires_in":    3600,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	origOpener := loginBrowserOpener
	origTimeout := loginCallbackTimeout
	loginCallbackTimeout = 5 * time.Second
	t.Cleanup(func() {
		loginBrowserOpener = origOpener
		loginCallbackTimeout = origTimeout
	})

	// 1. Default provider selection skips delegated_oauth, verifies PKCE S256 & hd, stores id_token.
	setupLoginTestContext(t, srv.URL)
	loginBrowserOpener = func(authURL string) error {
		u, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		q := u.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("hd") != "acme.example.com" || q.Get("client_id") != "web-cid" {
			t.Errorf("unexpected auth query: %v", q)
		}
		if q.Get("access_type") != "offline" || q.Get("prompt") != "consent" {
			t.Errorf("Google is not asked for a refresh token: %v", q)
		}
		mu.Lock()
		expectedChallenge = q.Get("code_challenge")
		mu.Unlock()
		redir := q.Get("redirect_uri")
		st := q.Get("state")
		go func() {
			_, _ = http.Get(redir + "?code=code-ok&state=" + url.QueryEscape(st))
		}()
		return nil
	}
	cmd := loginCmd()
	var outBuf bytes.Buffer
	cmd.SetOut(&outBuf)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("PKCE login failed: %v\n%s", err, outBuf.String())
	}
	creds, err := cliconfig.LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	entry := creds.GetToken("testctx")
	if entry == nil || entry.AccessToken != idJWT || entry.RefreshToken != "google-rt" {
		t.Fatalf("stored creds = %+v, want id_token %q", entry, idJWT)
	}

	// 2. Explicit --provider corp-okta uses okta-auth and stores access_token.
	setupLoginTestContext(t, srv.URL)
	loginBrowserOpener = func(authURL string) error {
		u, _ := url.Parse(authURL)
		q := u.Query()
		if u.Path != "/okta-auth" || q.Get("client_id") != "okta-cid" {
			t.Errorf("expected /okta-auth for --provider corp-okta, got %s", authURL)
		}
		mu.Lock()
		expectedChallenge = q.Get("code_challenge")
		mu.Unlock()
		go func() {
			_, _ = http.Get(q.Get("redirect_uri") + "?code=code-ok&state=" + url.QueryEscape(q.Get("state")))
		}()
		return nil
	}
	cmdOkta := loginCmd()
	cmdOkta.SetOut(&outBuf)
	cmdOkta.SetArgs([]string{"--provider", "corp-okta"})
	if err := cmdOkta.Execute(); err != nil {
		t.Fatalf("PKCE --provider corp-okta failed: %v", err)
	}
	credsOkta, _ := cliconfig.LoadCredentials()
	if got := credsOkta.GetToken("testctx"); got == nil || got.AccessToken != "okta-access-tok" {
		t.Fatalf("okta stored creds = %+v", got)
	}

	// 3. Wrong state in callback fails closed (CSRF rejection) without hitting /token or saving credentials.
	setupLoginTestContext(t, srv.URL)
	hitsBefore := tokenHits.Load()
	loginBrowserOpener = func(authURL string) error {
		u, _ := url.Parse(authURL)
		q := u.Query()
		go func() {
			_, _ = http.Get(q.Get("redirect_uri") + "?code=code-ok&state=forged-csrf-state")
		}()
		return nil
	}
	cmdCSRF := loginCmd()
	cmdCSRF.SetOut(&outBuf)
	if err := cmdCSRF.Execute(); err == nil || !strings.Contains(err.Error(), "state mismatch") {
		t.Fatalf("expected CSRF state mismatch error, got %v", err)
	}
	if tokenHits.Load() != hitsBefore {
		t.Fatalf("token endpoint was called despite CSRF state mismatch")
	}
	credsCSRF, _ := cliconfig.LoadCredentials()
	if credsCSRF.GetToken("testctx") != nil {
		t.Fatalf("credentials stored despite CSRF failure")
	}

	// 4. Explicit missing or delegated_oauth provider fails closed instead of falling back.
	for _, badProv := range []string{"does-not-exist", "drive-delegated"} {
		cmdBad := loginCmd()
		cmdBad.SetOut(&outBuf)
		cmdBad.SetArgs([]string{"--provider", badProv})
		if err := cmdBad.Execute(); err == nil {
			t.Fatalf("expected error for --provider %s", badProv)
		}
	}
}

func TestLoginFallsBackToDeviceFlow(t *testing.T) {
	var discoveryHits, deviceAuthHits, deviceTokenHits atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/aiplex-auth":
			discoveryHits.Add(1)
			w.WriteHeader(http.StatusNotFound)
		case "/oauth2/device/auth":
			deviceAuthHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(deviceCodeResponse{
				DeviceCode:              "dev-code-1",
				UserCode:                "ABCD-EFGH",
				VerificationURI:         srvURL + "/verify",
				VerificationURIComplete: srvURL + "/verify?user_code=ABCD-EFGH",
				ExpiresIn:               60,
				Interval:                1,
			})
		case "/oauth2/token":
			deviceTokenHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(tokenResponse{
				AccessToken:  "device-access-tok",
				RefreshToken: "device-refresh-tok",
				ExpiresIn:    3600,
				TokenType:    "bearer",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	origOpener := loginBrowserOpener
	loginBrowserOpener = func(string) error { return nil }
	t.Cleanup(func() { loginBrowserOpener = origOpener })

	// 1. 404 on discovery falls back cleanly to Hydra device flow.
	setupLoginTestContext(t, srv.URL)
	cmd := loginCmd()
	var outBuf bytes.Buffer
	cmd.SetOut(&outBuf)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("device fallback failed: %v", err)
	}
	if discoveryHits.Load() != 1 || deviceAuthHits.Load() != 1 || deviceTokenHits.Load() != 1 {
		t.Fatalf("unexpected hit counts: disc=%d devAuth=%d devTok=%d", discoveryHits.Load(), deviceAuthHits.Load(), deviceTokenHits.Load())
	}
	creds, _ := cliconfig.LoadCredentials()
	if got := creds.GetToken("testctx"); got == nil || got.AccessToken != "device-access-tok" {
		t.Fatalf("device fallback creds = %+v", got)
	}

	// 2. --device skips discovery completely.
	setupLoginTestContext(t, srv.URL)
	cmdDev := loginCmd()
	cmdDev.SetOut(&outBuf)
	cmdDev.SetArgs([]string{"--device"})
	if err := cmdDev.Execute(); err != nil {
		t.Fatalf("--device login failed: %v", err)
	}
	if discoveryHits.Load() != 1 {
		t.Fatalf("--device unexpectedly contacted discovery (%d)", discoveryHits.Load())
	}

	// 3. --provider with 404 discovery fails closed instead of falling back.
	setupLoginTestContext(t, srv.URL)
	cmdFail := loginCmd()
	cmdFail.SetOut(&outBuf)
	cmdFail.SetArgs([]string{"--provider", "corp-google"})
	if err := cmdFail.Execute(); err == nil {
		t.Fatal("expected error when --provider requested and discovery fails")
	}
	if deviceAuthHits.Load() != 2 {
		t.Fatalf("device flow unexpectedly ran after failed explicit --provider discovery")
	}
}
