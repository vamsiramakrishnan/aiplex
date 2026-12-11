package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/rs/zerolog/log"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	topUpDecideMaxBodyBytes = 64 << 10
	topUpDefaultListLimit   = 100
	topUpMaxListLimit       = 500
	topUpApplyMaxCASRetries = 8
)

// TopUpRequestsConfig configures the /api/v1/top-up-requests approval workflow handler.
type TopUpRequestsConfig struct {
	Connected   *ConnectedHandler
	TopUpStore  *budgets.TopUpRequestStore
	Store       resources.Store
	Adjustments *AdjustmentCache
	Tenant      TenantResolver
	Audit       audit.Store
	Signer      *receipts.Ed25519Signer
	Alerts      alerts.EventSink
	Development bool
	Now         func() time.Time
}

// TopUpRequestsHandler serves tenant-scoped budget top-up request listing,
// inspection, and two-phase CAS approval/rejection decisions.
type TopUpRequestsHandler struct {
	connected   *ConnectedHandler
	topUpStore  *budgets.TopUpRequestStore
	store       resources.Store
	adjustments *AdjustmentCache
	tenant      TenantResolver
	audit       audit.Store
	signer      *receipts.Ed25519Signer
	alerts      alerts.EventSink
	development bool
	nowFn       func() time.Time
}

// NewTopUpRequestsHandler constructs a TopUpRequestsHandler with safe defaults from cfg.Connected.
func NewTopUpRequestsHandler(cfg TopUpRequestsConfig) *TopUpRequestsHandler {
	store := cfg.Store
	if store == nil && cfg.Connected != nil {
		store = cfg.Connected.Store
	}
	topUpStore := cfg.TopUpStore
	if topUpStore == nil && store != nil {
		topUpStore = budgets.NewTopUpRequestStore(store)
	}
	adj := cfg.Adjustments
	if adj == nil && cfg.Connected != nil {
		adj = cfg.Connected.budgetAdjustmentCache()
	}
	tenant := cfg.Tenant
	if tenant == nil && cfg.Connected != nil {
		tenant = cfg.Connected.Tenant
	}
	alertSink := cfg.Alerts
	if !quotaInterfacePresent(alertSink) && cfg.Connected != nil {
		alertSink = cfg.Connected.alertSink()
	}
	dev := cfg.Development || (cfg.Connected != nil && cfg.Connected.Development)
	return &TopUpRequestsHandler{
		connected:   cfg.Connected,
		topUpStore:  topUpStore,
		store:       store,
		adjustments: adj,
		tenant:      tenant,
		audit:       cfg.Audit,
		signer:      cfg.Signer,
		alerts:      alertSink,
		development: dev,
		nowFn:       cfg.Now,
	}
}

// Mount registers /top-up-requests routes on r.
func (h *TopUpRequestsHandler) Mount(r chi.Router) {
	r.Route("/top-up-requests", func(r chi.Router) {
		r.Get("/", h.List)
		r.Get("/{id}", h.Get)
		r.Post("/{id}/decide", h.Decide)
	})
}

func (h *TopUpRequestsHandler) currentTime() time.Time {
	if h != nil && h.nowFn != nil {
		return h.nowFn().UTC()
	}
	if h != nil && h.connected != nil {
		return h.connected.now().UTC()
	}
	return time.Now().UTC()
}

// DecideTopUpRequestBody is the strict request payload for POST /api/v1/top-up-requests/{id}/decide.
type DecideTopUpRequestBody struct {
	Decision       string `json:"decision"`
	ApprovedAmount string `json:"approved_amount,omitempty"`
	Note           string `json:"note,omitempty"`
}

// List handles GET /api/v1/top-up-requests.
func (h *TopUpRequestsHandler) List(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.resolveTenantAndStore(w, r)
	if !ok {
		return
	}
	identity := GetWIFIdentity(r.Context())
	if (identity == nil || strings.TrimSpace(identity.PrincipalID) == "") && !h.development {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return
	}
	filter, err := parseTopUpListQuery(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_QUERY", err.Error())
		return
	}
	now := h.currentTime()
	isOperator := isOperatorPrincipal(r, h.development)
	requestedLimit := filter.Limit
	if !isOperator {
		filter.Limit = 0
	}
	items, err := h.topUpStore.List(r.Context(), tenant, filter, now)
	if err != nil {
		writeTopUpDecisionError(w, r, err)
		return
	}
	if !isOperator {
		callerPrincipal, callerActorID := topUpCallerFields(identity, h.development)
		approver, hasApprover := buildTopUpApproverOptional(r, h.development, now)
		items = filterVisibleTopUpRequests(items, callerPrincipal, callerActorID, approver, hasApprover, requestedLimit)
	}
	if items == nil {
		items = []budgets.TopUpRequest{}
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, map[string]any{"top_up_requests": items})
}

