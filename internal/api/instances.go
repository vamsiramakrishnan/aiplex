package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

// InstanceHandler serves instance lifecycle endpoints.
type InstanceHandler struct {
	store  registry.InstanceHistoryStore
	engine *deploy.Engine
	Tenant TenantResolver
}

// NewInstanceHandler creates an instance API handler.
func NewInstanceHandler(store registry.InstanceHistoryStore, engine *deploy.Engine) *InstanceHandler {
	return &InstanceHandler{store: store, engine: engine}
}

// List returns all instances, optionally filtered by plane.
// GET /api/v1/instances?plane=mcplex
func (h *InstanceHandler) List(w http.ResponseWriter, r *http.Request) {
	plane := models.Plane(r.URL.Query().Get("plane"))
	instances, err := h.store.ListInstances(r.Context(), plane)
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "instance store unavailable")
		return
	}
	JSON(w, http.StatusOK, instances)
}

// Get returns a single instance by ID.
// GET /api/v1/instances/{id}
func (h *InstanceHandler) Get(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	inst, err := h.store.GetInstance(r.Context(), id)
	if err != nil {
		if errors.Is(err, registry.ErrNotFound) {
			Error(w, r, http.StatusNotFound, "NOT_FOUND", "instance not found")
			return
		}
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "instance store unavailable")
		return
	}
	JSON(w, http.StatusOK, inst)
}

// Deploy creates a new instance from a template.
// POST /api/v1/instances
func (h *InstanceHandler) Deploy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.Tenant != nil {
		tenant, err := h.Tenant(r)
		if err != nil || tenant == "" {
			Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
			return
		}
		ctx = deploy.WithTenant(ctx, tenant)
	}

	var req models.DeployRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "invalid request body")
		return
	}
	if req.Plane == "" || req.TemplateID == "" {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "plane and template_id are required")
		return
	}

	owner := extractOwner(r)

	inst, err := h.engine.Deploy(ctx, req.Plane, req.TemplateID, req.Config, owner, req.DisplayName)
	if err != nil {
		if errors.Is(err, deploy.ErrInvalidTenantConfig) {
			Error(w, r, http.StatusBadRequest, "INVALID_TENANT", err.Error())
			return
		}
		// runtime mutation rejection surfaces as 409.
		if errors.Is(err, deploy.ErrRuntimeMutation) {
			Error(w, r, http.StatusConflict, "RUNTIME_IMMUTABLE", err.Error())
			return
		}
		var failed *deploy.FailedDeploymentError
		if errors.As(err, &failed) && failed.InstanceID != "" {
			// A failed instance was stored; tell the caller which one.
			if accessPointRequest(r) {
				errorcode.Set(w.Header(), "DEPLOY_ERROR")
			}
			JSON(w, http.StatusInternalServerError, models.APIError{
				Code:      "DEPLOY_ERROR",
				Message:   "deployment failed",
				Details:   map[string]any{"instance_id": failed.InstanceID},
				RequestID: GetRequestID(r.Context()),
				TraceID:   telemetry.TraceID(r.Context()),
			})
			return
		}
		Error(w, r, http.StatusInternalServerError, "DEPLOY_ERROR", "deployment failed")
		return
	}
	JSON(w, http.StatusCreated, inst)
}

// Undeploy tears down an instance.
// DELETE /api/v1/instances/{id}
func (h *InstanceHandler) Undeploy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	owner := extractOwner(r)

	if err := h.engine.Undeploy(r.Context(), id, owner); err != nil {
		if errors.Is(err, registry.ErrNotFound) {
			Error(w, r, http.StatusNotFound, "NOT_FOUND", "instance not found")
			return
		}
		Error(w, r, http.StatusInternalServerError, "UNDEPLOY_ERROR", "undeploy failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// History returns the deploy history for an instance.
// GET /api/v1/instances/{id}/history
func (h *InstanceHandler) History(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	history, err := h.store.ListHistory(r.Context(), id, 50)
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "STORE_ERROR", "instance history unavailable")
		return
	}
	JSON(w, http.StatusOK, history)
}
