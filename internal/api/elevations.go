package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
)

const (
	elevationHeaderID          = "X-Aiplex-Elevation-Id"
	defaultApprovalsListLimit  = 100
	maxApprovalsListLimit      = 500
	devSelfApprovalOptInHeader = "X-Aiplex-Dev-Allow-Self-Approval"
)

// ElevationHandler serves tenant-scoped JIT step-up approval workflows under /api/v1/approvals.
type ElevationHandler struct {
	Store       *elevation.Store
	Tenant      TenantResolver
	Alerts      alerts.EventSink
	PublicURL   string
	Development bool
	Now         func() time.Time
}

// NewElevationHandler constructs an ElevationHandler.
func NewElevationHandler(store *elevation.Store, tenant TenantResolver, alertSink alerts.EventSink, publicURL string, development bool) *ElevationHandler {
	return &ElevationHandler{
		Store:       store,
		Tenant:      tenant,
		Alerts:      alertSink,
		PublicURL:   publicURL,
		Development: development,
		Now:         time.Now,
	}
}

func (h *ElevationHandler) currentTime() time.Time {
	if h != nil && h.Now != nil {
		return h.Now().UTC()
	}
	return time.Now().UTC()
}

// Mount registers /api/v1/approvals routes on r.
func (h *ElevationHandler) Mount(r chi.Router) {
	r.Route("/approvals", func(r chi.Router) {
		r.Get("/", h.List)
		r.Get("/{id}", h.Get)
		r.Post("/{id}/approve", h.Approve)
		r.Post("/{id}/deny", h.Deny)
		r.Post("/{id}/revoke", h.Revoke)
	})
}

type elevationDecisionBody struct {
	Reason string `json:"reason,omitempty"`
}

func decodeOptionalDecisionReason(r *http.Request) (string, error) {
	if r == nil || r.Body == nil {
		return "", nil
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 8192+1))
	if err != nil {
		return "", errors.New("unreadable request body")
	}
	if len(data) > 8192 {
		return "", errors.New("request body exceeds maximum size")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return "", nil
	}
	var body elevationDecisionBody
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return "", errors.New("invalid JSON payload")
	}
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		return "", errors.New("unexpected trailing JSON token")
	}
	return body.Reason, nil
}

func isOperatorPrincipal(r *http.Request, development bool) bool {
	identity := GetWIFIdentity(r.Context())
	if identity != nil && identity.ActorID != "" {
		return false
	}
	return privilegedOrDevelopment(r, development, models.RoleAdmin, models.RoleDeployer)
}

func buildApproverFromRequest(r *http.Request, development bool) (elevation.Approver, error) {
	identity := GetWIFIdentity(r.Context())
	access := GetWIFAccess(r.Context())
	if identity == nil || identity.PrincipalID == "" {
		if development {
			allowSelf := strings.EqualFold(strings.TrimSpace(r.Header.Get(devSelfApprovalOptInHeader)), "true")
			return elevation.Approver{
				PrincipalID:       DevLocalPrincipalID,
				Roles:             []string{string(models.RoleAdmin)},
				AllowSelfApproval: allowSelf,
			}, nil
		}
		return elevation.Approver{}, errors.New("verified identity required")
	}
	if identity.ActorID != "" {
		return elevation.Approver{}, errors.New("workload/agent identities cannot decide step-up approvals")
	}
	var roles []string
	if access != nil {
		roles = make([]string, 0, len(access.Roles))
		for _, role := range access.Roles {
			roles = append(roles, string(role))
		}
	} else if development {
		roles = []string{string(models.RoleAdmin)}
	}
	var groups []string
	if view, known := auth.VerifiedIdentityGroups(identity, time.Now()); known && len(view.IDs) > 0 {
		groups = make([]string, 0, len(view.IDs))
		for _, g := range view.IDs {
			groups = append(groups, g)
			if view.Source != "" {
				groups = append(groups, view.Source+":"+g)
			}
		}
	}
	allowSelf := development && strings.EqualFold(strings.TrimSpace(r.Header.Get(devSelfApprovalOptInHeader)), "true")
	return elevation.Approver{
		PrincipalID:       identity.PrincipalID,
		Roles:             roles,
		Groups:            groups,
		AllowSelfApproval: allowSelf,
	}, nil
}

