package accesspolicy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	celast "cel.dev/cel-go/common/ast"
)

var (
	topLevelVars = []string{
		"caller",
		"access_point",
		"request",
		"model",
		"surface",
		"tool",
		"args",
		"skill",
		"agent",
		"memory",
		"trust",
	}

	knownTopLevelFields = map[string]map[string]struct{}{
		"caller": {
			"principal":    {},
			"subject":      {},
			"kind":         {},
			"workload":     {},
			"groups_known": {},
			"groups":       {},
			"group_refs":   {},
			"roles":        {},
			"scopes":       {},
			"auth_method":  {},
		},
		"access_point": {
			"id":             {},
			"group_provider": {},
			"labels":         {},
		},
		"request": {
			"tenant_id":   {},
			"method":      {},
			"path":        {},
			"protocol":    {},
			"operation":   {},
			"alias":       {},
			"client_kind": {},
			"trace_id":    {},
		},
		"model": {
			"id":           {},
			"alias":        {},
			"native_model": {},
			"provider":     {},
			"protocol":     {},
			"operation":    {},
			"surface_id":   {},
			"labels":       {},
		},
		"surface": {
			"id":        {},
			"provider":  {},
			"protocol":  {},
			"origin":    {},
			"location":  {},
			"publisher": {},
		},
		"tool": {
			"connection_id": {},
			"name":          {},
			"title":         {},
			"tool_set":      {},
			"annotations":   {},
		},
		"skill": {
			"id":         {},
			"name":       {},
			"owner":      {},
			"tenant_id":  {},
			"visibility": {},
			"scope":      {},
			"tags":       {},
			"trust":      {},
		},
		"agent": {
			"id":         {},
			"name":       {},
			"owner":      {},
			"tenant_id":  {},
			"visibility": {},
			"protocol":   {},
			"skills":     {},
			"trust":      {},
		},
		"memory": {
			"namespace":  {},
			"key":        {},
			"operation":  {},
			"visibility": {},
			"tags":       {},
		},
		"trust": {
			"available":                     {},
			"verified":                      {},
			"tier":                          {},
			"digest":                        {},
			"attested":                      {},
			"quarantined":                   {},
			"has_metrics":                   {},
			"deduplicated_uses":             {},
			"distinct_principals":           {},
			"distinct_non_owner_principals": {},
			"score":                         {},
			"trust_score":                   {},
			"success_rate":                  {},
			"wilson_lower_bound":            {},
			"distinct_groups":               {},
		},
	}

	knownToolAnnotationFields = map[string]struct{}{
		"read_only_hint":   {},
		"destructive_hint": {},
		"idempotent_hint":  {},
		"open_world_hint":  {},
	}
)

type compiledRule struct {
	rule      Rule
	planes    map[string]struct{}
	whenProg  cel.Program
	usesArgs  bool
	modelOnly bool
}

// CompiledPolicy is a validated and precompiled access policy ready for fast concurrent evaluation.
type CompiledPolicy struct {
	Policy Policy
	planes map[string]struct{}
	rules  []compiledRule
}

// Decision captures the outcome of evaluating a single policy or policy rule.
type Decision struct {
	Allowed              bool                  `json:"allowed"`
	Decision             string                `json:"decision"`
	RequiresApproval     bool                  `json:"requires_approval,omitempty"`
	Approval             *ApprovalSpec         `json:"approval,omitempty"`
	ApprovalRequirements []ApprovalRequirement `json:"approval_requirements,omitempty"`
	Class                string                `json:"class"`
	Reason               string                `json:"reason"`
	PolicyID             string                `json:"policy_id,omitempty"`
	RuleID               string                `json:"rule_id,omitempty"`
	Mode                 string                `json:"mode,omitempty"`
	Scope                Scope                 `json:"scope,omitempty"`
	Message              string                `json:"message,omitempty"`
	Error                string                `json:"error,omitempty"`
}

