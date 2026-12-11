package auth

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

func TestRawBearerContextPreservation(t *testing.T) {
	exp := time.Now().UTC().Add(15 * time.Minute).Unix()
	v := NewWIFValidator(registry.NewMemoryStore(), WIFConfig{
		WorkforcePoolID: "corp-pool",
		IsWorkforce:     true,
		TrustedIssuers:  []string{"https://sts.example"},
		Verifier: verifyFunc(func(context.Context, string) (map[string]any, error) {
			return map[string]any{
				"iss": "https://sts.example",
				"sub": "alice",
				"exp": exp,
			}, nil
		}),
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer opaque-workforce-token")

	identity, ctx, err := v.ExtractIdentityWithContext(req)
	if err != nil {
		t.Fatalf("ExtractIdentityWithContext failed: %v", err)
	}
	if identity.Subject != "alice" {
		t.Fatalf("unexpected subject: %+v", identity)
	}
	tok, gotExp, ok := RawBearerFromContext(ctx)
	if !ok || tok != "opaque-workforce-token" || gotExp.Unix() != exp {
		t.Fatalf("unexpected RawBearerFromContext: tok=%q exp=%v ok=%v", tok, gotExp, ok)
	}

	// Failed verification must never populate RawBearerFromContext.
	badReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	badReq.Header.Set("Authorization", "Bearer bad-token")
	badValidator := NewWIFValidator(registry.NewMemoryStore(), WIFConfig{
		TrustedIssuers: []string{"https://sts.example"},
		Verifier: verifyFunc(func(context.Context, string) (map[string]any, error) {
			return nil, fmt.Errorf("rejected")
		}),
	})
	_, badCtx, err := badValidator.ExtractIdentityWithContext(badReq)
	if err == nil {
		t.Fatal("expected verification error")
	}
	if _, _, ok := RawBearerFromContext(badCtx); ok {
		t.Fatal("failed verification populated RawBearerFromContext")
	}

	// Unauthenticated request must never populate RawBearerFromContext.
	noTokReq := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	_, noTokCtx, err := v.ExtractIdentityWithContext(noTokReq)
	if err == nil {
		t.Fatal("expected missing token error")
	}
	if _, _, ok := RawBearerFromContext(noTokCtx); ok {
		t.Fatal("unauthenticated request populated RawBearerFromContext")
	}
}

func TestSTSIntrospectVerifierValidationAndBehavior(t *testing.T) {
	if _, err := NewSTSIntrospectVerifier(STSIntrospectConfig{
		EndpointURL: "http://sts.example.com/introspect",
	}); err == nil {
		t.Fatal("expected non-HTTPS endpoint to be rejected")
	}
	if _, err := NewSTSIntrospectVerifier(STSIntrospectConfig{
		EndpointURL:   "http://127.0.0.1:8080/introspect",
		AllowLoopback: false,
	}); err == nil {
		t.Fatal("expected loopback HTTP without AllowLoopback to be rejected")
	}

	var calls atomic.Int32
	exp := time.Now().UTC().Add(5 * time.Minute).Unix()
	iat := time.Now().UTC().Add(-time.Minute).Unix()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost {
			t.Fatalf("unexpected method %s", r.Method)
		}
		if r.Header.Get("Authorization") != "Basic Y2xpZW50OnNlY3JldA==" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		tok := r.Form.Get("token")
		w.Header().Set("Content-Type", "application/json")
		switch tok {
		case "redirect-token":
			http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
		case "inactive-token":
			fmt.Fprint(w, `{"active":false,"sub":"alice","exp":9999999999}`)
		case "expired-token":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp.example","aud":"aiplex-api","exp":%d}`, time.Now().UTC().Add(-time.Minute).Unix())
		case "wrong-aud-token":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp.example","aud":"other-aud","exp":%d}`, exp)
		case "wrong-iss-token":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://other-idp.example","aud":"aiplex-api","exp":%d}`, exp)
		case "missing-sub-token":
			fmt.Fprintf(w, `{"active":true,"iss":"https://idp.example","aud":"aiplex-api","exp":%d}`, exp)
		case "active-alice":
			fmt.Fprintf(w, `{
				"active": true,
				"sub": "alice",
				"iss": "https://idp.example",
				"aud": ["other", "aiplex-api"],
				"exp": %d,
				"iat": %d,
				"scope": "openid llm:model:r",
				"google": {"sign_in_attributes": {"groups": ["eng", "ml"]}}
			}`, exp, iat)
		default:
			fmt.Fprintf(w, `{
				"active": true,
				"sub": "svc-%s",
				"iss": "https://idp.example",
				"aud": "aiplex-api",
				"exp": %d,
				"groups": ["devs"]
			}`, tok, exp)
		}
	}))
	defer server.Close()

	verifier, err := NewSTSIntrospectVerifier(STSIntrospectConfig{
		EndpointURL:      server.URL + "/introspect",
		Issuer:           "https://idp.example",
		Audience:         "aiplex-api",
		PoolID:           "workforce-pool",
		ClientAuthHeader: "Basic Y2xpZW50OnNlY3JldA==",
		AllowLoopback:    true,
		CacheTTL:         30 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewSTSIntrospectVerifier failed: %v", err)
	}

	// Active token succeeds and is cached.
	claims, err := verifier.Verify(context.Background(), "active-alice")
	if err != nil {
		t.Fatalf("Verify active-alice failed: %v", err)
	}
	if claims["sub"] != "alice" || claims["iss"] != "https://idp.example" || claims["scope"] != "openid llm:model:r" {
		t.Fatalf("unexpected normalized claims: %+v", claims)
	}
	// Mutating returned claims must not poison cache.
	claims["sub"] = "mutated"
	claims2, err := verifier.Verify(context.Background(), "active-alice")
	if err != nil || claims2["sub"] != "alice" {
		t.Fatalf("cached claims mutated or failed: %+v err=%v", claims2, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 HTTP introspection call due to cache, got %d", calls.Load())
	}

	// Verify integration with WIFValidator.ExtractIdentityWithContext (including google.sign_in_attributes.groups).
	validator := NewWIFValidator(registry.NewMemoryStore(), WIFConfig{
		WorkforcePoolID: "workforce-pool",
		IsWorkforce:     true,
		TrustedIssuers:  []string{"https://idp.example"},
		Verifier:        verifier,
	})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer active-alice")
	ident, ctx, err := validator.ExtractIdentityWithContext(req)
	if err != nil {
		t.Fatalf("WIFValidator.ExtractIdentityWithContext failed: %v", err)
	}
	if ident.Subject != "alice" || len(ident.Groups) != 2 || ident.Groups[0] != "eng" || ident.Groups[1] != "ml" {
		t.Fatalf("unexpected identity: %+v", ident)
	}
	if rawTok, _, ok := RawBearerFromContext(ctx); !ok || rawTok != "active-alice" {
		t.Fatalf("unexpected raw bearer from context: %q ok=%v", rawTok, ok)
	}
	// Ensure RoleBinding resolution works cleanly with introspected groups.
	store := registry.NewMemoryStore()
	_ = store.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "rb-eng", Group: "eng", Provider: "https://idp.example", Role: models.RoleViewer, Scopes: []string{"llm:model:r"},
	})
	validatorWithStore := NewWIFValidator(store, WIFConfig{
		WorkforcePoolID: "workforce-pool",
		IsWorkforce:     true,
		TrustedIssuers:  []string{"https://idp.example"},
		Verifier:        verifier,
	})
	access, err := validatorWithStore.ResolveAccess(context.Background(), ident)
	if err != nil || len(access.Scopes) != 1 || access.Scopes[0] != "llm:model:r" {
		t.Fatalf("unexpected ResolveAccess: %+v err=%v", access, err)
	}

	// Fail-closed rejections and zero token leakage in errors.
	rejectTokens := []string{
		"redirect-token",
		"inactive-token",
		"expired-token",
		"wrong-aud-token",
		"wrong-iss-token",
		"missing-sub-token",
	}
	for _, bad := range rejectTokens {
		if _, err := verifier.Verify(context.Background(), bad); err == nil {
			t.Fatalf("expected token %q to be rejected", bad)
		} else if strings.Contains(err.Error(), bad) {
			t.Fatalf("error message leaked token %q: %v", bad, err)
		}
	}

	// Verify cache size stays bounded at <= 1024 entries.
	for i := 0; i < maxSTSIntrospectCacheEntries+25; i++ {
		tok := fmt.Sprintf("bulk-token-%d", i)
		c, err := verifier.Verify(context.Background(), tok)
		if err != nil || c["sub"] != "svc-"+tok {
			t.Fatalf("bulk verify %d failed: %v", i, err)
		}
	}
	verifier.mu.Lock()
	cacheLen := len(verifier.entries)
	verifier.mu.Unlock()
	if cacheLen > maxSTSIntrospectCacheEntries {
		t.Fatalf("cache size exceeded bound: %d > %d", cacheLen, maxSTSIntrospectCacheEntries)
	}
}

