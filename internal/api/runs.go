package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

func parseIntDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return def
	}
	return n
}

func pathParam(r *http.Request, name string) string {
	return chi.URLParam(r, name)
}

func writeJSON(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func writeStoreError(w http.ResponseWriter, err error) {
	// Store errors are not echoed to callers.
	if errors.Is(err, registry.ErrNotFound) {
		JSON(w, http.StatusNotFound, models.APIError{Code: "NOT_FOUND", Message: "run not found"})
		return
	}
	JSON(w, http.StatusInternalServerError, models.APIError{Code: "RUN_STORE_UNAVAILABLE", Message: "run store unavailable"})
}

// RunsHandler serves the AIPlex ↔ Tape audit ingestion endpoint,
// the read API on top of the projected events, and
// the operator actions that mutate runtime state via Tape's
// admin gRPC surface.
type RunsHandler struct {
	store registry.Store
	admin TapeAdmin // optional; defaults to NoopTapeAdmin
}

// NewRunsHandler constructs the handler with Noop admin (default).
// Wire a real Tape admin client via WithTapeAdmin in main.go.
func NewRunsHandler(store registry.Store) *RunsHandler {
	return &RunsHandler{store: store}
}

// IngestRequest is the payload Tape's outbox relay POSTs to
// /internal/tape/events. A single POST may carry one event or a batch
// (matches the Tape outbox sink's natural batching unit).
type IngestRequest struct {
	Events []models.ExecutionEvent `json:"events"`
}

// IngestResponse summarises the outcome of an ingest request — how
// many events landed fresh, how many were duplicates (idempotent
// no-ops), how many got quarantined (unknown agent).
type IngestResponse struct {
	Ingested    int `json:"ingested"`
	Duplicates  int `json:"duplicates"`
	Quarantined int `json:"quarantined"`
}

// Ingest handles POST /internal/tape/events. Behaviour:
//
//   - Idempotent on (RunID, Seq) — duplicate events return a typed
//     no-op counted in the response.
//   - Unknown AIPlexInstanceID → quarantined in a separate collection
//     for operator triage; the rest of the batch still lands.
//   - Empty events array is a valid 200 (lets the outbox relay's
//     polling loop hold a connection open without errors).
func (h *RunsHandler) Ingest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var req IngestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}

	resp := IngestResponse{}
	for i := range req.Events {
		ev := &req.Events[i]
		if ev.RunID == "" {
			http.Error(w, "events[].run_id is required", http.StatusBadRequest)
			return
		}
		// Unknown agent: quarantine and move on. Operators triage from
		// the quarantine collection — typically by registering the
		// missing instance, then replaying.
		if !h.agentKnown(ctx, ev.AIPlexInstanceID) {
			_ = h.store.QuarantineExecutionEvent(ctx, &models.QuarantinedExecutionEvent{
				ReceivedAt: time.Now(),
				Reason:     "unknown_aiplex_instance_id",
				Event:      *ev,
			})
			resp.Quarantined++
			continue
		}

		wrote, err := h.store.AppendExecutionEvent(ctx, ev)
		if err != nil {
			http.Error(w, "ingest failed: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if !wrote {
			resp.Duplicates++
			continue
		}
		resp.Ingested++

		// Project — fold the event into the run summary. Best-effort:
		// a projection failure doesn't roll back the event row (the
		// event is the source of truth; the projection can be rebuilt).
		if err := h.projectInto(ctx, ev); err != nil {
			// Log via the request-scoped logger if one exists; never
			// fail the ingest on a projection error.
			_ = err
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// agentKnown checks whether the AIPlexInstanceID names an instance the
// API has on file. Empty IDs (legacy or non-AIPlex callers) are
// admitted — quarantine is only for cases where a non-empty ID doesn't
// resolve.
func (h *RunsHandler) agentKnown(ctx context.Context, instanceID string) bool {
	if instanceID == "" {
		return true
	}
	_, err := h.store.GetInstance(ctx, instanceID)
	if errors.Is(err, registry.ErrNotFound) {
		return false
	}
	// Any other error (transient store failure): admit and let the
	// append-side error path surface the real issue, rather than
	// silently quarantining live traffic during a Firestore blip.
	return true
}

// projectInto folds one event into the (idempotent) ExecutionRun
// projection. Counters are increment-by-kind; status is the most
// recent terminal-or-status-bearing kind we've seen.
func (h *RunsHandler) projectInto(ctx context.Context, ev *models.ExecutionEvent) error {
	run, err := h.store.GetExecutionRun(ctx, ev.RunID)
	if errors.Is(err, registry.ErrNotFound) {
		run = &models.ExecutionRun{
			RunID:            ev.RunID,
			TenantID:         ev.TenantID,
			AgentID:          ev.AgentID,
			Plane:            ev.Plane,
			Actor:            ev.Actor,
			Subject:          ev.Subject,
			AIPlexInstanceID: ev.AIPlexInstanceID,
			Status:           models.ExecutionRunRunnable,
			StartedAt:        ev.Timestamp,
		}
	} else if err != nil {
		return err
	}
	applyEventToRun(run, ev)
	return h.store.UpsertExecutionRun(ctx, run)
}

// applyEventToRun is the projection logic, factored out for testing.
// Pure function over the (run, event) pair; no side effects.
func applyEventToRun(run *models.ExecutionRun, ev *models.ExecutionEvent) {
	switch ev.Kind {
	case models.ExecutionEventRunStarted:
		run.Status = models.ExecutionRunRunning
		if run.StartedAt.IsZero() || ev.Timestamp.Before(run.StartedAt) {
			run.StartedAt = ev.Timestamp
		}
	case models.ExecutionEventRunCompleted:
		run.Status = models.ExecutionRunTerminal
		t := ev.Timestamp
		run.EndedAt = &t
	case models.ExecutionEventRunFailed:
		run.Status = models.ExecutionRunFailed
		t := ev.Timestamp
		run.EndedAt = &t
	case models.ExecutionEventDecisionRecorded:
		run.DecisionsCount++
	case models.ExecutionEventEffectBegin,
		models.ExecutionEventEffectConfirmed,
		models.ExecutionEventEffectFailed,
		models.ExecutionEventEffectDuplicate:
		run.EffectsCount++
	case models.ExecutionEventEffectUnknown:
		run.EffectsCount++
		run.UnknownEffects++
	case models.ExecutionEventObligationCreated:
		run.Obligations++
		run.Status = models.ExecutionRunCompensating
	case models.ExecutionEventGateWaiting:
		run.Status = models.ExecutionRunWaiting
	case models.ExecutionEventPolicyViolation:
		run.PolicyViolations++
	case models.ExecutionEventBudgetCharged:
		// Extract usd_charged from the payload if present. Parsing
		// kept deliberately permissive — payload schema is Tape's
		// contract, but a malformed row shouldn't kill the projection.
		if amount := budgetUSDFromPayload(ev.PayloadJSON); amount > 0 {
			run.BudgetUSDCharged += amount
		}
	case models.ExecutionEventRunCompacted:
		// Tape's compactor reactor emitted the entry. The Console
		// renders compacted runs with a "details archived" badge.
		// Compaction is one-way; we set the flag and remember the
		// timestamp (defaulting to the event ts if the payload doesn't
		// carry compacted_at_ms).
		run.Compacted = true
		ts := compactedAtFromPayload(ev.PayloadJSON, ev.Timestamp)
		run.CompactedAt = &ts
	}
}

func compactedAtFromPayload(payload string, fallback time.Time) time.Time {
	if payload == "" {
		return fallback
	}
	var p struct {
		CompactedAtMs int64 `json:"compacted_at_ms"`
	}
	if err := json.Unmarshal([]byte(payload), &p); err != nil || p.CompactedAtMs <= 0 {
		return fallback
	}
	return time.Unix(0, p.CompactedAtMs*int64(time.Millisecond)).UTC()
}

// ── Read API ───────────────────────────────────
//
// All routes mounted under /api/v1/runs/* require the aiplex:runs:read
// scope at the gateway authz layer (the JWT-scope check in
// policies/aiplex_authz.rego). Operator-action scopes (redrive /
// reconcile / cancel / signal / compensate) are listed with the operator actions below.

// List returns the most recent runs for a tenant / agent.
//
//	GET /api/v1/runs?tenant_id=...&agent_id=...&limit=100
//
// Multi-tenant enforcement (runsTenant): a caller bound to one tenant sees
// only that tenant's runs unless they also hold
// `aiplex:runs:read:cross_tenant`. A `tenant_id=` filter from such a caller
// for *another* tenant returns empty (not 403), so the existence of other
// tenants is not revealed. The query value can only narrow, never widen.
func (h *RunsHandler) List(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	limit := parseIntDefault(q.Get("limit"), 100)
	tenantFilter := q.Get("tenant_id")

	view, ok := runsTenant(w, r)
	if !ok {
		return
	}
	if callerTenant := view.tenant; !view.all {
		if tenantFilter == "" {
			tenantFilter = callerTenant
		} else if tenantFilter != callerTenant {
			// Caller has a tenant claim but asked for someone else's
			// tenant — return empty rather than 403 so we don't leak
			// the existence of other tenants.
			writeJSON(w, http.StatusOK, map[string]any{"runs": []models.ExecutionRun{}})
			return
		}
	}

	runs, err := h.store.ListExecutionRuns(ctx, tenantFilter, q.Get("agent_id"), limit)
	if err != nil {
		runStoreError(w, r, err)
		return
	}
	// The store query is already scoped; re-check each row so a store that
	// treats the filter loosely can never return another tenant's run.
	runs = filterRuns(runs, func(rn models.ExecutionRun) bool { return view.visible(rn.TenantID) })
	// Optional client-side filters that don't need a separate query
	// path: hide finished runs / show only those with unresolved
	// follow-ups. Cheap to compute in-memory because the store already
	// capped the result set.
	if q.Get("has_unknown_effects") == "true" {
		runs = filterRuns(runs, func(rn models.ExecutionRun) bool {
			return rn.UnknownEffects > 0
		})
	}
	if q.Get("has_obligations") == "true" {
		runs = filterRuns(runs, func(rn models.ExecutionRun) bool {
			return rn.Obligations > 0
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

// Get returns one run's projected summary.
//
//	GET /api/v1/runs/{run_id}
func (h *RunsHandler) Get(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	runID := pathParam(r, "run_id")
	run, err := h.store.GetExecutionRun(ctx, runID)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, run)
}

// Events returns the ordered timeline for one run.
//
//	GET /api/v1/runs/{run_id}/events?from_seq=0&limit=1000
func (h *RunsHandler) Events(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	runID := pathParam(r, "run_id")
	q := r.URL.Query()
	fromSeq := int64(parseIntDefault(q.Get("from_seq"), 0))
	limit := parseIntDefault(q.Get("limit"), 1000)
	events, err := h.store.ListExecutionEvents(ctx, runID, fromSeq, limit)
	if err != nil {
		runStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

// Effects returns just the effect-kind events for a run. Useful for the
// Console's "what did this agent attempt to do" panel without
// shuttling decision / gate / budget noise.
//
//	GET /api/v1/runs/{run_id}/effects
func (h *RunsHandler) Effects(w http.ResponseWriter, r *http.Request) {
	h.filteredEvents(w, r, isEffectKind, "effects")
}

// Obligations returns the obligation.* events for a run.
//
//	GET /api/v1/runs/{run_id}/obligations
func (h *RunsHandler) Obligations(w http.ResponseWriter, r *http.Request) {
	h.filteredEvents(w, r, isObligationKind, "obligations")
}

// Budgets returns the budget.* events for a run.
//
//	GET /api/v1/runs/{run_id}/budgets
func (h *RunsHandler) Budgets(w http.ResponseWriter, r *http.Request) {
	h.filteredEvents(w, r, isBudgetKind, "budgets")
}

func (h *RunsHandler) filteredEvents(w http.ResponseWriter, r *http.Request,
	keep func(models.ExecutionEventKind) bool, fieldName string) {
	ctx := r.Context()
	runID := pathParam(r, "run_id")
	all, err := h.store.ListExecutionEvents(ctx, runID, 0, 10000)
	if err != nil {
		runStoreError(w, r, err)
		return
	}
	out := make([]models.ExecutionEvent, 0, len(all))
	for _, ev := range all {
		if keep(ev.Kind) {
			out = append(out, ev)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{fieldName: out})
}

func isEffectKind(k models.ExecutionEventKind) bool {
	switch k {
	case models.ExecutionEventEffectBegin,
		models.ExecutionEventEffectConfirmed,
		models.ExecutionEventEffectFailed,
		models.ExecutionEventEffectUnknown,
		models.ExecutionEventEffectDuplicate:
		return true
	}
	return false
}

func isObligationKind(k models.ExecutionEventKind) bool {
	return k == models.ExecutionEventObligationCreated
}

func isBudgetKind(k models.ExecutionEventKind) bool {
	return k == models.ExecutionEventBudgetCharged
}

func filterRuns(runs []models.ExecutionRun, keep func(models.ExecutionRun) bool) []models.ExecutionRun {
	out := make([]models.ExecutionRun, 0, len(runs))
	for _, r := range runs {
		if keep(r) {
			out = append(out, r)
		}
	}
	return out
}

// ── Operator actions ──────────────────────────
//
// These endpoints govern *runtime mutations* on a Tape-backed run —
// redrive a stuck one, reconcile an UNKNOWN effect, cancel cooperatively,
// signal a waiting gate, kick off compensation. Each one:
//
//   * checks an aiplex:runs:* scope at the gateway (the scope strings are
//     in the authz layer; the handler trusts the middleware and focuses
//     on translating the request into a Tape admin RPC + recording the
//     action in audit);
//   * calls Tape's admin gRPC surface through the TapeAdmin interface.
//     GRPCTapeAdmin is a real adapter that dials TAPE_URL
//     and maps each action to the matching Tape RPC (ResumeRun for
//     redrive/reconcile/compensate, EndRun for cancel, SendSignal for
//     signal). UnavailableTapeAdmin is the default without a
//     tape-server: it refuses the action (503 TAPE_UNAVAILABLE).
//   * appends an OperatorAudit row — a SEPARATE
//     collection from execution_events, so the Tape journal stays
//     clean and projection rebuild from outbox can re-derive the
//     run timeline without losing the operator trail.

// TapeAdmin abstracts the admin RPCs AIPlex calls on a Tape server.
// Real implementations dial the tape-server gRPC port; the in-process
// tests use a fake. Kept as an interface so the handler
// doesn't depend on the Tape proto-generated types directly — the
// only thing AIPlex needs is "did this operation get accepted by
// Tape?", not the full response shape.
type TapeAdmin interface {
	Redrive(ctx context.Context, runID string) error
	Reconcile(ctx context.Context, runID string) error
	Cancel(ctx context.Context, runID, reason string) error
	Signal(ctx context.Context, runID, gateName, resolutionJSON string) error
	Compensate(ctx context.Context, runID string) error
	// CompactRun is the operator-triggered equivalent of the retention
	// reactor's tick: zero the bulky payloads on a settled run on
	// demand. Returns an error if Tape refuses (e.g. run not yet
	// settled — open obligations or UNKNOWN effects).
	CompactRun(ctx context.Context, runID string) (TapeCompactResult, error)
}

// ErrTapeUnavailable is returned by UnavailableTapeAdmin: no Tape admin client
// is configured, so an operator action cannot reach Tape.
var ErrTapeUnavailable = errors.New("operator actions need Tape; TAPE_URL is not set")

// UnavailableTapeAdmin is the default when no Tape admin client is wired. It
// refuses every action with ErrTapeUnavailable, so the API never answers
// success for an action that was not sent to Tape (fail closed).
type UnavailableTapeAdmin struct{}

func (UnavailableTapeAdmin) Redrive(_ context.Context, _ string) error   { return ErrTapeUnavailable }
func (UnavailableTapeAdmin) Reconcile(_ context.Context, _ string) error { return ErrTapeUnavailable }
func (UnavailableTapeAdmin) Cancel(_ context.Context, _, _ string) error { return ErrTapeUnavailable }
func (UnavailableTapeAdmin) Signal(_ context.Context, _, _, _ string) error {
	return ErrTapeUnavailable
}
func (UnavailableTapeAdmin) Compensate(_ context.Context, _ string) error { return ErrTapeUnavailable }
func (UnavailableTapeAdmin) CompactRun(_ context.Context, _ string) (TapeCompactResult, error) {
	return TapeCompactResult{}, ErrTapeUnavailable
}

// NoopTapeAdmin answers success for every action without sending anything to
// Tape. It is a simulation: the server uses it only in explicit development
// mode, and tests inject it to reach a handler's success path.
type NoopTapeAdmin struct{}

func (NoopTapeAdmin) Redrive(_ context.Context, _ string) error      { return nil }
func (NoopTapeAdmin) Reconcile(_ context.Context, _ string) error    { return nil }
func (NoopTapeAdmin) Cancel(_ context.Context, _, _ string) error    { return nil }
func (NoopTapeAdmin) Signal(_ context.Context, _, _, _ string) error { return nil }
func (NoopTapeAdmin) Compensate(_ context.Context, _ string) error   { return nil }
func (NoopTapeAdmin) CompactRun(_ context.Context, _ string) (TapeCompactResult, error) {
	return TapeCompactResult{}, nil
}

// WithTapeAdmin returns a copy of the handler bound to a Tape admin
// client. Optional — uncalled, the handler falls back to UnavailableTapeAdmin, which refuses every action.
func (h *RunsHandler) WithTapeAdmin(admin TapeAdmin) *RunsHandler {
	cp := *h
	cp.admin = admin
	return &cp
}

func (h *RunsHandler) tapeAdmin() TapeAdmin {
	if h.admin != nil {
		return h.admin
	}
	return UnavailableTapeAdmin{}
}

// SignalBody is the JSON body for POST /api/v1/runs/{id}/signal.
type SignalBody struct {
	GateName       string `json:"gate_name"`
	ResolutionJSON string `json:"resolution_json,omitempty"`
}

// CancelBody is the JSON body for POST /api/v1/runs/{id}/cancel.
type CancelBody struct {
	Reason string `json:"reason,omitempty"`
}

// Redrive — POST /api/v1/runs/{id}/redrive. Requires aiplex:runs:redrive.
func (h *RunsHandler) Redrive(w http.ResponseWriter, r *http.Request) {
	h.operatorAction(w, r, "redrive", func(ctx context.Context, runID string) error {
		return h.tapeAdmin().Redrive(ctx, runID)
	}, nil)
}

// Reconcile — POST /api/v1/runs/{id}/reconcile. Requires aiplex:runs:reconcile.
func (h *RunsHandler) Reconcile(w http.ResponseWriter, r *http.Request) {
	h.operatorAction(w, r, "reconcile", func(ctx context.Context, runID string) error {
		return h.tapeAdmin().Reconcile(ctx, runID)
	}, nil)
}

// Cancel — POST /api/v1/runs/{id}/cancel.  Requires aiplex:runs:cancel.
// Body: { "reason": "..." } (optional).
func (h *RunsHandler) Cancel(w http.ResponseWriter, r *http.Request) {
	var body CancelBody
	_ = json.NewDecoder(r.Body).Decode(&body)
	h.operatorAction(w, r, "cancel", func(ctx context.Context, runID string) error {
		return h.tapeAdmin().Cancel(ctx, runID, body.Reason)
	}, map[string]string{"reason": body.Reason})
}

// Signal — POST /api/v1/runs/{id}/signal. Requires aiplex:runs:signal.
// Body: { "gate_name": "...", "resolution_json": "..." }.
func (h *RunsHandler) Signal(w http.ResponseWriter, r *http.Request) {
	var body SignalBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if body.GateName == "" {
		http.Error(w, "gate_name is required", http.StatusBadRequest)
		return
	}
	h.operatorAction(w, r, "signal", func(ctx context.Context, runID string) error {
		return h.tapeAdmin().Signal(ctx, runID, body.GateName, body.ResolutionJSON)
	}, map[string]string{"gate_name": body.GateName, "resolution": body.ResolutionJSON})
}

// Compensate — POST /api/v1/runs/{id}/compensate. Requires aiplex:runs:compensate.
func (h *RunsHandler) Compensate(w http.ResponseWriter, r *http.Request) {
	h.operatorAction(w, r, "compensate", func(ctx context.Context, runID string) error {
		return h.tapeAdmin().Compensate(ctx, runID)
	}, nil)
}

// Compact — POST /api/v1/runs/{id}/compact. Requires aiplex:runs:compact.
// Triggers Tape's CompactRun out of band (the retention reactor handles
// the scheduled path). On success the projection is stamped
// Compacted=true so the Console renders the archived badge immediately.
func (h *RunsHandler) Compact(w http.ResponseWriter, r *http.Request) {
	h.operatorAction(w, r, "compact", func(ctx context.Context, runID string) error {
		if _, err := h.tapeAdmin().CompactRun(ctx, runID); err != nil {
			return err
		}
		now := time.Now()
		if run, err := h.store.GetExecutionRun(ctx, runID); err == nil && run != nil {
			run.Compacted = true
			run.CompactedAt = &now
			_ = h.store.UpsertExecutionRun(ctx, run)
		}
		return nil
	}, nil)
}

// operatorAction is the shared body of every operator-action handler: resolve
// the run id, call the Tape admin action, and append an OperatorAudit
// row (a separate collection from execution_events).
// The Console reads the two timelines side by side: Tape's journal and
// AIPlex's operator trail.
//
// Returns 202 Accepted on success: Tape's admin RPCs are themselves
// async (they enqueue work for a reactor loop), so 200 OK would
// overpromise.
func (h *RunsHandler) operatorAction(w http.ResponseWriter, r *http.Request,
	action string, callTape func(context.Context, string) error,
	auditFields map[string]string) {
	ctx := r.Context()
	runID := pathParam(r, "run_id")
	if _, err := h.store.GetExecutionRun(ctx, runID); err != nil {
		writeStoreError(w, err)
		return
	}
	audit := &models.OperatorAudit{
		RunID:  runID,
		Action: action,
		Actor:  operatorFromRequest(r),
		At:     time.Now().UTC(),
		Status: "accepted",
	}
	if v, ok := auditFields["reason"]; ok {
		audit.Reason = v
	}
	if v, ok := auditFields["gate_name"]; ok {
		audit.GateName = v
	}
	if v, ok := auditFields["resolution"]; ok {
		audit.Resolution = v
	}

	if err := callTape(ctx, runID); err != nil {
		audit.Status = "failed"
		audit.Error = err.Error()
		_ = h.store.AppendOperatorAudit(ctx, audit)
		if errors.Is(err, ErrTapeUnavailable) {
			Error(w, r, http.StatusServiceUnavailable, "TAPE_UNAVAILABLE", "Operator actions need Tape; TAPE_URL is not set")
			return
		}
		http.Error(w, "tape admin call failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	// Best-effort audit: don't fail the action just because we couldn't
	// write the audit row — Tape has already accepted the call.
	_ = h.store.AppendOperatorAudit(ctx, audit)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"accepted": true,
		"action":   action,
		"run_id":   runID,
	})
}

// operatorFromRequest reads the actor from the WIFAuth-populated
// context, falling back to legacy headers and finally "unknown".
func operatorFromRequest(r *http.Request) string {
	if id := GetWIFIdentity(r.Context()); id != nil {
		if id.Email != "" {
			return id.Email
		}
		return id.Subject
	}
	if v := r.Header.Get("X-Aiplex-Actor"); v != "" {
		return v
	}
	if v := r.Header.Get("Authorization"); v != "" {
		return "authenticated"
	}
	return "unknown"
}

func budgetUSDFromPayload(payload string) float64 {
	if payload == "" {
		return 0
	}
	var p struct {
		USDCharged float64 `json:"usd_charged"`
	}
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		return 0
	}
	return p.USDCharged
}

// Health reports whether the run pipeline is live, for the Runs page's
// empty-state checklist.
//
//   - has_runs is scoped like List: the caller's tenant, or every tenant for
//     the all-tenants view.
//   - operator_actions_available is false when no Tape admin client is wired
//     (TAPE_URL unset); every operator action then answers 503 TAPE_UNAVAILABLE.
//   - last_ingest_at and tape_instances_count describe the whole deployment,
//     so they are returned only to the all-tenants view (development mode,
//     the cross-tenant scope, or the opt-out with no tenant). A caller
//     confined to one tenant does not get them.
//
// A value the store cannot read is omitted, never reported as zero or false.
// A zero last_ingest_at means no ingest has been recorded.
//
//	GET /api/v1/runs/_health
func (h *RunsHandler) Health(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	view, ok := runsTenant(w, r)
	if !ok {
		return
	}
	body := map[string]any{"now": time.Now().UTC()}
	// Operator actions are available only when a Tape admin client is wired.
	_, unavailable := h.tapeAdmin().(UnavailableTapeAdmin)
	body["operator_actions_available"] = !unavailable
	if runs, err := h.store.ListExecutionRuns(ctx, view.tenant, "", 1); err == nil {
		runs = filterRuns(runs, func(rn models.ExecutionRun) bool { return view.visible(rn.TenantID) })
		body["has_runs"] = len(runs) > 0
	}
	if view.all {
		if lastIngest, err := h.store.LastIngestAt(ctx); err == nil {
			body["last_ingest_at"] = lastIngest
		}
		if tapeInstances, err := h.store.CountInstancesWithRuntime(ctx, models.RuntimeEngineTape); err == nil {
			body["tape_instances_count"] = tapeInstances
		}
	}
	writeJSON(w, http.StatusOK, body)
}

// ListOperatorAudit returns the operator-action trail for a run —
// parallel timeline. Distinct from /events (Tape's
// journal projection).
//
//	GET /api/v1/runs/{run_id}/operator-audit
func (h *RunsHandler) ListOperatorAudit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	runID := pathParam(r, "run_id")
	rows, err := h.store.ListOperatorAudit(ctx, runID, parseIntDefault(r.URL.Query().Get("limit"), 100))
	if err != nil {
		runStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit": rows})
}

// RebuildProjection re-reads execution_events for a run and re-runs
// applyEventToRun from scratch, replacing the cached ExecutionRun.
// Behind the same auth as ingestion (TAPE_INGEST_TOKEN) — drift fixes
// shouldn't be reachable from the front door.
//
//	POST /internal/projections/rebuild/{run_id}
func (h *RunsHandler) RebuildProjection(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	runID := pathParam(r, "run_id")
	events, err := h.store.ListExecutionEvents(ctx, runID, 0, 100000)
	if err != nil {
		runStoreError(w, r, err)
		return
	}
	if len(events) == 0 {
		writeStoreError(w, registry.ErrNotFound)
		return
	}
	// Recompute from scratch. The upsert replaces the cached projection, so
	// the old one is kept if the write fails.
	first := events[0]
	run := &models.ExecutionRun{
		RunID:            runID,
		TenantID:         first.TenantID,
		AgentID:          first.AgentID,
		Plane:            first.Plane,
		Actor:            first.Actor,
		Subject:          first.Subject,
		AIPlexInstanceID: first.AIPlexInstanceID,
		Status:           models.ExecutionRunRunnable,
		StartedAt:        first.Timestamp,
	}
	for i := range events {
		applyEventToRun(run, &events[i])
	}
	if err := h.store.UpsertExecutionRun(ctx, run); err != nil {
		runStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"rebuilt":     true,
		"events_seen": len(events),
		"run_status":  string(run.Status),
	})
}