// Get handles GET /api/v1/top-up-requests/{id}, returning 404 for invisible requests.
func (h *TopUpRequestsHandler) Get(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.resolveTenantAndStore(w, r)
	if !ok {
		return
	}
	identity := GetWIFIdentity(r.Context())
	if (identity == nil || strings.TrimSpace(identity.PrincipalID) == "") && !h.development {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return
	}
	id := idParam(r)
	now := h.currentTime()
	req, err := h.topUpStore.Get(r.Context(), tenant, id, now)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) || errors.Is(err, budgets.ErrTopUpInvalid) {
			Error(w, r, http.StatusNotFound, "NOT_FOUND", "top-up request not found")
			return
		}
		writeTopUpDecisionError(w, r, err)
		return
	}
	if !isOperatorPrincipal(r, h.development) {
		callerPrincipal, callerActorID := topUpCallerFields(identity, h.development)
		approver, hasApprover := buildTopUpApproverOptional(r, h.development, now)
		if !canViewTopUpRequest(callerPrincipal, callerActorID, approver, hasApprover, req) {
			Error(w, r, http.StatusNotFound, "NOT_FOUND", "top-up request not found")
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, req)
}

// Decide handles POST /api/v1/top-up-requests/{id}/decide.
func (h *TopUpRequestsHandler) Decide(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.resolveTenantAndStore(w, r)
	if !ok {
		return
	}
	now := h.currentTime()
	approver, status, code, msg := buildTopUpApproverForDecision(r, h.development, now)
	if status != 0 {
		Error(w, r, status, code, msg)
		return
	}
	body, err := decodeDecideTopUpBody(r)
	if err != nil {
		budgetFieldError(w, r, err)
		return
	}
	id := idParam(r)
	existing, err := h.topUpStore.Get(r.Context(), tenant, id, now)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) || errors.Is(err, budgets.ErrTopUpInvalid) {
			Error(w, r, http.StatusNotFound, "NOT_FOUND", "top-up request not found")
			return
		}
		writeTopUpDecisionError(w, r, err)
		return
	}
	switch body.Decision {
	case budgets.TopUpDecisionApprove:
		h.decideApprove(w, r, tenant, existing, approver, body, now)
	case budgets.TopUpDecisionReject:
		h.decideReject(w, r, tenant, existing, approver, body, now)
	}
}

