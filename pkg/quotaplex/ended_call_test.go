package quotaplex

import (
	"testing"
)

func requirePlace(t *testing.T, engine *Engine, attempt string, free bool) {
	t.Helper()
	decision := engineAdmit(t, engine, engineFixtureDemand(engine.clock(), attempt, 1))
	if decision.Allowed != free || !free && decision.Reason != ReasonConcurrencyExhausted {
		t.Fatalf("%s: a place is free: want %v, got %+v", attempt, free, decision)
	}
}

// With a limit of one open call, a call that the provider ended lets the next one in and
// keeps its reservation. Whatever settles it later gives nothing back a second time.
func TestCallEndedByTheProviderGivesItsPlaceBackOnce(t *testing.T) {
	engine, now := sharedConcurrencyFixture(t)
	key := engineBudgetKey(t, engine, engineFixtureDemand(now, "any", 1), "token-budget")
	admitSharedConcurrency(t, engine, now, "failed")
	failed := claimSharedConcurrency(t, engine, "failed")
	requirePlace(t, engine, "while it runs", false)
	for range 2 { // a repeated report changes nothing
		if err := engine.MarkUnknown(t.Context(), failed, UnknownProviderEnded); err != nil {
			t.Fatal(err)
		}
	}
	if balance, err := engine.BudgetBalance(t.Context(), "tenant", key); err != nil || balance.Held != 1 {
		t.Fatalf("the failed call lost its reservation: %+v %v", balance, err)
	}

	requirePlace(t, engine, "next", true)
	requirePlace(t, engine, "one too many", false)
	settleSharedConcurrency(t, engine, failed)
	requirePlace(t, engine, "after the settlement", false)
	settleSharedConcurrency(t, engine, claimSharedConcurrency(t, engine, "next"))
	requirePlace(t, engine, "after both", true)
}

func TestCallGivenUpHereKeepsItsPlace(t *testing.T) {
	for _, reason := range []string{UnknownClientDisconnected, UnknownAwaitingResults, UnknownModelMismatch, unknownReplicaLost, "terminal usage unavailable"} {
		engine, now := sharedConcurrencyFixture(t)
		admitSharedConcurrency(t, engine, now, "open")
		if err := engine.MarkUnknown(t.Context(), claimSharedConcurrency(t, engine, "open"), reason); err != nil {
			t.Fatal(reason, err)
		}
		requirePlace(t, engine, "after "+reason, false)
	}
}

// A replica that was taken for lost reports that the provider ended the call.
func TestLateReportOfAnEndedCallGivesItsPlaceBack(t *testing.T) {
	engine, now := sharedConcurrencyFixture(t)
	admitSharedConcurrency(t, engine, now, "call")
	claim := claimSharedConcurrency(t, engine, "call")
	for _, reason := range []string{unknownReplicaLost, UnknownProviderEnded} {
		if err := engine.MarkUnknown(t.Context(), claim, reason); err != nil {
			t.Fatal(err)
		}
	}
	requirePlace(t, engine, "next", true)
}

// Nested calls use the place of their parent. It stays taken as long as one of them may
// need it.
func TestEndedCallsShareAPlace(t *testing.T) {
	engine, now := sharedConcurrencyFixture(t)
	admitSharedConcurrency(t, engine, now, "parent")
	parent := claimSharedConcurrency(t, engine, "parent")
	admitSharedConcurrency(t, engine, now, "child", "parent")
	child := claimSharedConcurrency(t, engine, "child")
	if err := engine.MarkUnknown(t.Context(), child, UnknownProviderEnded); err != nil {
		t.Fatal(err)
	}
	requirePlace(t, engine, "the parent still runs", false)
	admitSharedConcurrency(t, engine, now, "second child", "parent")
	second := claimSharedConcurrency(t, engine, "second child")
	if err := engine.MarkUnknown(t.Context(), parent, UnknownProviderEnded); err != nil {
		t.Fatal(err)
	}
	requirePlace(t, engine, "the second child still runs", false)
	settleSharedConcurrency(t, engine, child)
	settleSharedConcurrency(t, engine, second)
	settleSharedConcurrency(t, engine, parent)
	requirePlace(t, engine, "all are settled", true)
	requirePlace(t, engine, "one place only", false)
}
