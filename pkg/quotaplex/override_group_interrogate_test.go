package quotaplex

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
)

func TestInterrogate_OverrideGroupTierSwitchPreservesSpendAndIsolatesOthers(t *testing.T) {
	var nowMu sync.Mutex
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}

	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	period := Period{Kind: "fixed", Start: start, End: end}

	policy := Policy{
		Version:     Version,
		TenantID:    "tenant-a",
		ID:          "og-policy",
		Revision:    1,
		EffectiveAt: start,
		Meters: map[string]Meter{
			"tokens": {ID: "tokens", Unit: "tokens"},
		},
		Accounts: []Account{
			{ID: "default", Priority: 1, TenantWide: true},
		},
		Rates: []RateRule{
			{ID: "allow-rate", Scope: Scope{Kind: "tenant"}, MeterID: "tokens", Rate: 100000, Interval: time.Second, Burst: 100000, Basis: "admitted"},
		},
	}
	compiled, err := Compile(policy)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	store := NewMemoryStore()
	eng, err := NewEngine(compiled, store, clock)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	if err := eng.Activate(context.Background(), ""); err != nil {
		t.Fatalf("Activate: %v", err)
	}

	makeDemand := func(attemptID string, bounds int64, draws []BudgetDraw) Demand {
		return Demand{
			Version:            Version,
			LogicalOperationID: "op-" + attemptID,
			AttemptID:          attemptID,
			PayloadDigest:      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Context: contracts.RequestContext{
				Version:               contracts.Version,
				TenantID:              "tenant-a",
				RequestID:             "req-" + attemptID,
				PrincipalID:           "alice",
				MembershipSnapshotRef: &contracts.SnapshotRef{ID: "mem-1", Version: contracts.Version},
				ResourceID:            "surface-1",
			},
			Principal: Subject{
				ID:   "alice",
				Kind: "human",
				Membership: Membership{
					Ref:       contracts.SnapshotRef{ID: "mem-1", Version: contracts.Version},
					TenantID:  "tenant-a",
					SubjectID: "alice",
					IssuedAt:  now.Add(-time.Minute),
					ExpiresAt: now.Add(time.Hour),
				},
			},
			Target: Target{
				ConfigurationDigest: "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
				Plane:               "llmplex",
				Provider:            "openai",
				ResourceID:          "surface-1",
				Operation:           "openai.v1.chat-completions",
				PoolID:              "pool-1",
				BillingAccount:      "acct-1",
				Region:              "us-east-1",
			},
			Bounds:  Vector{"tokens": bounds},
			Budgets: draws,
		}
	}

	admitAndSettle := func(attempt string, bound, settled int64, draws []BudgetDraw) Decision {
		dec, err := eng.Admit(context.Background(), makeDemand(attempt, bound, draws))
		if err != nil {
			t.Fatalf("Admit %s err: %v", attempt, err)
		}
		if !dec.Allowed {
			return dec
		}
		claim, err := eng.ClaimDispatch(context.Background(), "tenant-a", attempt)
		if err != nil {
			t.Fatalf("ClaimDispatch %s err: %v", attempt, err)
		}
		if _, err := eng.Settle(context.Background(), Settlement{
			TenantID:  "tenant-a",
			AttemptID: attempt,
			EventID:   "evt-" + attempt,
			Claim:     claim,
			Usage:     Vector{"tokens": settled},
		}); err != nil {
			t.Fatalf("Settle %s err: %v", attempt, err)
		}
		return dec
	}

	// Tier A: override_group "coding-tier", shared counter, limit 1000. Spend 700.
	drawTierA := BudgetDraw{
		ID:        "tier-a",
		CounterID: "override-group:coding-tier",
		ScopeKey:  "principal:alice",
		Partition: "per_principal",
		Unit:      "tokens",
		Limit:     1000,
		Period:    period,
	}
	if dec := admitAndSettle("a1", 700, 700, []BudgetDraw{drawTierA}); !dec.Allowed {
		t.Fatalf("Tier A spend 700 denied unexpectedly: %+v", dec)
	}

	// Switch to Tier B: SAME override_group "coding-tier", LOWER limit 500.
	// Counter MUST retain 700 spent so even 1 token is immediately exhausted (no reset to 0).
	drawTierB := BudgetDraw{
		ID:        "tier-b",
		CounterID: "override-group:coding-tier",
		ScopeKey:  "principal:alice",
		Partition: "per_principal",
		Unit:      "tokens",
		Limit:     500,
		Period:    period,
	}
	if dec := admitAndSettle("b1", 1, 1, []BudgetDraw{drawTierB}); dec.Allowed {
		t.Fatalf("Tier B granted fresh quota despite 700 prior spend in same override_group: %+v", dec)
	}
	balB, err := eng.DrawBalance(context.Background(), "tenant-a", drawTierB, now)
	if err != nil {
		t.Fatalf("DrawBalance Tier B: %v", err)
	}
	if balB.Consumed != 700 || balB.Available != -200 {
		t.Fatalf("Tier B balance = %+v, want Consumed=700 Available=-200", balB)
	}

	// Switch to Tier C: SAME override_group "coding-tier", limit 1000.
	// Remaining is 300: 300 allowed, 1 more denied.
	drawTierC := drawTierA
	drawTierC.ID = "tier-c"
	if dec := admitAndSettle("c1", 300, 300, []BudgetDraw{drawTierC}); !dec.Allowed {
		t.Fatalf("Tier C spend remaining 300 denied: %+v", dec)
	}
	if dec := admitAndSettle("c2", 1, 1, []BudgetDraw{drawTierC}); dec.Allowed {
		t.Fatalf("Tier C allowed over 1000 total: %+v", dec)
	}

	// Different override_group ("other-tier") AND counter_scope:"budget" (CounterID=="") start fresh at 0!
	drawOtherOG := BudgetDraw{
		ID:        "tier-other-og",
		CounterID: "override-group:other-tier",
		ScopeKey:  "principal:alice",
		Partition: "per_principal",
		Unit:      "tokens",
		Limit:     500,
		Period:    period,
	}
	drawBudgetIsolated := BudgetDraw{
		ID:        "tier-budget-isolated",
		CounterID: "",
		ScopeKey:  "principal:alice",
		Partition: "per_principal",
		Unit:      "tokens",
		Limit:     500,
		Period:    period,
	}
	for _, isolated := range []BudgetDraw{drawOtherOG, drawBudgetIsolated} {
		bal, err := eng.DrawBalance(context.Background(), "tenant-a", isolated, now)
		if err != nil || bal.Consumed != 0 || bal.Available != 500 {
			t.Fatalf("isolated draw %s balance = %+v err=%v, want Consumed=0 Available=500", isolated.ID, bal, err)
		}
		if dec := admitAndSettle(fmt.Sprintf("iso-%s", isolated.ID), 200, 200, []BudgetDraw{isolated}); !dec.Allowed {
			t.Fatalf("isolated draw %s failed: %+v", isolated.ID, dec)
		}
	}
}
