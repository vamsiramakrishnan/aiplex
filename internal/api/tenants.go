package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// TenantsHandler serves single-tenant posture and platform-admin multi-tenant
// directory endpoints. Tenant identity on tenant-scoped API routes is never
// overridden by these endpoints; they manage directory metadata and cross-tenant
// summaries for deployment-scoped platform admins.
type TenantsHandler struct {
	Store       resources.Store
	Ledger      usageledger.Store
	Audit       audit.Store
	Tenant      TenantResolver
	HomeTenant  string
	Development bool
}

// TenantCounts summarizes configured resources in one tenant.
type TenantCounts struct {
	AccessPoints     int `json:"access_points"`
	Budgets          int `json:"budgets"`
	ModelSurfaces    int `json:"model_surfaces"`
	ToolConnections  int `json:"tool_connections"`
	AgentConnections int `json:"agent_connections"`
	HookPolicies     int `json:"hook_policies"`
	AccessPolicies   int `json:"access_policies"`
	AlertWebhooks    int `json:"alert_webhooks"`
}

// TenantUsage24h holds 24-hour ledger rollups for one tenant. Missing/unknown
// costs stay represented by CostTotals + UnknownCostRecords (never coerced to 0).
type TenantUsage24h struct {
	Requests           int64                   `json:"requests"`
	Denied             int64                   `json:"denied"`
	Errors             int64                   `json:"errors"`
	UnknownCostRecords int64                   `json:"unknown_cost_records"`
	CostTotals         []usageledger.CostTotal `json:"cost_totals"`
}

// TenantView combines directory metadata with live counts and 24h usage.
type TenantView struct {
	ID         string          `json:"id"`
	Revision   uint64          `json:"revision"`
	Registered bool            `json:"registered"`
	IsHome     bool            `json:"is_home"`
	Spec       tenants.Spec    `json:"spec"`
	Counts     TenantCounts    `json:"counts"`
	Usage24h   *TenantUsage24h `json:"usage_24h,omitempty"`
}

// Mount registers current-tenant and platform-admin tenant directory routes.
func (h *TenantsHandler) Mount(r chi.Router) {
	r.Get("/tenant", h.GetCurrentTenant)
	r.Route("/tenants", func(r chi.Router) {
		r.Get("/", h.ListTenants)
		r.Get("/{id}", h.GetTenant)
		r.Put("/{id}", h.PutTenant)
		r.Delete("/{id}", h.DeleteTenant)
		r.Get("/{id}/summary", h.GetTenantSummary)
	})
}

// TenancyMode reports "multi" or "single" from a verified directory snapshot.
// The legacy string-only callback returns empty when the mode is unavailable.
func (h *TenantsHandler) TenancyMode(ctx context.Context) string {
	mode, _ := h.tenancyMode(ctx)
	return mode
}

func (h *TenantsHandler) tenancyMode(ctx context.Context) (string, error) {
	recs, err := h.listTenantDirectory(ctx)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	if h.HomeTenant != "" {
		seen[h.HomeTenant] = true
	}
	for _, r := range recs {
		seen[r.ID] = true
	}
	if len(seen) > 1 {
		return "multi", nil
	}
	return "single", nil
}

// GetCurrentTenant returns the caller's verified tenant and directory metadata.
// GET /api/v1/tenant (authenticated/tenant)
func (h *TenantsHandler) GetCurrentTenant(w http.ResponseWriter, r *http.Request) {
	tenantID, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	view, err := h.buildTenantView(r.Context(), tenantID, false)
	if err != nil {
		writeTenantReadError(w, r, err)
		return
	}
	mode, err := h.tenancyMode(r.Context())
	if err != nil {
		writeTenantReadError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{
		"tenant":       view,
		"tenancy_mode": mode,
		"home_tenant":  h.HomeTenant,
	})
}

