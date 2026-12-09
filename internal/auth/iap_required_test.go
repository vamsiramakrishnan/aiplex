package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

const requiredIAPAudience = "/projects/123/global/backendServices/456"
const requiredIAPLevel = "accessPolicies/123/accessLevels/corp"

func requiredIAPFixture(t *testing.T) (*WIFValidator, func(map[string]any) string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	coordinate := func(n []byte) string {
		buf := make([]byte, 32)
		copy(buf[32-len(n):], n)
		return base64.RawURLEncoding.EncodeToString(buf)
	}
	keys := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"keys":[{"kty":"EC","kid":"iap","crv":"P-256","x":"%s","y":"%s"}]}`, coordinate(key.X.Bytes()), coordinate(key.Y.Bytes()))
	}))
	t.Cleanup(keys.Close)
	var sources []IdentitySource
	for _, source := range []struct{ issuer, audience, pool string }{
		{googleIAPIssuer, requiredIAPAudience, "iap-pool"},
		{googleIAPIssuer, "/projects/999/global/backendServices/other", "other-edge"},
		{"https://idp.example", "aiplex", "people"},
	} {
		verifier, err := NewJWKSVerifier(JWKSConfig{Issuer: source.issuer, Audience: source.audience, JWKSURL: keys.URL})
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, IdentitySource{Issuer: source.issuer, Audience: source.audience, PoolID: source.pool, IsWorkforce: true, Verifier: verifier})
	}
	v := NewWIFValidator(registry.NewMemoryStore(), WIFConfig{Sources: sources, RequiredIAPAudience: requiredIAPAudience, RequiredIAPAccessLevels: []string{requiredIAPLevel}})
	sign := func(overrides map[string]any) string {
		t.Helper()
		claims := map[string]any{
			"iss": googleIAPIssuer, "aud": requiredIAPAudience, "sub": "iap-user",
			"iat": time.Now().Add(-time.Minute).Unix(), "exp": time.Now().Add(time.Minute).Unix(),
			"google": map[string]any{"access_levels": []string{requiredIAPLevel}},
		}
		for key, value := range overrides {
			claims[key] = value
		}
		payload, err := json.Marshal(claims)
		if err != nil {
			t.Fatal(err)
		}
		input := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"ES256","kid":"iap"}`)) + "." + base64.RawURLEncoding.EncodeToString(payload)
		digest := sha256.Sum256([]byte(input))
		r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		sig := make([]byte, 64)
		r.FillBytes(sig[:32])
		s.FillBytes(sig[32:])
		return input + "." + base64.RawURLEncoding.EncodeToString(sig)
	}
	return v, sign
}

func TestRequiredIAPRejectsBearerFallbackAndUnboundAssertions(t *testing.T) {
	v, sign := requiredIAPFixture(t)
	valid := sign(nil)
	bearer := sign(map[string]any{"iss": "https://idp.example", "aud": "aiplex", "sub": "different-user"})
	for _, tc := range []struct{ name, assertion, authorization string }{
		{"no credentials", "", ""},
		{"valid alternative bearer", "", bearer},
		{"IAP token in bearer only", "", valid},
		{"malformed edge plus valid bearer", "invalid-assertion", bearer},
		{"other issuer in edge header", bearer, ""},
		{"other configured edge audience", sign(map[string]any{"aud": "/projects/999/global/backendServices/other"}), ""},
		{"missing audience", sign(map[string]any{"aud": nil}), ""},
		{"expired", sign(map[string]any{"exp": time.Now().Add(-time.Hour).Unix()}), ""},
		{"missing access level", sign(map[string]any{"google": map[string]any{}}), ""},
		{"other access level", sign(map[string]any{"google": map[string]any{"access_levels": []string{"accessPolicies/123/accessLevels/other"}}}), ""},
		{"malformed access level", sign(map[string]any{"google": map[string]any{"access_levels": []any{requiredIAPLevel, 123}}}), ""},
		{"unsigned", "eyJhbGciOiJub25lIn0.eyJpc3MiOiJodHRwczovL2Nsb3VkLmdvb2dsZS5jb20vaWFwIn0.", ""},
		{"tampered signature", valid[:len(valid)-10] + "AAAAAAAAAA", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/ap/team/v1/messages", nil)
			if tc.assertion != "" {
				r.Header.Set("X-Goog-Iap-Jwt-Assertion", tc.assertion)
			}
			if tc.authorization != "" {
				r.Header.Set("Authorization", "Bearer "+tc.authorization)
			}
			r.Header.Set("X-Goog-Authenticated-User-Email", "accounts.google.com:admin@example.com")
			r.Header.Set("X-Goog-Authenticated-User-Id", "accounts.google.com:admin")
			if id, ctx, err := v.ExtractIdentityWithContext(r); err == nil || id != nil {
				t.Fatal("unverified edge assertion established identity")
			} else if _, _, ok := RawBearerFromContext(ctx); ok {
				t.Fatal("rejected assertion became an outbound credential")
			}
		})
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Add("X-Goog-Iap-Jwt-Assertion", valid)
	r.Header.Add("X-Goog-Iap-Jwt-Assertion", valid)
	if _, err := v.ExtractIdentity(r); err == nil {
		t.Fatal("repeated IAP header accepted")
	}
}

