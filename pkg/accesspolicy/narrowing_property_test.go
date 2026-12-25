package accesspolicy

import (
	"context"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Property tests for the narrowing contract documented in docs/access-policies.md:
// policies stack tenant -> access_point -> model_surface/tool_connection and a
// narrower layer can only take away. Adding a policy to a stack never turns a
// denial or an approval requirement into an allow, on any of the four planes.
//
// The generators draw the request first and then bias scope IDs, subjects and
// targets towards it, so that most drawn policies apply and their rules match;
// otherwise nearly every case is a trivial default allow. A tenth of the
// policies are deliberately invalid: an enforcing policy that fails to compile
// must fail closed, which is itself a narrowing.

var (
	propPlanes     = []string{PlaneModel, PlaneTool, PlaneSkill, PlaneAgent}
	propPrincipals = []string{"alice", "bob"}
	propGroups     = []string{"eng", "ops"}
	propRoles      = []string{"admin", "viewer"}
	propNames      = []string{"alpha", "beta"}
	propWhens      = []string{
		"",
		"",
		`caller.principal == "alice"`,
		`any_in(caller.roles, ["admin"])`,
		`args.command == "rm"`,
		`request.operation == "write"`,
	}
	propNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

	broadScopes  = []string{ScopeTenant, ScopeAccessPoint}
	narrowScopes = []string{ScopeAccessPoint, ScopeModelSurface, ScopeToolConnection}
	allScopes    = []string{ScopeTenant, ScopeAccessPoint, ScopeModelSurface, ScopeToolConnection}
)

// pick returns want most of the time and otherwise one of others.
func pick(t *rapid.T, label, want string, others ...string) string {
	if rapid.IntRange(0, 3).Draw(t, label+".hit") > 0 || len(others) == 0 {
		return want
	}
	return rapid.SampledFrom(others).Draw(t, label+".miss")
}

func genInput(t *rapid.T) EvalInput {
	plane := rapid.SampledFrom(propPlanes).Draw(t, "in.plane")
	name := rapid.SampledFrom(propNames).Draw(t, "in.name")
	in := EvalInput{
		Plane: plane,
		Now:   propNow,
		Caller: Caller{
			Principal:   rapid.SampledFrom(propPrincipals).Draw(t, "in.principal"),
			Subject:     "sub",
			Kind:        "user",
			GroupsKnown: rapid.IntRange(0, 9).Draw(t, "in.groups_unknown") != 0,
			Groups:      []string{rapid.SampledFrom(propGroups).Draw(t, "in.group")},
			Roles:       []string{rapid.SampledFrom(propRoles).Draw(t, "in.role")},
		},
		AccessPoint: AccessPoint{ID: "ap-a"},
		Request:     RequestFacts{Operation: rapid.SampledFrom([]string{"read", "write", BatchFileUpload}).Draw(t, "in.op")},
	}
	if rapid.Bool().Draw(t, "in.args") {
		in.Args = []byte(fmt.Sprintf(`{"command":%q}`, rapid.SampledFrom([]string{"ls", "rm"}).Draw(t, "in.command")))
	}
	switch plane {
	case PlaneModel:
		in.Model = ModelFacts{ID: name, SurfaceID: "surf-a"}
	case PlaneTool:
		in.Tool = ToolFacts{Name: name, ConnectionID: "conn-a"}
	case PlaneSkill:
		in.Skill = SkillFacts{Name: name}
	case PlaneAgent:
		in.Agent = AgentFacts{ID: name}
	}
	return in
}

func genSubjects(t *rapid.T, label string, in EvalInput) SubjectSpec {
	switch rapid.IntRange(0, 3).Draw(t, label+".kind") {
	case 0:
		return SubjectSpec{Any: true}
	case 1:
		return SubjectSpec{Principals: []string{pick(t, label+".principal", in.Caller.Principal, propPrincipals...)}}
	case 2:
		return SubjectSpec{Groups: []GroupRef{{ID: pick(t, label+".group", in.Caller.Groups[0], propGroups...)}}}
	default:
		return SubjectSpec{Roles: []string{pick(t, label+".role", in.Caller.Roles[0], propRoles...)}}
	}
}

func targetName(in EvalInput) string {
	switch in.Plane {
	case PlaneModel:
		return in.Model.ID
	case PlaneTool:
		return in.Tool.Name
	case PlaneSkill:
		return in.Skill.Name
	default:
		return in.Agent.ID
	}
}

func genTargets(t *rapid.T, label string, in EvalInput) TargetSpec {
	if rapid.IntRange(0, 2).Draw(t, label+".any") == 0 {
		return TargetSpec{Any: true}
	}
	name := pick(t, label+".name", targetName(in), "*", "beta", "gamma")
	plane := pick(t, label+".plane", in.Plane, propPlanes...)
	switch plane {
	case PlaneModel:
		return TargetSpec{Models: []string{name}}
	case PlaneTool:
		return TargetSpec{Tools: []string{name}}
	case PlaneSkill:
		return TargetSpec{Skills: []string{name}}
	default:
		return TargetSpec{Agents: []string{name}}
	}
}

func genScope(t *rapid.T, label string, kinds []string, in EvalInput) Scope {
	kind := rapid.SampledFrom(kinds).Draw(t, label+".kind")
	switch kind {
	case ScopeAccessPoint:
		return Scope{Kind: kind, ID: pick(t, label+".ap", in.AccessPoint.ID, "ap-b")}
	case ScopeModelSurface:
		return Scope{Kind: kind, ID: pick(t, label+".surface", "surf-a", "surf-b")}
	case ScopeToolConnection:
		return Scope{Kind: kind, ID: pick(t, label+".connection", "conn-a", "conn-b")}
	default:
		return Scope{Kind: ScopeTenant}
	}
}

func genPolicy(t *rapid.T, label string, kinds []string, in EvalInput) Policy {
	p := Policy{
		ID:    fmt.Sprintf("%s-%d", label, rapid.IntRange(0, 9).Draw(t, label+".id")),
		Scope: genScope(t, label+".scope", kinds, in),
		Mode:  rapid.SampledFrom([]string{ModeEnforce, ModeEnforce, ModeEnforce, ModeAudit}).Draw(t, label+".mode"),
	}
	if rapid.IntRange(0, 2).Draw(t, label+".planes") == 0 {
		p.Planes = []string{pick(t, label+".plane", in.Plane, propPlanes...)}
	}
	if rapid.IntRange(0, 4).Draw(t, label+".subjects") == 0 {
		s := genSubjects(t, label+".policy_subjects", in)
		p.Subjects = &s
	}
	if rapid.IntRange(0, 9).Draw(t, label+".expired") == 0 {
		exp := propNow.Add(-time.Minute)
		p.ExpiresAt = &exp
	}
	n := rapid.IntRange(1, 3).Draw(t, label+".rules")
	if rapid.IntRange(0, 9).Draw(t, label+".no_rules") == 0 {
		n = 0
		p.DefaultEffect = EffectDeny
	}
	for i := 0; i < n; i++ {
		rl := fmt.Sprintf("%s.rule%d", label, i)
		r := Rule{
			ID:       fmt.Sprintf("r%d", i),
			Effect:   rapid.SampledFrom([]string{EffectAllow, EffectDeny, EffectRequireApproval}).Draw(t, rl+".effect"),
			Subjects: genSubjects(t, rl+".subjects", in),
			Targets:  genTargets(t, rl+".targets", in),
			When:     rapid.SampledFrom(propWhens).Draw(t, rl+".when"),
		}
		switch {
		case len(p.Planes) > 0:
			r.Planes = p.Planes
		case r.Targets.Any || rapid.Bool().Draw(t, rl+".planes"):
			r.Planes = []string{pick(t, rl+".plane", in.Plane, propPlanes...)}
		}
		if r.Effect == EffectAllow {
			p.DefaultEffect = EffectDeny
		}
		p.Rules = append(p.Rules, r)
	}
	if p.DefaultEffect == "" && rapid.IntRange(0, 3).Draw(t, label+".default_deny") == 0 {
		p.DefaultEffect = EffectDeny
	}
	if len(p.Rules) > 0 && rapid.IntRange(0, 9).Draw(t, label+".invalid") == 0 {
		p.Rules[0].When = `model.nonexistent == "x"` // rejected at compile time
	}
	return p
}

func genStack(t *rapid.T, label string, kinds []string, minLen, maxLen int, in EvalInput) []Policy {
	n := rapid.IntRange(minLen, maxLen).Draw(t, label+".len")
	out := make([]Policy, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, genPolicy(t, fmt.Sprintf("%s%d", label, i), kinds, in))
	}
	return out
}