// ListTenants lists registered tenants plus the home tenant with resource counts
// and 24h usage summaries.
// GET /api/v1/tenants (admin/deployment)
func (h *TenantsHandler) ListTenants(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	recs, err := h.listTenantDirectory(ctx)
	if err != nil {
		writeTenantReadError(w, r, err)
		return
	}
	byID := make(map[string]resources.Record, len(recs))
	ids := make([]string, 0, len(recs)+1)
	for _, rec := range recs {
		byID[rec.ID] = rec
		ids = append(ids, rec.ID)
	}
	if h.HomeTenant != "" {
		if _, ok := byID[h.HomeTenant]; !ok {
			ids = append(ids, h.HomeTenant)
		}
	}
	sort.Strings(ids)

	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	views := make([]TenantView, 0, len(ids))
	for _, id := range ids {
		var v TenantView
		if record, ok := byID[id]; ok {
			v, err = h.tenantViewFromRecord(ctx, record, id, true)
		} else {
			v, err = h.buildTenantView(ctx, id, true)
		}
		if err != nil {
			writeTenantReadError(w, r, err)
			return
		}
		if query != "" &&
			!strings.Contains(strings.ToLower(v.ID), query) &&
			!strings.Contains(strings.ToLower(v.Spec.DisplayName), query) &&
			!strings.Contains(strings.ToLower(v.Spec.Description), query) {
			continue
		}
		views = append(views, v)
	}
	mode := "single"
	if len(ids) > 1 {
		mode = "multi"
	}
	JSON(w, http.StatusOK, map[string]any{
		"tenants":      views,
		"tenancy_mode": mode,
		"home_tenant":  h.HomeTenant,
	})
}

// GetTenant returns one tenant directory record.
// GET /api/v1/tenants/{id} (admin/deployment)
func (h *TenantsHandler) GetTenant(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	view, err := h.buildTenantView(r.Context(), id, true)
	if err != nil {
		writeTenantReadError(w, r, err)
		return
	}
	if view.Registered {
		w.Header().Set("ETag", `"`+strconv.FormatUint(view.Revision, 10)+`"`)
	}
	JSON(w, http.StatusOK, view)
}

// PutTenant creates or updates a tenant directory entry using optimistic CAS.
// PUT /api/v1/tenants/{id} (admin/deployment)
func (h *TenantsHandler) PutTenant(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	expected, ok := parseResourceIfMatch(w, r)
	if !ok {
		return
	}
	var spec tenants.Spec
	if err := decodeStrictJSON(r, &spec); err != nil {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if spec.ID == "" {
		spec.ID = id
	}
	if spec.ID != id {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "body id must match URL id")
		return
	}
	if err := spec.Validate(); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_TENANT", err.Error())
		return
	}
	now := time.Now().UTC()
	if expected == 0 {
		spec.CreatedAt = now
	} else if existing, err := h.Store.Get(r.Context(), tenants.PlatformNamespace, tenants.Kind, id); err == nil {
		var prev tenants.Spec
		if json.Unmarshal(existing.Spec, &prev) == nil && !prev.CreatedAt.IsZero() {
			spec.CreatedAt = prev.CreatedAt
		}
	}
	if spec.CreatedAt.IsZero() {
		spec.CreatedAt = now
	}
	spec.UpdatedAt = now

	raw, err := json.Marshal(spec)
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "INTERNAL", "could not encode tenant")
		return
	}
	saved, err := h.Store.Put(r.Context(), resources.Record{
		TenantID: tenants.PlatformNamespace,
		Kind:     tenants.Kind,
		ID:       id,
		Spec:     raw,
	}, expected)
	if errors.Is(err, resources.ErrConflict) {
		Error(w, r, http.StatusPreconditionFailed, "REVISION_CONFLICT", "tenant revision conflict; reload and retry")
		return
	}
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "could not save tenant")
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatUint(saved.Revision, 10)+`"`)
	view, err := h.tenantViewFromRecord(r.Context(), saved, id, true)
	if err != nil {
		// The mutation committed. Keep its ETag and distinguish a failed view
		// projection from a failed write; never undo suspension or recovery.
		Error(w, r, http.StatusServiceUnavailable, "TENANT_VIEW_UNAVAILABLE", "tenant saved, but its detail view is unavailable; reload before retrying")
		return
	}
	JSON(w, http.StatusOK, view)
}

