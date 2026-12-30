package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const (
	maxProductivityBodyBytes       = 16 << 10
	maxProductivityCounterPerEvent = 1_000_000
)

type productivityReportRequest struct {
	Plane             string                           `json:"plane,omitempty"`
	Provider          string                           `json:"provider,omitempty"`
	ModelID           string                           `json:"model_id,omitempty"`
	AccessPointID     string                           `json:"access_point_id,omitempty"`
	RequestID         string                           `json:"request_id,omitempty"`
	ParentRequestID   string                           `json:"parent_request_id,omitempty"`
	ClientRequestID   string                           `json:"client_request_id,omitempty"`
	TraceID           string                           `json:"trace_id,omitempty"`
	SessionID         string                           `json:"session_id,omitempty"`
	Harness           string                           `json:"harness,omitempty"`
	HarnessVersion    string                           `json:"harness_version,omitempty"`
	WorkflowLoop      string                           `json:"workflow_loop,omitempty"`
	StartedAt         *time.Time                       `json:"started_at,omitempty"`
	FinishedAt        *time.Time                       `json:"finished_at,omitempty"`
	Productivity      *usageledger.ProductivityMetrics `json:"productivity,omitempty"`
	ToolCallsAccepted *int64                           `json:"tool_calls_accepted,omitempty"`
	ToolCallsModified *int64                           `json:"tool_calls_modified,omitempty"`
	ToolCallsRejected *int64                           `json:"tool_calls_rejected,omitempty"`
	PRCorrelationID   string                           `json:"pr_correlation_id,omitempty"`
	PRState           string                           `json:"pr_state,omitempty"`
}

// PostProductivity ingests a metadata-only developer productivity telemetry
// event strictly attributed to the caller's verified TenantID and PrincipalID.
// POST /api/v1/usage/productivity
func (h *UsageHandler) PostProductivity(w http.ResponseWriter, r *http.Request) {
	if (h.Recorder == nil && h.Ledger == nil) || h.Tenant == nil {
		Error(w, r, http.StatusServiceUnavailable, "USAGE_LEDGER_UNAVAILABLE", "usage ledger is not configured")
		return
	}
	tenant, identity, ok := h.authorizeProductivityCaller(w, r)
	if !ok {
		return
	}
	req, err := decodeProductivityRequest(w, r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_PRODUCTIVITY", err.Error())
		return
	}
	rec, err := h.buildProductivityRecord(r, tenant, identity, req)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_PRODUCTIVITY", err.Error())
		return
	}
	if h.Recorder != nil {
		h.Recorder.Submit(r.Context(), func(context.Context) (usageledger.Record, error) {
			return rec, nil
		})
	} else if err := h.Ledger.Append(r.Context(), rec); err != nil {
		h.WriteLoss.RecordFailure(tenant)
		LogAndCountUsageWriteFailure(rec, err)
		Error(w, r, http.StatusInternalServerError, "USAGE_LEDGER_ERROR", "productivity record could not be stored")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	response := rec // Recorder.Submit may still be reading rec.
	if enforcingView(w, r) {
		response.Hooks = enforcingHooks(response.Hooks)
	}
	JSON(w, http.StatusCreated, response)
}

func (h *UsageHandler) authorizeProductivityCaller(w http.ResponseWriter, r *http.Request) (string, *models.WIFIdentity, bool) {
	tenant, err := h.Tenant(r)
	if err != nil || tenant == "" {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", "verified tenant binding required")
		return "", nil, false
	}
	access := GetWIFAccess(r.Context())
	if access == nil {
		if h.Development {
			return tenant, GetWIFIdentity(r.Context()), true
		}
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return "", nil, false
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID == "" {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return "", nil, false
	}
	if identity.ActorID == "" && access.Identity.ActorID == "" && HasRole(access, models.RoleFinOpsViewer) && !HasRole(access, models.RoleAdmin, models.RoleDeployer) {
		Error(w, r, http.StatusForbidden, "FINOPS_FORBIDDEN", "finops_viewer cannot post productivity telemetry")
		return "", nil, false
	}
	return tenant, identity, true
}

func decodeProductivityRequest(w http.ResponseWriter, r *http.Request) (productivityReportRequest, error) {
	var req productivityReportRequest
	limited := http.MaxBytesReader(w, r.Body, maxProductivityBodyBytes)
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, errors.New("body must be a strict metadata-only JSON object")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return req, errors.New("request body must contain a single JSON object")
	}
	return req, nil
}

func extractProductivityMetrics(req productivityReportRequest) (*usageledger.ProductivityMetrics, error) {
	hasFlat := req.ToolCallsAccepted != nil || req.ToolCallsModified != nil || req.ToolCallsRejected != nil || req.PRCorrelationID != "" || req.PRState != ""
	if req.Productivity != nil && hasFlat {
		return nil, errors.New("specify either productivity object or flat productivity fields, not both")
	}
	var pm *usageledger.ProductivityMetrics
	if req.Productivity != nil {
		cp := *req.Productivity
		pm = &cp
	} else if hasFlat {
		pm = &usageledger.ProductivityMetrics{
			ToolCallsAccepted: req.ToolCallsAccepted,
			ToolCallsModified: req.ToolCallsModified,
			ToolCallsRejected: req.ToolCallsRejected,
			PRCorrelationID:   req.PRCorrelationID,
			PRState:           req.PRState,
		}
	}
	if pm == nil {
		return nil, errors.New("at least one productivity metric or PR correlation field is required")
	}
	if pm.ToolCallsAccepted == nil && pm.ToolCallsModified == nil && pm.ToolCallsRejected == nil && pm.PRCorrelationID == "" && pm.PRState == "" {
		return nil, errors.New("at least one productivity metric or PR correlation field is required")
	}
	for _, counter := range []*int64{pm.ToolCallsAccepted, pm.ToolCallsModified, pm.ToolCallsRejected} {
		if counter != nil && (*counter < 0 || *counter > maxProductivityCounterPerEvent) {
			return nil, errors.New("productivity counters must be between 0 and 1000000")
		}
	}
	return pm, nil
}

