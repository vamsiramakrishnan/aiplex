package auth

import (
	"fmt"
	"slices"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

const budgetAdjustmentPrefix = "aiplex:budget:adjust:"

// ValidateBudgetAdjuster restricts this role to pinned groups and literal
// targets. Tenant selection remains independent of the grants checked here.
func ValidateBudgetAdjuster(binding models.RoleBinding) error {
	if strings.TrimSpace(binding.Provider) == "" || strings.TrimSpace(binding.PoolID) == "" {
		return fmt.Errorf("budget_adjuster requires provider and pool_id")
	}
	if len(binding.Scopes) == 0 || len(binding.Scopes) > 1024 {
		return fmt.Errorf("budget_adjuster requires 1 to 1024 named budget grants")
	}
	for _, scope := range binding.Scopes {
		target, ok := strings.CutPrefix(scope, budgetAdjustmentPrefix)
		tenant, budgetID, found := strings.Cut(target, ":")
		if !ok || !found || !tenants.ValidID(tenant) || !budgets.ValidID(budgetID) {
			return fmt.Errorf("budget_adjuster requires exact aiplex:budget:adjust:<tenant>:<budget> scopes")
		}
	}
	return nil
}

// CanAdjustBudget requires a grant from the adjuster binding itself. Never
// infer a target from manual grants, another role, or a namespace wildcard.
func CanAdjustBudget(access *models.ResolvedAccess, tenant, budgetID string) bool {
	return access != nil && access.Identity.ActorID == "" &&
		slices.Contains(access.Roles, models.RoleBudgetAdjuster) &&
		slices.Contains(access.BudgetAdjustmentScopes, budgetAdjustmentPrefix+tenant+":"+budgetID)
}
