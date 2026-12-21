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
// "unknown" state belonging to principalID across the requested budgetKeys.
// Returns complete=false if the scan reaches its page bound or encounters
// unreadable attempt records so callers know the tally may be a lower bound.
func (e *Engine) PrincipalUnknownExposure(ctx context.Context, tenant, principalID string, budgetKeys map[string]struct{}) (map[string]UnknownBudgetHold, bool, error) {
	if err := e.checkTenant(tenant); err != nil {
		return nil, false, err
	}
	if principalID == "" || len(budgetKeys) == 0 {
		return nil, true, nil
	}
	holds := make(map[string]UnknownBudgetHold)
	complete := true
	after := ""
	for page := 0; page < principalUnknownMaxPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		var records []Record
		err := e.store.View(ctx, tenant, func(tx Tx) error {
			var scanErr error
			records, scanErr = tx.Scan(attemptKind, after, principalUnknownPageLimit)
			return scanErr
		})
		if err != nil {
			return nil, false, err
		}
		for _, rec := range records {
			after = rec.ID
			var attempt attemptRecord
			if err := DecodeStoreValue(rec.Value, &attempt); err != nil {
				complete = false
				continue
			}
			if attempt.Decision.State != "unknown" {
				continue
			}
			if attempt.Demand.Context.PrincipalID != principalID && attempt.Demand.Principal.ID != principalID {
				continue
			}
			for _, b := range attempt.Plan.Budgets {
				if b.UnknownCost || b.Demand <= 0 {
					continue
				}
				if _, want := budgetKeys[b.Key]; !want {
					continue
				}
				cur := holds[b.Key]
				if b.Demand > math.MaxInt64-cur.Amount {
					complete = false
				} else {
					cur.Amount += b.Demand
				}
				cur.Attempts++
				holds[b.Key] = cur
			}
		}
		if len(records) < principalUnknownPageLimit {
			return holds, complete, nil
		}
	}
	return holds, false, nil
}
