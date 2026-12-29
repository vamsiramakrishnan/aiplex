package quotaplex

import (
	"context"
	"errors"
	"testing"
	"time"
)

// handoverReplicas returns engines for successive revisions of one policy on one store.
// Each revision allows ten tokens less than the one before and doubles their price.
func handoverReplicas(t *testing.T, revisions int, clock func() time.Time) []*Engine {
	t.Helper()
	store := NewMemoryStore()
	replicas := make([]*Engine, revisions)
	for i := range replicas {
		policy := engineFixturePolicy(clock())
		policy.Rates, policy.Concurrency = nil, nil
		policy.Revision += uint64(i)
		policy.Budgets[0].Limit -= int64(10 * i)
		policy.PriceBooks[0].Revision += uint64(i)
		policy.PriceBooks[0].Prices[0].Numerator <<= i
		replicas[i] = engineFixture(t, policy, clock, store)
	}
	engineActivate(t, replicas[0], "")
	return replicas
}

func (e *Engine) digest() string { return e.policy.Reference().Digest }

func requireStale(t *testing.T, e *Engine, attempt string) {
	t.Helper()
	if err := e.Ready(t.Context()); !errors.Is(err, ErrConflict) {
		t.Errorf("a replica whose policy no longer counts is ready: %v", err)
	}
	if decision := engineAdmit(t, e, engineFixtureDemand(e.clock(), attempt, 1)); decision.Allowed || decision.Reason != ReasonPolicyInactive {
		t.Errorf("a replica whose policy no longer counts admitted a call: %+v", decision)
	}
}

// While a rollout runs, replicas with the old and the new policy share one budget. Each
// applies its own limit and price, and no call is counted twice or left out.
func TestHandoverKeepsTheReplacedPolicyInForce(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	replicas := handoverReplicas(t, 2, func() time.Time { return now })
	old, current := replicas[0], replicas[1]
	current.SetHandover(10 * time.Minute)
	engineActivate(t, current, old.digest())
	now = now.Add(9 * time.Minute)

	if err := old.Ready(t.Context()); err != nil {
		t.Fatal("the old replica is not ready during the handover", err)
	}
	demand := engineFixtureDemand(now, "old", 60)
	if decision := engineAdmit(t, old, demand); !decision.Allowed || decision.Policy != old.policy.Reference() {
		t.Fatalf("the old replica refused a call during the handover: %+v", decision)
	}
	if decision := engineAdmit(t, current, engineFixtureDemand(now, "new", 35)); decision.Allowed {
		t.Fatal("60 and 35 tokens passed the new limit of 90")
	}
	if decision := engineAdmit(t, old, engineFixtureDemand(now, "old-second", 35)); !decision.Allowed {
		t.Fatalf("60 and 35 tokens are within the old limit of 100: %+v", decision)
	}
	key := engineBudgetKey(t, current, demand, "token-budget")
	if balance, err := current.BudgetBalance(t.Context(), "tenant", key); err != nil || balance.Held != 95 {
		t.Fatalf("the new replica doesn't see what the old one reserved: %+v %v", balance, err)
	}

	claim, err := old.ClaimDispatch(t.Context(), "tenant", "old")
	if err != nil {
		t.Fatal(err)
	}
	// Whoever settles the call, the price is the one of its admission: 3/2 per token.
	settlement := Settlement{TenantID: "tenant", AttemptID: "old", EventID: "old-usage", Claim: claim, Usage: Vector{"requests": 1, "tokens": 40}, ModelVersion: demand.Target.ModelVersion}
	if _, err := current.Settle(context.Background(), settlement); err != nil {
		t.Fatal(err)
	}
	if info, err := current.GetAttempt(t.Context(), "tenant", "old"); err != nil || info.Actual["usd"] != 60 {
		t.Fatalf("a call of the old replica was not booked at the old price: %v %v", info.Actual, err)
	}

	now = now.Add(time.Minute)
	requireStale(t, old, "late")
	if err := current.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestHandoverEnds(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	t.Run("at once without one", func(t *testing.T) {
		replicas := handoverReplicas(t, 2, func() time.Time { return start })
		engineActivate(t, replicas[1], replicas[0].digest())
		requireStale(t, replicas[0], "stale")
	})

	t.Run("each at its own time", func(t *testing.T) {
		now := start
		replicas := handoverReplicas(t, 3, func() time.Time { return now })
		for i := range 2 {
			now = start.Add(time.Duration(i) * 6 * time.Minute)
			replicas[i+1].SetHandover(10 * time.Minute)
			engineActivate(t, replicas[i+1], replicas[i].digest())
		}
		// The second rollout leaves the first policy the four minutes that it still has.
		for i, replaced := range replicas[:2] {
			if err := replaced.Ready(t.Context()); err != nil {
				t.Errorf("policy %d is not handed over: %v", i, err)
			}
		}
		now = start.Add(12 * time.Minute)
		requireStale(t, replicas[0], "first")
		if err := replicas[1].Ready(t.Context()); err != nil {
			t.Error("the second handover ended with the first", err)
		}
	})

	t.Run("with a change that applies at once", func(t *testing.T) {
		replicas := handoverReplicas(t, 3, func() time.Time { return start })
		replicas[1].SetHandover(10 * time.Minute)
		engineActivate(t, replicas[1], replicas[0].digest())
		engineActivate(t, replicas[2], replicas[1].digest())
		requireStale(t, replicas[0], "first")
		requireStale(t, replicas[1], "second")
	})

	t.Run("not again when a replica restarts", func(t *testing.T) {
		now := start
		replicas := handoverReplicas(t, 2, func() time.Time { return now })
		replicas[1].SetHandover(10 * time.Minute)
		engineActivate(t, replicas[1], replicas[0].digest())
		now = now.Add(9 * time.Minute)
		engineActivate(t, replicas[1], replicas[0].digest())
		now = now.Add(time.Minute)
		requireStale(t, replicas[0], "stale")
	})
}
