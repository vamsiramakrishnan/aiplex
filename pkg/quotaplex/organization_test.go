package quotaplex

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func organizationEngine(t *testing.T, store Store, tenant string, now time.Time, org *OrganizationPolicy) *Engine {
	p := engineFixturePolicy(now)
	p.TenantID = tenant
	p.Organization = org
	p.Rates = nil
	p.Concurrency = nil
	e := engineFixture(t, p, func() time.Time { return now }, store)
	engineActivate(t, e, "")
	return e
}

func TestOrganizationAllocationBoundsTwoTenantsAndPreservesUnknown(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	org := &OrganizationPolicy{ID: "corporate", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 100, Period: Period{Kind: "fixed", Start: now, End: now.Add(24 * time.Hour)}}
	store := NewMemoryStore()
	cells := []*Engine{organizationEngine(t, store, "a", now, org), organizationEngine(t, store, "b", now, org)}
	makeDemand := func(e *Engine, id string, tokens int64) Demand {
		d := engineFixtureDemand(now, id, tokens)
		d.Context.TenantID = e.tenant
		d.Principal.Membership.TenantID = e.tenant
		return d
	}
	if d := engineAdmit(t, cells[0], makeDemand(cells[0], "before", 50)); d.Allowed || d.Reason != "organization_unfunded" {
		t.Fatal(d)
	}
	var errs [2]error
	var wg sync.WaitGroup
	for i, e := range cells {
		wg.Add(1)
		go func() { defer wg.Done(); _, errs[i] = e.SetOrganizationAllocation(ctx, now, 0, 75, "admin") }()
	}
	wg.Wait()
	winner := 0
	if errs[0] != nil {
		winner = 1
	}
	w, l := cells[winner], cells[1-winner]
	if errs[winner] != nil || !errors.Is(errs[1-winner], ErrOrganizationCapacity) {
		t.Fatal(errs)
	}
	set := func(e *Engine, rev, amount int64, want error) {
		t.Helper()
		_, err := e.SetOrganizationAllocation(ctx, now, rev, amount, "admin")
		if !errors.Is(err, want) {
			t.Fatalf("%s rev %d amount %d got %v want %v", e.tenant, rev, amount, err, want)
		}
	}
	set(l, 0, 25, nil)
	d := makeDemand(w, "paid", 50) // 50 tokens * 3/2 = 75 microunits
	if !engineAdmit(t, w, d).Allowed {
		t.Fatal("lost admission")
	}
	if !engineAdmit(t, w, d).Allowed {
		t.Fatal("lost replay")
	}
	if deny := engineAdmit(t, w, makeDemand(w, "over", 1)); deny.Allowed || deny.BudgetID != OrganizationBudgetID {
		t.Fatal(deny)
	}
	claim, err := w.ClaimDispatch(ctx, w.tenant, "paid")
	if err != nil {
		t.Fatal(err)
	}
	if err = w.MarkUnknown(ctx, claim, "delivery uncertain"); err != nil {
		t.Fatal(err)
	}
	set(w, 1, 30, ErrOrganizationExposure)
	set(w, 1, 30, ErrOrganizationExposure) // same rejected change, same revision
	set(l, 1, 26, ErrOrganizationCapacity)
	settlement := Settlement{TenantID: w.tenant, AttemptID: "paid", EventID: "terminal", Claim: claim, Usage: Vector{"requests": 1, "tokens": 20}}
	for range 2 {
		if _, err = w.Settle(ctx, settlement); err != nil {
			t.Fatal(err)
		}
	}
	set(w, 2, 30, nil)
	set(l, 1, 70, nil)
	if wsc, err := w.GetOrganizationAllocation(ctx, now); err != nil || wsc.Allocated != 100 || wsc.Grant.Amount != 30 || wsc.Grant.Revision != 3 {
		t.Fatal(wsc, err)
	}
	if deny := engineAdmit(t, l, makeDemand(l, "over", 50)); deny.Allowed || deny.BudgetID != OrganizationBudgetID {
		t.Fatal(deny)
	}
	if !engineAdmit(t, l, makeDemand(l, "fit", 40)).Allowed {
		t.Fatal("safe transferred capacity unavailable")
	}
}

type orgFailedWrite struct {
	Store
	failAt, calls int
}

func (s *orgFailedWrite) Update(ctx context.Context, tenant string, fn func(Tx) error) error {
	s.calls++
	if s.calls == s.failAt {
		return errors.New("interrupted durable write")
	}
	return s.Store.Update(ctx, tenant, fn)
}

