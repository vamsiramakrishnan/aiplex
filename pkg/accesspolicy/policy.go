// Package accesspolicy implements tenant-scoped, fail-closed, multi-plane
// access policies across models, tools, skills, and agents.
package accesspolicy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
)

const (
	// Kind is the control-plane resource kind for access policies.
	Kind = "access-policy"

	// Enforcement planes.
	PlaneModel = "model"
	PlaneTool  = "tool"
	PlaneSkill = "skill"
	PlaneAgent = "agent"

	// Policy attachment scopes, ordered broadest to narrowest.
	ScopeTenant         = "tenant"
	ScopeAccessPoint    = "access_point"
	ScopeModelSurface   = "model_surface"
	ScopeToolConnection = "tool_connection"

	// Enforcement modes.
	ModeEnforce = "enforce"
	ModeAudit   = "audit"

	// Rule effects and policy defaults.
	EffectAllow = "allow"
	EffectDeny  = "deny"

	// Evaluation decisions.
	DecisionAllow = "allow"
	DecisionDeny  = "deny"

	// Evaluation classes.
	ClassDefault       = "default"
	ClassExplicitAllow = "explicit_allow"
	ClassExplicitDeny  = "explicit_deny"
	ClassEvalError     = "eval_error"

	// Standardized evaluation reasons.
	ReasonGroupsUnknown   = "groups_unknown"
	ReasonDeniedByPolicy  = "denied_by_policy"
	ReasonAllowedByPolicy = "allowed_by_policy"
	ReasonDefaultAllow    = "default_allow"
	ReasonDefaultDeny     = "default_deny"
	ReasonEvalError       = "eval_error"
	ReasonExpired         = "expired"
	ReasonNotApplicable   = "not_applicable"

	// Bounded validation and evaluation limits.
	MaxRules            = 64
	MaxRulesPerScope    = 64
	MaxExpressionBytes  = 1024
	MaxASTNodes         = 256
	MaxEvalCost         = 10_000
	MaxMessageBytes     = 200
	MaxDescriptionBytes = 500
	MaxReasonBytes      = 64
	MaxPatternBytes     = 256
	MaxSelectorItems    = 128
	MaxLabelKeys        = 32
	MaxLabelKeyBytes    = 64
	MaxHelperString     = 8192
	MaxArgsBytes        = 64 << 10
)

