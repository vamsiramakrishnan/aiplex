package accesspolicy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDecodePolicyValidation(t *testing.T) {
	validJSON := `{
		"id": "deny-frontier-interns",
		"description": "Block frontier models for interns",
		"scope": {"kind": "access_point", "id": "eng-ap"},
		"planes": ["model"],
		"mode": "enforce",
		"rules": [{
			"id": "deny-opus",
			"effect": "deny",
			"subjects": {"groups": [{"source": "google/p1", "id": "interns"}]},
			"targets": {"models": ["claude-opus-*"], "providers": ["anthropic", "bedrock"]},
			"message": "frontier models require senior-eng approval"
		}]
	}`
	p, err := DecodePolicy([]byte(validJSON))
	if err != nil {
		t.Fatalf("DecodePolicy valid JSON failed: %v", err)
	}
	if p.ID != "deny-frontier-interns" || len(p.Rules) != 1 {
		t.Fatalf("unexpected decoded policy: %+v", p)
	}

	cases := []struct {
		name string
		raw  string
		want error
	}{
		{
			name: "empty",
			raw:  "   ",
			want: ErrInvalidPolicy,
		},
		{
			name: "unknown field",
			raw:  `{"scope":{"kind":"tenant"},"planes":["model"],"mode":"enforce","bogus":1,"rules":[{"id":"r1","effect":"deny","subjects":{"any":true},"targets":{"models":["*"]}}]}`,
			want: ErrInvalidPolicy,
		},
		{
			name: "trailing json",
			raw:  validJSON + ` {"extra":true}`,
			want: ErrInvalidPolicy,
		},
		{
			name: "tenant scope with id rejected",
			raw:  `{"scope":{"kind":"tenant","id":"abc"},"planes":["model"],"mode":"enforce","rules":[{"id":"r1","effect":"deny","subjects":{"any":true},"targets":{"models":["*"]}}]}`,
			want: ErrInvalidPolicy,
		},
		{
			name: "ap scope without id rejected",
			raw:  `{"scope":{"kind":"access_point"},"planes":["model"],"mode":"enforce","rules":[{"id":"r1","effect":"deny","subjects":{"any":true},"targets":{"models":["*"]}}]}`,
			want: ErrInvalidPolicy,
		},
		{
			name: "allow rule requires default_effect deny",
			raw:  `{"scope":{"kind":"tenant"},"planes":["model"],"mode":"enforce","rules":[{"id":"r1","effect":"allow","subjects":{"any":true},"targets":{"models":["*"]}}]}`,
			want: ErrInvalidPolicy,
		},
		{
			name: "targets any requires plane",
			raw:  `{"scope":{"kind":"tenant"},"mode":"enforce","rules":[{"id":"r1","effect":"deny","subjects":{"any":true},"targets":{"any":true}}]}`,
			want: ErrInvalidPolicy,
		},
		{
			name: "unknown cel field rejected",
			raw:  `{"scope":{"kind":"tenant"},"planes":["model"],"mode":"enforce","rules":[{"id":"r1","effect":"deny","subjects":{"any":true},"targets":{"models":["*"]},"when":"model.nonexistent == 'x'"}]}`,
			want: ErrInvalidExpression,
		},
		{
			name: "non-bool cel return rejected",
			raw:  `{"scope":{"kind":"tenant"},"planes":["model"],"mode":"enforce","rules":[{"id":"r1","effect":"deny","subjects":{"any":true},"targets":{"models":["*"]},"when":"model.id"}]}`,
			want: ErrInvalidExpression,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodePolicy([]byte(tc.raw))
			if err == nil {
				t.Fatalf("expected error wrapping %v, got nil", tc.want)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("expected error matching %v, got %v", tc.want, err)
			}
		})
	}
}

func TestMonotonicScopeNarrowingAndAuditMode(t *testing.T) {
	ctx := context.Background()
	tenantDenyOpus := Policy{
		ID:    "tenant-deny-opus",
		Scope: Scope{Kind: ScopeTenant},
		Planes: []string{
			PlaneModel,
		},
		Mode: ModeEnforce,
		Rules: []Rule{{
			ID:       "deny-opus-interns",
			Effect:   EffectDeny,
			Subjects: SubjectSpec{Groups: []GroupRef{{Source: "google/p1", ID: "interns"}}},
			Targets:  TargetSpec{Models: []string{"claude-opus-*"}},
			Message:  "tenant blocks opus for interns",
		}},
	}
	// Narrower AP allowlist CANNOT bypass broader tenant deny.
	apAllowlist := Policy{
		ID:            "ap-allowlist",
		Scope:         Scope{Kind: ScopeAccessPoint, ID: "eng-ap"},
		Planes:        []string{PlaneModel},
		Mode:          ModeEnforce,
		DefaultEffect: EffectDeny,
		Rules: []Rule{{
			ID:       "allow-opus-and-flash",
			Effect:   EffectAllow,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Models: []string{"claude-opus-*", "gemini-2.5-flash"}},
		}},
	}
	// Narrower surface deny restricts further.
	surfaceAudit := Policy{
		ID:     "surface-audit-flash",
		Scope:  Scope{Kind: ScopeModelSurface, ID: "vertex-main"},
		Planes: []string{PlaneModel},
		Mode:   ModeAudit,
		Rules: []Rule{{
			ID:       "audit-flash",
			Effect:   EffectDeny,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Models: []string{"gemini-2.5-flash"}},
		}},
	}

	stack := []Policy{apAllowlist, surfaceAudit, tenantDenyOpus}

	internOpus := EvalInput{
		Plane:       PlaneModel,
		AccessPoint: AccessPoint{ID: "eng-ap"},
		Caller: Caller{
			GroupsKnown: true,
			GroupRefs:   []GroupRef{{Source: "google/p1", ID: "interns"}},
		},
		Model: ModelFacts{
			ID:        "claude-opus-4-6",
			Provider:  "anthropic",
			SurfaceID: "anthropic-direct",
		},
	}
	dec := EvaluateStack(ctx, stack, internOpus)
	if dec.Allowed || dec.Class != ClassExplicitDeny || dec.PolicyID != "tenant-deny-opus" || dec.RuleID != "deny-opus-interns" {
		t.Fatalf("expected tenant deny to take monotonic precedence, got %+v", dec)
	}

	// Senior eng asking for gpt-4o gets rejected by AP allowlist (DefaultDeny).
	seniorGPT := EvalInput{
		Plane:       PlaneModel,
		AccessPoint: AccessPoint{ID: "eng-ap"},
		Caller: Caller{
			GroupsKnown: true,
			GroupRefs:   []GroupRef{{Source: "google/p1", ID: "senior-eng"}},
		},
		Model: ModelFacts{
			ID:        "gpt-4o",
			Provider:  "openai",
			SurfaceID: "openai-direct",
		},
	}
	dec = EvaluateStack(ctx, stack, seniorGPT)
	if dec.Allowed || dec.Class != ClassDefault || dec.Reason != ReasonDefaultDeny || dec.PolicyID != "ap-allowlist" {
		t.Fatalf("expected AP allowlist default deny, got %+v", dec)
	}

	// Intern asking for gemini-2.5-flash on vertex-main is allowed, while recording audit hit!
	internFlash := EvalInput{
		Plane:       PlaneModel,
		AccessPoint: AccessPoint{ID: "eng-ap"},
		Caller: Caller{
			GroupsKnown: true,
			GroupRefs:   []GroupRef{{Source: "google/p1", ID: "interns"}},
		},
		Model: ModelFacts{
			ID:        "gemini-2.5-flash",
			Provider:  "vertex",
			SurfaceID: "vertex-main",
		},
	}
	dec = EvaluateStack(ctx, stack, internFlash)
	if !dec.Allowed || dec.Class != ClassExplicitAllow {
		t.Fatalf("expected gemini-2.5-flash to be allowed, got %+v", dec)
	}
	if len(dec.AuditHits) != 1 || dec.AuditHits[0].PolicyID != "surface-audit-flash" || dec.AuditHits[0].RuleID != "audit-flash" {
		t.Fatalf("expected audit hit recorded cleanly, got %+v", dec.AuditHits)
	}
}

