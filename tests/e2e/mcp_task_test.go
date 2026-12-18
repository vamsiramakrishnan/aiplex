//go:build e2e

package e2e

import (
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/mcpcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Run a pinned check through the real CLI, keep the gateway's database across
// a restart, and count actual tool calls independently of the task receipt.
func TestMCPTaskVerification(t *testing.T) {
	e, _ := budgetEnv(t, func(o *devstack.Options) {
		o.Env = append(o.Env, "AIPLEX_STORAGE_BACKEND=sqlite", "AIPLEX_SQLITE_PATH="+filepath.Join(t.TempDir(), "task.db"))
	})
	e.mustCLI("budgets", "create", "task-team", "--unit", "cost", "--currency", "USD",
		"--amount", "0.010", "--window", "rolling", "--hours", "6", "--access-point", "local", "--include-tool-calls")

	command := func(calls int, success bool, args ...string) result {
		t.Helper()
		before := len(e.stack.MCP.CallBodies())
		r := e.cli(append([]string{"mcp", "task", "local"}, args...)...)
		notContains(t, r.Out+r.Err, "local-tools__add", "receipt omits code")
		if got := len(e.stack.MCP.CallBodies()) - before; got != calls || (r.Code == 0) != success || r.Code < 0 {
			t.Fatalf("%v: expected %d calls and success=%v, got %d calls, %s", args, calls, success, got, r)
		}
		if len(e.stack.KeyedMCP.CallBodies()) != 0 || len(e.stack.Models.Requests()) != 0 || len(e.stack.ModelsB.Requests()) != 0 {
			t.Fatal("task dispatched outside its declared read tools")
		}
		return r
	}
	read := func(r result, state string) mcpcode.TaskReceipt {
		t.Helper()
		var doc mcpcode.TaskReceipt
		if err := json.Unmarshal([]byte(r.Out), &doc); err != nil || doc.State != state || (state != "planned" && doc.ID == "") {
			t.Fatalf("expected %s receipt: %v %s", state, err, r)
		}
		return doc
	}
	checkPaid := func(doc mcpcode.TaskReceipt) {
		t.Helper()
		want := []mcpcode.TaskBalance{
			{Unit: "requests", Limit: 2, VerifyReserve: 1, Settled: 2},
			{Unit: "cost", Currency: "USD", Scale: 6, Limit: 4000, VerifyReserve: 2000, Settled: 4000},
		}
		if !slices.Equal(doc.Budgets, want) || len(doc.Attempts) != 2 {
			t.Fatalf("wrong task totals: %+v", doc)
		}
		for i, phase := range []string{"work", "verify"} {
			a := doc.Attempts[i]
			if a.Phase != phase || a.State != "settled" || a.RequestID == "" || a.AttemptID == "" || a.Payer != "dev" || a.Overrun {
				t.Fatalf("%s missing dispatch evidence: %+v", phase, doc)
			}
		}
		if doc.Attempts[0].RequestID == doc.Attempts[1].RequestID || doc.Attempts[0].AttemptID == doc.Attempts[1].AttemptID {
			t.Fatalf("work and verification share one dispatch: %+v", doc)
		}
	}
	const verify = `call('local-tools__echo', {'text': input.input.expected}).content[0].text == input.value`
	task := func(expected, verifier, limit, pin string) string {
		doc := mcpcode.TaskSpec{
			Source: `call('local-tools__add', input.counts).content[0].text`,
			Verify: verifier, Contract: pin,
			Input:    map[string]any{"counts": map[string]int{"a": 5, "b": 7}, "expected": expected},
			MaxCalls: 2, VerifyCalls: 1, MaxUSD: limit, VerifyUSD: "0.002",
		}
		return writeFile(t, "task.json", doc)
	}

	plan := read(command(0, true, "--plan", task("12", verify, "0.004", "")), "planned")
	pin := plan.Contract
	if digest, err := hex.DecodeString(pin); err != nil || len(digest) != 32 || pin != strings.ToLower(pin) || len(plan.Attempts) != 0 {
		t.Fatalf("invalid plan: %+v", plan)
	}
	file := task("12", verify, "0.004", pin)
	passed := read(command(2, true, "--run", file, "--key", "ci-1"), "passed")
	if passed.Contract != pin {
		t.Fatalf("run changed reviewed contract: %+v", passed)
	}
	checkPaid(passed)
	if err := e.stack.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, r := range []result{command(0, true, "--get", "ci-1"), command(0, true, "--run", file, "--key", "ci-1")} {
		if got := read(r, "passed"); !reflect.DeepEqual(got, passed) {
			t.Fatalf("receipt changed after restart: %+v vs %+v", got, passed)
		}
	}

	// A different input needs a fresh key. Changing the verifier needs a
	// fresh review. Neither refusal may reach the mock server.
	wrong := task("13", verify, "0.004", pin)
	conflict := command(0, false, "--run", wrong, "--key", "ci-1")
	contains(t, conflict.Err, "different task", "changed input reused a prior key")
	changed := task("12", strings.Replace(verify, "==", "!=", 1), "0.004", pin)
	stale := command(0, false, "--run", changed, "--key", "stale")
	contains(t, stale.Err, "contract changed", "changed verifier accepted old contract")
	if conflict.Code != 5 || stale.Code != 5 {
		t.Fatalf("expected CLI conflict exit 5 for both refusals, got %d and %d", conflict.Code, stale.Code)
	}

	// A one-micro-USD shortfall must stop work before the first dispatch.
	short := task("12", verify, "0.003999", "")
	denied := read(command(0, false, "--run", short, "--key", "short"), "incomplete")
	if denied.Reason != "budget_exhausted" || len(denied.Budgets) != 2 || denied.Budgets[0].Available != 2 || denied.Budgets[1].Available != 3999 {
		t.Fatalf("denial left a partial debit: %+v", denied)
	}

	// Disagreement costs the same as success. The user's remaining shared
	// budget now funds only the work phase of one more task.
	failed := read(command(2, false, "--run", wrong, "--key", "ci-2"), "failed")
	checkPaid(failed)
	if got := read(command(0, true, "--get", "ci-2"), "failed"); !reflect.DeepEqual(got, failed) {
		t.Fatalf("failed receipt changed: %+v vs %+v", got, failed)
	}
	partial := read(command(1, false, "--run", file, "--key", "ci-3"), "incomplete")
	if partial.Reason != "budget_exhausted" || len(partial.Budgets) != 2 || partial.Budgets[0].Settled != 1 || partial.Budgets[1].Settled != 2000 {
		t.Fatalf("missing work charge after verifier refusal: %+v", partial)
	}
	status := budgetStatusOf(t, e.mustCLI("budgets", "status", "task-team", "-o", "json"))
	if status["spent"] != "0.010000" || status["reserved"] != "0.000000" {
		t.Fatalf("unexpected ordinary budget totals: %v", status)
	}
	var page usageledger.Page
	out := e.mustCLI("usage", "records", "--budget", "task-team", "-o", "json")
	if err := json.Unmarshal([]byte(out.Out), &page); err != nil {
		t.Fatal(err)
	}
	byAttempt := map[string]string{}
	for _, rec := range page.Records {
		if rec.Plane == usageledger.PlaneMCP && rec.Status == usageledger.StatusOK {
			byAttempt[rec.QuotaAttemptID] = rec.RequestID
		}
	}
	if len(byAttempt) != 5 {
		t.Fatalf("expected five distinct paid MCP attempts: %s", out.Out)
	}
	for _, doc := range []mcpcode.TaskReceipt{passed, failed, partial} {
		for _, a := range doc.Attempts {
			if a.State == "settled" && byAttempt[a.AttemptID] != a.RequestID {
				t.Fatalf("settled task attempt absent from ordinary usage records: %+v", a)
			}
		}
	}
}
