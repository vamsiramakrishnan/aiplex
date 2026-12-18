package quotaplex

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestTaskBudgetRequiresTwoFiniteAllowances(t *testing.T) {
	b := TaskBudget{ID: "t", Unit: DrawRequests, Period: drawPeriod(time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)), Limit: 5, VerifyReserve: 1}
	for _, edit := range []func(*TaskBudget){
		func(x *TaskBudget) { x.ID = "" },
		func(x *TaskBudget) { x.Unit = DrawTokens },
		func(x *TaskBudget) { x.Scale = 1 },
		func(x *TaskBudget) { x.VerifyReserve = 0 },
		func(x *TaskBudget) { x.VerifyReserve = -1 },
		func(x *TaskBudget) { x.VerifyReserve = x.Limit },
		func(x *TaskBudget) { x.Limit = math.MinInt64 },
		func(x *TaskBudget) { x.Period = Period{Kind: "rolling", Duration: time.Hour} },
	} {
		invalid := b
		edit(&invalid)
		if _, err := invalid.WorkDraws(); err == nil {
			t.Fatalf("accepted invalid task: %+v", invalid)
		}
		if _, err := invalid.VerificationDraws(); err == nil {
			t.Fatalf("accepted invalid verification: %+v", invalid)
		}
	}
}

func TestTaskBudgetReservesVerificationAcrossEngines(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	store := NewMemoryStore()
	first := engineFixture(t, drawPolicy(now), clock, store)
	second := engineFixture(t, drawPolicy(now), clock, store)
	engineActivate(t, first, "")
	task := TaskBudget{ID: "server-id", Unit: DrawRequests, Period: drawPeriod(now), Limit: 3, VerifyReserve: 1}
	work, err := task.WorkDraws()
	if err != nil {
		t.Fatal(err)
	}
	verify, err := task.VerificationDraws()
	if err != nil {
		t.Fatal(err)
	}
	demand := func(id string, draws []BudgetDraw) Demand {
		d := engineFixtureDemand(now, id, 1)
		d.Budgets = draws
		return d
	}
	unknownFixture(t, first, demand("lost", work))
	paid := demand("paid", work)
	if d := engineAdmit(t, first, paid); !d.Allowed {
		t.Fatal(d)
	}
	drawSettle(t, first, paid, Vector{"requests": 1, "tokens": 1}, "paid-event")
	if d := engineAdmit(t, second, demand("excess", work)); d.Allowed || d.Reason != ReasonBudgetExhausted {
		t.Fatalf("work spent protected verification capacity: %+v", d)
	}
	check := demand("verify", verify)
	if d := engineAdmit(t, second, check); !d.Allowed {
		t.Fatal(d)
	}
	drawSettle(t, second, check, Vector{"requests": 1, "tokens": 1}, "verify-event")
	if d := engineAdmit(t, first, demand("repeat", verify)); d.Allowed || d.Reason != ReasonBudgetExhausted {
		t.Fatalf("verification escaped the parent ceiling: %+v", d)
	}
	b, err := first.DrawBalance(ctx, "tenant", work[0], now)
	if err != nil || b.Held != 1 || b.Consumed != 2 || b.Available != 0 {
		t.Fatalf("task did not conserve settled and uncertain calls: %+v %v", b, err)
	}
}