func TestSourceQualifiedGroupsAndFailClosedUnknownGroups(t *testing.T) {
	ctx := context.Background()
	policy := Policy{
		ID:     "okta-interns-deny",
		Scope:  Scope{Kind: ScopeTenant},
		Planes: []string{PlaneModel},
		Mode:   ModeEnforce,
		Rules: []Rule{
			{
				ID:       "deny-opus-okta-interns",
				Effect:   EffectDeny,
				Subjects: SubjectSpec{Groups: []GroupRef{{Source: "okta/pool-1", ID: "interns"}}},
				Targets:  TargetSpec{Models: []string{"claude-opus-*"}},
			},
			{
				ID:       "cel-in-group-gpt5",
				Effect:   EffectDeny,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Models: []string{"gpt-5*"}},
				When:     `in_group(caller.group_refs, "okta/pool-1", "contractors")`,
			},
		},
	}

	// Caller from a DIFFERENT IdP with same group ID "interns" must NOT match okta/pool-1 rule.
	otherSource := EvalInput{
		Plane: PlaneModel,
		Caller: Caller{
			GroupsKnown: true,
			GroupRefs:   []GroupRef{{Source: "google/pool-9", ID: "interns"}},
		},
		Model: ModelFacts{ID: "claude-opus-4-6"},
	}
	if dec := EvaluateStack(ctx, []Policy{policy}, otherSource); !dec.Allowed {
		t.Fatalf("expected source mismatch not to deny caller from different provider, got %+v", dec)
	}

	// Same source & id matches structured rule.
	sameSource := otherSource
	sameSource.Caller.GroupRefs = []GroupRef{{Source: "okta/pool-1", ID: "interns"}}
	if dec := EvaluateStack(ctx, []Policy{policy}, sameSource); dec.Allowed || dec.RuleID != "deny-opus-okta-interns" {
		t.Fatalf("expected exact source+id match to deny, got %+v", dec)
	}

	// CEL in_group matches okta contractors on gpt-5.
	contractorGPT5 := EvalInput{
		Plane: PlaneModel,
		Caller: Caller{
			GroupsKnown: true,
			GroupRefs:   []GroupRef{{Source: "okta/pool-1", ID: "contractors"}},
		},
		Model: ModelFacts{ID: "gpt-5"},
	}
	if dec := EvaluateStack(ctx, []Policy{policy}, contractorGPT5); dec.Allowed || dec.RuleID != "cel-in-group-gpt5" {
		t.Fatalf("expected CEL in_group deny on gpt-5, got %+v", dec)
	}

	// GroupsKnown == false on targeted claude-opus-4-6 fails CLOSED!
	unknownGroupsOpus := EvalInput{
		Plane:  PlaneModel,
		Caller: Caller{GroupsKnown: false},
		Model:  ModelFacts{ID: "claude-opus-4-6"},
	}
	if dec := EvaluateStack(ctx, []Policy{policy}, unknownGroupsOpus); dec.Allowed || dec.Class != ClassEvalError || dec.Reason != ReasonGroupsUnknown {
		t.Fatalf("expected unknown groups targeting opus to fail closed with ReasonGroupsUnknown, got %+v", dec)
	}

	// GroupsKnown == false on CEL in_group rule targeting gpt-5 also fails CLOSED!
	unknownGroupsGPT5 := EvalInput{
		Plane:  PlaneModel,
		Caller: Caller{GroupsKnown: false},
		Model:  ModelFacts{ID: "gpt-5"},
	}
	if dec := EvaluateStack(ctx, []Policy{policy}, unknownGroupsGPT5); dec.Allowed || dec.Class != ClassEvalError {
		t.Fatalf("expected unknown groups in CEL in_group to fail closed, got %+v", dec)
	}

	// GroupsKnown == false requesting UNTARGETED gemini-2.5-flash stays ALLOWED!
	unknownGroupsFlash := EvalInput{
		Plane:  PlaneModel,
		Caller: Caller{GroupsKnown: false},
		Model:  ModelFacts{ID: "gemini-2.5-flash"},
	}
	if dec := EvaluateStack(ctx, []Policy{policy}, unknownGroupsFlash); !dec.Allowed {
		t.Fatalf("expected unrelated model not to fail closed on unknown groups, got %+v", dec)
	}
}

func TestExceptUnknownGroupsAndExpiryAndModelLabels(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Hour)
	future := now.Add(time.Hour)

	p := Policy{
		ID:     "eu-residency-and-except",
		Scope:  Scope{Kind: ScopeTenant},
		Planes: []string{PlaneModel},
		Mode:   ModeEnforce,
		Rules: []Rule{
			{
				ID:        "expired-deny-all",
				Effect:    EffectDeny,
				Subjects:  SubjectSpec{Any: true},
				Targets:   TargetSpec{Any: true},
				ExpiresAt: &past,
			},
			{
				ID:        "deny-non-eu-except-global",
				Effect:    EffectDeny,
				Subjects:  SubjectSpec{Any: true},
				Except:    &SubjectSpec{Groups: []GroupRef{{Source: "okta", ID: "global-admins"}}},
				Targets:   TargetSpec{ModelLabels: map[string][]string{"residency": {"us"}}},
				ExpiresAt: &future,
			},
		},
	}

	usInputUnknown := EvalInput{
		Plane:  PlaneModel,
		Now:    now,
		Caller: Caller{GroupsKnown: false},
		Model:  ModelFacts{ID: "gpt-4o", Labels: map[string]string{"residency": "us"}},
	}
	if dec := EvaluateStack(ctx, []Policy{p}, usInputUnknown); dec.Allowed || dec.Reason != ReasonGroupsUnknown {
		t.Fatalf("expected unknown groups claiming except exemption to fail closed, got %+v", dec)
	}

	usAdmin := usInputUnknown
	usAdmin.Caller = Caller{GroupsKnown: true, GroupRefs: []GroupRef{{Source: "okta", ID: "global-admins"}}}
	if dec := EvaluateStack(ctx, []Policy{p}, usAdmin); !dec.Allowed {
		t.Fatalf("expected global-admin except match to pass and expired rule to be skipped, got %+v", dec)
	}

	usEng := usInputUnknown
	usEng.Caller = Caller{GroupsKnown: true, GroupRefs: []GroupRef{{Source: "okta", ID: "eng"}}}
	if dec := EvaluateStack(ctx, []Policy{p}, usEng); dec.Allowed || dec.RuleID != "deny-non-eu-except-global" {
		t.Fatalf("expected non-exempt eng to be denied US-residency model, got %+v", dec)
	}
}

