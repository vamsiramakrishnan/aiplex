package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestMultiTenantBranchyardAgentFederation(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwks := map[string]any{
		"keys": []map[string]any{{
			"kty": "OKP",
			"crv": "Ed25519",
			"alg": "EdDSA",
			"kid": "k1",
			"use": "sig",
			"x":   base64.RawURLEncoding.EncodeToString(pub),
		}},
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/jwks.json" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jwks)
	}))
	defer ts.Close()

	store := resources.NewMemoryStore()
	bindings := agentfederation.NewStore(store)
	ctx := context.Background()

	mkBinding := func(tenant, agentID, byTenant string) {
		b, err := agentfederation.NewBinding(agentID, "by", agentfederation.BindingRequest{
			Preset: agentfederation.PresetBranchyard,
			Inputs: map[string]string{
				"server":   ts.URL,
				"tenant":   byTenant,
				"audience": "https://aiplex.example.com",
			},
		}, "https://aiplex.example.com")
		if err != nil {
			t.Fatalf("NewBinding %s: %v", tenant, err)
		}
		if _, err := bindings.Put(ctx, tenant, b, 0); err != nil {
			t.Fatalf("Put binding %s: %v", tenant, err)
		}
	}
	mkBinding("acme", "acme-branchyard", "acme")
	mkBinding("beta", "beta-branchyard", "beta")

	keys := NewJWKSKeyResolver(endpointpolicy.Config{AllowLoopback: true})
	engine := &agentfederation.Engine{
		Keys: keys,
		Agents: func(_ context.Context, id string) (agentfederation.Agent, error) {
			return agentfederation.Agent{ClientID: id, Active: true, ActorSubject: "spiffe://aiplex.test/sa/" + id}, nil
		},
	}
	fed := &AgentFederation{
		Tenants: func(context.Context) ([]string, error) {
			return []string{"acme", "beta"}, nil
		},
		Bindings: bindings,
		Engine:   engine,
	}

	mint := func(byTenant, branch string) string {
		now := time.Now()
		tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
			"iss":        ts.URL,
			"sub":        "branchyard:" + byTenant,
			"aud":        "https://aiplex.example.com",
			"iat":        now.Unix(),
			"exp":        now.Add(10 * time.Minute).Unix(),
			"by_purpose": "aiplex",
			"by_tenant":  byTenant,
			"by_branch":  branch,
			"by_turn":    "t-1",
		})
		tok.Header["kid"] = "k1"
		signed, err := tok.SignedString(priv)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}

	policy, err := NewTenantPolicy("", "")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		byTenant, wantTenant, wantAgent string
	}{
		{"acme", "acme", "acme-branchyard"},
		{"beta", "beta", "beta-branchyard"},
	} {
		req := httptest.NewRequest("POST", "/ap/ide/v1/messages", nil)
		claims, pool, err := fed.VerifyFederated(req, mint(tc.byTenant, "repo/fix-1"))
		if err != nil {
			t.Fatalf("VerifyFederated(%s): %v", tc.byTenant, err)
		}
		if pool != FederationPoolID(tc.wantTenant) {
			t.Fatalf("pool = %q, want %q", pool, FederationPoolID(tc.wantTenant))
		}
		if claims["azp"] != tc.wantAgent {
			t.Fatalf("azp = %v, want %q", claims["azp"], tc.wantAgent)
		}
		binding, err := policy.Resolve(&models.ResolvedAccess{Identity: models.WIFIdentity{PoolID: pool}})
		if err != nil || binding.ID != tc.wantTenant || binding.Source != TenantSourceFederation {
			t.Fatalf("TenantPolicy.Resolve(%s) = %+v, %v", tc.byTenant, binding, err)
		}
	}

	// Cross-tenant collision: bind the same Branchyard tenant "acme" in a second
	// AIPlex tenant "gamma" and confirm verification fails closed.
	mkBinding("gamma", "gamma-branchyard", "acme")
	fed.Tenants = func(context.Context) ([]string, error) {
		return []string{"acme", "beta", "gamma"}, nil
	}
	req := httptest.NewRequest("POST", "/ap/ide/v1/messages", nil)
	if _, _, err := fed.VerifyFederated(req, mint("acme", "repo/fix-2")); err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Fatalf("expected fail-closed ambiguity error on cross-tenant collision, got %v", err)
	}
}