func (h *TopUpRequestsHandler) decideApprove(
	w http.ResponseWriter,
	r *http.Request,
	tenant string,
	existing budgets.TopUpRequest,
	approver budgets.TopUpApprover,
	body DecideTopUpRequestBody,
	now time.Time,
) {
	if h.store == nil {
		Error(w, r, http.StatusServiceUnavailable, "TOP_UP_UNAVAILABLE", "resource store is not configured")
		return
	}
	approvedAmount := strings.TrimSpace(body.ApprovedAmount)
	if approvedAmount == "" {
		approvedAmount = existing.RequestedAmount
	}
	if status, code, msg, vErr := h.validateApprovedTopUpAmount(r.Context(), tenant, existing, approvedAmount); status != 0 {
		Error(w, r, status, code, msg)
		return
	} else if vErr != nil {
		budgetFieldError(w, r, vErr)
		return
	}
	claimed, err := h.topUpStore.ClaimDecision(r.Context(), tenant, existing.ID, approver, budgets.TopUpDecisionApprove, approvedAmount, body.Note, now)
	if err != nil {
		writeTopUpDecisionError(w, r, err)
		return
	}
	adjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, claimed.BudgetID, claimed.ScopeKey)
	entryID := "tur-" + claimed.ID
	rc, err := h.buildTopUpReceipt(tenant, claimed, budgets.TopUpStatusApproved, adjID, entryID, approver.PrincipalID, now)
	if err != nil {
		h.rollbackTopUpDecision(r.Context(), tenant, existing.ID, "rollback: receipt signing failed")
		Error(w, r, http.StatusServiceUnavailable, "TOP_UP_RECEIPT_ERROR", "failed to sign top-up decision receipt")
		return
	}
	adjID, entryID, err = h.applyApprovedTopUpAdjustment(r.Context(), tenant, claimed, approver.PrincipalID, now)
	if err != nil {
		h.rollbackTopUpDecision(r.Context(), tenant, existing.ID, "rollback: adjustment apply failed")
		Error(w, r, http.StatusServiceUnavailable, "TOP_UP_APPLY_FAILED", "failed to apply approved budget top-up adjustment")
		return
	}
	h.invalidateTopUpAdjustmentKey(tenant, claimed.BudgetID, claimed.ScopeKey)

	if err := h.appendTopUpAudit(r, tenant, claimed, budgets.TopUpStatusApproved, approver.PrincipalID, adjID, entryID, now); err != nil {
		if rbAdjErr := h.rollbackApprovedTopUpAdjustment(r.Context(), tenant, adjID, entryID, claimed); rbAdjErr != nil {
			log.Error().Err(rbAdjErr).Str("tenant", tenant).Str("topup_request_id", existing.ID).Msg("top-up adjustment rollback after audit failure failed")
		} else {
			h.rollbackTopUpDecision(r.Context(), tenant, existing.ID, "rollback: audit append failed")
		}
		Error(w, r, http.StatusServiceUnavailable, "AUDIT_UNAVAILABLE", "failed to record top-up decision audit event")
		return
	}
	finalized, err := h.topUpStore.FinalizeDecision(r.Context(), tenant, existing.ID, adjID, entryID, rc, now)
	if err != nil {
		if rbAdjErr := h.rollbackApprovedTopUpAdjustment(r.Context(), tenant, adjID, entryID, claimed); rbAdjErr != nil {
			log.Error().Err(rbAdjErr).Str("tenant", tenant).Str("topup_request_id", existing.ID).Msg("top-up adjustment rollback after finalize failure failed")
		} else {
			h.rollbackTopUpDecision(r.Context(), tenant, existing.ID, "rollback: finalize decision failed")
		}
		writeTopUpDecisionError(w, r, err)
		return
	}
	emitBudgetTopUpDecidedAlert(h.alerts, tenant, finalized)
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, finalized)
}

func (h *TopUpRequestsHandler) decideReject(
	w http.ResponseWriter,
	r *http.Request,
	tenant string,
	existing budgets.TopUpRequest,
	approver budgets.TopUpApprover,
	body DecideTopUpRequestBody,
	now time.Time,
) {
	claimed, err := h.topUpStore.ClaimDecision(r.Context(), tenant, existing.ID, approver, budgets.TopUpDecisionReject, "", body.Note, now)
	if err != nil {
		writeTopUpDecisionError(w, r, err)
		return
	}
	rc, err := h.buildTopUpReceipt(tenant, claimed, budgets.TopUpStatusRejected, "", "", approver.PrincipalID, now)
	if err != nil {
		h.rollbackTopUpDecision(r.Context(), tenant, existing.ID, "rollback: receipt signing failed")
		Error(w, r, http.StatusServiceUnavailable, "TOP_UP_RECEIPT_ERROR", "failed to sign top-up decision receipt")
		return
	}
	if err := h.appendTopUpAudit(r, tenant, claimed, budgets.TopUpStatusRejected, approver.PrincipalID, "", "", now); err != nil {
		h.rollbackTopUpDecision(r.Context(), tenant, existing.ID, "rollback: audit append failed")
		Error(w, r, http.StatusServiceUnavailable, "AUDIT_UNAVAILABLE", "failed to record top-up decision audit event")
		return
	}
	finalized, err := h.topUpStore.FinalizeDecision(r.Context(), tenant, existing.ID, "", "", rc, now)
	if err != nil {
		h.rollbackTopUpDecision(r.Context(), tenant, existing.ID, "rollback: finalize decision failed")
		writeTopUpDecisionError(w, r, err)
		return
	}
	emitBudgetTopUpDecidedAlert(h.alerts, tenant, finalized)
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, finalized)
}