func TestHelpersAndLinearGlob(t *testing.T) {
	if !GlobMatch("claude-opus-*", "claude-opus-4-6") {
		t.Fatalf("expected wildcard match")
	}
	if GlobMatch("claude-opus-?", "claude-opus-4-6") {
		t.Fatalf("expected single char ? not to match multi-char")
	}
	// Pathological backtracking check must finish quickly.
	pat := strings.Repeat("a*", 40) + "b"
	val := strings.Repeat("a", 4000) + "c"
	start := time.Now()
	if GlobMatch(pat, val) {
		t.Fatalf("unexpected match")
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("GlobMatch took too long (%v) on adversarial input", elapsed)
	}

	for _, tc := range []struct {
		p, pref string
		want    bool
	}{
		{"/workspace/app/main.go", "/workspace/app", true},
		{"/workspace/app", "/workspace/app", true},
		{"/workspace/app2/main.go", "/workspace/app", false},
		{"/workspace/app/../secret", "/workspace/app", false},
		{"/tmp/../etc/shadow", "/etc", true},
	} {
		got, err := PathUnder(tc.p, tc.pref)
		if err != nil || got != tc.want {
			t.Fatalf("PathUnder(%q, %q) = (%v, %v), want %v", tc.p, tc.pref, got, err, tc.want)
		}
	}
	for _, bad := range []struct{ p, pref string }{
		{"/workspace/app/\x00foo", "/workspace/app"},
		{"a/b", "/srv"},
	} {
		if _, err := PathUnder(bad.p, bad.pref); err == nil {
			t.Fatalf("PathUnder(%q, %q) expected fail-closed error", bad.p, bad.pref)
		}
	}
	for _, badURL := range []string{"not a url", "https://user:pass@example.com"} {
		if _, err := URLHost(badURL); err == nil {
			t.Fatalf("URLHost(%q) expected fail-closed error", badURL)
		}
	}
	if got, err := URLHost("https://Example.com./a"); err != nil || got != "example.com" {
		t.Fatalf("URLHost trailing dot = (%q, %v), want example.com", got, err)
	}

	if TierAtLeast("quarantined", "quarantined") {
		t.Fatalf("quarantined must never pass TierAtLeast")
	}
	if !TierAtLeast("verified", "trusted") || TierAtLeast("emerging", "trusted") {
		t.Fatalf("unexpected TierAtLeast ordering")
	}
}

func TestVisibleAndProjectForGroupAndRace(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	policies := []Policy{
		{
			ID:     "deny-opus-interns",
			Scope:  Scope{Kind: ScopeAccessPoint, ID: "eng-ap"},
			Planes: []string{PlaneModel, PlaneTool},
			Mode:   ModeEnforce,
			Rules: []Rule{
				{
					ID:       "no-opus",
					Planes:   []string{PlaneModel},
					Effect:   EffectDeny,
					Subjects: SubjectSpec{Groups: []GroupRef{{Source: "google", ID: "interns"}}},
					Targets:  TargetSpec{Models: []string{"claude-opus-*"}},
				},
				{
					ID:       "deny-rm-args",
					Planes:   []string{PlaneTool},
					Effect:   EffectDeny,
					Subjects: SubjectSpec{Any: true},
					Targets:  TargetSpec{Tools: []string{"shell"}},
					When:     `args.command == "rm"`,
				},
			},
		},
	}

	internCaller := Caller{
		GroupsKnown: true,
		GroupRefs:   []GroupRef{{Source: "google", ID: "interns"}},
	}
	if Visible(ctx, policies, EvalInput{
		Plane:       PlaneModel,
		AccessPoint: AccessPoint{ID: "eng-ap"},
		Caller:      internCaller,
		Model:       ModelFacts{ID: "claude-opus-4-6"},
	}) {
		t.Fatalf("expected denied model to be hidden by Visible")
	}
	if !Visible(ctx, policies, EvalInput{
		Plane:       PlaneModel,
		AccessPoint: AccessPoint{ID: "eng-ap"},
		Caller:      internCaller,
		Model:       ModelFacts{ID: "gemini-2.5-flash"},
	}) {
		t.Fatalf("expected permitted model to remain visible")
	}
	// Tool discovery with empty args should keep conditional-args tool visible, while denying at call time with args.command=="rm".
	if !Visible(ctx, policies, EvalInput{
		Plane:       PlaneTool,
		AccessPoint: AccessPoint{ID: "eng-ap"},
		Caller:      internCaller,
		Tool:        ToolFacts{ConnectionID: "local", Name: "shell"},
	}) {
		t.Fatalf("expected args-gated tool to remain discoverable when args are empty")
	}
	dec := EvaluateStack(ctx, policies, EvalInput{
		Plane:       PlaneTool,
		AccessPoint: AccessPoint{ID: "eng-ap"},
		Caller:      internCaller,
		Tool:        ToolFacts{ConnectionID: "local", Name: "shell"},
		Args:        json.RawMessage(`{"command":"rm"}`),
	})
	if dec.Allowed || dec.RuleID != "deny-rm-args" {
		t.Fatalf("expected args.command=='rm' to deny at runtime, got %+v", dec)
	}

	proj, err := ProjectForGroup(
		ctx,
		policies,
		AccessPoint{ID: "eng-ap"},
		GroupRef{Source: "google", ID: "interns"},
		[]ModelFacts{
			{ID: "claude-opus-4-6", SurfaceID: "anthropic"},
			{ID: "gemini-2.5-flash", SurfaceID: "vertex"},
		},
		now,
	)
	if err != nil {
		t.Fatalf("ProjectForGroup failed: %v", err)
	}
	if len(proj.Allowed) != 1 || proj.Allowed[0].Model.ID != "gemini-2.5-flash" {
		t.Fatalf("unexpected projected allowed: %+v", proj.Allowed)
	}
	if len(proj.Denied) != 1 || proj.Denied[0].Model.ID != "claude-opus-4-6" {
		t.Fatalf("unexpected projected denied: %+v", proj.Denied)
	}

	// Concurrent CompileCached + EvaluateStack race test.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				res := EvaluateStack(ctx, policies, EvalInput{
					Plane:       PlaneModel,
					Now:         now,
					AccessPoint: AccessPoint{ID: "eng-ap"},
					Caller:      internCaller,
					Model:       ModelFacts{ID: "claude-opus-4-6"},
				})
				if res.Allowed {
					t.Errorf("concurrent eval unexpectedly allowed")
				}
			}
		}()
	}
	wg.Wait()
}