func concatPolicies(a, b []Policy) []Policy {
	return append(append(make([]Policy, 0, len(a)+len(b)), a...), b...)
}

func TestPropertyNarrowerLayerNeverGrantsWhatBroaderDenies(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		in := genInput(t)
		broad := genStack(t, "broad", broadScopes, 0, 3, in)
		narrow := genStack(t, "narrow", narrowScopes, 1, 2, in)

		before := EvaluateStack(ctx, broad, in)
		after := EvaluateStack(ctx, concatPolicies(broad, narrow), in)

		if after.Allowed && !before.Allowed {
			t.Fatalf("narrower policies granted what the broader stack refused (%s/%s -> %s/%s)",
				before.Decision, before.Reason, after.Decision, after.Reason)
		}
		if before.Decision == DecisionDeny && after.Decision != DecisionDeny {
			t.Fatalf("a broader denial became %s/%s", after.Decision, after.Reason)
		}
		if before.Decision == DecisionRequireApproval && after.Decision == DecisionAllow {
			t.Fatalf("a broader approval requirement became an allow")
		}
		if after.Allowed != (after.Decision == DecisionAllow) {
			t.Fatalf("Allowed=%v disagrees with Decision=%s", after.Allowed, after.Decision)
		}

		// Discovery follows the same rule: a narrower layer can hide but not reveal.
		if Visible(ctx, concatPolicies(broad, narrow), in) && !Visible(ctx, broad, in) {
			t.Fatalf("narrower policies revealed a target the broader stack hides")
		}
	})
}

