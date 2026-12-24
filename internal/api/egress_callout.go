package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"go.opentelemetry.io/otel/trace"
)

// EgressCalloutHandler serves fail-closed /api/v1/egress/evaluate and
// /api/v1/egress/settle for enterprise proxies (e.g. Secure Web Proxy,
// Envoy ext_proc, or managed browser companion extensions).
type EgressCalloutHandler struct {
	Connected          *ConnectedHandler
	Engine             *egresscallout.Engine
	ReservationBackend egresscallout.ReservationBackend

	initOnce sync.Once
}

// NewEgressCalloutHandler constructs an EgressCalloutHandler backed by connected
// and store (a default in-memory ReservationStore is created if store is nil).
func NewEgressCalloutHandler(connected *ConnectedHandler, store *egresscallout.ReservationStore) *EgressCalloutHandler {
	h := &EgressCalloutHandler{Connected: connected}
	if store == nil {
		store = egresscallout.NewReservationStore()
	}
	h.Engine = egresscallout.NewEngine(store, h.engineOptions())
	return h
}

// NewEgressCalloutHandlerWithBackend constructs an EgressCalloutHandler backed by
// a durable ReservationBackend (for example, egresscallout.ResourceReservationStore).
func NewEgressCalloutHandlerWithBackend(connected *ConnectedHandler, backend egresscallout.ReservationBackend) *EgressCalloutHandler {
	h := &EgressCalloutHandler{
		Connected:          connected,
		ReservationBackend: backend,
	}
	if backend != nil {
		h.Engine = egresscallout.NewEngineWithBackend(backend, h.engineOptions())
	} else {
		h.Engine = egresscallout.NewEngine(egresscallout.NewReservationStore(), h.engineOptions())
	}
	return h
}

func (h *EgressCalloutHandler) engine() *egresscallout.Engine {
	if h == nil {
		return nil
	}
	h.initOnce.Do(func() {
		if h.Engine == nil {
			if h.ReservationBackend != nil {
				h.Engine = egresscallout.NewEngineWithBackend(h.ReservationBackend, h.engineOptions())
			} else {
				h.Engine = egresscallout.NewEngine(egresscallout.NewReservationStore(), h.engineOptions())
			}
		}
	})
	return h.Engine
}

// MountAPI mounts /egress/evaluate and /egress/settle under /api/v1.
func (h *EgressCalloutHandler) MountAPI(r chi.Router) {
	r.Post("/egress/evaluate", h.Evaluate)
	r.Post("/egress/settle", h.Settle)
}

type egressContextKey struct{}

type egressExchangeState struct {
	r               *http.Request
	identity        *models.WIFIdentity
	caller          accessPointCaller
	ap              *AccessPoint
	apProject       string
	apLabels        map[string]string
	apTags          map[string]string
	surfaceID       string
	modelAlias      string
	canonicalModel  string
	modelProvider   string
	reqHookResults  []usageledger.HookResult
	reqUninspected  int
	respHookResults []usageledger.HookResult
	respUninspected int
}

func withEgressState(ctx context.Context, state *egressExchangeState) context.Context {
	return context.WithValue(ctx, egressContextKey{}, state)
}

func egressStateFrom(ctx context.Context) *egressExchangeState {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(egressContextKey{}).(*egressExchangeState)
	return s
}

func egressError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	errorcode.Set(w.Header(), code)
	Error(w, r, status, code, message)
}

func (h *EgressCalloutHandler) maxEnvelopeBodyBytes() int64 {
	return max(h.Connected.maxControlBodyBytes(), int64(egresscallout.MaxEnvelopeBytes))
}

