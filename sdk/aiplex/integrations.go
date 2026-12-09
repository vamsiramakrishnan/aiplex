package aiplex

import (
	"context"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/envoylite"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
)

// Probe statuses reported by /api/v1/platform/posture and /readyz?verbose (H10).
const (
	ProbeHealthy    = "healthy"
	ProbeUnhealthy  = "unhealthy"
	ProbeNotChecked = "not_checked"
)

// SubsystemProbe describes one platform subsystem check in readiness and posture views.
type SubsystemProbe struct {
	Name    string `json:"name"`
	Healthy bool   `json:"healthy"`
	Status  string `json:"status,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// PlatformPosture summarizes deployment-level storage, observability, and edge posture.
type PlatformPosture struct {
	StorageBackend          string `json:"storage_backend"`
	IAPEnabled              bool   `json:"iap_enabled"`
	OTelTracesExported      bool   `json:"otel_traces_exported"`
	OTelMetricsExported     bool   `json:"otel_metrics_exported"`
	OTelLogsExported        bool   `json:"otel_logs_exported"`
	DevelopmentMode         bool   `json:"development_mode"`
	RoleBindingPinsRequired bool   `json:"role_binding_pins_required"`
}

// PlatformPostureReport is returned by GET /api/v1/platform/posture.
type PlatformPostureReport struct {
	Posture         PlatformPosture  `json:"posture"`
	TenancyMode     string           `json:"tenancy_mode"`
	EnabledModules  []string         `json:"enabled_modules,omitempty"`
	IAPAudienceHint string           `json:"iap_audience_hint,omitempty"`
	PublicURL       string           `json:"public_url,omitempty"`
	License         string           `json:"license,omitempty"`
	Probes          []SubsystemProbe `json:"probes"`
}

// ReadinessReport is returned by GET /readyz (with optional verbose subsystem probes).
type ReadinessReport struct {
	Status string           `json:"status"`
	Error  string           `json:"error,omitempty"`
	Probes []SubsystemProbe `json:"probes,omitempty"`
}

// Integration MDM and EnvoyLite wire types alias pkg/mdm and pkg/envoylite.
type (
	MDMCatalog       = mdm.CatalogInfo
	MDMRenderRequest = mdm.Request
	MDMBundle        = mdm.Bundle
	EnvoyLiteRequest = envoylite.Request
	EnvoyLiteBundle  = envoylite.Bundle
)

// GetPlatformPosture returns deployment-wide storage, OTel, IAP, and subsystem
// probe status (GET /api/v1/platform/posture).
func (c *Client) GetPlatformPosture(ctx context.Context) (*PlatformPostureReport, error) {
	var out PlatformPostureReport
	if err := c.do(ctx, http.MethodGet, "/api/v1/platform/posture", nil, &out); err != nil {
		return nil, err
	}
	if out.Probes == nil {
		out.Probes = []SubsystemProbe{}
	}
	return &out, nil
}

// GetReadiness queries /readyz, optionally requesting verbose subsystem probes
// (GET /readyz?verbose=true).
func (c *Client) GetReadiness(ctx context.Context, verbose bool) (*ReadinessReport, error) {
	path := "/readyz"
	if verbose {
		path += "?verbose=true"
	}
	var out ReadinessReport
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetMDMCatalog lists supported MDM targets, OS targets, and clients.
func (c *Client) GetMDMCatalog(ctx context.Context) (*MDMCatalog, error) {
	var out MDMCatalog
	if err := c.do(ctx, http.MethodGet, "/api/v1/integrations/mdm/catalog", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RenderMDM renders a zero-secret MDM fleet enrollment bundle.
func (c *Client) RenderMDM(ctx context.Context, req MDMRenderRequest) (*MDMBundle, error) {
	var out MDMBundle
	if err := c.do(ctx, http.MethodPost, "/api/v1/integrations/mdm/render", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RenderEnvoyLite renders standalone or Kubernetes EnvoyLite integration manifests.
func (c *Client) RenderEnvoyLite(ctx context.Context, req EnvoyLiteRequest) (*EnvoyLiteBundle, error) {
	var out EnvoyLiteBundle
	if err := c.do(ctx, http.MethodPost, "/api/v1/integrations/envoylite/render", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