func newCELEnv() (*cel.Env, error) {
	opts := make([]cel.EnvOption, 0, len(topLevelVars)+10)
	dynMap := cel.MapType(cel.StringType, cel.DynType)
	for _, name := range topLevelVars {
		opts = append(opts, cel.Variable(name, dynMap))
	}
	opts = append(opts, cel.DefaultUTCTimeZone(true))
	opts = append(opts, cel.CrossTypeNumericComparisons(true))
	opts = append(opts, CELFunctions()...)
	return cel.NewEnv(opts...)
}

// CompilePolicy validates p, normalizes defaults, compiles all CEL expressions, and enforces AST safety bounds.
func CompilePolicy(p Policy) (*CompiledPolicy, error) {
	norm, err := p.Normalize()
	if err != nil {
		return nil, err
	}
	var env *cel.Env
	compiledRules := make([]compiledRule, 0, len(norm.Rules))
	for _, r := range norm.Rules {
		cr := compiledRule{
			rule:   r,
			planes: sliceToSet(r.Planes),
		}
		var when *celast.AST
		if r.When != "" {
			if env == nil {
				var err error
				env, err = newCELEnv()
				if err != nil {
					return nil, fmt.Errorf("%w: init cel env: %v", ErrInvalidExpression, err)
				}
			}
			compiledAST, issues := env.Compile(r.When)
			if issues != nil && issues.Err() != nil {
				return nil, fmt.Errorf("%w: rule %q: %v", ErrInvalidExpression, r.ID, issues.Err())
			}
			if compiledAST.OutputType() != cel.BoolType {
				return nil, fmt.Errorf("%w: rule %q: expression must evaluate to bool, got %s", ErrInvalidExpression, r.ID, compiledAST.OutputType())
			}
			when = compiledAST.NativeRep()
			usesArgs, err := inspectAST(when.Expr())
			if err != nil {
				return nil, fmt.Errorf("%w: rule %q: %v", ErrInvalidExpression, r.ID, err)
			}
			prog, err := env.Program(
				compiledAST,
				cel.CostLimit(MaxEvalCost),
				cel.InterruptCheckFrequency(100),
			)
			if err != nil {
				return nil, fmt.Errorf("%w: rule %q program: %v", ErrInvalidExpression, r.ID, err)
			}
			cr.whenProg = prog
			cr.usesArgs = usesArgs
		}
		cr.modelOnly = modelOnly(r.Targets, when)
		compiledRules = append(compiledRules, cr)
	}
	return &CompiledPolicy{
		Policy: norm,
		planes: sliceToSet(norm.Planes),
		rules:  compiledRules,
	}, nil
}