var (
	// ErrInvalidPolicy indicates a policy failed structural or CEL validation.
	ErrInvalidPolicy = errors.New("invalid access policy")

	// ErrInvalidExpression indicates a CEL rule expression failed compilation or AST bounds.
	ErrInvalidExpression = errors.New("invalid access policy expression")

	ruleIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// GroupRef identifies a verified caller group membership qualified by identity source.
// When Source is empty in a rule selector, ID matches verified groups from any source;
// when Source is non-empty, both Source and ID must match exactly.
type GroupRef struct {
	Source string `json:"source,omitempty" yaml:"source,omitempty"`
	ID     string `json:"id" yaml:"id"`
}

// Scope pins where in the tenant -> access_point -> surface/connection hierarchy a policy applies.
type Scope struct {
	Kind string `json:"kind" yaml:"kind"`
	ID   string `json:"id,omitempty" yaml:"id,omitempty"`
}

// SubjectSpec selects which callers a policy or rule matches.
type SubjectSpec struct {
	Any        bool       `json:"any,omitempty" yaml:"any,omitempty"`
	Principals []string   `json:"principals,omitempty" yaml:"principals,omitempty"`
	Subjects   []string   `json:"subjects,omitempty" yaml:"subjects,omitempty"`
	Groups     []GroupRef `json:"groups,omitempty" yaml:"groups,omitempty"`
	Roles      []string   `json:"roles,omitempty" yaml:"roles,omitempty"`
	Workloads  []string   `json:"workloads,omitempty" yaml:"workloads,omitempty"`
	Scopes     []string   `json:"scopes,omitempty" yaml:"scopes,omitempty"`
}

// IsZero reports whether no subject selector is set.
func (s SubjectSpec) IsZero() bool {
	return !s.Any &&
		len(s.Principals) == 0 &&
		len(s.Subjects) == 0 &&
		len(s.Groups) == 0 &&
		len(s.Roles) == 0 &&
		len(s.Workloads) == 0 &&
		len(s.Scopes) == 0
}

// UsesGroups reports whether the subject selector depends on verified group membership.
func (s SubjectSpec) UsesGroups() bool {
	return len(s.Groups) > 0
}

// TargetSpec selects which models, surfaces, providers, tools, skills, or agents a rule matches.
type TargetSpec struct {
	Any          bool                `json:"any,omitempty" yaml:"any,omitempty"`
	Models       []string            `json:"models,omitempty" yaml:"models,omitempty"`
	NativeModels []string            `json:"native_models,omitempty" yaml:"native_models,omitempty"`
	Providers    []string            `json:"providers,omitempty" yaml:"providers,omitempty"`
	Surfaces     []string            `json:"surfaces,omitempty" yaml:"surfaces,omitempty"`
	Protocols    []string            `json:"protocols,omitempty" yaml:"protocols,omitempty"`
	Operations   []string            `json:"operations,omitempty" yaml:"operations,omitempty"`
	ModelLabels  map[string][]string `json:"model_labels,omitempty" yaml:"model_labels,omitempty"`
	Connections  []string            `json:"connections,omitempty" yaml:"connections,omitempty"`
	Tools        []string            `json:"tools,omitempty" yaml:"tools,omitempty"`
	ToolSets     []string            `json:"tool_sets,omitempty" yaml:"tool_sets,omitempty"`
	Skills       []string            `json:"skills,omitempty" yaml:"skills,omitempty"`
	Agents       []string            `json:"agents,omitempty" yaml:"agents,omitempty"`
	AccessPoints []string            `json:"access_points,omitempty" yaml:"access_points,omitempty"`
}

// IsZero reports whether no target selector is set.
func (t TargetSpec) IsZero() bool {
	return !t.Any &&
		len(t.Models) == 0 &&
		len(t.NativeModels) == 0 &&
		len(t.Providers) == 0 &&
		len(t.Surfaces) == 0 &&
		len(t.Protocols) == 0 &&
		len(t.Operations) == 0 &&
		len(t.ModelLabels) == 0 &&
		len(t.Connections) == 0 &&
		len(t.Tools) == 0 &&
		len(t.ToolSets) == 0 &&
		len(t.Skills) == 0 &&
		len(t.Agents) == 0 &&
		len(t.AccessPoints) == 0
}

// Rule is a single structured + optional CEL rule inside a Policy.
type Rule struct {
	ID          string       `json:"id" yaml:"id"`
	Description string       `json:"description,omitempty" yaml:"description,omitempty"`
	Planes      []string     `json:"planes,omitempty" yaml:"planes,omitempty"`
	Effect      string       `json:"effect" yaml:"effect"`
	Subjects    SubjectSpec  `json:"subjects,omitempty" yaml:"subjects,omitempty"`
	Except      *SubjectSpec `json:"except,omitempty" yaml:"except,omitempty"`
	Targets     TargetSpec   `json:"targets,omitempty" yaml:"targets,omitempty"`
	When        string       `json:"when,omitempty" yaml:"when,omitempty"`
	Message     string       `json:"message,omitempty" yaml:"message,omitempty"`
	ExpiresAt   *time.Time   `json:"expires_at,omitempty" yaml:"expires_at,omitempty"`
}

// Policy defines a tenant-scoped, fail-closed access policy document.
type Policy struct {
	ID            string       `json:"id,omitempty" yaml:"id,omitempty"`
	Description   string       `json:"description,omitempty" yaml:"description,omitempty"`
	Scope         Scope        `json:"scope" yaml:"scope"`
	Planes        []string     `json:"planes,omitempty" yaml:"planes,omitempty"`
	Mode          string       `json:"mode" yaml:"mode"`
	DefaultEffect string       `json:"default_effect,omitempty" yaml:"default_effect,omitempty"`
	Subjects      *SubjectSpec `json:"subjects,omitempty" yaml:"subjects,omitempty"`
	Rules         []Rule       `json:"rules,omitempty" yaml:"rules,omitempty"`
	ExpiresAt     *time.Time   `json:"expires_at,omitempty" yaml:"expires_at,omitempty"`
}

// EffectiveDefault returns EffectDeny when DefaultEffect is EffectDeny, and EffectAllow otherwise.
func (p Policy) EffectiveDefault() string {
	if p.DefaultEffect == EffectDeny {
		return EffectDeny
	}
	return EffectAllow
}

// ValidPlane reports whether plane is a supported enforcement plane.
func ValidPlane(plane string) bool {
	switch plane {
	case PlaneModel, PlaneTool, PlaneSkill, PlaneAgent:
		return true
	default:
		return false
	}
}

// ValidScopeKind reports whether kind is a supported policy attachment scope.
func ValidScopeKind(kind string) bool {
	switch kind {
	case ScopeTenant, ScopeAccessPoint, ScopeModelSurface, ScopeToolConnection:
		return true
	default:
		return false
	}
}

// ScopeRank orders attachment scopes monotonically from broadest (0) to narrowest (2).
func ScopeRank(kind string) int {
	switch kind {
	case ScopeTenant:
		return 0
	case ScopeAccessPoint:
		return 1
	case ScopeModelSurface, ScopeToolConnection:
		return 2
	default:
		return 99
	}
}

// ValidRuleID reports whether id matches the bounded rule identifier format.
func ValidRuleID(id string) bool {
	return ruleIDPattern.MatchString(id)
}

// DecodePolicy strictly decodes JSON bytes into a Policy, validates all fields, and compiles expressions.
func DecodePolicy(raw []byte) (Policy, error) {
	p, _, err := CompileRawPolicy(raw)
	return p, err
}

// CompileRawPolicy strictly decodes JSON bytes into a Policy, validates all fields, and returns both Policy and *CompiledPolicy.
func CompileRawPolicy(raw []byte) (Policy, *CompiledPolicy, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return Policy{}, nil, fmt.Errorf("%w: empty policy payload", ErrInvalidPolicy)
	}
	var p Policy
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Policy{}, nil, fmt.Errorf("%w: %v", ErrInvalidPolicy, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return Policy{}, nil, fmt.Errorf("%w: unexpected trailing JSON token", ErrInvalidPolicy)
	}
	cp, err := CompilePolicy(p)
	if err != nil {
		return Policy{}, nil, err
	}
	return p, cp, nil
}

