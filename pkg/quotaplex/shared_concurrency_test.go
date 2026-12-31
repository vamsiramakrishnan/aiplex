package quotaplex

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// sharedConcurrencyFixture has two limits that apply to the same calls.
func sharedConcurrencyFixture(t *testing.T, except ...string) (*Engine, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	policy := engineFixturePolicy(now)
	policy.Rates = nil
	policy.Concurrency[0].Limit = 1
	policy.Concurrency = append(policy.Concurrency, ConcurrencyRule{ID: "caller", Scope: Scope{Kind: "principal"}, Limit: 1})
	engine := engineFixture(t, policy, func() time.Time { return now }, strictly(NewMemoryStore(), except...))
	engineActivate(t, engine, "")
	return engine, now
}

func claimSharedConcurrency(t *testing.T, engine *Engine, id string) DispatchClaim {
	t.Helper()
	claim, err := engine.ClaimDispatch(context.Background(), "tenant", id)
	if err != nil {
		t.Fatal(err)
	}
	return claim
}

func admitSharedConcurrency(t *testing.T, engine *Engine, now time.Time, id string, parents ...string) {
	t.Helper()
	demand := engineFixtureDemand(now, id, 1)
	demand.ParentAttemptIDs = parents
	if got := engineAdmit(t, engine, demand); !got.Allowed {
		t.Fatalf("admit %s: %+v", id, got)
	}
}