func TestAllowlistServiceAccountAndDiscoveryUndecidable(t *testing.T) {
	ctx := context.Background()

	allowlist := Policy{
		ID:            "strict-allowlist",
		Scope:         Scope{Kind: ScopeAccessPoint, ID: "eng-ap"},
		Planes:        []string{PlaneModel, PlaneTool},
		Mode:          ModeEnforce,
		DefaultEffect: EffectDeny,
		Rules: []Rule{
			{
				ID:       "allow-eng-group",
				Planes:   []string{PlaneModel},
				Effect:   EffectAllow,
				Subjects: SubjectSpec{Groups: []GroupRef{{Source: "google", ID: "eng"}}},
				Targets:  TargetSpec{Models: []string{"gemini-2.5-pro"}},
			},
			{
				ID:       "allow-batch-svc",
				Planes:   []string{PlaneModel},
				Effect:   EffectAllow,
				Subjects: SubjectSpec{Principals: []string{"svc:batch-eval"}},
				Targets:  TargetSpec{Models: []string{"gemini-2.5-pro"}},
			},
			{
				ID:       "allow-gen-only",
				Planes:   []string{PlaneModel},
				Effect:   EffectAllow,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Models: []string{"gpt-4o"}, Operations: []string{"openai.v1.chat-completions"}},
			},
			{
				ID:       "allow-safe-read",
				Planes:   []string{PlaneTool},
				Effect:   EffectAllow,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Tools: []string{"fs_read"}},
				When:     `path_under(args.path, "/workspace")`,
			},
		},
	}

	// Service account without groups must still match allow-batch-svc.
	svcCall := EvalInput{
		Plane:       PlaneModel,
		AccessPoint: AccessPoint{ID: "eng-ap"},
		Caller:      Caller{Principal: "svc:batch-eval", GroupsKnown: false},
		Model:       ModelFacts{ID: "gemini-2.5-pro"},
	}
	if dec := EvaluateStack(ctx, []Policy{allowlist}, svcCall); !dec.Allowed || dec.RuleID != "allow-batch-svc" {
		t.Fatalf("expected service account principal allow rule to pass with GroupsKnown=false, got %+v", dec)
	}

	// Unrelated human/caller without GroupsKnown fails closed on ReasonGroupsUnknown.
	otherUnknown := svcCall
	otherUnknown.Caller = Caller{Principal: "user:other", GroupsKnown: false}
	if dec := EvaluateStack(ctx, []Policy{allowlist}, otherUnknown); dec.Allowed || dec.Class != ClassEvalError || dec.Reason != ReasonGroupsUnknown {
		t.Fatalf("expected unmatched caller with unknown groups to fail closed with ReasonGroupsUnknown, got %+v", dec)
	}

	// Discovery stays visible for operation-scoped allow and args-scoped allow rules.
	if !Visible(ctx, []Policy{allowlist}, EvalInput{
		Plane:       PlaneModel,
		AccessPoint: AccessPoint{ID: "eng-ap"},
		Caller:      Caller{Principal: "user:alice", GroupsKnown: true},
		Model:       ModelFacts{ID: "gpt-4o"},
	}) {
		t.Fatalf("expected operation-scoped allow model to stay visible during model discovery")
	}
	if !Visible(ctx, []Policy{allowlist}, EvalInput{
		Plane:       PlaneTool,
		AccessPoint: AccessPoint{ID: "eng-ap"},
		Caller:      Caller{Principal: "user:alice", GroupsKnown: true},
		Tool:        ToolFacts{ConnectionID: "local", Name: "fs_read"},
	}) {
		t.Fatalf("expected args-scoped allow tool to stay visible during tool discovery")
	}

	// Runtime still denies blocked operations and disallowed args.
	if dec := EvaluateStack(ctx, []Policy{allowlist}, EvalInput{
		Plane:       PlaneModel,
		AccessPoint: AccessPoint{ID: "eng-ap"},
		Caller:      Caller{Principal: "user:alice", GroupsKnown: true},
		Model:       ModelFacts{ID: "gpt-4o", Operation: "openai.v1.responses"},
	}); dec.Allowed {
		t.Fatalf("expected disallowed operation on allowlisted model to be denied at runtime, got %+v", dec)
	}
	if dec := EvaluateStack(ctx, []Policy{allowlist}, EvalInput{
		Plane:       PlaneTool,
		AccessPoint: AccessPoint{ID: "eng-ap"},
		Caller:      Caller{Principal: "user:alice", GroupsKnown: true},
		Tool:        ToolFacts{ConnectionID: "local", Name: "fs_read"},
		Args:        json.RawMessage(`{"path":"/etc/passwd"}`),
	}); dec.Allowed {
		t.Fatalf("expected disallowed path arg on allowlisted tool to be denied at runtime, got %+v", dec)
	}
}

func TestToolAnnotationsTriStateFailClosed(t *testing.T) {
	ctx := context.Background()
	boolPtr := func(v bool) *bool { return &v }
	compileSingle := func(effect, expr string) Policy {
		t.Helper()
		p := Policy{
			ID:            "ann-test",
			Scope:         Scope{Kind: ScopeTenant},
			Planes:        []string{PlaneTool},
			Mode:          ModeEnforce,
			DefaultEffect: EffectDeny,
			Rules: []Rule{{
				ID:       "r1",
				Planes:   []string{PlaneTool},
				Effect:   effect,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
				When:     expr,
			}},
		}
		if _, err := CompilePolicy(p); err != nil {
			t.Fatalf("CompilePolicy(%q): %v", expr, err)
		}
		return p
	}

	// Allow rules inspecting annotations must NEVER match unannotated tools.
	nonDestructiveAllow := compileSingle(EffectAllow, `!tool.annotations.destructive_hint`)
	explicitFalseAllow := compileSingle(EffectAllow, `tool.annotations.destructive_hint == false`)
	readOnlyAllow := compileSingle(EffectAllow, `tool.annotations.read_only_hint == true`)
	hasReadOnlyAllow := compileSingle(EffectAllow, `has(tool.annotations.read_only_hint) && tool.annotations.read_only_hint`)

	unannotated := EvalInput{
		Plane:  PlaneTool,
		Caller: Caller{Principal: "user:alice", GroupsKnown: true},
		Tool:   ToolFacts{ConnectionID: "conn", Name: "unknown_tool"},
	}
	for name, pol := range map[string]Policy{
		"negated destructive":   nonDestructiveAllow,
		"destructive == false":  explicitFalseAllow,
		"read_only direct":      readOnlyAllow,
		"has(read_only) && val": hasReadOnlyAllow,
	} {
		if dec := EvaluateStack(ctx, []Policy{pol}, unannotated); dec.Allowed {
			t.Fatalf("%s unexpectedly allowed unannotated tool: %+v", name, dec)
		}
		if Visible(ctx, []Policy{pol}, unannotated) {
			t.Fatalf("%s unexpectedly showed unannotated tool in Visible", name)
		}
	}

	// Explicitly annotated safe tools DO pass intended rules, while explicitly true destructive fails.
	explicitNonDestructive := unannotated
	explicitNonDestructive.Tool.Annotations = Annotations{DestructiveHint: boolPtr(false), ReadOnlyHint: boolPtr(true)}
	for name, pol := range map[string]Policy{
		"negated destructive":   nonDestructiveAllow,
		"destructive == false":  explicitFalseAllow,
		"read_only direct":      readOnlyAllow,
		"has(read_only) && val": hasReadOnlyAllow,
	} {
		if dec := EvaluateStack(ctx, []Policy{pol}, explicitNonDestructive); !dec.Allowed {
			t.Fatalf("%s rejected explicitly safe tool: %+v", name, dec)
		}
	}

	explicitDestructive := unannotated
	explicitDestructive.Tool.Annotations = Annotations{DestructiveHint: boolPtr(true), ReadOnlyHint: boolPtr(false)}
	if dec := EvaluateStack(ctx, []Policy{nonDestructiveAllow}, explicitDestructive); dec.Allowed {
		t.Fatalf("explicitly destructive tool allowed: %+v", dec)
	}

	// has(tool.annotations.destructive_hint) && tool.annotations.destructive_hint permits unannotated tools when paired with default allow/explicit allow.
	blockKnownDestructive := Policy{
		ID:            "block-known-destructive",
		Scope:         Scope{Kind: ScopeTenant},
		Planes:        []string{PlaneTool},
		Mode:          ModeEnforce,
		DefaultEffect: EffectAllow,
		Rules: []Rule{{
			ID:       "deny-destructive",
			Planes:   []string{PlaneTool},
			Effect:   EffectDeny,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Any: true},
			When:     `has(tool.annotations.destructive_hint) && tool.annotations.destructive_hint`,
		}},
	}
	if dec := EvaluateStack(ctx, []Policy{blockKnownDestructive}, unannotated); !dec.Allowed {
		t.Fatalf("has() guarded deny rule blocked unannotated tool: %+v", dec)
	}
	if dec := EvaluateStack(ctx, []Policy{blockKnownDestructive}, explicitDestructive); dec.Allowed {
		t.Fatalf("has() guarded deny rule failed to block explicitly destructive tool: %+v", dec)
	}
}