// Validate checks structural bounds, enums, scope invariants, and printable fields on p.
func (p Policy) Validate() error {
	if p.ID != "" && !ruleIDPattern.MatchString(p.ID) {
		return fmt.Errorf("%w: policy id %q must match %s", ErrInvalidPolicy, p.ID, ruleIDPattern.String())
	}
	if len(p.Description) > MaxDescriptionBytes || !printable(p.Description) {
		return fmt.Errorf("%w: policy description must be printable UTF-8 within %d bytes", ErrInvalidPolicy, MaxDescriptionBytes)
	}
	if err := validateScope(p.Scope); err != nil {
		return err
	}
	policyPlanes, err := validatePlanes("policy", p.Planes)
	if err != nil {
		return err
	}
	if p.Mode != ModeEnforce && p.Mode != ModeAudit {
		return fmt.Errorf("%w: mode %q must be %q or %q", ErrInvalidPolicy, p.Mode, ModeEnforce, ModeAudit)
	}
	if p.DefaultEffect != "" && p.DefaultEffect != EffectAllow && p.DefaultEffect != EffectDeny {
		return fmt.Errorf("%w: default_effect %q must be %q or %q", ErrInvalidPolicy, p.DefaultEffect, EffectAllow, EffectDeny)
	}
	hasPolicySubjects := false
	if p.Subjects != nil {
		if err := validateSubjectSpec("policy.subjects", *p.Subjects); err != nil {
			return err
		}
		if p.Subjects.IsZero() {
			return fmt.Errorf("%w: policy.subjects when present must set at least one selector", ErrInvalidPolicy)
		}
		hasPolicySubjects = true
	}
	if len(p.Rules) > MaxRules {
		return fmt.Errorf("%w: rules count %d exceeds max %d", ErrInvalidPolicy, len(p.Rules), MaxRules)
	}
	if len(p.Rules) == 0 && p.DefaultEffect != EffectDeny {
		return fmt.Errorf("%w: policy with no rules must set default_effect %q", ErrInvalidPolicy, EffectDeny)
	}

	seenIDs := make(map[string]struct{}, len(p.Rules))
	for i, r := range p.Rules {
		if !ruleIDPattern.MatchString(r.ID) {
			return fmt.Errorf("%w: rule[%d].id %q must match %s", ErrInvalidPolicy, i, r.ID, ruleIDPattern.String())
		}
		if _, dup := seenIDs[r.ID]; dup {
			return fmt.Errorf("%w: duplicate rule id %q", ErrInvalidPolicy, r.ID)
		}
		seenIDs[r.ID] = struct{}{}
		if len(r.Description) > MaxDescriptionBytes || !printable(r.Description) {
			return fmt.Errorf("%w: rule %q description must be printable UTF-8 within %d bytes", ErrInvalidPolicy, r.ID, MaxDescriptionBytes)
		}
		if r.Effect != EffectAllow && r.Effect != EffectDeny {
			return fmt.Errorf("%w: rule %q effect %q must be %q or %q", ErrInvalidPolicy, r.ID, r.Effect, EffectAllow, EffectDeny)
		}
		if r.Effect == EffectAllow && p.EffectiveDefault() != EffectDeny {
			return fmt.Errorf("%w: rule %q has effect %q which requires policy default_effect %q", ErrInvalidPolicy, r.ID, EffectAllow, EffectDeny)
		}
		rulePlanes, err := validatePlanes("rule "+r.ID, r.Planes)
		if err != nil {
			return err
		}
		if len(policyPlanes) > 0 && len(rulePlanes) > 0 {
			for plane := range rulePlanes {
				if _, ok := policyPlanes[plane]; !ok {
					return fmt.Errorf("%w: rule %q plane %q is outside policy planes", ErrInvalidPolicy, r.ID, plane)
				}
			}
		}
		if r.Targets.Any && len(policyPlanes) == 0 && len(rulePlanes) == 0 {
			return fmt.Errorf("%w: rule %q uses targets.any without explicit policy or rule planes", ErrInvalidPolicy, r.ID)
		}
		if err := validateSubjectSpec("rule "+r.ID+".subjects", r.Subjects); err != nil {
			return err
		}
		if r.Subjects.IsZero() && !hasPolicySubjects && strings.TrimSpace(r.When) == "" {
			return fmt.Errorf("%w: rule %q must specify subjects, policy subjects, or a when expression", ErrInvalidPolicy, r.ID)
		}
		if r.Except != nil {
			if err := validateSubjectSpec("rule "+r.ID+".except", *r.Except); err != nil {
				return err
			}
			if r.Except.IsZero() {
				return fmt.Errorf("%w: rule %q except must set at least one selector", ErrInvalidPolicy, r.ID)
			}
			if r.Except.Any {
				return fmt.Errorf("%w: rule %q except cannot set any=true", ErrInvalidPolicy, r.ID)
			}
		}
		if err := validateTargetSpec("rule "+r.ID+".targets", r.Targets); err != nil {
			return err
		}
		if r.Targets.IsZero() && strings.TrimSpace(r.When) == "" {
			return fmt.Errorf("%w: rule %q must specify targets or a when expression", ErrInvalidPolicy, r.ID)
		}
		if len(r.When) > MaxExpressionBytes || !printable(r.When) {
			return fmt.Errorf("%w: rule %q when expression must be printable UTF-8 within %d bytes", ErrInvalidExpression, r.ID, MaxExpressionBytes)
		}
		if r.When != "" && strings.TrimSpace(r.When) == "" {
			return fmt.Errorf("%w: rule %q when expression cannot be whitespace only", ErrInvalidExpression, r.ID)
		}
		if len(r.Message) > MaxMessageBytes || !printable(r.Message) {
			return fmt.Errorf("%w: rule %q message must be printable UTF-8 within %d bytes", ErrInvalidPolicy, r.ID, MaxMessageBytes)
		}
	}
	return nil
}

