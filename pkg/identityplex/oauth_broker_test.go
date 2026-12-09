package identityplex

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
)

type testSecretResolver map[string]string

func (s testSecretResolver) Resolve(_ context.Context, tenant, ref string) (string, error) {
	v, ok := s[tenant+"/"+ref]
	if !ok {
		return "", errors.New("secret not found")
	}
	return v, nil
}

func TestIdentityPlexModuleAndDiscoveryTypes(t *testing.T) {
	m := NewModule()
	d := m.Descriptor()
	if err := d.Validate(); err != nil {
		t.Fatalf("Descriptor.Validate: %v", err)
	}
	if d.Name != "identity" || d.Version != "1.0.0" || d.ContractVersion != modules.ContractVersion {
		t.Fatalf("unexpected descriptor identity: %+v", d)
	}
	wantCaps := []string{
		"identity.resolve",
		"identity.federation.user",
		"identity.federation.agent",
		"identity.membership.directory",
		"identity.oauth.delegated",
		"identity.login.discovery",
		"identity.governance",
	}
	if strings.Join(d.Capabilities, ",") != strings.Join(wantCaps, ",") {
		t.Fatalf("capabilities = %v, want %v", d.Capabilities, wantCaps)
	}
	if strings.Join(d.APIPrefixes, ",") != "/api/v1/identity,/api/v1/iam/native" {
		t.Fatalf("api prefixes = %v", d.APIPrefixes)
	}
	if len(d.Navigation) != 1 || d.Navigation[0].Path != "/identity" || d.Navigation[0].Title != "IdentityPlex" {
		t.Fatalf("navigation = %+v", d.Navigation)
	}
	if len(d.Commands) != 1 || d.Commands[0].Name != "identity" {
		t.Fatalf("commands = %+v", d.Commands)
	}

	reg := modules.NewRegistry()
	if err := reg.Register(m); err != nil {
		t.Fatalf("registry.Register: %v", err)
	}
	rt := modules.NewRuntime(reg)
	if err := rt.Start(context.Background()); err != nil {
		t.Fatalf("runtime.Start: %v", err)
	}
	if err := rt.Ready(context.Background()); err != nil {
		t.Fatalf("runtime.Ready: %v", err)
	}
	if err := rt.Stop(context.Background()); err != nil {
		t.Fatalf("runtime.Stop: %v", err)
	}

	disc := LoginDiscovery{
		Tenant:       "tenant-a",
		HydraEnabled: true,
		Providers: []LoginProviderMethod{{
			ProviderID:            "corp-google",
			DisplayName:           "Corporate Workspace",
			Preset:                "google-workspace",
			Shape:                 ShapeGoogleWorkspace,
			Issuer:                GoogleWorkspaceIssuer,
			AuthorizationEndpoint: GoogleWorkspaceAuthEndpoint,
			TokenEndpoint:         GoogleWorkspaceTokenEndpoint,
			ClientID:              "123.apps.googleusercontent.com",
			Scopes:                []string{"openid", "email"},
			TokenUse:              "id_token",
			PKCERequired:          true,
			HostedDomain:          "example.com",
		}},
	}
	if err := disc.Validate(); err != nil {
		t.Fatalf("LoginDiscovery.Validate: %v", err)
	}
	for _, s := range []IdentityShape{
		ShapeGoogleWorkspace, ShapeGoogleWorkforceWIF, ShapeEntraID, ShapeOkta,
		ShapeOIDCJWT, ShapeIAPAssertion, ShapeWorkloadSPIFFE, ShapeDelegatedOAuth, ShapeAPIKeyToken,
	} {
		if !ValidIdentityShape(s) {
			t.Fatalf("ValidIdentityShape(%q) = false", s)
		}
	}
}