func (h *ElevationHandler) writeElevationError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, elevation.ErrNotFound):
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "approval request not found")
	case errors.Is(err, elevation.ErrSelfApproval):
		Error(w, r, http.StatusForbidden, "SELF_APPROVAL_FORBIDDEN", "requesters cannot approve their own step-up request")
	case errors.Is(err, elevation.ErrForbidden):
		Error(w, r, http.StatusForbidden, "APPROVAL_FORBIDDEN", err.Error())
	case errors.Is(err, elevation.ErrJustificationRequired):
		Error(w, r, http.StatusBadRequest, "JUSTIFICATION_REQUIRED", "a decision reason/justification is required by policy")
	case errors.Is(err, elevation.ErrInvalid):
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
	case errors.Is(err, elevation.ErrExpired), errors.Is(err, elevation.ErrInvalidTransition), errors.Is(err, elevation.ErrConflict):
		Error(w, r, http.StatusConflict, "APPROVAL_CONFLICT", err.Error())
	default:
		Error(w, r, http.StatusServiceUnavailable, "APPROVAL_UNAVAILABLE", "approval store error")
	}
}

// List returns tenant-scoped elevation requests. Operators see tenant-wide requests;
// non-operators see only their own requests.
// GET /api/v1/approvals
func (h *ElevationHandler) List(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "APPROVAL_UNAVAILABLE", "approval service unavailable")
		return
	}
	tenant, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "APPROVAL_UNAVAILABLE", "approval store unavailable")
		return
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID == "" {
		if !h.Development {
			Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
			return
		}
	}

	q := r.URL.Query()
	filter := elevation.Filter{
		Status:      strings.TrimSpace(q.Get("status")),
		PrincipalID: strings.TrimSpace(q.Get("principal_id")),
		Plane:       strings.TrimSpace(q.Get("plane")),
		Limit:       defaultApprovalsListLimit,
	}
	if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
		lim, pErr := strconv.Atoi(rawLimit)
		if pErr != nil || lim < 1 || lim > maxApprovalsListLimit {
			Error(w, r, http.StatusBadRequest, "INVALID_QUERY", "limit must be between 1 and 500")
			return
		}
		filter.Limit = lim
	}

	if !isOperatorPrincipal(r, h.Development) {
		principal := ""
		if identity != nil {
			principal = identity.PrincipalID
		}
		if filter.PrincipalID != "" && filter.PrincipalID != principal {
			w.Header().Set("Cache-Control", "no-store")
			JSON(w, http.StatusOK, map[string]any{"approvals": []elevation.Request{}})
			return
		}
		filter.PrincipalID = principal
	}

	items, err := h.Store.List(r.Context(), tenant, filter)
	if err != nil {
		h.writeElevationError(w, r, err)
		return
	}
	if items == nil {
		items = []elevation.Request{}
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, map[string]any{"approvals": items})
}

// Get retrieves one elevation request visible to the caller, returning 404 otherwise.
// GET /api/v1/approvals/{id}
func (h *ElevationHandler) Get(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "APPROVAL_UNAVAILABLE", "approval service unavailable")
		return
	}
	tenant, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "APPROVAL_UNAVAILABLE", "approval store unavailable")
		return
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID == "" {
		if !h.Development {
			Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
			return
		}
	}
	id := idParam(r)
	req, err := h.Store.Get(r.Context(), tenant, id)
	if err != nil {
		if errors.Is(err, elevation.ErrNotFound) || errors.Is(err, elevation.ErrInvalid) {
			Error(w, r, http.StatusNotFound, "NOT_FOUND", "approval request not found")
			return
		}
		h.writeElevationError(w, r, err)
		return
	}
	if !isOperatorPrincipal(r, h.Development) {
		if identity == nil || req.PrincipalID != identity.PrincipalID {
			Error(w, r, http.StatusNotFound, "NOT_FOUND", "approval request not found")
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, req)
}