func settleSharedConcurrency(t *testing.T, engine *Engine, claim DispatchClaim) {
	t.Helper()
	_, err := engine.Settle(context.Background(), Settlement{
		TenantID: claim.TenantID, AttemptID: claim.AttemptID, Claim: claim,
		EventID: "terminal-" + claim.AttemptID, Usage: Vector{"requests": 1, "tokens": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSharedConcurrencyPermitSurvivesParentSettlement(t *testing.T) {
	ctx := context.Background()
	engine, now := sharedConcurrencyFixture(t)
	admitSharedConcurrency(t, engine, now, "parent")
	parent, err := engine.ClaimDispatch(ctx, "tenant", "parent")
	if err != nil {
		t.Fatal(err)
	}
	admitSharedConcurrency(t, engine, now, "child", "parent")
	child, err := engine.ClaimDispatch(ctx, "tenant", "child")
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.MarkUnknown(ctx, child, "provider response lost"); err != nil {
		t.Fatal(err)
	}
	settleSharedConcurrency(t, engine, parent)
	if got := engineAdmit(t, engine, engineFixtureDemand(now, "while-child-unknown", 1)); got.Allowed || got.Reason != "concurrency_exhausted" {
		t.Fatalf("parent settlement released an unknown child's permit: %+v", got)
	}
	settleSharedConcurrency(t, engine, child)
	admitSharedConcurrency(t, engine, now, "after-child-terminal")
}

func TestSharedConcurrencyPermitSurvivesParentAbort(t *testing.T) {
	ctx := context.Background()
	engine, now := sharedConcurrencyFixture(t)
	admitSharedConcurrency(t, engine, now, "parent")
	admitSharedConcurrency(t, engine, now, "child", "parent")
	if err := engine.Abort(ctx, "tenant", "parent"); err != nil {
		t.Fatal(err)
	}
	if got := engineAdmit(t, engine, engineFixtureDemand(now, "while-child-admitted", 1)); got.Allowed || got.Reason != "concurrency_exhausted" {
		t.Fatalf("parent abort released an admitted child's permit: %+v", got)
	}
	if err := engine.Abort(ctx, "tenant", "child"); err != nil {
		t.Fatal(err)
	}
	admitSharedConcurrency(t, engine, now, "after-child-abort")
}

func TestSharedConcurrencyTracksSiblingsAndNestedOwners(t *testing.T) {
	ctx := context.Background()
	// Only the parent tells who owns a permit that comes from further up.
	engine, now := sharedConcurrencyFixture(t, attemptKind)
	admitSharedConcurrency(t, engine, now, "root")
	root := claimSharedConcurrency(t, engine, "root")
	admitSharedConcurrency(t, engine, now, "child", "root")
	child := claimSharedConcurrency(t, engine, "child")
	admitSharedConcurrency(t, engine, now, "sibling", "root")
	sibling := claimSharedConcurrency(t, engine, "sibling")
	settleSharedConcurrency(t, engine, root)

	// A live nested invocation can keep using its inherited permit even if
	// the root's request accounting has already settled.
	admitSharedConcurrency(t, engine, now, "grandchild", "child")
	grandchild := claimSharedConcurrency(t, engine, "grandchild")
	info, err := engine.GetAttempt(ctx, "tenant", "grandchild")
	if err != nil || info.Plan.Concurrency[0].OwnerAttemptID != "root" {
		t.Fatalf("nested owner is not pinned to root: %+v %v", info, err)
	}
	settleSharedConcurrency(t, engine, child)
	settleSharedConcurrency(t, engine, sibling)
	if got := engineAdmit(t, engine, engineFixtureDemand(now, "while-grandchild-active", 1)); got.Allowed {
		t.Fatalf("nested work lost its shared permit: %+v", got)
	}
	settleSharedConcurrency(t, engine, grandchild)
	// Settlement replay must not release a different invocation's permit.
	admitSharedConcurrency(t, engine, now, "next")
	settleSharedConcurrency(t, engine, root)
	settleSharedConcurrency(t, engine, grandchild)
	if got := engineAdmit(t, engine, engineFixtureDemand(now, "after-replay", 1)); got.Allowed {
		t.Fatalf("terminal replay released another invocation's permit: %+v", got)
	}
}

func TestSharedConcurrencyDenialAndReplayDoNotLeakReferences(t *testing.T) {
	ctx := context.Background()
	engine, now := sharedConcurrencyFixture(t)
	admitSharedConcurrency(t, engine, now, "root")
	child := engineFixtureDemand(now, "child", 1)
	child.ParentAttemptIDs = []string{"root"}
	for range 2 {
		if got := engineAdmit(t, engine, child); !got.Allowed {
			t.Fatal(got)
		}
	}
	denied := engineFixtureDemand(now, "budget-denied-child", 101)
	denied.ParentAttemptIDs = []string{"root"}
	if got := engineAdmit(t, engine, denied); got.Allowed || got.Reason != "budget_exhausted" {
		t.Fatal(got)
	}
	info, err := engine.GetAttempt(ctx, "tenant", "root")
	if err != nil || info.ConcurrencyReferences[info.Plan.Concurrency[0].Key] != 1 {
		t.Fatalf("replay or denial leaked a permit reference: %+v %v", info, err)
	}
	if err := engine.Abort(ctx, "tenant", "child"); err != nil {
		t.Fatal(err)
	}
	// Sequential siblings still fit within a root concurrency limit of one.
	admitSharedConcurrency(t, engine, now, "next-child", "root")
	if err := engine.Abort(ctx, "tenant", "next-child"); err != nil {
		t.Fatal(err)
	}
	if err := engine.Abort(ctx, "tenant", "root"); err != nil {
		t.Fatal(err)
	}
	admitSharedConcurrency(t, engine, now, "next-root")
}

func TestSharedConcurrencyConcurrentCompletionReleasesOnce(t *testing.T) {
	ctx := context.Background()
	engine, now := sharedConcurrencyFixture(t)
	admitSharedConcurrency(t, engine, now, "root")
	root := claimSharedConcurrency(t, engine, "root")
	admitSharedConcurrency(t, engine, now, "child", "root")
	child := claimSharedConcurrency(t, engine, "child")
	var workers sync.WaitGroup
	start := make(chan struct{})
	for _, claim := range []DispatchClaim{root, child} {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			_, err := engine.Settle(ctx, Settlement{TenantID: "tenant", AttemptID: claim.AttemptID,
				Claim: claim, EventID: "end-" + claim.AttemptID, Usage: Vector{"requests": 1, "tokens": 1}})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	close(start)
	workers.Wait()
	admitSharedConcurrency(t, engine, now, "next-root")
	if got := engineAdmit(t, engine, engineFixtureDemand(now, "too-many", 1)); got.Allowed {
		t.Fatal("completion released the permit more than once")
	}
}

func TestSharedConcurrencyLegacyOwnershipFailsClosed(t *testing.T) {
	ctx := context.Background()
	engine, now := sharedConcurrencyFixture(t)
	admitSharedConcurrency(t, engine, now, "root")
	admitSharedConcurrency(t, engine, now, "child", "root")
	if err := engine.store.Update(ctx, "tenant", func(tx Tx) error {
		var child attemptRecord
		if err := tx.Get(attemptKind, "child", &child); err != nil {
			return err
		}
		child.Plan.Concurrency[0].OwnerAttemptID = ""
		return tx.Put(attemptKind, "child", child)
	}); err != nil {
		t.Fatal(err)
	}
	if err := engine.Abort(ctx, "tenant", "child"); !errors.Is(err, ErrConflict) {
		t.Fatalf("missing durable permit owner was guessed: %v", err)
	}
	grandchild := engineFixtureDemand(now, "grandchild", 1)
	grandchild.ParentAttemptIDs = []string{"child"}
	if _, err := engine.Admit(ctx, grandchild); !errors.Is(err, ErrConflict) {
		t.Fatalf("legacy child reused an unproven permit: %v", err)
	}
}

func TestSharedConcurrencyLaterDenialDoesNotPersistReferences(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	policy := engineFixturePolicy(now)
	policy.Rates = nil
	policy.Concurrency[0].Limit = 1
	policy.Concurrency = append(policy.Concurrency, ConcurrencyRule{
		ID: "blocked-provider", Scope: Scope{Kind: "tenant"},
		Match: Match{Provider: "blocked"}, Limit: 0,
	})
	engine := engineFixture(t, policy, func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	admitSharedConcurrency(t, engine, now, "root")
	child := engineFixtureDemand(now, "denied-child", 1)
	child.ParentAttemptIDs = []string{"root"}
	child.Target.Provider = "blocked"
	if got := engineAdmit(t, engine, child); got.Allowed || got.Reason != "concurrency_exhausted" {
		t.Fatal(got)
	}
	info, err := engine.GetAttempt(ctx, "tenant", "root")
	if err != nil || len(info.ConcurrencyReferences) != 0 {
		t.Fatalf("denied admission committed a shared reference: %+v %v", info, err)
	}
	if err := engine.Abort(ctx, "tenant", "root"); err != nil {
		t.Fatal(err)
	}
	admitSharedConcurrency(t, engine, now, "next-root")
}

func TestBoundProviderOwnsParentAttemptIDs(t *testing.T) {
	ctx := context.Background()
	engine, now := sharedConcurrencyFixture(t)
	admitSharedConcurrency(t, engine, now, "root")
	child := engineFixtureDemand(now, "child", 1)
	child.ParentAttemptIDs = []string{"root"}
	bound, err := engine.Bind(child, func(context.Context, Demand) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	// Mutating the caller's demand after binding must not replace the parent
	// selected by the host or change the fingerprint of its admission.
	child.ParentAttemptIDs[0] = "unrelated"
	receipt, err := bound.Admit(ctx, child.Context)
	if err != nil {
		t.Fatal(err)
	}
	if err := receipt.Abort(ctx); err != nil {
		t.Fatal(err)
	}
	if err := engine.Abort(ctx, "tenant", "root"); err != nil {
		t.Fatal(err)
	}
	admitSharedConcurrency(t, engine, now, "next-root")
}
