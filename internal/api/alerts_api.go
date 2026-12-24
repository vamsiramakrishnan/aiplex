package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// AlertsHandler manages tenant-scoped proactive alerting webhooks.
type AlertsHandler struct {
	Store       resources.Store
	Tenant      TenantResolver
	Dispatcher  *alerts.Dispatcher
	Development bool
}

// WebhookRecord wraps a persisted alert webhook with its CAS revision.
type WebhookRecord struct {
	ID       string             `json:"id"`
	Revision uint64             `json:"revision"`
	Spec     alerts.WebhookSpec `json:"spec"`
}

// Mount registers /api/v1/alerts/* endpoints.
func (h *AlertsHandler) Mount(r chi.Router) {
	r.Route("/alerts", func(r chi.Router) {
		r.Get("/event-types", h.ListEventTypes)
		r.Get("/webhooks", h.ListWebhooks)
		r.Get("/webhooks/{id}", h.GetWebhook)
		r.Put("/webhooks/{id}", h.PutWebhook)
		r.Delete("/webhooks/{id}", h.DeleteWebhook)
		r.Post("/webhooks/{id}/test", h.TestWebhook)
	})
}

// ListTenantWebhooks lists decoded enabled/all webhook specs for background dispatch.
func (h *AlertsHandler) ListTenantWebhooks(ctx context.Context, tenantID string) ([]alerts.WebhookSpec, error) {
	recs, err := h.Store.List(ctx, tenantID, alerts.Kind)
	if err != nil {
		return nil, err
	}
	out := make([]alerts.WebhookSpec, 0, len(recs))
	for _, rec := range recs {
		if spec, ok := decodeWebhook(rec); ok {
			out = append(out, spec)
		}
	}
	return out, nil
}

// decodeWebhook reads a stored webhook. One that cannot be read gets no alerts,
// so it is logged.
func decodeWebhook(rec resources.Record) (alerts.WebhookSpec, bool) {
	var spec alerts.WebhookSpec
	if err := json.Unmarshal(rec.Spec, &spec); err != nil {
		log.Warn().Str("tenant_id", rec.TenantID).Str("webhook_id", rec.ID).Err(err).Msg("alert webhook cannot be read and gets no alerts")
		return spec, false
	}
	return spec, true
}

// ListEventTypes returns the alert events a webhook can subscribe to.
// GET /api/v1/alerts/event-types (authenticated/tenant)
func (h *AlertsHandler) ListEventTypes(w http.ResponseWriter, _ *http.Request) {
	JSON(w, http.StatusOK, alerts.EventCatalog())
}

// ListWebhooks returns all alert webhooks for the caller's tenant.
// GET /api/v1/alerts/webhooks (operator/tenant)
func (h *AlertsHandler) ListWebhooks(w http.ResponseWriter, r *http.Request) {
	tenantID, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	recs, err := h.Store.List(r.Context(), tenantID, alerts.Kind)
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "could not list alert webhooks")
		return
	}
	out := make([]WebhookRecord, 0, len(recs))
	for _, rec := range recs {
		if spec, ok := decodeWebhook(rec); ok {
			out = append(out, WebhookRecord{ID: rec.ID, Revision: rec.Revision, Spec: spec})
		}
	}
	JSON(w, http.StatusOK, map[string]any{"webhooks": out})
}

// GetWebhook returns one alert webhook.
// GET /api/v1/alerts/webhooks/{id} (operator/tenant)
func (h *AlertsHandler) GetWebhook(w http.ResponseWriter, r *http.Request) {
	tenantID, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	rec, err := h.Store.Get(r.Context(), tenantID, alerts.Kind, id)
	if errors.Is(err, resources.ErrNotFound) {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "alert webhook not found")
		return
	}
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "could not read alert webhook")
		return
	}
	var spec alerts.WebhookSpec
	if err := json.Unmarshal(rec.Spec, &spec); err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "corrupt alert webhook")
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatUint(rec.Revision, 10)+`"`)
	JSON(w, http.StatusOK, WebhookRecord{ID: rec.ID, Revision: rec.Revision, Spec: spec})
}

