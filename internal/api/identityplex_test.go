package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/userfederation"
)

type identityPlexTestSecrets map[string]string

func (s identityPlexTestSecrets) Resolve(_ context.Context, tenant, ref string) (string, error) {
	v, ok := s[tenant+"/"+ref]
	if !ok {
		return "", errors.New("secret not found")
	}
	return v, nil
}

type identityPlexFixture struct {
	handler           *IdentityPlexHandler
	router            http.Handler
	store             *resources.MemoryStore
	broker            *identityplex.OAuthBroker
	idp               *httptest.Server
	tokenCalls        atomic.Int32
	revokeCalls       atomic.Int32
	mu                sync.Mutex
	expectedChallenge string
	listProvidersErr  error
	providers         map[string][]userfederation.Provider
}

func newIdentityPlexFixture(t *testing.T, development bool) *identityPlexFixture {
	t.Helper()
	f := &identityPlexFixture{
		store:     resources.NewMemoryStore(),
		providers: map[string][]userfederation.Provider{},
	}
	f.idp = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.tokenCalls.Add(1)
			f.mu.Lock()
			wantChallenge := f.expectedChallenge
			f.mu.Unlock()
			if r.PostForm.Get("grant_type") != "authorization_code" ||
				r.PostForm.Get("code") != "auth-code-xyz" ||
				r.PostForm.Get("client_id") != "cid-google-ws" ||
				r.PostForm.Get("client_secret") != "super-secret-client-value" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_request"}`)
				return
			}
			verifier := r.PostForm.Get("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
			if verifier == "" || gotChallenge != wantChallenge {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"SECRET_DELEGATED_ACCESS_TOK","refresh_token":"SECRET_DELEGATED_REFRESH_TOK","id_token":"SECRET_DELEGATED_ID_TOK","token_type":"Bearer","expires_in":3600,"scope":"openid email"}`)
		case "/revoke":
			_ = r.ParseForm()
			f.revokeCalls.Add(1)
			if r.PostForm.Get("token") != "SECRET_DELEGATED_REFRESH_TOK" || r.PostForm.Get("client_secret") != "super-secret-client-value" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.idp.Close)

	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	broker, err := identityplex.NewOAuthBroker(identityplex.OAuthBrokerConfig{
		HTTP:          f.idp.Client(),
		Secrets:       identityPlexTestSecrets{"tenant-a/ws-client-secret": "super-secret-client-value"},
		Sessions:      identityplex.NewMemorySessionSecretStore(),
		Clock:         func() time.Time { return now },
		AllowLoopback: development,
	})
	if err != nil {
		t.Fatalf("NewOAuthBroker: %v", err)
	}
	f.broker = broker

	f.handler = &IdentityPlexHandler{
		Store:         f.store,
		Broker:        broker,
		Development:   development,
		DefaultTenant: "tenant-a",
		HydraEnabled:  true,
		Tenant: func(r *http.Request) (string, error) {
			tVal := r.Header.Get("X-Test-Tenant")
			if tVal == "" {
				return "", errors.New("missing tenant")
			}
			return tVal, nil
		},
		ListUserProviders: func(_ context.Context, tenant string) ([]userfederation.Provider, error) {
			if f.listProvidersErr != nil {
				return nil, f.listProvidersErr
			}
			return append([]userfederation.Provider(nil), f.providers[tenant]...), nil
		},
	}

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := context.WithValue(req.Context(), keyRequestID, "req-test-1")
			principal := req.Header.Get("X-Test-Principal")
			role := req.Header.Get("X-Test-Role")
			actor := req.Header.Get("X-Test-Actor")
			if req.Header.Get("X-Test-Auth") == "1" {
				identity := models.WIFIdentity{
					PrincipalID: principal,
					Subject:     principal,
					ActorID:     actor,
				}
				var roles []models.IAMRole
				if role != "" {
					roles = []models.IAMRole{models.IAMRole(role)}
				}
				ctx = context.WithValue(ctx, keyWIFIdentity, &identity)
				ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{Identity: identity, Roles: roles})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	f.handler.MountRoot(r)
	r.Route("/api/v1", func(r chi.Router) {
		f.handler.MountAPI(r)
	})
	f.router = r
	return f
}

func (f *identityPlexFixture) do(method, path, tenant, principal, role, ifMatch string, body any) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			reader = strings.NewReader(v)
		default:
			raw, _ := json.Marshal(v)
			reader = strings.NewReader(string(raw))
		}
	}
	req := httptest.NewRequest(method, path, reader)
	if tenant != "" {
		req.Header.Set("X-Test-Tenant", tenant)
	}
	if principal != "" || role != "" {
		req.Header.Set("X-Test-Auth", "1")
		req.Header.Set("X-Test-Principal", principal)
		req.Header.Set("X-Test-Role", role)
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func TestIdentityPlexDiscoveryPublicAndSecretFree(t *testing.T) {
	f := newIdentityPlexFixture(t, false)
	f.handler.DeviceEndpoint = "https://auth.example.com/oauth2/device/auth"

	f.providers["tenant-a"] = []userfederation.Provider{
		{
			ID:          "corp-google",
			Preset:      userfederation.PresetGoogleWorkspace,
			DisplayName: "Corp Google",
			Trust: userfederation.Trust{
				Issuer:         "https://accounts.google.com",
				JWKSURL:        "https://www.googleapis.com/oauth2/v3/certs",
				Audience:       "web-cid.apps.googleusercontent.com",
				SubjectClaim:   "sub",
				RequiredClaims: map[string]string{"hd": "acme.example.com"},
				GroupsFrom:     userfederation.GroupsFromMembershipAuthority,
			},
			Login: userfederation.GoogleWorkspaceDefaultLogin("web-cid.apps.googleusercontent.com"),
		},
		{
			ID:       "disabled-prov",
			Preset:   userfederation.PresetOIDC,
			Disabled: true,
			Trust: userfederation.Trust{
				Issuer:       "https://disabled.example.com",
				Audience:     "disabled-aud",
				SubjectClaim: "sub",
			},
			Login: &userfederation.LoginConfig{
				Enabled:               true,
				AuthorizationEndpoint: "https://disabled.example.com/auth",
				TokenEndpoint:         "https://disabled.example.com/token",
				ClientID:              "disabled-cid",
				Scopes:                []string{"openid"},
				TokenUse:              "id_token",
				PKCERequired:          true,
			},
		},
		{
			ID:     "verify-only-prov",
			Preset: userfederation.PresetOIDC,
			Trust: userfederation.Trust{
				Issuer:       "https://verifyonly.example.com",
				Audience:     "vo-aud",
				SubjectClaim: "sub",
			},
		},
	}

	// Store an OAuthProfile with a client_secret_ref in tenant-a.
	profSpec, _ := json.Marshal(identityplex.OAuthProfile{
		ID:                    "drive-oauth",
		DisplayName:           "Google Drive Delegated",
		Preset:                identityplex.OAuthPresetGoogleWorkspace,
		Issuer:                f.idp.URL,
		AuthorizationEndpoint: f.idp.URL + "/auth",
		TokenEndpoint:         f.idp.URL + "/token",
		ClientID:              "cid-google-ws",
		ClientSecretRef:       "ws-client-secret",
		Scopes:                []string{"https://www.googleapis.com/auth/drive.readonly"},
		RedirectURIs:          []string{"http://127.0.0.1:9123/callback"},
		PKCERequired:          true,
		HostedDomain:          "acme.example.com",
	})
	if _, err := f.store.Put(context.Background(), resources.Record{
		TenantID: "tenant-a",
		Kind:     identityplex.KindOAuthProfile,
		ID:       "drive-oauth",
		Spec:     profSpec,
	}, 0); err != nil {
		t.Fatal(err)
	}

	// Unauthenticated public request succeeds using DefaultTenant.
	w := f.do(http.MethodGet, "/.well-known/aiplex-auth", "", "", "", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("discovery status=%d body=%s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", w.Header().Get("Cache-Control"))
	}
	rawBody := w.Body.String()
	for _, forbidden := range []string{"client_secret_ref", "ws-client-secret", "super-secret-client-value"} {
		if strings.Contains(rawBody, forbidden) {
			t.Fatalf("discovery leaked %q in body: %s", forbidden, rawBody)
		}
	}

	var disc identityplex.LoginDiscovery
	if err := json.Unmarshal(w.Body.Bytes(), &disc); err != nil {
		t.Fatalf("unmarshal discovery: %v", err)
	}
	if disc.Tenant != "tenant-a" || !disc.HydraEnabled || disc.DeviceEndpoint != "https://auth.example.com/oauth2/device/auth" {
		t.Fatalf("unexpected discovery header: %+v", disc)
	}
	if len(disc.Providers) != 2 {
		t.Fatalf("expected 2 providers (corp-google + drive-oauth), got %d: %+v", len(disc.Providers), disc.Providers)
	}
	if disc.Providers[0].ProviderID != "corp-google" || disc.Providers[0].Shape != identityplex.ShapeGoogleWorkspace || disc.Providers[0].HostedDomain != "acme.example.com" || !disc.Providers[0].PKCERequired || disc.Providers[0].TokenUse != "id_token" {
		t.Fatalf("unexpected corp-google discovery entry: %+v", disc.Providers[0])
	}
	if disc.Providers[1].ProviderID != "drive-oauth" || disc.Providers[1].Shape != identityplex.ShapeDelegatedOAuth || disc.Providers[1].TokenUse != "delegated_oauth" || !disc.Providers[1].PKCERequired {
		t.Fatalf("unexpected drive-oauth discovery entry: %+v", disc.Providers[1])
	}

	// Explicit ?tenant= query resolves another tenant; invalid ?tenant= fails closed 400.
	wOther := f.do(http.MethodGet, "/.well-known/aiplex-auth?tenant=tenant-b", "", "", "", "", nil)
	if wOther.Code != http.StatusOK {
		t.Fatalf("tenant-b discovery=%d %s", wOther.Code, wOther.Body.String())
	}
	var discB identityplex.LoginDiscovery
	_ = json.Unmarshal(wOther.Body.Bytes(), &discB)
	if discB.Tenant != "tenant-b" || len(discB.Providers) != 0 {
		t.Fatalf("expected empty providers for tenant-b, got %+v", discB)
	}

	for _, bad := range []string{"?tenant=", "?tenant=../etc", "?tenant=BadUpper", "?tenant=a&tenant=b", "?tenant=__platform__"} {
		wb := f.do(http.MethodGet, "/.well-known/aiplex-auth"+bad, "", "", "", "", nil)
		if wb.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d %s", bad, wb.Code, wb.Body.String())
		}
	}

	// Internal provider store outage returns safe 503 without leaking internal error text.
	f.listProvidersErr = errors.New("db password=secret-dsn failed")
	wErr := f.do(http.MethodGet, "/.well-known/aiplex-auth", "", "", "", "", nil)
	if wErr.Code != http.StatusServiceUnavailable || strings.Contains(wErr.Body.String(), "secret-dsn") {
		t.Fatalf("expected sanitized 503 on outage, got %d %s", wErr.Code, wErr.Body.String())
	}
	f.listProvidersErr = nil

	// Without DefaultTenant and !Development, missing ?tenant= fails closed 400; with Development=true defaults to "development".
	f.handler.DefaultTenant = ""
	if wMissing := f.do(http.MethodGet, "/.well-known/aiplex-auth", "", "", "", "", nil); wMissing.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when no tenant and !Development, got %d", wMissing.Code)
	}
	f.handler.Development = true
	wDev := f.do(http.MethodGet, "/.well-known/aiplex-auth", "", "", "", "", nil)
	if wDev.Code != http.StatusOK {
		t.Fatalf("expected 200 in development mode, got %d %s", wDev.Code, wDev.Body.String())
	}
	var discDev identityplex.LoginDiscovery
	_ = json.Unmarshal(wDev.Body.Bytes(), &discDev)
	if discDev.Tenant != "development" {
		t.Fatalf("expected tenant=development, got %q", discDev.Tenant)
	}
}

func TestIdentityPlexProfileRBACAndConcurrency(t *testing.T) {
	f := newIdentityPlexFixture(t, false)
	validProfile := identityplex.OAuthProfile{
		Preset:                identityplex.OAuthPresetGoogleWorkspace,
		DisplayName:           "Workspace Drive",
		Issuer:                f.idp.URL,
		AuthorizationEndpoint: f.idp.URL + "/auth",
		TokenEndpoint:         f.idp.URL + "/token",
		ClientID:              "cid-google-ws",
		ClientSecretRef:       "ws-client-secret",
		Scopes:                []string{"openid", "email"},
		RedirectURIs:          []string{"http://127.0.0.1:9123/callback"},
		PKCERequired:          true,
		HostedDomain:          "acme.example.com",
		AccessTypeOffline:     true,
	}

	// Unauthenticated requests fail closed with 401 across all API endpoints.
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/identity/oauth-profiles", ""},
		{http.MethodGet, "/api/v1/identity/oauth-profiles/google-ws", ""},
		{http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", "{}"},
		{http.MethodDelete, "/api/v1/identity/oauth-profiles/google-ws", ""},
		{http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/authorize", "{}"},
		{http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/callback", `{"code":"c","state":"s"}`},
		{http.MethodGet, "/api/v1/identity/oauth-profiles/google-ws/status", ""},
		{http.MethodDelete, "/api/v1/identity/oauth-profiles/google-ws/session", ""},
	} {
		w := f.do(tc.method, tc.path, "tenant-a", "", "", "", tc.body)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauthenticated = %d, want 401 (%s)", tc.method, tc.path, w.Code, w.Body.String())
		}
	}

	// Viewer cannot read or write OAuth profiles; deployer can read but cannot write.
	if w := f.do(http.MethodGet, "/api/v1/identity/oauth-profiles", "tenant-a", "u1", "viewer", "", nil); w.Code != http.StatusForbidden {
		t.Fatalf("viewer list = %d, want 403", w.Code)
	}
	if w := f.do(http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "u1", "deployer", "", validProfile); w.Code != http.StatusForbidden {
		t.Fatalf("deployer put = %d, want 403", w.Code)
	}
	if w := f.do(http.MethodDelete, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "u1", "deployer", `"1"`, nil); w.Code != http.StatusForbidden {
		t.Fatalf("deployer delete = %d, want 403", w.Code)
	}

	// Delegated actor with admin role cannot administer OAuth profiles.
	actorReq := httptest.NewRequest(http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", strings.NewReader(`{}`))
	actorReq.Header.Set("X-Test-Tenant", "tenant-a")
	actorReq.Header.Set("X-Test-Auth", "1")
	actorReq.Header.Set("X-Test-Principal", "u1")
	actorReq.Header.Set("X-Test-Role", "admin")
	actorReq.Header.Set("X-Test-Actor", "agent-1")
	actorW := httptest.NewRecorder()
	f.router.ServeHTTP(actorW, actorReq)
	if actorW.Code != http.StatusForbidden {
		t.Fatalf("delegated actor put = %d, want 403", actorW.Code)
	}

	// Reject unknown fields, mismatched ID, literal secret in client_secret_ref, missing PKCE.
	if w := f.do(http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", "", `{"client_id":"c","client_secret":"raw-secret","redirect_uris":["http://127.0.0.1:9000/cb"],"pkce_required":true}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown field client_secret = %d, want 400 (%s)", w.Code, w.Body.String())
	}
	mismatched := validProfile
	mismatched.ID = "other-id"
	if w := f.do(http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", "", mismatched); w.Code != http.StatusBadRequest {
		t.Fatalf("mismatched id = %d, want 400", w.Code)
	}
	badSecretRef := validProfile
	badSecretRef.ClientSecretRef = "raw/secret==leak"
	if w := f.do(http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", "", badSecretRef); w.Code != http.StatusBadRequest {
		t.Fatalf("literal secret ref = %d, want 400", w.Code)
	}

	// Admin creates profile (201 + ETag "1").
	wCreate := f.do(http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", "", validProfile)
	if wCreate.Code != http.StatusCreated || wCreate.Header().Get("ETag") != `"1"` {
		t.Fatalf("admin create = %d etag=%q body=%s", wCreate.Code, wCreate.Header().Get("ETag"), wCreate.Body.String())
	}

	// Deployer can list and get, preserving client_secret_ref and returning ETag.
	wList := f.do(http.MethodGet, "/api/v1/identity/oauth-profiles", "tenant-a", "dep-1", "deployer", "", nil)
	if wList.Code != http.StatusOK || !strings.Contains(wList.Body.String(), `"ws-client-secret"`) {
		t.Fatalf("deployer list = %d body=%s", wList.Code, wList.Body.String())
	}
	wGet := f.do(http.MethodGet, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "dep-1", "deployer", "", nil)
	if wGet.Code != http.StatusOK || wGet.Header().Get("ETag") != `"1"` {
		t.Fatalf("deployer get = %d etag=%q body=%s", wGet.Code, wGet.Header().Get("ETag"), wGet.Body.String())
	}
	var gotRec resources.Record
	if err := json.Unmarshal(wGet.Body.Bytes(), &gotRec); err != nil || gotRec.ID != "google-ws" || gotRec.Revision != 1 {
		t.Fatalf("unexpected get record: %+v err=%v", gotRec, err)
	}

	// Cross-tenant read returns 404.
	if wCross := f.do(http.MethodGet, "/api/v1/identity/oauth-profiles/google-ws", "tenant-b", "admin-b", "admin", "", nil); wCross.Code != http.StatusNotFound {
		t.Fatalf("cross-tenant get = %d, want 404", wCross.Code)
	}

	// Duplicate create without If-Match conflicts; stale If-Match conflicts; matching If-Match updates.
	if wDup := f.do(http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", "", validProfile); wDup.Code != http.StatusConflict {
		t.Fatalf("recreate without If-Match = %d, want 409", wDup.Code)
	}
	if wStale := f.do(http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", `"99"`, validProfile); wStale.Code != http.StatusConflict {
		t.Fatalf("stale If-Match = %d, want 409", wStale.Code)
	}
	updated := validProfile
	updated.DisplayName = "Workspace Drive v2"
	wUpd := f.do(http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", `"1"`, updated)
	if wUpd.Code != http.StatusOK || wUpd.Header().Get("ETag") != `"2"` {
		t.Fatalf("admin update = %d etag=%q body=%s", wUpd.Code, wUpd.Header().Get("ETag"), wUpd.Body.String())
	}

	// Delete enforces If-Match.
	if wNoIfMatch := f.do(http.MethodDelete, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", "", nil); wNoIfMatch.Code != http.StatusPreconditionRequired {
		t.Fatalf("delete without If-Match = %d, want 428", wNoIfMatch.Code)
	}
	if wBadIfMatch := f.do(http.MethodDelete, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", "*", nil); wBadIfMatch.Code != http.StatusBadRequest {
		t.Fatalf("delete with wildcard If-Match = %d, want 400", wBadIfMatch.Code)
	}
	if wWrongRev := f.do(http.MethodDelete, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", `"1"`, nil); wWrongRev.Code != http.StatusConflict {
		t.Fatalf("delete with stale If-Match = %d, want 409", wWrongRev.Code)
	}
	if wDel := f.do(http.MethodDelete, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", `"2"`, nil); wDel.Code != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204 (%s)", wDel.Code, wDel.Body.String())
	}
	if wAfterDel := f.do(http.MethodGet, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", "", nil); wAfterDel.Code != http.StatusNotFound {
		t.Fatalf("get after delete = %d, want 404", wAfterDel.Code)
	}
}