func inspectAST(root celast.Expr) (bool, error) {
	nodes := 0
	usesArgs := false
	var walk func(e celast.Expr) error
	walk = func(e celast.Expr) error {
		if e == nil {
			return nil
		}
		nodes++
		if nodes > MaxASTNodes {
			return fmt.Errorf("expression AST exceeds max %d nodes", MaxASTNodes)
		}
		switch e.Kind() {
		case celast.IdentKind:
			if e.AsIdent() == "args" {
				usesArgs = true
			}
		case celast.SelectKind:
			sel := e.AsSelect()
			if err := validateSelect(sel); err != nil {
				return err
			}
			if selectsRoot(sel.Operand(), "args") {
				usesArgs = true
			}
			if err := walk(sel.Operand()); err != nil {
				return err
			}
		case celast.CallKind:
			call := e.AsCall()
			if err := walk(call.Target()); err != nil {
				return err
			}
			for _, arg := range call.Args() {
				if err := walk(arg); err != nil {
					return err
				}
			}
		case celast.ListKind:
			for _, elem := range e.AsList().Elements() {
				if err := walk(elem); err != nil {
					return err
				}
			}
		case celast.MapKind:
			for _, entry := range e.AsMap().Entries() {
				me := entry.AsMapEntry()
				if err := walk(me.Key()); err != nil {
					return err
				}
				if err := walk(me.Value()); err != nil {
					return err
				}
			}
		case celast.StructKind:
			for _, field := range e.AsStruct().Fields() {
				if err := walk(field.AsStructField().Value()); err != nil {
					return err
				}
			}
		case celast.ComprehensionKind:
			comp := e.AsComprehension()
			for _, child := range []celast.Expr{
				comp.IterRange(),
				comp.AccuInit(),
				comp.LoopCondition(),
				comp.LoopStep(),
				comp.Result(),
			} {
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(root); err != nil {
		return false, err
	}
	return usesArgs, nil
}

// modelOnly reports whether a rule selects models and does not look at the operation, so
// that it says the same of everything that is done with a model.
func modelOnly(targets TargetSpec, when *celast.AST) bool {
	if len(targets.Operations) > 0 {
		return false
	}
	model := len(targets.Models)+len(targets.NativeModels)+len(targets.ModelLabels) > 0
	if when == nil {
		return model
	}
	for _, ident := range celast.MatchDescendants(celast.NavigateAST(when), celast.KindMatcher(celast.IdentKind)) {
		fact := strings.TrimPrefix(ident.AsIdent(), ".") // ".request" where a loop variable is called request
		if parent, ok := ident.Parent(); ok && fact == "model" && parent.Kind() == celast.SelectKind {
			fact = "model." + parent.AsSelect().FieldName()
		}
		switch fact {
		case "model.id", "model.alias", "model.native_model", "model.labels":
			model = true
		case "model.operation", "model", "request":
			return false
		}
	}
	return model
}

func selectsRoot(e celast.Expr, name string) bool {
	for e != nil {
		switch e.Kind() {
		case celast.IdentKind:
			return e.AsIdent() == name
		case celast.SelectKind:
			e = e.AsSelect().Operand()
		default:
			return false
		}
	}
	return false
}

func validateSelect(sel celast.SelectExpr) error {
	op := sel.Operand()
	if op == nil {
		return nil
	}
	field := sel.FieldName()
	switch op.Kind() {
	case celast.IdentKind:
		root := op.AsIdent()
		if fields, ok := knownTopLevelFields[root]; ok {
			if _, valid := fields[field]; !valid {
				return fmt.Errorf("unknown field %s.%s", root, field)
			}
		}
	case celast.SelectKind:
		parent := op.AsSelect()
		if parent.Operand() != nil && parent.Operand().Kind() == celast.IdentKind {
			root := parent.Operand().AsIdent()
			pf := parent.FieldName()
			switch {
			case root == "tool" && pf == "annotations":
				if _, valid := knownToolAnnotationFields[field]; !valid {
					return fmt.Errorf("unknown field tool.annotations.%s", field)
				}
			case (root == "skill" || root == "agent") && pf == "trust":
				if _, valid := knownTopLevelFields["trust"][field]; !valid {
					return fmt.Errorf("unknown field %s.trust.%s", root, field)
				}
			}
		}
	}
	return nil
}

// Evaluate assesses a single compiled policy against in, failing closed on evaluation errors.
func (cp *CompiledPolicy) Evaluate(ctx context.Context, in EvalInput) Decision {
	return cp.evaluate(ctx, in, false)
}

func (cp *CompiledPolicy) evaluate(ctx context.Context, in EvalInput, discoveryMode bool) Decision {
	p := cp.Policy
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	base := Decision{
		PolicyID: p.ID,
		Mode:     p.Mode,
		Scope:    p.Scope,
	}
	if !ValidPlane(in.Plane) {
		base.Decision = DecisionDeny
		base.Class = ClassEvalError
		base.Reason = ReasonEvalError
		base.Error = fmt.Sprintf("invalid plane %q", in.Plane)
		return base
	}
	if p.ExpiresAt != nil && !now.Before(*p.ExpiresAt) {
		base.Allowed = true
		base.Decision = DecisionAllow
		base.Class = ClassDefault
		base.Reason = ReasonExpired
		return base
	}
	if len(cp.planes) > 0 {
		if _, ok := cp.planes[in.Plane]; !ok {
			base.Allowed = true
			base.Decision = DecisionAllow
			base.Class = ClassDefault
			base.Reason = ReasonNotApplicable
			return base
		}
	}
	if p.Subjects != nil {
		matched, unknownGroups := matchSubjectSpec(in.Caller, *p.Subjects)
		if unknownGroups {
			if p.EffectiveDefault() == EffectDeny || cp.hasUnexpiredRestrictiveRuleForPlane(in.Plane, now) {
				base.Decision = DecisionDeny
				base.Class = ClassEvalError
				base.Reason = ReasonGroupsUnknown
				base.Message = "verified caller groups unavailable"
				return base
			}
			base.Allowed = true
			base.Decision = DecisionAllow
			base.Class = ClassDefault
			base.Reason = ReasonNotApplicable
			return base
		} else if !matched {
			base.Allowed = true
			base.Decision = DecisionAllow
			base.Class = ClassDefault
			base.Reason = ReasonNotApplicable
			return base
		}
	}

	var act map[string]any
	var firstAllow *compiledRule
	var requireApprovals []*compiledRule
	var firstErr *Decision
	var unknownAllowErr *Decision
	allowUndecidable := false

	for i := range cp.rules {
		cr := &cp.rules[i]
		r := cr.rule
		if r.ExpiresAt != nil && !now.Before(*r.ExpiresAt) {
			continue
		}
		if len(cr.planes) > 0 {
			if _, ok := cr.planes[in.Plane]; !ok {
				continue
			}
		}

		missingOp := len(r.Targets.Operations) > 0 && in.operation() == ""
		missingArgs := cr.usesArgs && len(in.Args) == 0
		undecidableInDiscovery := discoveryMode && (missingOp || missingArgs)

		if !matchTargetSpec(in, r.Targets, undecidableInDiscovery) {
			continue
		}
		if !r.Subjects.IsZero() {
			matched, unknownGroups := matchSubjectSpec(in.Caller, r.Subjects)
			if unknownGroups {
				d := base
				d.Decision = DecisionDeny
				d.Class = ClassEvalError
				d.Reason = ReasonGroupsUnknown
				d.RuleID = r.ID
				d.Message = "verified caller groups unavailable"
				if r.Effect == EffectDeny || r.Effect == EffectRequireApproval {
					if firstErr == nil {
						firstErr = &d
					}
				} else if unknownAllowErr == nil {
					unknownAllowErr = &d
				}
				continue
			}
			if !matched {
				continue
			}
		}
		if r.Except != nil {
			exempt, unknownGroups := matchSubjectSpec(in.Caller, *r.Except)
			if unknownGroups {
				d := base
				d.Decision = DecisionDeny
				d.Class = ClassEvalError
				d.Reason = ReasonGroupsUnknown
				d.RuleID = r.ID
				d.Message = "verified caller groups unavailable"
				if r.Effect == EffectDeny || r.Effect == EffectRequireApproval {
					if firstErr == nil {
						firstErr = &d
					}
				} else if unknownAllowErr == nil {
					unknownAllowErr = &d
				}
				continue
			}
			if exempt {
				continue
			}
		}
		if undecidableInDiscovery {
			if r.Effect == EffectAllow {
				allowUndecidable = true
			}
			continue
		}
		if cr.whenProg != nil {
			if act == nil {
				var err error
				act, err = buildActivation(in)
				if err != nil {
					d := base
					d.Decision = DecisionDeny
					d.Class = ClassEvalError
					d.Reason = ReasonEvalError
					d.RuleID = r.ID
					d.Error = err.Error()
					return d
				}
			}
			val, _, err := cr.whenProg.ContextEval(ctx, act)
			if err != nil {
				if firstErr == nil {
					d := base
					d.Decision = DecisionDeny
					d.Class = ClassEvalError
					d.Reason = ReasonEvalError
					d.RuleID = r.ID
					d.Error = err.Error()
					firstErr = &d
				}
				continue
			}
			b, ok := val.Value().(bool)
			if !ok {
				if firstErr == nil {
					d := base
					d.Decision = DecisionDeny
					d.Class = ClassEvalError
					d.Reason = ReasonEvalError
					d.RuleID = r.ID
					d.Error = fmt.Sprintf("expression returned non-bool %T", val.Value())
					firstErr = &d
				}
				continue
			}
			if !b {
				continue
			}
		}

		if r.Effect == EffectDeny {
			d := base
			d.Decision = DecisionDeny
			d.Class = ClassExplicitDeny
			d.Reason = ReasonDeniedByPolicy
			d.RuleID = r.ID
			d.Message = r.Message
			return d
		}
		// On the agent plane the caller names the operation, and no batch follows.
		leftToBatch := cr.modelOnly && in.Plane == PlaneModel && in.operation() == BatchFileUpload
		if r.Effect == EffectRequireApproval && !leftToBatch {
			requireApprovals = append(requireApprovals, cr)
			continue
		}
		if firstAllow == nil {
			firstAllow = cr
		}
	}

	if firstErr != nil {
		return *firstErr
	}
	if len(requireApprovals) > 0 {
		first := requireApprovals[0]
		reqs := buildApprovalRequirements(p, requireApprovals)
		d := base
		d.Allowed = false
		d.Decision = DecisionRequireApproval
		d.RequiresApproval = true
		d.ApprovalRequirements = reqs
		d.Approval = CombineApprovalSpecs(reqs)
		d.Class = ClassRequireApproval
		d.Reason = ReasonApprovalRequired
		d.RuleID = first.rule.ID
		d.Message = firstRequireApprovalMessage(requireApprovals)
		return d
	}
	if firstAllow != nil {
		d := base
		d.Allowed = true
		d.Decision = DecisionAllow
		d.Class = ClassExplicitAllow
		d.Reason = ReasonAllowedByPolicy
		d.RuleID = firstAllow.rule.ID
		d.Message = firstAllow.rule.Message
		return d
	}
	if discoveryMode && allowUndecidable {
		d := base
		d.Allowed = true
		d.Decision = DecisionAllow
		d.Class = ClassDefault
		d.Reason = ReasonAllowedByPolicy
		return d
	}
	if unknownAllowErr != nil {
		return *unknownAllowErr
	}
	if p.EffectiveDefault() == EffectDeny {
		d := base
		d.Decision = DecisionDeny
		d.Class = ClassDefault
		d.Reason = ReasonDefaultDeny
		d.Message = "denied by access policy default"
		return d
	}
	d := base
	d.Allowed = true
	d.Decision = DecisionAllow
	d.Class = ClassDefault
	d.Reason = ReasonDefaultAllow
	return d
}

func buildApprovalRequirements(p Policy, rules []*compiledRule) []ApprovalRequirement {
	reqs := make([]ApprovalRequirement, 0, len(rules))
	for _, cr := range rules {
		reqs = append(reqs, ApprovalRequirement{
			PolicyID: p.ID,
			RuleID:   cr.rule.ID,
			Scope:    p.Scope,
			Approval: cr.rule.Approval.Normalize(),
		})
	}
	return reqs
}

func firstRequireApprovalMessage(rules []*compiledRule) string {
	for _, cr := range rules {
		if cr.rule.Message != "" {
			return cr.rule.Message
		}
	}
	return ""
}

func collectDecisionApprovalRequirements(decisions []*Decision) ([]ApprovalRequirement, string) {
	var reqs []ApprovalRequirement
	var msg string
	for _, dec := range decisions {
		if dec == nil {
			continue
		}
		if msg == "" && dec.Message != "" {
			msg = dec.Message
		}
		if len(dec.ApprovalRequirements) > 0 {
			for _, r := range dec.ApprovalRequirements {
				rc := r.Clone()
				if rc.PolicyID == "" {
					rc.PolicyID = dec.PolicyID
				}
				if rc.RuleID == "" {
					rc.RuleID = dec.RuleID
				}
				if rc.Scope.Kind == "" {
					rc.Scope = dec.Scope
				}
				rc.Approval = rc.Approval.Normalize()
				reqs = append(reqs, rc)
			}
			continue
		}
		reqs = append(reqs, ApprovalRequirement{
			PolicyID: dec.PolicyID,
			RuleID:   dec.RuleID,
			Scope:    dec.Scope,
			Approval: dec.Approval.Normalize(),
		})
	}
	return reqs, msg
}

func (cp *CompiledPolicy) hasUnexpiredRestrictiveRuleForPlane(plane string, now time.Time) bool {
	for _, cr := range cp.rules {
		if cr.rule.ExpiresAt != nil && !now.Before(*cr.rule.ExpiresAt) {
			continue
		}
		if len(cr.planes) > 0 {
			if _, ok := cr.planes[plane]; !ok {
				continue
			}
		}
		if cr.rule.Effect == EffectDeny || cr.rule.Effect == EffectRequireApproval {
			return true
		}
	}
	return false
}

func matchSubjectSpec(c Caller, s SubjectSpec) (matched bool, unknownGroups bool) {
	if s.Any {
		return true, false
	}
	if len(s.Principals) > 0 && c.Principal != "" && matchAnyPattern(s.Principals, c.Principal) {
		return true, false
	}
	if len(s.Subjects) > 0 && c.Subject != "" && matchAnyPattern(s.Subjects, c.Subject) {
		return true, false
	}
	if len(s.Workloads) > 0 && c.Workload != "" && matchAnyPattern(s.Workloads, c.Workload) {
		return true, false
	}
	if len(s.Roles) > 0 && matchAnySlice(s.Roles, c.Roles) {
		return true, false
	}
	if len(s.Scopes) > 0 && matchAnySlice(s.Scopes, c.Scopes) {
		return true, false
	}
	if len(s.Groups) > 0 {
		if !c.GroupsKnown {
			return false, true
		}
		refs := c.EffectiveGroupRefs()
		for _, want := range s.Groups {
			for _, have := range refs {
				if have.ID != want.ID {
					continue
				}
				if want.Source == "" || have.Source == want.Source {
					return true, false
				}
			}
		}
	}
	return false, false
}

func matchTargetSpec(in EvalInput, t TargetSpec, ignoreOperations bool) bool {
	if t.IsZero() {
		return true
	}
	if len(t.AccessPoints) > 0 {
		if in.AccessPoint.ID == "" || !matchAnyPattern(t.AccessPoints, in.AccessPoint.ID) {
			return false
		}
	}
	if len(t.Surfaces) > 0 {
		surfaceID := in.Model.SurfaceID
		if surfaceID == "" {
			surfaceID = in.Surface.ID
		}
		if surfaceID == "" || !matchAnyPattern(t.Surfaces, surfaceID) {
			return false
		}
	}
	if len(t.Providers) > 0 {
		provider := in.Model.Provider
		if provider == "" {
			provider = in.Surface.Provider
		}
		if provider == "" || !matchAnyPattern(t.Providers, provider) {
			return false
		}
	}
	if len(t.Protocols) > 0 {
		protocol := firstNonEmpty(in.Model.Protocol, in.Request.Protocol, in.Surface.Protocol, in.Agent.Protocol)
		if protocol == "" || !matchAnyPattern(t.Protocols, protocol) {
			return false
		}
	}
	if len(t.Operations) > 0 && !ignoreOperations {
		if op := in.operation(); op == "" || !matchAnyPattern(t.Operations, op) {
			return false
		}
	}
	if len(t.Models) > 0 {
		matchedModel := (in.Model.ID != "" && matchAnyPattern(t.Models, in.Model.ID)) ||
			(in.Model.Alias != "" && matchAnyPattern(t.Models, in.Model.Alias))
		if !matchedModel {
			return false
		}
	}
	if len(t.NativeModels) > 0 {
		if in.Model.NativeModel == "" || !matchAnyPattern(t.NativeModels, in.Model.NativeModel) {
			return false
		}
	}
	if len(t.ModelLabels) > 0 {
		if len(in.Model.Labels) == 0 {
			return false
		}
		for k, pats := range t.ModelLabels {
			v, ok := in.Model.Labels[k]
			if !ok || !matchAnyPattern(pats, v) {
				return false
			}
		}
	}
	if len(t.Connections) > 0 {
		if in.Tool.ConnectionID == "" || !matchAnyPattern(t.Connections, in.Tool.ConnectionID) {
			return false
		}
	}
	if len(t.Tools) > 0 {
		if in.Tool.Name == "" || !matchAnyPattern(t.Tools, in.Tool.Name) {
			return false
		}
	}
	if len(t.ToolSets) > 0 {
		if in.Tool.ToolSet == "" || !matchAnyPattern(t.ToolSets, in.Tool.ToolSet) {
			return false
		}
	}
	if len(t.Skills) > 0 {
		matchedSkill := (in.Skill.ID != "" && matchAnyPattern(t.Skills, in.Skill.ID)) ||
			(in.Skill.Name != "" && matchAnyPattern(t.Skills, in.Skill.Name))
		if !matchedSkill {
			return false
		}
	}
	if len(t.Agents) > 0 {
		matchedAgent := (in.Agent.ID != "" && matchAnyPattern(t.Agents, in.Agent.ID)) ||
			(in.Agent.Name != "" && matchAnyPattern(t.Agents, in.Agent.Name))
		if !matchedAgent {
			return false
		}
	}
	return true
}

func matchAnyPattern(patterns []string, value string) bool {
	for _, pat := range patterns {
		if GlobMatch(pat, value) {
			return true
		}
	}
	return false
}

func matchAnySlice(patterns, values []string) bool {
	for _, v := range values {
		if matchAnyPattern(patterns, v) {
			return true
		}
	}
	return false
}

func buildActivation(in EvalInput) (map[string]any, error) {
	callerMap := map[string]any{
		"principal":    in.Caller.Principal,
		"subject":      in.Caller.Subject,
		"kind":         in.Caller.Kind,
		"workload":     in.Caller.Workload,
		"groups_known": in.Caller.GroupsKnown,
		"roles":        nonNilStrings(in.Caller.Roles),
		"scopes":       nonNilStrings(in.Caller.Scopes),
		"auth_method":  in.Caller.AuthMethod,
	}
	if in.Caller.GroupsKnown {
		callerMap["groups"] = nonNilStrings(in.Caller.EffectiveGroupIDs())
		rawRefs := in.Caller.EffectiveGroupRefs()
		refs := make([]map[string]any, 0, len(rawRefs))
		for _, g := range rawRefs {
			refs = append(refs, map[string]any{
				"source": g.Source,
				"id":     g.ID,
			})
		}
		callerMap["group_refs"] = refs
	}

	labels := make(map[string]string, len(in.Model.Labels))
	for k, v := range in.Model.Labels {
		labels[k] = v
	}

	argsMap := map[string]any{}
	if len(bytes.TrimSpace(in.Args)) > 0 {
		if len(in.Args) > MaxArgsBytes {
			return nil, fmt.Errorf("args size %d exceeds max %d", len(in.Args), MaxArgsBytes)
		}
		var parsed any
		if err := json.Unmarshal(in.Args, &parsed); err != nil {
			return nil, fmt.Errorf("invalid args JSON: %w", err)
		}
		if m, ok := parsed.(map[string]any); ok {
			argsMap = m
		}
	}

	apLabels := make(map[string]string, len(in.AccessPoint.Labels))
	for k, v := range in.AccessPoint.Labels {
		apLabels[k] = v
	}

	toolAnnotations := map[string]any{}
	if in.Tool.Annotations.ReadOnlyHint != nil {
		toolAnnotations["read_only_hint"] = *in.Tool.Annotations.ReadOnlyHint
	}
	if in.Tool.Annotations.DestructiveHint != nil {
		toolAnnotations["destructive_hint"] = *in.Tool.Annotations.DestructiveHint
	}
	if in.Tool.Annotations.IdempotentHint != nil {
		toolAnnotations["idempotent_hint"] = *in.Tool.Annotations.IdempotentHint
	}
	if in.Tool.Annotations.OpenWorldHint != nil {
		toolAnnotations["open_world_hint"] = *in.Tool.Annotations.OpenWorldHint
	}

	return map[string]any{
		"caller": callerMap,
		"access_point": map[string]any{
			"id":             in.AccessPoint.ID,
			"group_provider": in.AccessPoint.GroupProvider,
			"labels":         apLabels,
		},
		"request": map[string]any{
			"tenant_id":   in.Request.TenantID,
			"method":      in.Request.Method,
			"path":        in.Request.Path,
			"protocol":    in.Request.Protocol,
			"operation":   in.Request.Operation,
			"alias":       in.Request.Alias,
			"client_kind": in.Request.ClientKind,
			"trace_id":    in.Request.TraceID,
		},
		"model": map[string]any{
			"id":           in.Model.ID,
			"alias":        in.Model.Alias,
			"native_model": in.Model.NativeModel,
			"provider":     in.Model.Provider,
			"protocol":     in.Model.Protocol,
			"operation":    in.Model.Operation,
			"surface_id":   in.Model.SurfaceID,
			"labels":       labels,
		},
		"surface": map[string]any{
			"id":        in.Surface.ID,
			"provider":  in.Surface.Provider,
			"protocol":  in.Surface.Protocol,
			"origin":    in.Surface.Origin,
			"location":  in.Surface.Location,
			"publisher": in.Surface.Publisher,
		},
		"tool": map[string]any{
			"connection_id": in.Tool.ConnectionID,
			"name":          in.Tool.Name,
			"title":         in.Tool.Title,
			"tool_set":      in.Tool.ToolSet,
			"annotations":   toolAnnotations,
		},
		"args": argsMap,
		"skill": map[string]any{
			"id":         in.Skill.ID,
			"name":       in.Skill.Name,
			"owner":      in.Skill.Owner,
			"tenant_id":  in.Skill.TenantID,
			"visibility": in.Skill.Visibility,
			"scope":      in.Skill.Scope,
			"tags":       nonNilStrings(in.Skill.Tags),
			"trust":      trustActivationMap(in.Skill.Trust),
		},
		"agent": map[string]any{
			"id":         in.Agent.ID,
			"name":       in.Agent.Name,
			"owner":      in.Agent.Owner,
			"tenant_id":  in.Agent.TenantID,
			"visibility": in.Agent.Visibility,
			"protocol":   in.Agent.Protocol,
			"skills":     nonNilStrings(in.Agent.Skills),
			"trust":      trustActivationMap(in.Agent.Trust),
		},
		"memory": map[string]any{
			"namespace":  in.Memory.Namespace,
			"key":        in.Memory.Key,
			"operation":  in.Memory.Operation,
			"visibility": in.Memory.Visibility,
			"tags":       nonNilStrings(in.Memory.Tags),
		},
		"trust": trustActivationMap(in.EffectiveTrust()),
	}, nil
}

func trustActivationMap(t TrustFacts) map[string]any {
	tier := strings.TrimSpace(t.Tier)
	if tier == "" {
		tier = "unverified"
	}
	m := map[string]any{
		"available":                     t.Available,
		"verified":                      t.Verified,
		"tier":                          tier,
		"digest":                        t.Digest,
		"attested":                      t.Attested,
		"quarantined":                   t.Quarantined,
		"has_metrics":                   t.HasMetrics,
		"deduplicated_uses":             t.DeduplicatedUses,
		"distinct_principals":           t.DistinctPrincipals,
		"distinct_non_owner_principals": t.DistinctNonOwnerPrincipals,
	}
	if t.Score != nil {
		m["score"] = *t.Score
	}
	if t.TrustScore != nil {
		m["trust_score"] = *t.TrustScore
	}
	if t.SuccessRate != nil {
		m["success_rate"] = *t.SuccessRate
	}
	if t.WilsonLowerBound != nil {
		m["wilson_lower_bound"] = *t.WilsonLowerBound
	}
	if t.DistinctGroups != nil {
		m["distinct_groups"] = *t.DistinctGroups
	}
	return m
}

func sliceToSet(items []string) map[string]struct{} {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(items))
	for _, s := range items {
		out[s] = struct{}{}
	}
	return out
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return in
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
