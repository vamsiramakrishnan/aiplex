package accounting

import (
	"context"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// Count any transaction that revisits settlement after the durable worker has
// confirmed it. Completion must consume the original acknowledgement once.
type afterSettlementStore struct {
	quotaplex.Store
	confirmed bool
	replays   int
}

func (s *afterSettlementStore) Update(ctx context.Context, tenant string, f func(quotaplex.Tx) error) error {
	if s.confirmed {
		s.replays++
	}
	return s.Store.Update(ctx, tenant, func(tx quotaplex.Tx) error {
		return f(afterSettlementTx{Tx: tx, owner: s})
	})
}

type afterSettlementTx struct {
	quotaplex.Tx
	owner *afterSettlementStore
}

func (tx afterSettlementTx) Delete(kind, id string) error {
	if kind == "terminal-pending" {
		tx.owner.confirmed = true
	}
	return tx.Tx.Delete(kind, id)
}

func TestTerminalReceiptUsesDurablePricingDecision(t *testing.T) {
	for _, tc := range []struct {
		name        string
		disposition execution.Result
		unpriced    bool
	}{
		{"cache hit", execution.Result{Cached: true, ResponseComplete: true}, true},
		{"rejected", execution.Result{Rejected: true, ResponseComplete: true, StatusCode: 401}, true},
		{"not sent", execution.Result{NotSent: true}, false},
		{"observed", execution.Result{StatusCode: 200, ResponseComplete: true, Terminal: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			cfg, store := accountingFixture(t)
			observed := &afterSettlementStore{Store: store.Store}
			store.Store = observed
			cfg.Policy.ZeroOnCache = true
			cfg.Policy.UnpricedOnRejection = true
			lease := admitFixture(t, cfg)
			if err := lease.BeforeDispatch(ctx); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if tc.disposition.Terminal {
					if err := lease.Observe(ctx, execution.Observation{Source: "upstream", ResourceID: "response-1", Counters: map[string]int64{"native_work": 3}, Cumulative: true, Terminal: true}); err != nil {
						t.Fatal(err)
					}
				}
				if err := lease.Finish(ctx, tc.disposition); err != nil {
					t.Fatal(err)
				}
			}
			if tc.disposition.Terminal {
				if err := lease.Resource(ctx, execution.Resource{ID: "response-2"}); err == nil {
					t.Fatal("changed provider resource accepted on replay")
				}
			}
			got, err := cfg.Engine.GetAttempt(ctx, "tenant", cfg.Demand.AttemptID)
			if err != nil || got.Unpriced != tc.unpriced || got.Decision.State != "settled" || !lease.completed || !observed.confirmed || observed.replays != 0 {
				t.Fatalf("settled=%s unpriced=%v completed=%v redundant writes=%d err=%v", got.Decision.State, got.Unpriced, lease.completed, observed.replays, err)
			}
		})
	}
}
