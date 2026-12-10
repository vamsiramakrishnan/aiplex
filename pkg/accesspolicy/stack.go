package accesspolicy

import (
	"context"
	"sort"
	"time"
)

// StackDecision captures the deterministic evaluation result across a hierarchical
// policy stack (tenant -> access_point -> surface/connection), separating
// enforcing outcomes from audit-only telemetry hits.
type StackDecision struct {
	Allowed              bool                  `json:"allowed"`
	Decision             string                `json:"decision"`
	RequiresApproval     bool                  `json:"requires_approval,omitempty"`
	Approval             *ApprovalSpec         `json:"approval,omitempty"`
	ApprovalRequirements []ApprovalRequirement `json:"approval_requirements,omitempty"`
	Class                string                `json:"class"`
	Reason               string                `json:"reason"`
	PolicyID             string                `json:"policy_id,omitempty"`
	RuleID               string                `json:"rule_id,omitempty"`
	Scope                Scope                 `json:"scope,omitempty"`
	Message              string                `json:"message,omitempty"`
	Error                string                `json:"error,omitempty"`
	Evaluated            int                   `json:"evaluated"`
	Matched              []Decision            `json:"matched,omitempty"`
	AuditHits            []Decision            `json:"audit_hits,omitempty"`
}

// ProjectedModel describes how the policy stack resolves for a single candidate model
// under a specific caller group.
type ProjectedModel struct {
	Model       ModelFacts `json:"model"`
	Allowed     bool       `json:"allowed"`
	Conditional bool       `json:"conditional,omitempty"`
	Class       string     `json:"class,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	PolicyID    string     `json:"policy_id,omitempty"`
	RuleID      string     `json:"rule_id,omitempty"`
	Scope       Scope      `json:"scope,omitempty"`
	Message     string     `json:"message,omitempty"`
}

// GroupProjection summarizes effective allowed vs denied models for one group on a plane/AP.
type GroupProjection struct {
	Group   GroupRef         `json:"group"`
	Allowed []ProjectedModel `json:"allowed,omitempty"`
	Denied  []ProjectedModel `json:"denied,omitempty"`
}

// ScopeMatches reports whether policy scope s applies to EvalInput in.
func ScopeMatches(s Scope, in EvalInput) bool {
	switch s.Kind {
	case ScopeTenant:
		return true
	case ScopeAccessPoint:
		return in.AccessPoint.ID != "" && s.ID == in.AccessPoint.ID
	case ScopeModelSurface:
		if in.Plane != PlaneModel {
			return false
		}
		sid := in.Model.SurfaceID
		if sid == "" {
			sid = in.Surface.ID
		}
		return sid != "" && s.ID == sid
	case ScopeToolConnection:
		return in.Plane == PlaneTool && in.Tool.ConnectionID != "" && s.ID == in.Tool.ConnectionID
	default:
		return false
	}
}

// EvaluateStack compiles (via CompileCached) and evaluates policies monotonically
// across tenant -> access_point -> surface/connection scopes.
func EvaluateStack(ctx context.Context, policies []Policy, in EvalInput) StackDecision {
	return evaluateStackRaw(ctx, policies, in, false)
}

// EvaluateCompiledStack evaluates precompiled policies monotonically across scopes.
func EvaluateCompiledStack(ctx context.Context, compiled []*CompiledPolicy, in EvalInput) StackDecision {
	return evaluateCompiledStack(ctx, compiled, in, false)
}

// Visible reports whether the target in EvalInput should remain discoverable in
// model/tool/skill/agent listings for Caller. Conditional args.* rules are
// deferred when Args is empty; static or unknown-group denials still fail closed.
func Visible(ctx context.Context, policies []Policy, in EvalInput) bool {
	return evaluateStackRaw(ctx, policies, in, true).Allowed
}

// VisibleCompiled is the precompiled variant of Visible.
func VisibleCompiled(ctx context.Context, compiled []*CompiledPolicy, in EvalInput) bool {
	return evaluateCompiledStack(ctx, compiled, in, true).Allowed
}

func evaluateStackRaw(ctx context.Context, policies []Policy, in EvalInput, discoveryMode bool) StackDecision {
	if !ValidPlane(in.Plane) {
		return StackDecision{
			Allowed:  false,
			Decision: DecisionDeny,
			Class:    ClassEvalError,
			Reason:   ReasonEvalError,
			Error:    "invalid policy plane",
		}
	}
	ordered := make([]Policy, 0, len(policies))
	for _, p := range policies {
		if !ScopeMatches(p.Scope, in) {
			continue
		}
		ordered = append(ordered, p)
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Mode != ordered[j].Mode {
			return ordered[i].Mode == ModeEnforce
		}
		ri, rj := ScopeRank(ordered[i].Scope.Kind), ScopeRank(ordered[j].Scope.Kind)
		if ri != rj {
			return ri < rj
		}
		if ordered[i].Scope.ID != ordered[j].Scope.ID {
			return ordered[i].Scope.ID < ordered[j].Scope.ID
		}
		return ordered[i].ID < ordered[j].ID
	})

	compiled := make([]*CompiledPolicy, 0, len(ordered))
	for _, p := range ordered {
		cp, err := CompileCached(p)
		if err != nil {
			if p.Mode != ModeAudit {
				return StackDecision{
					Allowed:  false,
					Decision: DecisionDeny,
					Class:    ClassEvalError,
					Reason:   ReasonEvalError,
					PolicyID: p.ID,
					Scope:    p.Scope,
					Error:    err.Error(),
				}
			}
			continue
		}
		compiled = append(compiled, cp)
	}
	return evaluateCompiledStack(ctx, compiled, in, discoveryMode)
}

func evaluateCompiledStack(ctx context.Context, compiled []*CompiledPolicy, in EvalInput, discoveryMode bool) StackDecision {
	out := StackDecision{
		Allowed:  true,
		Decision: DecisionAllow,
		Class:    ClassDefault,
		Reason:   ReasonDefaultAllow,
	}
	if !ValidPlane(in.Plane) {
		out.Allowed = false
		out.Decision = DecisionDeny
		out.Class = ClassEvalError
		out.Reason = ReasonEvalError
		out.Error = "invalid policy plane"
		return out
	}

	matching := make([]*CompiledPolicy, 0, len(compiled))
	for _, cp := range compiled {
		if cp == nil {
			continue
		}
		if !ScopeMatches(cp.Policy.Scope, in) {
			continue
		}
		matching = append(matching, cp)
	}
	sort.SliceStable(matching, func(i, j int) bool {
		if matching[i].Policy.Mode != matching[j].Policy.Mode {
			return matching[i].Policy.Mode == ModeEnforce
		}
		ri, rj := ScopeRank(matching[i].Policy.Scope.Kind), ScopeRank(matching[j].Policy.Scope.Kind)
		if ri != rj {
			return ri < rj
		}
		if matching[i].Policy.Scope.ID != matching[j].Policy.Scope.ID {
			return matching[i].Policy.Scope.ID < matching[j].Policy.Scope.ID
		}
		return matching[i].Policy.ID < matching[j].Policy.ID
	})

	var explicitAllow *Decision
	var requireApprovals []*Decision
	var blocked *Decision

	for _, cp := range matching {
		dec := cp.evaluate(ctx, in, discoveryMode)
		out.Evaluated++
		out.Matched = append(out.Matched, dec)

		if cp.Policy.Mode == ModeAudit {
			if !dec.Allowed {
				out.AuditHits = append(out.AuditHits, dec)
			}
			continue
		}

		if dec.Decision == DecisionRequireApproval {
			dCopy := dec
			requireApprovals = append(requireApprovals, &dCopy)
			continue
		}
		if !dec.Allowed {
			if blocked == nil {
				dCopy := dec
				blocked = &dCopy
			}
			continue
		}
		if dec.Class == ClassExplicitAllow && explicitAllow == nil {
			dCopy := dec
			explicitAllow = &dCopy
		}
	}

	if blocked != nil {
		out.Allowed = false
		out.Decision = DecisionDeny
		out.Class = blocked.Class
		out.Reason = blocked.Reason
		out.PolicyID = blocked.PolicyID
		out.RuleID = blocked.RuleID
		out.Scope = blocked.Scope
		out.Message = blocked.Message
		out.Error = blocked.Error
		return out
	}
	if len(requireApprovals) > 0 {
		first := requireApprovals[0]
		reqs, msg := collectDecisionApprovalRequirements(requireApprovals)
		out.Allowed = false
		out.Decision = DecisionRequireApproval
		out.RequiresApproval = true
		out.ApprovalRequirements = reqs
		out.Approval = CombineApprovalSpecs(reqs)
		out.Class = ClassRequireApproval
		out.Reason = ReasonApprovalRequired
		out.PolicyID = first.PolicyID
		out.RuleID = first.RuleID
		out.Scope = first.Scope
		out.Message = msg
		return out
	}
	if explicitAllow != nil {
		out.Allowed = true
		out.Decision = DecisionAllow
		out.Class = ClassExplicitAllow
		out.Reason = explicitAllow.Reason
		out.PolicyID = explicitAllow.PolicyID
		out.RuleID = explicitAllow.RuleID
		out.Scope = explicitAllow.Scope
		out.Message = explicitAllow.Message
		return out
	}
	return out
}

// ProjectForGroup simulates effective model visibility and enforcement for group under ap.
func ProjectForGroup(
	ctx context.Context,
	policies []Policy,
	ap AccessPoint,
	group GroupRef,
	candidates []ModelFacts,
	now time.Time,
) (GroupProjection, error) {
	compiled := make([]*CompiledPolicy, 0, len(policies))
	for _, p := range policies {
		cp, err := CompileCached(p)
		if err != nil {
			return GroupProjection{}, err
		}
		compiled = append(compiled, cp)
	}
	return ProjectCompiledForGroup(ctx, compiled, ap, group, candidates, now)
}

// ProjectCompiledForGroup simulates effective model visibility and enforcement using precompiled policies.
func ProjectCompiledForGroup(
	ctx context.Context,
	compiled []*CompiledPolicy,
	ap AccessPoint,
	group GroupRef,
	candidates []ModelFacts,
	now time.Time,
) (GroupProjection, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if group.ID == "" {
		return GroupProjection{}, ErrInvalidPolicy
	}

	caller := Caller{
		GroupsKnown: true,
		GroupRefs:   []GroupRef{group},
		Groups:      []string{group.ID},
	}
	proj := GroupProjection{
		Group: group,
	}

	for _, cand := range candidates {
		in := EvalInput{
			Plane:       PlaneModel,
			Now:         now,
			Caller:      caller,
			AccessPoint: ap,
			Model:       cand,
			Surface: SurfaceFacts{
				ID:       cand.SurfaceID,
				Provider: cand.Provider,
				Protocol: cand.Protocol,
			},
		}
		stackDec := evaluateCompiledStack(ctx, compiled, in, true)
		conditional := hasDynamicRuleOnCandidate(compiled, in, now)
		pm := ProjectedModel{
			Model:       cand,
			Allowed:     stackDec.Allowed,
			Conditional: conditional,
			Class:       stackDec.Class,
			Reason:      stackDec.Reason,
			PolicyID:    stackDec.PolicyID,
			RuleID:      stackDec.RuleID,
			Scope:       stackDec.Scope,
			Message:     stackDec.Message,
		}
		if stackDec.Allowed {
			proj.Allowed = append(proj.Allowed, pm)
		} else {
			proj.Denied = append(proj.Denied, pm)
		}
	}
	return proj, nil
}

func hasDynamicRuleOnCandidate(compiled []*CompiledPolicy, in EvalInput, now time.Time) bool {
	for _, cp := range compiled {
		p := cp.Policy
		if p.Mode != ModeEnforce || !ScopeMatches(p.Scope, in) {
			continue
		}
		if p.ExpiresAt != nil && !now.Before(*p.ExpiresAt) {
			continue
		}
		if len(cp.planes) > 0 {
			if _, ok := cp.planes[PlaneModel]; !ok {
				continue
			}
		}
		if p.Subjects != nil && subjectUsesNonGroupSelectors(*p.Subjects) {
			return true
		}
		for _, cr := range cp.rules {
			if cr.rule.ExpiresAt != nil && !now.Before(*cr.rule.ExpiresAt) {
				continue
			}
			if len(cr.planes) > 0 {
				if _, ok := cr.planes[PlaneModel]; !ok {
					continue
				}
			}
			if !matchTargetSpec(in, cr.rule.Targets, true) {
				continue
			}
			if cr.whenProg != nil || len(cr.rule.Targets.Operations) > 0 || subjectUsesNonGroupSelectors(cr.rule.Subjects) || (cr.rule.Except != nil && subjectUsesNonGroupSelectors(*cr.rule.Except)) {
				return true
			}
		}
	}
	return false
}

func subjectUsesNonGroupSelectors(s SubjectSpec) bool {
	return len(s.Principals) > 0 || len(s.Subjects) > 0 || len(s.Roles) > 0 || len(s.Workloads) > 0 || len(s.Scopes) > 0
}
