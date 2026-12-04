package usageledger

// Explanation is a bounded view of correlated managed exchanges visible to the caller.
// A request ID is a correlation key. It never conveys authority.
type Explanation struct {
	RequestID string             `json:"request_id"`
	Exchanges []ExchangeEvidence `json:"exchanges"`
	Truncated bool               `json:"truncated"`
}

type ExchangeEvidence struct {
	RecordID        string       `json:"record_id"`
	RequestID       string       `json:"request_id"`
	ParentRequestID string       `json:"parent_request_id,omitempty"`
	RootRequestID   string       `json:"root_request_id,omitempty"`
	DelegationRunID string       `json:"delegation_run_id,omitempty"`
	Plane           string       `json:"plane"`
	Operation       string       `json:"operation"`
	Status          string       `json:"status"`
	Dispatch        string       `json:"dispatch"`
	Delivery        string       `json:"delivery"`
	ProviderStatus  int          `json:"provider_status,omitempty"`
	UsageBound      string       `json:"usage_bound"`
	Usage           *Usage       `json:"usage,omitempty"`
	Inspection      *HookSummary `json:"inspection,omitempty"`
	AttemptID       string       `json:"attempt_id,omitempty"`
	QuotaState      string       `json:"quota_state"`
	Attempts        []Attempt    `json:"attempts,omitempty"`
}

// ExchangeFacts only projects observed facts. In particular, a gateway status
// code cannot establish whether a client received all bytes or an upstream ran.
func ExchangeFacts(r Record) ExchangeEvidence {
	e := ExchangeEvidence{RecordID: r.ID, RequestID: r.RequestID, ParentRequestID: r.ParentRequestID,
		RootRequestID: r.RootRequestID, DelegationRunID: r.DelegationRunID,
		Plane: r.Plane, Operation: r.Operation, Status: r.Status, Dispatch: "unknown", Delivery: "unknown", QuotaState: "unknown",
		AttemptID: r.QuotaAttemptID, Attempts: r.Attempts}
	e.ProviderStatus, e.Usage, e.Inspection = r.ProviderStatus, r.Usage, r.Hooks
	e.UsageBound = r.UsageBound
	if e.UsageBound == "" {
		e.UsageBound = "unknown"
		if r.Usage != nil {
			e.UsageBound = "recorded"
		}
	}
	if r.ProviderStatus > 0 {
		e.Dispatch = "responded"
	}
	if r.Cache != nil && r.Cache.Status == CacheHit {
		e.Dispatch = "cached"
	}
	for _, a := range r.Attempts {
		if a.UpstreamStatus > 0 {
			e.Dispatch = "responded"
			break
		}
	}
	if r.Hooks != nil {
		for _, h := range r.Hooks.Results {
			for _, rule := range h.Rules {
				if h.Phase == "response" && h.Decision == HookSkipped && rule.ID == "provider_error_withheld" {
					e.Delivery = "withheld"
				}
			}
			if h.Phase == "response" && (h.Decision == HookDeny || h.Decision == HookError && !h.FailOpenUsed) {
				e.Delivery = "withheld"
			}
		}
	}
	return e
}
