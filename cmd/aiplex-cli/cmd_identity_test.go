package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func withIdentityTestTarget(t *testing.T, serverURL, bearer string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AIPLEX_URL", serverURL)
	t.Setenv("AIPLEX_TOKEN", bearer)
	oldURL, oldToken, oldOutput := apiURL, token, output
	apiURL, token, output = "", "", "table"
	t.Cleanup(func() {
		apiURL, token, output = oldURL, oldToken, oldOutput
	})
}

func runIdentityCLICmd(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := identityCmd()
	var outBuf, errBuf bytes.Buffer
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return outBuf.String(), errBuf.String(), err
}

func TestIdentityDiscoverCLI(t *testing.T) {
	var seenTenant string
	var sawAuthHeader atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/aiplex-auth" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "" {
			sawAuthHeader.Store(true)
		}
		seenTenant = r.URL.Query().Get("tenant")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(identityplex.LoginDiscovery{
			Tenant:       "acme",
			HydraEnabled: true,
			Providers: []identityplex.LoginProviderMethod{{
				ProviderID:            "corp-google",
				Preset:                "google-workspace",
				Shape:                 identityplex.ShapeGoogleWorkspace,
				Issuer:                "https://accounts.google.com",
				AuthorizationEndpoint: "https://accounts.google.com/o/oauth2/v2/auth",
				TokenEndpoint:         "https://oauth2.googleapis.com/token",
				ClientID:              "cid-1",
				TokenUse:              "id_token",
				PKCERequired:          true,
				HostedDomain:          "acme.example.com",
			}},
		})
	}))
	defer srv.Close()
	withIdentityTestTarget(t, srv.URL, "secret-bearer-token")

	out, _, err := runIdentityCLICmd(t, "discover", "--tenant", "acme")
	if err != nil {
		t.Fatalf("discover failed: %v", err)
	}
	if sawAuthHeader.Load() {
		t.Fatal("discover unexpectedly sent Authorization header to public discovery endpoint")
	}
	if seenTenant != "acme" {
		t.Fatalf("seenTenant = %q, want acme", seenTenant)
	}
	if !strings.Contains(out, "corp-google") || !strings.Contains(out, "acme.example.com") {
		t.Fatalf("unexpected discover table output:\n%s", out)
	}

	output = "json"
	jsonOut, _, err := runIdentityCLICmd(t, "discover")
	if err != nil {
		t.Fatalf("discover -o json failed: %v", err)
	}
	var parsed identityplex.LoginDiscovery
	if err := json.Unmarshal([]byte(jsonOut), &parsed); err != nil || parsed.Tenant != "acme" || len(parsed.Providers) != 1 {
		t.Fatalf("unexpected discover json: %v\n%s", err, jsonOut)
	}
}

