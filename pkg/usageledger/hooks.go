package usageledger

import "fmt"

// Hook decisions recorded on a ledger record.
const (
	HookAllow     = "allow"
	HookDeny      = "deny"
	HookTransform = "transform"
	HookError     = "error"
	HookSkipped   = "skipped"
	// HookDecisionNone is a filter value only: records no hook ran on.
	HookDecisionNone = "none"
	// MaxHookResults bounds the results one record carries.
	MaxHookResults = 64
	// HookRulePartialDelivery marks a response refusal made after part of the
	// response had already been delivered, so nothing was withheld as a whole.
	HookRulePartialDelivery = "partial_delivery"
)

// HookSummary records what request hooks decided on an exchange. It never
// holds matched text or content: only hook identifiers, decisions, rule
// identifiers with match counts, and durations.
type HookSummary struct {
	// Decision is the most significant decision of all results: deny, then
	// error, then transform, then allow, then skipped.
	Decision string `json:"decision"`
	// UninspectedParts counts parts (images, audio, files, unknown blocks)
	// that were present but not inspected.
	UninspectedParts int `json:"uninspected_parts"`
	// OmittedResults counts evaluated results that did not fit in Results.
	// Decision and FailOpenUsed cover all evaluated results.
	OmittedResults int `json:"omitted_results,omitempty"`
	// ResponseWithheld applies to the attempt that answered the caller.
	// Older records have no explicit disposition. False does not prove delivery.
	ResponseWithheld *bool `json:"response_withheld,omitempty"`
	// FailOpenUsed is true when a hook configured with fail_open failed and
	// the exchange continued without its decision.
	FailOpenUsed bool         `json:"fail_open_used,omitempty"`
	Results      []HookResult `json:"results"`
}

// HookResult is one hook run in one phase.
type HookResult struct {
	// PolicyRevision identifies the stored policy used at execution. Synthetic
	// gateway decisions and historical results may have no policy revision.
	PolicyRevision uint64          `json:"policy_revision,omitempty"`
	ID             string          `json:"id"`
	Type           string          `json:"type"`
	Phase          string          `json:"phase"`
	Decision       string          `json:"decision"`
	Rules          []HookRuleCount `json:"rules,omitempty"`
	DurationMS     int64           `json:"duration_ms"`
	FailOpenUsed   bool            `json:"fail_open_used,omitempty"`
	// Shadow marks what a shadow-mode hook would have decided. It never counts
	// toward the summary decision, the fail-open flag or a withheld response.
	Shadow bool `json:"shadow,omitempty"`
}

// HookRuleCount is a rule identifier and how many times it matched.
type HookRuleCount struct {
	ID    string `json:"id"`
	Count int    `json:"count"`
}

var hookRank = map[string]int{HookSkipped: 1, HookAllow: 2, HookTransform: 3, HookError: 4, HookDeny: 5}

func (r HookResult) withholdsResponse() bool {
	if r.Shadow {
		return false
	}
	if r.Phase != "response" {
		return false
	}
	for _, rule := range r.Rules {
		if rule.ID == HookRulePartialDelivery {
			return false
		}
	}
	switch r.Decision {
	case HookDeny:
		return true
	case HookError:
		return !r.FailOpenUsed
	case HookSkipped:
		for _, rule := range r.Rules {
			if rule.ID == "provider_error_withheld" {
				return true
			}
		}
	}
	return false
}

// Withheld reports evidence of a response policy refusal. It also reads
// single-attempt records written before response_withheld was recorded.
func (s *HookSummary) Withheld() bool {
	if s == nil {
		return false
	}
	if s.ResponseWithheld != nil {
		return *s.ResponseWithheld
	}
	for _, r := range s.Results {
		if r.withholdsResponse() {
			return true
		}
	}
	return false
}

func (s *HookSummary) observe(decision string, failOpen bool) {
	if hookRank[decision] > hookRank[s.Decision] {
		s.Decision = decision
	}
	s.FailOpenUsed = s.FailOpenUsed || failOpen
}