func TestIdentityPlexDelegatedOAuthFlowIsolationAndNoTokenLeak(t *testing.T) {
	f := newIdentityPlexFixture(t, false)
	prof := identityplex.OAuthProfile{
		Preset:                identityplex.OAuthPresetGoogleWorkspace,
		Issuer:                f.idp.URL,
		AuthorizationEndpoint: f.idp.URL + "/auth",
		TokenEndpoint:         f.idp.URL + "/token",
		RevocationEndpoint:    f.idp.URL + "/revoke",
		ClientID:              "cid-google-ws",
		ClientSecretRef:       "ws-client-secret",
		Scopes:                []string{"openid", "email"},
		RedirectURIs:          []string{"http://127.0.0.1:9123/callback"},
		PKCERequired:          true,
		HostedDomain:          "acme.example.com",
		AccessTypeOffline:     true,
	}
	if w := f.do(http.MethodPut, "/api/v1/identity/oauth-profiles/google-ws", "tenant-a", "admin-1", "admin", "", prof); w.Code != http.StatusCreated {
		t.Fatalf("create profile = %d %s", w.Code, w.Body.String())
	}

	// Reject body spoofing of tenant_id / principal_id / access_token.
	if w := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/authorize", "tenant-a", "principal-alice", "viewer", "", `{"tenant_id":"tenant-b","redirect_uri":"http://127.0.0.1:9123/callback"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on body tenant_id, got %d", w.Code)
	}
	if w := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/authorize", "tenant-a", "principal-alice", "viewer", "", `{"principal_id":"principal-bob"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on body principal_id, got %d", w.Code)
	}
	if w := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/callback", "tenant-a", "principal-alice", "viewer", "", `{"code":"c","state":"s","access_token":"evil"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on body access_token, got %d", w.Code)
	}

	// Empty principal fails closed 401.
	if w := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/authorize", "tenant-a", "", "viewer", "", `{}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on empty principal_id, got %d", w.Code)
	}

	// Unregistered redirect URI fails closed 400.
	if w := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/authorize", "tenant-a", "principal-alice", "viewer", "", `{"redirect_uri":"https://evil.example/cb"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unregistered redirect_uri, got %d", w.Code)
	}

	// Cross-tenant profile lookup fails closed 404.
	if w := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/authorize", "tenant-b", "principal-alice", "viewer", "", `{}`); w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for cross-tenant authorize, got %d", w.Code)
	}

	// Start authorization for principal-alice (with empty body -> single registered redirect_uri).
	wStart := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/authorize", "tenant-a", "principal-alice", "viewer", "", `{}`)
	if wStart.Code != http.StatusOK {
		t.Fatalf("authorize = %d %s", wStart.Code, wStart.Body.String())
	}
	if wStart.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", wStart.Header().Get("Cache-Control"))
	}
	if strings.Contains(wStart.Body.String(), "code_verifier") {
		t.Fatalf("authorize leaked code_verifier: %s", wStart.Body.String())
	}
	var startResp OAuthAuthorizationStartResponse
	if err := json.Unmarshal(wStart.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode startResp: %v", err)
	}
	if startResp.State == "" || startResp.RedirectURI != "http://127.0.0.1:9123/callback" {
		t.Fatalf("unexpected startResp: %+v", startResp)
	}
	authURL, err := url.Parse(startResp.AuthorizationURL)
	if err != nil {
		t.Fatalf("parse authorization_url: %v", err)
	}
	q := authURL.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") != startResp.State || q.Get("hd") != "acme.example.com" {
		t.Fatalf("unexpected authURL query: %v", q)
	}
	f.mu.Lock()
	f.expectedChallenge = q.Get("code_challenge")
	f.mu.Unlock()

	// Wrong principal attempting callback with Alice's state is rejected (CSRF protection).
	wWrongPrincipal := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/callback", "tenant-a", "principal-bob", "viewer", "", map[string]string{
		"code":  "auth-code-xyz",
		"state": startResp.State,
	})
	if wWrongPrincipal.Code != http.StatusBadRequest {
		t.Fatalf("wrong principal callback = %d, want 400 (%s)", wWrongPrincipal.Code, wWrongPrincipal.Body.String())
	}
	if f.tokenCalls.Load() != 0 {
		t.Fatalf("token endpoint called on wrong-principal CSRF attempt")
	}

	// Alice completes callback; verifies PKCE S256 and secret resolution without leaking tokens.
	wCb := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/callback", "tenant-a", "principal-alice", "viewer", "", map[string]string{
		"code":  "auth-code-xyz",
		"state": startResp.State,
	})
	if wCb.Code != http.StatusOK {
		t.Fatalf("callback = %d %s", wCb.Code, wCb.Body.String())
	}
	if wCb.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on callback, got %q", wCb.Header().Get("Cache-Control"))
	}
	for _, secret := range []string{"SECRET_DELEGATED_ACCESS_TOK", "SECRET_DELEGATED_REFRESH_TOK", "SECRET_DELEGATED_ID_TOK", "super-secret-client-value"} {
		if strings.Contains(wCb.Body.String(), secret) {
			t.Fatalf("callback leaked %q: %s", secret, wCb.Body.String())
		}
	}
	var cbStatus identityplex.OAuthSessionStatus
	if err := json.Unmarshal(wCb.Body.Bytes(), &cbStatus); err != nil || !cbStatus.Connected || !cbStatus.HasRefreshToken || cbStatus.ProfileID != "google-ws" {
		t.Fatalf("unexpected callback status: %+v err=%v", cbStatus, err)
	}

	// State replay fails closed.
	if wReplay := f.do(http.MethodPost, "/api/v1/identity/oauth-profiles/google-ws/callback", "tenant-a", "principal-alice", "viewer", "", map[string]string{
		"code":  "auth-code-xyz",
		"state": startResp.State,
	}); wReplay.Code != http.StatusBadRequest {
		t.Fatalf("state replay = %d, want 400", wReplay.Code)
	}

	// Status for Alice is connected; status for Bob is NOT connected.
	wAliceStatus := f.do(http.MethodGet, "/api/v1/identity/oauth-profiles/google-ws/status", "tenant-a", "principal-alice", "viewer", "", nil)
	if wAliceStatus.Code != http.StatusOK {
		t.Fatalf("alice status = %d %s", wAliceStatus.Code, wAliceStatus.Body.String())
	}
	for _, secret := range []string{"SECRET_DELEGATED_ACCESS_TOK", "SECRET_DELEGATED_REFRESH_TOK", "SECRET_DELEGATED_ID_TOK"} {
		if strings.Contains(wAliceStatus.Body.String(), secret) {
			t.Fatalf("status leaked %q: %s", secret, wAliceStatus.Body.String())
		}
	}
	var aliceSt, bobSt identityplex.OAuthSessionStatus
	_ = json.Unmarshal(wAliceStatus.Body.Bytes(), &aliceSt)
	if !aliceSt.Connected || !aliceSt.HasRefreshToken {
		t.Fatalf("expected Alice connected, got %+v", aliceSt)
	}

	wBobStatus := f.do(http.MethodGet, "/api/v1/identity/oauth-profiles/google-ws/status", "tenant-a", "principal-bob", "viewer", "", nil)
	_ = json.Unmarshal(wBobStatus.Body.Bytes(), &bobSt)
	if bobSt.Connected {
		t.Fatalf("expected Bob NOT connected, got %+v", bobSt)
	}

	// Revoke Alice's session.
	wRevoke := f.do(http.MethodDelete, "/api/v1/identity/oauth-profiles/google-ws/session", "tenant-a", "principal-alice", "viewer", "", nil)
	if wRevoke.Code != http.StatusNoContent || f.revokeCalls.Load() != 1 {
		t.Fatalf("revoke = %d revokeCalls=%d body=%s", wRevoke.Code, f.revokeCalls.Load(), wRevoke.Body.String())
	}
	wAliceAfter := f.do(http.MethodGet, "/api/v1/identity/oauth-profiles/google-ws/status", "tenant-a", "principal-alice", "viewer", "", nil)
	var afterSt identityplex.OAuthSessionStatus
	_ = json.Unmarshal(wAliceAfter.Body.Bytes(), &afterSt)
	if afterSt.Connected {
		t.Fatalf("expected Alice disconnected after revoke, got %+v", afterSt)
	}

	// Development mode allows loopback HTTP endpoints when creating profiles.
	fDev := newIdentityPlexFixture(t, true)
	devProf := identityplex.OAuthProfile{
		Issuer:                "http://127.0.0.1:8080",
		AuthorizationEndpoint: "http://127.0.0.1:8080/auth",
		TokenEndpoint:         "http://127.0.0.1:8080/token",
		ClientID:              "dev-cid",
		RedirectURIs:          []string{"http://127.0.0.1:9123/callback"},
		PKCERequired:          true,
	}
	if w := fDev.do(http.MethodPut, "/api/v1/identity/oauth-profiles/dev-oidc", "tenant-a", "", "", "", devProf); w.Code != http.StatusCreated {
		t.Fatalf("dev create with loopback HTTP = %d %s", w.Code, w.Body.String())
	}
	if w := f.do(http.MethodPut, "/api/v1/identity/oauth-profiles/dev-oidc", "tenant-a", "admin-1", "admin", "", devProf); w.Code != http.StatusBadRequest {
		t.Fatalf("prod create with loopback HTTP = %d, want 400", w.Code)
	}
}

