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
}

func verdictFrom(outcome, reason string, rec usageledger.Record) ExchangeVerdict {
	return ExchangeVerdict{Outcome: outcome, Reason: reason, RecordID: rec.ID, AccessPoint: rec.AccessPointID, StartedAt: rec.StartedAt}
}

// ClassifyExchange decides from ledger records, already listed by the handler
// for the request ID and principal in the tenant. It rechecks tenant,
// principal and request ID on every record and ignores others.
func ClassifyExchange(kind EvidenceKind, tenant, accessPoint, principalID, requestID string, records []usageledger.Record) ExchangeVerdict {
	if kind != EvidenceInference && kind != EvidenceContentPolicy {
		return ExchangeVerdict{Outcome: OutcomeUnverified, Reason: ReasonExchangeNotFound}
	}
	var managedLLMSame, managedLLMOther, managedOther, reported *usageledger.Record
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
			// Rule 1: the first record that proves the claim wins.
			if kind == EvidenceInference && r.Status == usageledger.StatusOK {
				return verdictFrom(OutcomeVerified, "", *r)
			}
			if kind == EvidenceContentPolicy && r.Hooks != nil && r.Hooks.Decision == usageledger.HookDeny {
				return verdictFrom(OutcomeEnforced, "", *r)
			}
			if managedLLMSame == nil {
				managedLLMSame = r
			}
		}
	}
	switch {
	case managedLLMSame != nil:
		if kind == EvidenceContentPolicy && managedLLMSame.Status == usageledger.StatusOK {
			return verdictFrom(OutcomeNotEnforced, ReasonPolicyNotEnforced, *managedLLMSame)
		}
		return verdictFrom(OutcomeUnverified, ReasonExchangeNotCompleted, *managedLLMSame)
	case managedLLMOther != nil:
		return verdictFrom(OutcomeUnverified, ReasonWrongAccessPoint, *managedLLMOther)
	case managedOther != nil:
		return verdictFrom(OutcomeUnverified, ReasonWrongPlane, *managedOther)
	case reported != nil:
		return verdictFrom(OutcomeUnverified, ReasonExchangeNotManaged, *reported)
	}
	return ExchangeVerdict{Outcome: OutcomeUnverified, Reason: ReasonExchangeNotFound}
}