func TestPropertyNarrowerLayerAloneBoundsTheStack(t *testing.T) {
	// The other half of monotonicity: the combined stack is never more
	// permissive than the narrower layer on its own either.
	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		in := genInput(t)
		broad := genStack(t, "broad", broadScopes, 1, 3, in)
		narrow := genStack(t, "narrow", narrowScopes, 1, 2, in)

		if EvaluateStack(ctx, concatPolicies(broad, narrow), in).Allowed && !EvaluateStack(ctx, narrow, in).Allowed {
			t.Fatalf("the broader stack granted what the narrower layer refused")
		}
	})
}

func TestPropertyStackDecisionIgnoresPolicyOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		in := genInput(t)
		stack := genStack(t, "p", allScopes, 0, 4, in)
		perm := rapid.Permutation(stack).Draw(t, "perm")

		a, b := EvaluateStack(ctx, stack, in), EvaluateStack(ctx, perm, in)
		if a.Allowed != b.Allowed || a.Decision != b.Decision || a.Reason != b.Reason {
			t.Fatalf("order changed the decision: %s/%s vs %s/%s", a.Decision, a.Reason, b.Decision, b.Reason)
		}
	})
}

func TestPropertyAuditPoliciesNeverChangeTheDecision(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ctx := context.Background()
		in := genInput(t)
		stack := genStack(t, "p", allScopes, 0, 3, in)
		audit := genPolicy(t, "audit", allScopes, in)
		audit.Mode = ModeAudit

		a := EvaluateStack(ctx, stack, in)
		b := EvaluateStack(ctx, append(append([]Policy{}, stack...), audit), in)
		if a.Allowed != b.Allowed || a.Decision != b.Decision {
			t.Fatalf("an audit-mode policy changed the decision: %s -> %s", a.Decision, b.Decision)
		}
	})
}
