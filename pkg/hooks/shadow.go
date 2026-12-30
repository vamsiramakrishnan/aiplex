package hooks

import (
	"context"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Rule ids listed first on a shadow result to say what the hook would have
// done in enforce mode.
const (
	ruleWouldDeny      = "would_deny"
	ruleWouldTransform = "would_transform"
	ruleWouldError     = "would_error"
)

// maxResultRules is the number of rules the usage ledger accepts on a result.
const maxResultRules = 256

// RunShadow runs each shadow hook of phase on its own over the original
// content and returns one ledger result per hook. It returns no Outcome and no
// body, so a shadow hook cannot refuse or change the exchange.
func RunShadow(ctx context.Context, rt Runtime, r Resolved, meta Meta, phase string, content *Content, extractErr error) []usageledger.HookResult {
	var out []usageledger.HookResult
	for _, h := range r.Shadow {
		if !h.runsIn(phase) {
			continue
		}
		alone := Resolved{Hooks: []ResolvedHook{h}, NonText: h.nonText, Streaming: StreamingPassthrough}
		out = append(out, shadowResult(h, phase, Run(ctx, rt, alone, meta, phase, content, extractErr)))
	}
	return out
}

// shadowResult turns the outcome of one hook run alone into a result that
// only ever says allow or skipped.
func shadowResult(h ResolvedHook, phase string, o Outcome) usageledger.HookResult {
	res := usageledger.HookResult{ID: h.Name(), PolicyRevision: h.PolicyRevision, Type: h.Type, Phase: phase, Decision: usageledger.HookAllow, Shadow: true}
	var ran usageledger.HookResult
	if len(o.Results) > 0 {
		ran = o.Results[len(o.Results)-1]
	}
	res.DurationMS = ran.DurationMS
	var would string
	switch {
	case o.Code == CodeUnavailable || ran.FailOpenUsed:
		res.Decision, would = usageledger.HookSkipped, ruleWouldError
	case o.Refused():
		would = ruleWouldDeny
	case o.Action == Transform:
		would = ruleWouldTransform
	case ran.Decision == usageledger.HookSkipped:
		res.Decision = usageledger.HookSkipped
	}
	if would != "" {
		res.Rules = []usageledger.HookRuleCount{{ID: would, Count: 1}}
	}
	for _, rule := range ran.Rules {
		// A hook's own rule must not read as one of the would_* markers.
		switch rule.ID {
		case ruleWouldDeny, ruleWouldTransform, ruleWouldError:
			continue
		}
		if len(res.Rules) < maxResultRules {
			res.Rules = append(res.Rules, rule)
		}
	}
	return res
}

// ShadowSkipped records, with rule, every shadow hook of phase as not run.
func ShadowSkipped(r Resolved, phase, rule string) []usageledger.HookResult {
	var out []usageledger.HookResult
	for _, h := range r.Shadow {
		if h.runsIn(phase) {
			out = append(out, usageledger.HookResult{ID: h.Name(), PolicyRevision: h.PolicyRevision, Type: h.Type, Phase: phase,
				Decision: usageledger.HookSkipped, Shadow: true, Rules: []usageledger.HookRuleCount{{ID: rule, Count: 1}}})
		}
	}
	return out
}

// ShadowDecision is the decision label of a shadow result: what the hook would
// have done when that differs from letting the exchange through.
func ShadowDecision(res usageledger.HookResult) string {
	if len(res.Rules) > 0 {
		switch id := res.Rules[0].ID; id {
		case ruleWouldDeny, ruleWouldTransform, ruleWouldError:
			return id
		}
	}
	return res.Decision
}
