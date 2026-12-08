package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
)

func TestInterrogate_IdentityPlexSecretsReplayDowngradeAndTenantIsolation(t *testing.T) {
	f := newIdentityPlexFixture(t, false)

	profile := identityplex.OAuthProfile{
		ID:                    "corp-oauth",
		DisplayName:           "Corp OAuth",
		Issuer:                f.idp.URL,
		AuthorizationEndpoint: f.idp.URL + "/authorize",
		TokenEndpoint:         f.idp.URL + "/token",
		RevocationEndpoint:    f.idp.URL + "/revoke",
		ClientID:              "cid-google-ws",
		ClientSecretRef:       "ws-client-secret",
		Scopes:                []string{"openid", "email"},
		RedirectURIs:          []string{"https://app.example.com/cb", "http://127.0.0.1:8787/cb"},
		PKCERequired:          true,
	}

	// 1. Admin creates OAuth profile in tenant-a.
	wPut := f.do(http.MethodPut, "/api/v1/identity/oauth-profiles/corp-oauth", "tenant-a", "admin-a", "admin", `"0"`, profile)
	if wPut.Code != http.StatusCreated {
		t.Fatalf("PUT oauth-profile = %d (%s)", wPut.Code, wPut.Body.String())
	}

	// 2. Discovery & profile GET/LIST NEVER leak client_secret or raw tokens.
	wDisc := f.do(http.MethodGet, "/.well-known/aiplex-auth", "", "", "", "", nil)
	if wDisc.Code != http.StatusOK {
		t.Fatalf("GET /.well-known/aiplex-auth = %d (%s)", wDisc.Code, wDisc.Body.String())
	}
	wList := f.do(http.MethodGet, "/api/v1/identity/oauth-profiles", "tenant-a", "op-a", "operator", "", nil)
	wGet := f.do(http.MethodGet, "/api/v1/identity/oauth-profiles/corp-oauth", "tenant-a", "op-a", "operator", "", nil)
	for label, body := range map[string]string{
		"discovery": wDisc.Body.String(),
		"list":      wList.Body.String(),
		"get":       wGet.Body.String(),
		"put":       wPut.Body.String(),
	} {
		for _, forbidden := range []string{"client_secret\"", "google-secret-value", "access_token", "refresh_token", "id_token"} {
			if strings.Contains(body, forbidden) {
				t.Fatalf("%s response leaked %q: %s", label, forbidden, body)
			}
		}
	}

	// 3. Reject pkce_required=false and insecure/downgraded redirect_uris.
	badNoPKCE := profile
	badNoPKCE.ID = "bad-no-pkce"
	badNoPKCE.PKCERequired = false
	if w := f.do(http.MethodPut, "/api/v1/identity/oauth-profiles/bad-no-pkce", "tenant-a", "admin-a", "admin", `"0"`, badNoPKCE); w.Code != http.StatusBadRequest {
		t.Fatalf("PUT pkce_required=false = %d, want 400 (%s)", w.Code, w.Body.String())
	}
	for _, badRedir := range []string{
		"http://app.example.com/cb",
		"https://evil.example.com/cb",
		"https://app.example.com/cb?x=1",
	} {
		w := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/corp-oauth/authorize", "tenant-a", "alice", "viewer", "", map[string]any{
			"redirect_uri": badRedir,
		})
		if w.Code != http.StatusBadRequest {
			t.Fatalf("authorize with bad redirect_uri %q = %d, want 400 (%s)", badRedir, w.Code, w.Body.String())
		}
	}

	// 4. Cross-tenant isolation on GET, PUT, DELETE, authorize, callback, status, revoke.
	for _, tc := range []struct {
		method string
		path   string
		role   string
		ifM    string
		body   any
		want   int
	}{
		{http.MethodGet, "/api/v1/identity/oauth-profiles/corp-oauth", "admin", "", nil, http.StatusNotFound},
		{http.MethodPut, "/api/v1/identity/oauth-profiles/corp-oauth", "admin", `"1"`, profile, http.StatusConflict},
		{http.MethodDelete, "/api/v1/identity/oauth-profiles/corp-oauth", "admin", `"1"`, nil, http.StatusNotFound},
		{http.MethodPost, "/api/v1/identity/oauth-profiles/corp-oauth/authorize", "viewer", "", map[string]any{"redirect_uri": "https://app.example.com/cb"}, http.StatusNotFound},
		{http.MethodGet, "/api/v1/identity/oauth-profiles/corp-oauth/status", "viewer", "", nil, http.StatusNotFound},
		{http.MethodDelete, "/api/v1/identity/oauth-profiles/corp-oauth/session", "viewer", "", nil, http.StatusNotFound},
	} {
		w := f.do(tc.method, tc.path, "tenant-b", "bob-b", tc.role, tc.ifM, tc.body)
		if w.Code != tc.want {
			t.Fatalf("cross-tenant %s %s = %d, want %d (%s)", tc.method, tc.path, w.Code, tc.want, w.Body.String())
		}
	}

	// 5. Alice starts authorization -> gets state; replay/stolen state across principal/tenant fails; single-use enforced.
	wStart := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/corp-oauth/authorize", "tenant-a", "alice", "viewer", "", map[string]any{
		"redirect_uri": "https://app.example.com/cb",
	})
	if wStart.Code != http.StatusOK {
		t.Fatalf("authorize start = %d (%s)", wStart.Code, wStart.Body.String())
	}
	var start identityplex.OAuthAuthorizationStart
	if err := json.Unmarshal(wStart.Body.Bytes(), &start); err != nil || start.State == "" {
		t.Fatalf("decode start: %v (%s)", err, wStart.Body.String())
	}
	parsedAuth, err := url.Parse(start.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.expectedChallenge = parsedAuth.Query().Get("code_challenge")
	f.mu.Unlock()

	// Wrong principal same tenant callback -> 400 without hitting /token.
	beforeHits := f.tokenCalls.Load()
	if w := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/corp-oauth/callback", "tenant-a", "bob", "viewer", "", map[string]any{
		"code":  "auth-code-xyz",
		"state": start.State,
	}); w.Code != http.StatusBadRequest {
		t.Fatalf("cross-principal callback = %d, want 400 (%s)", w.Code, w.Body.String())
	}
	// Wrong tenant callback -> 404 (profile not in tenant-b) without hitting /token.
	if w := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/corp-oauth/callback", "tenant-b", "alice", "viewer", "", map[string]any{
		"code":  "auth-code-xyz",
		"state": start.State,
	}); w.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant callback = %d, want 404 (%s)", w.Code, w.Body.String())
	}
	if f.tokenCalls.Load() != beforeHits {
		t.Fatal("token endpoint called on unauthorized callback")
	}

	// Valid Alice callback succeeds, leaks zero tokens in response body, and consumes state single-use.
	wCB := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/corp-oauth/callback", "tenant-a", "alice", "viewer", "", map[string]any{
		"code":  "auth-code-xyz",
		"state": start.State,
	})
	if wCB.Code != http.StatusOK {
		t.Fatalf("valid callback = %d (%s)", wCB.Code, wCB.Body.String())
	}
	if strings.Contains(wCB.Body.String(), "SECRET_DELEGATED_") || strings.Contains(wCB.Body.String(), "super-secret-client-value") {
		t.Fatalf("callback response leaked secret/token: %s", wCB.Body.String())
	}
	// Single-use replay by Alice -> 400 without leaking secrets!
	if wReplay := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/corp-oauth/callback", "tenant-a", "alice", "viewer", "", map[string]any{
		"code":  "auth-code-xyz",
		"state": start.State,
	}); wReplay.Code != http.StatusBadRequest || strings.Contains(wReplay.Body.String(), "super-secret-client-value") {
		t.Fatalf("replayed callback = %d, want 400 without secret (%s)", wReplay.Code, wReplay.Body.String())
	}
}