func TestIdentityOAuthProfilesCLI(t *testing.T) {
	var putIfMatch, delIfMatch string
	var putBody identityplex.OAuthProfile

	prof := identityplex.OAuthProfile{
		ID:                    "google-ws",
		DisplayName:           "Google Workspace",
		Preset:                identityplex.OAuthPresetGoogleWorkspace,
		Issuer:                "https://accounts.google.com",
		AuthorizationEndpoint: "https://accounts.google.com/o/oauth2/v2/auth",
		TokenEndpoint:         "https://oauth2.googleapis.com/token",
		ClientID:              "cid-ws",
		ClientSecretRef:       "ws-secret-ref",
		Scopes:                []string{"openid", "email"},
		RedirectURIs:          []string{"http://127.0.0.1:9123/callback"},
		PKCERequired:          true,
		HostedDomain:          "acme.example.com",
	}
	specBytes, _ := json.Marshal(prof)
	rec := resources.Record{
		TenantID: "tenant-a",
		Kind:     identityplex.KindOAuthProfile,
		ID:       "google-ws",
		Revision: 2,
		Spec:     specBytes,
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer admin-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"UNAUTHENTICATED","message":"missing token"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/identity/oauth-profiles":
			_ = json.NewEncoder(w).Encode([]resources.Record{rec})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/identity/oauth-profiles/google-ws":
			w.Header().Set("ETag", `"2"`)
			_ = json.NewEncoder(w).Encode(rec)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/identity/oauth-profiles/google-ws":
			putIfMatch = r.Header.Get("If-Match")
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &putBody)
			saved := rec
			saved.Revision = 3
			w.Header().Set("ETag", `"3"`)
			_ = json.NewEncoder(w).Encode(saved)
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/identity/oauth-profiles/google-ws":
			delIfMatch = r.Header.Get("If-Match")
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	withIdentityTestTarget(t, srv.URL, "admin-tok")

	// list
	listOut, _, err := runIdentityCLICmd(t, "oauth-profiles", "list")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(listOut, "google-ws") || !strings.Contains(listOut, "ws-secret-ref") {
		t.Fatalf("list output:\n%s", listOut)
	}

	// get
	getOut, _, err := runIdentityCLICmd(t, "oauth-profiles", "get", "google-ws")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !strings.Contains(getOut, "ws-secret-ref") || !strings.Contains(getOut, "revision 2") {
		t.Fatalf("get output:\n%s", getOut)
	}

	// set from YAML file with --if-match
	specFile := filepath.Join(t.TempDir(), "profile.yaml")
	yamlSpec := `preset: google-workspace
display_name: Google Workspace
client_id: cid-ws
client_secret_ref: ws-secret-ref
scopes:
  - openid
  - email
redirect_uris:
  - http://127.0.0.1:9123/callback
pkce_required: true
hosted_domain: acme.example.com
`
	if err := os.WriteFile(specFile, []byte(yamlSpec), 0o600); err != nil {
		t.Fatal(err)
	}
	setOut, _, err := runIdentityCLICmd(t, "oauth-profiles", "set", "google-ws", "--file", specFile, "--if-match", "2")
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if putIfMatch != "2" || putBody.ID != "google-ws" || putBody.ClientSecretRef != "ws-secret-ref" {
		t.Fatalf("unexpected put state: ifMatch=%q body=%+v", putIfMatch, putBody)
	}
	if !strings.Contains(setOut, "revision 3") {
		t.Fatalf("set output:\n%s", setOut)
	}

	// delete with --if-match
	delOut, _, err := runIdentityCLICmd(t, "oauth-profiles", "delete", "google-ws", "--if-match", "3")
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if delIfMatch != "3" || !strings.Contains(delOut, "Deleted OAuth profile google-ws") {
		t.Fatalf("delete ifMatch=%q out=%s", delIfMatch, delOut)
	}

	// delete without --if-match fetches current revision automatically.
	delIfMatch = ""
	if _, _, err := runIdentityCLICmd(t, "oauth-profiles", "delete", "google-ws"); err != nil {
		t.Fatalf("delete auto revision: %v", err)
	}
	if delIfMatch != "2" {
		t.Fatalf("expected auto If-Match=2, got %q", delIfMatch)
	}
}