// DeleteTenant removes a tenant directory entry (with revision check).
// It refuses deletion of the deployment's active home tenant.
// DELETE /api/v1/tenants/{id} (admin/deployment)
func (h *TenantsHandler) DeleteTenant(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == h.HomeTenant && h.HomeTenant != "" {
		Error(w, r, http.StatusConflict, "HOME_TENANT_PROTECTED", "cannot delete the deployment's home tenant")
		return
	}
	expected, ok := parseResourceIfMatchRequired(w, r)
	if !ok {
		return
	}
	err := h.Store.Delete(r.Context(), tenants.PlatformNamespace, tenants.Kind, id, expected)
	if errors.Is(err, resources.ErrNotFound) {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "tenant not found")
		return
	}
	if errors.Is(err, resources.ErrConflict) {
		Error(w, r, http.StatusPreconditionFailed, "REVISION_CONFLICT", "tenant revision conflict")
		return
	}
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "could not delete tenant")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GetTenantSummary returns a rich single-pane summary for one tenant.
// GET /api/v1/tenants/{id}/summary (admin/deployment)
func (h *TenantsHandler) GetTenantSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := chi.URLParam(r, "id")
	view, err := h.buildTenantView(ctx, id, true)
	if err != nil {
		writeTenantReadError(w, r, err)
		return
	}
	aps, err := h.listTenantResources(ctx, id, AccessPointKind)
	if err != nil {
		writeTenantReadError(w, r, err)
		return
	}
	bdgs, err := h.listTenantResources(ctx, id, budgets.Kind)
	if err != nil {
		writeTenantReadError(w, r, err)
		return
	}
	var recentAudit []audit.Event
	if h.Audit != nil {
		page, err := h.Audit.List(ctx, id, audit.Filter{Limit: 10})
		if err != nil {
			writeTenantReadError(w, r, &tenants.Error{Code: tenants.CodeUnavailable})
			return
		}
		for _, event := range page.Events {
			if event.TenantID != id {
				writeTenantReadError(w, r, &tenants.Error{Code: tenants.CodeUnavailable})
				return
			}
		}
		recentAudit = page.Events
	}
	apIDs := make([]string, 0, len(aps))
	for _, a := range aps {
		apIDs = append(apIDs, a.ID)
	}
	budgetIDs := make([]string, 0, len(bdgs))
	for _, b := range bdgs {
		budgetIDs = append(budgetIDs, b.ID)
	}
	JSON(w, http.StatusOK, map[string]any{
		"tenant":        view,
		"access_points": apIDs,
		"budgets":       budgetIDs,
		"recent_audit":  recentAudit,
	})
}

func (h *TenantsHandler) buildTenantView(ctx context.Context, id string, includeUsage bool) (TenantView, error) {
	if h == nil || h.Store == nil {
		return TenantView{}, &tenants.Error{Code: tenants.CodeUnavailable}
	}
	if !tenants.ValidID(id) {
		return TenantView{}, resources.ErrNotFound
	}
	record, err := h.Store.Get(ctx, tenants.PlatformNamespace, tenants.Kind, id)
	if err == nil {
		return h.tenantViewFromRecord(ctx, record, id, includeUsage)
	}
	if !errors.Is(err, resources.ErrNotFound) || id != h.HomeTenant {
		return TenantView{}, err
	}
	// Only authoritative absence of the configured home tenant has the legacy
	// unregistered representation. Errors and malformed records never do.
	view := TenantView{
		ID:     id,
		IsHome: true,
		Spec: tenants.Spec{
			ID:            id,
			DisplayName:   id,
			Status:        tenants.StatusActive,
			IsolationTier: tenants.IsolationShared,
		},
	}
	return h.enrichTenantView(ctx, view, includeUsage)
}

func (h *TenantsHandler) tenantViewFromRecord(ctx context.Context, record resources.Record, id string, includeUsage bool) (TenantView, error) {
	spec, err := tenants.DecodeRecord(record, id)
	if err != nil {
		return TenantView{}, err
	}
	return h.enrichTenantView(ctx, TenantView{ID: id, IsHome: id == h.HomeTenant, Registered: true, Revision: record.Revision, Spec: spec}, includeUsage)
}

