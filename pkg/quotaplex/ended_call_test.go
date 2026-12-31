package quotaplex

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"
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

// The provider can end the call of a parent while nested calls still run. The last of them
// gives the place back, however it ends. The settlement of the parent does not repeat that.
func TestLastNestedCallGivesThePlaceOfAnEndedCallBack(t *testing.T) {
	for name, end := range map[string]func(*testing.T, *Engine, string){
		"settled": func(t *testing.T, engine *Engine, attempt string) {
			settleSharedConcurrency(t, engine, claimSharedConcurrency(t, engine, attempt))
		},
		"aborted": func(t *testing.T, engine *Engine, attempt string) {
			if err := engine.Abort(t.Context(), "tenant", attempt); err != nil {
				t.Fatal(err)
			}
		},
		"ended by the provider": func(t *testing.T, engine *Engine, attempt string) {
			if err := engine.MarkUnknown(t.Context(), claimSharedConcurrency(t, engine, attempt), UnknownProviderEnded); err != nil {
				t.Fatal(err)
			}
		},
		"given up, then settled": func(t *testing.T, engine *Engine, attempt string) {
			claim := claimSharedConcurrency(t, engine, attempt)
			if err := engine.MarkUnknown(t.Context(), claim, UnknownClientDisconnected); err != nil {
				t.Fatal(err)
			}
			requirePlace(t, engine, attempt+" may still run", false)
			settleSharedConcurrency(t, engine, claim)
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Only the parent tells who owns a permit that comes from further up.
			engine, now := sharedConcurrencyFixture(t, attemptKind)
			admitSharedConcurrency(t, engine, now, "parent")
			parent := claimSharedConcurrency(t, engine, "parent")
			admitSharedConcurrency(t, engine, now, "child", "parent")
			admitSharedConcurrency(t, engine, now, "grandchild", "child")
			admitSharedConcurrency(t, engine, now, "sibling", "parent")
			if err := engine.MarkUnknown(t.Context(), parent, UnknownProviderEnded); err != nil {
				t.Fatal(err)
			}
			for _, nested := range []string{"child", "sibling", "grandchild"} {
				requirePlace(t, engine, "until the end of the "+nested, false)
				end(t, engine, nested)
			}
			requirePlace(t, engine, "after the last nested call", true)
			requirePlace(t, engine, "one place only", false)
			settleSharedConcurrency(t, engine, parent)
			requirePlace(t, engine, "after the settlement of the parent", false)
		})
	}
}

