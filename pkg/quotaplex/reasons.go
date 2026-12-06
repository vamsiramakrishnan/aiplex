package quotaplex

import (
	"net/http"
	"sort"
	"strings"
)

// ReasonCategory classifies an admission denial reason without relying on
// string-prefix or substring matching.
type ReasonCategory string

const (
	CategoryFunding      ReasonCategory = "funding"
	CategoryBudget       ReasonCategory = "budget"
	CategoryRate         ReasonCategory = "rate"
	CategoryConcurrency  ReasonCategory = "concurrency"
	CategoryMembership   ReasonCategory = "membership"
	CategoryUnknownCost  ReasonCategory = "unknown_cost"
	CategoryMeter        ReasonCategory = "meter"
	CategoryPolicy       ReasonCategory = "policy"
	CategoryOrganization ReasonCategory = "organization"
	CategoryLoan         ReasonCategory = "loan"
)

// Non-denial lifecycle decision reasons.
const (
	ReasonAllowed        = "allowed"
	ReasonAborted        = "aborted"
	ReasonSettled        = "settled"
	ReasonSettledOverrun = "settled_overrun"
)

// Closed set of QuotaPlex admission denial reasons. Every constant below must
// have a corresponding entry in denialReasons (enforced by reasons_test.go).
const (
	ReasonFundingUnavailable         = "funding_unavailable"
	ReasonFundingAmbiguous           = "funding_ambiguous"
	ReasonBudgetExhausted            = "budget_exhausted"
	ReasonRateExhausted              = "rate_exhausted"
	ReasonConcurrencyExhausted       = "concurrency_exhausted"
	ReasonMembershipInvalid          = "membership_invalid"
	ReasonBudgetCostUnknown          = "budget_cost_unknown"
	ReasonUnpricedMeter              = "unpriced_meter"
	ReasonPriceBookAmbiguous         = "pricebook_ambiguous"
	ReasonUnsupportedMeter           = "unsupported_meter"
	ReasonUnsupportedTarget          = "unsupported_target"
	ReasonQuantityOverflow           = "quantity_overflow"
	ReasonTenantMismatch             = "tenant_mismatch"
	ReasonPolicyNotEffective         = "policy_not_effective"
	ReasonPolicyInactive             = "policy_inactive"
	ReasonPeriodInactive             = "period_inactive"
	ReasonPopulationInvalid          = "population_invalid"
	ReasonNoMatchingControls         = "no_matching_controls"
	ReasonOrganizationWindowInactive = "organization_window_inactive"
	ReasonOrganizationUnfunded       = "organization_unfunded"
	ReasonLoanReconciliationRequired = "loan_reconciliation_required"
)

// ReasonInfo captures the closed metadata for an admission denial reason.
type ReasonInfo struct {
	Reason     string
	Category   ReasonCategory
	HTTPStatus int
	WireCode   string
	RPCReason  string
}

func makeReasonInfo(reason string, category ReasonCategory, status int) ReasonInfo {
	return ReasonInfo{
		Reason:     reason,
		Category:   category,
		HTTPStatus: status,
		WireCode:   "QUOTA_" + strings.ToUpper(reason),
		RPCReason:  "quota_" + reason,
	}
}

var denialReasons = map[string]ReasonInfo{
	ReasonFundingUnavailable:         makeReasonInfo(ReasonFundingUnavailable, CategoryFunding, http.StatusForbidden),
	ReasonFundingAmbiguous:           makeReasonInfo(ReasonFundingAmbiguous, CategoryFunding, http.StatusForbidden),
	ReasonBudgetExhausted:            makeReasonInfo(ReasonBudgetExhausted, CategoryBudget, http.StatusTooManyRequests),
	ReasonRateExhausted:              makeReasonInfo(ReasonRateExhausted, CategoryRate, http.StatusTooManyRequests),
	ReasonConcurrencyExhausted:       makeReasonInfo(ReasonConcurrencyExhausted, CategoryConcurrency, http.StatusTooManyRequests),
	ReasonMembershipInvalid:          makeReasonInfo(ReasonMembershipInvalid, CategoryMembership, http.StatusTooManyRequests),
	ReasonBudgetCostUnknown:          makeReasonInfo(ReasonBudgetCostUnknown, CategoryUnknownCost, http.StatusTooManyRequests),
	ReasonUnpricedMeter:              makeReasonInfo(ReasonUnpricedMeter, CategoryUnknownCost, http.StatusTooManyRequests),
	ReasonPriceBookAmbiguous:         makeReasonInfo(ReasonPriceBookAmbiguous, CategoryUnknownCost, http.StatusTooManyRequests),
	ReasonUnsupportedMeter:           makeReasonInfo(ReasonUnsupportedMeter, CategoryMeter, http.StatusTooManyRequests),
	ReasonUnsupportedTarget:          makeReasonInfo(ReasonUnsupportedTarget, CategoryPolicy, http.StatusTooManyRequests),
	ReasonQuantityOverflow:           makeReasonInfo(ReasonQuantityOverflow, CategoryMeter, http.StatusTooManyRequests),
	ReasonTenantMismatch:             makeReasonInfo(ReasonTenantMismatch, CategoryPolicy, http.StatusTooManyRequests),
	ReasonPolicyNotEffective:         makeReasonInfo(ReasonPolicyNotEffective, CategoryPolicy, http.StatusTooManyRequests),
	ReasonPolicyInactive:             makeReasonInfo(ReasonPolicyInactive, CategoryPolicy, http.StatusTooManyRequests),
	ReasonPeriodInactive:             makeReasonInfo(ReasonPeriodInactive, CategoryPolicy, http.StatusTooManyRequests),
	ReasonPopulationInvalid:          makeReasonInfo(ReasonPopulationInvalid, CategoryPolicy, http.StatusTooManyRequests),
	ReasonNoMatchingControls:         makeReasonInfo(ReasonNoMatchingControls, CategoryPolicy, http.StatusTooManyRequests),
	ReasonOrganizationWindowInactive: makeReasonInfo(ReasonOrganizationWindowInactive, CategoryOrganization, http.StatusTooManyRequests),
	ReasonOrganizationUnfunded:       makeReasonInfo(ReasonOrganizationUnfunded, CategoryOrganization, http.StatusTooManyRequests),
	ReasonLoanReconciliationRequired: makeReasonInfo(ReasonLoanReconciliationRequired, CategoryLoan, http.StatusTooManyRequests),
}

var denialReasonsByRPC = func() map[string]ReasonInfo {
	m := make(map[string]ReasonInfo, len(denialReasons))
	for _, info := range denialReasons {
		m[info.RPCReason] = info
	}
	return m
}()

// LookupDenialReason returns the closed metadata for a QuotaPlex admission
// denial reason. ok is false for unrecognized reasons.
func LookupDenialReason(reason string) (ReasonInfo, bool) {
	info, ok := denialReasons[reason]
	return info, ok
}

// LookupRPCReason returns the closed metadata for a lower-cased JSON-RPC
// data.reason (for example "quota_budget_exhausted").
func LookupRPCReason(rpcReason string) (ReasonInfo, bool) {
	info, ok := denialReasonsByRPC[rpcReason]
	return info, ok
}

// AllDenialReasons returns a deterministic, sorted copy of every mapped
// admission denial reason.
func AllDenialReasons() []ReasonInfo {
	out := make([]ReasonInfo, 0, len(denialReasons))
	for _, info := range denialReasons {
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Reason < out[j].Reason })
	return out
}
