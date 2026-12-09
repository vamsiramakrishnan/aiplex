package aiplex

import (
	"context"
	"net/http"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
)

// Egress callout wire types and constants alias pkg/egresscallout.
type (
	EgressEvaluateRequest  = egresscallout.EvaluateRequest
	EgressEvaluateResponse = egresscallout.EvaluateResponse
	EgressSettleRequest    = egresscallout.SettleRequest
	EgressSettleResponse   = egresscallout.SettleResponse
	EgressObservedUsage    = egresscallout.ObservedUsage
	EgressReservation      = egresscallout.Reservation
	EgressQuotaReservation = egresscallout.QuotaReservation
	EgressExtractedTarget  = egresscallout.ExtractedTarget
)

// Supported egress callout evaluation decisions and wire formats.
const (
	EgressDecisionAllow = egresscallout.DecisionAllow
	EgressDecisionDeny  = egresscallout.DecisionDeny

	EgressWireBusinessAICode = egresscallout.WireBusinessAICode
	EgressWireCloudCodePA    = egresscallout.WireCloudCodePA
	EgressWireGenAI          = egresscallout.WireGenAI
	EgressWireAnthropic      = egresscallout.WireAnthropic
	EgressWireOpenAI         = egresscallout.WireOpenAI
	EgressWireAntigravityWeb = egresscallout.WireAntigravityWeb
)

// EvaluateEgress evaluates an outbound proxy request against access-point
// admission, access policies, hooks, and QuotaPlex reservations
// (POST /api/v1/egress/evaluate).
func (c *Client) EvaluateEgress(ctx context.Context, req EgressEvaluateRequest) (*EgressEvaluateResponse, error) {
	if strings.TrimSpace(req.ProxyID) == "" || strings.TrimSpace(req.DestinationHost) == "" ||
		strings.TrimSpace(req.DestinationPath) == "" || strings.TrimSpace(req.Method) == "" ||
		strings.TrimSpace(req.WireFormat) == "" {
		return nil, inputErr("proxy_id, destination_host, destination_path, method, and wire_format are required")
	}
	var out EgressEvaluateResponse
	if err := c.do(ctx, http.MethodPost, "/api/v1/egress/evaluate", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SettleEgress settles an evaluated outbound proxy exchange and records
// usage ledger & response hooks (POST /api/v1/egress/settle).
func (c *Client) SettleEgress(ctx context.Context, req EgressSettleRequest) (*EgressSettleResponse, error) {
	if err := req.Validate(); err != nil {
		return nil, inputErr("invalid egress settle request: %v", err)
	}
	var out EgressSettleResponse
	if err := c.do(ctx, http.MethodPost, "/api/v1/egress/settle", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