// A profile saved in development mode can have endpoints that the server refuses
// outside of it. An administrator still sees it, and can correct or delete it.
func TestUnusableOAuthProfileIsShown(t *testing.T) {
	const path = "/api/v1/identity/oauth-profiles"
	profile := identityplex.OAuthProfile{
		Issuer:                "http://127.0.0.1:9000",
		AuthorizationEndpoint: "http://127.0.0.1:9000/auth",
		TokenEndpoint:         "http://127.0.0.1:9000/token",
		ClientID:              "local",
		RedirectURIs:          []string{"http://127.0.0.1:9123/callback"},
		PKCERequired:          true,
	}
	dev, f := newIdentityPlexFixture(t, true), newIdentityPlexFixture(t, false)
	if w := dev.do(http.MethodPut, path+"/local-idp", "tenant-a", "admin-1", "admin", "", profile); w.Code != http.StatusCreated {
		t.Fatalf("save in development mode: %d %s", w.Code, w.Body)
	}
	stored, err := dev.store.Get(t.Context(), "tenant-a", identityplex.KindOAuthProfile, "local-idp")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Put(t.Context(), stored, 0); err != nil {
		t.Fatal(err)
	}

	list := f.do(http.MethodGet, path, "tenant-a", "dep-1", "deployer", "", nil)
	var listed []resources.Record
	if err := json.Unmarshal(list.Body.Bytes(), &listed); err != nil || len(listed) != 1 || string(listed[0].Spec) != string(stored.Spec) {
		t.Errorf("list: %d %s", list.Code, list.Body)
	}
	if w := f.do(http.MethodGet, path+"/local-idp", "tenant-a", "dep-1", "deployer", "", nil); w.Code != http.StatusOK || w.Header().Get("ETag") != `"1"` {
		t.Errorf("get: %d %s", w.Code, w.Body)
	}
	authorize := map[string]string{"redirect_uri": profile.RedirectURIs[0]}
	if w := f.do(http.MethodPost, path+"/local-idp/authorize", "tenant-a", "alice", "viewer", "", authorize); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "OAUTH_PROFILE_INVALID") {
		t.Errorf("authorize: %d %s", w.Code, w.Body)
	}

	profile.Issuer, profile.AuthorizationEndpoint, profile.TokenEndpoint = f.idp.URL, f.idp.URL+"/auth", f.idp.URL+"/token"
	if w := f.do(http.MethodPut, path+"/local-idp", "tenant-a", "admin-1", "admin", `"1"`, profile); w.Code != http.StatusOK {
		t.Errorf("correct: %d %s", w.Code, w.Body)
	}
	if w := f.do(http.MethodPost, path+"/local-idp/authorize", "tenant-a", "alice", "viewer", "", authorize); w.Code != http.StatusOK {
		t.Errorf("authorize with the corrected profile: %d %s", w.Code, w.Body)
	}
}
