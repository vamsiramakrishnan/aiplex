//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

func TestAccessPoliciesEndToEnd(t *testing.T) {
	e := start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := e.stack.Seed(ctx, devstack.SeedOptions{}); err != nil {
		t.Fatalf("seed: %v\n%s", err, e.log.String())
	}

	idp := e.stack.Federation.IDP
	provider := map[string]any{
		"id":           "local-idp",
		"preset":       "oidc",
		"display_name": "Local IdP",
		"inputs": map[string]string{
			"issuer":      idp.IssuerURL(),
			"jwks_url":    idp.JWKSURL,
			"audience":    idp.Audience,
			"groups_from": "claim",
			"group_claim": "groups",
		},
	}
	e.mustCLI("identity", "user-providers", "apply", "-f", writeFile(t, "idp.json", provider))

	intern := e.mustMint(`{"user":"alice","issuer":"idp","groups":["interns"]}`)
	eng := e.mustMint(`{"user":"bob","issuer":"idp","groups":["eng"]}`)

	const userScopes = "llm:surface:local-models:*,llm:surface:local-messages:*,llm:model:mock-gpt,llm:model:mock-claude"
	e.mustCLI("agents", "user-scopes", "set", intern.PrincipalID, "--scopes", userScopes)
	e.mustCLI("agents", "user-scopes", "set", eng.PrincipalID, "--scopes", userScopes)

	e.mustCLI(
		"access-points", "create", "team-ap",
		"--model", "mock-gpt=local-models",
		"--model", "mock-claude=local-messages",
		"--allow-groups", "interns,eng",
		"--group-provider", "local-idp",
	)

	e.mustCLI(
		"policies", "deny-model", "interns-no-claude",
		"--rule-id", "deny-mock-claude",
		"--group", "interns",
		"--group-provider", "local-idp",
		"--model", "mock-claude",
		"--message", "interns cannot use mock-claude",
	)

	// 1. Restricted caller connect filters denied models out; permitted caller sees all models.
	internConnect := e.do(http.MethodGet, "/api/v1/overview/access-points/team-ap/connect?client=generic", "", "Authorization", "Bearer "+intern.Token)
	if internConnect.Status != http.StatusOK {
		t.Fatalf("intern connect failed: %d %s", internConnect.Status, internConnect.Body)
	}
	contains(t, internConnect.Body, "mock-gpt", "intern connect includes permitted model")
	notContains(t, internConnect.Body, "mock-claude", "intern connect omits denied model")

	engConnect := e.do(http.MethodGet, "/api/v1/overview/access-points/team-ap/connect?client=generic", "", "Authorization", "Bearer "+eng.Token)
	if engConnect.Status != http.StatusOK {
		t.Fatalf("eng connect failed: %d %s", engConnect.Status, engConnect.Body)
	}
	contains(t, engConnect.Body, "mock-gpt", "eng connect includes mock-gpt")
	contains(t, engConnect.Body, "mock-claude", "eng connect includes mock-claude")

	// 2. Operator `aiplex connect --group --group-provider` previews the filtered connect output.
	previewOut := e.mustCLI("connect", "team-ap", "--group", "interns", "--group-provider", "local-idp", "-o", "json").Out
	contains(t, previewOut, "mock-gpt", "operator connect preview includes permitted model")
	notContains(t, previewOut, "mock-claude", "operator connect preview omits denied model")

	// 3. Direct runtime enforcement across OpenAI Chat + Anthropic Messages wires.
	denied := e.do(
		http.MethodPost, "/ap/team-ap/v1/messages",
		`{"model":"mock-claude","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		"Authorization", "Bearer "+intern.Token,
		"anthropic-version", "2023-06-01",
	)
	if denied.Status != http.StatusForbidden {
		t.Fatalf("expected 403 for intern calling mock-claude, got %d %s", denied.Status, denied.Body)
	}
	contains(t, denied.Body, "interns cannot use mock-claude", "policy deny message surfaced")
	deniedReqID := denied.Header.Get("X-Aiplex-Request-Id")
	if deniedReqID == "" {
		t.Fatalf("expected X-Aiplex-Request-Id on denied response, headers=%v", denied.Header)
	}

	okIntern := e.do(
		http.MethodPost, "/ap/team-ap/v1/chat/completions",
		`{"model":"mock-gpt","messages":[{"role":"user","content":"hello"}]}`,
		"Authorization", "Bearer "+intern.Token,
	)
	if okIntern.Status != http.StatusOK {
		t.Fatalf("expected 200 for intern calling mock-gpt, got %d %s", okIntern.Status, okIntern.Body)
	}

	okEng := e.do(
		http.MethodPost, "/ap/team-ap/v1/messages",
		`{"model":"mock-claude","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		"Authorization", "Bearer "+eng.Token,
		"anthropic-version", "2023-06-01",
	)
	if okEng.Status != http.StatusOK {
		t.Fatalf("expected 200 for eng calling mock-claude, got %d %s", okEng.Status, okEng.Body)
	}

	// 4. Ledger filtering by --policy-id and --policy-rule finds the blocked call.
	var recordsJSON string
	eventually(t, 10*time.Second, func() error {
		res := e.mustCLI("usage", "records", "--policy-id", "interns-no-claude", "--policy-rule", "deny-mock-claude", "-o", "json")
		var page struct {
			Records []struct {
				RequestID  string `json:"request_id"`
				PolicyID   string `json:"policy_id"`
				PolicyRule string `json:"policy_rule"`
			} `json:"records"`
		}
		if err := json.Unmarshal([]byte(res.Out), &page); err != nil {
			return err
		}
		for _, rec := range page.Records {
			if rec.RequestID == deniedReqID && rec.PolicyID == "interns-no-claude" && rec.PolicyRule == "deny-mock-claude" {
				recordsJSON = res.Out
				return nil
			}
		}
		return fmt.Errorf("denied record %q not yet visible in policy-filtered ledger: %s", deniedReqID, res.Out)
	})
	_ = recordsJSON

	// 5. Request explanation exposes policy_id, policy_rule, error_class, and dispatch=not_sent.
	explResp := e.do(http.MethodGet, "/api/v1/usage/requests/"+deniedReqID+"/explanation", "", e.auth()...)
	if explResp.Status != http.StatusOK {
		t.Fatalf("explanation failed: %d %s", explResp.Status, explResp.Body)
	}
	expl := explResp.JSON(t)
	exchanges, _ := expl["exchanges"].([]any)
	if len(exchanges) == 0 {
		t.Fatalf("expected non-empty exchanges in explanation: %s", explResp.Body)
	}
	ev, _ := exchanges[0].(map[string]any)
	if ev["dispatch"] != "not_sent" || ev["error_class"] != "access_policy_denied" || ev["policy_id"] != "interns-no-claude" || ev["policy_rule"] != "deny-mock-claude" {
		t.Fatalf("unexpected explanation exchange: %+v (body=%s)", ev, explResp.Body)
	}

	// 6. Dry-run `policies explain` and `policies project`.
	explainCLI := e.mustCLI(
		"policies", "explain",
		"--access-point", "team-ap",
		"--model", "mock-claude",
		"--group", "interns",
		"--group-provider", "local-idp",
		"-o", "json",
	)
	var explainDoc struct {
		Allowed  bool   `json:"allowed"`
		PolicyID string `json:"policy_id"`
		RuleID   string `json:"rule_id"`
	}
	if err := json.Unmarshal([]byte(explainCLI.Out), &explainDoc); err != nil {
		t.Fatal(err)
	}
	if explainDoc.Allowed || explainDoc.PolicyID != "interns-no-claude" || explainDoc.RuleID != "deny-mock-claude" {
		t.Fatalf("unexpected policies explain output: %+v", explainDoc)
	}

	projCLI := e.mustCLI(
		"policies", "project",
		"--access-point", "team-ap",
		"--group", "interns",
		"--group-provider", "local-idp",
		"-o", "json",
	)
	var projDoc struct {
		Allowed []struct {
			Model struct {
				Alias string `json:"alias"`
			} `json:"model"`
		} `json:"allowed"`
		Denied []struct {
			Model struct {
				Alias string `json:"alias"`
			} `json:"model"`
		} `json:"denied"`
	}
	if err := json.Unmarshal([]byte(projCLI.Out), &projDoc); err != nil {
		t.Fatal(err)
	}
	if len(projDoc.Allowed) != 1 || projDoc.Allowed[0].Model.Alias != "mock-gpt" || len(projDoc.Denied) != 1 || projDoc.Denied[0].Model.Alias != "mock-claude" {
		t.Fatalf("unexpected policies project output: %s", projCLI.Out)
	}
}