func (h *TopUpRequestsHandler) validateApprovedTopUpAmount(ctx context.Context, tenant string, existing budgets.TopUpRequest, approvedAmount string) (int, string, string, error) {
	var meters map[string]quotaplex.Meter
	var hasEngine bool
	if h.connected != nil {
		if eng := h.connected.budgetEngine(tenant); eng != nil {
			meters = eng.PolicyMeters()
			hasEngine = true
		}
	}
	rec, err := h.store.Get(ctx, tenant, budgets.Kind, existing.BudgetID)
	var b budgets.Budget
	switch {
	case err == nil:
		b, err = budgets.Decode(rec.ID, rec.Spec)
		if err == nil {
			err = b.Validate()
		}
		if err != nil {
			return http.StatusServiceUnavailable, "BUDGETS_INVALID", "target budget definition is invalid", nil
		}
		if existing.Unit != "" && b.EffectiveUnit() != existing.Unit {
			return 0, "", "", withField("approved_amount", fmt.Errorf("request unit %q does not match budget unit %q", existing.Unit, b.EffectiveUnit()))
		}
	case errors.Is(err, resources.ErrNotFound):
		b = budgets.Budget{Limit: budgets.Limit{Unit: existing.Unit, Currency: existing.Currency}}
	default:
		return http.StatusServiceUnavailable, "TOP_UP_UNAVAILABLE", "unable to load target budget definition", nil
	}
	scale, err := adjustmentTargetScale(b, meters)
	if err != nil {
		return http.StatusServiceUnavailable, "BUDGETS_INVALID", err.Error(), nil
	}
	if err := validatePositiveBudgetAmountForTarget(b, scale, hasEngine, approvedAmount, "approved_amount"); err != nil {
		return 0, "", "", err
	}
	return 0, "", "", nil
}

func (h *TopUpRequestsHandler) rollbackTopUpDecision(ctx context.Context, tenant, id, reason string) {
	rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, rbErr := h.topUpStore.RollbackDecision(rbCtx, tenant, id, reason, h.currentTime()); rbErr != nil {
		log.Error().Err(rbErr).Str("tenant", tenant).Str("topup_request_id", id).Msg("top-up rollback decision failed")
	}
}

func (h *TopUpRequestsHandler) rollbackApprovedTopUpAdjustment(ctx context.Context, tenant, adjID, entryID string, req budgets.TopUpRequest) error {
	rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for attempt := 0; attempt < topUpApplyMaxCASRetries; attempt++ {
		rec, err := h.store.Get(rbCtx, tenant, budgets.KindAdjustment, adjID)
		if errors.Is(err, resources.ErrNotFound) {
			h.invalidateTopUpAdjustmentKey(tenant, req.BudgetID, req.ScopeKey)
			return nil
		}
		if err != nil {
			return err
		}
		adj, err := budgets.DecodeAdjustment(rec.ID, rec.Spec)
		if err != nil {
			return err
		}
		kept := make([]budgets.AdjustmentEntry, 0, len(adj.Entries))
		removed := false
		for _, e := range adj.Entries {
			if e.ID == entryID {
				removed = true
				continue
			}
			kept = append(kept, e)
		}
		if !removed {
			h.invalidateTopUpAdjustmentKey(tenant, req.BudgetID, req.ScopeKey)
			return nil
		}
		if len(kept) == 0 {
			derr := h.store.Delete(rbCtx, tenant, budgets.KindAdjustment, adjID, rec.Revision)
			if derr == nil || errors.Is(derr, resources.ErrNotFound) {
				h.invalidateTopUpAdjustmentKey(tenant, req.BudgetID, req.ScopeKey)
				return nil
			}
			if errors.Is(derr, resources.ErrConflict) && attempt+1 < topUpApplyMaxCASRetries {
				continue
			}
			return derr
		}
		adj.Entries = kept
		spec, err := json.Marshal(adj)
		if err != nil {
			return err
		}
		_, perr := h.store.Put(rbCtx, resources.Record{
			TenantID: tenant,
			Kind:     budgets.KindAdjustment,
			ID:       adjID,
			Spec:     spec,
		}, rec.Revision)
		if perr == nil {
			h.invalidateTopUpAdjustmentKey(tenant, req.BudgetID, req.ScopeKey)
			return nil
		}
		if errors.Is(perr, resources.ErrConflict) && attempt+1 < topUpApplyMaxCASRetries {
			continue
		}
		return perr
	}
	return resources.ErrConflict
}

