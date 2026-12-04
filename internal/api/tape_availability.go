package api

import (
	"context"

	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
	"google.golang.org/grpc/connectivity"
)

func (NoopTapeAdmin) Availability(context.Context) modules.CapabilityAvailability {
	return modules.CapabilityAvailability{Enabled: true, Simulated: true,
		ReasonCode: "development_simulation", Reason: "Development mode simulates run actions; no Tape run is changed."}.Normalize()
}

func (UnavailableTapeAdmin) Availability(context.Context) modules.CapabilityAvailability {
	return modules.CapabilityAvailability{Enabled: true, ReasonCode: "tape_not_configured",
		Reason: "Configure TAPE_URL to enable run actions. Run history remains available."}.Normalize()
}

// Availability checks transport readiness without invoking a run operation.
// Per-run authorization and action-specific preconditions remain authoritative.
func (g *GRPCTapeAdmin) Availability(ctx context.Context) modules.CapabilityAvailability {
	out := modules.CapabilityAvailability{Enabled: true, Configured: true,
		ReasonCode: "tape_unavailable", Reason: "The configured Tape transport is unavailable."}
	client, err := g.ensure()
	if err != nil {
		return out.Normalize()
	}
	conn := client.Conn()
	conn.Connect()
	for ctx.Err() == nil {
		state := conn.GetState()
		if state == connectivity.Ready {
			out.Ready = true
			break
		}
		if state == connectivity.Shutdown || !conn.WaitForStateChange(ctx, state) {
			break
		}
	}
	return out.Normalize()
}

func (h *RunsHandler) ActionAvailability(ctx context.Context) modules.CapabilityAvailability {
	if probe, ok := h.tapeAdmin().(modules.AvailabilityProbe); ok {
		return probe.Availability(ctx)
	}
	return modules.CapabilityAvailability{Enabled: true, Configured: true,
		ReasonCode: "readiness_unknown", Reason: "The run backend does not expose an availability probe."}.Normalize()
}
