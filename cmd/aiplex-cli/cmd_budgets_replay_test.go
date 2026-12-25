package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestBudgetsReplayWindowsAndBaseline(t *testing.T) {
	start := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	parent := replayBudgetFixture("parent", "2")
	parent.Members = budgets.Members{}
	child := replayBudgetFixture("child", "1")
	child.Parent = parent.ID
	child.Partition = budgets.PartitionPerPrincipalModel
	baseline := child
	baseline.Limit.Amount = "2"

	r1 := replayRecordFixture("first", start)
	r1.FinishedAt = start.Add(3 * time.Minute)
	r2 := replayRecordFixture("second", start.Add(time.Minute))
	r3 := replayRecordFixture("third", start.Add(2*time.Minute))
	r3.ModelID = "other-model"
	r4 := replayRecordFixture("fourth", start.Add(24*time.Hour))
	// Real snapshots arrive newest first; the overlapping first record
	// consumes capacity in both scenarios until it finishes.
	report, err := replayBudgets(context.Background(), []usageledger.Record{r4, r3, r2, r1},
		mustReplayBudgetPolicy(t, child, parent), mustReplayBudgetPolicy(t, baseline, parent))
	if err != nil {
		t.Fatal(err)
	}
	if report.Replayed != 4 || report.Candidate.Allowed != 3 || report.Baseline.Allowed != 3 ||
		*report.NewlyAllowed != 1 || *report.NewlyRefused != 1 {
		t.Fatalf("report = %+v baseline = %+v", report, report.Baseline)
	}
	if len(report.Candidate.Refusals) != 1 || report.Candidate.Refusals[0] != (budgetReplayRefusal{
		Budget: "child", Reason: quotaplex.ReasonBudgetExhausted, Count: 1,
	}) || len(report.Baseline.Refusals) != 1 || report.Baseline.Refusals[0].Budget != "parent" {
		t.Fatalf("refusals = %+v / %+v", report.Candidate.Refusals, report.Baseline.Refusals)
	}
}

func TestBudgetsReplayGrossCostAndCoverage(t *testing.T) {
	start := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	cost := replayBudgetFixture("gross", "0.21")
	cost.Limit.Unit, cost.Limit.Currency, cost.MeteringBasis = budgets.UnitCost, "USD", budgets.MeteringBasisGross
	baseline := replayBudgetFixture("request-baseline", "5")
	first := replayRecordFixture("first", start)
	first.Cost = usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "10", Scale: 2}
	first.GrossCostUSD = "0.1500000"
	second := first
	second.ID, second.QuotaAttemptID = "second", "q-second"
	second.StartedAt, second.FinishedAt = start.Add(time.Minute), start.Add(2*time.Minute)
	free := replayRecordFixture("free", start)
	free.Cost = usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "0", Scale: 6}
	free.GrossCostUSD = "0.000000"
	unknown := replayRecordFixture("unknown", start)
	unknown.Cost = usageledger.Cost{Basis: usageledger.BasisEstimated, Currency: "USD", Amount: "10", Scale: 2}
	unknown.GrossCostUSD = "0.20"
	reported := replayRecordFixture("reported", start)
	reported.Source = usageledger.SourceReported
	report, err := replayBudgets(context.Background(), []usageledger.Record{first, second, free, unknown, reported},
		mustReplayBudgetPolicy(t, cost), mustReplayBudgetPolicy(t, baseline))
	if err != nil {
		t.Fatal(err)
	}
	if report.Replayed != 3 || report.Candidate.Allowed != 2 || report.Candidate.Refused != 1 ||
		report.Baseline.Allowed != 3 || *report.NewlyRefused != 1 ||
		report.Excluded["unknown_settled_gross_usd"] != 1 || report.Excluded["non_managed_source"] != 1 {
		t.Fatalf("report = %+v baseline = %+v", report, report.Baseline)
	}
}

