// Organization allocation uses escrow: one durable pool issues disjoint grants
// for each accounting window. Admission touches only the tenant's transaction.
package quotaplex

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"
)

const (
	organizationNamespace      = "__org_quota__"
	organizationEnrollmentKind = "org-enrollment"
	organizationLocalKind      = "org-local"
)

// OrganizationBudgetID identifies the pool draw in a quota attempt. Saved tenant budgets use a separate ID namespace.
const OrganizationBudgetID = "__organization_allocation__"

var ErrOrganizationCapacity = errors.New("insufficient unallocated organization capacity")
var ErrOrganizationExposure = errors.New("tenant consumption and outstanding holds exceed requested allocation")
var ErrOrganizationDisabled = errors.New("organization allocation is not configured")

type OrganizationPolicy struct {
	ID       string `json:"id"`
	Unit     string `json:"unit"`
	Currency string `json:"currency,omitempty"`
	Scale    uint8  `json:"scale,omitempty"`
	Limit    int64  `json:"limit"`
	Period   Period `json:"period"`
}

func (p OrganizationPolicy) draw(amount int64) BudgetDraw {
	return BudgetDraw{ID: OrganizationBudgetID, WindowID: p.ID, Unit: p.Unit, Currency: p.Currency, Scale: p.Scale, Period: p.Period, Limit: amount}
}

func (p OrganizationPolicy) validate() error {
	if !queueID(p.ID) || p.Limit <= 0 || p.Period.Kind == "rolling" {
		return fmt.Errorf("organization allocation requires an ID, positive ceiling and non-overlapping windows")
	}
	return ValidateDraw(p.draw(p.Limit))
}

// pinOrganization prevents two hosts from independently interpreting the same
// pool with different ceilings, currencies or window boundaries.
func (e *Engine) pinOrganization(ctx context.Context) error {
	p := e.policy.policy.Organization
	return e.store.Update(ctx, organizationNamespace, func(tx Tx) error {
		var digest string
		want := policyDigest(p)
		err := tx.Get("org-policy", p.ID, &digest)
		if errors.Is(err, ErrNotFound) {
			return tx.Create("org-policy", p.ID, want)
		}
		if err != nil {
			return err
		}
		if digest != want {
			return fmt.Errorf("organization policy differs from persisted ceiling: %w", ErrConflict)
		}
		return nil
	})
}

// Revision identifies one administrator's transition, including rejected
// decreases. Pending grants retain the larger of the old and requested amount
// in the organization pool until the tenant has durably acknowledged the fence.
type OrganizationGrant struct {
	Revision  int64  `json:"revision"`
	Amount    int64  `json:"amount"`
	Requested int64  `json:"requested"`
	State     string `json:"state"`
	Principal string `json:"principal,omitempty"`
}
type OrganizationAllocation struct {
	Policy      OrganizationPolicy `json:"policy"`
	TenantID    string             `json:"tenant_id"`
	Window      Window             `json:"window"`
	Allocated   int64              `json:"allocated"`
	Unallocated int64              `json:"unallocated"`
	Grant       OrganizationGrant  `json:"grant"`
}
type pendingAllocation struct {
	WindowStart time.Time         `json:"window_start"`
	Grant       OrganizationGrant `json:"grant"`
}

func (e *Engine) pendingAllocationKind() string {
	return "org-pending-" + quotaHash(e.policy.policy.Organization.ID, e.tenant)
}

type allocationKeys struct {
	window       Window
	pool, tenant string
}

func (e *Engine) allocationKeys(start time.Time) (allocationKeys, error) {
	p := e.policy.policy.Organization
	if p == nil {
		return allocationKeys{}, ErrOrganizationDisabled
	}
	w, err := p.Period.Resolve(start)
	if err != nil || !start.Equal(w.Start) {
		return allocationKeys{}, ErrOutsidePeriod
	}
	pool := quotaHash(p.ID, w)
	return allocationKeys{w, pool, quotaHash(pool, e.tenant)}, nil
}

func allocationRecord[T any](tx Tx, kind, id string) (T, error) {
	var out T
	err := tx.Get(kind, id, &out)
	if errors.Is(err, ErrNotFound) {
		return out, nil
	}
	return out, err
}

// localGrantKey is the tenant's copy of its organization grant for the window
// at a time. It reports false without an organization policy or outside of it.
func (e *Engine) localGrantKey(at time.Time) (Key, bool) {
	p := e.policy.policy.Organization
	if p == nil {
		return Key{}, false
	}
	window, err := p.Period.Resolve(at)
	return Key{Kind: organizationLocalKind, ID: quotaHash(p.ID, window)}, err == nil
}

