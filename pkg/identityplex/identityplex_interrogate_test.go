package identityplex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type staticTestSecretResolver map[string]string

func (s staticTestSecretResolver) Resolve(_ context.Context, tenant, ref string) (string, error) {
	v, ok := s[tenant+"/"+ref]
	if !ok {
		return "", errors.New("secret not found")
	}
	return v, nil
}

func TestInterrogate_OAuthSecretLeakagePKCEAndStateReplay(t *testing.T) {
	now := time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	const rawClientSecret = "SUPER_SECRET_CLIENT_KEY_XYZ987"
	const upstreamErrorSecret = "LEAKED_IDP_SECRET_ABC123"
	var tokenMode atomic.Int32 // 0=success, 1=leak-error
	var tokenHits atomic.Int64

	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			tokenHits.Add(1)
			if tokenMode.Load() == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, `{"error":"invalid_client","error_description":"client_secret=%s access_token=RAW_TOK_LEAK"}`, upstreamErrorSecret)
				return
			}
			_ = r.ParseForm()
			if r.Form.Get("code_verifier") == "" || r.Form.Get("client_secret") != rawClientSecret {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"ACCESS_TOK_SENSITIVE","refresh_token":"REFRESH_TOK_SENSITIVE","id_token":"ID_TOK_SENSITIVE","token_type":"Bearer","expires_in":3600,"scope":"openid email"}`))
		case "/revoke":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer idp.Close()

	broker, err := NewOAuthBroker(OAuthBrokerConfig{
		HTTP:          idp.Client(),
		Secrets:       staticTestSecretResolver{"tenant-a/ws-secret": rawClientSecret},
		Sessions:      NewMemorySessionSecretStore(),
		PendingStates: NewPendingStateStore(5*time.Minute, 16, clock),
		Clock:         clock,
		AllowLoopback: true,
	})
	if err != nil {
		t.Fatalf("NewOAuthBroker: %v", err)
	}

	profile := OAuthProfile{
		ID:                    "google-ws",
		DisplayName:           "Corp Google",
		Issuer:                idp.URL,
		AuthorizationEndpoint: idp.URL + "/authorize",
		TokenEndpoint:         idp.URL + "/token",
		RevocationEndpoint:    idp.URL + "/revoke",
		ClientID:              "client-id-1",
		ClientSecretRef:       "ws-secret",
		Scopes:                []string{"openid", "email"},
		RedirectURIs:          []string{"https://app.example.com/oauth/cb", "http://127.0.0.1:8787/cb"},
		PKCERequired:          true,
	}

	// 1. Reject insecure/unallowlisted redirect URIs and downgrade tricks.
	badRedirects := []string{
		"",
		"http://app.example.com/oauth/cb",
		"https://evil.example.com/oauth/cb",
		"https://app.example.com/oauth/cb?extra=1",
		"https://app.example.com/oauth/cb#frag",
		"https://user:pass@app.example.com/oauth/cb",
		"http://127.0.0.1:8787/cb/extra",
		"http://127.0.0.2:8787/cb",
		"javascript:alert(1)",
	}
	for _, badURI := range badRedirects {
		if _, err := broker.StartAuthorization(context.Background(), "tenant-a", "alice", profile, badURI); err == nil {
			t.Fatalf("StartAuthorization unexpectedly accepted bad redirect_uri %q", badURI)
		}
	}

	// 2. Reject profile with pkce_required=false or insecure endpoints or inline secret refs.
	noPKCE := profile
	noPKCE.PKCERequired = false
	if _, err := NormalizeOAuthProfile("no-pkce", noPKCE); err == nil {
		t.Fatal("expected NormalizeOAuthProfile to reject pkce_required=false")
	}
	for _, badProfile := range []OAuthProfile{
		func() OAuthProfile { p := profile; p.Issuer = "http://idp.example.com"; return p }(),
		func() OAuthProfile { p := profile; p.TokenEndpoint = "http://idp.example.com/token"; return p }(),
		func() OAuthProfile { p := profile; p.ClientSecretRef = "sk-live super secret with spaces"; return p }(),
		func() OAuthProfile {
			p := profile
			p.RedirectURIs = []string{"https://app.example.com/cb#frag"}
			return p
		}(),
		func() OAuthProfile {
			p := profile
			p.RedirectURIs = []string{"http://notloopback.example/cb"}
			return p
		}(),
	} {
		if _, err := NormalizeOAuthProfile("bad-prof", badProfile); err == nil {
			t.Fatalf("expected NormalizeOAuthProfile to reject insecure profile %+v", badProfile)
		}
	}

	// 3. StartAuthorization uses S256 only and leaks no verifier or client_secret.
	start, err := broker.StartAuthorization(context.Background(), "tenant-a", "alice", profile, "https://app.example.com/oauth/cb")
	if err != nil {
		t.Fatalf("StartAuthorization: %v", err)
	}
	authURL, err := url.Parse(start.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	q := authURL.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") != start.State {
		t.Fatalf("unexpected authorization query: %v", q)
	}
	startRaw, _ := json.Marshal(start)
	if strings.Contains(string(startRaw), rawClientSecret) || strings.Contains(string(startRaw), "code_verifier") {
		t.Fatalf("StartAuthorization output leaked secret/verifier: %s", startRaw)
	}

	// 4. Cross-principal, cross-tenant, and cross-profile state replay MUST fail without hitting /token.
	if _, err := broker.CompleteAuthorization(context.Background(), "tenant-a", "bob", profile, "code-1", start.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("cross-principal CompleteAuthorization got %v, want ErrInvalidOAuthState", err)
	}
	if _, err := broker.CompleteAuthorization(context.Background(), "tenant-b", "alice", profile, "code-1", start.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("cross-tenant CompleteAuthorization got %v, want ErrInvalidOAuthState", err)
	}
	otherProf := profile
	otherProf.ID = "other-profile"
	if _, err := broker.CompleteAuthorization(context.Background(), "tenant-a", "alice", otherProf, "code-1", start.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("cross-profile CompleteAuthorization got %v, want ErrInvalidOAuthState", err)
	}
	if tokenHits.Load() != 0 {
		t.Fatalf("token endpoint hit %d times during unauthorized state replay", tokenHits.Load())
	}

	// 5. Upstream error response containing secret/token must NOT leak raw response body in error.
	startErr, err := broker.StartAuthorization(context.Background(), "tenant-a", "alice", profile, "https://app.example.com/oauth/cb")
	if err != nil {
		t.Fatal(err)
	}
	tokenMode.Store(1)
	_, err = broker.CompleteAuthorization(context.Background(), "tenant-a", "alice", profile, "bad-code", startErr.State)
	if err == nil {
		t.Fatal("expected error from upstream 400")
	}
	if strings.Contains(err.Error(), upstreamErrorSecret) || strings.Contains(err.Error(), "RAW_TOK_LEAK") {
		t.Fatalf("CompleteAuthorization error leaked upstream secret/token body: %v", err)
	}
	// Failed exchange still consumed the single-use state nonce.
	tokenMode.Store(0)
	if _, err := broker.CompleteAuthorization(context.Background(), "tenant-a", "alice", profile, "code-1", startErr.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("reused state after failed exchange got %v, want ErrInvalidOAuthState", err)
	}

	// 6. Legitimate completion succeeds, redacts tokens in JSON/String/GoString, and consumes state single-use.
	st, err := broker.CompleteAuthorization(context.Background(), "tenant-a", "alice", profile, "code-ok", start.State)
	if err != nil || !st.Connected || !st.HasRefreshToken {
		t.Fatalf("CompleteAuthorization valid failed: st=%+v err=%v", st, err)
	}
	stJSON, _ := json.Marshal(st)
	for _, secret := range []string{"ACCESS_TOK_SENSITIVE", "REFRESH_TOK_SENSITIVE", "ID_TOK_SENSITIVE", rawClientSecret} {
		if strings.Contains(string(stJSON), secret) {
			t.Fatalf("status JSON leaked %q: %s", secret, stJSON)
		}
	}
	sess := OAuthSession{
		TenantID:     "tenant-a",
		PrincipalID:  "alice",
		ProfileID:    "google-ws",
		AccessToken:  "ACCESS_TOK_SENSITIVE",
		RefreshToken: "REFRESH_TOK_SENSITIVE",
		IDToken:      "ID_TOK_SENSITIVE",
	}
	sessJSON, _ := json.Marshal(sess)
	sessFormatted := fmt.Sprintf("%s %v %#v", sessJSON, sess, sess)
	for _, secret := range []string{"ACCESS_TOK_SENSITIVE", "REFRESH_TOK_SENSITIVE", "ID_TOK_SENSITIVE"} {
		if strings.Contains(sessFormatted, secret) {
			t.Fatalf("OAuthSession formatting/JSON leaked %q: %s", secret, sessFormatted)
		}
	}
	if _, err := broker.CompleteAuthorization(context.Background(), "tenant-a", "alice", profile, "code-ok", start.State); !errors.Is(err, ErrInvalidOAuthState) {
		t.Fatalf("replay of valid state got %v, want ErrInvalidOAuthState", err)
	}

	// Cross-tenant/cross-principal Status & AccessToken must not see alice's tenant-a session.
	if _, err := broker.AccessToken(context.Background(), "tenant-b", "alice", profile); !errors.Is(err, ErrDelegatedOAuthRequired) {
		t.Fatalf("cross-tenant AccessToken got %v, want ErrDelegatedOAuthRequired", err)
	}
	if _, err := broker.AccessToken(context.Background(), "tenant-a", "bob", profile); !errors.Is(err, ErrDelegatedOAuthRequired) {
		t.Fatalf("cross-principal AccessToken got %v, want ErrDelegatedOAuthRequired", err)
	}
	bobSt, err := broker.Status(context.Background(), "tenant-a", "bob", profile)
	if err != nil || bobSt.Connected {
		t.Fatalf("cross-principal Status leaked connection: %+v err=%v", bobSt, err)
	}
}