func TestSTSIntrospectSecurityHardening(t *testing.T) {
	// 1. Construction validation: require Issuer & Audience, reject query/userinfo/fragment/zone-ID/link-local/metadata IPs.
	badConfigs := []struct {
		name string
		cfg  STSIntrospectConfig
	}{
		{"missing issuer", STSIntrospectConfig{EndpointURL: "https://sts.example.com/introspect", Audience: "aiplex-api"}},
		{"missing audience", STSIntrospectConfig{EndpointURL: "https://sts.example.com/introspect", Issuer: "https://idp.example"}},
		{"userinfo in URL", STSIntrospectConfig{EndpointURL: "https://user:pass@sts.example.com/introspect", Issuer: "https://idp.example", Audience: "aiplex-api"}},
		{"query string in URL", STSIntrospectConfig{EndpointURL: "https://sts.example.com/introspect?secret=1", Issuer: "https://idp.example", Audience: "aiplex-api"}},
		{"fragment in URL", STSIntrospectConfig{EndpointURL: "https://sts.example.com/introspect#frag", Issuer: "https://idp.example", Audience: "aiplex-api"}},
		{"ipv6 zone id", STSIntrospectConfig{EndpointURL: "https://[fe80::1%25eth0]/introspect", Issuer: "https://idp.example", Audience: "aiplex-api", AllowLoopback: true}},
		{"metadata ip", STSIntrospectConfig{EndpointURL: "https://169.254.169.254/introspect", Issuer: "https://idp.example", Audience: "aiplex-api"}},
		{"unspecified ip", STSIntrospectConfig{EndpointURL: "https://0.0.0.0/introspect", Issuer: "https://idp.example", Audience: "aiplex-api", AllowLoopback: true}},
	}
	for _, tc := range badConfigs {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewSTSIntrospectVerifier(tc.cfg); err == nil {
				t.Fatalf("expected NewSTSIntrospectVerifier to reject %s", tc.name)
			}
		})
	}

	// Verify ambient HTTPS_PROXY is bypassed when HTTPClient is nil (endpointpolicy sets Proxy: nil).
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxySrv.Close()
	t.Setenv("HTTP_PROXY", proxySrv.URL)
	t.Setenv("HTTPS_PROXY", proxySrv.URL)

	now := time.Now().UTC()
	exp := now.Add(10 * time.Minute).Unix()
	futureNbf := now.Add(1 * time.Hour).Unix()
	futureIat := now.Add(1 * time.Hour).Unix()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		tok := r.Form.Get("token")
		w.Header().Set("Content-Type", "application/json")
		switch tok {
		case "username-only":
			fmt.Fprintf(w, `{"active":true,"username":"mutable-bob","iss":"https://idp.example","aud":"aiplex-api","exp":%d,"iat":%d}`, exp, now.Unix())
		case "future-nbf":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp.example","aud":"aiplex-api","exp":%d,"nbf":%d,"iat":%d}`, exp, futureNbf, now.Unix())
		case "future-iat":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp.example","aud":"aiplex-api","exp":%d,"iat":%d}`, exp, futureIat)
		case "exp-le-iat":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp.example","aud":"aiplex-api","exp":%d,"iat":%d}`, now.Add(time.Minute).Unix(), now.Add(2*time.Minute).Unix())
		case "valid-nbf-no-iat":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp.example","aud":"aiplex-api","exp":%d,"nbf":%d,"groups":["eng"]}`, exp, now.Add(-time.Minute).Unix())
		case "mixed-groups":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp.example","aud":"aiplex-api","exp":%d,"groups":["eng",42]}`, exp)
		default:
			fmt.Fprint(w, `{"active":false}`)
		}
	}))
	defer srv.Close()

	var clockMu sync.Mutex
	fakeNow := now
	verifier, err := NewSTSIntrospectVerifier(STSIntrospectConfig{
		EndpointURL:   srv.URL + "/introspect",
		Issuer:        "https://idp.example",
		Audience:      "aiplex-api",
		PoolID:        "workforce-pool",
		AllowLoopback: true,
		Now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return fakeNow
		},
	})
	if err != nil {
		t.Fatalf("NewSTSIntrospectVerifier failed: %v", err)
	}
	if !verifier.SupportsOpaqueTokens() {
		t.Fatal("expected SupportsOpaqueTokens() == true")
	}

	// Reject username-only (no immutable sub), future nbf, future iat, exp <= iat.
	for _, tok := range []string{"username-only", "future-nbf", "future-iat", "exp-le-iat"} {
		if _, err := verifier.Verify(context.Background(), tok); err == nil {
			t.Fatalf("expected token %q to be rejected", tok)
		}
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("endpointpolicy client used ambient HTTP_PROXY (%d hits)", proxyHits.Load())
	}

	// Token without iat gets stamped with verifiedAt and cached preserving original iat across hits,
	// includes nbf, and works cleanly with QuotaPlex PrincipalMembership.
	claims1, err := verifier.Verify(context.Background(), "valid-nbf-no-iat")
	if err != nil {
		t.Fatalf("valid-nbf-no-iat failed: %v", err)
	}
	if _, ok := claims1["nbf"]; !ok {
		t.Fatalf("expected nbf in normalized claims: %+v", claims1)
	}
	iat1, ok := claims1["iat"].(float64)
	if !ok || iat1 <= 0 {
		t.Fatalf("expected numeric float64 iat stamped when omitted, got %T %v", claims1["iat"], claims1["iat"])
	}
	clockMu.Lock()
	fakeNow = fakeNow.Add(2 * time.Second)
	clockMu.Unlock()
	claims2, err := verifier.Verify(context.Background(), "valid-nbf-no-iat")
	if err != nil {
		t.Fatalf("cached valid-nbf-no-iat failed: %v", err)
	}
	if claims2["iat"] != claims1["iat"] {
		t.Fatalf("cached hit reset verifiedAt iat: %v vs %v", claims1["iat"], claims2["iat"])
	}

	store := registry.NewMemoryStore()
	_ = store.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "rb-eng", Group: "eng", Provider: "https://idp.example", PoolID: "workforce-pool", Role: models.RoleAdmin, Scopes: []string{"llm:surface:s1:*"},
	})
	validator, err := NewWIFValidatorFromSources(store, []IdentitySource{{
		Issuer: "https://idp.example", Audience: "aiplex-api", PoolID: "workforce-pool", IsWorkforce: true, Verifier: verifier,
	}})
	if err != nil {
		t.Fatalf("NewWIFValidatorFromSources failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer valid-nbf-no-iat")
	ident, _, err := validator.ExtractIdentityWithContext(req)
	if err != nil {
		t.Fatalf("ExtractIdentityWithContext opaque token failed: %v", err)
	}
	if _, err := PrincipalMembership(ident, "t1", time.Now().UTC()); err != nil {
		t.Fatalf("PrincipalMembership failed on RFC 7662 token omitting iat: %v", err)
	}

	// Mixed-type groups must fail closed for RBAC ResolveAccess too (Groups == nil).
	reqMixed := httptest.NewRequest(http.MethodGet, "/", nil)
	reqMixed.Header.Set("Authorization", "Bearer mixed-groups")
	identMixed, _, err := validator.ExtractIdentityWithContext(reqMixed)
	if err != nil {
		t.Fatalf("ExtractIdentityWithContext mixed-groups failed: %v", err)
	}
	if len(identMixed.Groups) != 0 || identMixed.VerifiedEvidence.GroupsValid {
		t.Fatalf("expected malformed mixed groups cleared and invalid: %+v", identMixed)
	}
	accessMixed, err := validator.ResolveAccess(context.Background(), identMixed)
	if err != nil || len(accessMixed.Roles) != 0 || len(accessMixed.Scopes) != 0 {
		t.Fatalf("expected no RBAC roles/scopes from malformed groups, got %+v err=%v", accessMixed, err)
	}

	// Multiple opaque verifiers both returning active for the same token must fail closed as ambiguous.
	ambigSrv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp-1.example","aud":"aiplex-api","exp":%d}`, exp)
	}))
	defer ambigSrv1.Close()
	ambigSrv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp-2.example","aud":"aiplex-api","exp":%d}`, exp)
	}))
	defer ambigSrv2.Close()
	av1, err := NewSTSIntrospectVerifier(STSIntrospectConfig{
		EndpointURL: ambigSrv1.URL, Issuer: "https://idp-1.example", Audience: "aiplex-api", PoolID: "p1", AllowLoopback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	av2, err := NewSTSIntrospectVerifier(STSIntrospectConfig{
		EndpointURL: ambigSrv2.URL, Issuer: "https://idp-2.example", Audience: "aiplex-api", PoolID: "p2", AllowLoopback: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	multiOpaqueValidator, err := NewWIFValidatorFromSources(store, []IdentitySource{
		{Issuer: "https://idp-1.example", Audience: "aiplex-api", PoolID: "p1", Verifier: av1},
		{Issuer: "https://idp-2.example", Audience: "aiplex-api", PoolID: "p2", Verifier: av2},
	})
	if err != nil {
		t.Fatal(err)
	}
	ambigReq := httptest.NewRequest(http.MethodGet, "/", nil)
	ambigReq.Header.Set("Authorization", "Bearer shared-opaque-tok")
	if _, _, err := multiOpaqueValidator.ExtractIdentityWithContext(ambigReq); err == nil || !strings.Contains(err.Error(), "ambiguous opaque token match") {
		t.Fatalf("expected ambiguous opaque token match error, got: %v", err)
	}
}

func TestSTSIntrospectDelegatedActAndAzpPreservedAndValidated(t *testing.T) {
	exp := time.Now().UTC().Add(5 * time.Minute).Unix()
	iat := time.Now().UTC().Add(-time.Minute).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		switch r.Form.Get("token") {
		case "delegated-tok":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","email":"alice@example.com","iss":"https://idp.example","aud":"aiplex-api","exp":%d,"iat":%d,"azp":"claude-code","act":{"sub":"agent-bot"},"groups":["eng"]}`, exp, iat)
		case "bad-act-type":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp.example","aud":"aiplex-api","exp":%d,"iat":%d,"act":"agent-bot"}`, exp, iat)
		case "bad-act-empty-sub":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp.example","aud":"aiplex-api","exp":%d,"iat":%d,"act":{"sub":"  "}}`, exp, iat)
		case "bad-azp-type":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp.example","aud":"aiplex-api","exp":%d,"iat":%d,"azp":123}`, exp, iat)
		case "bad-azp-empty":
			fmt.Fprintf(w, `{"active":true,"sub":"alice","iss":"https://idp.example","aud":"aiplex-api","exp":%d,"iat":%d,"azp":" "}`, exp, iat)
		}
	}))
	defer srv.Close()

	verifier, err := NewSTSIntrospectVerifier(STSIntrospectConfig{
		EndpointURL:   srv.URL,
		Issuer:        "https://idp.example",
		Audience:      "aiplex-api",
		PoolID:        "workforce-pool",
		AllowLoopback: true,
		CacheTTL:      30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	store := registry.NewMemoryStore()
	validator, err := NewWIFValidatorFromSources(store, []IdentitySource{
		{Issuer: "https://idp.example", Audience: "aiplex-api", PoolID: "workforce-pool", IsWorkforce: true, Verifier: verifier},
	})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/ap/coding/v1/messages", nil)
	req.Header.Set("Authorization", "Bearer delegated-tok")
	identity, _, err := validator.ExtractIdentityWithContext(req)
	if err != nil {
		t.Fatalf("ExtractIdentityWithContext failed on delegated opaque token: %v", err)
	}
	if identity.Subject != "alice" || identity.ActorSubject != "agent-bot" || identity.ActorID == "" || identity.AuthorizedParty != "claude-code" {
		t.Fatalf("delegated claims lost during introspection normalization: %+v", identity)
	}
	if identity.VerifiedEvidence == nil || identity.VerifiedEvidence.ActorSubject != "agent-bot" {
		t.Fatalf("VerifiedEvidence missing ActorSubject: %+v", identity.VerifiedEvidence)
	}

	// Mutating returned nested act map must not poison cache.
	claims, err := verifier.Verify(context.Background(), "delegated-tok")
	if err != nil {
		t.Fatal(err)
	}
	claims["act"].(map[string]any)["sub"] = "mutated-actor"
	identity2, _, err := validator.ExtractIdentityWithContext(req)
	if err != nil || identity2.ActorSubject != "agent-bot" {
		t.Fatalf("introspection cache mutated actor subject: %+v err=%v", identity2, err)
	}

	// Malformed act and azp claims must fail closed.
	for _, bad := range []string{"bad-act-type", "bad-act-empty-sub", "bad-azp-type", "bad-azp-empty"} {
		badReq := httptest.NewRequest(http.MethodGet, "/ap/coding/v1/messages", nil)
		badReq.Header.Set("Authorization", "Bearer "+bad)
		if _, _, err := validator.ExtractIdentityWithContext(badReq); err == nil {
			t.Fatalf("expected %s to fail closed", bad)
		}
	}
}