func (h *TenantsHandler) enrichTenantView(ctx context.Context, view TenantView, includeUsage bool) (TenantView, error) {
	for _, counter := range []struct {
		kind  string
		value *int
	}{
		{AccessPointKind, &view.Counts.AccessPoints},
		{budgets.Kind, &view.Counts.Budgets},
		{"model-surface", &view.Counts.ModelSurfaces},
		{"tool-connection", &view.Counts.ToolConnections},
		{"agent-connection", &view.Counts.AgentConnections},
		{HookPolicyKind, &view.Counts.HookPolicies},
		{AccessPolicyKind, &view.Counts.AccessPolicies},
		{"alert-webhook", &view.Counts.AlertWebhooks},
	} {
		list, err := h.listTenantResources(ctx, view.ID, counter.kind)
		if err != nil {
			return TenantView{}, err
		}
		*counter.value = len(list)
	}
	if includeUsage && h.Ledger != nil {
		since := time.Now().UTC().Add(-24 * time.Hour)
		sum, err := usageledger.Summarize(ctx, h.Ledger, view.ID, usageledger.SummaryQuery{
			Filter: usageledger.Filter{Since: since, Source: usageledger.SourceManaged},
		})
		if err != nil {
			return TenantView{}, &tenants.Error{Code: tenants.CodeUnavailable}
		}
		if sum.Truncated {
			// TenantUsage24h has no completeness field. Do not present a bounded
			// partial scan as the complete last-24-hour totals.
			return TenantView{}, &tenants.Error{Code: tenants.CodeUnavailable}
		}
		u := &TenantUsage24h{CostTotals: []usageledger.CostTotal{}}
		for _, g := range sum.Groups {
			u.Requests += g.Requests
			u.Denied += g.Denied
			u.Errors += g.Errors
			u.UnknownCostRecords += g.UnknownCostRecords
			u.CostTotals = append(u.CostTotals, g.Cost...)
		}
		view.Usage24h = u
	}
	return view, nil
}

func (h *TenantsHandler) listTenantDirectory(ctx context.Context) ([]resources.Record, error) {
	if h == nil || h.Store == nil {
		return nil, &tenants.Error{Code: tenants.CodeUnavailable}
	}
	records, err := h.Store.List(ctx, tenants.PlatformNamespace, tenants.Kind)
	if err != nil {
		return nil, &tenants.Error{Code: tenants.CodeUnavailable}
	}
	seen := make(map[string]bool, len(records))
	for _, record := range records {
		if _, err := tenants.DecodeRecord(record, record.ID); err != nil {
			return nil, err
		}
		if seen[record.ID] {
			return nil, &tenants.Error{Code: tenants.CodeUnavailable}
		}
		seen[record.ID] = true
	}
	return records, nil
}

func (h *TenantsHandler) listTenantResources(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	list, err := h.Store.List(ctx, tenant, kind)
	if err != nil {
		return nil, &tenants.Error{Code: tenants.CodeUnavailable}
	}
	seen := make(map[string]bool, len(list))
	for _, record := range list {
		if record.TenantID != tenant || record.Kind != kind || record.ID == "" || seen[record.ID] {
			return nil, &tenants.Error{Code: tenants.CodeUnavailable}
		}
		seen[record.ID] = true
	}
	return list, nil
}

func writeTenantReadError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, resources.ErrNotFound) {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "tenant not found")
		return
	}
	Error(w, r, http.StatusServiceUnavailable, tenants.CodeUnavailable, "tenant detail view is unavailable")
}

func parseResourceIfMatch(w http.ResponseWriter, r *http.Request) (uint64, bool) {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	if raw == "" {
		return 0, true
	}
	return parseStrictETag(w, r, raw)
}

func parseResourceIfMatchRequired(w http.ResponseWriter, r *http.Request) (uint64, bool) {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	if raw == "" {
		Error(w, r, http.StatusPreconditionRequired, "PRECONDITION_REQUIRED", "If-Match header with current revision is required")
		return 0, false
	}
	return parseStrictETag(w, r, raw)
}

func parseStrictETag(w http.ResponseWriter, r *http.Request, raw string) (uint64, bool) {
	if strings.HasPrefix(raw, "W/") || raw == "*" || strings.Contains(raw, ",") {
		Error(w, r, http.StatusBadRequest, "INVALID_PRECONDITION", "strong single numeric ETag required")
		return 0, false
	}
	trimmed := strings.Trim(raw, `"`)
	n, err := strconv.ParseUint(trimmed, 10, 64)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_PRECONDITION", "If-Match must contain a numeric revision")
		return 0, false
	}
	return n, true
}

func decodeStrictJSON(r *http.Request, out any) error {
	if r == nil || r.Body == nil {
		return errors.New("request body required")
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("request body must contain a single JSON value")
	}
	return nil
}