func (h *TopUpRequestsHandler) applyApprovedTopUpAdjustment(ctx context.Context, tenant string, req budgets.TopUpRequest, approverID string, now time.Time) (string, string, error) {
	entryID := "tur-" + req.ID
	exp := req.WindowEnd.UTC()
	if exp.IsZero() {
		exp = req.ExpiresAt.UTC()
	}
	if !exp.After(now) {
		return "", "", errors.New("top-up expiry is not in the future")
	}
	adjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, req.BudgetID, req.ScopeKey)
	entry := budgets.AdjustmentEntry{
		ID:        entryID,
		Mode:      budgets.AdjustmentModeTopUp,
		Unit:      req.Unit,
		Currency:  req.Currency,
		Amount:    req.ApprovedAmount,
		WindowID:  req.WindowID,
		ExpiresAt: &exp,
		Reason:    boundedPrintable("top-up request "+req.ID, 256),
		GrantedBy: boundedPrintable(approverID, 256),
		CreatedAt: now,
	}

	for attempt := 0; attempt < topUpApplyMaxCASRetries; attempt++ {
		adj, expectedRev, alreadyApplied, err := h.loadAdjustmentForTopUpCAS(ctx, tenant, adjID, req, entryID)
		if err != nil {
			return "", "", err
		}
		if alreadyApplied {
			return adjID, entryID, nil
		}
		if len(adj.Entries) >= budgets.MaxAdjustmentEntries {
			return "", "", fmt.Errorf("at most %d adjustment entries per principal", budgets.MaxAdjustmentEntries)
		}
		adj.Entries = append(adj.Entries, entry)
		if err := adj.Validate(); err != nil {
			return "", "", err
		}
		spec, err := json.Marshal(adj)
		if err != nil {
			return "", "", err
		}
		_, perr := h.store.Put(ctx, resources.Record{
			TenantID: tenant,
			Kind:     budgets.KindAdjustment,
			ID:       adjID,
			Spec:     spec,
		}, expectedRev)
		if perr == nil {
			return adjID, entryID, nil
		}
		if errors.Is(perr, resources.ErrConflict) && attempt+1 < topUpApplyMaxCASRetries {
			continue
		}
		return "", "", perr
	}
	return "", "", resources.ErrConflict
}

func (h *TopUpRequestsHandler) loadAdjustmentForTopUpCAS(ctx context.Context, tenant, adjID string, req budgets.TopUpRequest, entryID string) (budgets.Adjustment, uint64, bool, error) {
	rec, err := h.store.Get(ctx, tenant, budgets.KindAdjustment, adjID)
	if errors.Is(err, resources.ErrNotFound) {
		return budgets.Adjustment{
			ID:          adjID,
			TargetKind:  budgets.AdjustmentTargetBudget,
			TargetID:    req.BudgetID,
			ScopeKey:    req.ScopeKey,
			PrincipalID: req.PrincipalID,
		}, 0, false, nil
	}
	if err != nil {
		return budgets.Adjustment{}, 0, false, err
	}
	adj, err := budgets.DecodeAdjustment(rec.ID, rec.Spec)
	if err == nil {
		err = adj.Validate()
	}
	if err != nil {
		return budgets.Adjustment{}, 0, false, err
	}
	for _, existing := range adj.Entries {
		if existing.ID == entryID {
			return adj, rec.Revision, true, nil
		}
	}
	return adj, rec.Revision, false, nil
}

func (h *TopUpRequestsHandler) invalidateTopUpAdjustmentKey(tenant, budgetID, scopeKey string) {
	if h.adjustments != nil {
		h.adjustments.InvalidateKey(tenant, budgets.AdjustmentTargetBudget, budgetID, scopeKey)
	}
	if h.connected != nil {
		h.connected.budgetMu.Lock()
		connCache := h.connected.adjustmentCache
		h.connected.budgetMu.Unlock()
		if connCache != nil && connCache != h.adjustments {
			connCache.InvalidateKey(tenant, budgets.AdjustmentTargetBudget, budgetID, scopeKey)
		}
	}
}

