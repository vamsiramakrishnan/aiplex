package quotaplex

import (
	"errors"
	"testing"
	"time"
)

func TestTaskSnapshotTracksDecisionsAndDebt(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	store := NewMemoryStore()
	e := engineFixture(t, costPolicy(now), func() time.Time { return now }, store)
	engineActivate(t, e, "")
	budgets := []TaskBudget{
		{ID: "run/requests", Unit: DrawRequests, Period: drawPeriod(now), Limit: 3, VerifyReserve: 1},
		{ID: "run/usd", Unit: DrawCost, Scale: 6, Period: drawPeriod(now), Limit: 30, VerifyReserve: 6},
	}
	demand := func(id string, bound int64, verify bool) Demand {
		t.Helper()
		d := engineFixtureDemand(now, id, bound)
		for _, b := range budgets {
			draws := b.WorkDraws
			if verify {
				draws = b.VerificationDraws
			}
			limits, err := draws()
			if err != nil {
				t.Fatal(err)
			}
			d.Budgets = append(d.Budgets, limits...)
		}
		return d
	}
	ids := []string{"paid", "lost", "refused", "canceled", "before-admission", "check"}
	canceled := demand("canceled", 1, false)
	if !engineAdmit(t, e, canceled).Allowed {
		t.Fatal("initial admission failed")
	}
	if err := e.Abort(ctx, "tenant", canceled.AttemptID); err != nil {
		t.Fatal(err)
	}
	paid := demand("paid", 10, false)
	if !engineAdmit(t, e, paid).Allowed {
		t.Fatal("work refused")
	}
	drawSettle(t, e, paid, Vector{"tokens": 10, "requests": 1}, "paid-event")
	unknownFixture(t, e, demand("lost", 4, false))
	if engineAdmit(t, e, demand("refused", 1, false)).Allowed {
		t.Fatal("work spent the verification reserve")
	}
	check := demand("check", 4, true)
	claim := lifecycleClaim(t, e, check)
	// The 4-token bound was wrong. Preserve the 8-token observation and all
	// unresolved exposure after the original admission window has closed.
	now = now.Add(24 * time.Hour)
	if _, err := e.Settle(ctx, Settlement{TenantID: "tenant", AttemptID: check.AttemptID,
		Claim: claim, Usage: Vector{"tokens": 8, "requests": 1}, EventID: "check-event"}); err != nil {
		t.Fatal(err)
	}
	err := store.View(ctx, "tenant", func(tx Tx) error {
		b, d, err := ReadTaskSnapshot(tx, e.PolicyID(), budgets, ids)
		if err != nil {
			return err
		}
		if len(b) != 2 || b[0].Consumed != 2 || b[0].Held != 1 || b[0].Available != 0 ||
			b[1].Consumed != 27 || b[1].Held != 6 || b[1].Available != -3 {
			t.Fatalf("task snapshot lost debt or double counted work: %+v", b)
		}
		if len(d) != len(ids) || !d[5].Overrun {
			t.Fatalf("missing attempt or overrun: %+v", d)
		}
		for i, state := range []string{"settled", "unknown", "denied", "aborted", "pending", "settled"} {
			if d[i].AttemptID != ids[i] || d[i].State != state {
				t.Fatalf("expected %s in state %s, got %+v", ids[i], state, d[i])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTaskSnapshotRejectsMismatchedRecords(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	store := NewMemoryStore()
	e := engineFixture(t, drawPolicy(now), func() time.Time { return now }, store)
	engineActivate(t, e, "")
	task := TaskBudget{ID: "run", Unit: DrawRequests, Period: drawPeriod(now), Limit: 2, VerifyReserve: 1}
	draws, err := task.WorkDraws()
	if err != nil {
		t.Fatal(err)
	}
	d := engineFixtureDemand(now, "work", 1)
	d.Budgets = draws
	if !engineAdmit(t, e, d).Allowed {
		t.Fatal("work refused")
	}
	read := func(policyID string, b TaskBudget, ids ...string) error {
		return store.View(ctx, "tenant", func(tx Tx) error {
			_, _, err := ReadTaskSnapshot(tx, policyID, []TaskBudget{b}, ids)
			return err
		})
	}
	other := task
	other.ID = "other"
	if !errors.Is(read(e.PolicyID(), other, "work"), ErrConflict) || !errors.Is(read("other-policy", task, "work"), ErrConflict) {
		t.Fatal("an attempt belonging to another task or policy was reported")
	}
	if read(e.PolicyID(), task, "work", "work") == nil || read(e.PolicyID(), task, "") == nil ||
		!errors.Is(read(e.PolicyID(), task, make([]string, MaxTransactionRecords)...), ErrTransactionLimit) {
		t.Fatal("accepted invalid attempt coordinates")
	}
	key := DrawKey(e.PolicyID(), draws[0], Window{Start: task.Period.Start, End: task.Period.End})
	if err := store.Update(ctx, "tenant", func(tx Tx) error { return tx.Delete(budgetKind, key) }); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(read(e.PolicyID(), task, "work"), ErrConflict) {
		t.Fatal("missing task counter was reported as a full balance")
	}
}