func (h *ElevationHandler) decide(w http.ResponseWriter, r *http.Request, op string) {
	if h == nil || h.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "APPROVAL_UNAVAILABLE", "approval service unavailable")
		return
	}
	tenant, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	if h.Store == nil {
		Error(w, r, http.StatusServiceUnavailable, "APPROVAL_UNAVAILABLE", "approval store unavailable")
		return
	}
	approver, err := buildApproverFromRequest(r, h.Development)
	if err != nil {
		Error(w, r, http.StatusForbidden, "APPROVAL_FORBIDDEN", err.Error())
		return
	}
	reason, err := decodeOptionalDecisionReason(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	id := idParam(r)
	existing, err := h.Store.Get(r.Context(), tenant, id)
	if err != nil {
		h.writeElevationError(w, r, err)
		return
	}
	// Fail closed: if the policy rule did not name explicit approver roles/groups,
	// require an operator (or the requester themselves for revoke only).
	switch op {
	case "approve", "deny":
		if len(existing.ApproverRoles) == 0 && len(existing.ApproverGroups) == 0 && !isOperatorPrincipal(r, h.Development) {
			Error(w, r, http.StatusForbidden, "APPROVAL_FORBIDDEN", "operator role is required to decide unrestricted approval requests")
			return
		}
	case "revoke":
		if existing.PrincipalID != approver.PrincipalID && !isOperatorPrincipal(r, h.Development) {
			Error(w, r, http.StatusForbidden, "APPROVAL_FORBIDDEN", "only an operator or request owner may revoke this grant")
			return
		}
	}

	now := h.currentTime()
	var updated elevation.Request
	switch op {
	case "approve":
		updated, err = h.Store.Approve(r.Context(), tenant, id, approver, reason, now)
	case "deny":
		updated, err = h.Store.Deny(r.Context(), tenant, id, approver, reason, now)
	case "revoke":
		updated, err = h.Store.Revoke(r.Context(), tenant, id, approver, reason, now)
	}
	if err != nil {
		h.writeElevationError(w, r, err)
		return
	}
	emitApprovalDecidedAlert(h.Alerts, tenant, updated)
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, updated)
}

// Approve transitions a pending elevation request to approved via CAS.
// POST /api/v1/approvals/{id}/approve
func (h *ElevationHandler) Approve(w http.ResponseWriter, r *http.Request) {
	h.decide(w, r, "approve")
}

// Deny transitions a pending elevation request to denied via CAS.
// POST /api/v1/approvals/{id}/deny
func (h *ElevationHandler) Deny(w http.ResponseWriter, r *http.Request) {
	h.decide(w, r, "deny")
}

// Revoke transitions an approved elevation grant to revoked via CAS.
// POST /api/v1/approvals/{id}/revoke
func (h *ElevationHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	h.decide(w, r, "revoke")
}

type stepUpChallenge struct {
	ElevationID     string
	WWWAuthenticate string
	ExpiresAt       string
	PolicyID        string
	RuleID          string
	Message         string
}

func canonicalizeArgsBytes(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return trimmed
	}
	canon, err := receipts.CanonicalJSON(v)
	if err != nil {
		return trimmed
	}
	return canon
}

func (h *ConnectedHandler) resolveStepUpApproval(
	ctx context.Context,
	r *http.Request,
	tenant, plane, resourceID, action, canonicalURI string,
	rawArgs []byte,
	dec accesspolicy.StackDecision,
	usage *usageCapture,
) (approvedID string, challenge *stepUpChallenge, statusErr *execution.StatusError) {
	if h == nil || h.Elevations == nil {
		usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, "approval_unavailable")
		return "", nil, &execution.StatusError{
			Status:  http.StatusServiceUnavailable,
			Code:    "APPROVAL_UNAVAILABLE",
			Message: "step-up approval service is unavailable; operation refused",
		}
	}

	match, authErr := buildStepUpCallerMatch(r, canonicalURI, rawArgs, h.Development, dec, usage)
	if authErr != nil {
		return "", nil, authErr
	}
	now := h.now()

	if elevID := strings.TrimSpace(r.Header.Get(elevationHeaderID)); elevID != "" {
		return h.consumeExplicitElevation(ctx, tenant, elevID, match, now, dec, usage)
	}

	approvedID, consumed, stepErr := h.tryReuseApprovedElevation(ctx, tenant, match, now, dec, usage)
	if consumed || stepErr != nil {
		return approvedID, nil, stepErr
	}

	return h.issueStepUpChallenge(ctx, r, tenant, plane, resourceID, action, match, now, dec, usage)
}

