package modelapi

import (
	"fmt"
	"net/http"
)

// Consumption modes pin how Vertex AI bills the requests of a Google Cloud
// surface. Google reads the choice from the VertexRequestTypeHeader request
// header; without it, Provisioned Throughput is used first and the overflow
// is billed at pay-as-you-go rates.
const (
	// ConsumptionDedicated sends every request to Provisioned Throughput
	// only: requests over the order are refused by Google (HTTP 429)
	// instead of being billed at pay-as-you-go rates.
	ConsumptionDedicated = "dedicated"
	// ConsumptionShared sends every request to pay-as-you-go only, even
	// when the project has a Provisioned Throughput order.
	ConsumptionShared = "shared"

	// VertexRequestTypeHeader is the Vertex AI request header that selects
	// Provisioned Throughput or pay-as-you-go.
	VertexRequestTypeHeader = "X-Vertex-AI-LLM-Request-Type"
)

// validateConsumption accepts consumption only on Google Cloud Vertex AI
// surfaces: provider surfaces (Gemini Developer API included), Business AI
// Code and Cloud Code PA do not read the header.
func (s Surface) validateConsumption() error {
	switch s.Consumption {
	case "":
		return nil
	case ConsumptionDedicated, ConsumptionShared:
	default:
		return fmt.Errorf("invalid surface consumption %q: must be %q or %q", s.Consumption, ConsumptionDedicated, ConsumptionShared)
	}
	switch {
	case s.Provider != nil:
		return fmt.Errorf("surface consumption is only supported on Google Cloud Vertex AI surfaces, not on provider %q", s.Provider.ID)
	case s.IsBusinessAICode():
		return fmt.Errorf("surface consumption is only supported on Google Cloud Vertex AI surfaces, not on protocol %q", ProtocolBusinessAICode)
	case s.IsCloudCodePA():
		return fmt.Errorf("surface consumption is only supported on Google Cloud Vertex AI surfaces, not on protocol %q", ProtocolCloudCodePA)
	}
	return nil
}

// applyConsumptionHeader makes the operator the only one who picks the
// billing track: any caller value is removed, and the surface's consumption,
// when set, is sent on the upstream request.
func applyConsumptionHeader(s Surface, out http.Header) {
	out.Del(VertexRequestTypeHeader)
	if s.Consumption != "" {
		out.Set(VertexRequestTypeHeader, s.Consumption)
	}
}
