package quotaplex

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/enforcement"
)

func joinReplica(t *testing.T, store Store, name string) *Replica {
	t.Helper()
	replica, err := NewReplica(store, name)
	if err != nil {
		t.Fatal(err)
	}
	renewReplica(t, replica)
	return replica
}

func renewReplica(t *testing.T, replica *Replica) []string {
	t.Helper()
	removed, err := replica.Renew(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return removed
}

func requireReplicas(t *testing.T, store Store, want ...*Replica) {
	t.Helper()
	registered, err := registeredReplicas(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	if len(registered) != len(want) {
		t.Fatalf("registered %v, want %d", registered, len(want))
	}
	for _, replica := range want {
		if _, ok := registered[replica.ID()]; !ok {
			t.Fatalf("%s is missing in %v", replica.ID(), registered)
		}
	}
}

func TestReplicaThatStopsRenewingIsRemoved(t *testing.T) {
	store := NewMemoryStore()
	observer, alive, crashed := joinReplica(t, store, "pod"), joinReplica(t, store, "pod"), joinReplica(t, store, "crashed")
	if observer.ID() == alive.ID() || !strings.HasPrefix(crashed.ID(), "crashed/") {
		t.Fatal("a restarted process must not take over the identity of its predecessor", observer.ID(), alive.ID(), crashed.ID())
	}
	renewReplica(t, observer) // sees the others for the first time
	for range replicaPatience - 1 {
		renewReplica(t, alive)
		if removed := renewReplica(t, observer); len(removed) != 0 {
			t.Fatal("removed too early", removed)
		}
	}
	requireReplicas(t, store, observer, alive, crashed)
	renewReplica(t, alive)
	if removed := renewReplica(t, observer); !slices.Equal(removed, []string{crashed.ID()}) {
		t.Fatal(removed)
	}
	requireReplicas(t, store, observer, alive)

	// A replica that was only slow enters the register again by itself.
	renewReplica(t, crashed)
	requireReplicas(t, store, observer, alive, crashed)
	if err := crashed.Leave(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := crashed.Leave(t.Context()); err != nil {
		t.Fatal("leaving twice", err)
	}
	requireReplicas(t, store, observer, alive)
}

// unreachableStore fails while down is set.
type unreachableStore struct {
	Store
	down bool
}

var errUnreachable = errors.New("database is unreachable")

func (s *unreachableStore) Update(ctx context.Context, tenant string, fn func(Tx) error) error {
	if s.down {
		return errUnreachable
	}
	return s.Store.Update(ctx, tenant, fn)
}

func (s *unreachableStore) View(ctx context.Context, tenant string, fn func(Tx) error) error {
	if s.down {
		return errUnreachable
	}
	return s.Store.View(ctx, tenant, fn)
}

// If the database was away, nobody could renew. That says nothing about anyone.
func TestReplicaJudgesNobodyAfterAnOutage(t *testing.T) {
	shared := NewMemoryStore()
	store := &unreachableStore{Store: shared}
	observer, other := joinReplica(t, store, "pod"), joinReplica(t, shared, "pod")
	for range replicaPatience {
		renewReplica(t, observer)
	}
	store.down = true
	if _, err := observer.Renew(t.Context()); !errors.Is(err, errUnreachable) {
		t.Fatal(err)
	}
	store.down = false
	for range replicaPatience {
		if removed := renewReplica(t, observer); len(removed) != 0 {
			t.Fatal("misses from before the outage were counted", removed)
		}
	}
	if removed := renewReplica(t, observer); !slices.Equal(removed, []string{other.ID()}) {
		t.Fatal(removed)
	}
}

func TestReplicaRenewedMeanwhileIsKept(t *testing.T) {
	store := NewMemoryStore()
	observer, other := joinReplica(t, store, "pod"), joinReplica(t, store, "pod")
	registered, err := registeredReplicas(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	renewReplica(t, other)
	if gone, err := observer.remove(t.Context(), other.ID(), registered[other.ID()]); err != nil || gone {
		t.Fatal("removed a replica that had just renewed", err)
	}
	requireReplicas(t, store, observer, other)
}

func TestReplicaNameIsBounded(t *testing.T) {
	for _, name := range []string{strings.Repeat("a", 257), "line\nbreak"} {
		if _, err := NewReplica(NewMemoryStore(), name); err == nil {
			t.Fatalf("name %q accepted", name)
		}
	}
	policy := engineFixturePolicy(time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC))
	policy.TenantID = replicaNamespace
	if _, err := Compile(policy); err == nil {
		t.Fatal("a tenant must not share the namespace of the register")
	}
}

// dispatchFixture admits an attempt and claims it the way a host does.
func dispatchFixture(t *testing.T, engine *Engine, demand Demand, estimate Vector) *BoundProvider {
	t.Helper()
	bound, err := engine.Bind(demand, func(context.Context, Demand) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	pipeline, err := enforcement.New([]string{"quota"}, map[string]enforcement.Provider{"quota": bound})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pipeline.Admit(t.Context(), demand.Context); err != nil {
		t.Fatal(err)
	}
	bound.Estimate(estimate)
	if _, err := bound.ClaimDispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	return bound
}

func requireAttempt(t *testing.T, engine *Engine, attempt, state, reason string) AttemptInfo {
	t.Helper()
	info, err := engine.GetAttempt(t.Context(), engine.tenant, attempt)
	if err != nil {
		t.Fatal(err)
	}
	if info.Decision.State != state || info.UnknownReason != reason {
		t.Fatalf("attempt %s is %s (%s), want %s (%s)", attempt, info.Decision.State, info.UnknownReason, state, reason)
	}
	return info
}

func requireSweep(t *testing.T, worker *Recovery) RecoveryReport {
	t.Helper()
	report, err := worker.RecoverAttempts(t.Context(), RecoveryPage{TenantID: worker.engine.tenant, Limit: 64})
	if err != nil || report.Failed != 0 {
		t.Fatalf("%+v %v", report, err)
	}
	return report
}

func TestCallsOfALostReplicaBecomeUnknown(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	store := NewMemoryStore()
	crashing, sweeping := engineFixture(t, roomyPolicy(now), clock, store), engineFixture(t, roomyPolicy(now), clock, store)
	engineActivate(t, crashing, "")
	replica := joinReplica(t, store, "pod")
	crashing.SetReplica(replica.ID())
	sweeping.SetReplica(joinReplica(t, store, "pod").ID())
	worker, err := NewRecovery(sweeping, nil)
	if err != nil {
		t.Fatal(err)
	}
	bound := dispatchFixture(t, crashing, engineFixtureDemand(now, "stream", 10), Vector{"tokens": 7})
	dispatchFixture(t, sweeping, engineFixtureDemand(now, "own", 10), nil)

	// A long call of a running replica is left alone.
	now = now.Add(12 * time.Hour)
	if report := requireSweep(t, worker); report.Abandoned != 0 || report.Pending != 2 {
		t.Fatalf("%+v", report)
	}
	requireAttempt(t, sweeping, "stream", "dispatching", "")

	if err := replica.Leave(t.Context()); err != nil {
		t.Fatal(err)
	}
	report := requireSweep(t, worker)
	if report.Abandoned != 1 || !report.Progress() || report.Unknown.Attempts != 1 {
		t.Fatalf("%+v", report)
	}
	info := requireAttempt(t, sweeping, "stream", "unknown", unknownReplicaLost)
	requireAttempt(t, sweeping, "own", "dispatching", "")
	key := terminalTokenKey(t, info)
	if balance, err := sweeping.BudgetBalance(t.Context(), "tenant", key); err != nil || balance.Held != 20 || balance.Consumed != 0 {
		t.Fatal("nobody knows what the call consumed, so its hold must stay", balance, err)
	}
	if info.EstimatedUsage["tokens"] != 7 {
		t.Fatal("the estimate made before the dispatch is lost with the replica", info.EstimatedUsage)
	}

	// A replica that was only cut off can still report the outcome.
	if _, err := bound.SettleTerminal(t.Context(), "late", Vector{"requests": 1, "tokens": 4}, ""); err != nil {
		t.Fatal(err)
	}
	if balance, err := sweeping.BudgetBalance(t.Context(), "tenant", key); err != nil || balance.Held != 10 || balance.Consumed != 4 {
		t.Fatal(balance, err)
	}
}

// Recovery only assumes that nobody will report a call any more. If its replica
// was merely cut off, what that reports about an unfinished call counts as if it
// had come in time, except that the call has been unknown for longer.
func TestLateReportReplacesAnAssumption(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine, worker := openFixture(t, &now)
	bound := dispatchFixture(t, engine, engineFixtureDemand(now, "stream", 10), Vector{"tokens": 7})
	now = now.Add(abandonedAfter)
	given := now
	requireSweep(t, worker)
	requireAttempt(t, engine, "stream", "unknown", unknownAbandoned)

	now = now.Add(time.Minute)
	report := func(reason string, usage PartialUsage) AttemptInfo {
		t.Helper()
		if err := engine.MarkUnknownWithUsage(t.Context(), *bound.claim, reason, usage); err != nil {
			t.Fatal(err)
		}
		return requireAttempt(t, engine, "stream", "unknown", UnknownClientDisconnected)
	}
	first := report(UnknownClientDisconnected, PartialUsage{Observed: Vector{"tokens": 3}, Estimated: Vector{"tokens": 9}})
	if first.ObservedUsage["tokens"] != 3 || first.EstimatedUsage["tokens"] != 9 || !first.UnknownAt.Equal(given) {
		t.Fatalf("%+v", first)
	}
	for _, reason := range []string{"timeout", unknownReplicaLost} {
		if again := report(reason, PartialUsage{Observed: Vector{"tokens": 1}}); again.ObservedUsage["tokens"] != 3 {
			t.Fatalf("a second report counts: %+v", again)
		}
	}
	worker.SetAutoResolution(time.Minute, 0, nil)
	if swept := requireSweep(t, worker); swept.Settled != 1 {
		t.Fatalf("%+v", swept)
	}
	if info := requireAttempt(t, engine, "stream", "settled", UnknownClientDisconnected); info.Actual["tokens"] != 9 {
		t.Fatalf("%+v", info)
	}
}

// The provider works on an accepted batch whatever becomes of the replica that sent
// it. From the moment its ID is recorded, only its results end the attempt.
func TestAcceptedBatchEndsOnlyWithItsResults(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	for name, late := range map[string]bool{"in time": false, "after it was given up": true} {
		t.Run(name, func(t *testing.T) {
			now := now
			engine, worker := openFixture(t, &now)
			worker.SetAutoResolution(time.Minute, time.Minute, func(_ context.Context, rule string) { t.Error("released by", rule) })
			claim := *dispatchFixture(t, engine, engineFixtureDemand(now, "batch", 10), nil).claim
			if late {
				now = now.Add(abandonedAfter)
				requireSweep(t, worker)
				requireAttempt(t, engine, "batch", "unknown", unknownAbandoned)
			}
			for range 2 { // the first acknowledgement may get lost
				if err := engine.AwaitResults(t.Context(), claim, "batches/1"); err != nil {
					t.Fatal(err)
				}
			}
			if err := engine.AwaitResults(t.Context(), claim, "batches/2"); !errors.Is(err, ErrConflict) {
				t.Fatal("the batch was exchanged for another", err)
			}
			now = now.Add(90 * 24 * time.Hour)
			requireSweep(t, worker)
			info := requireAttempt(t, engine, "batch", "unknown", UnknownAwaitingResults)
			ack, err := engine.CompleteTerminal(t.Context(), TerminalEvidence{Version: Version, ProducerID: "results", ConfigurationDigest: info.Demand.Target.ConfigurationDigest,
				Settlement: Settlement{TenantID: "tenant", AttemptID: "batch", EventID: "results", Claim: claim, Usage: Vector{"requests": 1, "tokens": 6}, ProviderResourceID: "batches/1"}})
			if err != nil || ack.Status != UsageSettled {
				t.Fatal(ack, err)
			}
			if info := requireAttempt(t, engine, "batch", "settled", UnknownAwaitingResults); info.Actual["tokens"] != 6 {
				t.Fatalf("%+v", info)
			}
		})
	}
}

// If the register cannot be read, or the own entry is missing from it, no call is
// taken for lost.
func TestRegisterFailureLosesNoCall(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	store := NewMemoryStore()
	engine := engineFixture(t, roomyPolicy(now), func() time.Time { return now }, store)
	engineActivate(t, engine, "")
	replica := joinReplica(t, store, "pod")
	engine.SetReplica(replica.ID())
	worker, err := NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	dispatchFixture(t, engine, engineFixtureDemand(now, "stream", 10), nil)
	if err := replica.Leave(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireSweep(t, worker)
	requireAttempt(t, engine, "stream", "dispatching", "")

	engine.SetReplica("another")
	if err := store.Update(t.Context(), replicaNamespace, func(tx Tx) error {
		return tx.Put(replicaKind, "broken", map[string]string{"renewals": "many"})
	}); err != nil {
		t.Fatal(err)
	}
	requireSweep(t, worker)
	requireAttempt(t, engine, "stream", "dispatching", "")
}

func TestAbandonedDispatchBecomesUnknown(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	start := now
	engine, worker := openFixture(t, &now)
	engine.SetReplica(joinReplica(t, engine.store, "pod").ID())

	engineAdmit(t, engine, engineFixtureDemand(now, "proxied", 10))
	if _, err := engine.ClaimProxiedDispatch(t.Context(), "tenant", "proxied", time.Time{}, nil); err == nil {
		t.Fatal("a proxied dispatch without a time limit would never end")
	}
	if _, err := engine.ClaimProxiedDispatch(t.Context(), "tenant", "proxied", now.Add(15*time.Minute), Vector{"tokens": 3}); err != nil {
		t.Fatal(err)
	}
	engineAdmit(t, engine, engineFixtureDemand(now, "nameless", 10))
	if _, err := engine.ClaimDispatch(t.Context(), "tenant", "nameless"); err != nil {
		t.Fatal(err)
	}
	dispatchFixture(t, engine, engineFixtureDemand(now, "own", 10), nil)

	now = start.Add(15*time.Minute - time.Nanosecond)
	requireSweep(t, worker)
	requireAttempt(t, engine, "proxied", "dispatching", "")
	now = start.Add(15 * time.Minute)
	requireSweep(t, worker)
	requireAttempt(t, engine, "proxied", "unknown", unknownAbandoned)
	requireAttempt(t, engine, "nameless", "dispatching", "")

	now = start.Add(abandonedAfter - time.Nanosecond)
	requireSweep(t, worker)
	requireAttempt(t, engine, "nameless", "dispatching", "")
	now = start.Add(abandonedAfter)
	if report := requireSweep(t, worker); report.Abandoned != 2 || report.Unknown.Attempts != 3 {
		t.Fatalf("%+v", report)
	}
	requireAttempt(t, engine, "nameless", "unknown", unknownAbandoned)
	requireAttempt(t, engine, "own", "unknown", unknownAbandoned)
}