func buildStepUpCallerMatch(r *http.Request, canonicalURI string, rawArgs []byte, dev bool, dec accesspolicy.StackDecision, usage *usageCapture) (elevation.CallerMatch, *execution.StatusError) {
	var principalID, actorID string
	if identity := GetWIFIdentity(r.Context()); identity != nil && identity.PrincipalID != "" {
		principalID = identity.PrincipalID
		actorID = identity.ActorID
	} else if dev && strings.HasPrefix(r.URL.Path, "/api/") {
		principalID = DevLocalPrincipalID
	} else {
		usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, "unauthenticated")
		return elevation.CallerMatch{}, &execution.StatusError{
			Status:  http.StatusUnauthorized,
			Code:    "UNAUTHENTICATED",
			Message: "verified identity required for step-up approval",
		}
	}
	argsDigest := ""
	if canon := canonicalizeArgsBytes(rawArgs); len(canon) > 0 {
		argsDigest = elevation.ComputeArgsDigest(canon)
	}
	return elevation.CallerMatch{
		PrincipalID:  principalID,
		ActorID:      actorID,
		CanonicalURI: canonicalURI,
		ArgsDigest:   argsDigest,
	}, nil
}

func (h *ConnectedHandler) consumeExplicitElevation(ctx context.Context, tenant, elevID string, match elevation.CallerMatch, now time.Time, dec accesspolicy.StackDecision, usage *usageCapture) (string, *stepUpChallenge, *execution.StatusError) {
	consumed, err := h.Elevations.ConsumeGrant(ctx, tenant, elevID, match, now)
	if err != nil {
		usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, "approval_invalid")
		return "", nil, &execution.StatusError{
			Status:  http.StatusForbidden,
			Code:    "APPROVAL_INVALID",
			Message: elevationInvalidMessage(err),
		}
	}
	usage.setApprovalID(consumed.ID)
	return consumed.ID, nil, nil
}

func elevationInvalidMessage(err error) string {
	switch {
	case errors.Is(err, elevation.ErrExpired):
		return "step-up approval grant has expired"
	case errors.Is(err, elevation.ErrCallerMismatch):
		return "step-up approval grant does not match caller, resource, or arguments"
	case errors.Is(err, elevation.ErrNotFound):
		return "step-up approval grant was not found"
	default:
		return "step-up approval grant is invalid, expired, consumed, or does not match call parameters"
	}
}

func (h *ConnectedHandler) tryReuseApprovedElevation(ctx context.Context, tenant string, match elevation.CallerMatch, now time.Time, dec accesspolicy.StackDecision, usage *usageCapture) (string, bool, *execution.StatusError) {
	found, ok, err := h.Elevations.FindActiveApproved(ctx, tenant, match, now)
	if err != nil {
		usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, "approval_unavailable")
		return "", false, &execution.StatusError{
			Status:  http.StatusServiceUnavailable,
			Code:    "APPROVAL_UNAVAILABLE",
			Message: "step-up approval check unavailable; operation refused",
		}
	}
	if !ok {
		return "", false, nil
	}
	consumed, cErr := h.Elevations.ConsumeGrant(ctx, tenant, found.ID, match, now)
	if cErr == nil {
		usage.setApprovalID(consumed.ID)
		return consumed.ID, true, nil
	}
	if !errors.Is(cErr, elevation.ErrConflict) && !errors.Is(cErr, elevation.ErrExpired) && !errors.Is(cErr, elevation.ErrInvalidTransition) {
		usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, "approval_unavailable")
		return "", false, &execution.StatusError{
			Status:  http.StatusServiceUnavailable,
			Code:    "APPROVAL_UNAVAILABLE",
			Message: "step-up approval grant consumption failed",
		}
	}
	return "", false, nil
}