func validateScope(s Scope) error {
	if !ValidScopeKind(s.Kind) {
		return fmt.Errorf("%w: scope kind %q invalid", ErrInvalidPolicy, s.Kind)
	}
	if s.Kind == ScopeTenant {
		if s.ID != "" {
			return fmt.Errorf("%w: tenant scope must not specify scope id %q", ErrInvalidPolicy, s.ID)
		}
		return nil
	}
	if err := validatePattern("scope.id", s.ID); err != nil {
		return err
	}
	if strings.ContainsAny(s.ID, " \t\r\n/") {
		return fmt.Errorf("%w: scope id %q must not contain whitespace or '/'", ErrInvalidPolicy, s.ID)
	}
	return nil
}

func validatePlanes(context string, planes []string) (map[string]struct{}, error) {
	if len(planes) == 0 {
		return nil, nil
	}
	out := make(map[string]struct{}, len(planes))
	for _, pl := range planes {
		if !ValidPlane(pl) {
			return nil, fmt.Errorf("%w: %s invalid plane %q", ErrInvalidPolicy, context, pl)
		}
		if _, dup := out[pl]; dup {
			return nil, fmt.Errorf("%w: %s duplicate plane %q", ErrInvalidPolicy, context, pl)
		}
		out[pl] = struct{}{}
	}
	return out, nil
}

