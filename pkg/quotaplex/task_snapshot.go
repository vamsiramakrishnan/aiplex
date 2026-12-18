package quotaplex

import (
	"errors"
	"fmt"
	"slices"
)

// ReadTaskSnapshot joins the task's total counters and attempt decisions inside
// the same tenant transaction that read the caller's authorized task record.
// Use the original policy ID, including after a policy change or task expiry.
// The work ceilings are constraints on the same charges, never extra spend.
func ReadTaskSnapshot(tx Tx, policyID string, budgets []TaskBudget, attemptIDs []string) ([]DrawBalance, []Decision, error) {
	if tx == nil || policyText(policyID, false) != nil || len(budgets) == 0 {
		return nil, nil, fmt.Errorf("task snapshot needs a transaction, policy ID and budgets")
	}
	// Leave space for the task record itself.
	if len(budgets) > MaxDrawsPerDemand || len(attemptIDs) > MaxTransactionRecords-1-len(budgets) {
		return nil, nil, ErrTransactionLimit
	}
	limits := make([]BudgetLimit, len(budgets))
	keys := make([]Key, 0, len(budgets)+len(attemptIDs))
	seen := make(map[string]bool, len(budgets))
	for i, b := range budgets {
		draws, err := b.VerificationDraws()
		if err != nil {
			return nil, nil, err
		}
		d := draws[0]
		if seen[d.ID] {
			return nil, nil, ErrConflict
		}
		seen[d.ID] = true
		w, err := d.Period.Resolve(d.Period.Start)
		if err != nil {
			return nil, nil, err
		}
		limits[i] = BudgetLimit{Key: DrawKey(policyID, d, w), BudgetID: d.ID, RuleID: "budget:" + d.ID,
			Shape: DrawShape(d), Window: w, Limit: d.Limit}
		keys = append(keys, Key{Kind: budgetKind, ID: limits[i].Key})
	}
	clear(seen)
	for _, id := range attemptIDs {
		if policyText(id, false) != nil || seen[id] {
			return nil, nil, fmt.Errorf("invalid or duplicate task attempt ID")
		}
		seen[id] = true
		keys = append(keys, Key{Kind: attemptKind, ID: id})
	}
	if err := tx.Prefetch(keys); err != nil {
		return nil, nil, err
	}
	decisions := make([]Decision, len(attemptIDs))
	admitted := false
	for i, id := range attemptIDs {
		d, err := taskDecision(tx, policyID, id, limits)
		if err != nil {
			return nil, nil, err
		}
		decisions[i] = d
		admitted = admitted || d.Allowed
	}
	balances := make([]DrawBalance, len(limits))
	for i, limit := range limits {
		b, err := loadBudget(tx, limit)
		if err != nil {
			return nil, nil, err
		}
		// A task with no admissions has no counters yet. Once an attempt
		// has been admitted, a missing counter is never evidence of zero.
		if (admitted && b.LimitPolicy.ID != policyID) || b.RuleID != limit.RuleID || b.Limit != limit.Limit {
			return nil, nil, ErrConflict
		}
		available, err := budgetAvailable(b, limit.Limit)
		if err != nil {
			return nil, nil, err
		}
		balances[i] = DrawBalance{Key: b.Key, Window: b.Window, Limit: b.Limit, Held: b.Held,
			Consumed: b.Consumed, Available: available, UnknownCost: b.UnknownCost, Crossed: b.Crossed}
	}
	return balances, decisions, nil
}

func taskDecision(tx Tx, policyID, id string, limits []BudgetLimit) (Decision, error) {
	var record attemptRecord
	if err := tx.Get(attemptKind, id, &record); errors.Is(err, ErrNotFound) {
		// The host journals correlation before it attempts admission.
		return Decision{AttemptID: id, State: "pending"}, nil
	} else if err != nil {
		return Decision{}, err
	}
	d := record.Decision
	if d.AttemptID != id || record.Demand.AttemptID != id || d.Policy.ID != policyID ||
		d.TenantID == "" || d.TenantID != record.Demand.Context.TenantID || d.State == "" {
		return Decision{}, ErrConflict
	}
	for _, limit := range limits {
		if !slices.ContainsFunc(record.Demand.Budgets, func(draw BudgetDraw) bool {
			return draw.ID == limit.BudgetID && draw.Limit == limit.Limit && DrawKey(policyID, draw, limit.Window) == limit.Key
		}) {
			return Decision{}, ErrConflict
		}
	}
	return d, nil
}