func (r HookResult) retentionRank() int {
	// Shadow results are evicted first and never displace an enforcing one.
	if r.Shadow {
		return 0
	}
	// Withholding a provider error is recorded as skipped because the body
	// was never scanned, but the disposition matters as much as a refusal.
	if r.withholdsResponse() {
		return hookRank[HookDeny]
	}
	return hookRank[r.Decision]
}

// Add records an observation even if its detail exceeds the cap. On overflow
// keep higher-priority evidence (e.g. a late denial), in observation order.
// Ties retain the earlier observations.
func (s *HookSummary) Add(r HookResult) {
	if !r.Shadow {
		s.observe(r.Decision, r.FailOpenUsed)
	}
	if withheld := r.withholdsResponse(); s.ResponseWithheld == nil || withheld && !*s.ResponseWithheld {
		s.ResponseWithheld = &withheld
	}
	if len(s.Results) < MaxHookResults {
		s.Results = append(s.Results, r)
		return
	}
	s.OmittedResults++
	lowest, drop := r.retentionRank(), -1
	for i := len(s.Results) - 1; i >= 0; i-- {
		if rank := s.Results[i].retentionRank(); rank < lowest {
			lowest, drop = rank, i
		}
	}
	if drop >= 0 {
		copy(s.Results[drop:], s.Results[drop+1:])
		s.Results[len(s.Results)-1] = r
	}
}

// Merge combines two bounded sets of observations, preserving facts already
// omitted from the source's detail. Routing selects the final attempt's
// response disposition separately.
func (s *HookSummary) Merge(source *HookSummary) {
	if source == nil {
		return
	}
	for _, r := range source.Results {
		s.Add(r)
	}
	s.UninspectedParts += source.UninspectedParts
	s.OmittedResults += source.OmittedResults
	s.observe(source.Decision, source.FailOpenUsed)
	if withheld := source.Withheld(); withheld {
		s.ResponseWithheld = &withheld
	}
}

// Summarize recomputes decision and fail-open from Results for callers building
// a complete summary directly. Omitted observations cannot be reconstructed.
func (s *HookSummary) Summarize() {
	if s.OmittedResults == 0 {
		s.Decision, s.FailOpenUsed = "", false
	}
	for _, r := range s.Results {
		if !r.Shadow {
			s.observe(r.Decision, r.FailOpenUsed)
		}
	}
}

// ValidHookDecision reports whether v is a hook decision filter value.
func ValidHookDecision(v string) bool {
	_, ok := hookRank[v]
	return ok || v == HookDecisionNone
}

func (s *HookSummary) validate() error {
	if s == nil {
		return nil
	}
	if s.UninspectedParts < 0 || s.OmittedResults < 0 || len(s.Results) > MaxHookResults {
		return invalid("hooks summary is out of bounds")
	}
	if s.Decision != "" && hookRank[s.Decision] == 0 {
		return invalid("hooks.decision is not a hook decision")
	}
	for i, r := range s.Results {
		if hookRank[r.Decision] == 0 || r.DurationMS < 0 || len(r.Rules) > 256 {
			return invalid("hooks.results[%d] is invalid", i)
		}
		for name, value := range map[string]string{"id": r.ID, "type": r.Type, "phase": r.Phase} {
			if !validText(value, true) {
				return invalid("hooks.results[%d].%s is not bounded printable text", i, name)
			}
		}
		for _, rule := range r.Rules {
			if !validText(rule.ID, true) || rule.Count < 0 {
				return fmt.Errorf("%w: hooks.results[%d] rule is invalid", ErrInvalid, i)
			}
		}
	}
	return nil
}

func hookDecision(r Record) string {
	if r.Hooks == nil || r.Hooks.Decision == "" {
		return HookDecisionNone
	}
	return r.Hooks.Decision
}

func cloneHooks(s *HookSummary) *HookSummary {
	if s == nil {
		return nil
	}
	out := *s
	if s.ResponseWithheld != nil {
		withheld := *s.ResponseWithheld
		out.ResponseWithheld = &withheld
	}
	out.Results = make([]HookResult, len(s.Results))
	for i, r := range s.Results {
		r.Rules = append([]HookRuleCount(nil), r.Rules...)
		out.Results[i] = r
	}
	return &out
}