func TestApprovalSpecValidationAndNormalization(t *testing.T) {
	basePolicy := func(r Rule) Policy {
		return Policy{
			ID:     "approval-val",
			Scope:  Scope{Kind: ScopeTenant},
			Planes: []string{PlaneTool},
			Mode:   ModeEnforce,
			Rules:  []Rule{r},
		}
	}

	// Valid require_approval with nil Approval normalizes to TTL=300, MaxUses=1 without mutating input.
	nilAppPol := basePolicy(Rule{
		ID:       "req-nil",
		Effect:   EffectRequireApproval,
		Subjects: SubjectSpec{Any: true},
		Targets:  TargetSpec{Tools: []string{"deploy_*"}},
	})
	normPol, err := nilAppPol.Normalize()
	if err != nil {
		t.Fatalf("Normalize nil approval failed: %v", err)
	}
	if nilAppPol.Rules[0].Approval != nil {
		t.Fatalf("Normalize mutated caller rule Approval")
	}
	if normPol.Rules[0].Approval == nil || normPol.Rules[0].Approval.TTLSeconds != 300 || normPol.Rules[0].Approval.MaxUses != 1 {
		t.Fatalf("unexpected normalized approval defaults: %+v", normPol.Rules[0].Approval)
	}

	// Partial ApprovalSpec preserves custom fields and defaults zeros.
	partialPol := basePolicy(Rule{
		ID:       "req-partial",
		Effect:   EffectRequireApproval,
		Subjects: SubjectSpec{Any: true},
		Targets:  TargetSpec{Tools: []string{"deploy_*"}},
		Approval: &ApprovalSpec{
			ApproverRoles:        []string{"admin", "deployer"},
			ApproverGroups:       []GroupRef{{Source: "okta", ID: "sec-ops"}},
			RequireJustification: true,
		},
	})
	cpPartial, err := CompilePolicy(partialPol)
	if err != nil {
		t.Fatalf("CompilePolicy partial approval failed: %v", err)
	}
	gotApp := cpPartial.Policy.Rules[0].Approval
	if gotApp == nil || gotApp.TTLSeconds != 300 || gotApp.MaxUses != 1 || !gotApp.RequireJustification || len(gotApp.ApproverRoles) != 2 || len(gotApp.ApproverGroups) != 1 {
		t.Fatalf("unexpected compiled normalized approval: %+v", gotApp)
	}

	// Boundary values accepted: TTL 30 and 86400, MaxUses 1 and 10.
	for _, tc := range []struct {
		name string
		spec *ApprovalSpec
	}{
		{"min_bounds", &ApprovalSpec{TTLSeconds: 30, MaxUses: 1}},
		{"max_bounds", &ApprovalSpec{TTLSeconds: 86400, MaxUses: 10, ApproverRoles: []string{"deployer"}}},
	} {
		p := basePolicy(Rule{
			ID:       "req-ok",
			Effect:   EffectRequireApproval,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Any: true},
			Approval: tc.spec,
		})
		if err := p.Validate(); err != nil {
			t.Fatalf("%s: expected valid ApprovalSpec, got %v", tc.name, err)
		}
	}

	// Invalid cases rejected.
	tooManyGroups := make([]GroupRef, MaxSelectorItems+1)
	for i := range tooManyGroups {
		tooManyGroups[i] = GroupRef{ID: "g"}
	}
	invalidCases := []struct {
		name string
		pol  Policy
	}{
		{
			name: "approval_on_deny_rule",
			pol: basePolicy(Rule{
				ID:       "bad-deny",
				Effect:   EffectDeny,
				Approval: &ApprovalSpec{TTLSeconds: 60},
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
			}),
		},
		{
			name: "approval_on_allow_rule",
			pol: Policy{
				ID:            "bad-allow",
				Scope:         Scope{Kind: ScopeTenant},
				Planes:        []string{PlaneTool},
				Mode:          ModeEnforce,
				DefaultEffect: EffectDeny,
				Rules: []Rule{{
					ID:       "bad-allow",
					Effect:   EffectAllow,
					Approval: &ApprovalSpec{TTLSeconds: 60},
					Subjects: SubjectSpec{Any: true},
					Targets:  TargetSpec{Any: true},
				}},
			},
		},
		{
			name: "ttl_negative",
			pol: basePolicy(Rule{
				ID:       "bad-ttl-neg",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
				Approval: &ApprovalSpec{TTLSeconds: -1},
			}),
		},
		{
			name: "ttl_too_small",
			pol: basePolicy(Rule{
				ID:       "bad-ttl-29",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
				Approval: &ApprovalSpec{TTLSeconds: 29},
			}),
		},
		{
			name: "ttl_too_large",
			pol: basePolicy(Rule{
				ID:       "bad-ttl-86401",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
				Approval: &ApprovalSpec{TTLSeconds: 86401},
			}),
		},
		{
			name: "max_uses_negative",
			pol: basePolicy(Rule{
				ID:       "bad-uses-neg",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
				Approval: &ApprovalSpec{MaxUses: -1},
			}),
		},
		{
			name: "max_uses_over_10",
			pol: basePolicy(Rule{
				ID:       "bad-uses-11",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
				Approval: &ApprovalSpec{MaxUses: 11},
			}),
		},
		{
			name: "invalid_approver_role",
			pol: basePolicy(Rule{
				ID:       "bad-role",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
				Approval: &ApprovalSpec{ApproverRoles: []string{"viewer"}},
			}),
		},
		{
			name: "empty_approver_role",
			pol: basePolicy(Rule{
				ID:       "bad-empty-role",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
				Approval: &ApprovalSpec{ApproverRoles: []string{""}},
			}),
		},
		{
			name: "too_many_approver_groups",
			pol: basePolicy(Rule{
				ID:       "bad-groups-count",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
				Approval: &ApprovalSpec{ApproverGroups: tooManyGroups},
			}),
		},
		{
			name: "empty_approver_group_id",
			pol: basePolicy(Rule{
				ID:       "bad-group-id",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
				Approval: &ApprovalSpec{ApproverGroups: []GroupRef{{Source: "okta", ID: ""}}},
			}),
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.pol.Validate(); !errors.Is(err, ErrInvalidPolicy) {
				t.Fatalf("%s: expected ErrInvalidPolicy, got %v", tc.name, err)
			}
		})
	}
}

