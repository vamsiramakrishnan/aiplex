package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// ClientPlanRequest optionally projects access-point policies for one or more
// groups onto a saved client registration during POST /clients/registrations/{id}/plan.
type ClientPlanRequest struct {
	AccessPointID string                  `json:"access_point_id,omitempty"`
	Group         *accesspolicy.GroupRef  `json:"group,omitempty"`
	Groups        []accesspolicy.GroupRef `json:"groups,omitempty"`
	Desktop       bool                    `json:"desktop,omitempty"`
}

// ClientHandler registers clients and produces reviewed configuration plans.
// Tenant comes only from a host-supplied trusted identity resolver; destinations
// are looked up by reference in that same tenant, never accepted as request URLs.
type ClientHandler struct {
	store        resources.Store
	tenant       func(*http.Request) (string, error)
	profiles     *clientplex.Registry
	destinations clientplex.DestinationResolver
	ledger       usageledger.Store
	now          func() time.Time // the clock Verify reads; nil means time.Now
}

func NewClientHandler(store resources.Store, tenant func(*http.Request) (string, error), destinations clientplex.DestinationResolver) *ClientHandler {
	return &ClientHandler{store: store, tenant: tenant, destinations: destinations, profiles: clientplex.NewBuiltinRegistry()}
}

// WithLedger sets the usage ledger that Verify reads. Without it, verification
// is unavailable.
func (h *ClientHandler) WithLedger(l usageledger.Store) *ClientHandler {
	h.ledger = l
	return h
}

