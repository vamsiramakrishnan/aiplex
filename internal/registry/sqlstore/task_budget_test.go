package sqlstore

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// Each token costs one micro-USD gross. A discount makes using the net price
// by accident observable at both reservation and settlement.
func taskBudgetReplicas(t *testing.T, now time.Time) func() [2]*quotaplex.Engine {
	t.Helper()
	p := sqliteLinPolicy(now)
	p.Sharing = nil
	p.Budgets = p.Budgets[:1]
	p.Budgets[0].Limit = 1_000_000
	p.Meters["tokens"] = quotaplex.Meter{ID: "tokens", Unit: "tokens", Billable: true}
	p.Meters["usd"] = quotaplex.Meter{ID: "usd", Unit: "money", Currency: "USD", Scale: 6}
	p.PriceBooks = []quotaplex.PriceBook{{
		ID: "prices", Revision: 1,
		Prices:    []quotaplex.UnitPrice{{MeterID: "tokens", MoneyMeterID: "usd", Numerator: 1, Denominator: 1}},
		Discounts: []quotaplex.ContractDiscount{{ID: "half", PercentBasisPoints: 5000, EffectiveFrom: p.EffectiveAt}},
	}}
	policy, err := quotaplex.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tasks.db")
	var pools [2]*Store
	return func() (engines [2]*quotaplex.Engine) {
		t.Helper()
		if pools[0] != nil {
			if err := errors.Join(pools[0].Close(), pools[1].Close()); err != nil {
				t.Fatal(err)
			}
		}
		for i := range pools {
			pool, err := Open(t.Context(), DialectSQLite, path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = pool.Close() })
			pools[i] = pool
			engines[i], err = quotaplex.NewEngine(policy, pool.QuotaStore(), func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
		}
		return engines
	}
}

