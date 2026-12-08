package accesspolicy

import (
	"fmt"
	"slices"
	"strings"
)

// LegacyToolRule mirrors the legacy pkg/toolpolicy.Rule shape without importing
// pkg/toolpolicy (which already imports pkg/accesspolicy), preventing import cycles.
type LegacyToolRule struct {
	ID          string `json:"id" yaml:"id"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	When        string `json:"when" yaml:"when"`
	Effect      string `json:"effect" yaml:"effect"`
	Message     string `json:"message,omitempty" yaml:"message,omitempty"`
}

// LegacyToolPolicySpec mirrors legacy connection-level tool policy fields.
type LegacyToolPolicySpec struct {
	Allow    []string         `json:"allow,omitempty" yaml:"allow,omitempty"`
	Deny     []string         `json:"deny,omitempty" yaml:"deny,omitempty"`
	ReadOnly bool             `json:"read_only,omitempty" yaml:"read_only,omitempty"`
	Rules    []LegacyToolRule `json:"rules,omitempty" yaml:"rules,omitempty"`
}

// MigrationResult holds converted access policies and any non-fatal migration warnings.
type MigrationResult struct {
	Policies []Policy `json:"policies" yaml:"policies"`
	Warnings []string `json:"warnings,omitempty" yaml:"warnings,omitempty"`
}

var legacyExprReplacements = []struct {
	from    string
	to      string
	warning string
}{
	{
		from: "tool.annotations.read_only",
		to:   "tool.annotations.read_only_hint",
	},
	{
		from: "tool.annotations.destructive",
		to:   "tool.annotations.destructive_hint",
	},
	{
		from: "tool.annotations.idempotent",
		to:   "tool.annotations.idempotent_hint",
	},
	{
		from: "tool.annotations.open_world",
		to:   "tool.annotations.open_world_hint",
	},
	{
		from: "tool.connection",
		to:   "tool.connection_id",
	},
	{
		from: "caller.agent",
		to:   "caller.workload",
	},
	{
		from:    "caller.client",
		to:      "request.client_kind",
		warning: "rewrote caller.client to request.client_kind; verify client identifier mapping matches runtime headers",
	},
}

const requestTimeWarning = "expression references request.time which has no direct access-policy CEL equivalent; migrate time windows to expires_at or review manually"

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentCont(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

// RewriteLegacyToolExpr translates legacy pkg/toolpolicy CEL field paths outside
// string literals to pkg/accesspolicy CEL field paths and returns any warnings.
func RewriteLegacyToolExpr(expr string) (string, []string) {
	if expr == "" {
		return "", nil
	}
	var out strings.Builder
	out.Grow(len(expr) + 16)
	var warnings []string
	addWarn := func(w string) {
		if w != "" && !slices.Contains(warnings, w) {
			warnings = append(warnings, w)
		}
	}

	i := 0
	for i < len(expr) {
		// Handle raw/bytes prefixed or plain CEL string literals ('...', "...", '''...''', """...""").
		rawPrefix := false
		quoteIdx := -1
		if expr[i] == '\'' || expr[i] == '"' {
			quoteIdx = i
		} else if i+1 < len(expr) && (i == 0 || (!isIdentCont(expr[i-1]) && expr[i-1] != '.')) {
			c0 := expr[i]
			if (c0 == 'r' || c0 == 'R' || c0 == 'b' || c0 == 'B') && (expr[i+1] == '\'' || expr[i+1] == '"') {
				rawPrefix = c0 == 'r' || c0 == 'R'
				quoteIdx = i + 1
			} else if i+2 < len(expr) {
				c1 := expr[i+1]
				if ((c0 == 'r' || c0 == 'R') && (c1 == 'b' || c1 == 'B')) || ((c0 == 'b' || c0 == 'B') && (c1 == 'r' || c1 == 'R')) {
					if expr[i+2] == '\'' || expr[i+2] == '"' {
						rawPrefix = true
						quoteIdx = i + 2
					}
				}
			}
		}

		if quoteIdx >= 0 {
			q := expr[quoteIdx]
			triple := quoteIdx+2 < len(expr) && expr[quoteIdx+1] == q && expr[quoteIdx+2] == q
			start := i
			if triple {
				i = quoteIdx + 3
				for i < len(expr) {
					if !rawPrefix && expr[i] == '\\' && i+1 < len(expr) {
						i += 2
						continue
					}
					if i+2 < len(expr) && expr[i] == q && expr[i+1] == q && expr[i+2] == q {
						i += 3
						break
					}
					i++
				}
			} else {
				i = quoteIdx + 1
				for i < len(expr) {
					if !rawPrefix && expr[i] == '\\' && i+1 < len(expr) {
						i += 2
						continue
					}
					if expr[i] == q {
						i++
						break
					}
					i++
				}
			}
			out.WriteString(expr[start:i])
			continue
		}

		// Handle dotted identifier chain outside quotes.
		if isIdentStart(expr[i]) && (i == 0 || (!isIdentCont(expr[i-1]) && expr[i-1] != '.')) {
			end := i + 1
			for end < len(expr) && isIdentCont(expr[end]) {
				end++
			}
			for end+1 < len(expr) && expr[end] == '.' && isIdentStart(expr[end+1]) {
				end += 2
				for end < len(expr) && isIdentCont(expr[end]) {
					end++
				}
			}
			ident := expr[i:end]
			if ident == "request.time" || strings.HasPrefix(ident, "request.time.") {
				addWarn(requestTimeWarning)
				out.WriteString(ident)
				i = end
				continue
			}
			rewritten := ident
			for _, rep := range legacyExprReplacements {
				if ident == rep.from {
					rewritten = rep.to
					addWarn(rep.warning)
					break
				}
				if strings.HasPrefix(ident, rep.from+".") {
					rewritten = rep.to + ident[len(rep.from):]
					addWarn(rep.warning)
					break
				}
			}
			out.WriteString(rewritten)
			i = end
			continue
		}

		out.WriteByte(expr[i])
		i++
	}
	return out.String(), warnings
}

func sanitizeMigrationID(raw, fallback string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "._-")
	if s == "" {
		s = fallback
	}
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "._-")
	}
	if s == "" || !ruleIDPattern.MatchString(s) {
		return fallback
	}
	return s
}

type ruleIDAllocator struct {
	used map[string]int
}

func (a *ruleIDAllocator) next(raw, fallback string) string {
	if a.used == nil {
		a.used = make(map[string]int)
	}
	base := sanitizeMigrationID(raw, fallback)
	if a.used[base] == 0 {
		a.used[base] = 1
		return base
	}
	n := a.used[base] + 1
	for {
		suffix := fmt.Sprintf("-%d", n)
		prefix := base
		if len(prefix)+len(suffix) > 64 {
			prefix = strings.TrimRight(prefix[:64-len(suffix)], "._-")
			if prefix == "" {
				prefix = fallback
			}
		}
		candidate := prefix + suffix
		if a.used[candidate] == 0 {
			a.used[base] = n
			a.used[candidate] = 1
			return candidate
		}
		n++
	}
}

func compileMigratedPolicy(p Policy, warnings []string) (MigrationResult, error) {
	res := MigrationResult{
		Policies: []Policy{p},
		Warnings: warnings,
	}
	if _, err := CompilePolicy(p); err != nil {
		if slices.Contains(warnings, requestTimeWarning) {
			return res, fmt.Errorf("compile migrated policy %q: %s: %w", p.ID, requestTimeWarning, err)
		}
		return res, fmt.Errorf("compile migrated policy %q: %w", p.ID, err)
	}
	return res, nil
}

func appendUniqueWarnings(dst []string, add ...string) []string {
	for _, w := range add {
		if w != "" && !slices.Contains(dst, w) {
			dst = append(dst, w)
		}
	}
	return dst
}

// MigrateToolConnectionPolicy converts a legacy connection-level tool policy into a validated tool_connection access policy.
func MigrateToolConnectionPolicy(connectionID string, spec LegacyToolPolicySpec) (MigrationResult, error) {
	connectionID = strings.TrimSpace(connectionID)
	if connectionID == "" {
		return MigrationResult{}, fmt.Errorf("%w: connection ID is required", ErrInvalidPolicy)
	}
	if len(spec.Deny) == 0 && len(spec.Allow) == 0 && !spec.ReadOnly && len(spec.Rules) == 0 {
		return MigrationResult{}, nil
	}

	var (
		rules        []Rule
		warnings     []string
		ids          ruleIDAllocator
		hasAllowRule bool
	)
	defaultEffect := EffectAllow
	if len(spec.Allow) > 0 {
		defaultEffect = EffectDeny
	}
	for _, r := range spec.Rules {
		if r.Effect == EffectAllow {
			hasAllowRule = true
			defaultEffect = EffectDeny
		} else if r.Effect != EffectDeny {
			return MigrationResult{}, fmt.Errorf("%w: legacy rule %q invalid effect %q", ErrInvalidPolicy, r.ID, r.Effect)
		}
	}
	if len(spec.Allow) > 0 && hasAllowRule {
		warnings = appendUniqueWarnings(warnings, fmt.Sprintf("connection %q combines tools.allow with allow CEL rules; verify combined allowlist semantics because matching any allow rule permits a tool", connectionID))
	}

	if len(spec.Deny) > 0 {
		rules = append(rules, Rule{
			ID:          ids.next("deny-tools", "deny-tools"),
			Description: "Migrated connection tool denylist",
			Planes:      []string{PlaneTool},
			Effect:      EffectDeny,
			Subjects:    SubjectSpec{Any: true},
			Targets:     TargetSpec{Tools: slices.Clone(spec.Deny)},
			Message:     "tool denied by migrated connection policy",
		})
	}
	if spec.ReadOnly {
		rules = append(rules, Rule{
			ID:          ids.next("require-read-only", "require-read-only"),
			Description: "Migrated connection read_only requirement",
			Planes:      []string{PlaneTool},
			Effect:      EffectDeny,
			Subjects:    SubjectSpec{Any: true},
			Targets:     TargetSpec{Any: true},
			When:        "!tool.annotations.read_only_hint",
			Message:     "tool connection is read-only",
		})
	}
	if len(spec.Allow) > 0 {
		rules = append(rules, Rule{
			ID:          ids.next("allow-tools", "allow-tools"),
			Description: "Migrated connection tool allowlist",
			Planes:      []string{PlaneTool},
			Effect:      EffectAllow,
			Subjects:    SubjectSpec{Any: true},
			Targets:     TargetSpec{Tools: slices.Clone(spec.Allow)},
		})
	}
	for _, r := range spec.Rules {
		rewritten, w := RewriteLegacyToolExpr(r.When)
		warnings = appendUniqueWarnings(warnings, w...)
		rules = append(rules, Rule{
			ID:          ids.next(r.ID, "rule"),
			Description: r.Description,
			Planes:      []string{PlaneTool},
			Effect:      r.Effect,
			Subjects:    SubjectSpec{Any: true},
			Targets:     TargetSpec{Any: true},
			When:        rewritten,
			Message:     r.Message,
		})
	}

	p := Policy{
		ID:            sanitizeMigrationID("migrated-tool-conn-"+connectionID, "migrated-tool-conn"),
		Description:   fmt.Sprintf("Migrated tool policy for connection %q", connectionID),
		Scope:         Scope{Kind: ScopeToolConnection, ID: connectionID},
		Planes:        []string{PlaneTool},
		Mode:          ModeEnforce,
		DefaultEffect: defaultEffect,
		Rules:         rules,
	}
	return compileMigratedPolicy(p, warnings)
}

// MigrateAccessPointRules converts legacy access-point skill or agent rules into a validated access_point policy.
func MigrateAccessPointRules(apID, plane string, legacyRules []LegacyToolRule) (MigrationResult, error) {
	apID = strings.TrimSpace(apID)
	if apID == "" {
		return MigrationResult{}, fmt.Errorf("%w: access point ID is required", ErrInvalidPolicy)
	}
	if !ValidPlane(plane) {
		return MigrationResult{}, fmt.Errorf("%w: invalid plane %q", ErrInvalidPolicy, plane)
	}
	if len(legacyRules) == 0 {
		return MigrationResult{}, nil
	}

	var (
		rules    []Rule
		warnings []string
		ids      ruleIDAllocator
	)
	defaultEffect := EffectAllow
	for _, r := range legacyRules {
		if r.Effect == EffectAllow {
			defaultEffect = EffectDeny
		} else if r.Effect != EffectDeny {
			return MigrationResult{}, fmt.Errorf("%w: legacy rule %q invalid effect %q", ErrInvalidPolicy, r.ID, r.Effect)
		}
	}
	for _, r := range legacyRules {
		rewritten, w := RewriteLegacyToolExpr(r.When)
		warnings = appendUniqueWarnings(warnings, w...)
		rules = append(rules, Rule{
			ID:          ids.next(r.ID, "rule"),
			Description: r.Description,
			Planes:      []string{plane},
			Effect:      r.Effect,
			Subjects:    SubjectSpec{Any: true},
			Targets:     TargetSpec{Any: true},
			When:        rewritten,
			Message:     r.Message,
		})
	}

	p := Policy{
		ID:            sanitizeMigrationID("migrated-ap-"+apID+"-"+plane, "migrated-ap"),
		Description:   fmt.Sprintf("Migrated %s rules for access point %q", plane, apID),
		Scope:         Scope{Kind: ScopeAccessPoint, ID: apID},
		Planes:        []string{plane},
		Mode:          ModeEnforce,
		DefaultEffect: defaultEffect,
		Rules:         rules,
	}
	return compileMigratedPolicy(p, warnings)
}

// MigrateAccessPointToolRules converts an access-point tool attachment (expose list + tool rules) into an access_point policy.
func MigrateAccessPointToolRules(apID, connectionRef string, expose []string, legacyRules []LegacyToolRule) (MigrationResult, error) {
	apID = strings.TrimSpace(apID)
	connectionRef = strings.TrimSpace(connectionRef)
	if apID == "" || connectionRef == "" {
		return MigrationResult{}, fmt.Errorf("%w: access point ID and connection reference are required", ErrInvalidPolicy)
	}
	if len(expose) == 0 && len(legacyRules) == 0 {
		return MigrationResult{}, nil
	}

	var (
		rules        []Rule
		warnings     []string
		ids          ruleIDAllocator
		hasAllowRule bool
	)
	defaultEffect := EffectAllow
	if len(expose) > 0 {
		defaultEffect = EffectDeny
	}
	for _, r := range legacyRules {
		if r.Effect == EffectAllow {
			hasAllowRule = true
			defaultEffect = EffectDeny
		} else if r.Effect != EffectDeny {
			return MigrationResult{}, fmt.Errorf("%w: legacy rule %q invalid effect %q", ErrInvalidPolicy, r.ID, r.Effect)
		}
	}

	if len(expose) > 0 && !hasAllowRule {
		rules = append(rules, Rule{
			ID:          ids.next("allow-exposed-tools", "allow-exposed-tools"),
			Description: fmt.Sprintf("Migrated exposed tools allowlist for connection %q", connectionRef),
			Planes:      []string{PlaneTool},
			Effect:      EffectAllow,
			Subjects:    SubjectSpec{Any: true},
			Targets:     TargetSpec{Connections: []string{connectionRef}, Tools: slices.Clone(expose)},
		})
	} else if len(expose) > 0 && hasAllowRule {
		warnings = appendUniqueWarnings(warnings, fmt.Sprintf("access point %q connection %q combines expose allowlist with allow CEL rules; applied expose filter onto allow rules", apID, connectionRef))
	}

	for _, r := range legacyRules {
		rewritten, w := RewriteLegacyToolExpr(r.When)
		warnings = appendUniqueWarnings(warnings, w...)
		targets := TargetSpec{Connections: []string{connectionRef}}
		if len(expose) > 0 && r.Effect == EffectAllow {
			targets.Tools = slices.Clone(expose)
		}
		rules = append(rules, Rule{
			ID:          ids.next(r.ID, "rule"),
			Description: r.Description,
			Planes:      []string{PlaneTool},
			Effect:      r.Effect,
			Subjects:    SubjectSpec{Any: true},
			Targets:     targets,
			When:        rewritten,
			Message:     r.Message,
		})
	}

	p := Policy{
		ID:            sanitizeMigrationID("migrated-ap-"+apID+"-tool-"+connectionRef, "migrated-ap-tool"),
		Description:   fmt.Sprintf("Migrated tool rules for access point %q connection %q", apID, connectionRef),
		Scope:         Scope{Kind: ScopeAccessPoint, ID: apID},
		Planes:        []string{PlaneTool},
		Mode:          ModeEnforce,
		DefaultEffect: defaultEffect,
		Rules:         rules,
	}
	return compileMigratedPolicy(p, warnings)
}
