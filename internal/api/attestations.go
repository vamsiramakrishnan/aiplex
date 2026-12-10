package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/attestation"
	"github.com/vamsiramakrishnan/aiplex/pkg/capability"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const (
	maxAttestationRequestBytes  = 4 << 20
	maxExplanationAttestations  = 64
	defaultAttestationListLimit = 100
)

// AttestationHandler serves tenant-scoped workspace snapshot and sandbox posture attestations.
type AttestationHandler struct {
	Store       *attestation.Store
	Tenant      TenantResolver
	Development bool
}

// NewAttestationHandler constructs an AttestationHandler.
func NewAttestationHandler(store *attestation.Store, tenant TenantResolver, development bool) *AttestationHandler {
	return &AttestationHandler{
		Store:       store,
		Tenant:      tenant,
		Development: development,
	}
}

// Mount registers /api/v1/attestations routes on r.
func (h *AttestationHandler) Mount(r chi.Router) {
	r.Route("/attestations", func(r chi.Router) {
		r.Post("/", h.Create)
		r.Get("/", h.List)
		r.Get("/{id}", h.Get)
	})
}

type createAttestationRequest struct {
	ID                 string                        `json:"id,omitempty"`
	RunID              string                        `json:"run_id,omitempty"`
	RequestID          string                        `json:"request_id,omitempty"`
	AccessPointID      string                        `json:"access_point_id,omitempty"`
	CanonicalURI       string                        `json:"canonical_uri,omitempty"`
	Workspace          attestation.WorkspaceSnapshot `json:"workspace"`
	Sandbox            attestation.SandboxPosture    `json:"sandbox"`
	RunnerKeyID        string                        `json:"runner_key_id,omitempty"`
	RunnerPublicKeyPEM string                        `json:"runner_public_key_pem,omitempty"`
	RunnerSignature    string                        `json:"runner_signature,omitempty"`
}

func decodeStrictControlJSON(r *http.Request, maxBytes int64, dst any) error {
	if maxBytes <= 0 {
		maxBytes = maxAttestationRequestBytes
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return errors.New("unreadable request body")
	}
	if int64(len(data)) > maxBytes {
		return errors.New("request body exceeds maximum size")
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return errors.New("invalid JSON payload")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("unexpected trailing JSON token")
	}
	return nil
}

func callerAttestationVisibility(r *http.Request, development bool) ([]string, bool) {
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID == "" {
		if development {
			return nil, true
		}
		return []string{}, false
	}
	if identity.ActorID == "" && privilegedOrDevelopment(r, development, models.RoleAdmin, models.RoleDeployer) {
		return nil, true
	}
	if identity.ActorID != "" {
		return []string{identity.PrincipalID, identity.ActorID}, true
	}
	return []string{identity.PrincipalID}, true
}

// Create validates and stores a workspace snapshot attestation bound to the verified caller and tenant.
// POST /api/v1/attestations
func (h *AttestationHandler) Create(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "ATTESTATION_UNAVAILABLE", "attestation service is unavailable")
		return
	}
	tenant, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "ATTESTATION_UNAVAILABLE", "attestation store is unavailable")
		return
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID == "" {
		if !h.Development {
			Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
			return
		}
	}

	var req createAttestationRequest
	if err := decodeStrictControlJSON(r, maxAttestationRequestBytes, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}

	principalID := DevLocalPrincipalID
	actorID := ""
	if identity != nil {
		principalID = identity.PrincipalID
		actorID = identity.ActorID
	}

	canonicalURI := strings.TrimSpace(req.CanonicalURI)
	if canonicalURI == "" && strings.TrimSpace(req.RunnerSignature) == "" {
		targetID := strings.TrimSpace(req.RunID)
		if targetID == "" {
			targetID = strings.TrimSpace(req.RequestID)
		}
		if targetID != "" {
			canonicalURI = capability.ForWorkspace(tenant, targetID).String()
		}
	}

	att := attestation.WorkspaceAttestation{
		ID:                 strings.TrimSpace(req.ID),
		TenantID:           tenant,
		RunID:              strings.TrimSpace(req.RunID),
		RequestID:          strings.TrimSpace(req.RequestID),
		AccessPointID:      strings.TrimSpace(req.AccessPointID),
		CanonicalURI:       canonicalURI,
		PrincipalID:        principalID,
		ActorID:            actorID,
		Workspace:          req.Workspace,
		Sandbox:            req.Sandbox,
		RunnerKeyID:        strings.TrimSpace(req.RunnerKeyID),
		RunnerPublicKeyPEM: req.RunnerPublicKeyPEM,
		RunnerSignature:    strings.TrimSpace(req.RunnerSignature),
	}

	created, err := h.Store.Create(r.Context(), att)
	if err != nil {
		switch {
		case errors.Is(err, attestation.ErrInvalidSignature):
			Error(w, r, http.StatusBadRequest, "INVALID_SIGNATURE", err.Error())
		case errors.Is(err, attestation.ErrInvalid):
			Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		case errors.Is(err, attestation.ErrConflict):
			Error(w, r, http.StatusConflict, "CONFLICT", "workspace attestation already exists")
		default:
			Error(w, r, http.StatusServiceUnavailable, "ATTESTATION_UNAVAILABLE", "could not store workspace attestation")
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusCreated, created)
}