func TestNormalizeOAuthProfile(t *testing.T) {
	ws, err := NormalizeOAuthProfile("google-ws", OAuthProfile{
		Preset:            OAuthPresetGoogleWorkspace,
		ClientID:          "cid-123",
		ClientSecretRef:   "google-client-secret",
		Scopes:            []string{"openid", "email"},
		RedirectURIs:      []string{"http://127.0.0.1:8080/callback", "http://[::1]:8080/callback", "http://localhost:3000/cb", "https://console.example.com/oauth/cb"},
		PKCERequired:      true,
		HostedDomain:      "example.com",
		AccessTypeOffline: true,
	})
	if err != nil {
		t.Fatalf("NormalizeOAuthProfile google-workspace: %v", err)
	}
	if ws.AuthorizationEndpoint != GoogleWorkspaceAuthEndpoint || ws.TokenEndpoint != GoogleWorkspaceTokenEndpoint || ws.Issuer != GoogleWorkspaceIssuer {
		t.Fatalf("defaults not filled: %+v", ws)
	}

	// Reject insecure / invalid configurations.
	badCases := map[string]OAuthProfile{
		"missing pkce": {
			Preset: OAuthPresetGoogleWorkspace, ClientID: "c", RedirectURIs: []string{"https://app.example/cb"}, PKCERequired: false,
		},
		"http token endpoint": {
			Issuer: "https://idp.example", AuthorizationEndpoint: "https://idp.example/auth", TokenEndpoint: "http://127.0.0.1:8080/token",
			ClientID: "c", RedirectURIs: []string{"https://app.example/cb"}, PKCERequired: true,
		},
		"wildcard redirect": {
			Preset: OAuthPresetGoogleWorkspace, ClientID: "c", RedirectURIs: []string{"https://*.example.com/cb"}, PKCERequired: true,
		},
		"non-loopback http redirect": {
			Preset: OAuthPresetGoogleWorkspace, ClientID: "c", RedirectURIs: []string{"http://example.com/cb"}, PKCERequired: true,
		},
		"spoofed localhost redirect": {
			Preset: OAuthPresetGoogleWorkspace, ClientID: "c", RedirectURIs: []string{"http://localhost.attacker.example/cb"}, PKCERequired: true,
		},
		"non-127.0.0.1 loopback redirect": {
			Preset: OAuthPresetGoogleWorkspace, ClientID: "c", RedirectURIs: []string{"http://127.0.0.2/cb"}, PKCERequired: true,
		},
		"literal secret in client_secret_ref": {
			Preset: OAuthPresetGoogleWorkspace, ClientID: "c", ClientSecretRef: "raw/secret==value", RedirectURIs: []string{"https://app.example/cb"}, PKCERequired: true,
		},
		"hd on non-google": {
			Preset: OAuthPresetOIDC, Issuer: "https://idp.example", AuthorizationEndpoint: "https://idp.example/auth", TokenEndpoint: "https://idp.example/token",
			ClientID: "c", RedirectURIs: []string{"https://app.example/cb"}, PKCERequired: true, HostedDomain: "example.com",
		},
		"unknown preset": {
			Preset: "custom", Issuer: "https://idp.example", AuthorizationEndpoint: "https://idp.example/auth", TokenEndpoint: "https://idp.example/token",
			ClientID: "c", RedirectURIs: []string{"https://app.example/cb"}, PKCERequired: true,
		},
	}
	for name, prof := range badCases {
		if _, err := NormalizeOAuthProfile("bad-prof", prof); err == nil {
			t.Fatalf("%s: expected error, got nil", name)
		}
	}
	// With allowLoopback=true, loopback HTTP endpoints succeed.
	if _, err := NormalizeOAuthProfileWithOptions("dev-prof", OAuthProfile{
		Issuer:                "http://127.0.0.1:8080",
		AuthorizationEndpoint: "http://127.0.0.1:8080/auth",
		TokenEndpoint:         "http://127.0.0.1:8080/token",
		ClientID:              "c",
		RedirectURIs:          []string{"http://127.0.0.1:9090/cb"},
		PKCERequired:          true,
	}, true); err != nil {
		t.Fatalf("allowLoopback failed: %v", err)
	}
}

