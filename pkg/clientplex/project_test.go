package clientplex

import (
	"slices"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
)

func TestProjectClaudeGatewayPolicies(t *testing.T) {
	projections := []accesspolicy.GroupProjection{
		{
			Group: accesspolicy.GroupRef{Source: "source-a", ID: "eng"},
			Allowed: []accesspolicy.ProjectedModel{
				{Model: accesspolicy.ModelFacts{ID: "claude-opus-4-6", Alias: "opus"}, Allowed: true},
				{Model: accesspolicy.ModelFacts{ID: "claude-sonnet-4-5", Alias: "sonnet"}, Allowed: true},
				{Model: accesspolicy.ModelFacts{ID: "claude-opus-4-6", Alias: "opus"}, Allowed: true}, // duplicate deduped
			},
		},
		{
			Group: accesspolicy.GroupRef{Source: "source-a", ID: "platform"},
			Allowed: []accesspolicy.ProjectedModel{
				{Model: accesspolicy.ModelFacts{ID: "claude-sonnet-4-5", Alias: "sonnet"}, Allowed: true},
				{Model: accesspolicy.ModelFacts{ID: "claude-opus-4-6", Alias: "opus"}, Allowed: true, Conditional: true},
			},
		},
		{
			Group: accesspolicy.GroupRef{Source: "source-a", ID: "interns"},
			Allowed: []accesspolicy.ProjectedModel{
				{Model: accesspolicy.ModelFacts{ID: "claude-sonnet-4-5", Alias: "sonnet"}, Allowed: true},
			},
			Denied: []accesspolicy.ProjectedModel{
				{Model: accesspolicy.ModelFacts{ID: "claude-opus-4-6", Alias: "opus"}, Allowed: false, Conditional: true},
			},
		},
		{
			Group: accesspolicy.GroupRef{Source: "source-a", ID: "restricted"},
		},
	}

	rules, warnings := ProjectClaudeGatewayPolicies(projections, true)
	if len(rules) != 2 {
		t.Fatalf("expected 2 merged GroupModelRule entries, got %+v", rules)
	}
	// Sorted alphabetically by models: ["opus", "sonnet"] vs ["sonnet"]
	if !slices.Equal(rules[0].Groups, []string{"eng", "platform"}) || !slices.Equal(rules[0].Models, []string{"opus", "sonnet"}) || !rules[0].Desktop {
		t.Fatalf("unexpected rules[0]: %+v", rules[0])
	}
	if !slices.Equal(rules[1].Groups, []string{"interns"}) || !slices.Equal(rules[1].Models, []string{"sonnet"}) || !rules[1].Desktop {
		t.Fatalf("unexpected rules[1]: %+v", rules[1])
	}
	if len(warnings) != 3 {
		t.Fatalf("expected 3 warnings (2 conditional + 1 empty group), got %v", warnings)
	}
	joined := strings.Join(warnings, "\n")
	for _, substr := range []string{`group "platform"`, `group "interns"`, `group "restricted"`} {
		if !strings.Contains(joined, substr) {
			t.Fatalf("warnings missing %q:\n%s", substr, joined)
		}
	}
}

func TestProjectAntigravityModels(t *testing.T) {
	proj := accesspolicy.GroupProjection{
		Group: accesspolicy.GroupRef{Source: "source-a", ID: "eng"},
		Allowed: []accesspolicy.ProjectedModel{
			{Model: accesspolicy.ModelFacts{ID: "gemini-2.5-pro"}, Allowed: true},
			{Model: accesspolicy.ModelFacts{ID: "claude-sonnet-4-5", Alias: "claude-sonnet"}, Allowed: true, Conditional: true},
			{Model: accesspolicy.ModelFacts{ID: "gemini-2.5-pro"}, Allowed: true},
		},
	}
	out := ProjectAntigravityModels(proj)
	if !slices.Equal(out.AllowedModels, []string{"claude-sonnet", "gemini-2.5-pro"}) || out.DefaultModel != "claude-sonnet" {
		t.Fatalf("unexpected Antigravity projection: %+v", out)
	}
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "conditional") {
		t.Fatalf("expected conditional warning, got %v", out.Warnings)
	}

	empty := ProjectAntigravityModels(accesspolicy.GroupProjection{Group: accesspolicy.GroupRef{ID: "nobody"}})
	if len(empty.AllowedModels) != 0 || empty.DefaultModel != "" || len(empty.Warnings) == 0 {
		t.Fatalf("unexpected empty projection: %+v", empty)
	}
}
