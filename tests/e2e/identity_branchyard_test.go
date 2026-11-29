//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

// A Branchyard turn token (EdDSA, Ed25519 key, contract section 7) from the
// stack's loopback Branchyard stand-in is refused until an agent is bound to
// it with the branchyard preset; then it calls a model through the access
// point `local` as that agent, and the ledger record names the agent as the
// caller. Every token that is wrong in one way is refused with 401, never
// served as the anonymous developer, and the dry run names the failed check.
func TestIdentityFederationBranchyard(t *testing.T) {
	e := start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := e.stack.Seed(ctx, devstack.SeedOptions{}); err != nil {
		t.Fatal(err)
	}
	by := e.stack.Federation.Branchyard
	if by == nil || !strings.HasPrefix(by.URL, "http://127.0.0.1:") {
		t.Fatalf("branchyard stand-in: %+v", by)
	}
	good := e.mustMint(`{"issuer":"branchyard","tenant":"acme"}`)
	if good.Issuer != "branchyard" || good.IssuerURL != by.URL || good.JWKSURL != by.URL+"/.well-known/jwks.json" || good.Subject != "branchyard:acme" || good.PrincipalID == "" {
		t.Fatalf("mint answer: %+v", good)
	}
	chat := func(token string) httpResp {
		return e.do("POST", "/ap/local/v1/chat/completions", chatBody, append(bearer(token), "Content-Type", "application/json")...)
	}

	t.Run("refused until a binding names the server", func(t *testing.T) {
		if r := e.whoami(good.Token); r.Status != 401 {
			t.Fatalf("whoami before a binding: %d %s", r.Status, r.Body)
		}
		if r := chat(good.Token); r.Status != 401 {
			t.Fatalf("access point before a binding: %d %s", r.Status, r.Body)
		}
	})

	e.mustCLI("agents", "register", "by-agent", "--name", "Branchyard acme", "--scopes", "llm:model:mock-gpt,llm:surface:local-models:*")
	// The values a server operator would give: server, tenant, audience.
	bind := e.mustCLI("agents", "identity", "bind", "by-agent", "by", "--preset", "branchyard",
		"--input", "server="+by.URL, "--input", "tenant=acme", "--input", "audience="+by.Audience)
	contains(t, bind.Out+bind.Err, "branchyard:acme", "bind reports the pinned subject")

	t.Run("a bound tenant's token calls a model as the agent", func(t *testing.T) {
		r := e.whoami(good.Token)
		if r.Status != 200 || !strings.Contains(r.Body, "by-agent") || strings.Contains(r.Body, `"developer"`) || strings.Contains(r.Body, `"admin"`) {
			t.Fatalf("whoami: %d %s", r.Status, r.Body)
		}
		// The binding grants nothing by itself.
		if r := chat(good.Token); r.Status != 403 || !strings.Contains(r.Body, good.PrincipalID) {
			t.Fatalf("bound agent without a grant: %d %s", r.Status, r.Body)
		}
		e.mustCLI("agents", "user-scopes", "set", good.PrincipalID, "--scopes", "llm:model:mock-gpt,llm:surface:local-models:*")
		if r := chat(good.Token); r.Status != 200 {
			t.Fatalf("bound agent with a grant: %d %s", r.Status, r.Body)
		}
		var records []struct {
			PrincipalID   string `json:"principal_id"`
			ClientID      string `json:"client_id"`
			CallerKind    string `json:"caller_kind"`
			AccessPointID string `json:"access_point_id"`
		}
		raw := e.mustCLI("usage", "records", "-o", "json").Out
		if err := json.Unmarshal([]byte(raw), &records); err != nil {
			var wrapped struct {
				Records []struct {
					PrincipalID   string `json:"principal_id"`
					ClientID      string `json:"client_id"`
					CallerKind    string `json:"caller_kind"`
					AccessPointID string `json:"access_point_id"`
				} `json:"records"`
			}
			if err := json.Unmarshal([]byte(raw), &wrapped); err != nil {
				t.Fatalf("usage records: %v\n%s", err, raw)
			}
			records = append(records[:0], wrapped.Records...)
		}
		found := false
		for _, rec := range records {
			if rec.PrincipalID == good.PrincipalID {
				found = true
				if rec.ClientID != "by-agent" || rec.CallerKind != "agent" || rec.AccessPointID != "local" {
					t.Fatalf("ledger record for the Branchyard caller: %+v", rec)
				}
			}
		}
		if !found {
			t.Fatalf("no ledger record names principal %s:\n%s", good.PrincipalID, raw)
		}
	})

	t.Run("the dry run accepts the token and reports EdDSA", func(t *testing.T) {
		r := e.cli("agents", "identity", "verify", "--agent", "by-agent", "--binding", "by", "--token-file", writeFile(t, "by.jwt", good.Token))
		if r.Code != 0 {
			t.Fatalf("valid Branchyard token rejected: %s", r)
		}
		contains(t, r.Out, "EdDSA", "verify reports the algorithm")
		notContains(t, r.Out+r.Err, good.Token, "verify output leaks the token")
	})

	claims := func(change func(map[string]any)) map[string]any {
		now := time.Now()
		c := map[string]any{"iss": by.URL, "aud": by.Audience, "sub": "branchyard:acme", "iat": now.Unix(), "exp": now.Add(10 * time.Minute).Unix(), "jti": "e2e", "by_purpose": "aiplex", "by_tenant": "acme", "by_branch": "app/main", "by_turn": "t-1"}
		change(c)
		return c
	}
	sign := func(c map[string]any) string {
		token, err := by.Sign(c)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	other := e.mustMint(`{"issuer":"branchyard","tenant":"globex"}`)
	for _, tc := range []struct {
		name, token, check string
	}{
		{"wrong by_purpose", sign(claims(func(c map[string]any) { c["by_purpose"] = "connect" })), "required_claims"},
		{"missing by_purpose", sign(claims(func(c map[string]any) { delete(c, "by_purpose") })), "required_claims"},
		{"by_purpose a number", sign(claims(func(c map[string]any) { c["by_purpose"] = 1 })), "required_claims"},
		{"by_purpose an array", sign(claims(func(c map[string]any) { c["by_purpose"] = []string{"aiplex"} })), "required_claims"},
		{"wrong by_tenant", sign(claims(func(c map[string]any) { c["by_tenant"] = "other-tenant" })), "required_claims"},
		{"missing by_tenant", sign(claims(func(c map[string]any) { delete(c, "by_tenant") })), "required_claims"},
		{"wrong aud", sign(claims(func(c map[string]any) { c["aud"] = "somebody-else" })), "audience"},
		{"wrong sub", sign(claims(func(c map[string]any) { c["sub"] = "branchyard:globex" })), "subject"},
		{"expired", sign(claims(func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() })), "lifetime"},
		{"iss with a trailing slash", sign(claims(func(c map[string]any) { c["iss"] = by.URL + "/" })), "issuer"},
		{"lifetime over an hour", sign(claims(func(c map[string]any) { c["exp"] = c["iat"].(int64) + 3601 })), "lifetime"},
		{"no iat", sign(claims(func(c map[string]any) { delete(c, "iat") })), "lifetime"},
		{"another tenant, unbound", other.Token, "subject"},
	} {
		t.Run("refused: "+tc.name, func(t *testing.T) {
			if r := e.whoami(tc.token); r.Status != 401 {
				t.Fatalf("whoami: %d %s", r.Status, r.Body)
			}
			r := chat(tc.token)
			if r.Status != 401 || strings.Contains(r.Body, `"developer"`) {
				t.Fatalf("access point: %d %s", r.Status, r.Body)
			}
			notContains(t, r.Body, tc.token, "refusal echoes the token")
			v := e.cli("agents", "identity", "verify", "--agent", "by-agent", "--binding", "by", "--token-file", writeFile(t, "bad.jwt", tc.token))
			if v.Code == 0 {
				t.Fatalf("dry run accepted it: %s", v)
			}
			if !failedCheck(v.Out, tc.check) {
				t.Fatalf("dry run does not report %s as the failed check:\n%s", tc.check, v.Out)
			}
		})
	}

	t.Run("the developer is still the developer", func(t *testing.T) {
		if r := e.whoami(e.stack.Token); r.Status != 200 || !strings.Contains(r.Body, `"admin"`) {
			t.Fatalf("developer whoami: %d %s", r.Status, r.Body)
		}
	})
}

