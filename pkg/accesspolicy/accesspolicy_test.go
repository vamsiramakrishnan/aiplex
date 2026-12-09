package accesspolicy

import (
	"context"
	"encoding/json"
	"errors"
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
