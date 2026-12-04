package deploy

import (
	"context"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
)

func (*NoOpK8sClient) Availability(context.Context) modules.CapabilityAvailability {
	return modules.CapabilityAvailability{Enabled: true, Simulated: true,
		ReasonCode: "development_simulation", Reason: "Development mode simulates deployment; no Kubernetes resources are created."}.Normalize()
}

// Availability resolves configuration and makes a bounded read-only API probe.
// It does not claim RBAC permission for every resource a later plan may contain.
func (c *LiveK8sClient) Availability(ctx context.Context) modules.CapabilityAvailability {
	if c.dryRun {
		return modules.CapabilityAvailability{Enabled: true, Simulated: true,
			ReasonCode: "dry_run", Reason: "Dry-run mode renders deployment without creating resources."}.Normalize()
	}
	out := modules.CapabilityAvailability{Enabled: true}
	conn, err := c.connection()
	if err != nil {
		out.ReasonCode, out.Reason = "kubernetes_not_configured", "Configure in-cluster credentials or a supported kubeconfig to deploy instances."
		return out.Normalize()
	}
	out.Configured = true
	code, _, err := conn.do(ctx, http.MethodGet, conn.base+"/version", "", nil)
	if err != nil || code < 200 || code >= 300 {
		out.ReasonCode, out.Reason = "kubernetes_unavailable", "The configured Kubernetes API did not pass its availability probe."
		return out.Normalize()
	}
	out.Ready = true
	return out.Normalize()
}
