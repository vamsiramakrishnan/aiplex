package accounting

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

var errStoreAway = errors.New("connection refused")

// awayStore can be out of reach, like a database during a failover.
type awayStore struct {
	quotaplex.Store
	away   bool
	leaves bool // stores the next change and is away before it answers
}

func (s *awayStore) Update(ctx context.Context, tenant string, f func(quotaplex.Tx) error) error {
	if s.away {
		return errStoreAway
	}
	err := s.Store.Update(ctx, tenant, f)
	if err == nil && s.leaves {
		s.leaves, s.away = false, true
		return errStoreAway
	}
	return err
}

func (s *awayStore) View(ctx context.Context, tenant string, f func(quotaplex.Tx) error) error {
	if s.away {
		return errStoreAway
	}
	return s.Store.View(ctx, tenant, f)
}

// unreportedFixture returns a call whose quota store can go away.
func unreportedFixture(t *testing.T) (Config, *awayStore) {
	t.Helper()
	cfg, faults := accountingFixture(t)
	store := &awayStore{Store: faults.Store}
	faults.Store, cfg.Unreported = store, &Unreported{}
	return cfg, store
}

// However a call ends while the store is away, the attempt ends in the same way once
// the store is back.
func TestStoreLearnsLaterHowACallEnded(t *testing.T) {
	const pinned = "model-1"
	type step func(context.Context, *Lease) error
	observe := func(value execution.Observation) step {
		return func(ctx context.Context, l *Lease) error { return l.Observe(ctx, value) }
	}
	finish := func(result execution.Result) step {
		return func(ctx context.Context, l *Lease) error { return l.Finish(ctx, result) }
	}
	reported := func(work int64, final bool) execution.Observation {
		return execution.Observation{Source: "upstream", Counters: map[string]int64{"native_work": work}, Cumulative: true, Terminal: final}
	}
	identified := func(value execution.Observation) execution.Observation {
		value.ResourceID = "answer-1"
		return value
	}
	otherModel := reported(3, true)
	otherModel.ModelVersion = "model-2"
	for _, test := range []struct {
		name string
		mode SettlementMode
		// The store answers before, but not while the call runs and ends.
		before, running, end step

		state, reason string
		seen          quotaplex.Vector
		held, used    int64
		id            string // of the provider's answer
		quarantined   string
	}{
		{name: "final usage", end: observe(reported(3, true)), state: "settled", used: 3},
		{
			name: "final usage, then the end of the stream",
			end: func(ctx context.Context, l *Lease) error {
				refused := l.Observe(ctx, reported(3, true))
				return errors.Join(refused, l.Finish(ctx, execution.Result{StatusCode: 200, ResponseComplete: true, Err: refused}))
			},
			state: "settled", used: 3,
		},
		{
			name: "final usage of an answer with an identifier",
			running: func(ctx context.Context, l *Lease) error {
				return l.Resource(ctx, execution.Resource{ID: "answer-1"})
			},
			end: observe(identified(reported(3, true))), state: "settled", used: 3, id: "answer-1",
		},
		{
			name: "broken after the first event", running: observe(identified(reported(1, false))),
			end: finish(execution.Result{StatusCode: 200, Err: errors.New("connection reset")}), state: "unknown", reason: usageUnavailable,
			seen: quotaplex.Vector{"work": 1}, held: 4, id: "answer-1",
		},
		{
			name: "caller left", before: observe(identified(reported(2, false))),
			end: finish(execution.Result{StatusCode: 200, Err: context.Canceled}), state: "unknown", reason: quotaplex.UnknownClientDisconnected,
			seen: quotaplex.Vector{"work": 2}, held: 4, id: "answer-1",
		},
		{name: "never sent", end: finish(execution.Result{NotSent: true}), state: "settled"},
		{
			name: "batch accepted", mode: AsyncBatch,
			end: finish(execution.Result{StatusCode: 200, Err: errStoreAway}), state: "unknown", reason: quotaplex.UnknownAwaitingResults, held: 4,
		},
		{
			name: "more used than admitted",
			end:  observe(reported(5, true)), state: "settled", used: 5, quarantined: "exposure_bound_exceeded",
		},
		{
			name: "another model answered", // accepted, but only a review can book it
			end:  observe(otherModel), state: "dispatching", held: 4, quarantined: quotaplex.UnknownModelMismatch,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			cfg, store := unreportedFixture(t)
			cfg.Policy.Mode, cfg.Policy.ModelVersion, cfg.Demand.Target.ModelVersion = test.mode, pinned, pinned
			var quarantined string
			cfg.Quarantine = func(_ context.Context, _, reason string) error {
				if store.away {
					return errStoreAway
				}
				quarantined += reason
				return nil
			}
			lease := admitFixture(t, cfg)
			if err := lease.BeforeDispatch(ctx); err != nil {
				t.Fatal(err)
			}
			if test.before != nil {
				if err := test.before(ctx, lease); err != nil {
					t.Fatal(err)
				}
			}
			store.away = true
			if test.running != nil {
				if err := test.running(ctx, lease); err != nil {
					t.Fatalf("the outage broke a running call: %v", err)
				}
			}
			if err := test.end(ctx, lease); err == nil {
				t.Fatal("the call ended as if the store had answered")
			}
			if taken, err := cfg.Unreported.Retry(ctx); taken != 0 || !errors.Is(err, errStoreAway) || cfg.Unreported.Len() != 1 {
				t.Fatalf("%d taken, %d wait: %v", taken, cfg.Unreported.Len(), err)
			}
			store.away = false
			if taken, err := cfg.Unreported.Retry(ctx); taken != 1 || err != nil || cfg.Unreported.Len() != 0 {
				t.Fatalf("%d taken, %d wait: %v", taken, cfg.Unreported.Len(), err)
			}

			info, err := cfg.Engine.GetAttempt(ctx, "tenant", cfg.Demand.AttemptID)
			if err != nil || info.Decision.State != test.state || info.UnknownReason != test.reason || info.ProviderResource != test.id || !maps.Equal(info.ObservedUsage, test.seen) {
				t.Fatalf("%+v %v", info, err)
			}
			if got := balance(t, cfg); got.Held != test.held || got.Consumed != test.used {
				t.Fatalf("%+v, want %d held and %d consumed", got, test.held, test.used)
			}
			if quarantined != test.quarantined {
				t.Fatalf("quarantined for %q, want %q", quarantined, test.quarantined)
			}
		})
	}
}