func TestIdentityAuthorizeStatusAndRevokeCLI(t *testing.T) {
	var callbackCalls, revokeCalls atomic.Int32
	var receivedCode, receivedState string
	const expectedState = "state-tok-xyz"
	const secretAccessTok = "SHOULD_NEVER_PRINT_ACCESS_TOK"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer user-tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/identity/oauth-profiles/google-ws/authorize":
			var req struct {
				RedirectURI string `json:"redirect_uri"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(oauthStartResp{
				AuthorizationURL: "https://idp.example/auth?state=" + url.QueryEscape(expectedState) + "&redirect_uri=" + url.QueryEscape(req.RedirectURI),
				State:            expectedState,
				ExpiresAt:        time.Now().Add(10 * time.Minute),
				RedirectURI:      req.RedirectURI,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/identity/oauth-profiles/google-ws/callback":
			callbackCalls.Add(1)
			var req struct {
				Code  string `json:"code"`
				State string `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			receivedCode, receivedState = req.Code, req.State
			_ = json.NewEncoder(w).Encode(identityplex.OAuthSessionStatus{
				ProfileID:       "google-ws",
				Connected:       true,
				Scopes:          []string{"openid", "email"},
				ExpiresAt:       time.Now().Add(time.Hour),
				HasRefreshToken: true,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/identity/oauth-profiles/google-ws/status":
			_ = json.NewEncoder(w).Encode(identityplex.OAuthSessionStatus{
				ProfileID:       "google-ws",
				Connected:       true,
				Scopes:          []string{"openid", "email"},
				ExpiresAt:       time.Now().Add(time.Hour),
				HasRefreshToken: true,
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/identity/oauth-profiles/google-ws/session":
			revokeCalls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	withIdentityTestTarget(t, srv.URL, "user-tok")

	origOpener := identityBrowserOpener
	t.Cleanup(func() { identityBrowserOpener = origOpener })

	// 1. CSRF wrong state in loopback callback fails closed before /callback.
	identityBrowserOpener = func(authURL string) error {
		u, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		redir := u.Query().Get("redirect_uri")
		go func() {
			_, _ = http.Get(redir + "?code=bad-code&state=wrong-state")
		}()
		return nil
	}
	if _, _, err := runIdentityCLICmd(t, "authorize", "google-ws", "--redirect-uri", "http://127.0.0.1:0/callback", "--timeout", "5s"); err == nil || !strings.Contains(err.Error(), "state mismatch") {
		t.Fatalf("expected CSRF state mismatch error, got %v", err)
	}
	if callbackCalls.Load() != 0 {
		t.Fatalf("callback endpoint called on mismatched state")
	}

	// 2. Valid loopback callback completes flow and never prints tokens.
	identityBrowserOpener = func(authURL string) error {
		u, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		redir := u.Query().Get("redirect_uri")
		st := u.Query().Get("state")
		go func() {
			_, _ = http.Get(redir + "?code=auth-code-123&state=" + url.QueryEscape(st))
		}()
		return nil
	}
	authOut, _, err := runIdentityCLICmd(t, "authorize", "google-ws", "--redirect-uri", "http://127.0.0.1:0/callback", "--timeout", "5s")
	if err != nil {
		t.Fatalf("authorize loopback failed: %v", err)
	}
	if callbackCalls.Load() != 1 || receivedCode != "auth-code-123" || receivedState != expectedState {
		t.Fatalf("unexpected callback state: calls=%d code=%q state=%q", callbackCalls.Load(), receivedCode, receivedState)
	}
	if !strings.Contains(authOut, "Connected:     true") || strings.Contains(authOut, secretAccessTok) {
		t.Fatalf("unexpected authorize output:\n%s", authOut)
	}

	// 3. Manual --code + --state completion works.
	if _, _, err := runIdentityCLICmd(t, "authorize", "google-ws", "--code", "manual-code", "--state", "manual-state"); err != nil {
		t.Fatalf("manual authorize failed: %v", err)
	}
	if receivedCode != "manual-code" || receivedState != "manual-state" {
		t.Fatalf("manual callback didn't send code/state: %q %q", receivedCode, receivedState)
	}

	// 4. status & revoke.
	statusOut, _, err := runIdentityCLICmd(t, "status", "google-ws")
	if err != nil || !strings.Contains(statusOut, "Connected:     true") {
		t.Fatalf("status failed: %v\n%s", err, statusOut)
	}
	revokeOut, _, err := runIdentityCLICmd(t, "revoke", "google-ws")
	if err != nil || revokeCalls.Load() != 1 || !strings.Contains(revokeOut, "Revoked") {
		t.Fatalf("revoke failed: %v calls=%d\n%s", err, revokeCalls.Load(), revokeOut)
	}
}
