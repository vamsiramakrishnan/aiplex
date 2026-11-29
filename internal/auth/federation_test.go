package auth

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type federationFixture struct {
	key      *rsa.PrivateKey
	server   *httptest.Server
	fetches  atomic.Int32
	store    *agentfederation.Store
	resolver *JWKSKeyResolver
	engine   *agentfederation.Engine
	binding  agentfederation.Binding
}

func newFederationFixture(t *testing.T) *federationFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &federationFixture{key: key}
	f.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.fetches.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(f.server.Close)
	roots := f.server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	f.resolver = NewJWKSKeyResolver(endpointpolicy.Config{AllowLoopback: true, TLSConfig: &tls.Config{RootCAs: roots}})
	f.store = agentfederation.NewStore(resources.NewMemoryStore())
	f.engine = &agentfederation.Engine{Keys: f.resolver, Agents: func(_ context.Context, id string) (agentfederation.Agent, error) {
		if id != "tutor-agent" {
			return agentfederation.Agent{}, agentfederation.ErrNotFound
		}
		return agentfederation.Agent{ClientID: id, Active: true, ActorSubject: "spiffe://aiplex.test/sa/tutor-agent"}, nil
	}}
	f.binding, err = agentfederation.NewBinding("tutor-agent", "ext", agentfederation.BindingRequest{Preset: agentfederation.PresetOIDC, Inputs: map[string]string{"issuer": "https://issuer.test", "jwks_url": f.server.URL + "/jwks", "subject": "workload-7", "audience": "https://aiplex.test"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Put(context.Background(), "tenant-a", f.binding, 0); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *federationFixture) token(t *testing.T, mutate func(map[string]any)) string {
	t.Helper()
	claims := map[string]any{"iss": "https://issuer.test", "sub": "workload-7", "aud": "https://aiplex.test", "exp": time.Now().Add(5 * time.Minute).Unix(), "iat": time.Now().Add(-time.Minute).Unix(),
		"groups": []string{"aiplex-admins"}, "hd": "example.com", "email": "spoof@example.com", "act": map[string]any{"sub": "spoofed-actor"}}
	if mutate != nil {
		mutate(claims)
	}
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	c, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func bearer(token string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/iam/whoami", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

type rejectVerifier struct{}

func (rejectVerifier) Verify(context.Context, string) (map[string]any, error) {
	return nil, nil
}

func TestFederatedTokenAuthenticatesAsBoundAgent(t *testing.T) {
	f := newFederationFixture(t)
	static := IdentitySource{Issuer: "https://static.example.com", Audience: "aud", Verifier: rejectVerifier{}, PoolID: "pool"}
	v, err := NewWIFValidatorFromSources(nil, []IdentitySource{static})
	if err != nil {
		t.Fatal(err)
	}
	token := f.token(t, nil)
	if _, err := v.ExtractIdentity(bearer(token)); err == nil || !strings.Contains(err.Error(), "no trusted identity source") {
		t.Fatalf("without federation the token must be rejected as before: %v", err)
	}
	v.WithFederation(&AgentFederation{Tenant: "tenant-a", Bindings: f.store, Engine: f.engine})
	identity, err := v.ExtractIdentity(bearer(token))
	if err != nil {
		t.Fatalf("federated identity: %v", err)
	}
	pool := FederationPoolID("tenant-a")
	if identity.Provider != "https://issuer.test" || identity.PoolID != pool || identity.Subject != "workload-7" || identity.IsWorkforce {
		t.Fatalf("identity = %+v", identity)
	}
	if identity.PrincipalID != CanonicalPrincipalID("https://issuer.test", pool, "workload-7") {
		t.Fatalf("principal = %s", identity.PrincipalID)
	}
	if identity.AuthorizedParty != "tutor-agent" || identity.ActorSubject != "spiffe://aiplex.test/sa/tutor-agent" || identity.ActorID != CanonicalPrincipalID("https://issuer.test", pool, "spiffe://aiplex.test/sa/tutor-agent") {
		t.Fatalf("actor = %+v", identity)
	}
	if len(identity.Groups) != 0 || identity.Domain != "" || identity.Email != "" {
		t.Fatalf("external groups/domain/email must not flow into AIPlex identity: %+v", identity)
	}
	if identity.VerifiedEvidence == nil || !identity.VerifiedEvidence.LifetimeValid {
		t.Fatalf("verified lifetime evidence missing: %+v", identity.VerifiedEvidence)
	}
	// Access resolves through the ordinary path: no role from external groups.
	access := v.resolveBindings(identity, nil)
	if len(access.Roles) != 0 || len(access.Scopes) != 0 {
		t.Fatalf("binding must not grant roles or scopes by itself: %+v", access)
	}
	// Keys are cached by the verifier.
	if _, err := v.ExtractIdentity(bearer(f.token(t, nil))); err != nil || f.fetches.Load() != 1 {
		t.Fatalf("second request: %v, fetches=%d", err, f.fetches.Load())
	}
}

func TestFederatedTokenFailuresFailClosed(t *testing.T) {
	f := newFederationFixture(t)
	v := NewWIFValidator(nil, WIFConfig{}).WithFederation(&AgentFederation{Tenant: "tenant-a", Bindings: f.store, Engine: f.engine})
	cases := map[string]func(map[string]any){
		"wrong audience": func(c map[string]any) { c["aud"] = "https://other.test" },
		"expired":        func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() },
		"unbound":        func(c map[string]any) { c["sub"] = "workload-8" },
		"cnf bound":      func(c map[string]any) { c["cnf"] = map[string]any{"x5t#S256": "x"} },
	}
	for name, mutate := range cases {
		if _, err := v.ExtractIdentity(bearer(f.token(t, mutate))); err == nil {
			t.Fatalf("%s: token accepted", name)
		}
	}
	// Bindings of another tenant do not authenticate.
	other := NewWIFValidator(nil, WIFConfig{}).WithFederation(&AgentFederation{Tenant: "tenant-b", Bindings: f.store, Engine: f.engine})
	if _, err := other.ExtractIdentity(bearer(f.token(t, nil))); err == nil {
		t.Fatal("tenant-b accepted a tenant-a binding")
	}
}

func TestJWKSKeyResolverHonoursEndpointPolicy(t *testing.T) {
	f := newFederationFixture(t)
	strict := NewJWKSKeyResolver(endpointpolicy.Config{}) // no loopback opt-in
	engine := *f.engine
	engine.Keys = strict
	r := engine.Evaluate(context.Background(), agentfederation.Input{Token: f.token(t, nil), Finder: f.store.Tenant("tenant-a")})
	if r.Valid {
		t.Fatal("loopback JWKS fetched without opt-in")
	}
	for _, c := range r.Checks {
		if c.Name == agentfederation.CheckSignature && (c.Status != agentfederation.StatusFail || c.Reason == "") {
			t.Fatalf("signature check = %+v", c)
		}
	}
	if f.fetches.Load() != 0 {
		t.Fatal("policy-denied JWKS endpoint was contacted")
	}
}

func TestFederatedIdentityQuotaMembershipAndFailClosedBoundaries(t *testing.T) {
	f := newFederationFixture(t)
	v := NewWIFValidator(nil, WIFConfig{}).WithFederation(&AgentFederation{Tenant: "tenant-a", Bindings: f.store, Engine: f.engine})
	identity, err := v.ExtractIdentity(bearer(f.token(t, nil)))
	if err != nil {
		t.Fatalf("ExtractIdentity: %v", err)
	}
	now := time.Now().UTC()
	principal, err := PrincipalMembership(identity, "tenant-a", now)
	if err != nil {
		t.Fatalf("PrincipalMembership for federated agent: %v", err)
	}
	if len(principal.Groups) != 0 {
		t.Fatalf("expected empty authoritative groups, got %v", principal.Groups)
	}
	actor, err := FederatedActorMembership(identity, "tenant-a", now)
	if err != nil {
		t.Fatalf("FederatedActorMembership for federated agent: %v", err)
	}
	if actor.PrincipalID != identity.ActorID || len(actor.Groups) != 0 {
		t.Fatalf("unexpected actor snapshot: %+v", actor)
	}
	// Cross-tenant reuse of federated actor evidence must fail closed.
	if _, err := FederatedActorMembership(identity, "tenant-b", now); err == nil {
		t.Fatal("FederatedActorMembership succeeded for wrong tenant")
	}
	// A non-federated identity with an external act claim must fail closed.
	static := NewWIFValidator(nil, WIFConfig{
		WorkforcePoolID: "pool",
		IsWorkforce:     true,
		Verifier: verifiedClaims(map[string]any{
			"iss": "https://issuer.test", "sub": "human-1", "aud": "https://aiplex.test",
			"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(5 * time.Minute).Unix(),
			"groups": []any{}, "act": map[string]any{"sub": "external-actor"},
		}),
	})
	nonFed, err := static.ExtractIdentity(bearer("ignored"))
	if err != nil {
		t.Fatalf("static ExtractIdentity: %v", err)
	}
	if _, err := FederatedActorMembership(nonFed, "tenant-a", now); err == nil {
		t.Fatal("FederatedActorMembership succeeded for non-federated identity")
	}
}

func TestBranchyardTrustedTagsExtraction(t *testing.T) {
	tags := branchyardTrustedTags(map[string]any{
		"by_branch": "aiplex-dev/main",
		"by_turn":   "turn-HbvO4DApXETMPmSA",
		"by_tenant": "default",
	})
	if tags["by_branch"] != "aiplex-dev/main" || tags["by_turn"] != "turn-HbvO4DApXETMPmSA" || tags["by_tenant"] != "default" {
		t.Fatalf("unexpected trusted tags: %+v", tags)
	}
	// Long valid by_branch (>64B) is deterministically shortened to <=64B (<prefix>-<sha256[:8]>).
	longA := "org/repo/feature/" + strings.Repeat("a", 60) + "-1"
	longB := "org/repo/feature/" + strings.Repeat("a", 60) + "-2"
	shortA, okA := fitBranchyardBranchTag(longA)
	shortB, okB := fitBranchyardBranchTag(longB)
	if !okA || !okB || len(shortA) != 64 || len(shortB) != 64 || shortA == shortB {
		t.Fatalf("expected distinct 64-byte deterministic shortenings, got %q (%v) and %q (%v)", shortA, okA, shortB, okB)
	}
	if !strings.HasPrefix(shortA, longA[:55]+"-") {
		t.Fatalf("shortened branch %q missing expected prefix %q", shortA, longA[:55]+"-")
	}
	longTags := branchyardTrustedTags(map[string]any{
		"by_branch": longA,
		"by_turn":   "turn-42",
		"by_tenant": "acme",
	})
	if longTags["by_branch"] != shortA || longTags["by_turn"] != "turn-42" || longTags["by_tenant"] != "acme" {
		t.Fatalf("unexpected shortened branchyard tags: %+v", longTags)
	}
	// Overflow sentinel, invalid characters, and overly long non-branch values are rejected.
	bad := branchyardTrustedTags(map[string]any{
		"by_branch": "(other)",
		"by_turn":   "bad\nvalue",
		"by_tenant": strings.Repeat("a", 65),
	})
	if len(bad) != 0 {
		t.Fatalf("expected invalid branchyard tags to be rejected, got %+v", bad)
	}
	if _, ok := fitBranchyardBranchTag(strings.Repeat("a", 65) + ",bad"); ok {
		t.Fatal("expected >64B branch with illegal comma to be rejected")
	}
}

func TestBranchyardFederationLongBranchAndReservedKeys(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwksSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "OKP", "crv": "Ed25519", "kid": "by-k1", "use": "sig", "alg": "EdDSA",
			"x": base64.RawURLEncoding.EncodeToString(pub),
		}}})
	}))
	t.Cleanup(jwksSrv.Close)

	now := time.Now().UTC().Truncate(time.Second)
	store := agentfederation.NewStore(resources.NewMemoryStore())
	b, err := agentfederation.NewBinding("by-agent", "by", agentfederation.BindingRequest{
		Preset: agentfederation.PresetBranchyard,
		Inputs: map[string]string{"server": jwksSrv.URL, "tenant": "acme", "audience": "https://aiplex.test"},
	}, "https://aiplex.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(context.Background(), "tenant-a", b, 0); err != nil {
		t.Fatal(err)
	}
	roots := jwksSrv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	engine := &agentfederation.Engine{
		Keys: NewJWKSKeyResolver(endpointpolicy.Config{AllowLoopback: true, TLSConfig: &tls.Config{RootCAs: roots}}),
		Agents: func(_ context.Context, id string) (agentfederation.Agent, error) {
			return agentfederation.Agent{ClientID: id, Active: true, ActorSubject: "spiffe://aiplex.test/sa/by-agent"}, nil
		},
		Now: func() time.Time { return now },
	}
	v := NewWIFValidator(nil, WIFConfig{}).WithFederation(&AgentFederation{Tenant: "tenant-a", Bindings: store, Engine: engine})

	sign := func(claims map[string]any) string {
		h, _ := json.Marshal(map[string]string{"alg": "EdDSA", "kid": "by-k1", "typ": "JWT"})
		c, _ := json.Marshal(claims)
		in := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
		return in + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, []byte(in)))
	}
	bearer := func(tok string) *http.Request {
		r := httptest.NewRequest("POST", "/ap/local/v1/messages", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		return r
	}

	// Case 1: >64B by_branch is deterministically shortened and keys are reserved.
	longBranch := "my-org/very-long-repository-name/feature/implement-secure-turn-attribution-v2"
	expectedShort, ok := fitBranchyardBranchTag(longBranch)
	if !ok {
		t.Fatalf("expected long branch to shorten cleanly")
	}
	tokLong := sign(map[string]any{
		"iss": jwksSrv.URL, "aud": "https://aiplex.test", "sub": "branchyard:acme",
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"by_purpose": "aiplex", "by_tenant": "acme", "by_branch": longBranch, "by_turn": "turn-7",
	})
	idLong, err := v.ExtractIdentity(bearer(tokLong))
	if err != nil {
		t.Fatalf("ExtractIdentity (long branch): %v", err)
	}
	if idLong.TrustedTags["by_branch"] != expectedShort || idLong.TrustedTags["by_turn"] != "turn-7" || idLong.TrustedTags["by_tenant"] != "acme" {
		t.Fatalf("unexpected TrustedTags for long branch: %+v", idLong.TrustedTags)
	}
	if len(idLong.ReservedTagKeys) != 3 {
		t.Fatalf("expected 3 reserved tag keys, got %+v", idLong.ReservedTagKeys)
	}

	// Case 2: JWT omitting by_branch and by_turn STILL reserves by_branch, by_turn, by_tenant.
	tokOmitted := sign(map[string]any{
		"iss": jwksSrv.URL, "aud": "https://aiplex.test", "sub": "branchyard:acme",
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"by_purpose": "aiplex", "by_tenant": "acme",
	})
	idOmitted, err := v.ExtractIdentity(bearer(tokOmitted))
	if err != nil {
		t.Fatalf("ExtractIdentity (omitted turn claims): %v", err)
	}
	if _, hasBranch := idOmitted.TrustedTags["by_branch"]; hasBranch {
		t.Fatalf("expected omitted by_branch to be absent from TrustedTags, got %+v", idOmitted.TrustedTags)
	}
	if idOmitted.TrustedTags["by_tenant"] != "acme" {
		t.Fatalf("expected by_tenant=acme, got %+v", idOmitted.TrustedTags)
	}
	reserved := map[string]bool{}
	for _, k := range idOmitted.ReservedTagKeys {
		reserved[k] = true
	}
	for _, want := range []string{"by_branch", "by_turn", "by_tenant"} {
		if !reserved[want] {
			t.Fatalf("missing reserved tag key %q in %+v", want, idOmitted.ReservedTagKeys)
		}
	}
}

