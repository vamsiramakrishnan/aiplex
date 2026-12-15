package api

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// BAICSpendPolicy is operator-owned. A caller-supplied entitlement or an
// upstream 200 cannot establish that a request used included capacity.
type BAICSpendPolicy struct {
	Mode              string             `json:"mode"`
	BudgetID          string             `json:"budget_id,omitempty"`
	FallbackBudgetID  string             `json:"fallback_budget_id,omitempty"`
	PrincipalBudgetID string             `json:"principal_budget_id,omitempty"`
	NativeTariffs     []BAICNativeTariff `json:"native_tariffs,omitempty"`
}

var spendBudgetID = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$")

func (p BAICSpendPolicy) validate() error {
	if p.PrincipalBudgetID != "" && (p.Mode != "budgeted" || !spendBudgetID.MatchString(p.PrincipalBudgetID) || p.PrincipalBudgetID == p.BudgetID || p.PrincipalBudgetID == p.FallbackBudgetID) {
		return fmt.Errorf("business_ai_code principal_budget_id requires a distinct valid budget in budgeted mode")
	}
	if p.NativeTariffs != nil && (p.Mode != "budgeted" || len(p.NativeTariffs) == 0 || len(p.NativeTariffs) > 128) {
		return fmt.Errorf("business_ai_code native_tariffs requires 1 to 128 models in budgeted mode")
	}
	if p.NativeTariffs != nil && p.PrincipalBudgetID == "" {
		return fmt.Errorf("business_ai_code native_tariffs requires principal_budget_id")
	}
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
		if refusal := requireSpendBudget(p.BudgetID, draws); refusal != nil || p.PrincipalBudgetID == "" {
			return refusal
		}
		return requireSpendDraw(p.PrincipalBudgetID, draws, budgets.PartitionPerPrincipal)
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
	return requireSpendDraw(id, draws, budgets.PartitionShared)
}

func requireSpendDraw(id string, draws []quotaplex.BudgetDraw, partition string) *execution.StatusError {
	found := false
	for i, d := range draws {
		if d.ID != id {
			continue
		}
		scoped := d.ScopeKey == "" && (d.Partition == "" || d.Partition == budgets.PartitionShared)
		if partition == budgets.PartitionPerPrincipal {
			principal, ok := strings.CutPrefix(d.ScopeKey, "principal:")
			scoped = d.Partition == partition && ok && principal != ""
		}
		if !scoped || d.Unit != quotaplex.DrawCost || d.Currency != "USD" || d.EffectiveMeteringBasis() != quotaplex.MeteringBasisGross ||
			d.OnUnknownCost != "" && d.OnUnknownCost != quotaplex.UnknownCostDeny || d.CounterID != "" && d.CounterID != d.ID {
			return &execution.StatusError{Status: 403, Code: "BAIC_BUDGET_INVALID", Message: "Business AI Code requires a " + partition + " gross USD budget with its own counter and unknown cost denied"}
		}
		draws[i].RequirePositiveCost = true
		found = true
	}
	if found {
		return nil
	}
	return &execution.StatusError{Status: 403, Code: "BAIC_BUDGET_REQUIRED", Message: "the required " + partition + " Business AI Code spend budget does not cover this request"}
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
