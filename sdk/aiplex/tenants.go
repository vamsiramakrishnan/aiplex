package aiplex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// TenantSpec is the persisted tenant directory specification.
type TenantSpec = tenants.Spec

// TenantCounts summarizes configured resources in one tenant.
type TenantCounts struct {
	AccessPoints     int `json:"access_points"`
	AccessPolicies   int `json:"access_policies"`
	Budgets          int `json:"budgets"`
	ModelSurfaces    int `json:"model_surfaces"`
	ToolConnections  int `json:"tool_connections"`
	AgentConnections int `json:"agent_connections"`
	HookPolicies     int `json:"hook_policies"`
	AlertWebhooks    int `json:"alert_webhooks"`
}

// TenantUsage24h holds 24-hour ledger rollups for one tenant. Missing/unknown
// costs remain represented by UnknownCostRecords rather than zero.
type TenantUsage24h struct {
	Requests           int64                   `json:"requests"`
	Denied             int64                   `json:"denied"`
	Errors             int64                   `json:"errors"`
	UnknownCostRecords int64                   `json:"unknown_cost_records"`
	CostTotals         []usageledger.CostTotal `json:"cost_totals"`
}

// TenantView combines directory metadata with live counts and optional 24h usage.
type TenantView struct {
	ID         string          `json:"id"`
	Revision   uint64          `json:"revision"`
	Registered bool            `json:"registered"`
	IsHome     bool            `json:"is_home"`
	Spec       TenantSpec      `json:"spec"`
	Counts     TenantCounts    `json:"counts"`
	Usage24h   *TenantUsage24h `json:"usage_24h,omitempty"`
}

// TenantListResponse is returned by GET /api/v1/tenants.
type TenantListResponse struct {
	Tenants     []TenantView `json:"tenants"`
	TenancyMode string       `json:"tenancy_mode"`
	HomeTenant  string       `json:"home_tenant,omitempty"`
}

// CurrentTenantResponse is returned by GET /api/v1/tenant.
type CurrentTenantResponse struct {
	Tenant      TenantView `json:"tenant"`
	TenancyMode string     `json:"tenancy_mode"`
	HomeTenant  string     `json:"home_tenant,omitempty"`
}

func tenantPath(id string) (string, error) {
	if !tenants.ValidID(id) {
		return "", inputErr("tenant id %q is not canonical (expected [a-z0-9][a-z0-9._-]{0,62}, not starting with __)", id)
	}
	return "/api/v1/tenants/" + url.PathEscape(id), nil
}

// CurrentTenant returns the caller's verified tenant and deployment tenancy posture.
func (c *Client) CurrentTenant(ctx context.Context) (*CurrentTenantResponse, error) {
	var out CurrentTenantResponse
	if err := c.do(ctx, http.MethodGet, "/api/v1/tenant", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListTenants lists registered tenants and the home tenant (deployment admin).
func (c *Client) ListTenants(ctx context.Context, query string) (*TenantListResponse, error) {
	path := "/api/v1/tenants"
	if query != "" {
		path += "?q=" + url.QueryEscape(query)
	}
	var out TenantListResponse
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetTenant returns one tenant directory record and live counts (deployment admin).
func (c *Client) GetTenant(ctx context.Context, id string) (*TenantView, error) {
	path, err := tenantPath(id)
	if err != nil {
		return nil, err
	}
	var out TenantView
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PutTenant creates (expectedRevision 0) or updates a tenant directory entry.
func (c *Client) PutTenant(ctx context.Context, spec TenantSpec, expectedRevision uint64) (*TenantView, error) {
	if err := spec.Validate(); err != nil {
		return nil, inputErr("invalid tenant spec: %v", err)
	}
	path, err := tenantPath(spec.ID)
	if err != nil {
		return nil, err
	}
	var out TenantView
	if err := c.doWithHeaders(ctx, http.MethodPut, path, spec, &out, map[string]string{
		"If-Match": strconv.FormatUint(expectedRevision, 10),
	}); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteTenant removes a tenant directory entry (deployment admin).
func (c *Client) DeleteTenant(ctx context.Context, id string, expectedRevision uint64) error {
	path, err := tenantPath(id)
	if err != nil {
		return err
	}
	if expectedRevision == 0 {
		return inputErr("positive expected revision required")
	}
	return c.doWithHeaders(ctx, http.MethodDelete, path, nil, nil, map[string]string{
		"If-Match": strconv.FormatUint(expectedRevision, 10),
	})
}

// TenantSummary is the rich single-pane summary returned by GET /api/v1/tenants/{id}/summary.
type TenantSummary struct {
	Tenant       TenantView   `json:"tenant"`
	AccessPoints []string     `json:"access_points"`
	Budgets      []string     `json:"budgets"`
	RecentAudit  []AuditEvent `json:"recent_audit,omitempty"`
}

// GetTenantSummary returns a single-pane tenant summary including counts,
// 24h usage rollup, resource IDs, and recent audit events (deployment admin).
func (c *Client) GetTenantSummary(ctx context.Context, id string) (*TenantSummary, error) {
	path, err := tenantPath(id)
	if err != nil {
		return nil, err
	}
	var out TenantSummary
	if err := c.do(ctx, http.MethodGet, path+"/summary", nil, &out); err != nil {
		return nil, err
	}
	if out.AccessPoints == nil {
		out.AccessPoints = []string{}
	}
	if out.Budgets == nil {
		out.Budgets = []string{}
	}
	return &out, nil
}
