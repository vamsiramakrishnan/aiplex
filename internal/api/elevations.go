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
	"sync"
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

func buildApproverFromRequest(r *http.Request, development bool, now time.Time) (elevation.Approver, error) {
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
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if view, known := auth.VerifiedIdentityGroups(identity, now); known && len(view.IDs) > 0 {
		groups = make([]string, 0, len(view.IDs)*2)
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

func hasUnrestrictedApprovers(req elevation.Request) bool {
	if len(req.ApproverRequirements) > 0 {
		for _, r := range req.ApproverRequirements {
			if len(r.ApproverRoles) == 0 && len(r.ApproverGroups) == 0 {
				return true
			}
		}
		return false
	}
	return len(req.ApproverRoles) == 0 && len(req.ApproverGroups) == 0
}

func canDecideElevation(approver elevation.Approver, hasApprover, isOperator bool, req elevation.Request) bool {
	if !hasApprover {
		return false
	}
	if hasUnrestrictedApprovers(req) && !isOperator {
		return false
	}
	return elevation.CanDecide(approver, req)
}

func canViewElevation(callerPrincipal, callerActorID string, approver elevation.Approver, hasApprover, isOperator bool, req elevation.Request) bool {
	if isOperator {
		return true
	}
	if callerActorID != "" {
		return callerPrincipal != "" && req.PrincipalID == callerPrincipal && (req.ActorID == "" || req.ActorID == callerActorID)
	}
	if callerPrincipal != "" && req.PrincipalID == callerPrincipal {
		return true
	}
	return canDecideElevation(approver, hasApprover, false, req)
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
// non-operators see their own requests plus requests they are configured to approve.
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

	isOperator := isOperatorPrincipal(r, h.Development)
	requestedLimit := filter.Limit
	if !isOperator {
		filter.Limit = 0
	}
	items, err := h.Store.List(r.Context(), tenant, filter)
	if err != nil {
		h.writeElevationError(w, r, err)
		return
	}
	if !isOperator {
		callerPrincipal, callerActorID := callerIdentityFields(identity)
		approver, appErr := buildApproverFromRequest(r, h.Development, h.currentTime())
		items = filterVisibleElevations(items, callerPrincipal, callerActorID, approver, appErr == nil, requestedLimit)
	}
	if items == nil {
		items = []elevation.Request{}
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, map[string]any{"approvals": items})
}

func callerIdentityFields(identity *models.WIFIdentity) (string, string) {
	if identity == nil {
		return "", ""
	}
	return identity.PrincipalID, identity.ActorID
}

func filterVisibleElevations(rows []elevation.Request, callerPrincipal, callerActorID string, approver elevation.Approver, hasApprover bool, limit int) []elevation.Request {
	visible := make([]elevation.Request, 0, len(rows))
	for _, item := range rows {
		if !canViewElevation(callerPrincipal, callerActorID, approver, hasApprover, false, item) {
			continue
		}
		visible = append(visible, item)
		if limit > 0 && len(visible) >= limit {
			break
		}
	}
	return visible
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
		callerPrincipal, callerActorID := callerIdentityFields(identity)
		approver, appErr := buildApproverFromRequest(r, h.Development, h.currentTime())
		if !canViewElevation(callerPrincipal, callerActorID, approver, appErr == nil, false, req) {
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
	now := h.currentTime()
	approver, err := buildApproverFromRequest(r, h.Development, now)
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
	if !authorizeElevationDecision(w, r, op, approver, existing, h.Development) {
		return
	}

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

func authorizeElevationDecision(w http.ResponseWriter, r *http.Request, op string, approver elevation.Approver, existing elevation.Request, development bool) bool {
	isOperator := isOperatorPrincipal(r, development)
	switch op {
	case "approve", "deny":
		if hasUnrestrictedApprovers(existing) && !isOperator {
			Error(w, r, http.StatusForbidden, "APPROVAL_FORBIDDEN", "operator role is required to decide unrestricted approval requests")
			return false
		}
		if !canDecideElevation(approver, true, isOperator, existing) {
			Error(w, r, http.StatusForbidden, "APPROVAL_FORBIDDEN", "actor does not satisfy approver_roles or approver_groups")
			return false
		}
	case "revoke":
		if existing.PrincipalID != approver.PrincipalID && !canDecideElevation(approver, true, isOperator, existing) {
			Error(w, r, http.StatusForbidden, "APPROVAL_FORBIDDEN", "only an operator, configured approver, or request owner may revoke this grant")
			return false
		}
	}
	return true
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
	CanonicalURI    string
	Message         string
}

type stepUpScopeKey struct {
	TenantID          string
	PrincipalID       string
	ActorID           string
	AccessPointID     string
	CanonicalURI      string
	ArgsDigest        string
	PolicyID          string
	RuleID            string
	PolicyContextHash string
}

type stepUpScope struct {
	mu          sync.Mutex
	approved    map[stepUpScopeKey]string
	consumedIDs map[string]stepUpScopeKey
}

type stepUpScopeCtxKey struct{}

func withStepUpScope(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if stepUpScopeFrom(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, stepUpScopeCtxKey{}, &stepUpScope{
		approved:    make(map[stepUpScopeKey]string),
		consumedIDs: make(map[string]stepUpScopeKey),
	})
}

func stepUpScopeFrom(ctx context.Context) *stepUpScope {
	if ctx == nil {
		return nil
	}
	scope, _ := ctx.Value(stepUpScopeCtxKey{}).(*stepUpScope)
	return scope
}

func (s *stepUpScope) lookup(k stepUpScopeKey) (string, bool) {
	if s == nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.approved[k]
	return id, ok && id != ""
}

func (s *stepUpScope) consumedBy(id string) (stepUpScopeKey, bool) {
	if s == nil || id == "" {
		return stepUpScopeKey{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.consumedIDs[id]
	return k, ok
}

func (s *stepUpScope) record(k stepUpScopeKey, id string) {
	if s == nil || id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.approved[k] = id
	if s.consumedIDs == nil {
		s.consumedIDs = make(map[string]stepUpScopeKey)
	}
	s.consumedIDs[id] = k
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

	pendingTemplate, match, authErr := buildStepUpTemplate(r, tenant, plane, resourceID, action, canonicalURI, rawArgs, h.Development, dec, usage)
	if authErr != nil {
		return "", nil, authErr
	}
	scope := stepUpScopeFrom(ctx)
	if scope == nil && r != nil {
		scope = stepUpScopeFrom(r.Context())
	}
	scopeKey := stepUpScopeKey{
		TenantID:          tenant,
		PrincipalID:       match.PrincipalID,
		ActorID:           match.ActorID,
		AccessPointID:     match.AccessPointID,
		CanonicalURI:      match.CanonicalURI,
		ArgsDigest:        match.ArgsDigest,
		PolicyID:          match.PolicyID,
		RuleID:            match.RuleID,
		PolicyContextHash: match.PolicyContextHash,
	}
	if cachedID, ok := scope.lookup(scopeKey); ok {
		usage.setApprovalID(cachedID)
		return cachedID, nil, nil
	}

	now := h.now()

	if candidates := filterStepUpCandidates(explicitElevationIDs(r.Header), scope, scopeKey); len(candidates) > 0 {
		return h.resolveExplicitElevationCandidates(ctx, tenant, candidates, scope, scopeKey, match, now, dec, usage)
	}

	approvedID, consumed, stepErr := h.tryReuseApprovedElevation(ctx, tenant, match, now, dec, usage)
	if consumed || stepErr != nil {
		if stepErr == nil && approvedID != "" {
			scope.record(scopeKey, approvedID)
		}
		return approvedID, nil, stepErr
	}

	return h.issueStepUpChallenge(ctx, tenant, pendingTemplate, now, dec, usage)
}

func explicitElevationIDs(h http.Header) []string {
	if h == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var ids []string
	for _, raw := range h.Values(elevationHeaderID) {
		for _, part := range strings.Split(raw, ",") {
			id := strings.TrimSpace(part)
			if id == "" {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	return ids
}

func filterStepUpCandidates(ids []string, scope *stepUpScope, scopeKey stepUpScopeKey) []string {
	if len(ids) == 0 {
		return nil
	}
	var out []string
	for _, id := range ids {
		if ownerKey, ok := scope.consumedBy(id); ok && ownerKey != scopeKey {
			continue
		}
		out = append(out, id)
	}
	return out
}

func (h *ConnectedHandler) resolveExplicitElevationCandidates(
	ctx context.Context,
	tenant string,
	candidates []string,
	scope *stepUpScope,
	scopeKey stepUpScopeKey,
	match elevation.CallerMatch,
	now time.Time,
	dec accesspolicy.StackDecision,
	usage *usageCapture,
) (string, *stepUpChallenge, *execution.StatusError) {
	if len(candidates) == 1 {
		approvedID, ch, stepErr := h.consumeExplicitElevation(ctx, tenant, candidates[0], match, now, dec, usage)
		if stepErr == nil && approvedID != "" {
			scope.record(scopeKey, approvedID)
		}
		return approvedID, ch, stepErr
	}
	var firstErr, preferredErr error
	for _, elevID := range candidates {
		consumed, err := h.Elevations.ConsumeGrant(ctx, tenant, elevID, match, now)
		if err == nil {
			usage.setApprovalID(consumed.ID)
			scope.record(scopeKey, consumed.ID)
			return consumed.ID, nil, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if !errors.Is(err, elevation.ErrCallerMismatch) && preferredErr == nil {
			preferredErr = err
		}
	}
	reportErr := preferredErr
	if reportErr == nil {
		reportErr = firstErr
	}
	usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, "approval_invalid")
	return "", nil, &execution.StatusError{
		Status:  http.StatusForbidden,
		Code:    "APPROVAL_INVALID",
		Message: elevationInvalidMessage(reportErr),
	}
}

func buildStepUpTemplate(
	r *http.Request,
	tenant, plane, resourceID, action, canonicalURI string,
	rawArgs []byte,
	dev bool,
	dec accesspolicy.StackDecision,
	usage *usageCapture,
) (elevation.Request, elevation.CallerMatch, *execution.StatusError) {
	var principalID, actorID string
	if identity := GetWIFIdentity(r.Context()); identity != nil && identity.PrincipalID != "" {
		principalID = identity.PrincipalID
		actorID = identity.ActorID
	} else if dev && strings.HasPrefix(r.URL.Path, "/api/") {
		principalID = DevLocalPrincipalID
	} else {
		usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, "unauthenticated")
		return elevation.Request{}, elevation.CallerMatch{}, &execution.StatusError{
			Status:  http.StatusUnauthorized,
			Code:    "UNAUTHENTICATED",
			Message: "verified identity required for step-up approval",
		}
	}
	argsDigest := ""
	if canon := canonicalizeArgsBytes(rawArgs); len(canon) > 0 {
		argsDigest = elevation.ComputeArgsDigest(canon)
	}
	apID := accessPointIDFromRequest(r)
	grantTTL, maxUses, approverRoles, approverGroups, approverReqs, requireJustification := approvalSettingsFromDecision(dec)
	req := elevation.Request{
		TenantID:             tenant,
		CanonicalURI:         canonicalURI,
		Plane:                plane,
		ResourceID:           resourceID,
		Action:               action,
		ArgsDigest:           argsDigest,
		PrincipalID:          principalID,
		ActorID:              actorID,
		AccessPointID:        apID,
		PolicyID:             dec.PolicyID,
		RuleID:               dec.RuleID,
		ApproverRoles:        approverRoles,
		ApproverGroups:       approverGroups,
		ApproverRequirements: approverReqs,
		RequireJustification: requireJustification,
		Justification:        dec.Message,
		GrantTTLSeconds:      grantTTL,
		MaxUses:              maxUses,
		RequestID:            GetRequestID(r.Context()),
	}
	req.PolicyContextHash = elevation.ComputePolicyContextHash(req)
	match := elevation.CallerMatch{
		PrincipalID:       principalID,
		ActorID:           actorID,
		CanonicalURI:      canonicalURI,
		ArgsDigest:        argsDigest,
		AccessPointID:     apID,
		PolicyID:          dec.PolicyID,
		RuleID:            dec.RuleID,
		PolicyContextHash: req.PolicyContextHash,
	}
	return req, match, nil
}

func accessPointIDFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	if call := accessPointCallFrom(r.Context()); call != nil {
		return call.ID
	}
	return ""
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

func (h *ConnectedHandler) issueStepUpChallenge(ctx context.Context, tenant string, template elevation.Request, now time.Time, dec accesspolicy.StackDecision, usage *usageCapture) (string, *stepUpChallenge, *execution.StatusError) {
	pending, created, err := h.Elevations.CreateOrReusePending(ctx, template, now)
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
		CanonicalURI:    template.CanonicalURI,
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

func formatApprovalGroups(refs []accesspolicy.GroupRef) []string {
	if len(refs) == 0 {
		return nil
	}
	groups := make([]string, 0, len(refs))
	for _, gr := range refs {
		switch {
		case gr.Source != "" && gr.ID != "":
			groups = append(groups, gr.Source+":"+gr.ID)
		case gr.ID != "":
			groups = append(groups, gr.ID)
		}
	}
	return groups
}

func approvalSettingsFromDecision(dec accesspolicy.StackDecision) (grantTTL, maxUses int, roles, groups []string, reqs []elevation.ApproverRequirement, requireJustification bool) {
	spec := dec.Approval
	if spec == nil && len(dec.ApprovalRequirements) > 0 {
		spec = accesspolicy.CombineApprovalSpecs(dec.ApprovalRequirements)
	}
	spec = spec.Normalize()
	grantTTL = spec.TTLSeconds
	if grantTTL <= 0 {
		grantTTL = elevation.DefaultGrantTTLSeconds
	}
	maxUses = spec.MaxUses
	if maxUses <= 0 {
		maxUses = elevation.DefaultMaxUses
	}
	roles = append([]string(nil), spec.ApproverRoles...)
	groups = formatApprovalGroups(spec.ApproverGroups)
	requireJustification = spec.RequireJustification

	srcReqs := dec.ApprovalRequirements
	if len(srcReqs) == 0 {
		srcReqs = []accesspolicy.ApprovalRequirement{{
			PolicyID: dec.PolicyID,
			RuleID:   dec.RuleID,
			Scope:    dec.Scope,
			Approval: spec,
		}}
	}
	reqs = make([]elevation.ApproverRequirement, 0, len(srcReqs))
	for _, item := range srcReqs {
		itemSpec := item.Approval.Normalize()
		r := append([]string(nil), itemSpec.ApproverRoles...)
		g := formatApprovalGroups(itemSpec.ApproverGroups)
		if len(r) == 0 && len(g) == 0 {
			r = []string{string(models.RoleAdmin), string(models.RoleDeployer)}
		}
		reqs = append(reqs, elevation.ApproverRequirement{
			PolicyID:       item.PolicyID,
			RuleID:         item.RuleID,
			ApproverRoles:  r,
			ApproverGroups: g,
		})
	}
	return grantTTL, maxUses, roles, groups, reqs, requireJustification
}
