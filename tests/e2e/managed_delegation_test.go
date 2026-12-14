//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestManagedDelegationSharesDeveloperBudget(t *testing.T) {
	e, caller := budgetEnv(t, func(o *devstack.Options) {
		o.Env = append(o.Env, "AIPLEX_STORAGE_BACKEND=sqlite", "AIPLEX_SQLITE_PATH="+filepath.Join(t.TempDir(), "delegation.db"))
	})
	alice, bob := caller("alice", "eng"), caller("bob", "eng")
	aliceID := auth.CanonicalPrincipalID(e.stack.IssuerURL, devstack.DevPoolID, "alice")
	anchor := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	e.mustCLI("budgets", "create", "alice-models", "--unit", "cost", "--currency", "USD",
		"--amount", "0.002", "--user", aliceID, "--window", "6h", "--anchor", anchor)

	publisher := aiplex.NewClient(e.stack.APIURL, aiplex.WithToken(e.stack.Token))
	publish := func(id string, spec agentplex.AgentSpec) agentplex.AgentPin {
		t.Helper()
		spec.Name = id
		out, err := publisher.CreateSharedAgent(t.Context(), aiplex.CreateSharedAgentInput{
			AccessPoint: "local", ID: id, Visibility: "tenant", Spec: spec,
		})
		if err != nil || out.LatestDigest == "" {
			t.Fatalf("publish %s: %+v %v", id, out, err)
		}
		return agentplex.AgentPin{AgentID: id, Digest: out.LatestDigest}
	}
	model := agentplex.AgentSpec{Model: "mock-gpt"}
	reviewer := publish("reviewer", model)
	verifier := publish("verifier", model)
	writer := publish("writer", model)
	branch := publish("review", agentplex.AgentSpec{
		Delegation: &agentplex.Delegation{Children: []agentplex.AgentPin{reviewer}},
	})
	root := publish("review-and-write", agentplex.AgentSpec{
		Delegation: &agentplex.Delegation{Children: []agentplex.AgentPin{branch, verifier, writer}, MaxCostUSD: "0.002"},
	})

	direct := e.chat(alice, "mock-gpt")
	if direct.Status != http.StatusOK {
		t.Fatalf("Alice's direct model call: %d %s", direct.Status, direct.Body)
	}
	invoke := func(token string) httpResp {
		return e.do("POST", "/ap/local/agents/"+root.AgentID+"/invoke", `{"input":"Review the change."}`,
			"Authorization", "Bearer "+token, "Idempotency-Key", "review-change")
	}
	checkPartial := func(r httpResp, dispatched int, completed ...agentplex.AgentPin) string {
		t.Helper()
		if r.Status != http.StatusTooManyRequests || r.Header.Get("X-Aiplex-Error-Code") != "QUOTA_BUDGET_EXHAUSTED" ||
			len(e.stack.Models.Requests()) != dispatched || len(e.stack.ModelsB.Requests()) != 0 {
			t.Fatalf("expected quota refusal after %d provider calls, got %d calls and %d %s",
				dispatched, len(e.stack.Models.Requests()), r.Status, r.Body)
		}
		var failure struct {
			RequestID string `json:"request_id"`
			Details   struct {
				RootID    string                      `json:"root_request_id"`
				RunID     string                      `json:"delegation_run_id"`
				Completed []agentplex.ChildInvocation `json:"completed_children"`
			} `json:"details"`
		}
		if err := json.Unmarshal([]byte(r.Body), &failure); err != nil || failure.RequestID == "" ||
			failure.RequestID != failure.Details.RootID || failure.RequestID != r.Header.Get("X-Aiplex-Request-Id") ||
			failure.Details.RunID == "" || len(failure.Details.Completed) != len(completed) {
			t.Fatalf("partial run receipt: %s", r.Body)
		}
		for i, want := range completed {
			got := failure.Details.Completed[i]
			if got.AgentPin != want || got.RequestID == "" {
				t.Fatalf("completed child %d: %+v, want %v", i, got, want)
			}
		}
		return failure.RequestID
	}

	// The direct call and nested reviewer jointly exhaust Alice's allowance.
	// The root still has USD 0.001 available when the verifier is refused.
	aliceRun := invoke(alice)
	aliceRoot := checkPartial(aliceRun, 2, branch)
	contains(t, aliceRun.Body, "alice-models", "the verifier reached Alice's exhausted budget")
	status := budgetStatusOf(t, e.mustCLI("budgets", "status", "alice-models", "-o", "json"))
	if status["spent"] != "0.002000" || status["reserved"] != "0.000000" || status["remaining"] != "0.000000" {
		t.Fatalf("Alice's budget after the partial run: %v", status)
	}
	out := e.mustCLI("usage", "records", "--budget", "alice-models", "-o", "json")
	var page usageledger.Page
	if err := json.Unmarshal([]byte(out.Out), &page); err != nil || len(page.Records) != 2 {
		t.Fatalf("Alice's budget records: %v %s", err, out.Out)
	}
	seenDirect, seenDescendant := false, false
	for _, rec := range page.Records {
		if rec.PrincipalID != aliceID || rec.Plane != usageledger.PlaneLLM || rec.QuotaAttemptID == "" || !slices.Contains(rec.BudgetIDs, "alice-models") {
			t.Fatalf("missing provider attribution and quota evidence: %+v", rec)
		}
		seenDirect = seenDirect || rec.RequestID == direct.Header.Get("X-Aiplex-Request-Id")
		seenDescendant = seenDescendant || (rec.RootRequestID == aliceRoot && rec.ParentRequestID != "" && rec.DelegationRunID != "")
	}
	if !seenDirect || !seenDescendant {
		t.Fatalf("the direct and nested provider calls must appear in the same budget: %s", out.Out)
	}

	// Bob reaches the root's own USD 0.002 ceiling, with two completed siblings.
	bobRoot := checkPartial(invoke(bob), 4, branch, verifier)
	if bobRoot == aliceRoot {
		t.Fatal("distinct principals received the same root request")
	}
	// Replaying Alice's idempotency key after a restart cannot repeat paid work.
	if err := e.stack.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}
	replay := invoke(alice)
	if replay.Status != http.StatusConflict || len(e.stack.Models.Requests()) != 4 || len(e.stack.ModelsB.Requests()) != 0 {
		t.Fatalf("partial run replay: %d %s", replay.Status, replay.Body)
	}
}
