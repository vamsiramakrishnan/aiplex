package clientplex

import (
	"fmt"
	"sort"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
)

// AntigravityModelProjection summarizes the static model list and default model
// derived for one caller group from tenant/AP access policies.
type AntigravityModelProjection struct {
	AllowedModels []string `json:"allowed_models,omitempty"`
	DefaultModel  string   `json:"default_model,omitempty"`
	Warnings      []string `json:"warnings,omitempty"`
}

func projectedModelName(m accesspolicy.ProjectedModel) string {
	if strings.TrimSpace(m.Model.Alias) != "" {
		return m.Model.Alias
	}
	return m.Model.ID
}

// ProjectClaudeGatewayPolicies projects per-group model evaluation results into
// deterministic Claude Apps Gateway GroupModelRule policies, merging groups that
// resolve to the exact same allowed model set and warning on conditional rules or
// groups with zero allowed models.
func ProjectClaudeGatewayPolicies(projections []accesspolicy.GroupProjection, desktop bool) ([]GroupModelRule, []string) {
	if len(projections) == 0 {
		return nil, nil
	}
	var warnings []string
	byModelSet := map[string]struct {
		models []string
		groups map[string]bool
	}{}

	for _, proj := range projections {
		groupName := strings.TrimSpace(proj.Group.ID)
		if groupName == "" {
			warnings = append(warnings, "skipped projection with empty group id")
			continue
		}
		for _, m := range proj.Allowed {
			if m.Conditional {
				warnings = append(warnings, fmt.Sprintf("group %q model %q has conditional rules that cannot be rendered statically in Claude Apps Gateway policies; gateway runtime enforcement applies on request", groupName, projectedModelName(m)))
			}
		}
		for _, m := range proj.Denied {
			if m.Conditional {
				warnings = append(warnings, fmt.Sprintf("group %q model %q has conditional rules that cannot be rendered statically in Claude Apps Gateway policies; excluded statically pending request-time facts", groupName, projectedModelName(m)))
			}
		}

		modelSet := map[string]bool{}
		for _, m := range proj.Allowed {
			name := projectedModelName(m)
			if name != "" {
				modelSet[name] = true
			}
		}
		if len(modelSet) == 0 {
			warnings = append(warnings, fmt.Sprintf("group %q has no allowed models and is omitted from Claude Apps Gateway GroupModelRule output", groupName))
			continue
		}

		models := make([]string, 0, len(modelSet))
		for name := range modelSet {
			models = append(models, name)
		}
		sort.Strings(models)
		key := strings.Join(models, "\x00")
		bucket, ok := byModelSet[key]
		if !ok {
			bucket = struct {
				models []string
				groups map[string]bool
			}{
				models: models,
				groups: map[string]bool{},
			}
		}
		bucket.groups[groupName] = true
		byModelSet[key] = bucket
	}

	rules := make([]GroupModelRule, 0, len(byModelSet))
	for _, bucket := range byModelSet {
		groups := make([]string, 0, len(bucket.groups))
		for g := range bucket.groups {
			groups = append(groups, g)
		}
		sort.Strings(groups)
		rules = append(rules, GroupModelRule{
			Groups:  groups,
			Models:  bucket.models,
			Desktop: desktop,
		})
	}
	sort.Slice(rules, func(i, j int) bool {
		mkI, mkJ := strings.Join(rules[i].Models, "\x00"), strings.Join(rules[j].Models, "\x00")
		if mkI != mkJ {
			return mkI < mkJ
		}
		return strings.Join(rules[i].Groups, "\x00") < strings.Join(rules[j].Groups, "\x00")
	})
	return rules, warnings
}

// ProjectAntigravityModels derives the effective allowed model list and default
// model for Antigravity configuration profiles from a GroupProjection.
func ProjectAntigravityModels(proj accesspolicy.GroupProjection) AntigravityModelProjection {
	var warnings []string
	groupName := strings.TrimSpace(proj.Group.ID)
	seen := map[string]bool{}
	var allowed []string

	for _, m := range proj.Allowed {
		name := projectedModelName(m)
		if name != "" && !seen[name] {
			seen[name] = true
			allowed = append(allowed, name)
		}
		if m.Conditional {
			warnings = append(warnings, fmt.Sprintf("group %q model %q depends on conditional request facts; access point gateway enforcement determines runtime admission", groupName, name))
		}
	}
	for _, m := range proj.Denied {
		if m.Conditional {
			warnings = append(warnings, fmt.Sprintf("group %q model %q was statically excluded because conditional allow facts were absent; runtime admission remains enforced at the gateway", groupName, projectedModelName(m)))
		}
	}

	sort.Strings(allowed)
	out := AntigravityModelProjection{
		AllowedModels: allowed,
		Warnings:      warnings,
	}
	if len(allowed) > 0 {
		out.DefaultModel = allowed[0]
	} else {
		out.Warnings = append(out.Warnings, fmt.Sprintf("group %q has no statically allowed models", groupName))
	}
	return out
}

// MissingPinnedModels returns the sorted, deduplicated pinned client models
// that are absent from allowed. Callers use this to fail closed before emitting
// MDM bundles when a required lightweight/fast-tier client model (for example
// a Flash-Lite routing model) would be denied at runtime.
func MissingPinnedModels(allowed, pinned []string) []string {
	if len(pinned) == 0 {
		return nil
	}
	allowedSet := make(map[string]bool, len(allowed))
	for _, m := range allowed {
		if trimmed := strings.TrimSpace(m); trimmed != "" {
			allowedSet[trimmed] = true
		}
	}
	seenMissing := map[string]bool{}
	var missing []string
	for _, m := range pinned {
		trimmed := strings.TrimSpace(m)
		if trimmed == "" || allowedSet[trimmed] || seenMissing[trimmed] {
			continue
		}
		seenMissing[trimmed] = true
		missing = append(missing, trimmed)
	}
	sort.Strings(missing)
	return missing
}