// A call that runs through an outage is booked like any other.
func TestCallOutlivesAnOutage(t *testing.T) {
	ctx := t.Context()
	cfg, store := unreportedFixture(t)
	lease := admitFixture(t, cfg)
	if err := lease.BeforeDispatch(ctx); err != nil {
		t.Fatal(err)
	}
	store.away = true
	if err := lease.Resource(ctx, execution.Resource{ID: "answer-1"}); err != nil {
		t.Fatal(err)
	}
	store.away = false
	if err := lease.Observe(ctx, execution.Observation{Source: "upstream", Counters: map[string]int64{"native_work": 3}, Cumulative: true, Terminal: true}); err != nil {
		t.Fatal(err)
	}
	info, err := cfg.Engine.GetAttempt(ctx, "tenant", cfg.Demand.AttemptID)
	if err != nil || info.Decision.State != "settled" || info.ProviderResource != "answer-1" || cfg.Unreported.Len() != 0 {
		t.Fatalf("%+v %v", info, err)
	}
}

// The store goes away while a call is claimed. The call is never made, and only this
// process knows that a claim may be left behind.
func TestClaimWithoutAnAnswerIsEndedLater(t *testing.T) {
	for _, test := range []struct {
		name   string
		stored bool
		state  string
	}{
		{"stored", true, "unknown"},
		{"not stored", false, "admitted"}, // expires by itself
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			cfg, store := unreportedFixture(t)
			lease := admitFixture(t, cfg)
			store.leaves, store.away = test.stored, !test.stored
			if err := lease.BeforeDispatch(ctx); err == nil {
				t.Fatal("a claim without an answer allows the call")
			}
			if err := lease.Abort(ctx); !errors.Is(err, quotaplex.ErrInvalidTransition) || cfg.Unreported.Len() != 1 {
				t.Fatalf("%v, %d wait", err, cfg.Unreported.Len())
			}
			store.away = false
			if taken, err := cfg.Unreported.Retry(ctx); taken != 1 || err != nil || cfg.Unreported.Len() != 0 {
				t.Fatalf("%d taken, %d wait: %v", taken, cfg.Unreported.Len(), err)
			}
			info, err := cfg.Engine.GetAttempt(ctx, "tenant", cfg.Demand.AttemptID)
			if err != nil || info.Decision.State != test.state || balance(t, cfg).Held != 4 {
				t.Fatalf("%+v %v", info, err)
			}
		})
	}
}

// A report that the store refuses, or can never take, does not hold up the others.
func TestReportsDoNotWaitForEachOther(t *testing.T) {
	var calls Unreported
	for i := range 20 {
		calls.note(attemptKey{"tenant", fmt.Sprint("call-", i)}, func(context.Context) error { return nil }, errStoreAway)
	}
	calls.note(attemptKey{"tenant", "settled"}, func(context.Context) error { return quotaplex.ErrInvalidTransition }, errStoreAway)
	calls.note(attemptKey{"tenant", "broken"}, func(context.Context) error { return errStoreAway }, errStoreAway)
	taken := 0
	for range 1000 {
		n, err := calls.Retry(t.Context())
		if taken += n; !errors.Is(err, errStoreAway) {
			t.Fatal(err)
		}
		if calls.Len() == 1 {
			break
		}
	}
	if taken != 20 || calls.Len() != 1 {
		t.Fatalf("%d taken, %d wait", taken, calls.Len())
	}
}