func (e *Engine) organizationDraw(tx Tx, at time.Time) (BudgetDraw, error) {
	p := e.policy.policy.Organization
	window, err := p.Period.Resolve(at)
	if err != nil {
		return BudgetDraw{}, drawDenied(ReasonOrganizationWindowInactive, "organization allocation window is inactive", OrganizationBudgetID)
	}
	grant, err := allocationRecord[OrganizationGrant](tx, organizationLocalKind, quotaHash(p.ID, window))
	if err != nil {
		return BudgetDraw{}, err
	}
	if grant.Revision > 0 && (grant.Amount < 0 || grant.Amount > p.Limit || (grant.State != "applied" && grant.State != "exposure_exceeds_allocation")) {
		return BudgetDraw{}, fmt.Errorf("invalid tenant organization grant: %w", ErrConflict)
	}
	if grant.Revision < 1 || grant.Amount <= 0 {
		return BudgetDraw{}, drawDenied(ReasonOrganizationUnfunded, "no organization allocation in this window", OrganizationBudgetID)
	}
	return p.draw(grant.Amount), nil
}

func (e *Engine) GetOrganizationAllocation(ctx context.Context, start time.Time) (OrganizationAllocation, error) {
	if start.IsZero() && e.policy.policy.Organization != nil {
		window, err := e.policy.policy.Organization.Period.Resolve(e.clock())
		if err != nil {
			return OrganizationAllocation{}, err
		}
		start = window.Start
	}
	keys, err := e.allocationKeys(start)
	if err != nil {
		return OrganizationAllocation{}, err
	}
	p := *e.policy.policy.Organization
	var result OrganizationAllocation
	err = e.store.View(ctx, organizationNamespace, func(tx Tx) error {
		allocated, err := allocationRecord[int64](tx, "org-pool", keys.pool)
		if err != nil {
			return err
		}
		grant, err := allocationRecord[OrganizationGrant](tx, "org-grant", keys.tenant)
		if err != nil {
			return err
		}
		if grant.Revision == 0 {
			grant.State = "unallocated"
		}
		result = OrganizationAllocation{Policy: p, TenantID: e.tenant, Window: keys.window, Allocated: allocated, Unallocated: p.Limit - allocated, Grant: grant}
		return nil
	})
	return result, err
}

// SetOrganizationAllocation is a resumable three-transaction change.
// Increasing first reserves organization capacity. Decreasing first fences
// tenant admissions against the lower limit and checks the existing book.
// Any failure can retry the same tenant, window, revision and requested amount.
func (e *Engine) SetOrganizationAllocation(ctx context.Context, start time.Time, expected, amount int64, principal string) (OrganizationGrant, error) {
	keys, err := e.allocationKeys(start)
	if err != nil {
		return OrganizationGrant{}, err
	}
	if expected < 0 || expected == math.MaxInt64 || amount < 0 || policyText(principal, false) != nil {
		return OrganizationGrant{}, fmt.Errorf("exact revision, nonnegative allocation and administrator required")
	}
	if err := e.Ready(ctx); err != nil {
		return OrganizationGrant{}, err
	}
	revision := expected + 1
	var grant OrganizationGrant
	err = e.store.Update(ctx, organizationNamespace, func(tx Tx) error {
		var digest string
		if err := tx.Get("org-policy", e.policy.policy.Organization.ID, &digest); err != nil {
			return err
		}
		if digest != policyDigest(e.policy.policy.Organization) {
			return ErrConflict
		}
		current, err := allocationRecord[OrganizationGrant](tx, "org-grant", keys.tenant)
		if err != nil {
			return err
		}
		if current.Revision == revision && current.Requested == amount {
			grant = current
			return nil
		}
		if current.Revision != expected || current.State == "pending" {
			return ErrConflict
		}
		allocated, err := allocationRecord[int64](tx, "org-pool", keys.pool)
		if err != nil {
			return err
		}
		increase := max(int64(0), amount-current.Amount)
		if allocated < 0 || allocated > e.policy.policy.Organization.Limit {
			return ErrConflict
		}
		if increase > e.policy.policy.Organization.Limit-allocated {
			return ErrOrganizationCapacity
		}
		if !e.clock().Before(keys.window.End) {
			return ErrOutsidePeriod
		}
		grant = OrganizationGrant{Revision: revision, Amount: current.Amount, Requested: amount, State: "pending", Principal: principal}
		if err = tx.Put("org-pool", keys.pool, allocated+increase); err != nil {
			return err
		}
		if err := tx.Create(e.pendingAllocationKind(), keys.pool, pendingAllocation{WindowStart: keys.window.Start, Grant: grant}); err != nil {
			return err
		}
		return tx.Put("org-grant", keys.tenant, grant)
	})
	if err != nil {
		return OrganizationGrant{}, err
	}
	if grant.State == "pending" {
		applied, err := e.applyOrganizationGrant(ctx, keys, grant)
		if err != nil {
			return OrganizationGrant{}, err
		}
		grant, err = e.finishOrganizationGrant(ctx, keys, grant, applied)
		if err != nil {
			return OrganizationGrant{}, err
		}
	}
	if grant.State == "exposure_exceeds_allocation" {
		return grant, ErrOrganizationExposure
	}
	return grant, nil
}