func (h *TopUpRequestsHandler) buildTopUpReceipt(tenant string, claimed budgets.TopUpRequest, decision, adjID, entryID, decidedBy string, now time.Time) (*budgets.TopUpReceipt, error) {
	decidedAt := now
	if claimed.DecidedAt != nil && !claimed.DecidedAt.IsZero() {
		decidedAt = claimed.DecidedAt.UTC()
	}
	if h.signer == nil {
		return &budgets.TopUpReceipt{
			Signed:     false,
			RecordedAt: now,
		}, nil
	}
	approvedAmt := ""
	if decision == budgets.TopUpStatusApproved {
		approvedAmt = claimed.ApprovedAmount
	}
	signed, err := h.signer.SignTopUpDecision(receipts.TopUpDecisionReceipt{
		Type:              receipts.TopUpDecisionReceiptDomain,
		RequestID:         claimed.ID,
		TenantID:          tenant,
		BudgetID:          claimed.BudgetID,
		PrincipalID:       claimed.PrincipalID,
		Decision:          decision,
		ApprovedAmount:    approvedAmt,
		Currency:          claimed.Currency,
		Unit:              claimed.Unit,
		WindowEnd:         claimed.WindowEnd,
		AdjustmentID:      adjID,
		AdjustmentEntryID: entryID,
		DecidedBy:         decidedBy,
		DecidedAt:         decidedAt,
	})
	if err != nil {
		return nil, err
	}
	return &budgets.TopUpReceipt{
		KeyID:         signed.KeyID,
		PayloadSHA256: signed.PayloadSHA256,
		Signature:     signed.Signature,
		Signed:        true,
		RecordedAt:    now,
	}, nil
}

func (h *TopUpRequestsHandler) appendTopUpAudit(r *http.Request, tenant string, req budgets.TopUpRequest, decision, decidedBy, adjID, entryID string, now time.Time) error {
	if h.audit == nil {
		return nil
	}
	summary := fmt.Sprintf("top-up %s %s for budget %s principal %s", req.ID, decision, req.BudgetID, req.PrincipalID)
	if decision == budgets.TopUpStatusApproved && req.ApprovedAmount != "" {
		summary = fmt.Sprintf("top-up %s approved (%s %s) for budget %s principal %s entry %s",
			req.ID, req.ApprovedAmount, topUpAlertUnit(req), req.BudgetID, req.PrincipalID, entryID)
	}
	ev := audit.Event{
		ID:           audit.NewID(),
		Timestamp:    now,
		TenantID:     tenant,
		PrincipalID:  decidedBy,
		Method:       r.Method,
		Path:         r.URL.Path,
		Action:       "topup." + decision,
		ResourceKind: budgets.KindTopUpRequest,
		ResourceID:   req.ID,
		StatusCode:   http.StatusOK,
		RequestID:    GetRequestID(r.Context()),
		Summary:      sanitizeAlertField(summary, audit.MaxSummaryLength, true, "top-up decision"),
	}
	if adjID != "" {
		ev.CanonicalURI = sanitizeAlertField("budget-adjustment/"+adjID, 512, false, "")
	}
	return h.audit.Append(r.Context(), ev)
}

func (h *TopUpRequestsHandler) resolveTenantAndStore(w http.ResponseWriter, r *http.Request) (string, bool) {
	if h == nil || h.tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "TOP_UP_UNAVAILABLE", "top-up service unavailable")
		return "", false
	}
	tenant, err := h.tenant(r)
	if err != nil || tenant == "" {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
		return "", false
	}
	if h.topUpStore == nil {
		Error(w, r, http.StatusServiceUnavailable, "TOP_UP_UNAVAILABLE", "top-up request store unavailable")
		return "", false
	}
	return tenant, true
}

func decodeDecideTopUpBody(r *http.Request) (DecideTopUpRequestBody, error) {
	var body DecideTopUpRequestBody
	raw, err := io.ReadAll(io.LimitReader(r.Body, topUpDecideMaxBodyBytes+1))
	if err != nil || len(raw) > topUpDecideMaxBodyBytes {
		return body, errors.New("bounded JSON payload required")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return body, errors.New("JSON object required")
	}
	if err := modelapi.ValidateJSON(trimmed); err != nil {
		return body, err
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return body, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return body, errors.New("trailing JSON data")
	}
	body.Decision = strings.TrimSpace(body.Decision)
	if body.Decision != budgets.TopUpDecisionApprove && body.Decision != budgets.TopUpDecisionReject {
		return body, withField("decision", fmt.Errorf("decision must be %q or %q", budgets.TopUpDecisionApprove, budgets.TopUpDecisionReject))
	}
	if body.Decision == budgets.TopUpDecisionReject && strings.TrimSpace(body.ApprovedAmount) != "" {
		return body, withField("approved_amount", errors.New("approved_amount is only valid when decision is approve"))
	}
	return body, nil
}