func TestOrganizationPendingSurvivesEveryInterruptedPhase(t *testing.T) {
	now := time.Now().UTC()
	ctx := context.Background()
	for _, phase := range []int{2, 3} {
		store := &orgFailedWrite{Store: NewMemoryStore()}
		org := &OrganizationPolicy{ID: "org", Unit: DrawRequests, Limit: 2, Period: Period{Kind: "fixed", Start: now, End: now.Add(time.Hour)}}
		a := organizationEngine(t, store, "alpha", now, org)
		b := organizationEngine(t, store, "beta", now, org)
		store.calls = 0
		store.failAt = phase
		if _, err := a.SetOrganizationAllocation(ctx, now, 0, 2, "ops"); err == nil {
			t.Fatal("expected interruption")
		}
		store.failAt = 0
		before, err := a.GetOrganizationAllocation(ctx, now)
		if err != nil || before.Grant.State != "pending" || before.Unallocated != 0 {
			t.Fatal(before, err)
		}
		if _, err = b.SetOrganizationAllocation(ctx, now, 0, 1, "ops"); !errors.Is(err, ErrOrganizationCapacity) {
			t.Fatal(err)
		}
		a = organizationEngine(t, store, "alpha", now, org) // restart with same durable state
		worker, err := NewRecovery(a, nil)
		if err != nil {
			t.Fatal(err)
		}
		recovered, err := worker.ReconcileOrganizationAllocations(ctx, RecoveryPage{TenantID: "alpha", Limit: 2})
		if err != nil || recovered.Scanned != 1 || recovered.Failed != 0 {
			t.Fatal(recovered, err)
		}
		empty, err := worker.ReconcileOrganizationAllocations(ctx, RecoveryPage{TenantID: "alpha", Limit: 2})
		if err != nil || empty.Scanned != 0 {
			t.Fatal("recovery left a pending record", empty, err)
		}
		for range 2 {
			if gr, err := a.SetOrganizationAllocation(ctx, now, 0, 2, "ops"); err != nil || gr.Revision != 1 || gr.State != "applied" {
				t.Fatal(gr, err)
			}
		}
		store.calls = 0
		store.failAt = phase
		if _, err := a.SetOrganizationAllocation(ctx, now, 1, 0, "ops"); err == nil {
			t.Fatal("expected interrupted decrease")
		}
		store.failAt = 0
		if _, err = b.SetOrganizationAllocation(ctx, now, 0, 2, "ops"); !errors.Is(err, ErrOrganizationCapacity) {
			t.Fatal(err)
		}
		if _, err = a.SetOrganizationAllocation(ctx, now, 1, 0, "ops"); err != nil {
			t.Fatal(err)
		}
		if _, err = b.SetOrganizationAllocation(ctx, now, 0, 2, "ops"); err != nil {
			t.Fatal(err)
		}
		if _, err = a.SetOrganizationAllocation(ctx, now, 0, 2, "ops"); !errors.Is(err, ErrConflict) {
			t.Fatal("stale grant revived", err)
		}
	}
}

func TestOrganizationEnrollmentFencesAdmittedWorkAndClockBoundaries(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	store := NewMemoryStore()
	p := engineFixturePolicy(now)
	prior := engineFixture(t, p, func() time.Time { return now }, store)
	engineActivate(t, prior, "")
	if !engineAdmit(t, prior, engineFixtureDemand(now, "before", 1)).Allowed {
		t.Fatal("pre-enrollment fixture denied")
	}
	org := &OrganizationPolicy{ID: "org", Unit: DrawRequests, Limit: 1, Period: Period{Kind: "anchored", Anchor: now, Duration: time.Hour}}
	p.Organization = org
	p.Revision = 2
	enrolled := engineFixture(t, p, func() time.Time { return now }, store)
	engineActivate(t, enrolled, prior.policy.Reference().Digest)
	if _, err := prior.ClaimDispatch(ctx, "tenant", "before"); !errors.Is(err, ErrDenied) {
		t.Fatal("old engine claimed old unallocated attempt", err)
	}
	if _, err := enrolled.SetOrganizationAllocation(ctx, now.Add(time.Hour), 0, 1, "ops"); err != nil {
		t.Fatal(err)
	}
	if d := engineAdmit(t, enrolled, engineFixtureDemand(now, "early", 1)); d.Allowed {
		t.Fatal("future grant leaked across window")
	}
	if _, err := enrolled.SetOrganizationAllocation(ctx, now.Add(time.Second), 0, 1, "ops"); !errors.Is(err, ErrOutsidePeriod) {
		t.Fatal(err)
	}
	p.Revision++
	p.Organization = nil
	old := engineFixture(t, p, func() time.Time { return now }, store)
	if err := old.Activate(ctx, enrolled.policy.Reference().Digest); !errors.Is(err, ErrConflict) {
		t.Fatal("new revision removed organization", err)
	}
	conflicting := *org
	conflicting.Limit = 2
	p.Organization = &conflicting
	p.TenantID = "other"
	p.Revision = 1
	other := engineFixture(t, p, func() time.Time { return now }, store)
	if err := other.Activate(ctx, ""); !errors.Is(err, ErrConflict) {
		t.Fatal("replica multiplied global ceiling", err)
	}
}

func TestOrganizationConcurrentDecreaseAndTenantAdmissionConserveCapacity(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	org := &OrganizationPolicy{ID: "org", Unit: DrawRequests, Limit: 1, Period: Period{Kind: "fixed", Start: now, End: now.Add(time.Hour)}}
	for range 20 {
		store := NewMemoryStore()
		donor := organizationEngine(t, store, "tenant", now, org)
		recipient := organizationEngine(t, store, "other", now, org)
		if _, err := donor.SetOrganizationAllocation(ctx, now, 0, 1, "ops"); err != nil {
			t.Fatal(err)
		}
		ready := make(chan struct{})
		released := make(chan error, 1)
		go func() { <-ready; _, err := donor.SetOrganizationAllocation(ctx, now, 1, 0, "ops"); released <- err }()
		close(ready)
		decision, err := donor.Admit(ctx, engineFixtureDemand(now, "race", 1))
		if err != nil {
			t.Fatal(err)
		}
		reduction := <-released
		_, recipientErr := recipient.SetOrganizationAllocation(ctx, now, 0, 1, "ops")
		if decision.Allowed {
			if !errors.Is(reduction, ErrOrganizationExposure) || !errors.Is(recipientErr, ErrOrganizationCapacity) {
				t.Fatal(decision, reduction, recipientErr)
			}
		} else if reduction != nil || recipientErr != nil || decision.Reason != "organization_unfunded" {
			t.Fatal(decision, reduction, recipientErr)
		}
	}
}