func TestRequiredIAPDoesNotConfuseEdgeAndOutboundIdentity(t *testing.T) {
	v, sign := requiredIAPFixture(t)
	r := httptest.NewRequest(http.MethodPost, "/ap/team/v1/messages", nil)
	r.Header.Set("X-Goog-Iap-Jwt-Assertion", sign(nil))
	r.Header.Set("Authorization", "Bearer "+sign(map[string]any{"iss": "https://idp.example", "aud": "aiplex", "sub": "different-user"}))
	// Even a previously attached bearer carrier cannot survive an identity
	// switch to the required edge assertion.
	r = r.WithContext(withRawBearer(r.Context(), "old-user-token", map[string]any{"exp": time.Now().Add(time.Hour).Unix()}))
	id, ctx, err := v.ExtractIdentityWithContext(r)
	if err != nil || id == nil || id.PrincipalID != CanonicalPrincipalID(googleIAPIssuer, "iap-pool", "iap-user") {
		t.Fatalf("valid IAP assertion rejected or identity confused: %+v %v", id, err)
	}
	if _, _, ok := RawBearerFromContext(ctx); ok {
		t.Fatal("edge assertion or independent bearer became an outbound workforce token")
	}
	// Required access levels retain the existing any-of semantics.
	v.SetRequiredIAPAccessLevels([]string{"accessPolicies/123/accessLevels/another", requiredIAPLevel})
	if _, err := v.ExtractIdentity(r); err != nil {
		t.Fatalf("verified configured access level refused: %v", err)
	}
}

func TestRequiredIAPDoesNotInheritBearerTenantOrGroups(t *testing.T) {
	v, sign := requiredIAPFixture(t)
	v.store = &bindingStore{bindings: []models.RoleBinding{{
		ID: "bearer-admin", Group: "bearer-admins", Provider: googleIAPIssuer, PoolID: "iap-pool",
		Role: models.RoleAdmin, Scopes: []string{"aiplex:tenant:privileged"},
	}}}
	r := httptest.NewRequest(http.MethodPost, "/ap/team/v1/messages", nil)
	r.Header.Set("X-Goog-Iap-Jwt-Assertion", sign(nil))
	r.Header.Set("Authorization", "Bearer "+sign(map[string]any{
		"iss": "https://idp.example", "aud": "aiplex", "sub": "different-user", "hd": "corp.example",
		"groups": []string{"bearer-admins"}, "scope": "aiplex:tenant:privileged",
	}))
	r.Header.Set("X-Goog-Authenticated-User-Email", "accounts.google.com:admin@corp.example")
	identity, err := v.ExtractIdentity(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, known := VerifiedIdentityGroups(identity, time.Now()); known {
		t.Fatal("separate bearer enriched the IAP principal's unknown group view")
	}
	access, err := v.SyncUserScopes(r.Context(), identity)
	if err != nil || len(access.Scopes) != 0 || len(access.Roles) != 0 {
		t.Fatalf("separate bearer granted IAP authority: %+v %v", access, err)
	}
	policy, err := NewTenantPolicy("home", "corp.example=division")
	if err != nil {
		t.Fatal(err)
	}
	binding, err := policy.Resolve(access)
	if err != nil || binding.ID != "home" || binding.Source != TenantSourceHome {
		t.Fatalf("separate bearer or unsigned header changed IAP tenancy: %+v %v", binding, err)
	}
}

func TestOptionalIAPStillAcceptsConfiguredBearerSources(t *testing.T) {
	required, sign := requiredIAPFixture(t)
	v := NewWIFValidator(registry.NewMemoryStore(), WIFConfig{Sources: required.sources})
	token := sign(map[string]any{"iss": "https://idp.example", "aud": "aiplex", "sub": "user"})
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	id, ctx, err := v.ExtractIdentityWithContext(r)
	if err != nil || id.Provider != "https://idp.example" || v.RequiresIAPAssertion() {
		t.Fatalf("optional edge behavior changed: %+v %v", id, err)
	}
	if raw, _, ok := RawBearerFromContext(ctx); !ok || raw != token {
		t.Fatal("ordinary verified bearer no longer available for delegated exchange")
	}
}

func TestRequiredIAPNeedsPinnedStaticSource(t *testing.T) {
	v := NewWIFValidator(registry.NewMemoryStore(), WIFConfig{
		RequiredIAPAudience: requiredIAPAudience,
		Verifier: verifyFunc(func(context.Context, string) (map[string]any, error) {
			return map[string]any{"iss": googleIAPIssuer, "aud": requiredIAPAudience, "sub": "forged"}, nil
		}),
	})
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Goog-Iap-Jwt-Assertion", "legacy-verifier-token")
	if _, err := v.ExtractIdentity(r); err == nil {
		t.Fatal("required IAP accepted without an explicit pinned source")
	}
}

func TestFederationDoesNotEnableUnconfiguredIAPHeader(t *testing.T) {
	required, sign := requiredIAPFixture(t)
	f := newUserFixture(t)
	fedToken := f.token(t, nil)
	bearerToken := sign(map[string]any{"iss": "https://idp.example", "aud": "aiplex", "sub": "bearer-user"})

	// Validator has user federation and a non-IAP static bearer source, but NO IAP source
	// and AcceptIAPHeader=false. Attaching federation must NOT trust X-Goog-Iap-Jwt-Assertion.
	v := NewWIFValidator(registry.NewMemoryStore(), WIFConfig{Sources: required.sources[2:]}).WithUserFederation(f.users)

	t.Run("IAP header alone is rejected even if token matches federation", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Goog-Iap-Jwt-Assertion", fedToken)
		if _, err := v.ExtractIdentity(r); err == nil {
			t.Fatal("federation enabled unconfigured X-Goog-Iap-Jwt-Assertion")
		}
	})

	t.Run("spoofed IAP header does not shadow valid Bearer credential", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Goog-Iap-Jwt-Assertion", fedToken)
		r.Header.Set("Authorization", "Bearer "+bearerToken)
		id, _, err := v.ExtractIdentityWithContext(r)
		if err != nil {
			t.Fatalf("valid bearer failed when unconfigured IAP header present: %v", err)
		}
		if id.Provider != "https://idp.example" || id.Subject != "bearer-user" {
			t.Fatalf("unexpected identity: %+v", id)
		}
	})
}

