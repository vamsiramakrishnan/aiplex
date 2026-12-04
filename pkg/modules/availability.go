package modules

import "context"

// CapabilityAvailability describes operational availability, independently of
// authorization and process liveness. Ready reports backend readiness only;
// each operation still validates its resource, identity, policy and revision.
// Simulated actions are explicit development behavior and are never Ready.
type CapabilityAvailability struct {
	ID         string `json:"id"`
	Module     string `json:"module"`
	Enabled    bool   `json:"enabled"`
	Configured bool   `json:"configured"`
	Ready      bool   `json:"ready"`
	Simulated  bool   `json:"simulated"`
	State      string `json:"state"`
	ReasonCode string `json:"reason_code,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// CapabilityList is additive discovery metadata. It cannot grant permission or
// supply executable implementations to clients.
type CapabilityList struct {
	Capabilities []CapabilityAvailability `json:"capabilities"`
}

// AvailabilityProbe is implemented by optional backends. Probes must be
// read-only, honor cancellation, and return fixed, credential-free reasons.
type AvailabilityProbe interface {
	Availability(context.Context) CapabilityAvailability
}

// Normalize derives the state from independent facts and fails closed on
// contradictory input. Simulation may make an operation callable, but never
// claims the live backend is ready. Configuration is an independent fact.
func (a CapabilityAvailability) Normalize() CapabilityAvailability {
	switch {
	case !a.Enabled:
		a.Ready, a.Simulated = false, false
		a.State = "disabled"
		if a.ReasonCode == "" {
			a.ReasonCode, a.Reason = "module_disabled", "This capability is not enabled."
		}
	case a.Simulated:
		a.Ready = false
		a.State = "simulated"
	case a.Configured && a.Ready:
		a.State = "ready"
		a.ReasonCode, a.Reason = "", ""
	default:
		a.Ready = false
		a.State = "unavailable"
		if a.ReasonCode == "" {
			a.ReasonCode, a.Reason = "backend_unavailable", "This capability is unavailable."
		}
	}
	return a
}
