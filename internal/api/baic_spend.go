package api

import (
	"context"
	"fmt"
	"regexp"
	"slices"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// BAICSpendPolicy is operator-owned. A caller-supplied entitlement or an
// upstream 200 cannot establish that a request used included capacity.
type BAICSpendPolicy struct {
	Mode             string `json:"mode"`
	BudgetID         string `json:"budget_id,omitempty"`
	FallbackBudgetID string `json:"fallback_budget_id,omitempty"`
}

var spendBudgetID = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$")

func (p BAICSpendPolicy) validate() error {
	if p.FallbackBudgetID != "" && (!spendBudgetID.MatchString(p.FallbackBudgetID) || p.Mode == "blocked" || p.FallbackBudgetID == p.BudgetID) {
		return fmt.Errorf("business_ai_code fallback_budget_id requires a distinct valid budget and an enabled route")
	}
	switch p.Mode {
	case "included_only", "blocked":
		if p.BudgetID != "" {
			return fmt.Errorf("business_ai_code budget_id requires budgeted mode")
		}
	case "budgeted":
		if !spendBudgetID.MatchString(p.BudgetID) {
			return fmt.Errorf("business_ai_code budgeted mode requires a valid budget_id")
		}
	default:
		return fmt.Errorf("business_ai_code mode must be included_only, budgeted or blocked")
	}
	return nil
}

func (p BAICSpendPolicy) applies(target quotaplex.Target) bool {
	return p.Mode != "" && target.Provider == modelapi.ProviderBusinessAICode &&
		(target.Operation == modelapi.BusinessAICodeGenerateOperation || target.Operation == modelapi.BusinessAICodeStreamGenerateOperation)
}

// enforce runs after member and override resolution, before admission. Mark
// the existing draw so the engine checks its price inside the same transaction.
// No read-then-debit race and no separate spend counter.
func (p BAICSpendPolicy) enforce(target quotaplex.Target, tier string, draws []quotaplex.BudgetDraw) *execution.StatusError {
	if !p.applies(target) {
		return nil
	}
	switch p.Mode {
	case "included_only":
		if tier == modelapi.BillingTierIncludedPool {
			return nil
		}
		return &execution.StatusError{Status: 403, Code: "BAIC_INCLUDED_ONLY", Message: "Business AI Code requires a managed included surface with overage disabled. For native egress configure a spend budget"}
	case "budgeted":
		return requireSpendBudget(p.BudgetID, draws)
	default:
		return &execution.StatusError{Status: 403, Code: "BAIC_BLOCKED", Message: "Business AI Code generation is paused by the tenant"}
	}
}

func requiresPositiveCost(draws []quotaplex.BudgetDraw) bool {
	return slices.ContainsFunc(draws, func(d quotaplex.BudgetDraw) bool { return d.RequirePositiveCost })
}

func requireSpendBudget(id string, draws []quotaplex.BudgetDraw) *execution.StatusError {
	if id == "" {
		return &execution.StatusError{Status: 403, Code: "BAIC_FALLBACK_NOT_APPROVED", Message: "a separate spend budget is required for this alternate provider"}
	}
	found := false
	for i, d := range draws {
		if d.ID != id {
			continue
		}
		if d.Unit != quotaplex.DrawCost || d.Currency != "USD" || d.EffectiveMeteringBasis() != quotaplex.MeteringBasisGross || d.OnUnknownCost == quotaplex.UnknownCostAllowAndFlag || d.ScopeKey != "" || d.CounterID != "" && d.CounterID != d.ID {
			return &execution.StatusError{Status: 403, Code: "BAIC_BUDGET_INVALID", Message: "Business AI Code requires a shared gross USD budget with its own counter and unknown cost denied"}
		}
		draws[i].RequirePositiveCost = true
		found = true
	}
	if found {
		return nil
	}
	return &execution.StatusError{Status: 403, Code: "BAIC_BUDGET_REQUIRED", Message: "the required Business AI Code spend budget does not cover this request"}
}

// Check every non-BAIC candidate on a mixed route, even if a breaker,
// disabled primary or ordering strategy skipped the first attempt.
func (x *routeExchange) hasBAIC(ctx context.Context) (bool, error) {
	if len(x.backends) < 2 {
		return false, nil
	}
	for _, b := range x.backends {
		conn, err := x.h.accessPointSurface(ctx, x.tenant, b.SurfaceRef)
		if err != nil {
			return false, quotaStatus(503, "BAIC_ROUTE_UNAVAILABLE", "cannot verify billing for every backend on this route")
		}
		if conn.Surface.IsBusinessAICode() {
			return true, nil
		}
	}
	return false, nil
}
