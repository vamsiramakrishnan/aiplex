package quotaplex

import (
	"context"
	"math"
)

// UnknownBudgetHold summarizes the exposure locked by unknown attempts for one
// budget window key.
type UnknownBudgetHold struct {
	Amount   int64
	Attempts int
}

const (
	principalUnknownPageLimit = 100
	principalUnknownMaxPages  = 20
)

// PrincipalUnknownExposure sums the budget reservations held by attempts in the
// "unknown" state belonging to principalID across the requested budgetKeys. It
// reads only the open attempts of that principal. Returns complete=false if the
// tally may be a lower bound: the principal has more open attempts than the page
// bound, one of them cannot be read, or the list of open attempts is not audited
// yet after an upgrade.
func (e *Engine) PrincipalUnknownExposure(ctx context.Context, tenant, principalID string, budgetKeys map[string]struct{}) (map[string]UnknownBudgetHold, bool, error) {
	if err := e.checkTenant(tenant); err != nil {
		return nil, false, err
	}
	if principalID == "" || len(budgetKeys) == 0 {
		return nil, true, nil
	}
	tally := principalTally{holds: map[string]UnknownBudgetHold{}, budgets: budgetKeys, complete: true}
	after := openAttemptRange(principalID)
	for range principalUnknownMaxPages {
		page, err := e.openAttempts(ctx, tenant, after, principalUnknownPageLimit)
		if err != nil {
			return nil, false, err
		}
		tally.complete = tally.complete && page.audited
		for i := range page.attempts {
			if !ofPrincipal(page.attempts[i].entry, principalID) {
				page.done = true
				break
			}
			tally.add(&page.attempts[i])
		}
		if page.done {
			// An attempt that could not be read has no known principal.
			nobody, err := e.openAttempts(ctx, tenant, openAttemptRange(""), 1)
			if err != nil {
				return nil, false, err
			}
			unattributed := len(nobody.attempts) > 0 && ofPrincipal(nobody.attempts[0].entry, "")
			return tally.holds, tally.complete && !unattributed, nil
		}
		after = page.next
	}
	return tally.holds, false, nil
}

type principalTally struct {
	holds    map[string]UnknownBudgetHold
	budgets  map[string]struct{}
	complete bool
}

func (t *principalTally) add(attempt *openAttempt) {
	if attempt.err != nil {
		t.complete = false
		return
	}
	if attempt.stale() || attempt.Decision.State != "unknown" {
		return
	}
	for _, b := range attempt.Plan.Budgets {
		if b.UnknownCost || b.Demand <= 0 {
			continue
		}
		if _, wanted := t.budgets[b.Key]; !wanted {
			continue
		}
		hold := t.holds[b.Key]
		if b.Demand > math.MaxInt64-hold.Amount {
			t.complete = false
		} else {
			hold.Amount += b.Demand
		}
		hold.Attempts++
		t.holds[b.Key] = hold
	}
}
