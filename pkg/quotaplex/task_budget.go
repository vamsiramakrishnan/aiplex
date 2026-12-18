package quotaplex

import "fmt"

// TaskBudget is a server-owned, immutable ceiling for a single run. Only
// trusted orchestration code selects the verification phase. Append the
// resulting draws to every other applicable limit, never replace them.
//
// Work draws against both the task and its smaller work allowance. The
// difference is reserved inside this task only. The verifier draws from the
// total once. Its admission can still fail under a separate shared limit.
type TaskBudget struct {
	ID            string `json:"id"`
	Period        Period `json:"period"`
	Unit          string `json:"unit"` // requests or gross USD cost
	Scale         uint8  `json:"scale,omitempty"`
	Limit         int64  `json:"limit"`
	VerifyReserve int64  `json:"verify_reserve"`
}

// VerificationDraws returns the common ceiling, including any work already
// settled or outstanding. A reserve is a floor for verification, not a loan.
func (b TaskBudget) VerificationDraws() ([]BudgetDraw, error) {
	if policyText(b.ID, false) != nil || b.Period.Kind != "fixed" ||
		b.VerifyReserve <= 0 || b.Limit <= b.VerifyReserve {
		return nil, fmt.Errorf("task needs a fixed window, an ID and a verification reserve strictly inside its limit")
	}
	total := BudgetDraw{ID: "task/total/" + b.ID, Period: b.Period, Unit: b.Unit, Scale: b.Scale, Limit: b.Limit}
	switch b.Unit {
	case DrawCost:
		total.Currency = "USD"
		total.MeteringBasis = MeteringBasisGross
		total.OnUnknownCost = UnknownCostDeny
		total.RequirePositiveCost = true
	case DrawRequests:
	default:
		return nil, fmt.Errorf("task budget must count requests or gross USD cost")
	}
	if err := ValidateDraw(total); err != nil {
		return nil, err
	}
	return []BudgetDraw{total}, nil
}

// WorkDraws preserves the verification reserve even across concurrent
// admissions, late settlements and process restarts. Both constraints use
// ordinary budget counters, so no parallel reservation ledger is needed.
func (b TaskBudget) WorkDraws() ([]BudgetDraw, error) {
	draws, err := b.VerificationDraws()
	if err != nil {
		return nil, err
	}
	work := draws[0]
	work.ID = "task/work/" + b.ID
	work.Limit -= b.VerifyReserve
	return append(draws, work), nil
}