func (h *UsageHandler) buildProductivityRecord(r *http.Request, tenant string, identity *models.WIFIdentity, req productivityReportRequest) (usageledger.Record, error) {
	pm, err := extractProductivityMetrics(req)
	if err != nil {
		return usageledger.Record{}, err
	}
	plane := req.Plane
	if plane == "" {
		plane = usageledger.PlaneLLM
	}
	if !usageledger.ValidPlane(plane) {
		return usageledger.Record{}, errors.New("plane must be llmplex, mcplex, a2aplex, skillsplex or memplex")
	}
	if err := validateProductivityIDs(req); err != nil {
		return usageledger.Record{}, err
	}
	started, finished, err := resolveProductivityTimes(h.now(), req.StartedAt, req.FinishedAt)
	if err != nil {
		return usageledger.Record{}, err
	}
	rec := usageledger.Record{
		ID:              usageledger.NewID(),
		TenantID:        tenant,
		StartedAt:       started,
		FinishedAt:      finished,
		LatencyMS:       finished.Sub(started).Milliseconds(),
		LatencyKnown:    req.StartedAt != nil && req.FinishedAt != nil,
		Plane:           plane,
		Provider:        req.Provider,
		ModelID:         req.ModelID,
		AccessPointID:   req.AccessPointID,
		RequestID:       req.RequestID,
		ParentRequestID: req.ParentRequestID,
		ClientRequestID: req.ClientRequestID,
		TraceID:         req.TraceID,
		SessionID:       req.SessionID,
		Harness:         req.Harness,
		HarnessVersion:  req.HarnessVersion,
		Status:          usageledger.StatusOK,
		Source:          usageledger.SourceReported,
		Requests:        0,
		Cost:            usageledger.UnknownCost(),
		Productivity:    pm,
	}
	if rec.TraceID == "" {
		rec.TraceID = telemetry.TraceID(r.Context())
	}
	rec.SpanID = telemetry.SpanID(r.Context())
	applyProductivityIdentity(&rec, identity, h.Development)
	rec.BillingTier = deriveBillingTier(nil, rec.Provider, rec.ModelID)
	if req.WorkflowLoop != "" {
		rec.WorkflowLoop = req.WorkflowLoop
	} else {
		rec.WorkflowLoop = deriveWorkflowLoop(nil, rec)
	}
	if err := rec.Validate(); err != nil {
		return usageledger.Record{}, errors.New(strings.TrimPrefix(err.Error(), usageledger.ErrInvalid.Error()+": "))
	}
	return rec, nil
}

func validateProductivityIDs(req productivityReportRequest) error {
	if req.RequestID != "" && !requestIDPattern.MatchString(req.RequestID) {
		return errors.New("request_id must be 1 to 128 characters of A-Z a-z 0-9 . _ : -")
	}
	if req.ParentRequestID != "" && !requestIDPattern.MatchString(req.ParentRequestID) {
		return errors.New("parent_request_id must be 1 to 128 characters of A-Z a-z 0-9 . _ : -")
	}
	if req.ClientRequestID != "" && clientRequestID(req.ClientRequestID) == "" {
		return errors.New("client_request_id must be 1 to 128 characters of A-Z a-z 0-9 . _ : -")
	}
	if req.TraceID != "" && (!traceIDPattern.MatchString(req.TraceID) || req.TraceID == strings.Repeat("0", 32)) {
		return errors.New("trace_id must be 32 lower-case hexadecimal characters, not all zero")
	}
	return nil
}

func resolveProductivityTimes(now time.Time, started, finished *time.Time) (time.Time, time.Time, error) {
	s, f := now.UTC(), now.UTC()
	if started != nil {
		s = started.UTC()
		f = s
	}
	if finished != nil {
		f = finished.UTC()
		if started == nil {
			s = f
		}
	}
	if f.Before(s) {
		return time.Time{}, time.Time{}, errors.New("finished_at must not be before started_at")
	}
	return s, f, nil
}

func applyProductivityIdentity(rec *usageledger.Record, identity *models.WIFIdentity, dev bool) {
	if identity != nil {
		rec.PrincipalID = identity.PrincipalID
		rec.PrincipalDisplay = principalDisplay(identity)
		rec.ActorID = identity.ActorID
		rec.ActorDisplay = boundedDisplay(identity.ActorSubject)
		rec.ClientID = identity.AuthorizedParty
		if identity.ActorID != "" || !identity.IsWorkforce {
			rec.ActorOrigin = usageledger.ActorOriginAgent
		} else {
			rec.ActorOrigin = usageledger.ActorOriginHuman
		}
		return
	}
	if dev {
		rec.PrincipalID = "development"
	}
	rec.ActorOrigin = usageledger.ActorOriginUnknown
}