func validateSubjectSpec(context string, s SubjectSpec) error {
	for field, list := range map[string][]string{
		context + ".principals": s.Principals,
		context + ".subjects":   s.Subjects,
		context + ".roles":      s.Roles,
		context + ".workloads":  s.Workloads,
		context + ".scopes":     s.Scopes,
	} {
		if err := validatePatternSlice(field, list); err != nil {
			return err
		}
	}
	if len(s.Groups) > MaxSelectorItems {
		return fmt.Errorf("%w: %s.groups length %d exceeds max %d", ErrInvalidPolicy, context, len(s.Groups), MaxSelectorItems)
	}
	for i, g := range s.Groups {
		if err := validatePattern(fmt.Sprintf("%s.groups[%d].id", context, i), g.ID); err != nil {
			return err
		}
		if g.Source != "" {
			if err := validatePattern(fmt.Sprintf("%s.groups[%d].source", context, i), g.Source); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateTargetSpec(context string, t TargetSpec) error {
	for field, list := range map[string][]string{
		context + ".models":        t.Models,
		context + ".native_models": t.NativeModels,
		context + ".providers":     t.Providers,
		context + ".surfaces":      t.Surfaces,
		context + ".protocols":     t.Protocols,
		context + ".operations":    t.Operations,
		context + ".connections":   t.Connections,
		context + ".tools":         t.Tools,
		context + ".tool_sets":     t.ToolSets,
		context + ".skills":        t.Skills,
		context + ".agents":        t.Agents,
		context + ".access_points": t.AccessPoints,
	} {
		if err := validatePatternSlice(field, list); err != nil {
			return err
		}
	}
	if len(t.ModelLabels) > MaxLabelKeys {
		return fmt.Errorf("%w: %s.model_labels key count %d exceeds max %d", ErrInvalidPolicy, context, len(t.ModelLabels), MaxLabelKeys)
	}
	for k, vals := range t.ModelLabels {
		if k == "" || len(k) > MaxLabelKeyBytes || !printable(k) || strings.ContainsAny(k, " \t\r\n") {
			return fmt.Errorf("%w: %s.model_labels key %q invalid", ErrInvalidPolicy, context, k)
		}
		if len(vals) == 0 {
			return fmt.Errorf("%w: %s.model_labels[%q] must not be empty", ErrInvalidPolicy, context, k)
		}
		if err := validatePatternSlice(fmt.Sprintf("%s.model_labels[%q]", context, k), vals); err != nil {
			return err
		}
	}
	return nil
}

func validatePatternSlice(field string, list []string) error {
	if len(list) > MaxSelectorItems {
		return fmt.Errorf("%w: %s length %d exceeds max %d", ErrInvalidPolicy, field, len(list), MaxSelectorItems)
	}
	for i, v := range list {
		if err := validatePattern(fmt.Sprintf("%s[%d]", field, i), v); err != nil {
			return err
		}
	}
	return nil
}

func validatePattern(field, value string) error {
	if value == "" {
		return fmt.Errorf("%w: %s must not be empty", ErrInvalidPolicy, field)
	}
	if len(value) > MaxPatternBytes {
		return fmt.Errorf("%w: %s exceeds max %d bytes", ErrInvalidPolicy, field, MaxPatternBytes)
	}
	if !printable(value) {
		return fmt.Errorf("%w: %s contains non-printable characters", ErrInvalidPolicy, field)
	}
	return nil
}

func printable(s string) bool {
	for _, r := range s {
		if r == unicode.ReplacementChar {
			return false
		}
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