func TestRequireApprovalPrecedenceSingleAndStack(t *testing.T) {
	ctx := context.Background()

	// Single policy: require_approval narrows allow, and deny beats require_approval regardless of rule order.
	singleAllowlist := Policy{
		ID:            "single-allowlist",
		Scope:         Scope{Kind: ScopeTenant},
		Planes:        []string{PlaneTool},
		Mode:          ModeEnforce,
		DefaultEffect: EffectDeny,
		Rules: []Rule{
			{
				ID:       "allow-all-tools",
				Effect:   EffectAllow,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Tools: []string{"*"}},
			},
			{
				ID:       "approve-deploy",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Tools: []string{"deploy_*"}},
				Approval: &ApprovalSpec{TTLSeconds: 600, MaxUses: 2, ApproverRoles: []string{"admin"}, RequireJustification: true},
				Message:  "production deployment requires approval",
			},
			{
				ID:       "deny-prod-drop",
				Effect:   EffectDeny,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Tools: []string{"deploy_drop_*"}},
				Message:  "dropping prod resources is forbidden",
			},
		},
	}
	cpSingle, err := CompilePolicy(singleAllowlist)
	if err != nil {
		t.Fatalf("CompilePolicy failed: %v", err)
	}

	alice := Caller{Principal: "user:alice", GroupsKnown: true, GroupRefs: []GroupRef{{Source: "okta", ID: "eng"}}}

	// Read tool matches allow only -> allowed.
	dec := cpSingle.Evaluate(ctx, EvalInput{Plane: PlaneTool, Caller: alice, Tool: ToolFacts{ConnectionID: "infra", Name: "read_status"}})
	if !dec.Allowed || dec.Decision != DecisionAllow || dec.RequiresApproval || dec.Approval != nil {
		t.Fatalf("expected read_status allowed without approval, got %+v", dec)
	}

	// deploy_service matches both allow and require_approval -> narrowed to require_approval with Allowed=false.
	dec = cpSingle.Evaluate(ctx, EvalInput{Plane: PlaneTool, Caller: alice, Tool: ToolFacts{ConnectionID: "infra", Name: "deploy_service"}})
	if dec.Allowed || dec.Decision != DecisionRequireApproval || !dec.RequiresApproval ||
		dec.Class != ClassRequireApproval || dec.Reason != ReasonApprovalRequired ||
		dec.RuleID != "approve-deploy" || dec.PolicyID != "single-allowlist" ||
		dec.Approval == nil || dec.Approval.TTLSeconds != 600 || dec.Approval.MaxUses != 2 || !dec.Approval.RequireJustification {
		t.Fatalf("expected require_approval narrowing allow fail-closed, got %+v", dec)
	}

	// deploy_drop_db matches allow, require_approval, AND deny -> deny ALWAYS wins.
	dec = cpSingle.Evaluate(ctx, EvalInput{Plane: PlaneTool, Caller: alice, Tool: ToolFacts{ConnectionID: "infra", Name: "deploy_drop_db"}})
	if dec.Allowed || dec.Decision != DecisionDeny || dec.RequiresApproval || dec.Approval != nil || dec.Class != ClassExplicitDeny || dec.RuleID != "deny-prod-drop" {
		t.Fatalf("expected explicit deny to beat require_approval and allow, got %+v", dec)
	}

	// Stack precedence across scopes:
	// 1. Parent tenant deny beats child AP require_approval.
	tenantDeny := Policy{
		ID:     "tenant-deny-interns",
		Scope:  Scope{Kind: ScopeTenant},
		Planes: []string{PlaneTool},
		Mode:   ModeEnforce,
		Rules: []Rule{{
			ID:       "deny-intern-deploy",
			Effect:   EffectDeny,
			Subjects: SubjectSpec{Groups: []GroupRef{{Source: "okta", ID: "interns"}}},
			Targets:  TargetSpec{Tools: []string{"deploy_*"}},
		}},
	}
	apRequireApproval := Policy{
		ID:     "ap-require-approval",
		Scope:  Scope{Kind: ScopeAccessPoint, ID: "prod-ap"},
		Planes: []string{PlaneTool},
		Mode:   ModeEnforce,
		Rules: []Rule{{
			ID:       "ap-approve-deploy",
			Effect:   EffectRequireApproval,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Tools: []string{"deploy_*"}},
			Message:  "ap approval needed",
		}},
	}
	connAllow := Policy{
		ID:            "conn-allowlist",
		Scope:         Scope{Kind: ScopeToolConnection, ID: "infra"},
		Planes:        []string{PlaneTool},
		Mode:          ModeEnforce,
		DefaultEffect: EffectDeny,
		Rules: []Rule{{
			ID:       "allow-infra",
			Effect:   EffectAllow,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Tools: []string{"deploy_*"}},
		}},
	}
	auditApproval := Policy{
		ID:     "audit-approval",
		Scope:  Scope{Kind: ScopeTenant},
		Planes: []string{PlaneTool},
		Mode:   ModeAudit,
		Rules: []Rule{{
			ID:       "audit-read-approval",
			Effect:   EffectRequireApproval,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Tools: []string{"read_*"}},
		}},
	}

	intern := Caller{Principal: "user:intern", GroupsKnown: true, GroupRefs: []GroupRef{{Source: "okta", ID: "interns"}}}
	stack := []Policy{connAllow, apRequireApproval, tenantDeny}

	// Intern gets denied by tenant even though AP says require_approval and connection says allow.
	sdec := EvaluateStack(ctx, stack, EvalInput{
		Plane:       PlaneTool,
		AccessPoint: AccessPoint{ID: "prod-ap"},
		Caller:      intern,
		Tool:        ToolFacts{ConnectionID: "infra", Name: "deploy_app"},
	})
	if sdec.Allowed || sdec.Decision != DecisionDeny || sdec.RequiresApproval || sdec.PolicyID != "tenant-deny-interns" {
		t.Fatalf("expected parent tenant deny to beat child require_approval, got %+v", sdec)
	}

	// Senior engineer is not denied by tenant; AP require_approval narrows connection allow!
	sdec = EvaluateStack(ctx, stack, EvalInput{
		Plane:       PlaneTool,
		AccessPoint: AccessPoint{ID: "prod-ap"},
		Caller:      alice,
		Tool:        ToolFacts{ConnectionID: "infra", Name: "deploy_app"},
	})
	if sdec.Allowed || sdec.Decision != DecisionRequireApproval || !sdec.RequiresApproval ||
		sdec.Class != ClassRequireApproval || sdec.Reason != ReasonApprovalRequired ||
		sdec.PolicyID != "ap-require-approval" || sdec.RuleID != "ap-approve-deploy" ||
		sdec.Approval == nil || sdec.Approval.TTLSeconds != 300 || sdec.Approval.MaxUses != 1 {
		t.Fatalf("expected AP require_approval to narrow connection allow with normalized defaults, got %+v", sdec)
	}

	// Parent tenant require_approval + child connection deny -> child deny ALWAYS wins!
	tenantRequireApproval := Policy{
		ID:     "tenant-approve",
		Scope:  Scope{Kind: ScopeTenant},
		Planes: []string{PlaneTool},
		Mode:   ModeEnforce,
		Rules: []Rule{{
			ID:       "tenant-approve-deploy",
			Effect:   EffectRequireApproval,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Tools: []string{"deploy_*"}},
		}},
	}
	connDeny := Policy{
		ID:     "conn-deny",
		Scope:  Scope{Kind: ScopeToolConnection, ID: "infra"},
		Planes: []string{PlaneTool},
		Mode:   ModeEnforce,
		Rules: []Rule{{
			ID:       "conn-deny-deploy",
			Effect:   EffectDeny,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Tools: []string{"deploy_*"}},
		}},
	}
	sdec = EvaluateStack(ctx, []Policy{tenantRequireApproval, connDeny}, EvalInput{
		Plane:  PlaneTool,
		Caller: alice,
		Tool:   ToolFacts{ConnectionID: "infra", Name: "deploy_app"},
	})
	if sdec.Allowed || sdec.Decision != DecisionDeny || sdec.RequiresApproval || sdec.PolicyID != "conn-deny" {
		t.Fatalf("expected child deny to beat parent require_approval, got %+v", sdec)
	}

	// Parent tenant require_approval narrows child AP allow!
	apAllow := Policy{
		ID:            "ap-allow",
		Scope:         Scope{Kind: ScopeAccessPoint, ID: "prod-ap"},
		Planes:        []string{PlaneTool},
		Mode:          ModeEnforce,
		DefaultEffect: EffectDeny,
		Rules: []Rule{{
			ID:       "allow-deploy",
			Effect:   EffectAllow,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Tools: []string{"deploy_*"}},
		}},
	}
	sdec = EvaluateStack(ctx, []Policy{apAllow, tenantRequireApproval}, EvalInput{
		Plane:       PlaneTool,
		AccessPoint: AccessPoint{ID: "prod-ap"},
		Caller:      alice,
		Tool:        ToolFacts{ConnectionID: "infra", Name: "deploy_app"},
	})
	if sdec.Allowed || sdec.Decision != DecisionRequireApproval || !sdec.RequiresApproval || sdec.PolicyID != "tenant-approve" {
		t.Fatalf("expected parent require_approval to narrow child allow, got %+v", sdec)
	}

	// Unknown groups on require_approval rule fails closed with ReasonGroupsUnknown.
	groupApproval := Policy{
		ID:     "group-approval",
		Scope:  Scope{Kind: ScopeTenant},
		Planes: []string{PlaneTool},
		Mode:   ModeEnforce,
		Rules: []Rule{{
			ID:       "approve-contractors",
			Effect:   EffectRequireApproval,
			Subjects: SubjectSpec{Groups: []GroupRef{{Source: "okta", ID: "contractors"}}},
			Targets:  TargetSpec{Tools: []string{"deploy_*"}},
		}},
	}
	sdec = EvaluateStack(ctx, []Policy{groupApproval}, EvalInput{
		Plane:  PlaneTool,
		Caller: Caller{Principal: "user:bob", GroupsKnown: false},
		Tool:   ToolFacts{ConnectionID: "infra", Name: "deploy_app"},
	})
	if sdec.Allowed || sdec.Decision != DecisionDeny || sdec.Class != ClassEvalError || sdec.Reason != ReasonGroupsUnknown {
		t.Fatalf("expected unknown groups on require_approval to fail closed, got %+v", sdec)
	}

	// Audit-mode require_approval records into AuditHits without blocking allow.
	sdec = EvaluateStack(ctx, []Policy{auditApproval}, EvalInput{
		Plane:  PlaneTool,
		Caller: alice,
		Tool:   ToolFacts{ConnectionID: "infra", Name: "read_metrics"},
	})
	if !sdec.Allowed || sdec.Decision != DecisionAllow || len(sdec.AuditHits) != 1 || sdec.AuditHits[0].Decision != DecisionRequireApproval {
		t.Fatalf("expected audit-mode require_approval in AuditHits with Allowed=true, got %+v", sdec)
	}

	// Args-gated require_approval stays visible during discovery and triggers at call time.
	argsApproval := Policy{
		ID:     "args-approval",
		Scope:  Scope{Kind: ScopeTenant},
		Planes: []string{PlaneTool},
		Mode:   ModeEnforce,
		Rules: []Rule{{
			ID:       "approve-force",
			Effect:   EffectRequireApproval,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Tools: []string{"shell"}},
			When:     `has(args.force) && args.force == true`,
		}},
	}
	if !Visible(ctx, []Policy{argsApproval}, EvalInput{
		Plane:  PlaneTool,
		Caller: alice,
		Tool:   ToolFacts{ConnectionID: "local", Name: "shell"},
	}) {
		t.Fatalf("expected args-gated require_approval tool to stay discoverable when args are empty")
	}
	sdec = EvaluateStack(ctx, []Policy{argsApproval}, EvalInput{
		Plane:  PlaneTool,
		Caller: alice,
		Tool:   ToolFacts{ConnectionID: "local", Name: "shell"},
		Args:   json.RawMessage(`{"force":true}`),
	})
	if sdec.Allowed || sdec.Decision != DecisionRequireApproval || !sdec.RequiresApproval {
		t.Fatalf("expected args.force==true to require approval, got %+v", sdec)
	}
}

