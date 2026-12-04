package modules

import "testing"

func TestAvailabilityNeverConfusesDisabledSimulationOrUnknownWithReady(t *testing.T) {
	cases := []struct {
		name  string
		input CapabilityAvailability
		state string
		ready bool
	}{
		{"disabled", CapabilityAvailability{Ready: true, Simulated: true}, "disabled", false},
		{"unconfigured", CapabilityAvailability{Enabled: true, Ready: true}, "unavailable", false},
		{"unready", CapabilityAvailability{Enabled: true, Configured: true}, "unavailable", false},
		{"simulation", CapabilityAvailability{Enabled: true, Ready: true, Simulated: true}, "simulated", false},
		{"ready", CapabilityAvailability{Enabled: true, Configured: true, Ready: true}, "ready", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.input.Normalize()
			if got.State != tc.state || got.Ready != tc.ready {
				t.Fatalf("got %+v", got)
			}
		})
	}
}