// A federated Branchyard EdDSA token succeeds on QuotaPlex-protected multi-wire
// access points (/v1/messages and /v1/chat/completions), draws from a shared USD
// budget, and records its cryptographically verified by_branch and by_turn tags
// even when the caller sends spoofed X-AIPlex-Tags headers.
func TestIdentityFederationBranchyardQuotaAndTrustedTags(t *testing.T) {
	e := start(t, func(o *devstack.Options) { o.QuotaTariff = true })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := e.stack.Seed(ctx, devstack.SeedOptions{}); err != nil {
		t.Fatal(err)
	}
	by := e.stack.Federation.Branchyard
	if by == nil {
		t.Fatal("missing branchyard stand-in")
	}
	minted := e.mustMint(`{"issuer":"branchyard","tenant":"acme"}`)
	now := time.Now()
	turnToken, err := by.Sign(map[string]any{
		"iss": by.URL, "aud": by.Audience, "sub": "branchyard:acme",
		"iat": now.Add(-time.Second).Unix(), "exp": now.Add(10 * time.Minute).Unix(),
		"jti": "e2e-quota-1", "by_purpose": "aiplex", "by_tenant": "acme",
		"by_branch": "swarm/worker-1", "by_turn": "turn-verified-99",
	})
	if err != nil {
		t.Fatal(err)
	}

	e.mustCLI("agents", "register", "by-quota-agent", "--name", "Branchyard Quota",
		"--scopes", "llm:model:mock-gpt,llm:surface:local-models:*,llm:model:mock-claude,llm:surface:local-messages:*")
	e.mustCLI("agents", "identity", "bind", "by-quota-agent", "by", "--preset", "branchyard",
		"--input", "server="+by.URL, "--input", "tenant=acme", "--input", "audience="+by.Audience)
	e.mustCLI("agents", "user-scopes", "set", minted.PrincipalID,
		"--scopes", "llm:model:mock-gpt,llm:surface:local-models:*,llm:model:mock-claude,llm:surface:local-messages:*")

	// whoami exposes the verified trusted_tags from the EdDSA JWT.
	who := e.whoami(turnToken)
	if who.Status != 200 || !strings.Contains(who.Body, `"swarm/worker-1"`) || !strings.Contains(who.Body, `"turn-verified-99"`) {
		t.Fatalf("whoami missing trusted_tags: %d %s", who.Status, who.Body)
	}

	// Create a shared USD budget ($0.002 = 2 calls across OpenAI + Anthropic wires).
	e.mustCLI("budgets", "create", "by-swarm-usd", "--name", "Branchyard Swarm USD",
		"--unit", "cost", "--currency", "USD", "--amount", "0.002", "--window", "day",
		"--access-point", "local")

	spoofHeaders := []string{
		"Authorization", "Bearer " + turnToken,
		"Content-Type", "application/json",
		"X-AIPlex-Tags", "by_branch=evil-spoofed,by_turn=evil-turn,by_harness=claude-code",
	}

	// Call 1: Anthropic /ap/local/v1/messages ($0.001)
	msgResp := e.do("POST", "/ap/local/v1/messages",
		`{"model":"mock-claude","max_tokens":16,"messages":[{"role":"user","content":"hello claude"}]}`,
		append(spoofHeaders, "anthropic-version", "2023-06-01")...)
	if msgResp.Status != 200 {
		t.Fatalf("federated /v1/messages under --quota-tariff failed: %d %s", msgResp.Status, msgResp.Body)
	}
	msgRID := msgResp.Header.Get("X-Aiplex-Request-Id")

	// Call 2: OpenAI /ap/local/v1/chat/completions ($0.001)
	chatResp := e.do("POST", "/ap/local/v1/chat/completions",
		`{"model":"mock-gpt","messages":[{"role":"user","content":"hello gpt"}]}`,
		spoofHeaders...)
	if chatResp.Status != 200 {
		t.Fatalf("federated /v1/chat/completions under --quota-tariff failed: %d %s", chatResp.Status, chatResp.Body)
	}
	chatRID := chatResp.Header.Get("X-Aiplex-Request-Id")

	// Call 3: Shared budget ($0.002) is now exhausted -> 429 QUOTA_BUDGET_EXHAUSTED!
	overResp := e.do("POST", "/ap/local/v1/messages",
		`{"model":"mock-claude","max_tokens":16,"messages":[{"role":"user","content":"over budget"}]}`,
		append(spoofHeaders, "anthropic-version", "2023-06-01")...)
	if overResp.Status != 429 || !strings.Contains(overResp.Body, "QUOTA_BUDGET_EXHAUSTED") {
		t.Fatalf("expected 429 QUOTA_BUDGET_EXHAUSTED, got %d %s", overResp.Status, overResp.Body)
	}

	// Verify budget status spent $0.002000 and ledger records hold verified tags (not spoofed).
	st := budgetStatusOf(t, e.mustCLI("budgets", "status", "by-swarm-usd", "-o", "json"))
	if st["spent"] != "0.002000" || st["remaining"] != "0.000000" {
		t.Fatalf("shared budget status: %v", st)
	}
	for _, rid := range []string{msgRID, chatRID} {
		raw := e.mustCLI("usage", "records", "--request-id", rid, "-o", "json").Out
		var out struct {
			Records []struct {
				Tags      map[string]string `json:"tags"`
				BudgetIDs []string          `json:"budget_ids"`
			} `json:"records"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil || len(out.Records) != 1 {
			t.Fatalf("usage record for %s: %v\n%s", rid, err, raw)
		}
		rec := out.Records[0]
		if rec.Tags["by_branch"] != "swarm/worker-1" || rec.Tags["by_turn"] != "turn-verified-99" || rec.Tags["by_tenant"] != "acme" {
			t.Fatalf("spoofed or missing verified tags on %s: %+v", rid, rec.Tags)
		}
		if rec.Tags["by_harness"] != "claude-code" {
			t.Fatalf("non-colliding allowlisted tag lost on %s: %+v", rid, rec.Tags)
		}
	}
}

// failedCheck reports whether the dry run's output marks check as the first
// failure: its line is the first one that says fail.
func failedCheck(out, check string) bool {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(strings.ToLower(line), "fail") {
			return strings.Contains(line, check)
		}
	}
	return false
}