func TestPlaneMemoryCELFieldsAndEvaluation(t *testing.T) {
	ctx := context.Background()
	if !ValidPlane(PlaneMemory) {
		t.Fatalf("expected PlaneMemory %q to be valid", PlaneMemory)
	}

	// Unknown memory.* CEL field must fail compilation with ErrInvalidExpression.
	badMemPol := Policy{
		ID:     "bad-mem-field",
		Scope:  Scope{Kind: ScopeTenant},
		Planes: []string{PlaneMemory},
		Mode:   ModeEnforce,
		Rules: []Rule{{
			ID:       "bad-field",
			Effect:   EffectDeny,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Any: true},
			When:     `memory.nonexistent == "x"`,
		}},
	}
	if _, err := CompilePolicy(badMemPol); !errors.Is(err, ErrInvalidExpression) {
		t.Fatalf("expected ErrInvalidExpression for unknown memory field, got %v", err)
	}

	memPol := Policy{
		ID:     "memory-governance",
		Scope:  Scope{Kind: ScopeTenant},
		Planes: []string{PlaneMemory},
		Mode:   ModeEnforce,
		Rules: []Rule{
			{
				ID:       "deny-delete-prod-secrets",
				Effect:   EffectDeny,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
				When:     `memory.namespace == "prod" && memory.operation == "delete" && glob_match(memory.key, "secrets/*")`,
				Message:  "cannot delete prod secrets memory",
			},
			{
				ID:       "approve-tenant-pii-write",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Any: true},
				When:     `memory.visibility == "tenant" && memory.operation == "write" && any_in(memory.tags, ["pii", "regulated"])`,
				Approval: &ApprovalSpec{TTLSeconds: 120, MaxUses: 1, ApproverRoles: []string{"admin"}},
				Message:  "writing regulated tenant memory requires admin approval",
			},
		},
	}
	if _, err := CompilePolicy(memPol); err != nil {
		t.Fatalf("CompilePolicy memory policy failed: %v", err)
	}

	alice := Caller{Principal: "user:alice", GroupsKnown: true}

	// Reading regulated prod memory is allowed.
	dec := EvaluateStack(ctx, []Policy{memPol}, EvalInput{
		Plane:  PlaneMemory,
		Caller: alice,
		Memory: MemoryFacts{
			Namespace:  "prod",
			Key:        "customer/profile",
			Operation:  "read",
			Visibility: "tenant",
			Tags:       []string{"pii"},
		},
	})
	if !dec.Allowed || dec.Decision != DecisionAllow {
		t.Fatalf("expected read on regulated memory to be allowed, got %+v", dec)
	}

	// Writing tenant-visible PII memory requires approval.
	dec = EvaluateStack(ctx, []Policy{memPol}, EvalInput{
		Plane:  PlaneMemory,
		Caller: alice,
		Memory: MemoryFacts{
			Namespace:  "prod",
			Key:        "customer/profile",
			Operation:  "write",
			Visibility: "tenant",
			Tags:       []string{"pii"},
		},
	})
	if dec.Allowed || dec.Decision != DecisionRequireApproval || !dec.RequiresApproval ||
		dec.RuleID != "approve-tenant-pii-write" || dec.Approval == nil || dec.Approval.TTLSeconds != 120 {
		t.Fatalf("expected tenant PII write to require approval, got %+v", dec)
	}

	// Deleting prod secrets key is denied even if tags would match approval rule.
	dec = EvaluateStack(ctx, []Policy{memPol}, EvalInput{
		Plane:  PlaneMemory,
		Caller: alice,
		Memory: MemoryFacts{
			Namespace:  "prod",
			Key:        "secrets/api-token",
			Operation:  "delete",
			Visibility: "tenant",
			Tags:       []string{"regulated"},
		},
	})
	if dec.Allowed || dec.Decision != DecisionDeny || dec.RuleID != "deny-delete-prod-secrets" {
		t.Fatalf("expected prod secrets delete to be denied, got %+v", dec)
	}
}