// Replicas of earlier releases leave the place taken when the last nested call is over. The
// recovery gives it back, unless the parent has been settled in the meantime.
func TestRecoveryGivesAPlaceBackThatAnEarlierReleaseKept(t *testing.T) {
	for _, settled := range []bool{false, true} {
		t.Run(fmt.Sprintf("settled=%t", settled), func(t *testing.T) {
			engine, now := sharedConcurrencyFixture(t)
			worker, err := NewRecovery(engine, nil)
			if err != nil {
				t.Fatal(err)
			}
			admitSharedConcurrency(t, engine, now, "parent")
			parent := claimSharedConcurrency(t, engine, "parent")
			admitSharedConcurrency(t, engine, now, "child", "parent")
			if err := engine.MarkUnknown(t.Context(), parent, UnknownProviderEnded); err != nil {
				t.Fatal(err)
			}
			// The end of the child as such a release records it.
			if err := engine.store.Update(t.Context(), "tenant", func(tx Tx) error {
				for _, id := range []string{"parent", "child"} {
					var record attemptRecord
					if err := tx.Get(attemptKind, id, &record); err != nil {
						return err
					}
					if record.ConcurrencyReferences = nil; id == "child" {
						record.Decision.State = "aborted"
					}
					if err := tx.Put(attemptKind, id, record); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			requirePlace(t, engine, "before the recovery", false)
			if settled {
				settleSharedConcurrency(t, engine, parent)
				if err := engine.releaseIdlePermits(t.Context(), "tenant", "parent"); err != nil {
					t.Fatal(err)
				}
			} else {
				requireSweep(t, worker)
				requireAttempt(t, engine, "parent", "unknown", UnknownProviderEnded)
			}
			requirePlace(t, engine, "afterwards", true)
			requireSweep(t, worker)
			settleSharedConcurrency(t, engine, parent)
			requirePlace(t, engine, "one place only", false)
		})
	}
}

// In whatever order nested calls start and end, each family of calls has a place as long as
// one of them may still run, and no longer.
func TestPlacesAreTakenByCallsThatMayRun(t *testing.T) {
	type call struct {
		id, state string
		root      *call // the call whose place it uses
		claim     DispatchClaim
	}
	next := map[string][]string{
		"admitted":    {"dispatching", "dispatching", "aborted"},
		"dispatching": {"ended", "ended", "given up", "settled"},
		"given up":    {"settled"},
		"ended":       {"settled"},
	}
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	policy := engineFixturePolicy(now)
	policy.Rates, policy.Concurrency = nil, []ConcurrencyRule{
		{ID: "tenant", Scope: Scope{Kind: "tenant"}, Limit: 3}, {ID: "caller", Scope: Scope{Kind: "principal"}, Limit: 3},
	}
	for seed := range uint64(100) {
		random := rand.New(rand.NewPCG(seed, 0))
		engine := engineFixture(t, policy, func() time.Time { return now }, strictly(NewMemoryStore(), attemptKind))
		engineActivate(t, engine, "")
		worker, err := NewRecovery(engine, nil)
		if err != nil {
			t.Fatal(err)
		}
		booked := seed%2 == 0 // calls that the provider ended are booked without a report
		if booked {
			worker.SetAutoResolution(0, time.Hour, nil)
		}
		var calls []*call
		var history []string
		start := func(parent *call) {
			c := &call{id: fmt.Sprint(len(calls)), state: "refused"}
			c.root = c
			demand := engineFixtureDemand(now, c.id, 1)
			if parent != nil {
				c.root, demand.ParentAttemptIDs = parent.root, []string{parent.id}
			}
			if engineAdmit(t, engine, demand).Allowed {
				c.state = "admitted"
			}
			calls, history = append(calls, c), append(history, fmt.Sprintf("%s in %s %s", c.id, c.root.id, c.state))
		}
		move := func(c *call) {
			to := next[c.state][random.IntN(len(next[c.state]))]
			var err error
			switch to {
			case "dispatching":
				c.claim, err = engine.ClaimDispatch(t.Context(), "tenant", c.id)
			case "aborted":
				err = engine.Abort(t.Context(), "tenant", c.id)
			case "ended":
				err = engine.MarkUnknown(t.Context(), c.claim, UnknownProviderEnded)
			case "given up":
				err = engine.MarkUnknown(t.Context(), c.claim, UnknownClientDisconnected)
			case "settled":
				settleSharedConcurrency(t, engine, c.claim)
			}
			if c.state, history = to, append(history, c.id+" "+to); err != nil {
				t.Fatalf("seed %d: %v: %q", seed, err, history)
			}
		}
		check := func() {
			families := map[*call]bool{}
			for _, c := range calls {
				if c.state == "admitted" || c.state == "dispatching" || c.state == "given up" {
					families[c.root] = true
				}
			}
			var counters []Record
			if err := engine.store.View(t.Context(), "tenant", func(tx Tx) (err error) {
				counters, err = tx.List(concurrencyKind)
				return err
			}); err != nil || len(counters) != 2 {
				t.Fatalf("%d counters, %v", len(counters), err)
			}
			for _, record := range counters {
				var counter concurrencyRecord
				if err := DecodeStoreValue(record.Value, &counter); err != nil || counter.Active != int64(len(families)) {
					t.Fatalf("seed %d: %d places are taken, want %d (%v): %q", seed, counter.Active, len(families), err, history)
				}
			}
		}
		for start(nil); len(calls) < 40; check() {
			switch c := calls[random.IntN(len(calls))]; {
			case random.IntN(4) == 0:
				start(nil)
			case random.IntN(16) == 0:
				requireSweep(t, worker)
				for _, c := range calls {
					if c.state == "ended" && booked {
						requireAttempt(t, engine, c.id, "settled", UnknownProviderEnded)
						c.state, history = "settled", append(history, c.id+" booked")
					}
				}
			case c.state != "admitted" && c.state != "dispatching":
				if next[c.state] != nil && random.IntN(8) == 0 { // it stays open for long
					move(c)
				}
			case random.IntN(3) == 0:
				start(c)
			default:
				move(c)
			}
		}
		for _, c := range calls {
			for ; next[c.state] != nil; check() {
				move(c)
			}
		}
	}
}
