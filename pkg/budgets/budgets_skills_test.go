package budgets

import (
	"strings"
	"testing"
)

func TestIncludeSkillCallsValidationAndPlaneResolution(t *testing.T) {
	costBudget := Budget{
		ID:                "skill-spend",
		Limit:             Limit{Unit: UnitCost, Currency: "USD", Amount: "50.00"},
		Window:            Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:           Members{Principals: []string{"p-alice"}},
		IncludeSkillCalls: true,
	}
	if err := costBudget.Validate(); err != nil {
		t.Fatalf("cost budget with IncludeSkillCalls failed validation: %v", err)
	}
	if !costBudget.Applies(PlaneSkills) || !costBudget.Applies(PlaneModels) || costBudget.Applies(PlaneTools) || costBudget.Applies(PlaneAgents) {
		t.Fatalf("unexpected plane applicability for skill cost budget")
	}

	optOut := costBudget
	optOut.ID = "models-only"
	optOut.IncludeSkillCalls = false
	if optOut.Applies(PlaneSkills) {
		t.Fatalf("cost budget without IncludeSkillCalls must not apply to PlaneSkills")
	}
	if msg := optOut.NotApplied(PlaneSkills); !strings.Contains(msg, "include_skill_calls") {
		t.Fatalf("expected NotApplied reason mentioning include_skill_calls, got %q", msg)
	}

	reqBudget := Budget{
		ID:                "skill-reqs",
		Limit:             Limit{Unit: UnitRequests, Amount: "100"},
		Window:            Window{Kind: WindowTumbling, Hours: 1},
		Members:           Members{Principals: []string{"p-alice"}},
		IncludeSkillCalls: true,
	}
	if err := reqBudget.Validate(); err == nil {
		t.Fatalf("requests budget with IncludeSkillCalls=true must be rejected")
	}
	reqBudget.IncludeSkillCalls = false
	if err := reqBudget.Validate(); err != nil || !reqBudget.Applies(PlaneSkills) {
		t.Fatalf("requests budget must apply to PlaneSkills by default: err=%v", err)
	}

	tree, err := NewTree([]Budget{costBudget, optOut})
	if err != nil {
		t.Fatalf("NewTree: %v", err)
	}
	matches, skipped, err := tree.ResolveStrictForPlane(Facts{PrincipalID: "p-alice"}, PlaneSkills, false)
	if err != nil {
		t.Fatalf("ResolveStrictForPlane: %v", err)
	}
	if len(matches) != 1 || matches[0].ID != "skill-spend" || len(skipped) != 1 || skipped[0].ID != "models-only" {
		t.Fatalf("unexpected matches=%+v skipped=%+v", matches, skipped)
	}
}
