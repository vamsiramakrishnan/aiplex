package deploy

import (
	"context"

	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

// K8sClient abstracts Kubernetes operations.
// Production implementation uses client-go; tests use the no-op stub.
type K8sClient interface {
	// Apply creates or updates a K8s resource from YAML.
	Apply(ctx context.Context, manifest Manifest) error
	// Delete removes a K8s resource.
	Delete(ctx context.Context, apiVersion, kind, name, namespace string) error
}

// CapabilityDiscovery is an explicit opt-in to contacting newly deployed
// workloads. Unknown adapters, local stubs, and dry-runs retain template
// capabilities and never probe cluster-local service addresses.
type CapabilityDiscovery interface {
	CapabilityDiscoveryEnabled() bool
}

// ReadinessProber probes cluster workload readiness after deployment manifests
// are applied. Local stubs, dry-run clients, and gateway-only planes report
// not_checked without probing cluster endpoints.
type ReadinessProber interface {
	ProbeReadiness(ctx context.Context, inst *models.Instance) *models.InstanceReadiness
}

// NoOpK8sClient is a stub that logs operations without touching a real cluster.
// Used for local development and testing.
type NoOpK8sClient struct{}

func NewNoOpK8sClient() *NoOpK8sClient {
	return &NoOpK8sClient{}
}

func (*NoOpK8sClient) CapabilityDiscoveryEnabled() bool { return false }

func (*NoOpK8sClient) ProbeReadiness(_ context.Context, _ *models.Instance) *models.InstanceReadiness {
	return &models.InstanceReadiness{
		State:  models.ReadinessNotChecked,
		Detail: "no-op cluster client; workload readiness not checked",
	}
}

func (n *NoOpK8sClient) Apply(_ context.Context, m Manifest) error {
	log.Info().
		Str("kind", m.Kind).
		Str("name", m.Name).
		Str("namespace", m.Namespace).
		Msg("k8s apply (no-op)")
	return nil
}

func (n *NoOpK8sClient) Delete(_ context.Context, apiVersion, kind, name, namespace string) error {
	log.Info().
		Str("kind", kind).
		Str("name", name).
		Str("namespace", namespace).
		Msg("k8s delete (no-op)")
	return nil
}

// LiveK8sClient is implemented in k8s_live.go — applies manifests to a real
// cluster via kubectl with server-side apply semantics.