func (h *ConnectedHandler) issueStepUpChallenge(ctx context.Context, r *http.Request, tenant, plane, resourceID, action string, match elevation.CallerMatch, now time.Time, dec accesspolicy.StackDecision, usage *usageCapture) (string, *stepUpChallenge, *execution.StatusError) {
	var apID string
	if call := accessPointCallFrom(r.Context()); call != nil {
		apID = call.ID
	}
	grantTTL, maxUses, approverRoles, approverGroups, requireJustification := approvalSettingsFromDecision(dec.Approval)
	pending, created, err := h.Elevations.CreateOrReusePending(ctx, elevation.Request{
		TenantID:             tenant,
		CanonicalURI:         match.CanonicalURI,
		Plane:                plane,
		ResourceID:           resourceID,
		Action:               action,
		ArgsDigest:           match.ArgsDigest,
		PrincipalID:          match.PrincipalID,
		ActorID:              match.ActorID,
		AccessPointID:        apID,
		PolicyID:             dec.PolicyID,
		RuleID:               dec.RuleID,
		ApproverRoles:        approverRoles,
		ApproverGroups:       approverGroups,
		RequireJustification: requireJustification,
		Justification:        dec.Message,
		GrantTTLSeconds:      grantTTL,
		MaxUses:              maxUses,
		RequestID:            GetRequestID(r.Context()),
	}, now)
	if err != nil {
		usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, "approval_unavailable")
		return "", nil, &execution.StatusError{
			Status:  http.StatusServiceUnavailable,
			Code:    "APPROVAL_UNAVAILABLE",
			Message: "failed to record step-up approval request",
		}
	}
	if created {
		emitApprovalRequiredAlert(h.alertSink(), tenant, pending)
	}

	approvalURL := ""
	if strings.TrimSpace(h.PublicURL) != "" {
		approvalURL = strings.TrimRight(strings.TrimSpace(h.PublicURL), "/") + "/approvals?id=" + url.QueryEscape(pending.ID)
	}
	wwwAuth := elevation.BuildWWWAuthenticateHeader(pending, approvalURL)
	msg := dec.Message
	if msg == "" {
		msg = "operation requires step-up approval (" + pending.ID + ")"
	}
	usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, "approval_required")

	ch := &stepUpChallenge{
		ElevationID:     pending.ID,
		WWWAuthenticate: wwwAuth,
		ExpiresAt:       pending.ExpiresAt.UTC().Format(time.RFC3339),
		PolicyID:        dec.PolicyID,
		RuleID:          dec.RuleID,
		Message:         msg,
	}
	return "", ch, &execution.StatusError{
		Status:  http.StatusForbidden,
		Code:    "APPROVAL_REQUIRED",
		Message: msg,
		Headers: map[string]string{
			"WWW-Authenticate": wwwAuth,
			elevationHeaderID:  pending.ID,
		},
	}
}

func approvalSettingsFromDecision(spec *accesspolicy.ApprovalSpec) (grantTTL, maxUses int, roles, groups []string, requireJustification bool) {
	grantTTL = elevation.DefaultGrantTTLSeconds
	maxUses = elevation.DefaultMaxUses
	if spec == nil {
		return grantTTL, maxUses, nil, nil, false
	}
	if spec.TTLSeconds > 0 {
		grantTTL = spec.TTLSeconds
	}
	if spec.MaxUses > 0 {
		maxUses = spec.MaxUses
	}
	roles = append([]string(nil), spec.ApproverRoles...)
	for _, gr := range spec.ApproverGroups {
		if gr.Source != "" && gr.ID != "" {
			groups = append(groups, gr.Source+":"+gr.ID)
		} else if gr.ID != "" {
			groups = append(groups, gr.ID)
		}
	}
	return grantTTL, maxUses, roles, groups, spec.RequireJustification
}
