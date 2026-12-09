package accesspolicy

import (
	"context"
	"strings"
	"testing"
)

func TestRewriteLegacyToolExpr(t *testing.T) {
	in := `tool.connection == "tool.connection" && !tool.annotations.read_only && tool.annotations.destructive && !tool.annotations.idempotent && tool.annotations.open_world && caller.agent == "ops-bot" && caller.client == "cli" && !tool.annotations.read_only_hint`
	got, warnings := RewriteLegacyToolExpr(in)
	want := `tool.connection_id == "tool.connection" && !tool.annotations.read_only_hint && tool.annotations.destructive_hint && !tool.annotations.idempotent_hint && tool.annotations.open_world_hint && caller.workload == "ops-bot" && request.client_kind == "cli" && !tool.annotations.read_only_hint`
	if got != want {
		t.Fatalf("RewriteLegacyToolExpr mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "caller.client") {
		t.Fatalf("expected caller.client warning, got %v", warnings)
	}

	// Must remain idempotent.
	got2, warnings2 := RewriteLegacyToolExpr(got)
	if got2 != got || len(warnings2) != 0 {
		t.Fatalf("expected idempotent rewrite, got %q warnings=%v", got2, warnings2)
	}

	// request.time emits explicit warning.
	_, rtWarnings := RewriteLegacyToolExpr(`request.time.getHours() > 9`)
	if len(rtWarnings) != 1 || !strings.Contains(rtWarnings[0], "request.time") {
		t.Fatalf("expected request.time warning, got %v", rtWarnings)
	}
}

func TestMigrateToolConnectionPolicy(t *testing.T) {
	empty, err := MigrateToolConnectionPolicy("conn-empty", LegacyToolPolicySpec{})
	if err != nil || len(empty.Policies) != 0 {
		t.Fatalf("expected empty migration result, got %+v err=%v", empty, err)
	}

	res, err := MigrateToolConnectionPolicy("github.prod-v1", LegacyToolPolicySpec{
		Allow:    []string{"issues.*", "repos.*"},
		Deny:     []string{"issues.delete"},
		ReadOnly: true,
		Rules: []LegacyToolRule{
			{
				ID:      "no-force-agent!",
				When:    `caller.agent == "intern-bot" && args.force == true`,
				Effect:  EffectDeny,
				Message: "intern-bot cannot force operations",
			},
			{
				ID:      "no-force-agent!",
				When:    `caller.client == "script" && tool.connection == "github.prod-v1"`,
				Effect:  EffectDeny,
				Message: "script blocked",
			},
		},
	})
	if err != nil {
		t.Fatalf("MigrateToolConnectionPolicy failed: %v", err)
	}
	if len(res.Policies) != 1 {
		t.Fatalf("expected 1 policy, got %d", len(res.Policies))
	}
	p := res.Policies[0]
	if p.Scope.Kind != ScopeToolConnection || p.Scope.ID != "github.prod-v1" {
		t.Fatalf("unexpected scope: %+v", p.Scope)
	}
	if p.DefaultEffect != EffectDeny {
		t.Fatalf("expected default_effect=deny when allow is set, got %q", p.DefaultEffect)
	}
	if len(p.Rules) != 5 {
		t.Fatalf("expected 5 rules (deny, read_only, allow, 2 CEL rules), got %d", len(p.Rules))
	}
	if p.Rules[3].ID != "no-force-agent" || p.Rules[4].ID != "no-force-agent-2" {
		t.Fatalf("unexpected sanitized/deduped rule IDs: %q, %q", p.Rules[3].ID, p.Rules[4].ID)
	}
	if !strings.Contains(p.Rules[4].When, "request.client_kind") || !strings.Contains(p.Rules[4].When, "tool.connection_id") {
		t.Fatalf("unexpected rewritten expr: %s", p.Rules[4].When)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "caller.client") {
		t.Fatalf("expected caller.client warning, got %v", res.Warnings)
	}

	boolPtr := func(v bool) *bool { return &v }
	// Verify behavioral equivalence under EvaluateStack.
	allowedDec := EvaluateStack(context.Background(), res.Policies, EvalInput{
		Plane:  PlaneTool,
		Caller: Caller{Principal: "alice", Kind: "user", Workload: "good-bot"},
		Tool: ToolFacts{
			ConnectionID: "github.prod-v1",
			Name:         "issues.get",
			Annotations:  Annotations{ReadOnlyHint: boolPtr(true)},
		},
	})
	if !allowedDec.Allowed {
		t.Fatalf("expected read-only exposed tool to be allowed, got %+v", allowedDec)
	}

	writeDenied := EvaluateStack(context.Background(), res.Policies, EvalInput{
		Plane:  PlaneTool,
		Caller: Caller{Principal: "alice", Kind: "user"},
		Tool: ToolFacts{
			ConnectionID: "github.prod-v1",
			Name:         "issues.get",
			Annotations:  Annotations{ReadOnlyHint: boolPtr(false)},
		},
	})
	if writeDenied.Allowed {
		t.Fatalf("expected non-read-only call to be denied")
	}

	unannotatedDenied := EvaluateStack(context.Background(), res.Policies, EvalInput{
		Plane:  PlaneTool,
		Caller: Caller{Principal: "alice", Kind: "user"},
		Tool: ToolFacts{
			ConnectionID: "github.prod-v1",
			Name:         "issues.get",
		},
	})
	if unannotatedDenied.Allowed {
		t.Fatalf("expected unannotated tool to be denied by read-only policy, got %+v", unannotatedDenied)
	}

	deletedTool := EvaluateStack(context.Background(), res.Policies, EvalInput{
		Plane:  PlaneTool,
		Caller: Caller{Principal: "alice", Kind: "user"},
		Tool: ToolFacts{
			ConnectionID: "github.prod-v1",
			Name:         "issues.delete",
			Annotations:  Annotations{ReadOnlyHint: boolPtr(true)},
		},
	})
	if deletedTool.Allowed {
		t.Fatalf("expected explicit deny tool to be denied")
	}

	unlistedTool := EvaluateStack(context.Background(), res.Policies, EvalInput{
		Plane:  PlaneTool,
		Caller: Caller{Principal: "alice", Kind: "user"},
		Tool: ToolFacts{
			ConnectionID: "github.prod-v1",
			Name:         "billing.read",
			Annotations:  Annotations{ReadOnlyHint: boolPtr(true)},
		},
	})
	if unlistedTool.Allowed {
		t.Fatalf("expected unlisted tool to be denied by default")
	}
}

func TestMigrateToolConnectionPolicyRejectsRequestTimeWithClearError(t *testing.T) {
	res, err := MigrateToolConnectionPolicy("conn-time", LegacyToolPolicySpec{
		Rules: []LegacyToolRule{
			{ID: "after-hours", When: "request.time.getHours() >= 18", Effect: EffectDeny},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "request.time") || !strings.Contains(err.Error(), "expires_at") {
		t.Fatalf("expected clear request.time error, got err=%v warnings=%v", err, res.Warnings)
	}
}

func TestMigrateAccessPointRulesAndToolRules(t *testing.T) {
	skillRes, err := MigrateAccessPointRules("team-ap", PlaneSkill, []LegacyToolRule{
		{ID: "require-trusted", When: `!tier_at_least(trust.tier, "trusted")`, Effect: EffectDeny, Message: "skill trust too low"},
	})
	if err != nil {
		t.Fatalf("MigrateAccessPointRules failed: %v", err)
	}
	if len(skillRes.Policies) != 1 || skillRes.Policies[0].Scope.Kind != ScopeAccessPoint || skillRes.Policies[0].DefaultEffect != EffectAllow {
		t.Fatalf("unexpected skill migration result: %+v", skillRes.Policies)
	}

	toolRes, err := MigrateAccessPointToolRules("team-ap", "search", []string{"search.query", "search.fetch"}, []LegacyToolRule{
		{ID: "no-admin-query", When: `args.mode == "admin"`, Effect: EffectDeny, Message: "admin mode blocked"},
	})
	if err != nil {
		t.Fatalf("MigrateAccessPointToolRules failed: %v", err)
	}
	if len(toolRes.Policies) != 1 || toolRes.Policies[0].DefaultEffect != EffectDeny {
		t.Fatalf("unexpected AP tool migration policy: %+v", toolRes.Policies)
	}

	// Verify connection scoping + expose + CEL rule evaluation.
	passDec := EvaluateStack(context.Background(), toolRes.Policies, EvalInput{
		Plane:       PlaneTool,
		AccessPoint: AccessPoint{ID: "team-ap"},
		Caller:      Caller{Principal: "alice", Kind: "user"},
		Tool:        ToolFacts{ConnectionID: "search", Name: "search.query"},
		Args:        []byte(`{"mode":"normal"}`),
	})
	if !passDec.Allowed {
		t.Fatalf("expected exposed tool with normal mode to pass, got %+v", passDec)
	}

	denyArgs := EvaluateStack(context.Background(), toolRes.Policies, EvalInput{
		Plane:       PlaneTool,
		AccessPoint: AccessPoint{ID: "team-ap"},
		Caller:      Caller{Principal: "alice", Kind: "user"},
		Tool:        ToolFacts{ConnectionID: "search", Name: "search.query"},
		Args:        []byte(`{"mode":"admin"}`),
	})
	if denyArgs.Allowed {
		t.Fatalf("expected admin mode rule to deny")
	}

	denyUnexposed := EvaluateStack(context.Background(), toolRes.Policies, EvalInput{
		Plane:       PlaneTool,
		AccessPoint: AccessPoint{ID: "team-ap"},
		Caller:      Caller{Principal: "alice", Kind: "user"},
		Tool:        ToolFacts{ConnectionID: "search", Name: "search.admin"},
		Args:        []byte(`{}`),
	})
	if denyUnexposed.Allowed {
		t.Fatalf("expected unexposed tool to deny")
	}
}