func TestOptionalIAPExclusiveSourceAndDualHeaderRejection(t *testing.T) {
	required, sign := requiredIAPFixture(t)
	f := newUserFixture(t)
	fedToken := f.token(t, nil)
	iapToken := sign(nil)
	bearerToken := sign(map[string]any{"iss": "https://idp.example", "aud": "aiplex", "sub": "bearer-user"})

	v := NewWIFValidator(registry.NewMemoryStore(), WIFConfig{Sources: required.sources}).WithUserFederation(f.users)

	t.Run("valid IAP assertion succeeds without exposing raw outbound bearer", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Goog-Iap-Jwt-Assertion", iapToken)
		id, ctx, err := v.ExtractIdentityWithContext(r)
		if err != nil || id.Provider != googleIAPIssuer || id.Subject != "iap-user" {
			t.Fatalf("valid optional IAP failed: id=%+v err=%v", id, err)
		}
		if _, _, ok := RawBearerFromContext(ctx); ok {
			t.Fatal("optional IAP edge assertion leaked into RawBearerFromContext")
		}
	})

	t.Run("IAP header carrying non-IAP static JWT is rejected", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Goog-Iap-Jwt-Assertion", bearerToken)
		if _, err := v.ExtractIdentity(r); err == nil {
			t.Fatal("non-IAP static JWT accepted from X-Goog-Iap-Jwt-Assertion")
		}
	})

	t.Run("IAP header carrying federated user JWT is rejected", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Goog-Iap-Jwt-Assertion", fedToken)
		if _, err := v.ExtractIdentity(r); err == nil {
			t.Fatal("federated user JWT accepted from X-Goog-Iap-Jwt-Assertion")
		}
	})

	t.Run("dual Bearer and IAP headers are rejected when IAP is optional", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Goog-Iap-Jwt-Assertion", iapToken)
		r.Header.Set("Authorization", "Bearer "+bearerToken)
		if _, err := v.ExtractIdentity(r); err == nil {
			t.Fatal("ambiguous dual Authorization and X-Goog-Iap-Jwt-Assertion accepted")
		}
	})

	t.Run("legacy single verifier rejects non-IAP issuer in IAP header", func(t *testing.T) {
		legacy := NewWIFValidator(registry.NewMemoryStore(), WIFConfig{
			AcceptIAPHeader: true,
			Verifier: verifyFunc(func(context.Context, string) (map[string]any, error) {
				return map[string]any{"iss": "https://idp.example", "sub": "spoofed"}, nil
			}),
		})
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Goog-Iap-Jwt-Assertion", "token")
		if _, err := legacy.ExtractIdentity(r); err == nil {
			t.Fatal("legacy verifier accepted non-IAP issuer from IAP header")
		}
	})
}