// Exploration draws against both the task and a smaller ceiling. Verification
// uses the same task counter and still has to fit the ordinary payer budget.
func TestSQLiteTaskVerificationReserve(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)
	open := taskBudgetReplicas(t, now)
	engines := open()
	if err := engines[0].Activate(ctx, ""); err != nil {
		t.Fatal(err)
	}
	period := quotaplex.Period{Kind: "fixed", Start: now, End: now.Add(time.Hour)}
	budget := quotaplex.TaskBudget{ID: "task-1", Period: period, Unit: quotaplex.DrawCost, Scale: 6, Limit: 200_000, VerifyReserve: 40_000}
	explore, err := budget.WorkDraws()
	if err != nil || len(explore) != 2 {
		t.Fatalf("work draws: %+v %v", explore, err)
	}
	verification, err := budget.VerificationDraws()
	if err != nil || len(verification) != 1 {
		t.Fatalf("verification draws: %+v %v", verification, err)
	}
	task, work := explore[0], explore[1]
	payer := quotaplex.BudgetDraw{
		ID: "payer", Unit: quotaplex.DrawCost, Limit: 240_000, Currency: "USD", Scale: 6,
		MeteringBasis: quotaplex.MeteringBasisGross, OnUnknownCost: quotaplex.UnknownCostDeny, Period: period,
	}
	demand := func(id string, bound int64, extra ...quotaplex.BudgetDraw) quotaplex.Demand {
		d := sqliteLinDemand(now, id, "lender", bound)
		d.Budgets = append([]quotaplex.BudgetDraw{payer}, extra...)
		return d
	}
	check := func(draw quotaplex.BudgetDraw, held, spent int64) {
		t.Helper()
		for i, e := range engines {
			b, err := e.DrawBalance(ctx, "tenant", draw, now)
			if err != nil || b.Held != held || b.Consumed != spent || b.Available != draw.Limit-held-spent {
				t.Fatalf("replica %d %s: want held=%d spent=%d, got %+v %v", i, draw.ID, held, spent, b, err)
			}
		}
	}

	const bound = 40_000
	var workers [20]func()
	var decisions [20]quotaplex.Decision
	for i := range workers {
		workers[i] = func() {
			d := demand(fmt.Sprintf("worker-%d", i), bound, explore...)
			decision, err := engines[i%2].Admit(ctx, d)
			if err != nil {
				t.Errorf("worker %d: %v", i, err)
			}
			decisions[i] = decision
		}
	}
	runSQLiteConcurrentPhase(workers[:]...)
	var admitted []string
	for _, d := range decisions {
		if d.Allowed {
			admitted = append(admitted, d.AttemptID)
		} else if d.Reason != quotaplex.ReasonBudgetExhausted || d.BudgetID != work.ID {
			t.Fatalf("unexpected refusal: %+v", d)
		}
	}
	if len(admitted) != 4 {
		t.Fatalf("expected four workers and four cents reserved for verification, admitted %v", admitted)
	}
	check(task, 160_000, 0)
	check(work, 160_000, 0)
	check(payer, 160_000, 0)

	claim := func(id string) quotaplex.DispatchClaim {
		t.Helper()
		c, err := engines[0].ClaimDispatch(ctx, "tenant", id)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	settle := func(e *quotaplex.Engine, c quotaplex.DispatchClaim, used int64) {
		t.Helper()
		d, err := e.Settle(ctx, quotaplex.Settlement{
			TenantID: "tenant", AttemptID: c.AttemptID, Claim: c, EventID: "event-" + c.AttemptID,
			Usage: quotaplex.Vector{"tokens": used, "requests": 1}, ModelVersion: "resolved-v1",
		})
		if err != nil || d.State != "settled" {
			t.Fatalf("settlement: %+v %v", d, err)
		}
	}
	lost := claim(admitted[0])
	if err := engines[1].MarkUnknown(ctx, lost, "lost response"); err != nil {
		t.Fatal(err)
	}
	for _, id := range admitted[1:] {
		settle(engines[1], claim(id), bound)
	}
	engines = open()
	replay, err := engines[1].Admit(ctx, demand(lost.AttemptID, bound, explore...))
	if err != nil || replay.State != "unknown" {
		t.Fatalf("unknown work was not preserved: %+v %v", replay, err)
	}
	if _, err := engines[0].ClaimDispatch(ctx, "tenant", lost.AttemptID); !errors.Is(err, quotaplex.ErrDispatchClaimed) {
		t.Fatalf("worker dispatched twice: %v", err)
	}
	admit := func(d quotaplex.Demand, refusal string) {
		t.Helper()
		result, err := engines[1].Admit(ctx, d)
		if err != nil || result.Allowed != (refusal == "") || (refusal != "" && (result.Reason != quotaplex.ReasonBudgetExhausted || result.BudgetID != refusal)) {
			t.Fatalf("%s: expected refusal %q, got %+v %v", d.AttemptID, refusal, result, err)
		}
	}
	admit(demand("fifth", bound, explore...), work.ID)
	check(work, 40_000, 120_000)

	// An unrelated hold leaves the payer exactly one micro-USD short.
	admit(demand("other-task", 40_001), "")
	admit(demand("blocked-check", bound, verification...), payer.ID)
	check(task, 40_000, 120_000)
	check(payer, 80_001, 120_000)
	if err := engines[0].Abort(ctx, "tenant", "other-task"); err != nil {
		t.Fatal(err)
	}

	admit(demand("verify", bound, verification...), "")
	verify := claim("verify")
	if _, err := engines[1].ClaimDispatch(ctx, "tenant", "verify"); !errors.Is(err, quotaplex.ErrDispatchClaimed) {
		t.Fatalf("verification dispatched twice: %v", err)
	}
	check(task, 80_000, 120_000)
	admit(demand("extra-check", 1, verification...), task.ID)
	settle(engines[1], verify, bound)
	check(task, 40_000, 160_000)
	check(work, 40_000, 120_000)

	// Late evidence arrives twice. Only the unused three cents become available.
	for _, e := range engines {
		settle(e, lost, 10_000)
		check(work, 0, 130_000)
		check(task, 0, 170_000)
		check(payer, 0, 170_000)
	}
}