func TestBudgetsReplayCommandUsesSnapshot(t *testing.T) {
	t.Setenv("AIPLEX_CONTEXT", "unavailable")
	start := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	budgetFile, ledgerFile := filepath.Join(dir, "budgets.json"), filepath.Join(dir, "ledger.json")
	writeJSON := func(path string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	budget := replayBudgetFixture("spend", "0.15")
	budget.Limit.Unit, budget.Limit.Currency, budget.MeteringBasis = budgets.UnitCost, "USD", budgets.MeteringBasisGross
	writeJSON(budgetFile, []budgets.Budget{budget})
	records := []usageledger.Record{replayRecordFixture("r1", start), replayRecordFixture("r2", start.Add(time.Minute))}
	for i := range records {
		records[i].Cost = usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "10", Scale: 2}
		records[i].GrossCostUSD = "0.10"
	}
	for _, truncated := range []bool{false, true} {
		writeJSON(ledgerFile, budgetReplayLedger{
			Records:   records,
			Truncated: &truncated,
		})
		out := &bytes.Buffer{}
		root := newTestRootCmd(t)
		root.SetOut(out)
		root.SetArgs([]string{"budgets", "replay", "--budgets", budgetFile, "--records", ledgerFile, "-o", "json"})
		err := root.Execute()
		if truncated {
			if err == nil || !strings.Contains(err.Error(), "truncated=false") || out.Len() != 0 {
				t.Fatalf("truncated snapshot returned %q and %v", out.String(), err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var report budgetReplayReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if report.Replayed != 2 || report.Candidate.Refused != 1 || report.Baseline != nil {
			t.Fatalf("report = %+v", report)
		}
	}
}

func mustReplayBudgetPolicy(t *testing.T, specs ...budgets.Budget) *budgetReplayPolicy {
	t.Helper()
	policy, err := newBudgetReplayPolicy(specs)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func replayBudgetFixture(id, amount string) budgets.Budget {
	return budgets.Budget{
		ID: id, Limit: budgets.Limit{Unit: budgets.UnitRequests, Amount: amount},
		Window:  budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
		Members: budgets.Members{AccessPoints: []string{"ide"}},
	}
}

func replayRecordFixture(id string, started time.Time) usageledger.Record {
	return usageledger.Record{
		ID: id, TenantID: "replay-tenant", Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged,
		StartedAt: started, FinishedAt: started.Add(time.Second), Status: usageledger.StatusOK,
		AccessPointID: "ide", PrincipalID: "alice", Provider: "example", ResourceID: "surface",
		ModelID: "model", Operation: "generate", ProviderStatus: 200, Requests: 1, QuotaAttemptID: "q-" + id,
		Cost: usageledger.UnknownCost(),
	}
}

func TestBudgetsReplayReturnsOutputError(t *testing.T) {
	if err := renderBudgetReplay(failedReplayOutput{}, budgetReplayReport{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write failure was lost: %v", err)
	}
}

type failedReplayOutput struct{}

func (failedReplayOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestBudgetsReplayModelPartitionFiltersBeforeCharging(t *testing.T) {
	start := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	b := replayBudgetFixture("model-seat", "1")
	b.Partition = budgets.PartitionPerPrincipalModel
	b.Members.Providers = []string{"example"}
	b.Members.Models = []string{"model"}
	records := []usageledger.Record{
		replayRecordFixture("first", start),
		replayRecordFixture("second", start.Add(time.Minute)),
		replayRecordFixture("other-provider", start.Add(2*time.Minute)),
		replayRecordFixture("other-model", start.Add(3*time.Minute)),
	}
	records[2].Provider = "other"
	records[3].ModelID = "other"
	report, err := replayBudgets(context.Background(), records, mustReplayBudgetPolicy(t, b), nil)
	if err != nil {
		t.Fatal(err)
	}
	if report.Candidate.Unmatched != 2 || report.Candidate.Refused != 1 || report.Candidate.Allowed != 3 {
		t.Fatalf("provider/model filters changed in replay: %+v", report.Candidate)
	}
}