// PutWebhook creates or updates a tenant alert webhook with CAS revision checking.
// PUT /api/v1/alerts/webhooks/{id} (admin/tenant)
func (h *AlertsHandler) PutWebhook(w http.ResponseWriter, r *http.Request) {
	tenantID, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	expected, ok := parseResourceIfMatch(w, r)
	if !ok {
		return
	}
	// A webhook that does not say otherwise is enabled. Only a request has this
	// default: a stored webhook without the field stays off.
	spec := alerts.WebhookSpec{Enabled: true}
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
	if err := spec.Validate(h.Development); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_WEBHOOK", err.Error())
		return
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "INTERNAL", "could not encode webhook")
		return
	}
	saved, err := h.Store.Put(r.Context(), resources.Record{
		TenantID: tenantID,
		Kind:     alerts.Kind,
		ID:       id,
		Spec:     raw,
	}, expected)
	if errors.Is(err, resources.ErrConflict) {
		Error(w, r, http.StatusPreconditionFailed, "REVISION_CONFLICT", "webhook revision conflict")
		return
	}
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "could not save webhook")
		return
	}
	w.Header().Set("ETag", `"`+strconv.FormatUint(saved.Revision, 10)+`"`)
	JSON(w, http.StatusOK, WebhookRecord{ID: saved.ID, Revision: saved.Revision, Spec: spec})
}

// DeleteWebhook deletes one tenant alert webhook with revision check.
// DELETE /api/v1/alerts/webhooks/{id} (admin/tenant)
func (h *AlertsHandler) DeleteWebhook(w http.ResponseWriter, r *http.Request) {
	tenantID, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	expected, ok := parseResourceIfMatchRequired(w, r)
	if !ok {
		return
	}
	err = h.Store.Delete(r.Context(), tenantID, alerts.Kind, id, expected)
	if errors.Is(err, resources.ErrNotFound) {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "alert webhook not found")
		return
	}
	if errors.Is(err, resources.ErrConflict) {
		Error(w, r, http.StatusPreconditionFailed, "REVISION_CONFLICT", "webhook revision conflict")
		return
	}
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "could not delete webhook")
		return
	}
	if err := alerts.ForgetDeliveries(r.Context(), h.Store, tenantID, id); err != nil {
		// The webhook is gone. A new one with this ID would only miss the
		// conditions that this one has accepted.
		log.Warn().Str("tenant_id", tenantID).Str("webhook_id", id).Err(err).Msg("delivery record of a deleted alert webhook could not be removed")
	}
	w.WriteHeader(http.StatusNoContent)
}

// TestWebhook sends one content-free test notification to the configured webhook.
// POST /api/v1/alerts/webhooks/{id}/test (admin/tenant)
func (h *AlertsHandler) TestWebhook(w http.ResponseWriter, r *http.Request) {
	tenantID, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	id := chi.URLParam(r, "id")
	rec, err := h.Store.Get(r.Context(), tenantID, alerts.Kind, id)
	if errors.Is(err, resources.ErrNotFound) {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "alert webhook not found")
		return
	}
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "could not read alert webhook")
		return
	}
	var spec alerts.WebhookSpec
	if err := json.Unmarshal(rec.Spec, &spec); err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "corrupt alert webhook")
		return
	}
	ev := alerts.Event{
		ID:        alerts.NewEventID(),
		Type:      alerts.EventTest,
		Timestamp: time.Now().UTC(),
		TenantID:  tenantID,
		Severity:  "info",
		Title:     "AIPlex Alert Webhook Test",
		Summary:   "Test delivery from AIPlex control plane (content-free verification).",
	}
	dispatcher := h.Dispatcher
	if dispatcher == nil {
		dispatcher = alerts.NewDispatcher(nil, nil, h.Development)
		defer dispatcher.Close()
	}
	res, _ := dispatcher.Deliver(r.Context(), spec, ev)
	JSON(w, http.StatusOK, res)
}