func (h *ClientHandler) tenantID(w http.ResponseWriter, r *http.Request) (string, bool) {
	if h.tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "TENANT_UNAVAILABLE", "tenant resolver unavailable")
		return "", false
	}
	tenant, e := h.tenant(r)
	if e != nil || tenant == "" {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "trusted tenant required")
		return "", false
	}
	return tenant, true
}
func (h *ClientHandler) Profiles(w http.ResponseWriter, r *http.Request) {
	JSON(w, http.StatusOK, h.profiles.Profiles())
}
func (h *ClientHandler) List(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenantID(w, r)
	if !ok {
		return
	}
	all, e := h.store.List(r.Context(), tenant, clientplex.Kind)
	if e != nil {
		h.failure(w, r, e)
		return
	}
	JSON(w, http.StatusOK, all)
}
func (h *ClientHandler) Get(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenantID(w, r)
	if !ok {
		return
	}
	record, e := h.store.Get(r.Context(), tenant, clientplex.Kind, r.PathValue("id"))
	if e != nil {
		h.failure(w, r, e)
		return
	}
	w.Header().Set("ETag", fmt.Sprintf("\"%d\"", record.Revision))
	JSON(w, http.StatusOK, record)
}
func (h *ClientHandler) Put(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenantID(w, r)
	if !ok {
		return
	}
	var registration clientplex.Registration
	if e := clientReadJSON(r, &registration); e != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REGISTRATION", e.Error())
		return
	}
	id := r.PathValue("id")
	if registration.ID != "" && registration.ID != id {
		Error(w, r, http.StatusBadRequest, "INVALID_REGISTRATION", "path and registration id differ")
		return
	}
	registration.ID = id
	if e := h.validateReferences(r.Context(), tenant, registration); e != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REFERENCE", e.Error())
		return
	}
	if _, e := h.profiles.BuildPlan(r.Context(), tenant, registration, h.destinations); e != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REGISTRATION", e.Error())
		return
	}
	expected, e := clientRevision(r, false)
	if e != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", e.Error())
		return
	}
	spec, _ := json.Marshal(registration)
	record, e := h.store.Put(r.Context(), resources.Record{TenantID: tenant, Kind: clientplex.Kind, ID: id, Spec: spec}, expected)
	if e != nil {
		h.failure(w, r, e)
		return
	}
	w.Header().Set("ETag", fmt.Sprintf("\"%d\"", record.Revision))
	status := http.StatusOK
	if expected == 0 {
		status = http.StatusCreated
	}
	JSON(w, status, record)
}
func (h *ClientHandler) Delete(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenantID(w, r)
	if !ok {
		return
	}
	expected, e := clientRevision(r, true)
	if e != nil {
		Error(w, r, http.StatusPreconditionRequired, "REVISION_REQUIRED", e.Error())
		return
	}
	if e = h.store.Delete(r.Context(), tenant, clientplex.Kind, r.PathValue("id"), expected); e != nil {
		h.failure(w, r, e)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (h *ClientHandler) Plan(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenantID(w, r)
	if !ok {
		return
	}
	var planReq ClientPlanRequest
	if r.Body != nil {
		rawBody, e := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
		if e != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "unreadable request body")
			return
		}
		if len(rawBody) > 1<<20 {
			Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "request body exceeds maximum size")
			return
		}
		if len(bytes.TrimSpace(rawBody)) > 0 {
			dec := json.NewDecoder(bytes.NewReader(rawBody))
			dec.DisallowUnknownFields()
			if e := dec.Decode(&planReq); e != nil {
				Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", e.Error())
				return
			}
			if e := dec.Decode(new(any)); e != io.EOF {
				Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "request must contain one JSON object")
				return
			}
		}
	}
	record, e := h.store.Get(r.Context(), tenant, clientplex.Kind, r.PathValue("id"))
	if e != nil {
		h.failure(w, r, e)
		return
	}
	var registration clientplex.Registration
	if e = json.Unmarshal(record.Spec, &registration); e != nil {
		h.failure(w, r, e)
		return
	}
	if e := h.validateReferences(r.Context(), tenant, registration); e != nil {
		Error(w, r, http.StatusConflict, "CLIENT_PLAN_UNAVAILABLE", e.Error())
		return
	}
	groups := make([]accesspolicy.GroupRef, 0, len(planReq.Groups)+1)
	groups = append(groups, planReq.Groups...)
	if planReq.Group != nil {
		groups = append(groups, *planReq.Group)
	}
	var policyWarnings []string
	if len(groups) > 0 {
		for _, g := range groups {
			if strings.TrimSpace(g.ID) == "" {
				Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "group.id is required")
				return
			}
		}
		projector, ok := h.destinations.(interface {
			ProjectAccessPointForGroup(context.Context, string, string, accesspolicy.GroupRef, time.Time) (accesspolicy.GroupProjection, error)
		})
		if !ok || projector == nil {
			Error(w, r, http.StatusServiceUnavailable, "ACCESS_POLICY_UNAVAILABLE", "access policy projection unavailable")
			return
		}
		apID := strings.TrimSpace(planReq.AccessPointID)
		if apID == "" {
			apID = strings.TrimSpace(registration.DestinationRef)
		}
		if apID == "" {
			Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "access_point_id is required when projecting group policies")
			return
		}
		now := time.Now().UTC()
		projections := make([]accesspolicy.GroupProjection, 0, len(groups))
		for _, g := range groups {
			proj, pErr := projector.ProjectAccessPointForGroup(r.Context(), tenant, apID, accesspolicy.GroupRef{
				Source: strings.TrimSpace(g.Source),
				ID:     strings.TrimSpace(g.ID),
			}, now)
			if pErr != nil {
				var statusErr *execution.StatusError
				if errors.As(pErr, &statusErr) && statusErr != nil {
					if statusErr.Status >= http.StatusInternalServerError {
						Error(w, r, statusErr.Status, statusErr.Code, statusErr.Message)
					} else {
						Error(w, r, http.StatusConflict, "CLIENT_PLAN_UNAVAILABLE", statusErr.Message)
					}
					return
				}
				Error(w, r, http.StatusServiceUnavailable, "ACCESS_POLICY_UNAVAILABLE", "access policy projection unavailable")
				return
			}
			projections = append(projections, proj)
		}
		if registration.GatewayServer != nil {
			declared := make(map[string]bool, len(registration.GatewayServer.Models))
			for _, m := range registration.GatewayServer.Models {
				declared[m.ID] = true
			}
			rules, warnings := clientplex.ProjectClaudeGatewayPolicies(projections, planReq.Desktop)
			filteredRules := make([]clientplex.GroupModelRule, 0, len(rules))
			omitted := false
			for _, rule := range rules {
				var kept []string
				for _, mid := range rule.Models {
					if declared[mid] {
						kept = append(kept, mid)
					} else {
						omitted = true
					}
				}
				if len(kept) > 0 {
					filteredRules = append(filteredRules, clientplex.GroupModelRule{
						Groups:  rule.Groups,
						Models:  kept,
						Desktop: rule.Desktop,
					})
				}
			}
			if omitted {
				policyWarnings = append(policyWarnings, "projected models absent from gateway_server.models were omitted from gateway_server.policies")
			}
			if len(filteredRules) == 0 {
				Error(w, r, http.StatusConflict, "CLIENT_PLAN_UNAVAILABLE", "no gateway_server.models remain permitted by access policy for the requested groups")
				return
			}
			gwCopy := *registration.GatewayServer
			gwCopy.Policies = filteredRules
			registration.GatewayServer = &gwCopy
			policyWarnings = append(policyWarnings, warnings...)
		} else {
			if len(projections) > 1 {
				Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "multiple groups are only supported for gateway_server registrations; provide one group")
				return
			}
			agy := clientplex.ProjectAntigravityModels(projections[0])
			if len(agy.AllowedModels) == 0 {
				Error(w, r, http.StatusConflict, "CLIENT_PLAN_UNAVAILABLE", fmt.Sprintf("no models are allowed by access policy for group %q", groups[0].ID))
				return
			}
			if registration.ModelID != "" && !slices.Contains(agy.AllowedModels, registration.ModelID) {
				Error(w, r, http.StatusConflict, "CLIENT_PLAN_UNAVAILABLE", fmt.Sprintf("registered model_id %q is denied by access policy for group %q", registration.ModelID, groups[0].ID))
				return
			}
			if registration.Mode != "direct" {
				registration.AllowedModels = agy.AllowedModels
			}
			if registration.ModelID == "" {
				registration.ModelID = agy.DefaultModel
			}
			policyWarnings = append(policyWarnings, agy.Warnings...)
		}
	}
	plan, e := h.profiles.BuildPlan(r.Context(), tenant, registration, h.destinations)
	if e != nil {
		Error(w, r, http.StatusConflict, "CLIENT_PLAN_UNAVAILABLE", e.Error())
		return
	}
	plan.Warnings = append(plan.Warnings, policyWarnings...)
	if len(groups) == 0 {
		h.stampVerification(r.Context(), tenant, record, registration, &plan)
	}
	JSON(w, http.StatusOK, plan)
}
func (h *ClientHandler) failure(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, resources.ErrNotFound):
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "client registration not found")
	case errors.Is(e, resources.ErrConflict):
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "client registration changed; read the current revision")
	default:
		Error(w, r, http.StatusInternalServerError, "CLIENT_STORE_ERROR", "client registration store unavailable")
	}
}
func clientReadJSON(r *http.Request, v any) error {
	decoder := json.NewDecoder(io.LimitReader(r.Body, (1<<20)+1))
	decoder.DisallowUnknownFields()
	if e := decoder.Decode(v); e != nil {
		if strings.Contains(e.Error(), `unknown field "platform"`) {
			return fmt.Errorf(`platform is no longer a registration field and must be removed from the document; it never changed a plan`)
		}
		return e
	}
	if e := decoder.Decode(new(any)); e != io.EOF {
		return fmt.Errorf("request must contain one JSON object")
	}
	return nil
}
func clientRevision(r *http.Request, required bool) (uint64, error) {
	raw := r.Header.Get("If-Match")
	if raw == "" {
		if required {
			return 0, fmt.Errorf("If-Match revision required")
		}
		return 0, nil
	}
	if strings.HasPrefix(raw, "\"") {
		if len(raw) < 3 || !strings.HasSuffix(raw, "\"") {
			return 0, fmt.Errorf("invalid If-Match revision")
		}
		raw = raw[1 : len(raw)-1]
	}
	value, e := strconv.ParseUint(raw, 10, 64)
	if e != nil || value == 0 {
		return 0, fmt.Errorf("If-Match must contain a positive numeric revision")
	}
	return value, nil
}

func (h *ClientHandler) validateReferences(ctx context.Context, tenant string, r clientplex.Registration) error {
	if r.NetworkProfileRef != "" {
		if _, e := h.store.Get(ctx, tenant, "network-profile", r.NetworkProfileRef); e != nil {
			return fmt.Errorf("network profile is unavailable in this tenant")
		}
	}
	return nil
}
