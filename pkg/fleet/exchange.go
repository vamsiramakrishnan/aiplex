package fleet

import (
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// ExchangeVerdict is the outcome of checking a claimed exchange against usage
// ledger records.
type ExchangeVerdict struct {
	Outcome     string // verified | enforced | not_enforced | unverified
	Reason      string
	RecordID    string
	AccessPoint string
	StartedAt   time.Time // zero when no record matched
	// Claim and Hook say what an enforced content-policy verdict shows:
	// ClaimHookDenied or ClaimRuleMatched, and the denying hook.
	Claim string
	Hook  string
}

func verdictFrom(outcome, reason string, rec usageledger.Record) ExchangeVerdict {
	return ExchangeVerdict{Outcome: outcome, Reason: reason, RecordID: rec.ID, AccessPoint: rec.AccessPointID, StartedAt: rec.StartedAt}
}

// ClassifyExchange decides from ledger records, already listed by the handler
// for the request ID and principal in the tenant. It rechecks tenant,
// principal and request ID on every record and ignores others. rule is the
// rollout's named content-policy gate; nil means a generic rehearsal.
func ClassifyExchange(kind EvidenceKind, tenant, accessPoint, principalID, requestID string, rule *ContentPolicyRule, records []usageledger.Record) ExchangeVerdict {
	if kind != EvidenceInference && kind != EvidenceContentPolicy {
		return ExchangeVerdict{Outcome: OutcomeUnverified, Reason: ReasonExchangeNotFound}
	}
	var managedLLMOther, managedOther, reported *usageledger.Record
	var same []*usageledger.Record
	for i := range records {
		r := &records[i]
		if r.TenantID != tenant || r.PrincipalID != principalID || r.RequestID != requestID {
			continue
		}
		switch {
		case r.Source != usageledger.SourceManaged:
			if reported == nil {
				reported = r
			}
		case r.Plane != usageledger.PlaneLLM:
			if managedOther == nil {
				managedOther = r
			}
		case r.AccessPointID != accessPoint:
			if managedLLMOther == nil {
				managedLLMOther = r
			}
		default:
			// Rule 1: the first record that proves an inference claim wins.
			if kind == EvidenceInference && r.Status == usageledger.StatusOK {
				return verdictFrom(OutcomeVerified, "", *r)
			}
			same = append(same, r)
		}
	}
	switch {
	case len(same) > 1 && kind == EvidenceContentPolicy:
		return verdictFrom(OutcomeUnverified, ReasonExchangeAmbiguous, *same[0])
	case len(same) > 0 && kind == EvidenceContentPolicy:
		return classifyContentPolicy(rule, *same[0])
	case len(same) > 0:
		return verdictFrom(OutcomeUnverified, ReasonExchangeNotCompleted, *same[0])
	case managedLLMOther != nil:
		return verdictFrom(OutcomeUnverified, ReasonWrongAccessPoint, *managedLLMOther)
	case managedOther != nil:
		return verdictFrom(OutcomeUnverified, ReasonWrongPlane, *managedOther)
	case reported != nil:
		return verdictFrom(OutcomeUnverified, ReasonExchangeNotManaged, *reported)
	}
	return ExchangeVerdict{Outcome: OutcomeUnverified, Reason: ReasonExchangeNotFound}
}

// classifyContentPolicy judges the one managed record of a content-policy
// rehearsal. Every field of a named claim must come from the same hook
// result; results are never combined. Shadow results say what a hook would
// have done, so they are dropped first and are no evidence either way.
func classifyContentPolicy(rule *ContentPolicyRule, r usageledger.Record) ExchangeVerdict {
	var results []usageledger.HookResult
	if r.Hooks != nil {
		for _, res := range r.Hooks.Results {
			if !res.Shadow {
				results = append(results, res)
			}
		}
	}
	if rule == nil {
		return classifyGeneric(results, r)
	}
	return classifyNamed(rule, results, r)
}

func unverified(reason string, r usageledger.Record) ExchangeVerdict {
	return verdictFrom(OutcomeUnverified, reason, r)
}

// anyDeny reports a deny by any result.
func anyDeny(results []usageledger.HookResult) bool {
	for _, res := range results {
		if res.Decision == usageledger.HookDeny {
			return true
		}
	}
	return false
}

func classifyGeneric(results []usageledger.HookResult, r usageledger.Record) ExchangeVerdict {
	var ambiguousResponse, partial bool
	for _, res := range results {
		if res.Decision == usageledger.HookDeny && res.Type != "policy" {
			if partialDelivery(res) {
				partial = true
				continue
			}
			// Routed results span all attempts and carry no attempt ID. The
			// response denial could belong to a backend that did not answer.
			if res.Phase == "response" && len(r.Attempts) > 1 {
				ambiguousResponse = true
				continue
			}
			v := verdictFrom(OutcomeEnforced, "", r)
			v.Claim, v.Hook = ClaimHookDenied, res.ID
			return v
		}
	}
	switch {
	case partial:
		return unverified(ReasonPartialDelivery, r)
	case ambiguousResponse:
		return unverified(ReasonMultipleAttempts, r)
	case anyDeny(results):
		return unverified(ReasonUnrelatedDeny, r)
	case r.Status == usageledger.StatusOK:
		return verdictFrom(OutcomeNotEnforced, ReasonPolicyNotEnforced, r)
	}
	return unverified(ReasonExchangeNotCompleted, r)
}

func classifyNamed(rule *ContentPolicyRule, results []usageledger.HookResult, r usageledger.Record) ExchangeVerdict {
	var named []usageledger.HookResult
	for _, res := range results {
		if res.ID == rule.Hook && res.Phase == rule.Phase {
			named = append(named, res)
		}
	}
	if len(named) == 0 {
		if anyDeny(results) {
			return unverified(ReasonUnrelatedDeny, r)
		}
		return unverified(ReasonHookResultMissing, r)
	}
	revision := func(res usageledger.HookResult) string {
		switch res.PolicyRevision {
		case 0:
			return ReasonPolicyRevisionUnknown
		case rule.PolicyRevision:
			return ""
		}
		return ReasonPolicyRevisionMismatch
	}
	// A deny that matched the named rule decides the claim.
	for _, res := range named {
		if res.Decision != usageledger.HookDeny || !hasRule(res, rule.Rule) {
			continue
		}
		if partialDelivery(res) {
			return unverified(ReasonPartialDelivery, r)
		}
		if reason := revision(res); reason != "" {
			return unverified(reason, r)
		}
		if rule.Phase == "response" && len(r.Attempts) > 1 {
			return unverified(ReasonMultipleAttempts, r)
		}
		v := verdictFrom(OutcomeEnforced, "", r)
		v.Claim, v.Hook = ClaimRuleMatched, rule.Hook
		return v
	}
	var denied, undecided, passed *usageledger.HookResult
	for i := range named {
		switch named[i].Decision {
		case usageledger.HookDeny:
			denied = &named[i]
		case usageledger.HookError, usageledger.HookSkipped:
			undecided = &named[i]
		default:
			passed = &named[i]
		}
	}
	switch {
	case denied != nil:
		return unverified(ReasonUnrelatedDeny, r)
	case undecided != nil:
		return unverified(ReasonHookNotDecided, r)
	case passed != nil:
		if reason := revision(*passed); reason != "" {
			return unverified(reason, r)
		}
		if anyDeny(results) {
			return unverified(ReasonUnrelatedDeny, r)
		}
		if r.Status == usageledger.StatusOK {
			return verdictFrom(OutcomeNotEnforced, ReasonPolicyNotEnforced, r)
		}
	}
	return unverified(ReasonExchangeNotCompleted, r)
}

// partialDelivery reports a refusal made after part of the response was
// delivered, which does not show that the hook kept the content from the caller.
func partialDelivery(res usageledger.HookResult) bool {
	return hasRule(res, usageledger.HookRulePartialDelivery)
}

func hasRule(res usageledger.HookResult, id string) bool {
	for _, rc := range res.Rules {
		if rc.ID == id && rc.Count > 0 {
			return true
		}
	}
	return false
}