func (h *EgressCalloutHandler) verifiedIdentity(w http.ResponseWriter, r *http.Request) (egresscallout.Identity, *egressExchangeState, *http.Request, bool) {
	if h == nil || h.Connected == nil {
		egressError(w, r, http.StatusServiceUnavailable, "EGRESS_CALLOUT_UNAVAILABLE", "egress callout handler unavailable")
		return egresscallout.Identity{}, nil, r, false
	}
	tenant, ok := h.Connected.tenant(w, r)
	if !ok {
		return egresscallout.Identity{}, nil, r, false
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil || strings.TrimSpace(identity.PrincipalID) == "" {
		egressError(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified principal identity required")
		return egresscallout.Identity{}, nil, r, false
	}
	preparedReq, err := h.Connected.prepareTenantExecution(r, tenant)
	if err != nil {
		var failure *execution.StatusError
		if errors.As(err, &failure) && failure != nil {
			egressError(w, r, failure.Status, failure.Code, failure.Message)
		} else {
			egressError(w, r, http.StatusServiceUnavailable, "TENANT_UNAVAILABLE", "tenant directory is unavailable")
		}
		return egresscallout.Identity{}, nil, r, false
	}

	caller := accessPointCaller{}
	if h.Connected.Store == nil {
		egressError(w, preparedReq, http.StatusServiceUnavailable, "CALLER_UNAVAILABLE", "resource store unavailable")
		return egresscallout.Identity{}, nil, preparedReq, false
	}
	caller, err = h.Connected.resolveAccessPointCaller(preparedReq.Context(), tenant, identity)
	if err != nil {
		egressError(w, preparedReq, http.StatusServiceUnavailable, "CALLER_UNAVAILABLE", "caller resolution is unavailable")
		return egresscallout.Identity{}, nil, preparedReq, false
	}

	var callerGroups []string
	if view, known := auth.VerifiedIdentityGroups(identity, h.Connected.now()); known {
		groups := view.IDs
		if groups == nil {
			groups = []string{}
		}
		callerGroups = usageledger.SanitizeCallerGroups(sharing.QualifyGroups(view.Source, groups))
	}

	var traceID, spanID string
	if sc := trace.SpanContextFromContext(preparedReq.Context()); sc.IsValid() {
		traceID = sc.TraceID().String()
		spanID = sc.SpanID().String()
	}

	var boundAP string
	if call := accessPointCallFrom(preparedReq.Context()); call != nil {
		boundAP = call.ID
	}

	id := egresscallout.Identity{
		TenantID:         tenant,
		PrincipalID:      identity.PrincipalID,
		PrincipalDisplay: principalDisplay(identity),
		ActorID:          identity.ActorID,
		ActorDisplay:     boundedDisplay(identity.ActorSubject),
		CallerKind:       caller.Kind,
		CallerGroups:     callerGroups,
		ClientID:         caller.ClientID,
		AccessPointID:    boundAP,
		RequestID:        GetRequestID(preparedReq.Context()),
		TraceID:          traceID,
		SpanID:           spanID,
	}
	state := &egressExchangeState{
		r:        preparedReq,
		identity: identity,
		caller:   caller,
	}
	return id, state, preparedReq, true
}

// Evaluate handles POST /api/v1/egress/evaluate.
func (h *EgressCalloutHandler) Evaluate(w http.ResponseWriter, r *http.Request) {
	id, state, reqCtxReq, ok := h.verifiedIdentity(w, r)
	if !ok {
		return
	}
	maxBody := h.maxEnvelopeBodyBytes()
	raw, err := io.ReadAll(io.LimitReader(reqCtxReq.Body, maxBody+1))
	if err != nil {
		egressError(w, reqCtxReq, http.StatusBadRequest, "INVALID_REQUEST", "unable to read request body")
		return
	}
	if int64(len(raw)) > maxBody {
		egressError(w, reqCtxReq, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", fmt.Sprintf("request body exceeds %d bytes", maxBody))
		return
	}
	req, err := egresscallout.DecodeEvaluateRequest(raw)
	if err != nil {
		egressError(w, reqCtxReq, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	eng := h.engine()
	if eng == nil {
		egressError(w, reqCtxReq, http.StatusServiceUnavailable, "EGRESS_CALLOUT_UNAVAILABLE", "egress callout engine unavailable")
		return
	}
	ctx := withEgressState(reqCtxReq.Context(), state)
	resp, err := eng.Evaluate(ctx, id, req)
	if err != nil {
		status := http.StatusServiceUnavailable
		code := resp.Code
		msg := resp.Message
		var statusErr *execution.StatusError
		switch {
		case errors.Is(err, egresscallout.ErrInvalidRequest):
			status = http.StatusBadRequest
		case errors.Is(err, egresscallout.ErrReservationForbidden):
			status = http.StatusForbidden
		case errors.As(err, &statusErr) && statusErr != nil:
			status = statusErr.Status
			if statusErr.Code != "" {
				code = statusErr.Code
			}
			if statusErr.Message != "" {
				msg = statusErr.Message
			}
		}
		if code == "" {
			code = "EGRESS_CALLOUT_UNAVAILABLE"
		}
		if msg == "" {
			msg = "egress evaluation failed"
		}
		egressError(w, reqCtxReq, status, code, msg)
		return
	}
	if resp.Decision == egresscallout.DecisionDeny && resp.Code != "" {
		errorcode.Set(w.Header(), resp.Code)
	}
	if resp.ElevationID != "" {
		w.Header().Set(elevationHeaderID, resp.ElevationID)
	}
	if resp.WWWAuthenticate != "" {
		w.Header().Set("WWW-Authenticate", resp.WWWAuthenticate)
	}
	if resp.BudgetID != "" {
		w.Header().Set("X-Aiplex-Budget-ID", resp.BudgetID)
	}
	if resp.Remaining != "" {
		w.Header().Set("X-Aiplex-Remaining", resp.Remaining)
	}
	if resp.Reservation != "" {
		w.Header().Set("X-Aiplex-Reservation", resp.Reservation)
	}
	if safeTopUp := sanitizeSelfServiceTopUpURL(resp.SelfServiceTopUpURL); safeTopUp != "" {
		w.Header().Set("X-Aiplex-Top-Up-URL", safeTopUp)
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="quota-topup"`, safeTopUp))
	}
	JSON(w, http.StatusOK, resp)
}

// Settle handles POST /api/v1/egress/settle.
func (h *EgressCalloutHandler) Settle(w http.ResponseWriter, r *http.Request) {
	id, state, reqCtxReq, ok := h.verifiedIdentity(w, r)
	if !ok {
		return
	}
	maxBody := h.maxEnvelopeBodyBytes()
	raw, err := io.ReadAll(io.LimitReader(reqCtxReq.Body, maxBody+1))
	if err != nil {
		egressError(w, reqCtxReq, http.StatusBadRequest, "INVALID_REQUEST", "unable to read request body")
		return
	}
	if int64(len(raw)) > maxBody {
		egressError(w, reqCtxReq, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", fmt.Sprintf("request body exceeds %d bytes", maxBody))
		return
	}
	req, err := egresscallout.DecodeSettleRequest(raw)
	if err != nil {
		egressError(w, reqCtxReq, http.StatusBadRequest, "INVALID_REQUEST", err.Error())
		return
	}
	eng := h.engine()
	if eng == nil {
		egressError(w, reqCtxReq, http.StatusServiceUnavailable, "EGRESS_CALLOUT_UNAVAILABLE", "egress callout engine unavailable")
		return
	}
	ctx := withEgressState(reqCtxReq.Context(), state)
	resp, err := eng.Settle(ctx, id, req)
	if err != nil {
		status := http.StatusServiceUnavailable
		code := resp.Code
		msg := resp.Message
		switch {
		case errors.Is(err, egresscallout.ErrInvalidRequest):
			status = http.StatusBadRequest
		case errors.Is(err, egresscallout.ErrReservationNotFound):
			status = http.StatusNotFound
		case errors.Is(err, egresscallout.ErrReservationForbidden):
			status = http.StatusForbidden
		case errors.Is(err, egresscallout.ErrReservationExpired), errors.Is(err, egresscallout.ErrAlreadySettled):
			status = http.StatusConflict
		}
		if code == "" {
			code = "EGRESS_CALLOUT_UNAVAILABLE"
		}
		if msg == "" {
			msg = "egress settlement failed"
		}
		egressError(w, reqCtxReq, status, code, msg)
		return
	}
	if resp.Decision == egresscallout.DecisionDeny && resp.Code != "" {
		errorcode.Set(w.Header(), resp.Code)
	}
	JSON(w, http.StatusOK, resp)
}

func (h *EgressCalloutHandler) engineOptions() egresscallout.EngineOptions {
	return egresscallout.EngineOptions{
		PolicyEvaluator:       h.evaluatePolicy,
		RequestHookEvaluator:  h.evaluateRequestHooks,
		ResponseHookEvaluator: h.evaluateResponseHooks,
		QuotaReserver:         h.reserveQuota,
		QuotaAborter:          h.abortQuota,
		QuotaSettler:          h.settleQuota,
		LedgerRecorder:        h.recordLedger,
	}
}

func (h *EgressCalloutHandler) evaluatePolicy(ctx context.Context, id egresscallout.Identity, target egresscallout.ExtractedTarget, req egresscallout.EvaluateRequest) (egresscallout.PolicyOutcome, error) {
	if h == nil || h.Connected == nil || h.Connected.Store == nil {
		return egresscallout.PolicyOutcome{}, fmt.Errorf("access policy store unavailable")
	}
	state := egressStateFrom(ctx)
	apID := req.AccessPointID
	if apID == "" {
		apID = id.AccessPointID
	}
	if h.Connected.RequireAccessPoint && apID == "" {
		h.emitEgressPolicyDenial(id.TenantID, target.Model, "", "", req.ProxyID, "access_point_required")
		return egresscallout.PolicyOutcome{
			Allowed: false,
			Code:    "ACCESS_POINT_REQUIRED",
			Message: "access_point_id is required when AIPLEX_REQUIRE_ACCESS_POINT is enabled",
		}, nil
	}

	apFacts, surfaceID, modelAlias, nativeModel, denied, err := h.evaluateAccessPointPolicy(ctx, id, target, req, apID, state)
	if err != nil {
		return egresscallout.PolicyOutcome{}, err
	}
	if denied != nil {
		return *denied, nil
	}
	if h.Connected.BAICProcess != nil && target.Provider == modelapi.ProviderBusinessAICode {
		if err := h.Connected.admitEgressProcess(ctx, id, req, apID, state); err != nil {
			h.emitEgressPolicyDenial(id.TenantID, target.Model, surfaceID, apID, req.ProxyID, "approved_process_required")
			return egresscallout.PolicyOutcome{}, err
		}
	}

	surface, _, err := h.loadEgressSurfaceSpec(ctx, id.TenantID, surfaceID)
	if err != nil {
		return egresscallout.PolicyOutcome{}, err
	}
	modelLabels := surface.LabelsForModel(target.Model)
	if len(modelLabels) == 0 && nativeModel != "" && nativeModel != target.Model {
		modelLabels = surface.LabelsForModel(nativeModel)
	}
	surfaceLocation, surfacePublisher, surfaceBillingTier := surface.Location, surface.Publisher, surface.ResolvedBillingTier()
	// Native OAuth and consumer-project headers are opaque to the gateway.
	// An access point alone cannot prove the subscription being charged.
	if target.Provider == modelapi.ProviderBusinessAICode && !target.ControlOp && h.Connected.Quota != nil && h.Connected.Quota.tenants[id.TenantID].baic.Mode != "" {
		surfaceBillingTier = modelapi.BillingTierUnknown
	}

	apTags, apLabels := egressOutcomeTags(state, apFacts)
	compiled, err := h.Connected.compiledAccessPolicies(ctx, id.TenantID)
	if err != nil {
		return egresscallout.PolicyOutcome{}, err
	}
	if len(compiled) == 0 {
		return egresscallout.PolicyOutcome{
			Allowed:     true,
			SurfaceID:   surfaceID,
			Tags:        apTags,
			APLabels:    apLabels,
			BillingTier: surfaceBillingTier,
		}, nil
	}

	apCaller := buildEgressAccessPolicyCaller(h.Connected, id, state)
	in := accesspolicy.EvalInput{
		Plane:       accesspolicy.PlaneModel,
		Now:         h.Connected.now().UTC(),
		Caller:      apCaller,
		AccessPoint: apFacts,
		Request: accesspolicy.RequestFacts{
			TenantID:  id.TenantID,
			Method:    req.Method,
			Path:      req.DestinationPath,
			Protocol:  target.WireFormat,
			Operation: target.Operation,
			Alias:     modelAlias,
			TraceID:   id.RequestID,
		},
		Model: accesspolicy.ModelFacts{
			ID:          target.Model,
			Alias:       modelAlias,
			NativeModel: target.Model,
			Provider:    target.Provider,
			Protocol:    target.WireFormat,
			Operation:   target.Operation,
			SurfaceID:   surfaceID,
			Labels:      modelLabels,
		},
		Surface: accesspolicy.SurfaceFacts{
			ID:        surfaceID,
			Provider:  target.Provider,
			Protocol:  target.WireFormat,
			Origin:    req.DestinationHost,
			Location:  surfaceLocation,
			Publisher: surfacePublisher,
		},
	}

	dec := accesspolicy.EvaluateCompiledStack(ctx, compiled, in)
	auditRules := formatEgressAuditRules(dec.AuditHits)
	if !dec.Allowed {
		if dec.Decision == accesspolicy.DecisionRequireApproval {
			out, stepErr := h.evaluateEgressStepUp(ctx, state, id, target, req, apID, surfaceID, modelAlias, dec, auditRules)
			if stepErr == nil && out.BillingTier == "" {
				out.BillingTier = surfaceBillingTier
			}
			return out, stepErr
		}
		if dec.Class == accesspolicy.ClassEvalError {
			msg := "access policy evaluation unavailable"
			if dec.Reason == accesspolicy.ReasonGroupsUnknown {
				msg = "verified group membership is required to evaluate access policy"
			}
			return egresscallout.PolicyOutcome{}, &execution.StatusError{
				Status:  http.StatusServiceUnavailable,
				Code:    "ACCESS_POLICY_UNAVAILABLE",
				Message: msg,
			}
		}
		reason := "access_policy_denied"
		if dec.RuleID != "" {
			reason = "rule:" + dec.RuleID
		}
		h.emitEgressPolicyDenial(id.TenantID, target.Model, surfaceID, apID, req.ProxyID, reason)
		msg := dec.Message
		if msg == "" {
			msg = "model access denied by access policy"
		}
		return egresscallout.PolicyOutcome{
			Allowed:          false,
			Code:             "ACCESS_POLICY_DENIED",
			Message:          msg,
			PolicyID:         dec.PolicyID,
			PolicyRule:       dec.RuleID,
			AuditPolicyRules: auditRules,
			SurfaceID:        surfaceID,
			BillingTier:      surfaceBillingTier,
		}, nil
	}

	return egresscallout.PolicyOutcome{
		Allowed:          true,
		PolicyID:         dec.PolicyID,
		PolicyRule:       dec.RuleID,
		AuditPolicyRules: auditRules,
		SurfaceID:        surfaceID,
		Tags:             apTags,
		APLabels:         apLabels,
		BillingTier:      surfaceBillingTier,
	}, nil
}

func egressOutcomeTags(state *egressExchangeState, apFacts accesspolicy.AccessPoint) (map[string]string, map[string]string) {
	var tags, labels map[string]string
	if len(apFacts.Labels) > 0 {
		labels = maps.Clone(apFacts.Labels)
	}
	if state != nil {
		if len(state.apTags) > 0 {
			tags = maps.Clone(state.apTags)
		}
		if len(labels) == 0 && len(state.apLabels) > 0 {
			labels = maps.Clone(state.apLabels)
		}
	}
	return tags, labels
}

func (h *EgressCalloutHandler) evaluateEgressStepUp(
	ctx context.Context,
	state *egressExchangeState,
	id egresscallout.Identity,
	target egresscallout.ExtractedTarget,
	req egresscallout.EvaluateRequest,
	apID, surfaceID, modelAlias string,
	dec accesspolicy.StackDecision,
	auditRules []string,
) (egresscallout.PolicyOutcome, error) {
	if state == nil || state.r == nil {
		return egresscallout.PolicyOutcome{}, &execution.StatusError{
			Status:  http.StatusServiceUnavailable,
			Code:    "APPROVAL_UNAVAILABLE",
			Message: "HTTP request context required for step-up approval",
		}
	}
	resID := surfaceID
	if resID == "" {
		resID = target.Provider
	}
	if resID == "" {
		resID = "egress"
	}
	canonURI := modelCapabilityURI(id.TenantID, resID, target.Model)
	argsBytes := marshalModelApprovalArgs(surfaceID, target.Model, target.Operation, modelAlias, req.Body)
	reqForElev := state.r
	if apID != "" && accessPointCallFrom(reqForElev.Context()) == nil {
		reqForElev = reqForElev.WithContext(withAccessPointCall(reqForElev.Context(), &accessPointCall{ID: apID}))
	}
	approvedID, ch, stepErr := h.Connected.resolveStepUpApproval(
		ctx,
		reqForElev,
		id.TenantID,
		accesspolicy.PlaneModel,
		resID,
		target.Operation,
		canonURI,
		argsBytes,
		dec,
		nil,
	)
	if stepErr == nil {
		apTags, apLabels := egressOutcomeTags(state, accesspolicy.AccessPoint{})
		return egresscallout.PolicyOutcome{
			Allowed:          true,
			ApprovalID:       approvedID,
			PolicyID:         dec.PolicyID,
			PolicyRule:       dec.RuleID,
			AuditPolicyRules: auditRules,
			SurfaceID:        surfaceID,
			Tags:             apTags,
			APLabels:         apLabels,
		}, nil
	}
	if ch != nil {
		return egresscallout.PolicyOutcome{
			Allowed:          false,
			Code:             "APPROVAL_REQUIRED",
			Message:          ch.Message,
			PolicyID:         dec.PolicyID,
			PolicyRule:       dec.RuleID,
			AuditPolicyRules: auditRules,
			SurfaceID:        surfaceID,
			ElevationID:      ch.ElevationID,
			WWWAuthenticate:  ch.WWWAuthenticate,
		}, nil
	}
	var statusErr *execution.StatusError
	if errors.As(stepErr, &statusErr) && statusErr != nil {
		if statusErr.Status >= http.StatusInternalServerError || statusErr.Status == http.StatusUnauthorized {
			return egresscallout.PolicyOutcome{}, statusErr
		}
		return egresscallout.PolicyOutcome{
			Allowed:          false,
			Code:             statusErr.Code,
			Message:          statusErr.Message,
			PolicyID:         dec.PolicyID,
			PolicyRule:       dec.RuleID,
			AuditPolicyRules: auditRules,
			SurfaceID:        surfaceID,
		}, nil
	}
	return egresscallout.PolicyOutcome{}, stepErr
}

func (h *EgressCalloutHandler) evaluateAccessPointPolicy(ctx context.Context, id egresscallout.Identity, target egresscallout.ExtractedTarget, req egresscallout.EvaluateRequest, apID string, state *egressExchangeState) (accesspolicy.AccessPoint, string, string, string, *egresscallout.PolicyOutcome, error) {
	if apID == "" {
		return accesspolicy.AccessPoint{}, "", "", "", nil, nil
	}
	_, ap, err := h.Connected.loadAccessPointRecord(ctx, id.TenantID, apID)
	if errors.Is(err, resources.ErrNotFound) {
		h.emitEgressPolicyDenial(id.TenantID, target.Model, "", apID, "", "access_point_not_found")
		return accesspolicy.AccessPoint{}, "", "", "", &egresscallout.PolicyOutcome{
			Allowed: false,
			Code:    "ACCESS_POINT_NOT_FOUND",
			Message: "access point not found",
		}, nil
	}
	if err != nil {
		return accesspolicy.AccessPoint{}, "", "", "", nil, err
	}
	var identity *models.WIFIdentity
	var caller accessPointCaller
	if state != nil && state.identity != nil {
		identity = state.identity
		caller = state.caller
	} else {
		identity = GetWIFIdentity(ctx)
		if identity == nil {
			return accesspolicy.AccessPoint{}, "", "", "", nil, fmt.Errorf("verified identity required for access point admission")
		}
		caller, err = h.Connected.resolveAccessPointCaller(ctx, id.TenantID, identity)
		if err != nil {
			return accesspolicy.AccessPoint{}, "", "", "", nil, err
		}
	}
	if !ap.admits(identity, caller) {
		h.emitEgressPolicyDenial(id.TenantID, target.Model, "", apID, "", "caller_not_allowed")
		return accesspolicy.AccessPoint{}, "", "", "", &egresscallout.PolicyOutcome{
			Allowed: false,
			Code:    "CALLER_NOT_ALLOWED",
			Message: "caller kind " + caller.Kind + " or identity is not admitted by this access point",
		}, nil
	}
	var surfaceID, modelAlias, nativeModel, canonicalModel, modelProvider string
	if !target.ControlOp && len(ap.Models) > 0 {
		match, denialCode, merr := h.matchEgressAccessPointModel(ctx, id.TenantID, ap, target, req)
		if merr != nil {
			return accesspolicy.AccessPoint{}, "", "", "", nil, merr
		}
		if denialCode != "" {
			return accesspolicy.AccessPoint{}, "", "", "", h.denyEgressModelMatch(id.TenantID, apID, target.Model, req.DestinationHost, denialCode), nil
		}
		surfaceID = match.surfaceRef
		modelAlias = match.modelAlias
		nativeModel = match.nativeModel
		canonicalModel, modelProvider = match.canonicalModel, match.modelProvider
	}
	apFacts := accesspolicy.AccessPoint{ID: ap.ID, Labels: ap.Labels}
	if state != nil {
		apCopy := ap
		state.ap = &apCopy
		state.apProject = ap.Project
		state.apLabels = ap.Labels
		state.surfaceID = surfaceID
		state.modelAlias = modelAlias
		state.canonicalModel, state.modelProvider = canonicalModel, modelProvider
		if state.r != nil {
			state.apTags = h.Connected.Tags.requestTagsForIdentity(state.r, id.TenantID, ap.Labels, identity)
		}
	}
	return apFacts, surfaceID, modelAlias, nativeModel, nil, nil
}

type egressModelMatch struct {
	modelAlias     string
	surfaceRef     string
	nativeModel    string
	exactNative    bool
	canonicalModel string
	modelProvider  string
}

func (h *EgressCalloutHandler) denyEgressModelMatch(tenant, apID, model, destHost, code string) *egresscallout.PolicyOutcome {
	if code == "SURFACE_AMBIGUOUS" {
		h.emitEgressPolicyDenial(tenant, model, "", apID, "", "surface_ambiguous")
		return &egresscallout.PolicyOutcome{
			Allowed: false,
			Code:    "SURFACE_AMBIGUOUS",
			Message: fmt.Sprintf("multiple surfaces on access point %q match model %q for destination %q", apID, model, destHost),
		}
	}
	h.emitEgressPolicyDenial(tenant, model, "", apID, "", "model_not_allowed")
	return &egresscallout.PolicyOutcome{
		Allowed: false,
		Code:    "MODEL_NOT_ALLOWED",
		Message: fmt.Sprintf("model %q is not permitted on access point %q", model, apID),
	}
}

func collectEgressModelCandidates(ap AccessPoint, targetModel string) []egressModelMatch {
	if targetModel == "" {
		return nil
	}
	bySurface := make(map[string]int)
	var out []egressModelMatch
	for _, m := range ap.Models {
		for _, b := range m.allBackends() {
			exact := b.NativeModel == targetModel
			if !exact && m.Name != targetModel {
				continue
			}
			cand := egressModelMatch{
				modelAlias:  m.Name,
				surfaceRef:  b.SurfaceRef,
				nativeModel: b.NativeModel,
				exactNative: exact,
			}
			if idx, seen := bySurface[b.SurfaceRef]; seen {
				if exact && !out[idx].exactNative {
					out[idx] = cand
				}
				continue
			}
			bySurface[b.SurfaceRef] = len(out)
			out = append(out, cand)
		}
	}
	return out
}

func (h *EgressCalloutHandler) loadEgressSurfaceSpec(ctx context.Context, tenant, surfaceID string) (modelapi.Surface, bool, error) {
	if surfaceID == "" || h == nil || h.Connected == nil || h.Connected.Store == nil {
		return modelapi.Surface{}, false, nil
	}
	rec, err := h.Connected.Store.Get(ctx, tenant, "model-surface", surfaceID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return modelapi.Surface{}, false, nil
		}
		return modelapi.Surface{}, false, err
	}
	var conn ModelConnection
	if json.Unmarshal(rec.Spec, &conn) != nil || conn.Surface.ID != surfaceID || conn.Surface.Validate() != nil {
		return modelapi.Surface{}, false, nil
	}
	return conn.Surface, true, nil
}

func egressDestinationHints(destHost, destPath string) (host, loc, pub string, isVertex bool) {
	host = strings.ToLower(strings.TrimSpace(destHost))
	parts := strings.Split(strings.SplitN(destPath, "?", 2)[0], "/")
	for i := 0; i+1 < len(parts); i++ {
		switch parts[i] {
		case "locations":
			if parts[i+1] != "" && loc == "" {
				loc = parts[i+1]
			}
		case "publishers":
			if parts[i+1] != "" && pub == "" {
				pub = parts[i+1]
			}
		}
	}
	if loc == "" && strings.HasSuffix(host, "-aiplatform.googleapis.com") {
		loc = strings.TrimSuffix(host, "-aiplatform.googleapis.com")
	}
	isVertex = host == "aiplatform.googleapis.com" || strings.HasSuffix(host, "-aiplatform.googleapis.com") || strings.Contains(destPath, "/projects/")
	return host, loc, pub, isVertex
}

func egressSurfaceOriginIsLoopback(rawOrigin string) bool {
	parsed, err := url.Parse(rawOrigin)
	if err != nil {
		return false
	}
	return isLoopbackSurfaceHost(strings.ToLower(parsed.Hostname()))
}

func egressWireMatchesProtocol(protocol, wireFormat string) bool {
	switch wireFormat {
	case egresscallout.WireGenAI:
		return protocol == "" || protocol == modelapi.ProtocolGoogleGenAI
	case egresscallout.WireOpenAI:
		return protocol == modelapi.ProtocolOpenAIChat || protocol == modelapi.ProtocolOpenAIResponses
	case egresscallout.WireAnthropic:
		return protocol == modelapi.ProtocolAnthropicMessages || protocol == modelapi.ProtocolGoogleGenAI
	case egresscallout.WireBusinessAICode:
		return protocol == modelapi.ProtocolBusinessAICode
	case egresscallout.WireCloudCodePA:
		return protocol == modelapi.ProtocolCloudCodePA
	case egresscallout.WireAntigravityWeb:
		return protocol == modelapi.ProtocolBusinessAICode || protocol == modelapi.ProtocolCloudCodePA || protocol == modelapi.ProtocolGoogleGenAI
	default:
		return false
	}
}

func egressSurfaceCompatible(surf modelapi.Surface, target egresscallout.ExtractedTarget, req egresscallout.EvaluateRequest) bool {
	if surf.IsBusinessAICode() || target.Provider == modelapi.ProviderBusinessAICode {
		return surf.IsBusinessAICode() && target.Provider == modelapi.ProviderBusinessAICode
	}
	if surf.IsCloudCodePA() || target.Provider == modelapi.ProviderCloudCodePA {
		return surf.IsCloudCodePA() && target.Provider == modelapi.ProviderCloudCodePA
	}
	_, _, _, isVertexDest := egressDestinationHints(req.DestinationHost, req.DestinationPath)
	if surf.Provider != nil {
		switch surf.Provider.ID {
		case modelapi.ProviderAnthropic:
			return target.Provider == modelapi.ProviderAnthropic && !isVertexDest
		case modelapi.ProviderAzureOpenAI:
			return target.Provider == modelapi.ProviderOpenAI && strings.HasPrefix(target.Operation, "azure.")
		case modelapi.ProviderOpenAI, modelapi.ProviderOpenAICompatible:
			return target.Provider == modelapi.ProviderOpenAI && !strings.HasPrefix(target.Operation, "azure.")
		default:
			return surf.Provider.ID == target.Provider && !isVertexDest
		}
	}
	if isVertexDest || target.Provider == "google" || target.Provider == modelapi.ProviderGeminiDeveloper {
		return true
	}
	return egressSurfaceOriginIsLoopback(surf.Origin) && egressWireMatchesProtocol(surf.Protocol, target.WireFormat)
}

func isLoopbackSurfaceHost(host string) bool {
	return host == "" || host == "127.0.0.1" || host == "::1" || host == "localhost"
}

func scoreEgressSurfaceCandidate(surf modelapi.Surface, exists bool, exactNative bool, req egresscallout.EvaluateRequest) int {
	score := 0
	if exactNative {
		score++
	}
	if !exists {
		return score
	}
	destHost, destLoc, destPub, _ := egressDestinationHints(req.DestinationHost, req.DestinationPath)
	if parsed, err := url.Parse(surf.Origin); err == nil {
		originHost := strings.ToLower(parsed.Hostname())
		if !isLoopbackSurfaceHost(originHost) && originHost == destHost {
			score += 8
		}
	}
	if surf.Location != "" && destLoc != "" && surf.Location == destLoc {
		score += 4
	}
	if surf.Publisher != "" && destPub != "" && surf.Publisher == destPub {
		score += 2
	}
	return score
}

func (h *EgressCalloutHandler) matchEgressAccessPointModel(ctx context.Context, tenant string, ap AccessPoint, target egresscallout.ExtractedTarget, req egresscallout.EvaluateRequest) (egressModelMatch, string, error) {
	candidates := collectEgressModelCandidates(ap, target.Model)
	if len(candidates) == 0 {
		return egressModelMatch{}, "MODEL_NOT_ALLOWED", nil
	}
	var best []egressModelMatch
	bestScore := -1
	for _, cand := range candidates {
		surf, exists, err := h.loadEgressSurfaceSpec(ctx, tenant, cand.surfaceRef)
		if err != nil {
			return egressModelMatch{}, "", err
		}
		if exists && !egressSurfaceCompatible(surf, target, req) {
			continue
		}
		if exists {
			cand.modelProvider = surf.ProviderID()
			// Transparent egress sends the extracted model to the provider.
			// An access point alias may match policy without proving its model.
			actualModel, actualErr := surf.ModelID(target.Model)
			configuredModel, configuredErr := surf.ModelID(cand.nativeModel)
			if actualErr == nil && configuredErr == nil && actualModel == configuredModel {
				cand.canonicalModel = actualModel
			}
		}
		sc := scoreEgressSurfaceCandidate(surf, exists, cand.exactNative, req)
		if sc > bestScore {
			bestScore = sc
			best = []egressModelMatch{cand}
		} else if sc == bestScore {
			best = append(best, cand)
		}
	}
	if len(best) == 0 {
		return egressModelMatch{}, "MODEL_NOT_ALLOWED", nil
	}
	if len(best) > 1 {
		return egressModelMatch{}, "SURFACE_AMBIGUOUS", nil
	}
	return best[0], "", nil
}

func buildEgressAccessPolicyCaller(connected *ConnectedHandler, id egresscallout.Identity, state *egressExchangeState) accesspolicy.Caller {
	if state != nil && state.r != nil {
		apCaller := connected.accessPolicyCaller(state.r)
		if id.CallerKind != "" {
			apCaller.Kind = id.CallerKind
		}
		return apCaller
	}
	apCaller := accesspolicy.Caller{
		Principal:   id.PrincipalID,
		Subject:     id.PrincipalID,
		Kind:        id.CallerKind,
		GroupsKnown: id.CallerGroups != nil,
	}
	for _, q := range id.CallerGroups {
		if idx := strings.LastIndex(q, ":"); idx > 0 {
			apCaller.GroupRefs = append(apCaller.GroupRefs, accesspolicy.GroupRef{
				Source: q[:idx],
				ID:     q[idx+1:],
			})
			apCaller.Groups = append(apCaller.Groups, q[idx+1:])
		} else {
			apCaller.Groups = append(apCaller.Groups, q)
		}
	}
	return apCaller
}

func formatEgressAuditRules(hits []accesspolicy.Decision) []string {
	var auditRules []string
	for _, hit := range hits {
		if len(auditRules) >= maxAccessPolicyAuditEntries {
			break
		}
		entry := hit.PolicyID
		if hit.RuleID != "" {
			if entry != "" {
				entry += "/" + hit.RuleID
			} else {
				entry = hit.RuleID
			}
		}
		if entry != "" && len(entry) <= 256 && !slices.Contains(auditRules, entry) {
			auditRules = append(auditRules, entry)
		}
	}
	return auditRules
}

func (h *EgressCalloutHandler) emitEgressPolicyDenial(tenant, model, surfaceID, apID, proxyID, reason string) {
	if h == nil || h.Connected == nil {
		return
	}
	resID := model
	if resID == "" {
		resID = surfaceID
	}
	if resID == "" {
		resID = apID
	}
	if resID == "" {
		resID = proxyID
	}
	emitPolicyDenialAlert(h.Connected.alertSink(), tenant, accesspolicy.PlaneModel, resID, reason)
}

func egressHookFormat(target egresscallout.ExtractedTarget) string {
	if target.ControlOp {
		return ""
	}
	switch target.WireFormat {
	case egresscallout.WireOpenAI:
		if strings.Contains(target.Operation, "response") {
			return hooks.FormatOpenAIResponses
		}
		if strings.Contains(target.Operation, "embedding") {
			return hooks.FormatOpenAIEmbeddings
		}
		return hooks.FormatOpenAIChat
	case egresscallout.WireAnthropic:
		return hooks.FormatAnthropicMessages
	case egresscallout.WireGenAI, egresscallout.WireBusinessAICode, egresscallout.WireCloudCodePA, egresscallout.WireAntigravityWeb:
		return hooks.FormatGemini
	default:
		return ""
	}
}

func (h *EgressCalloutHandler) evaluateRequestHooks(ctx context.Context, id egresscallout.Identity, target egresscallout.ExtractedTarget, req egresscallout.EvaluateRequest) (egresscallout.HookOutcome, error) {
	if h == nil || h.Connected == nil || h.Connected.Store == nil {
		return egresscallout.HookOutcome{}, fmt.Errorf("hook policy store unavailable")
	}
	policies, err := h.Connected.hookPolicies(ctx, id.TenantID)
	if err != nil {
		return egresscallout.HookOutcome{}, err
	}
	state := egressStateFrom(ctx)
	var surfaceID string
	if state != nil {
		surfaceID = state.surfaceID
	}
	apID := req.AccessPointID
	if apID == "" {
		apID = id.AccessPointID
	}
	resolved := hooks.Resolve(policies, hooks.Target{
		Plane:         hooks.PlaneModels,
		ModelSurface:  surfaceID,
		AccessPointID: apID,
	})
	if len(resolved.Hooks) == 0 {
		return egresscallout.HookOutcome{Allowed: true}, nil
	}
	format := egressHookFormat(target)
	meta := hooks.Meta{
		Plane:         hooks.PlaneModels,
		Operation:     target.Operation,
		Provider:      target.Provider,
		Model:         target.Model,
		CallerKind:    id.CallerKind,
		PrincipalID:   id.PrincipalID,
		AccessPointID: apID,
	}
	rt := h.Connected.hookRuntime(id.TenantID)

	if resolved.HasPhase(hooks.PhaseResponse) && !hooks.Inspectable(format) {
		out := hooks.Run(ctx, rt, resolved, meta, hooks.PhaseResponse, nil, hooks.ErrUninspectable)
		if state != nil {
			state.reqHookResults = append(state.reqHookResults, out.Results...)
			state.reqUninspected += out.Uninspected
		}
		if out.Refused() {
			return egresscallout.HookOutcome{
				Allowed:  false,
				Decision: usageledger.HookDeny,
				Code:     out.Code,
				Message:  out.Message,
			}, nil
		}
	}

	if !resolved.HasPhase(hooks.PhaseRequest) || (len(req.Body) == 0 && !resolved.HasHook(hooks.TypeModelArmor, hooks.PhaseRequest)) {
		return egresscallout.HookOutcome{Allowed: true, Decision: usageledger.HookAllow}, nil
	}

	var content *hooks.Content
	var extractErr error
	if format != "" {
		content, extractErr = hooks.ExtractRequest(format, req.Body)
	} else {
		extractErr = hooks.ErrUninspectable
	}
	out := hooks.Run(ctx, rt, resolved, meta, hooks.PhaseRequest, content, extractErr)
	if state != nil {
		state.reqHookResults = append(state.reqHookResults, out.Results...)
		state.reqUninspected += out.Uninspected
	}
	if out.Code == hooks.CodeUnavailable {
		return egresscallout.HookOutcome{
			Allowed:  false,
			Decision: usageledger.HookError,
			Code:     out.Code,
			Message:  out.Message,
		}, errors.New(out.Message)
	}
	if out.Refused() {
		return egresscallout.HookOutcome{
			Allowed:  false,
			Decision: usageledger.HookDeny,
			Code:     out.Code,
			Message:  out.Message,
		}, nil
	}
	decision := out.Action
	if decision == "" {
		decision = usageledger.HookAllow
	}
	if decision == hooks.Transform {
		trimmed := bytes.TrimSpace(out.Body)
		if len(trimmed) == 0 || modelapi.ValidateJSON(trimmed) != nil {
			return egresscallout.HookOutcome{
				Allowed:  false,
				Decision: usageledger.HookDeny,
				Code:     "HOOK_TRANSFORM_INVALID",
				Message:  "request content hook transform returned invalid or empty JSON body",
			}, nil
		}
		return egresscallout.HookOutcome{
			Allowed:         true,
			Decision:        hooks.Transform,
			TransformedBody: json.RawMessage(bytes.Clone(trimmed)),
		}, nil
	}
	return egresscallout.HookOutcome{
		Allowed:  true,
		Decision: decision,
	}, nil
}

func (h *EgressCalloutHandler) evaluateResponseHooks(ctx context.Context, res egresscallout.Reservation, req egresscallout.SettleRequest) (egresscallout.HookOutcome, error) {
	if h == nil || h.Connected == nil || h.Connected.Store == nil {
		return egresscallout.HookOutcome{}, fmt.Errorf("hook policy store unavailable")
	}
	policies, err := h.Connected.hookPolicies(ctx, res.TenantID)
	if err != nil {
		return egresscallout.HookOutcome{}, err
	}
	resolved := hooks.Resolve(policies, hooks.Target{
		Plane:         hooks.PlaneModels,
		ModelSurface:  res.SurfaceID,
		AccessPointID: res.AccessPointID,
	})
	if len(resolved.Hooks) == 0 || !resolved.HasPhase(hooks.PhaseResponse) {
		return egresscallout.HookOutcome{Allowed: true}, nil
	}
	rawResp := req.RawResponseBytes()
	mediaType := egressResponseMediaType(req)
	format := egressHookFormat(res.Target)
	var content *hooks.Content
	var extractErr error
	if format != "" && len(rawResp) > 0 {
		content, extractErr = hooks.ExtractResponse(format, mediaType, rawResp)
		if extractErr != nil {
			content = nil
		}
	} else {
		extractErr = hooks.ErrUninspectable
	}
	meta := hooks.Meta{
		Plane:         hooks.PlaneModels,
		Operation:     res.Target.Operation,
		Provider:      res.Target.Provider,
		Model:         res.Target.Model,
		CallerKind:    res.CallerKind,
		PrincipalID:   res.PrincipalID,
		AccessPointID: res.AccessPointID,
	}
	out := hooks.Run(ctx, h.Connected.hookRuntime(res.TenantID), resolved, meta, hooks.PhaseResponse, content, extractErr)
	if state := egressStateFrom(ctx); state != nil {
		state.respHookResults = append(state.respHookResults, out.Results...)
		state.respUninspected += out.Uninspected
	}
	return egressResponseHookOutcome(mediaType, out)
}

func egressResponseMediaType(req egresscallout.SettleRequest) string {
	if req.ResponseContentType != "" {
		if parsed, _, perr := mime.ParseMediaType(req.ResponseContentType); perr == nil && parsed != "" {
			return parsed
		}
		return req.ResponseContentType
	}
	if req.ResponseText != "" {
		return "text/event-stream"
	}
	return "application/json"
}

func egressResponseHookOutcome(mediaType string, out hooks.Outcome) (egresscallout.HookOutcome, error) {
	if out.Code == hooks.CodeUnavailable {
		return egresscallout.HookOutcome{
			Allowed:  false,
			Decision: usageledger.HookError,
			Code:     out.Code,
			Message:  out.Message,
		}, errors.New(out.Message)
	}
	if out.Refused() {
		return egresscallout.HookOutcome{
			Allowed:  false,
			Decision: out.Action,
			Code:     out.Code,
			Message:  out.Message,
		}, nil
	}
	if out.Action != hooks.Transform {
		return egresscallout.HookOutcome{
			Allowed:  true,
			Decision: out.Action,
			Code:     out.Code,
			Message:  out.Message,
		}, nil
	}
	if len(out.Body) == 0 {
		return egresscallout.HookOutcome{
			Allowed:  false,
			Decision: usageledger.HookDeny,
			Code:     "HOOK_TRANSFORM_INVALID",
			Message:  "response content hook transform returned empty body",
		}, nil
	}
	if strings.EqualFold(mediaType, "text/event-stream") {
		return egresscallout.HookOutcome{
			Allowed:         true,
			Decision:        hooks.Transform,
			TransformedText: string(out.Body),
		}, nil
	}
	trimmed := bytes.TrimSpace(out.Body)
	if len(trimmed) == 0 || modelapi.ValidateJSON(trimmed) != nil {
		return egresscallout.HookOutcome{
			Allowed:  false,
			Decision: usageledger.HookDeny,
			Code:     "HOOK_TRANSFORM_INVALID",
			Message:  "response content hook transform returned invalid JSON body",
		}, nil
	}
	return egresscallout.HookOutcome{
		Allowed:         true,
		Decision:        hooks.Transform,
		TransformedBody: json.RawMessage(bytes.Clone(trimmed)),
	}, nil
}

func (h *EgressCalloutHandler) reserveQuota(ctx context.Context, id egresscallout.Identity, target egresscallout.ExtractedTarget, req egresscallout.EvaluateRequest) (egresscallout.QuotaReservation, error) {
	if h == nil || h.Connected == nil {
		return egresscallout.QuotaReservation{}, fmt.Errorf("quota host unavailable")
	}
	if req.RequireBAICTokenBudget && target.IsBAICGeneration() {
		if h.Connected.Quota == nil || len(h.Connected.Quota.tenants[id.TenantID].baic.NativeTariffs) == 0 {
			return egresscallout.QuotaReservation{Code: "BAIC_TOKEN_BUDGET_REQUIRED", Message: "enable QuotaPlex with native tariffs and a required per-principal USD budget"}, nil
		}
	}
	if h.Connected.Quota == nil {
		if h.Connected.EnabledModules != nil && h.Connected.EnabledModules["quotaplex"] {
			return egresscallout.QuotaReservation{}, fmt.Errorf("quotaplex module enabled but quota host unavailable")
		}
		return egresscallout.QuotaReservation{Allowed: true}, nil
	}
	tenantQuota, ok := h.Connected.Quota.tenants[id.TenantID]
	if !ok || tenantQuota.engine == nil {
		if h.Connected.EnabledModules != nil && h.Connected.EnabledModules["quotaplex"] {
			return egresscallout.QuotaReservation{}, fmt.Errorf("quotaplex engine unavailable for tenant %q", id.TenantID)
		}
		return egresscallout.QuotaReservation{Allowed: true}, nil
	}

	var tariff BAICNativeTariff
	if target.IsBAICGeneration() && len(tenantQuota.baic.NativeTariffs) != 0 {
		var found bool
		tariff, found = tenantQuota.baic.nativeTariff(target.Model)
		if !found {
			return egresscallout.QuotaReservation{Code: "BAIC_TARIFF_REQUIRED", Message: "no native tariff for this Business AI Code experience"}, nil
		}
	}
	principal, actor, identity, qTarget, budgetSet, earlyResp, err := h.resolveEgressQuotaBudgets(ctx, tenantQuota, id, target, req, tariff.ModelVersion)
	if err != nil {
		return egresscallout.QuotaReservation{}, err
	}
	if earlyResp != nil {
		return *earlyResp, nil
	}
	if tenantQuota.baic.applies(qTarget) {
		if refusal := tenantQuota.baic.enforce(qTarget, modelapi.BillingTierUnknown, budgetSet.Draws); refusal != nil {
			return egresscallout.QuotaReservation{Code: refusal.Code, Message: refusal.Message}, nil
		}
		if len(tenantQuota.baic.NativeTariffs) == 0 && slices.ContainsFunc(budgetSet.Draws, func(d quotaplex.BudgetDraw) bool { return d.Unit == quotaplex.DrawTokens }) {
			return egresscallout.QuotaReservation{Code: "BAIC_TOKEN_BOUND_REQUIRED", Message: "configure native_tariffs with verified token bounds or use a managed token binding"}, nil
		}
	}
	return h.admitEgressQuotaDemand(ctx, tenantQuota, id, target, req, principal, actor, identity, qTarget, budgetSet, tariff.Bounds)
}

func (h *EgressCalloutHandler) resolveEgressQuotaBudgets(
	ctx context.Context,
	tenantQuota quotaTenant,
	id egresscallout.Identity,
	target egresscallout.ExtractedTarget,
	req egresscallout.EvaluateRequest,
	priceVersion string,
) (quotaplex.Subject, *quotaplex.Subject, *models.WIFIdentity, quotaplex.Target, budgetDraws, *egresscallout.QuotaReservation, error) {
	state := egressStateFrom(ctx)
	var r *http.Request
	var identity *models.WIFIdentity
	var apProject string
	var apObj *AccessPoint
	if state != nil {
		r = state.r
		identity = state.identity
		apProject = state.apProject
		apObj = state.ap
	}
	if identity == nil {
		identity = GetWIFIdentity(ctx)
	}
	if r == nil {
		r = (&http.Request{}).WithContext(ctx)
	}

	now := h.Connected.Quota.clock().UTC()
	principal, actor, err := h.Connected.Quota.subjects(ctx, r, id.TenantID, now)
	if err != nil {
		return quotaplex.Subject{}, nil, nil, quotaplex.Target{}, budgetDraws{}, nil, err
	}

	apID := req.AccessPointID
	if apID == "" {
		apID = id.AccessPointID
	}
	resourceID := apID
	if resourceID == "" {
		resourceID = "egress:" + req.ProxyID
	}

	qTarget := quotaplex.Target{
		Plane:        usageledger.PlaneLLM,
		Provider:     target.Provider,
		Operation:    target.Operation,
		ModelVersion: priceVersion, // Local price selector, never evidence of a provider version.
		ResourceID:   resourceID,
	}
	if apID != "" {
		qTarget.AccessPointID = apID
		qTarget.CallerKind = id.CallerKind
		qTarget.ClientID = id.ClientID
	}

	configDigest, err := quotaDigest(struct {
		ProxyID string
		Host    string
		Path    string
		Wire    string
		Model   string
		APID    string
	}{req.ProxyID, req.DestinationHost, req.DestinationPath, target.WireFormat, target.Model, apID})
	if err != nil {
		return quotaplex.Subject{}, nil, nil, quotaplex.Target{}, budgetDraws{}, nil, err
	}
	qTarget.ConfigurationDigest = configDigest

	if apObj != nil && apObj.QoS != nil {
		call := &accessPointCall{ID: apID, CallerKind: id.CallerKind, ClientID: id.ClientID, QoS: true}
		if err := call.applyQuotaTarget(*tenantQuota.controls, &qTarget); err != nil {
			return quotaplex.Subject{}, nil, nil, quotaplex.Target{}, budgetDraws{}, nil, err
		}
	}

	facts := budgetFactsWithModel(principal, actor, identity, qTarget, apProject, target.Model)
	match, earlyDeny, err := h.resolvedEgressBudgetModel(ctx, id.TenantID, state, apObj, target, req)
	if err != nil {
		return quotaplex.Subject{}, nil, nil, quotaplex.Target{}, budgetDraws{}, nil, err
	}
	if earlyDeny != nil {
		return quotaplex.Subject{}, nil, nil, quotaplex.Target{}, budgetDraws{}, earlyDeny, nil
	}
	facts.SurfaceID = match.surfaceRef
	facts.CanonicalModel, facts.ModelProvider = match.canonicalModel, match.modelProvider
	budgetSet, err := h.Connected.Quota.resolveBudgets(
		ctx,
		id.TenantID,
		tenantQuota,
		facts,
		budgets.PlaneModels,
		tenantQuota.baic.Mode != "" && target.ControlOp && target.Provider == modelapi.ProviderBusinessAICode,
	)
	if err != nil {
		var statusErr *execution.StatusError
		if errors.As(err, &statusErr) && statusErr != nil && statusErr.Status < 500 {
			denied := &egresscallout.QuotaReservation{
				Allowed: false,
				Code:    statusErr.Code,
				Message: statusErr.Message,
			}
			return quotaplex.Subject{}, nil, nil, quotaplex.Target{}, budgetDraws{}, denied, nil
		}
		return quotaplex.Subject{}, nil, nil, quotaplex.Target{}, budgetDraws{}, nil, err
	}
	return principal, actor, identity, qTarget, budgetSet, nil, nil
}

func (h *EgressCalloutHandler) resolvedEgressBudgetModel(
	ctx context.Context,
	tenant string,
	state *egressExchangeState,
	apObj *AccessPoint,
	target egresscallout.ExtractedTarget,
	req egresscallout.EvaluateRequest,
) (egressModelMatch, *egresscallout.QuotaReservation, error) {
	if state != nil && state.surfaceID != "" {
		return egressModelMatch{surfaceRef: state.surfaceID, canonicalModel: state.canonicalModel, modelProvider: state.modelProvider}, nil, nil
	}
	if apObj == nil || target.Model == "" || len(apObj.Models) == 0 {
		return egressModelMatch{}, nil, nil
	}
	match, denialCode, err := h.matchEgressAccessPointModel(ctx, tenant, *apObj, target, req)
	if err != nil {
		return egressModelMatch{}, nil, err
	}
	if denialCode == "SURFACE_AMBIGUOUS" {
		return egressModelMatch{}, &egresscallout.QuotaReservation{
			Allowed: false,
			Code:    "SURFACE_AMBIGUOUS",
			Message: fmt.Sprintf("multiple surfaces on access point %q match model %q for destination %q", apObj.ID, target.Model, req.DestinationHost),
		}, nil
	}
	if denialCode != "" {
		return egressModelMatch{}, nil, nil
	}
	return match, nil, nil
}

// egressReportGrace separates the end of a reservation, after which the processor
// can no longer settle it, from the moment its attempt is given up. It covers a
// settlement that is under way and the difference between two clocks.
const egressReportGrace = time.Minute

func (h *EgressCalloutHandler) admitEgressQuotaDemand(
	ctx context.Context,
	tenantQuota quotaTenant,
	id egresscallout.Identity,
	target egresscallout.ExtractedTarget,
	req egresscallout.EvaluateRequest,
	principal quotaplex.Subject,
	actor *quotaplex.Subject,
	identity *models.WIFIdentity,
	qTarget quotaplex.Target,
	budgetSet budgetDraws,
	tokenBounds quotaplex.Vector,
) (egresscallout.QuotaReservation, error) {
	policy := *tenantQuota.controls
	budgetIDs := uniqueBudgetIDs(budgetSet.Draws)
	reqMeter, hasReqMeter, ambiguousReqMeter := meterOfUnit(policy.Meters, "requests", "requests")
	if ambiguousReqMeter {
		return egresscallout.QuotaReservation{}, fmt.Errorf("quota policy has ambiguous requests meters")
	}
	if !hasReqMeter {
		if len(budgetSet.Draws) > 0 || len(policy.Budgets) > 0 || len(policy.Rates) > 0 || len(policy.Concurrency) > 0 || policy.Organization != nil {
			return egresscallout.QuotaReservation{}, fmt.Errorf("quota policy requires a requests meter for egress callout admission")
		}
		return egresscallout.QuotaReservation{Allowed: true, BudgetIDs: budgetIDs}, nil
	}

	attemptID := "ec_" + egresscallout.NewReservationID()
	demand := buildEgressQuotaDemand(policy, id, target, req, principal, actor, identity, qTarget, budgetSet, reqMeter, attemptID)
	var basis string
	var estimated quotaplex.Vector
	if tokenBounds != nil {
		demand.Bounds = tokenBounds
		demand.Bounds[reqMeter] = 1
		basis = egresscallout.BAICPrincipalTokenTariff
		estimated = quotaplex.Vector{"uncached_input_tokens": quotaTextTokens(quotaRequestText(req.Body)), "cached_tokens": 0}
	}
	if derr := h.Connected.Quota.applyContractDiscount(ctx, id.TenantID, qTarget.Provider, budgetSet.Facts.SurfaceID, target.Model, h.Connected.Quota.now(), &demand); derr != nil {
		var statusErr *execution.StatusError
		if errors.As(derr, &statusErr) && statusErr != nil && statusErr.Status < 500 {
			return egresscallout.QuotaReservation{
				Allowed: false,
				Code:    statusErr.Code,
				Message: statusErr.Message,
			}, nil
		}
		return egresscallout.QuotaReservation{}, derr
	}

	dec, err := tenantQuota.engine.Admit(ctx, demand)
	if err != nil {
		return egressQuotaUnavailable(err)
	}
	if !dec.Allowed {
		return h.egressQuotaDeniedResult(ctx, id.TenantID, attemptID, dec, budgetSet, budgetIDs), nil
	}

	// Claim before the proxy can forward a protected request. Recovery may
	// release expired, unclaimed admissions even while an upstream is running.
	var fence uint64
	if requiresPositiveCost(demand.Budgets) {
		reportUntil := h.Connected.Quota.now().Add(egresscallout.DefaultReservationTTL + egressReportGrace)
		claim, err := tenantQuota.engine.ClaimProxiedDispatch(ctx, id.TenantID, attemptID, reportUntil, estimated)
		if err != nil {
			cleanup, cancel := quotaDurableContext(ctx)
			defer cancel()
			return egressQuotaUnavailable(errors.Join(err, tenantQuota.engine.Abort(cleanup, id.TenantID, attemptID)))
		}
		fence = claim.Fence
	}

	// Only a draw that explicitly opts into unpriced admission can carry
	// this flag. Avoid another store round trip on the strict path.
	var unknownHint bool
	if slices.ContainsFunc(demand.Budgets, func(d quotaplex.BudgetDraw) bool { return d.OnUnknownCost == quotaplex.UnknownCostAllowAndFlag }) {
		info, err := tenantQuota.engine.GetAttempt(ctx, id.TenantID, attemptID)
		unknownHint = err != nil || slices.ContainsFunc(info.Plan.Budgets, func(b quotaplex.BudgetLimit) bool { return b.UnknownCost })
	}

	return egresscallout.QuotaReservation{
		Allowed:            true,
		QuotaAttemptID:     attemptID,
		QuotaClaimFence:    fence,
		QuotaReservationID: attemptID,
		BudgetIDs:          budgetIDs,
		UsageUnknownHint:   unknownHint,
		CostBasisHint:      basis,
	}, nil
}

func buildEgressQuotaDemand(
	policy quotaplex.Policy,
	id egresscallout.Identity,
	target egresscallout.ExtractedTarget,
	req egresscallout.EvaluateRequest,
	principal quotaplex.Subject,
	actor *quotaplex.Subject,
	identity *models.WIFIdentity,
	qTarget quotaplex.Target,
	budgetSet budgetDraws,
	reqMeter string,
	attemptID string,
) quotaplex.Demand {
	payloadSum := sha256.Sum256(req.Body)
	payloadDigest := hex.EncodeToString(payloadSum[:])
	reqID := id.RequestID
	if reqID == "" {
		reqID = attemptID
	}
	var actorID, authParty string
	if identity != nil {
		actorID = identity.ActorID
		authParty = identity.AuthorizedParty
	}

	bounds := quotaplex.Vector{reqMeter: 1}
	for _, draw := range budgetSet.Draws {
		if draw.Unit == quotaplex.DrawTokens {
			if tokMeter, hasTok, ambiguousTok := meterOfUnit(policy.Meters, "tokens", "tokens"); hasTok && !ambiguousTok {
				bounds[tokMeter] = 0
			}
			break
		}
	}

	return quotaplex.Demand{
		Version: quotaplex.Version,
		Context: contracts.RequestContext{
			Version:               contracts.Version,
			TenantID:              id.TenantID,
			RequestID:             reqID,
			PrincipalID:           id.PrincipalID,
			ActorID:               actorID,
			ResourceID:            qTarget.ResourceID,
			MembershipSnapshotRef: &principal.Membership.Ref,
			ApplicationID:         authParty,
			Purpose:               "egress-callout",
		},
		Principal:          principal,
		Actor:              actor,
		LogicalOperationID: "egress:" + target.WireFormat + ":" + target.Operation,
		AttemptID:          attemptID,
		PayloadDigest:      payloadDigest,
		Target:             qTarget,
		Bounds:             bounds,
		Budgets:            budgetSet.Draws,
	}
}

// egressQuotaUnavailable answers a call whose admission could not be stored. If the
// records were only busy it is a refusal, because a processor passes the time of the
// next try on to the caller only with a refusal.
func egressQuotaUnavailable(err error) (egresscallout.QuotaReservation, error) {
	var busy *execution.StatusError
	if !errors.Is(err, quotaplex.ErrContention) || !errors.As(quotaAdmissionError(err), &busy) {
		return egresscallout.QuotaReservation{}, err
	}
	return egresscallout.QuotaReservation{Code: busy.Code, Message: busy.Message, RetryAfterSeconds: int64(math.Ceil(busy.RetryAfter.Seconds()))}, nil
}

func (h *EgressCalloutHandler) egressQuotaDeniedResult(
	ctx context.Context,
	tenantID string,
	attemptID string,
	dec quotaplex.Decision,
	budgetSet budgetDraws,
	budgetIDs []string,
) egresscallout.QuotaReservation {
	h.Connected.Quota.budgetExhausted(ctx, tenantID, dec, budgetSet)
	statusErr := h.Connected.Quota.budgetAdmissionError(ctx, tenantID, &quotaplex.AdmissionDenied{Decision: dec}, budgetSet)
	var se *execution.StatusError
	code := "QUOTA_EXCEEDED"
	msg := "egress request denied by quota control"
	var topUpURL, budgetID, remaining, reservation string
	if errors.As(statusErr, &se) && se != nil {
		if se.Code != "" {
			code = se.Code
		}
		if se.Message != "" {
			msg = se.Message
		}
		if se.Headers != nil {
			topUpURL = sanitizeSelfServiceTopUpURL(se.Headers["X-Aiplex-Top-Up-URL"])
			budgetID = strings.TrimSpace(se.Headers["X-Aiplex-Budget-ID"])
			remaining = strings.TrimSpace(se.Headers["X-Aiplex-Remaining"])
			reservation = strings.TrimSpace(se.Headers["X-Aiplex-Reservation"])
		}
	}
	var retryAfterSec int64
	if dec.RetryAfter > 0 {
		retryAfterSec = int64(math.Ceil(dec.RetryAfter.Seconds()))
		if retryAfterSec < 1 {
			retryAfterSec = 1
		}
	}
	return egresscallout.QuotaReservation{
		Allowed:             false,
		Code:                code,
		Message:             msg,
		QuotaAttemptID:      attemptID,
		BudgetIDs:           budgetIDs,
		RetryAfterSeconds:   retryAfterSec,
		SelfServiceTopUpURL: topUpURL,
		BudgetID:            budgetID,
		Remaining:           remaining,
		Reservation:         reservation,
	}
}

func (h *EgressCalloutHandler) abortQuota(ctx context.Context, res egresscallout.Reservation) error {
	if res.QuotaAttemptID == "" || h == nil || h.Connected == nil {
		return nil
	}
	engine := h.Connected.budgetEngine(res.TenantID)
	if engine == nil {
		return nil
	}
	if res.QuotaClaimFence == 0 {
		return engine.Abort(ctx, res.TenantID, res.QuotaAttemptID)
	}
	// The reservation failed to persist before the proxy received an allow.
	info, err := engine.GetAttempt(ctx, res.TenantID, res.QuotaAttemptID)
	if err != nil {
		return err
	}
	if info.Claim.Fence != res.QuotaClaimFence {
		return fmt.Errorf("stale dispatch claim on unsent egress attempt")
	}
	zero := quotaplex.Vector{}
	for meter := range info.Demand.Bounds {
		zero[meter] = 0
	}
	_, err = engine.Settle(ctx, quotaplex.Settlement{
		TenantID: res.TenantID, AttemptID: res.QuotaAttemptID, EventID: "egress-unsent:" + res.QuotaAttemptID,
		Claim: info.Claim, Usage: zero, Unpriced: true,
	})
	return err
}

func (h *EgressCalloutHandler) settleQuota(ctx context.Context, res egresscallout.Reservation, req egresscallout.SettleRequest, usage *egresscallout.ObservedUsage, unknownExposure bool) error {
	if res.QuotaAttemptID == "" || h == nil || h.Connected == nil {
		return nil
	}
	engine := h.Connected.budgetEngine(res.TenantID)
	if engine == nil {
		return fmt.Errorf("quotaplex engine unavailable for settlement")
	}
	info, err := engine.GetAttempt(ctx, res.TenantID, res.QuotaAttemptID)
	if err != nil {
		return err
	}
	if requiresPositiveCost(info.Demand.Budgets) && (res.QuotaClaimFence == 0 || res.QuotaClaimFence != info.Claim.Fence) {
		return fmt.Errorf("missing or stale protected egress dispatch claim")
	}
	switch info.Decision.State {
	case "settled":
		return nil
	case "admitted":
		claim, cerr := engine.ClaimDispatch(ctx, res.TenantID, res.QuotaAttemptID)
		if cerr != nil {
			return cerr
		}
		info.Claim = claim
	case "dispatching", "unknown":
		if info.Claim.Fence == 0 {
			return fmt.Errorf("missing dispatch claim on attempt %q", res.QuotaAttemptID)
		}
	default:
		return fmt.Errorf("cannot settle quota attempt in state %q", info.Decision.State)
	}

	nativeTokens := res.CostBasisHint == egresscallout.BAICPrincipalTokenTariff
	var reported quotaplex.Vector
	if nativeTokens {
		reported = baicTariffUsage(usage)
	}
	// What was reported also replaces the estimate made from the request.
	partial := quotaplex.PartialUsage{Observed: reported, Estimated: reported}
	// Never let a missing response zero a protected money draw. The
	// dispatch claim and hold survive disconnects and policy changes.
	protected := requiresPositiveCost(info.Demand.Budgets)
	if protected && (unknownExposure || res.UsageUnknownHint || len(info.Plan.Prices) == 0) {
		return engine.MarkUnknownWithUsage(ctx, info.Claim, "Business AI Code egress usage is unconfirmed", partial)
	}
	actual := quotaplex.CloneVector(info.Demand.Bounds)
	if nativeTokens {
		// Use the admitted plan even if a policy has changed. Do not apply the
		// generic token aliases here: all four meters must be disjoint.
		if !protected || info.Demand.Target.ModelVersion == "" || actual["thought_tokens"] == 0 {
			return fmt.Errorf("protected Business AI Code tariff does not match the admitted plan")
		}
		if !usage.CompleteBAICTokens() {
			return engine.MarkUnknownWithUsage(ctx, info.Claim, "Business AI Code token breakdown is incomplete", partial)
		}
		for _, meter := range quotaProfileCounters(quotaProfileGemini) {
			actual[meter] = reported[meter]
		}
	} else if !unknownExposure && !protected {
		applyObservedUsageToQuotaVector(actual, info.Plan.Meters, usage)
	}
	// Only the fixed request tariff retains status-based refusal handling.
	refused := protected && !nativeTokens && execution.RejectedBeforeProcessing(req.HTTPStatus) && !req.Aborted && !usage.Known()
	unpriced := refused || res.UsageUnknownHint || unknownExposure || len(info.Plan.Prices) == 0
	_, err = engine.Settle(ctx, quotaplex.Settlement{
		TenantID:  res.TenantID,
		AttemptID: res.QuotaAttemptID,
		EventID:   "egress-settle:" + res.ReservationID,
		Claim:     info.Claim,
		Usage:     actual,
		Unpriced:  unpriced,
	})
	return err
}

// baicTariffUsage returns the reported counters in the disjoint meters of the
// token tariff. With no cache breakdown, all input counts at the full rate.
func baicTariffUsage(usage *egresscallout.ObservedUsage) quotaplex.Vector {
	reported := quotaplex.Vector{}
	if !usage.Known() || usage.Validate() != nil {
		return reported
	}
	if usage.InputTokens != nil {
		reported["uncached_input_tokens"], reported["cached_tokens"] = *usage.InputTokens, 0
		if usage.CachedTokens != nil {
			reported["cached_tokens"] = *usage.CachedTokens
			reported["uncached_input_tokens"] -= *usage.CachedTokens
		}
	}
	if usage.OutputTokens != nil {
		reported["output_tokens"] = *usage.OutputTokens
	}
	if usage.ThoughtTokens != nil {
		reported["thought_tokens"] = *usage.ThoughtTokens
	}
	return reported
}

func applyObservedUsageToQuotaVector(actual quotaplex.Vector, meters map[string]quotaplex.Meter, usage *egresscallout.ObservedUsage) {
	if usage == nil || !usage.Known() {
		return
	}
	setIfMeter := func(meter string, val *int64) {
		if val == nil {
			return
		}
		if def, ok := meters[meter]; ok && def.Unit == "tokens" {
			actual[meter] = *val
		}
	}
	setIfMeter("input_tokens", usage.InputTokens)
	if usage.InputTokens != nil {
		if def, ok := meters["uncached_input_tokens"]; ok && def.Unit == "tokens" {
			uncached := *usage.InputTokens
			if usage.CachedTokens != nil && uncached >= *usage.CachedTokens {
				uncached -= *usage.CachedTokens
			}
			if usage.CacheWriteTokens != nil && uncached >= *usage.CacheWriteTokens {
				uncached -= *usage.CacheWriteTokens
			}
			actual["uncached_input_tokens"] = uncached
		}
	}
	setIfMeter("output_tokens", usage.OutputTokens)
	setIfMeter("cached_tokens", usage.CachedTokens)
	setIfMeter("cache_read_tokens", usage.CachedTokens)
	setIfMeter("cache_write_tokens", usage.CacheWriteTokens)
	setIfMeter("cache_creation_tokens", usage.CacheWriteTokens)
	setIfMeter("thought_tokens", usage.ThoughtTokens)
	setIfMeter("reasoning_tokens", usage.ThoughtTokens)

	var totalVal int64
	hasTotal := false
	switch {
	case usage.TotalTokens != nil:
		totalVal = *usage.TotalTokens
		hasTotal = true
	case usage.InputTokens != nil || usage.OutputTokens != nil:
		if usage.InputTokens != nil {
			totalVal += *usage.InputTokens
		}
		if usage.OutputTokens != nil {
			totalVal += *usage.OutputTokens
		}
		hasTotal = true
	}
	if !hasTotal {
		return
	}
	setIfMeter("total_tokens", &totalVal)
	setIfMeter("tokens", &totalVal)
	if tokMeter, ok, ambiguous := meterOfUnit(meters, "tokens", "tokens"); ok && !ambiguous {
		switch tokMeter {
		case "input_tokens", "uncached_input_tokens", "output_tokens",
			"cached_tokens", "cache_read_tokens", "cache_write_tokens",
			"cache_creation_tokens", "thought_tokens", "reasoning_tokens",
			"total_tokens", "tokens":
		default:
			actual[tokMeter] = totalVal
		}
	}
}

func (h *EgressCalloutHandler) recordLedger(ctx context.Context, res egresscallout.Reservation, req egresscallout.SettleRequest, usage *egresscallout.ObservedUsage, unknownExposure bool) (string, error) {
	if h == nil || h.Connected == nil || h.Connected.Ledger == nil || h.Connected.Ledger.Store() == nil {
		return "", nil
	}
	finishedAt := h.Connected.now().UTC()
	startedAt := res.CreatedAt.UTC()
	if startedAt.IsZero() {
		startedAt = finishedAt
	}
	if startedAt.After(finishedAt) {
		finishedAt = startedAt
	}

	requestID := res.RequestID
	if requestID == "" {
		requestID = res.ReservationID
	}
	resourceID := res.AccessPointID
	if resourceID == "" {
		resourceID = res.ProxyID
	}

	clientID, callerGroups, tags, actorID, actorDisplay := egressCallerActorMetadata(ctx, res, finishedAt)

	status, errClass := egressLedgerStatus(req, unknownExposure)

	ledgerUsage := usage.ToLedgerUsage()
	usageBound := ""
	if unknownExposure && ledgerUsage != nil {
		usageBound = usageledger.UsageLowerBound
	}

	hookSummary := egressHookSummary(ctx)
	billingTier := h.deriveEgressBillingTier(ctx, res)
	actorOrigin := deriveEgressActorOrigin(ctx, res)

	rec := usageledger.Record{
		ID:               usageledger.NewID(),
		TenantID:         res.TenantID,
		StartedAt:        startedAt,
		FinishedAt:       finishedAt,
		LatencyMS:        req.LatencyMS,
		LatencyKnown:     req.LatencyMS > 0,
		Plane:            usageledger.PlaneLLM,
		Provider:         res.Target.Provider,
		ResourceID:       resourceID,
		Operation:        res.Target.Operation,
		ModelID:          res.Target.Model,
		PrincipalID:      res.PrincipalID,
		PrincipalDisplay: res.PrincipalDisplay,
		ActorID:          actorID,
		ActorDisplay:     actorDisplay,
		ClientID:         clientID,
		CallerGroups:     callerGroups,
		AccessPointID:    res.AccessPointID,
		CallerKind:       res.CallerKind,
		BudgetIDs:        append([]string(nil), res.BudgetIDs...),
		RequestID:        requestID,
		TraceID:          res.TraceID,
		SpanID:           res.SpanID,
		ProviderStatus:   req.HTTPStatus,
		QuotaAttemptID:   res.QuotaAttemptID,
		Streaming:        res.Target.Streaming,
		Status:           status,
		HTTPStatus:       req.HTTPStatus,
		ErrorClass:       errClass,
		Source:           usageledger.SourceEgressCallout,
		Tags:             tags,
		Requests:         1,
		Usage:            ledgerUsage,
		UsageBound:       usageBound,
		Cost:             usageledger.UnknownCost(),
		Hooks:            hookSummary,
		PolicyID:         res.PolicyID,
		PolicyRule:       res.PolicyRule,
		ApprovalID:       res.ApprovalID,
		AuditPolicyRules: append([]string(nil), res.AuditPolicyRules...),
		BillingTier:      billingTier,
		ActorOrigin:      actorOrigin,
	}
	rec.WorkflowLoop = deriveEgressWorkflowLoop(res, rec)

	// A failed native call may still have a verified token debit.
	nativeTokens := res.CostBasisHint == egresscallout.BAICPrincipalTokenTariff
	if !unknownExposure && !res.Target.ControlOp && (nativeTokens || req.HTTPStatus >= 200 && req.HTTPStatus < 300) {
		settled := false
		if !res.UsageUnknownHint && res.QuotaAttemptID != "" && h.Connected.Quota != nil {
			if c, _, ok, unsettled := h.Connected.Quota.settledCostAll(ctx, res.TenantID, []string{res.QuotaAttemptID}); ok && !unsettled {
				rec.Cost = c
				settled = true
			}
		}
		if !settled && !nativeTokens && rec.Usage != nil && h.Connected.Store != nil {
			h.applyEgressLedgerPricing(ctx, res, &rec)
		}
	}

	if err := rec.ValidateWith(usageledger.ValidationOptions{MaxTokens: usageledger.MaxRecordTokens}); err != nil {
		return "", err
	}
	if err := h.Connected.Ledger.Store().Append(ctx, rec); err != nil {
		return "", err
	}
	return rec.ID, nil
}

func egressCallerActorMetadata(ctx context.Context, res egresscallout.Reservation, finishedAt time.Time) (clientID string, callerGroups []string, tags map[string]string, actorID, actorDisplay string) {
	clientID, callerGroups, tags = egressCallerMetadata(ctx, finishedAt)
	if clientID == "" {
		clientID = res.ClientID
	}
	if len(tags) == 0 && len(res.Tags) > 0 {
		tags = maps.Clone(res.Tags)
	}
	actorID, actorDisplay = res.ActorID, res.ActorDisplay
	if state := egressStateFrom(ctx); state != nil && state.identity != nil {
		if actorID == "" {
			actorID = state.identity.ActorID
		}
		if actorDisplay == "" {
			actorDisplay = boundedDisplay(state.identity.ActorSubject)
		}
	}
	return clientID, callerGroups, tags, actorID, actorDisplay
}

func (h *EgressCalloutHandler) applyEgressLedgerPricing(ctx context.Context, res egresscallout.Reservation, rec *usageledger.Record) {
	prices, err := h.Connected.ModelPrices(ctx, res.TenantID)
	if err != nil || len(prices) == 0 {
		return
	}
	var discountAdj *usageledger.DiscountAdjustment
	lookupRec := *rec
	lookupRec.ResourceID = res.SurfaceID
	discount, derr := h.Connected.resolveRecordDiscount(ctx, h.Connected.Quota, lookupRec)
	if derr != nil {
		// Fail closed on cost when discount resolution errors or ties.
		rec.Cost = usageledger.UnknownCost()
		return
	}
	if discount != nil {
		num, den, merr := pricecatalog.DiscountMultiplier(*discount)
		if merr != nil {
			rec.Cost = usageledger.UnknownCost()
			return
		}
		discountAdj = &usageledger.DiscountAdjustment{
			ID:          discount.ID,
			DiscountPct: discount.DiscountPct,
			Num:         num,
			Den:         den,
		}
	}
	cost, grossUSD, netUSD := usageledger.EstimateWithDiscount(prices, *rec, discountAdj)
	rec.Cost = cost
	if cost.Basis == usageledger.BasisUnknown {
		return
	}
	rec.GrossCostUSD = grossUSD
	rec.NetCostUSD = netUSD
	if discountAdj != nil {
		rec.DiscountID = discountAdj.ID
		rec.DiscountPct = discountAdj.DiscountPct
	}
}

func (h *EgressCalloutHandler) deriveEgressBillingTier(ctx context.Context, res egresscallout.Reservation) string {
	if res.BillingTier != "" {
		return res.BillingTier
	}
	if res.Target.Provider == modelapi.ProviderBusinessAICode || res.Target.WireFormat == egresscallout.WireBusinessAICode {
		return usageledger.BillingTierUnknown
	}
	if res.SurfaceID != "" {
		if surf, exists, err := h.loadEgressSurfaceSpec(ctx, res.TenantID, res.SurfaceID); err == nil && exists {
			switch classifySurfaceTierCategory(surf) {
			case TierCategory1PPool:
				return usageledger.BillingTierIncludedPool
			case TierCategory1PPAYG:
				return usageledger.BillingTier1PPAYG
			case TierCategory3PPAYG:
				return usageledger.BillingTier3PPAYG
			}
		}
	}
	switch res.Target.WireFormat {
	case egresscallout.WireCloudCodePA, egresscallout.WireAntigravityWeb:
		return usageledger.BillingTierIncludedPool
	case egresscallout.WireAnthropic, egresscallout.WireOpenAI:
		return usageledger.BillingTier3PPAYG
	case egresscallout.WireGenAI:
		switch classifyProviderTierCategory(res.Target.Provider) {
		case TierCategory1PPool:
			return usageledger.BillingTierIncludedPool
		case TierCategory1PPAYG:
			return usageledger.BillingTier1PPAYG
		case TierCategory3PPAYG:
			return usageledger.BillingTier3PPAYG
		}
	}
	switch classifyProviderTierCategory(res.Target.Provider) {
	case TierCategory1PPool:
		return usageledger.BillingTierIncludedPool
	case TierCategory1PPAYG:
		return usageledger.BillingTier1PPAYG
	case TierCategory3PPAYG:
		return usageledger.BillingTier3PPAYG
	default:
		return usageledger.BillingTierUnknown
	}
}

func deriveEgressWorkflowLoop(res egresscallout.Reservation, rec usageledger.Record) string {
	if v := deriveWorkflowLoop(res.APLabels, rec); v != usageledger.WorkflowLoopUnknown {
		return v
	}
	switch res.CallerKind {
	case CallerAgent:
		return usageledger.WorkflowLoopOuter
	case CallerUser, CallerClient:
		return usageledger.WorkflowLoopInner
	}
	switch res.Target.WireFormat {
	case egresscallout.WireBusinessAICode, egresscallout.WireCloudCodePA, egresscallout.WireAntigravityWeb:
		return usageledger.WorkflowLoopInner
	default:
		return usageledger.WorkflowLoopUnknown
	}
}

func deriveEgressActorOrigin(ctx context.Context, res egresscallout.Reservation) string {
	if res.ActorID != "" {
		return usageledger.ActorOriginAgent
	}
	if state := egressStateFrom(ctx); state != nil && state.identity != nil && state.identity.ActorID != "" {
		return usageledger.ActorOriginAgent
	}
	switch res.CallerKind {
	case CallerAgent:
		return usageledger.ActorOriginAgent
	case CallerUser, CallerClient:
		return usageledger.ActorOriginHuman
	default:
		return usageledger.ActorOriginUnknown
	}
}

func egressCallerMetadata(ctx context.Context, finishedAt time.Time) (string, []string, map[string]string) {
	state := egressStateFrom(ctx)
	if state == nil {
		return "", nil, nil
	}
	var callerGroups []string
	if state.identity != nil {
		if view, known := auth.VerifiedIdentityGroups(state.identity, finishedAt); known {
			groups := view.IDs
			if groups == nil {
				groups = []string{}
			}
			callerGroups = usageledger.SanitizeCallerGroups(sharing.QualifyGroups(view.Source, groups))
		}
	}
	return state.caller.ClientID, callerGroups, state.apTags
}

func egressLedgerStatus(req egresscallout.SettleRequest, unknownExposure bool) (string, string) {
	switch {
	case req.Aborted:
		return usageledger.StatusUnknown, "egress_aborted"
	case req.HTTPStatus >= 400:
		return usageledger.StatusError, errorClass(req.HTTPStatus)
	case unknownExposure:
		return usageledger.StatusUnknown, "usage_unknown"
	default:
		return usageledger.StatusOK, ""
	}
}

func egressHookSummary(ctx context.Context) *usageledger.HookSummary {
	state := egressStateFrom(ctx)
	if state == nil {
		return nil
	}
	allHooks := append(append([]usageledger.HookResult(nil), state.reqHookResults...), state.respHookResults...)
	uninspected := state.reqUninspected + state.respUninspected
	if len(allHooks) == 0 && uninspected == 0 {
		return nil
	}
	hookSummary := &usageledger.HookSummary{UninspectedParts: uninspected}
	for _, hr := range allHooks {
		hookSummary.Add(hr)
	}
	hookSummary.Summarize()
	return hookSummary
}

func uniqueBudgetIDs(draws []quotaplex.BudgetDraw) []string {
	if len(draws) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(draws))
	var out []string
	for _, d := range draws {
		if d.ID != "" && d.ID != quotaplex.OrganizationBudgetID && !strings.HasPrefix(d.ID, "delegation/") && !seen[d.ID] {
			seen[d.ID] = true
			out = append(out, d.ID)
		}
	}
	sort.Strings(out)
	return out
}