func (e *Engine) applyOrganizationGrant(ctx context.Context, k allocationKeys, change OrganizationGrant) (OrganizationGrant, error) {
	counter := e.policy.policy.Organization.draw(change.Requested).counter(e.policy.policy.ID, k.window)
	footprint := Footprint{
		Shared:    []Key{{Kind: organizationLocalKind, ID: k.pool}, {Kind: budgetKind, ID: counter.Key}},
		Reference: []Key{e.ReadyKey()},
	}
	var applied OrganizationGrant
	err := updateKeys(ctx, e.store, e.tenant, footprint, func(tx Tx) error {
		var head PolicyRef
		if err := tx.Get(policyHeadKind, "active", &head); err != nil {
			return err
		}
		if head != e.policy.Reference() {
			return ErrConflict
		}
		local, err := allocationRecord[OrganizationGrant](tx, organizationLocalKind, k.pool)
		if err != nil {
			return err
		}
		if local.Revision == change.Revision && local.Requested == change.Requested {
			applied = local
			return nil
		}
		if local.Revision != change.Revision-1 || local.Amount != change.Amount {
			return ErrConflict
		}

		applied = change
		applied.State = "applied"
		applied.Amount = change.Requested
		if change.Requested < change.Amount {
			balance, err := loadBudget(tx, counter)
			if err != nil {
				return err
			}
			available, err := budgetAvailable(balance, change.Requested)
			if err != nil {
				return err
			}
			if available < 0 {
				applied.Amount = change.Amount
				applied.State = "exposure_exceeds_allocation"
			}
			// Record the ceiling even if the counter does not move. An admission
			// in a serializable transaction may have read the previous grant, and
			// only a change of this record makes it start over.
			balance.Limit, balance.LimitPolicy = applied.Amount, e.policy.ref
			if err := tx.Put(budgetKind, counter.Key, balance); err != nil {
				return err
			}
		}
		return tx.Put(organizationLocalKind, k.pool, applied)
	})
	return applied, err
}

func (e *Engine) finishOrganizationGrant(ctx context.Context, k allocationKeys, change, applied OrganizationGrant) (OrganizationGrant, error) {
	var result OrganizationGrant
	err := e.store.Update(ctx, organizationNamespace, func(tx Tx) error {
		var current OrganizationGrant
		if err := tx.Get("org-grant", k.tenant, &current); err != nil {
			return err
		}
		if current.Revision != change.Revision || current.Requested != change.Requested {
			return ErrConflict
		}
		if current.State != "pending" {
			result = current
			return nil
		}
		release := max(change.Amount, change.Requested) - applied.Amount
		if release > 0 {
			var allocated int64
			if err := tx.Get("org-pool", k.pool, &allocated); err != nil {
				return err
			}
			if allocated < release {
				return ErrConflict
			}
			if err := tx.Put("org-pool", k.pool, allocated-release); err != nil {
				return err
			}
		}
		if err := tx.Create("org-allocation-history", quotaHash(k.tenant, change.Revision), applied); err != nil {
			return err
		}
		if err := tx.Delete(e.pendingAllocationKind(), k.pool); err != nil {
			return err
		}
		result = applied
		return tx.Put("org-grant", k.tenant, applied)
	})
	return result, err
}

// ReconcileOrganizationAllocations finishes escrow changes after a process
// stops between the central reservation and the local fence acknowledgement.
func (r *Recovery) ReconcileOrganizationAllocations(ctx context.Context, page RecoveryPage) (RecoveryReport, error) {
	e := r.engine
	if e.policy.policy.Organization == nil {
		return RecoveryReport{Done: true}, nil
	}
	items, report, err := r.scanNamespace(ctx, page, e.pendingAllocationKind(), organizationNamespace)
	if err != nil {
		return report, err
	}
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		report.Scanned++
		report.NextAfterID = item.ID
		var change pendingAllocation
		if err := DecodeStoreValue(item.Value, &change); err != nil {
			recoveryFailure(&report, item.ID, err)
			continue
		}
		keys, err := e.allocationKeys(change.WindowStart)
		if err != nil || keys.pool != item.ID || change.Grant.State != "pending" || change.Grant.Revision < 1 {
			recoveryFailure(&report, item.ID, ErrConflict)
			continue
		}
		_, err = e.SetOrganizationAllocation(ctx, change.WindowStart, change.Grant.Revision-1, change.Grant.Requested, change.Grant.Principal)
		if err != nil && !errors.Is(err, ErrOrganizationExposure) {
			recoveryFailure(&report, item.ID, err)
		}
	}
	return report, nil
}