func TestRequireApprovalMonotonicNarrowing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Multiple require_approval rules inside one policy must narrow monotonically.
	multiRulePol := Policy{
		ID:     "multi-rule-narrow",
		Scope:  Scope{Kind: ScopeTenant},
		Planes: []string{PlaneTool},
		Mode:   ModeEnforce,
		Rules: []Rule{
			{
				ID:       "broad-rule",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Connections: []string{"prod-db"}},
				Approval: &ApprovalSpec{
					TTLSeconds:    600,
					MaxUses:       5,
					ApproverRoles: []string{"admin", "deployer"},
				},
			},
			{
				ID:       "strict-rule",
				Effect:   EffectRequireApproval,
				Subjects: SubjectSpec{Any: true},
				Targets:  TargetSpec{Connections: []string{"prod-db"}},
				Approval: &ApprovalSpec{
					TTLSeconds:           60,
					MaxUses:              2,
					ApproverRoles:        []string{"admin"},
					ApproverGroups:       []GroupRef{{Source: "okta", ID: "secops"}},
					RequireJustification: true,
				},
			},
		},
	}

	caller := Caller{Principal: "user:alice", GroupsKnown: true}
	dec := EvaluateStack(ctx, []Policy{multiRulePol}, EvalInput{
		Plane:  PlaneTool,
		Caller: caller,
		Tool:   ToolFacts{ConnectionID: "prod-db", Name: "drop_table"},
	})
	if dec.Allowed || dec.Decision != DecisionRequireApproval || !dec.RequiresApproval {
		t.Fatalf("expected require_approval, got %+v", dec)
	}
	if len(dec.ApprovalRequirements) != 2 {
		t.Fatalf("expected 2 ApprovalRequirements preserved, got %+v", dec.ApprovalRequirements)
	}
	if dec.Approval == nil || dec.Approval.TTLSeconds != 60 || dec.Approval.MaxUses != 2 || !dec.Approval.RequireJustification {
		t.Fatalf("expected monotonically narrowed ApprovalSpec (ttl=60, max_uses=2, require_justification=true), got %+v", dec.Approval)
	}
	if len(dec.Approval.ApproverRoles) != 1 || dec.Approval.ApproverRoles[0] != "admin" {
		t.Fatalf("expected intersected ApproverRoles=[admin], got %+v", dec.Approval.ApproverRoles)
	}

	// Stacking tenant + AP enforcing require_approval policies preserves both requirements
	// while audit-mode require_approval policies stay telemetry-only.
	tenantPol := Policy{
		ID:     "tenant-pol",
		Scope:  Scope{Kind: ScopeTenant},
		Planes: []string{PlaneModel},
		Mode:   ModeEnforce,
		Rules: []Rule{{
			ID:       "tenant-role",
			Effect:   EffectRequireApproval,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Models: []string{"gpt-4o"}},
			Approval: &ApprovalSpec{TTLSeconds: 300, MaxUses: 3, ApproverRoles: []string{"admin"}},
		}},
	}
	apPol := Policy{
		ID:     "ap-pol",
		Scope:  Scope{Kind: ScopeAccessPoint, ID: "ap-prod"},
		Planes: []string{PlaneModel},
		Mode:   ModeEnforce,
		Rules: []Rule{{
			ID:       "ap-group",
			Effect:   EffectRequireApproval,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Models: []string{"gpt-4o"}},
			Approval: &ApprovalSpec{
				TTLSeconds:           90,
				MaxUses:              1,
				ApproverGroups:       []GroupRef{{Source: "okta", ID: "secops"}},
				RequireJustification: true,
			},
			Message: "ap requires secops signoff",
		}},
	}
	auditPol := Policy{
		ID:     "audit-pol",
		Scope:  Scope{Kind: ScopeTenant},
		Planes: []string{PlaneModel},
		Mode:   ModeAudit,
		Rules: []Rule{{
			ID:       "audit-rule",
			Effect:   EffectRequireApproval,
			Subjects: SubjectSpec{Any: true},
			Targets:  TargetSpec{Models: []string{"gpt-4o"}},
			Approval: &ApprovalSpec{TTLSeconds: 30, MaxUses: 1},
		}},
	}
	stackDec := EvaluateStack(ctx, []Policy{apPol, auditPol, tenantPol}, EvalInput{
		Plane:       PlaneModel,
		Caller:      caller,
		AccessPoint: AccessPoint{ID: "ap-prod"},
		Model:       ModelFacts{ID: "gpt-4o"},
	})
	if stackDec.Allowed || stackDec.Decision != DecisionRequireApproval || len(stackDec.ApprovalRequirements) != 2 {
		t.Fatalf("expected 2 enforcing ApprovalRequirements across stack, got %+v", stackDec)
	}
	if stackDec.Approval == nil || stackDec.Approval.TTLSeconds != 90 || stackDec.Approval.MaxUses != 1 || !stackDec.Approval.RequireJustification {
		t.Fatalf("expected stacked monotonic narrowing (ttl=90, max_uses=1, just=true, ignoring audit ttl=30), got %+v", stackDec.Approval)
	}
	if len(stackDec.AuditHits) != 1 || stackDec.AuditHits[0].PolicyID != "audit-pol" {
		t.Fatalf("expected 1 audit hit from audit-pol, got %+v", stackDec.AuditHits)
	}
}

// The upload of a batch file leaves the approvals that are only about its models to the
// batch. The test walks what a rule can read, so that no rule is left to a batch that it
// does not match: where it would deny the upload, it asks there or at the create.
func TestNoApprovalOfABatchFileIsLost(t *testing.T) {
	request := func(operation, path, trace string) EvalInput {
		return EvalInput{
			Plane:       PlaneModel,
			Caller:      Caller{Principal: "user:alice", Subject: "alice", Kind: "user", AuthMethod: "wif"},
			AccessPoint: AccessPoint{ID: "point"},
			Request:     RequestFacts{TenantID: "tenant", Method: "POST", Path: path, Protocol: "openai-batches", Operation: operation, TraceID: trace},
			Model:       ModelFacts{ID: "big", Alias: "alias", NativeModel: "native", Provider: "openai", Protocol: "openai-batches", Operation: operation, SurfaceID: "surface"},
			Surface:     SurfaceFacts{ID: "surface", Provider: "openai", Protocol: "openai-batches", Origin: "https://api.openai.com"},
		}
	}
	upload, create := request(BatchFileUpload, "/v1/files", "1"), request("openai.v1.batches-create", "/v1/batches", "2")
	agent := upload // whose operation has the same name
	agent.Plane = PlaneAgent
	conditions := []string{""}
	facts, err := buildActivation(upload)
	if err != nil {
		t.Fatal(err)
	}
	for name, fields := range facts {
		for field, value := range fields.(map[string]any) {
			if text, ok := value.(string); ok && text != "" {
				for _, fact := range []string{name + "." + field, fmt.Sprintf("%s[%q]", name, field)} {
					condition := fmt.Sprintf("%s == %q", fact, text)
					nested := fmt.Sprintf("[0].exists(%s, .%s)", name, condition)
					conditions = append(conditions, condition, condition+` && model.id == "big"`, nested+` && model.id == "big"`)
				}
			}
		}
	}
	for _, when := range conditions {
		for _, targets := range []TargetSpec{{Any: true}, {Models: []string{"big"}}, {Models: []string{"big"}, Operations: []string{BatchFileUpload}}} {
			decide := func(effect string, in EvalInput) string {
				policy, err := CompilePolicy(Policy{
					ID: "policy", Scope: Scope{Kind: ScopeTenant}, Planes: []string{in.Plane}, Mode: ModeEnforce,
					Rules: []Rule{{ID: "rule", Effect: effect, Subjects: SubjectSpec{Any: true}, Targets: targets, When: when}},
				})
				if err != nil {
					t.Fatal(err)
				}
				return policy.Evaluate(t.Context(), in).Decision
			}
			if decide(EffectDeny, upload) != DecisionDeny {
				t.Errorf("a rule about %+v when %q does not match the upload", targets, when)
			}
			if decide(EffectRequireApproval, upload) != DecisionRequireApproval && decide(EffectRequireApproval, create) != DecisionRequireApproval {
				t.Errorf("a rule about %+v when %q asks neither at the upload nor at the create", targets, when)
			}
			if decide(EffectRequireApproval, agent) != DecisionRequireApproval {
				t.Errorf("a rule about %+v when %q does not ask for the call of an agent", targets, when)
			}
		}
	}
}