func parseTopUpListQuery(r *http.Request) (budgets.TopUpFilter, error) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return budgets.TopUpFilter{}, errors.New("malformed query string")
	}
	allowed := map[string]bool{"status": true, "principal_id": true, "budget_id": true, "limit": true}
	for k, v := range values {
		if !allowed[k] {
			return budgets.TopUpFilter{}, errors.New("unknown query parameter " + strconv.Quote(k))
		}
		if len(v) != 1 {
			return budgets.TopUpFilter{}, errors.New("query parameter " + strconv.Quote(k) + " must appear once")
		}
	}
	limit := topUpDefaultListLimit
	if raw := strings.TrimSpace(values.Get("limit")); raw != "" {
		lim, perr := strconv.Atoi(raw)
		if perr != nil || lim < 1 || lim > topUpMaxListLimit {
			return budgets.TopUpFilter{}, fmt.Errorf("limit must be between 1 and %d", topUpMaxListLimit)
		}
		limit = lim
	}
	return budgets.TopUpFilter{
		Status:      strings.TrimSpace(values.Get("status")),
		PrincipalID: strings.TrimSpace(values.Get("principal_id")),
		BudgetID:    strings.TrimSpace(values.Get("budget_id")),
		Limit:       limit,
	}, nil
}

func topUpCallerFields(identity *models.WIFIdentity, development bool) (string, string) {
	if identity != nil && strings.TrimSpace(identity.PrincipalID) != "" {
		return identity.PrincipalID, identity.ActorID
	}
	if development {
		return DevLocalPrincipalID, ""
	}
	return "", ""
}

func buildTopUpApproverForDecision(r *http.Request, development bool, now time.Time) (budgets.TopUpApprover, int, string, string) {
	identity := GetWIFIdentity(r.Context())
	access := GetWIFAccess(r.Context())
	if identity == nil || strings.TrimSpace(identity.PrincipalID) == "" {
		if development {
			allowSelf := strings.EqualFold(strings.TrimSpace(r.Header.Get(devSelfApprovalOptInHeader)), "true")
			return budgets.TopUpApprover{
				PrincipalID:       DevLocalPrincipalID,
				Roles:             []string{string(models.RoleAdmin)},
				AllowSelfApproval: allowSelf,
			}, 0, "", ""
		}
		return budgets.TopUpApprover{}, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required"
	}
	if identity.ActorID != "" {
		return budgets.TopUpApprover{}, http.StatusForbidden, "TOP_UP_FORBIDDEN", "delegated agent callers cannot decide top-up requests"
	}
	roles := extractTopUpApproverRoles(access, development)
	if slices.Contains(roles, "agent") {
		return budgets.TopUpApprover{}, http.StatusForbidden, "TOP_UP_FORBIDDEN", "agent callers cannot decide top-up requests"
	}
	groups := extractTopUpApproverGroups(identity, now)
	allowSelf := development && strings.EqualFold(strings.TrimSpace(r.Header.Get(devSelfApprovalOptInHeader)), "true")
	return budgets.TopUpApprover{
		PrincipalID:       identity.PrincipalID,
		Roles:             roles,
		Groups:            groups,
		AllowSelfApproval: allowSelf,
	}, 0, "", ""
}

func buildTopUpApproverOptional(r *http.Request, development bool, now time.Time) (budgets.TopUpApprover, bool) {
	approver, status, _, _ := buildTopUpApproverForDecision(r, development, now)
	return approver, status == 0
}

func extractTopUpApproverRoles(access *models.ResolvedAccess, development bool) []string {
	if access != nil {
		roles := make([]string, 0, len(access.Roles))
		for _, role := range access.Roles {
			roles = append(roles, string(role))
		}
		return roles
	}
	if development {
		return []string{string(models.RoleAdmin)}
	}
	return nil
}