func TestOAuthBrokerPKCEFlowAndRevoke(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var expectedChallenge string
	var tokenCalls, revokeCalls int

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(400)
				return
			}
			mu.Lock()
			tokenCalls++
			wantChal := expectedChallenge
			mu.Unlock()
			if r.PostForm.Get("grant_type") != "authorization_code" ||
				r.PostForm.Get("code") != "auth-code-1" ||
				r.PostForm.Get("redirect_uri") != "http://127.0.0.1:9123/callback" ||
				r.PostForm.Get("client_id") != "client-1" ||
				r.PostForm.Get("client_secret") != "super-secret-client-val" {
				w.WriteHeader(400)
				_, _ = io.WriteString(w, `{"error":"invalid_request"}`)
				return
			}
			verifier := r.PostForm.Get("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			gotChal := base64.RawURLEncoding.EncodeToString(sum[:])
			if gotChal != wantChal || verifier == "" {
				w.WriteHeader(400)
				_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"access-tok-1","refresh_token":"refresh-tok-1","id_token":"id-tok-1","token_type":"bearer","expires_in":3600,"scope":"openid email"}`)
		case "/revoke":
			_ = r.ParseForm()
			mu.Lock()
			revokeCalls++
			mu.Unlock()
			if r.PostForm.Get("token") != "refresh-tok-1" || r.PostForm.Get("client_secret") != "super-secret-client-val" {
				w.WriteHeader(400)
				return
			}
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	store := NewMemorySessionSecretStore()
	broker, err := NewOAuthBroker(OAuthBrokerConfig{
		HTTP:     srv.Client(),
		Secrets:  testSecretResolver{"tenant-a/ws-secret": "super-secret-client-val"},
		Sessions: store,
		Clock:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewOAuthBroker: %v", err)
	}

	profile := OAuthProfile{
		ID:                    "google-ws",
		Preset:                OAuthPresetGoogleWorkspace,
		Issuer:                srv.URL,
		AuthorizationEndpoint: srv.URL + "/auth",
		TokenEndpoint:         srv.URL + "/token",
		RevocationEndpoint:    srv.URL + "/revoke",
		ClientID:              "client-1",
		ClientSecretRef:       "ws-secret",
		Scopes:                []string{"openid", "email"},
		RedirectURIs:          []string{"http://127.0.0.1:9123/callback"},
		PKCERequired:          true,
		HostedDomain:          "example.com",
		AccessTypeOffline:     true,
	}

	// Unregistered redirect URI fails closed.
	if _, err := broker.StartAuthorization(context.Background(), "tenant-a", "user-1", profile, "https://evil.example/cb"); err == nil {
		t.Fatal("unregistered redirect URI accepted")
	}

	start, err := broker.StartAuthorization(context.Background(), "tenant-a", "user-1", profile, "http://127.0.0.1:9123/callback")
	if err != nil {
		t.Fatalf("StartAuthorization: %v", err)
	}
	u, err := url.Parse(start.AuthorizationURL)
	if err != nil {
		t.Fatalf("parse AuthorizationURL: %v", err)
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" ||
		q.Get("state") != start.State || q.Get("hd") != "example.com" ||
		q.Get("access_type") != "offline" || q.Get("prompt") != "consent" {
		t.Fatalf("unexpected auth URL query: %v", q)
	}
	// Never return code_verifier in StartAuthorization output.
	startJSON, _ := json.Marshal(start)
	if strings.Contains(string(startJSON), "code_verifier") {
		t.Fatalf("StartAuthorization leaked verifier: %s", startJSON)
	}
	mu.Lock()
	expectedChallenge = q.Get("code_challenge")
	mu.Unlock()

	// Cross-principal, cross-tenant, and cross-profile state replay fail closed.
	if _, err := broker.CompleteAuthorization(context.Background(), "tenant-a", "user-2", profile, "auth-code-1", start.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("cross-principal replay: got %v, want ErrInvalidOAuthState", err)
	}
	if _, err := broker.CompleteAuthorization(context.Background(), "tenant-b", "user-1", profile, "auth-code-1", start.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("cross-tenant replay: got %v, want ErrInvalidOAuthState", err)
	}
	otherProfile := profile
	otherProfile.ID = "other-prof"
	if _, err := broker.CompleteAuthorization(context.Background(), "tenant-a", "user-1", otherProfile, "auth-code-1", start.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("cross-profile replay: got %v, want ErrInvalidOAuthState", err)
	}

	status, err := broker.CompleteAuthorization(context.Background(), "tenant-a", "user-1", profile, "auth-code-1", start.State)
	if err != nil {
		t.Fatalf("CompleteAuthorization: %v", err)
	}
	if !status.Connected || !status.HasRefreshToken || status.ProfileID != "google-ws" || !status.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("unexpected status: %+v", status)
	}

	// State is single-use: replay must fail.
	if _, err := broker.CompleteAuthorization(context.Background(), "tenant-a", "user-1", profile, "auth-code-1", start.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("reused state: got %v, want ErrInvalidOAuthState", err)
	}

	// AccessToken returns cached token without hitting /token again.
	tok, err := broker.AccessToken(context.Background(), "tenant-a", "user-1", profile)
	if err != nil || tok != "access-tok-1" {
		t.Fatalf("AccessToken: tok=%q err=%v", tok, err)
	}
	if tokenCalls != 1 {
		t.Fatalf("tokenCalls = %d, want 1", tokenCalls)
	}

	// Status reports connected, and JSON has zero tokens.
	st, err := broker.Status(context.Background(), "tenant-a", "user-1", profile)
	if err != nil || !st.Connected || !st.HasRefreshToken {
		t.Fatalf("Status: %+v %v", st, err)
	}
	stJSON, _ := json.Marshal(st)
	if strings.Contains(string(stJSON), "access-tok-1") || strings.Contains(string(stJSON), "refresh-tok-1") {
		t.Fatalf("Status leaked token: %s", stJSON)
	}

	// Revoke calls /revoke and clears stored session.
	if err := broker.Revoke(context.Background(), "tenant-a", "user-1", profile); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if revokeCalls != 1 {
		t.Fatalf("revokeCalls = %d, want 1", revokeCalls)
	}
	if _, err := broker.AccessToken(context.Background(), "tenant-a", "user-1", profile); !errors.Is(err, ErrDelegatedOAuthRequired) {
		t.Fatalf("after revoke AccessToken: got %v, want ErrDelegatedOAuthRequired", err)
	}
	st, err = broker.Status(context.Background(), "tenant-a", "user-1", profile)
	if err != nil || st.Connected {
		t.Fatalf("after revoke Status: %+v %v", st, err)
	}
}

func TestOAuthBrokerAutoRefreshSingleflightAndInvalidGrant(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	var refreshCalls atomic.Int32
	var mode atomic.Int32 // 0=ok, 1=invalid_grant
	refreshEntered := make(chan struct{}, 1)
	releaseRefresh := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		if r.PostForm.Get("grant_type") == "authorization_code" {
			_, _ = io.WriteString(w, `{"access_token":"initial-access","refresh_token":"rt-1","token_type":"Bearer","expires_in":120}`)
			return
		}
		if r.PostForm.Get("grant_type") == "refresh_token" {
			refreshCalls.Add(1)
			if mode.Load() == 1 {
				w.WriteHeader(400)
				_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"revoked token rt-1"}`)
				return
			}
			select {
			case refreshEntered <- struct{}{}:
			default:
			}
			select {
			case <-releaseRefresh:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"refreshed-access","refresh_token":"rt-2","token_type":"Bearer","expires_in":600}`)
			return
		}
		w.WriteHeader(400)
	}))
	defer srv.Close()

	store := NewMemorySessionSecretStore()
	broker, err := NewOAuthBroker(OAuthBrokerConfig{
		HTTP:     srv.Client(),
		Sessions: store,
		Clock:    clock,
	})
	if err != nil {
		t.Fatalf("NewOAuthBroker: %v", err)
	}
	profile := OAuthProfile{
		ID:                    "oidc-prof",
		Preset:                OAuthPresetOIDC,
		Issuer:                srv.URL,
		AuthorizationEndpoint: srv.URL + "/auth",
		TokenEndpoint:         srv.URL + "/token",
		ClientID:              "public-client",
		RedirectURIs:          []string{"http://localhost:8080/cb"},
		PKCERequired:          true,
	}

	// Missing session returns ErrDelegatedOAuthRequired.
	if _, err := broker.AccessToken(context.Background(), "tenant-a", "u1", profile); !errors.Is(err, ErrDelegatedOAuthRequired) {
		t.Fatalf("missing session: %v", err)
	}

	start, err := broker.StartAuthorization(context.Background(), "tenant-a", "u1", profile, "http://localhost:8080/cb")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.CompleteAuthorization(context.Background(), "tenant-a", "u1", profile, "c1", start.State); err != nil {
		t.Fatal(err)
	}

	// Advance into 60s refresh lead window (120s expiry - 70s elapsed = 50s remaining < 60s lead).
	advance(70 * time.Second)

	const workers = 20
	var started sync.WaitGroup
	started.Add(workers)
	var wg sync.WaitGroup
	tokens := make([]string, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			started.Done()
			tokens[idx], errs[idx] = broker.AccessToken(context.Background(), "tenant-a", "u1", profile)
		}(i)
	}
	started.Wait()
	<-refreshEntered
	close(releaseRefresh)
	wg.Wait()

	for i := 0; i < workers; i++ {
		if errs[i] != nil || tokens[i] != "refreshed-access" {
			t.Fatalf("worker %d: tok=%q err=%v", i, tokens[i], errs[i])
		}
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("expected singleflight 1 refresh call, got %d", got)
	}

	// Advance past refreshed expiry and return invalid_grant -> clears broken session and returns ErrDelegatedOAuthRequired.
	advance(560 * time.Second)
	mode.Store(1)
	_, err = broker.AccessToken(context.Background(), "tenant-a", "u1", profile)
	if !errors.Is(err, ErrDelegatedOAuthRequired) {
		t.Fatalf("invalid_grant: got %v, want ErrDelegatedOAuthRequired", err)
	}
	if strings.Contains(err.Error(), "rt-1") || strings.Contains(err.Error(), "rt-2") {
		t.Fatalf("error leaked refresh token: %v", err)
	}
	// Session was cleared from store.
	if _, getErr := store.Get(context.Background(), "tenant-a", SessionStoreKey("tenant-a", "u1", profile.ID)); !errors.Is(getErr, ErrSessionNotFound) {
		t.Fatalf("broken session not cleared: %v", getErr)
	}
	// Subsequent call returns ErrDelegatedOAuthRequired without hitting token endpoint.
	if _, err := broker.AccessToken(context.Background(), "tenant-a", "u1", profile); !errors.Is(err, ErrDelegatedOAuthRequired) {
		t.Fatalf("post-clear AccessToken: %v", err)
	}
	if refreshCalls.Load() != 2 {
		t.Fatalf("refreshCalls = %d, want 2", refreshCalls.Load())
	}
}

func TestOAuthBrokerRejectsRedirectsOversizedAndNonBearer(t *testing.T) {
	var mode string
	var foreignHits atomic.Int32
	foreign := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreignHits.Add(1)
	}))
	defer foreign.Close()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "redirect":
			http.Redirect(w, r, foreign.URL+"/steal", http.StatusFound)
		case "oversized":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"` + strings.Repeat("a", (1<<20)+100) + `","token_type":"Bearer","expires_in":3600}`))
		case "dpop":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"tok","token_type":"DPoP","expires_in":3600}`)
		case "echo-secret":
			body, _ := io.ReadAll(r.Body)
			w.WriteHeader(401)
			_, _ = w.Write(body)
		}
	}))
	defer srv.Close()

	broker, err := NewOAuthBroker(OAuthBrokerConfig{
		HTTP:     srv.Client(),
		Secrets:  testSecretResolver{"t/sec": "do-not-leak-client-secret"},
		Sessions: NewMemorySessionSecretStore(),
	})
	if err != nil {
		t.Fatal(err)
	}
	profile := OAuthProfile{
		ID: "p1", Issuer: srv.URL, AuthorizationEndpoint: srv.URL + "/auth", TokenEndpoint: srv.URL + "/token",
		ClientID: "c1", ClientSecretRef: "sec", RedirectURIs: []string{"https://app.example/cb"}, PKCERequired: true,
	}

	for _, tc := range []string{"redirect", "oversized", "dpop", "echo-secret"} {
		mode = tc
		start, err := broker.StartAuthorization(context.Background(), "t", "u", profile, "https://app.example/cb")
		if err != nil {
			t.Fatal(err)
		}
		_, err = broker.CompleteAuthorization(context.Background(), "t", "u", profile, "code-secret", start.State)
		if err == nil {
			t.Fatalf("%s: expected failure, got nil", tc)
		}
		if strings.Contains(err.Error(), "do-not-leak-client-secret") || strings.Contains(err.Error(), "code-secret") {
			t.Fatalf("%s: error leaked secret material: %v", tc, err)
		}
	}
	if foreignHits.Load() != 0 {
		t.Fatalf("redirect followed to foreign origin %d times", foreignHits.Load())
	}
}

func TestOAuthSecretRedactionAndSealedEnvelope(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	sess := OAuthSession{
		TenantID:      "tenant-a",
		PrincipalID:   "user-1",
		ProfileID:     "google-ws",
		Issuer:        GoogleWorkspaceIssuer,
		GrantedScopes: []string{"openid", "email"},
		ExpiresAt:     now.Add(time.Hour),
		UpdatedAt:     now,
		AccessToken:   "SECRET_ACCESS_TOKEN_XYZ",
		RefreshToken:  "SECRET_REFRESH_TOKEN_XYZ",
		IDToken:       "SECRET_ID_TOKEN_XYZ",
	}
	rawJSON, err := json.Marshal(sess)
	if err != nil {
		t.Fatal(err)
	}
	for _, rendered := range []string{
		string(rawJSON),
		fmt.Sprintf("%v", sess),
		fmt.Sprintf("%+v", sess),
		fmt.Sprintf("%#v", sess),
		fmt.Sprintf("%v", &sess),
		fmt.Sprintf("%+v", &sess),
		fmt.Sprintf("%#v", &sess),
	} {
		for _, secret := range []string{"SECRET_ACCESS_TOKEN_XYZ", "SECRET_REFRESH_TOKEN_XYZ", "SECRET_ID_TOKEN_XYZ"} {
			if strings.Contains(rendered, secret) {
				t.Fatalf("secret %s leaked in representation: %s", secret, rendered)
			}
		}
	}

	sealed, err := MarshalSealedSession(sess)
	if err != nil {
		t.Fatalf("MarshalSealedSession: %v", err)
	}
	opened, err := UnmarshalSealedSession(sealed)
	if err != nil {
		t.Fatalf("UnmarshalSealedSession: %v", err)
	}
	if opened.AccessToken != sess.AccessToken || opened.RefreshToken != sess.RefreshToken || opened.IDToken != sess.IDToken {
		t.Fatalf("sealed round-trip mismatch: %+v", opened)
	}
	env := SealedSessionEnvelope{AccessToken: "SECRET_ACCESS_TOKEN_XYZ", RefreshToken: "SECRET_REFRESH_TOKEN_XYZ"}
	if s := fmt.Sprintf("%v|%#v", env, env); strings.Contains(s, "SECRET_") {
		t.Fatalf("SealedSessionEnvelope leaked secret: %s", s)
	}

	pending := OAuthPendingState{
		State:       "SECRET_STATE_XYZ",
		Verifier:    "SECRET_VERIFIER_XYZ",
		TenantID:    "tenant-a",
		PrincipalID: "user-1",
		ProfileID:   "google-ws",
		RedirectURI: "https://app.example/cb",
	}
	pJSON, _ := json.Marshal(pending)
	for _, rendered := range []string{string(pJSON), fmt.Sprintf("%v", pending), fmt.Sprintf("%+v", pending), fmt.Sprintf("%#v", pending)} {
		if strings.Contains(rendered, "SECRET_STATE_XYZ") || strings.Contains(rendered, "SECRET_VERIFIER_XYZ") {
			t.Fatalf("pending state leaked secrets: %s", rendered)
		}
	}
}

func TestPendingStateStoreBoundsAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	store := NewPendingStateStore(10*time.Minute, 3, func() time.Time { return now })

	for i := 1; i <= 4; i++ {
		if err := store.Put(OAuthPendingState{
			State:       fmt.Sprintf("s%d", i),
			Verifier:    fmt.Sprintf("v%d", i),
			TenantID:    "t",
			PrincipalID: "u",
			ProfileID:   "p",
			RedirectURI: "https://app.example/cb",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if store.Len() != 3 {
		t.Fatalf("Len = %d, want 3", store.Len())
	}
	// s1 was evicted FIFO.
	if _, err := store.Consume("s1", "t", "u", "p"); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("evicted s1 accepted: %v", err)
	}
	// Advance past 10m TTL -> s2 expires.
	now = now.Add(10 * time.Minute)
	if _, err := store.Consume("s2", "t", "u", "p"); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("expired s2 accepted: %v", err)
	}

	// Default store honors MaxPendingStates (4096) and 10m TTL.
	def := NewPendingStateStore(0, 0, func() time.Time { return now })
	if def.maxEntries != MaxPendingStates || def.ttl != DefaultPendingStateTTL {
		t.Fatalf("default pending store = (%v, %d)", def.ttl, def.maxEntries)
	}
}

func TestOAuthBrokerNonRefreshableTokenWithinRefreshLeadAndClientPool(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var tokenCalls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokenCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"norefresh-tok","token_type":"Bearer","expires_in":180}`)
	}))
	defer srv.Close()

	broker, err := NewOAuthBroker(OAuthBrokerConfig{
		HTTP:        srv.Client(),
		Secrets:     testSecretResolver{"t/sec": "client-secret"},
		Sessions:    NewMemorySessionSecretStore(),
		RefreshLead: 5 * time.Minute,
		Clock:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	profile := OAuthProfile{
		ID: "p-norefresh", Issuer: srv.URL, AuthorizationEndpoint: srv.URL + "/auth", TokenEndpoint: srv.URL + "/token",
		ClientID: "c1", ClientSecretRef: "sec", RedirectURIs: []string{"https://app.example/cb"}, PKCERequired: true,
	}
	start, err := broker.StartAuthorization(context.Background(), "t", "u", profile, "https://app.example/cb")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broker.CompleteAuthorization(context.Background(), "t", "u", profile, "code-1", start.State); err != nil {
		t.Fatal(err)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("expected 1 code exchange call, got %d", tokenCalls.Load())
	}

	// Within RefreshLead (5m) before ExpiresAt (180s): non-refreshable token must still be returned without hitting token endpoint.
	now = now.Add(60 * time.Second)
	tok, err := broker.AccessToken(context.Background(), "t", "u", profile)
	if err != nil || tok != "norefresh-tok" {
		t.Fatalf("AccessToken within refreshLead = (%q, %v), want norefresh-tok", tok, err)
	}
	if tokenCalls.Load() != 1 {
		t.Fatalf("unexpected token endpoint call for non-refreshable token: %d", tokenCalls.Load())
	}

	// Once expired (at >= ExpiresAt), non-refreshable token must fail closed with ErrDelegatedOAuthRequired.
	now = now.Add(120 * time.Second)
	if _, err := broker.AccessToken(context.Background(), "t", "u", profile); !errors.Is(err, ErrDelegatedOAuthRequired) {
		t.Fatalf("expired non-refreshable AccessToken err = %v, want ErrDelegatedOAuthRequired", err)
	}

	// Verify bounded per-origin HTTP client pooling and Close() cleanup when HTTP == nil.
	pooled, err := NewOAuthBroker(OAuthBrokerConfig{
		Secrets:       testSecretResolver{"t/sec": "client-secret"},
		Sessions:      NewMemorySessionSecretStore(),
		AllowLoopback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	c1, clean1, err := pooled.clientForEndpoint("https://127.0.0.1:8443/token")
	if err != nil {
		t.Fatal(err)
	}
	clean1()
	c2, clean2, err := pooled.clientForEndpoint("https://127.0.0.1:8443/revoke")
	if err != nil {
		t.Fatal(err)
	}
	clean2()
	if c1 != c2 {
		t.Fatal("expected clientForEndpoint to reuse pooled *http.Client for same origin")
	}
	c3, clean3, err := pooled.clientForEndpoint("https://127.0.0.1:9443/token")
	if err != nil {
		t.Fatal(err)
	}
	clean3()
	if c3 == c1 {
		t.Fatal("expected distinct *http.Client for different origin")
	}
	pooled.clientsMu.Lock()
	poolLen := len(pooled.clients)
	pooled.clientsMu.Unlock()
	if poolLen != 2 {
		t.Fatalf("pooled clients = %d, want 2", poolLen)
	}
	pooled.Close()
	pooled.clientsMu.Lock()
	poolAfterClose := len(pooled.clients)
	pooled.clientsMu.Unlock()
	if poolAfterClose != 0 {
		t.Fatalf("expected pooled clients cleared after Close(), got %d", poolAfterClose)
	}
}
