package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// branchyardKeys is a stand-in Branchyard server: an Ed25519 key published at
// /.well-known/jwks.json over TLS (httptest's certificate, which the
// federation API harness already trusts).
func branchyardKeys(t *testing.T) (string, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/jwks.json" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "OKP", "crv": "Ed25519", "kid": "by-1", "use": "sig", "alg": "EdDSA", "x": base64.RawURLEncoding.EncodeToString(pub)}}})
	}))
	t.Cleanup(server.Close)
	return server.URL, priv
}

func edToken(t *testing.T, key ed25519.PrivateKey, alg string, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(map[string]any{"alg": alg, "kid": "by-1", "typ": "JWT"})
	c, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
	return input + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(input)))
}

// A branchyard binding is saved through the API with the trust tuple the
// contract derives, and the dry run names the check each wrong token fails,
// with the binding looked up from the token and pinned. Each pass has its own
// API, because dry runs are limited to 20 a minute per caller.
func TestAgentIdentityBranchyardBindingAndDryRun(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		branchyardBindingAndDryRun(t, pinned)
	}
}

func branchyardBindingAndDryRun(t *testing.T, pinned bool) {
	f := newFederationAPI(t)
	server, key := branchyardKeys(t)
	path := "/api/v1/agents/tutor-agent/identities/by"

	for name, inputs := range map[string]map[string]string{
		"trailing slash":    {"server": server + "/", "tenant": "acme"},
		"path":              {"server": server + "/acme", "tenant": "acme"},
		"query":             {"server": server + "?x", "tenant": "acme"},
		"http public host":  {"server": "http://by.example.com", "tenant": "acme"},
		"user information":  {"server": strings.Replace(server, "https://", "https://evil@", 1), "tenant": "acme"},
		"tenant with colon": {"server": server, "tenant": "acme:admin"},
		"tenant with slash": {"server": server, "tenant": "acme/admin"},
		"jwks override":     {"server": server, "tenant": "acme", "jwks_url": "https://evil.example/jwks"},
	} {
		w := f.do(t, "PUT", path, "admin", "tenant-a", "", map[string]any{"preset": "branchyard", "inputs": inputs})
		if w.Code != 400 || !strings.Contains(w.Body.String(), "INVALID_BINDING") {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}

	w := f.do(t, "PUT", path, "admin", "tenant-a", "", map[string]any{"preset": "branchyard", "inputs": map[string]string{"server": server, "tenant": "acme"}})
	if w.Code != 201 {
		t.Fatalf("create = %d %s", w.Code, w.Body)
	}
	var saved struct {
		Issuer         string            `json:"issuer"`
		JWKSURL        string            `json:"jwks_url"`
		Audience       string            `json:"audience"`
		SubjectClaim   string            `json:"subject_claim"`
		Subject        string            `json:"subject"`
		RequiredClaims map[string]string `json:"required_claims"`
	}
	if json.Unmarshal(w.Body.Bytes(), &saved) != nil || saved.Issuer != server || saved.JWKSURL != server+"/.well-known/jwks.json" || saved.Audience != "https://aiplex.test" || saved.SubjectClaim != "sub" || saved.Subject != "branchyard:acme" || len(saved.RequiredClaims) != 2 || saved.RequiredClaims["by_purpose"] != "aiplex" || saved.RequiredClaims["by_tenant"] != "acme" {
		t.Fatalf("saved binding: %s", w.Body)
	}

	claims := func(change func(map[string]any)) map[string]any {
		now := time.Now()
		c := map[string]any{"iss": server, "aud": "https://aiplex.test", "sub": "branchyard:acme", "iat": now.Unix(), "exp": now.Add(10 * time.Minute).Unix(), "jti": "j-1", "by_purpose": "aiplex", "by_tenant": "acme", "by_branch": "app/main", "by_turn": "t-1"}
		if change != nil {
			change(c)
		}
		return c
	}
	for _, tc := range []struct {
		name, alg string
		claims    map[string]any
		fail      string
	}{
		{"valid", "EdDSA", claims(nil), ""},
		{"wrong by_purpose", "EdDSA", claims(func(c map[string]any) { c["by_purpose"] = "connect" }), agentfederation.CheckRequiredClaims},
		{"missing by_purpose", "EdDSA", claims(func(c map[string]any) { delete(c, "by_purpose") }), agentfederation.CheckRequiredClaims},
		{"by_purpose a number", "EdDSA", claims(func(c map[string]any) { c["by_purpose"] = 7 }), agentfederation.CheckRequiredClaims},
		{"by_purpose an array", "EdDSA", claims(func(c map[string]any) { c["by_purpose"] = []string{"aiplex"} }), agentfederation.CheckRequiredClaims},
		{"wrong by_tenant", "EdDSA", claims(func(c map[string]any) { c["by_tenant"] = "other-tenant" }), agentfederation.CheckRequiredClaims},
		{"missing by_tenant", "EdDSA", claims(func(c map[string]any) { delete(c, "by_tenant") }), agentfederation.CheckRequiredClaims},
		{"wrong aud", "EdDSA", claims(func(c map[string]any) { c["aud"] = "https://elsewhere.test" }), agentfederation.CheckAudience},
		{"wrong sub", "EdDSA", claims(func(c map[string]any) { c["sub"] = "branchyard:globex" }), agentfederation.CheckSubject},
		{"expired", "EdDSA", claims(func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() }), agentfederation.CheckLifetime},
		{"iss with a trailing slash", "EdDSA", claims(func(c map[string]any) { c["iss"] = server + "/" }), agentfederation.CheckIssuer},
		{"lifetime exactly an hour", "EdDSA", claims(func(c map[string]any) { c["exp"] = c["iat"].(int64) + 3600 }), ""},
		{"lifetime an hour and a second", "EdDSA", claims(func(c map[string]any) { c["exp"] = c["iat"].(int64) + 3601 }), agentfederation.CheckLifetime},
		{"no iat", "EdDSA", claims(func(c map[string]any) { delete(c, "iat") }), agentfederation.CheckLifetime},
		{"iat a string", "EdDSA", claims(func(c map[string]any) { c["iat"] = "1700000000" }), agentfederation.CheckLifetime},
		{"eddsa spelled lower case", "eddsa", claims(nil), agentfederation.CheckTokenShape},
		{"Ed25519 as alg", "Ed25519", claims(nil), agentfederation.CheckTokenShape},
	} {
		body := map[string]any{"token": edToken(t, key, tc.alg, tc.claims)}
		if pinned {
			body["client_id"], body["binding_id"] = "tutor-agent", "by"
		}
		w := f.do(t, "POST", "/api/v1/agents/identities/verify", "admin", "tenant-a", "", body)
		var resp struct {
			Valid  bool                    `json:"valid"`
			Checks []agentfederation.Check `json:"checks"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &resp) != nil {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body)
		}
		if tc.fail == "" {
			if !resp.Valid {
				t.Fatalf("%s (pinned %v): rejected %s", tc.name, pinned, w.Body)
			}
			continue
		}
		var first *agentfederation.Check
		for i := range resp.Checks {
			if resp.Checks[i].Status == agentfederation.StatusFail {
				first = &resp.Checks[i]
				break
			}
		}
		if resp.Valid || first == nil || first.Name != tc.fail {
			t.Fatalf("%s (pinned %v): first failure %+v, want %s: %s", tc.name, pinned, first, tc.fail, w.Body)
		}
		if strings.Contains(w.Body.String(), body["token"].(string)) {
			t.Fatalf("%s: response echoes the token", tc.name)
		}
	}
}

func TestBranchyardFederatedLongBranchAndOmittedClaimsBlockHeaderSpoofing(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwksSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "OKP", "crv": "Ed25519", "kid": "by-1", "use": "sig", "alg": "EdDSA",
			"x": base64.RawURLEncoding.EncodeToString(pub),
		}}})
	}))
	t.Cleanup(jwksSrv.Close)

	now := time.Now().UTC().Truncate(time.Second)
	store := agentfederation.NewStore(resources.NewMemoryStore())
	binding, err := agentfederation.NewBinding("by-agent", "by", agentfederation.BindingRequest{
		Preset: agentfederation.PresetBranchyard,
		Inputs: map[string]string{"server": jwksSrv.URL, "tenant": "acme", "audience": "https://aiplex.test"},
	}, "https://aiplex.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(context.Background(), "tenant-a", binding, 0); err != nil {
		t.Fatal(err)
	}
	roots := jwksSrv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	engine := &agentfederation.Engine{
		Keys: auth.NewJWKSKeyResolver(endpointpolicy.Config{AllowLoopback: true, TLSConfig: &tls.Config{RootCAs: roots}}),
		Agents: func(_ context.Context, id string) (agentfederation.Agent, error) {
			return agentfederation.Agent{ClientID: id, Active: true, ActorSubject: "spiffe://aiplex.test/sa/by-agent"}, nil
		},
		Now: func() time.Time { return now },
	}
	validator := auth.NewWIFValidator(nil, auth.WIFConfig{}).WithFederation(&auth.AgentFederation{
		Tenant:   "tenant-a",
		Bindings: store,
		Engine:   engine,
	})
	policy, err := NewTagPolicy([]string{"by_branch", "by_turn", "by_tenant", "by_harness"}, 50)
	if err != nil {
		t.Fatal(err)
	}
	ledgerStore := usageledger.NewMemoryStore()
	recorder := usageledger.NewRecorder(ledgerStore)
	ch := &ConnectedHandler{Ledger: recorder, Tags: policy}

	// (i) >64B JWT by_branch + spoofed header: deterministic shortened verified by_branch wins.
	longBranch := "org/monorepo/feature/" + strings.Repeat("segment-", 7) + "end"
	if len(longBranch) <= usageledger.MaxTagValueLength {
		t.Fatalf("test setup error: longBranch len=%d", len(longBranch))
	}
	tokLong := edToken(t, priv, "EdDSA", map[string]any{
		"iss": jwksSrv.URL, "aud": "https://aiplex.test", "sub": "branchyard:acme",
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"by_purpose": "aiplex", "by_tenant": "acme", "by_branch": longBranch, "by_turn": "turn-verified",
	})
	reqLong := httptest.NewRequest("POST", "/api/v1/a2a/connections/agent-1/invoke", nil)
	reqLong.Header.Set("Authorization", "Bearer "+tokLong)
	reqLong.Header.Set(TagsHeader, "by_branch=spoofed,by_turn=999,by_tenant=evil,by_harness=claude-code")
	idLong, err := validator.ExtractIdentity(reqLong)
	if err != nil {
		t.Fatalf("ExtractIdentity (long): %v", err)
	}
	reqLong = reqLong.WithContext(context.WithValue(reqLong.Context(), keyWIFIdentity, idLong))
	_, _, capLong := ch.beginUsage(httptest.NewRecorder(), reqLong, "tenant-a", usageledger.PlaneA2A, "agent-1")
	capLong.finish()

	// (ii) JWT omitting by_branch & by_turn + spoofed header: spoofed values dropped, never written to ledger.
	tokOmitted := edToken(t, priv, "EdDSA", map[string]any{
		"iss": jwksSrv.URL, "aud": "https://aiplex.test", "sub": "branchyard:acme",
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"by_purpose": "aiplex", "by_tenant": "acme",
	})
	reqOmitted := httptest.NewRequest("POST", "/api/v1/a2a/connections/agent-1/invoke", nil)
	reqOmitted.Header.Set("Authorization", "Bearer "+tokOmitted)
	reqOmitted.Header.Set(TagsHeader, "by_branch=spoofed,by_turn=999,by_tenant=evil,by_harness=codex")
	idOmitted, err := validator.ExtractIdentity(reqOmitted)
	if err != nil {
		t.Fatalf("ExtractIdentity (omitted): %v", err)
	}
	reqOmitted = reqOmitted.WithContext(context.WithValue(reqOmitted.Context(), keyWIFIdentity, idOmitted))
	_, _, capOmitted := ch.beginUsage(httptest.NewRecorder(), reqOmitted, "tenant-a", usageledger.PlaneA2A, "agent-1")
	capOmitted.finish()

	recorder.Flush()
	page, err := ledgerStore.List(context.Background(), "tenant-a", usageledger.Query{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 2 {
		t.Fatalf("expected 2 ledger records, got %d", len(page.Records))
	}
	byHarness := map[string]map[string]string{}
	for _, rec := range page.Records {
		byHarness[rec.Tags["by_harness"]] = rec.Tags
	}

	gotLong := byHarness["claude-code"]
	if gotLong["by_branch"] == "" || gotLong["by_branch"] == "spoofed" || len(gotLong["by_branch"]) != 64 || !strings.HasPrefix(gotLong["by_branch"], longBranch[:55]+"-") {
		t.Fatalf("long branch spoofing check failed: %+v", gotLong)
	}
	if gotLong["by_turn"] != "turn-verified" || gotLong["by_tenant"] != "acme" {
		t.Fatalf("verified turn/tenant overwritten: %+v", gotLong)
	}

	gotOmitted := byHarness["codex"]
	if _, exists := gotOmitted["by_branch"]; exists {
		t.Fatalf("spoofed by_branch leaked into ledger when omitted from JWT: %+v", gotOmitted)
	}
	if _, exists := gotOmitted["by_turn"]; exists {
		t.Fatalf("spoofed by_turn leaked into ledger when omitted from JWT: %+v", gotOmitted)
	}
	if gotOmitted["by_tenant"] != "acme" {
		t.Fatalf("expected verified by_tenant=acme, got %+v", gotOmitted)
	}
}