// List returns tenant-scoped workspace attestations visible to the verified caller.
// GET /api/v1/attestations
func (h *AttestationHandler) List(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "ATTESTATION_UNAVAILABLE", "attestation service is unavailable")
		return
	}
	tenant, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "ATTESTATION_UNAVAILABLE", "attestation store is unavailable")
		return
	}
	vis, ok := callerAttestationVisibility(r, h.Development)
	if !ok {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return
	}
	q := r.URL.Query()
	filter := attestation.Filter{
		RunID:             q.Get("run_id"),
		RequestID:         q.Get("request_id"),
		ActorID:           q.Get("actor_id"),
		PrincipalID:       q.Get("principal_id"),
		VisiblePrincipals: vis,
		Limit:             defaultAttestationListLimit,
	}
	if rawLimit := q.Get("limit"); rawLimit != "" {
		lim, pErr := strconv.Atoi(rawLimit)
		if pErr != nil || lim < 1 || lim > attestation.MaxLimit {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "limit must be an integer between 1 and 1000")
			return
		}
		filter.Limit = lim
	}

	items, err := h.Store.List(r.Context(), tenant, filter)
	if err != nil {
		if errors.Is(err, attestation.ErrInvalid) {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", err.Error())
			return
		}
		Error(w, r, http.StatusServiceUnavailable, "ATTESTATION_UNAVAILABLE", "could not list workspace attestations")
		return
	}
	if items == nil {
		items = []attestation.WorkspaceAttestation{}
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, map[string]any{"attestations": items})
}

// Get retrieves one workspace attestation if visible to the caller, returning 404 otherwise.
// GET /api/v1/attestations/{id}
func (h *AttestationHandler) Get(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "ATTESTATION_UNAVAILABLE", "attestation service is unavailable")
		return
	}
	tenant, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "ATTESTATION_UNAVAILABLE", "attestation store is unavailable")
		return
	}
	vis, ok := callerAttestationVisibility(r, h.Development)
	if !ok {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return
	}
	id := idParam(r)
	if id == "" {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "workspace attestation not found")
		return
	}
	att, err := h.Store.Get(r.Context(), tenant, id)
	if err != nil {
		if errors.Is(err, attestation.ErrNotFound) || errors.Is(err, attestation.ErrInvalid) {
			Error(w, r, http.StatusNotFound, "NOT_FOUND", "workspace attestation not found")
			return
		}
		Error(w, r, http.StatusServiceUnavailable, "ATTESTATION_UNAVAILABLE", "could not load workspace attestation")
		return
	}
	if !attestation.VisibleTo(att, vis) {
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "workspace attestation not found")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, att)
}

func (h *UsageHandler) populateExplanationAttestations(r *http.Request, tenant string, visibility []string, out *usageledger.Explanation) {
	if h == nil || h.Attestations == nil || out == nil || tenant == "" {
		return
	}
	reqIDs := make([]string, 0, len(out.Exchanges)+1)
	seenReq := map[string]bool{}
	if out.RequestID != "" {
		reqIDs = append(reqIDs, out.RequestID)
		seenReq[out.RequestID] = true
	}
	runIDs := make([]string, 0, len(out.Exchanges))
	seenRun := map[string]bool{}
	for _, ex := range out.Exchanges {
		if ex.RequestID != "" && !seenReq[ex.RequestID] {
			seenReq[ex.RequestID] = true
			reqIDs = append(reqIDs, ex.RequestID)
		}
		if ex.DelegationRunID != "" && !seenRun[ex.DelegationRunID] {
			seenRun[ex.DelegationRunID] = true
			runIDs = append(runIDs, ex.DelegationRunID)
		}
	}

	byID := map[string]attestation.WorkspaceAttestation{}
	for _, reqID := range reqIDs {
		items, err := h.Attestations.List(r.Context(), tenant, attestation.Filter{
			RequestID:         reqID,
			VisiblePrincipals: visibility,
			Limit:             maxExplanationAttestations,
		})
		if err != nil {
			continue
		}
		for _, item := range items {
			byID[item.ID] = item
		}
	}
	for _, runID := range runIDs {
		items, err := h.Attestations.List(r.Context(), tenant, attestation.Filter{
			RunID:             runID,
			VisiblePrincipals: visibility,
			Limit:             maxExplanationAttestations,
		})
		if err != nil {
			continue
		}
		for _, item := range items {
			byID[item.ID] = item
		}
	}
	if len(byID) == 0 {
		return
	}
	res := make([]attestation.WorkspaceAttestation, 0, len(byID))
	for _, item := range byID {
		res = append(res, item)
	}
	sort.Slice(res, func(i, j int) bool {
		if !res[i].CreatedAt.Equal(res[j].CreatedAt) {
			return res[i].CreatedAt.Before(res[j].CreatedAt)
		}
		return res[i].ID < res[j].ID
	})
	if len(res) > maxExplanationAttestations {
		res = res[:maxExplanationAttestations]
	}
	out.Attestations = res
}