func extractTopUpApproverGroups(identity *models.WIFIdentity, now time.Time) []string {
	if identity == nil {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	view, known := auth.VerifiedIdentityGroups(identity, now)
	if !known || len(view.IDs) == 0 {
		return nil
	}
	groups := make([]string, 0, len(view.IDs)*2)
	for _, g := range view.IDs {
		groups = append(groups, g)
		if view.Source != "" {
			groups = append(groups, view.Source+":"+g)
		}
	}
	return groups
}

func canViewTopUpRequest(callerPrincipal, callerActorID string, approver budgets.TopUpApprover, hasApprover bool, req budgets.TopUpRequest) bool {
	if callerActorID != "" {
		return false
	}
	if callerPrincipal != "" && req.PrincipalID == callerPrincipal {
		return true
	}
	if !hasApprover {
		return false
	}
	return budgets.CanDecide(approver, req)
}

func filterVisibleTopUpRequests(rows []budgets.TopUpRequest, callerPrincipal, callerActorID string, approver budgets.TopUpApprover, hasApprover bool, limit int) []budgets.TopUpRequest {
	visible := make([]budgets.TopUpRequest, 0, len(rows))
	for _, item := range rows {
		if !canViewTopUpRequest(callerPrincipal, callerActorID, approver, hasApprover, item) {
			continue
		}
		visible = append(visible, item)
		if limit > 0 && len(visible) >= limit {
			break
		}
	}
	return visible
}

func writeTopUpDecisionError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, resources.ErrNotFound):
		Error(w, r, http.StatusNotFound, "NOT_FOUND", "top-up request not found")
	case errors.Is(err, budgets.ErrSelfApproval):
		Error(w, r, http.StatusForbidden, "SELF_APPROVAL_FORBIDDEN", "requesters cannot decide their own top-up request")
	case errors.Is(err, budgets.ErrTopUpForbidden):
		Error(w, r, http.StatusForbidden, "TOP_UP_FORBIDDEN", err.Error())
	case errors.Is(err, budgets.ErrTopUpExpired):
		Error(w, r, http.StatusConflict, "TOP_UP_EXPIRED", err.Error())
	case errors.Is(err, budgets.ErrInvalidTransition), errors.Is(err, resources.ErrConflict):
		Error(w, r, http.StatusConflict, "TOP_UP_CONFLICT", err.Error())
	case errors.Is(err, budgets.ErrTopUpInvalid):
		budgetFieldError(w, r, err)
	default:
		var fe *budgets.FieldError
		if errors.As(err, &fe) {
			budgetFieldError(w, r, err)
			return
		}
		Error(w, r, http.StatusServiceUnavailable, "TOP_UP_UNAVAILABLE", "top-up request store error")
	}
}

func emitBudgetTopUpDecidedAlert(sink alerts.EventSink, tenant string, req budgets.TopUpRequest) {
	if sink == nil {
		return
	}
	t := sanitizeAlertField(tenant, 512, false, "")
	if t == "" {
		return
	}
	reqID := sanitizeAlertField(req.ID, 512, false, "unknown")
	bID := sanitizeAlertField(req.BudgetID, 256, false, "unknown")
	princ := sanitizeAlertField(req.PrincipalID, 256, false, "unknown")
	decider := sanitizeAlertField(req.DecidedBy, 256, false, "unknown")
	status := sanitizeAlertField(req.Status, 64, false, "decided")
	cur := sanitizeAlertField(topUpAlertUnit(req), 32, false, "units")
	amt := req.ApprovedAmount
	if amt == "" {
		amt = req.RequestedAmount
	}
	amt = sanitizeAlertField(amt, 64, false, "")
	severity := "info"
	if status == budgets.TopUpStatusRejected {
		severity = "warning"
	}
	details := map[string]string{
		"request_id":   reqID,
		"budget_id":    bID,
		"principal_id": princ,
		"status":       status,
		"decided_by":   decider,
	}
	if req.ApprovedAmount != "" {
		details["approved_amount"] = sanitizeAlertField(req.ApprovedAmount, 64, false, "")
	}
	if req.AdjustmentID != "" {
		details["adjustment_id"] = sanitizeAlertField(req.AdjustmentID, 256, false, "")
	}
	if req.AdjustmentEntryID != "" {
		details["adjustment_entry_id"] = sanitizeAlertField(req.AdjustmentEntryID, 128, false, "")
	}
	enqueueValidatedAlert(sink, alerts.Event{
		Type:         alerts.EventBudgetTopUpDecided,
		TenantID:     t,
		Severity:     severity,
		Title:        sanitizeAlertField("Budget top-up "+status, 256, true, "Budget top-up decided"),
		Summary:      sanitizeAlertField(fmt.Sprintf("Top-up request %s %s by %s for budget %s (%s %s)", reqID, status, decider, bID, amt, cur), 1024, true, "Budget top-up decided"),
		BudgetID:     bID,
		Currency:     cur,
		Limit:        amt,
		ResourceKind: budgets.KindTopUpRequest,
		ResourceID:   reqID,
		Reason:       status,
		Details:      details,
	})
}
