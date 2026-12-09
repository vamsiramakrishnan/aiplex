package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

// fakeTapeAdmin records every method call so tests can assert that
// the right admin RPC fired. Each method can also be set to error
// (so the handler's BadGateway path is exercised).
type fakeTapeAdmin struct {
	redriveCalls    []string
	reconcileCalls  []string
	cancelCalls     []struct{ ID, Reason string }
	signalCalls     []struct{ ID, Gate, Json string }
	compensateCalls []string
	compactCalls    []string

	errOn map[string]error // method name → error
}

func (f *fakeTapeAdmin) Redrive(_ context.Context, id string) error {
	f.redriveCalls = append(f.redriveCalls, id)
	return f.errOn["Redrive"]
}
func (f *fakeTapeAdmin) Reconcile(_ context.Context, id string) error {
	f.reconcileCalls = append(f.reconcileCalls, id)
	return f.errOn["Reconcile"]
}
func (f *fakeTapeAdmin) Cancel(_ context.Context, id, reason string) error {
	f.cancelCalls = append(f.cancelCalls, struct{ ID, Reason string }{id, reason})
	return f.errOn["Cancel"]
}
func (f *fakeTapeAdmin) Signal(_ context.Context, id, gate, j string) error {
	f.signalCalls = append(f.signalCalls, struct{ ID, Gate, Json string }{id, gate, j})
	return f.errOn["Signal"]
}
func (f *fakeTapeAdmin) Compensate(_ context.Context, id string) error {
	f.compensateCalls = append(f.compensateCalls, id)
	return f.errOn["Compensate"]
}
func (f *fakeTapeAdmin) CompactRun(_ context.Context, id string) (api.TapeCompactResult, error) {
	f.compactCalls = append(f.compactCalls, id)
	return api.TapeCompactResult{}, f.errOn["CompactRun"]
}

func opSetup(t *testing.T, admin api.TapeAdmin) (chi.Router, *registry.MemoryStore) {
	t.Helper()
	store := registry.NewMemoryStore()
	ctx := context.Background()
	_ = store.UpsertExecutionRun(ctx, &models.ExecutionRun{
		RunID:     "run-x",
		TenantID:  "acme",
		AgentID:   "treasury",
		Status:    models.ExecutionRunRunning,
		StartedAt: time.Now(),
	})
	h := api.NewRunsHandler(store).WithTapeAdmin(admin)
	r := chi.NewRouter()
	r.Route("/api/v1/runs", func(r chi.Router) {
		r.Post("/{run_id}/redrive", h.Redrive)
		r.Post("/{run_id}/reconcile", h.Reconcile)
		r.Post("/{run_id}/cancel", h.Cancel)
		r.Post("/{run_id}/signal", h.Signal)
		r.Post("/{run_id}/compensate", h.Compensate)
		r.Post("/{run_id}/compact", h.Compact)
	})
	return r, store
}

func opPost(t *testing.T, r chi.Router, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rd *bytes.Reader
	if body == nil {
		rd = bytes.NewReader([]byte("{}"))
	} else {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(http.MethodPost, path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Aiplex-Actor", "test@example.com")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestOperator_Redrive_CallsTapeAndAudits(t *testing.T) {
	admin := &fakeTapeAdmin{}
	r, store := opSetup(t, admin)

	rec := opPost(t, r, "/api/v1/runs/run-x/redrive", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", rec.Code)
	}
	if len(admin.redriveCalls) != 1 || admin.redriveCalls[0] != "run-x" {
		t.Errorf("Tape admin not called: %+v", admin.redriveCalls)
	}
	// Operator action lands in operator_audit, NOT in
	// execution_events. The Tape journal stays clean of synthetic rows.
	events, _ := store.ListExecutionEvents(context.Background(), "run-x", 0, 100)
	if len(events) != 0 {
		t.Errorf("operator action leaked into execution_events: %+v", events)
	}
	audit, _ := store.ListOperatorAudit(context.Background(), "run-x", 100)
	if len(audit) != 1 || audit[0].Action != "redrive" {
		t.Errorf("expected 1 operator_audit row with action=redrive, got %+v", audit)
	}
	if audit[0].Status != "accepted" {
		t.Errorf("expected status=accepted, got %s", audit[0].Status)
	}
}

func TestOperator_Reconcile_CallsTapeAdmin(t *testing.T) {
	admin := &fakeTapeAdmin{}
	r, _ := opSetup(t, admin)
	rec := opPost(t, r, "/api/v1/runs/run-x/reconcile", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(admin.reconcileCalls) != 1 {
		t.Errorf("Reconcile not called: %+v", admin.reconcileCalls)
	}
}

func TestOperator_Cancel_PassesReasonThrough(t *testing.T) {
	admin := &fakeTapeAdmin{}
	r, _ := opSetup(t, admin)
	rec := opPost(t, r, "/api/v1/runs/run-x/cancel", api.CancelBody{Reason: "user requested"})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", rec.Code)
	}
	if len(admin.cancelCalls) != 1 || admin.cancelCalls[0].Reason != "user requested" {
		t.Errorf("Cancel call did not propagate reason: %+v", admin.cancelCalls)
	}
}

func TestOperator_Signal_RequiresGateName(t *testing.T) {
	admin := &fakeTapeAdmin{}
	r, _ := opSetup(t, admin)
	// Missing gate_name → 400, Tape admin not called.
	rec := opPost(t, r, "/api/v1/runs/run-x/signal", api.SignalBody{})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing gate_name, got %d", rec.Code)
	}
	var apiErr models.APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &apiErr); err != nil || apiErr.Code != "BAD_REQUEST" || apiErr.Message != "gate_name is required" {
		t.Errorf("expected AIPlex BAD_REQUEST shape, got %q (%v)", rec.Body.String(), err)
	}
	if len(admin.signalCalls) != 0 {
		t.Errorf("Tape admin called despite validation failure")
	}
	// With gate_name → 202 + propagated to Tape.
	rec = opPost(t, r, "/api/v1/runs/run-x/signal",
		api.SignalBody{GateName: "manager_approval", ResolutionJSON: `{"approved":true}`})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(admin.signalCalls) != 1 ||
		admin.signalCalls[0].Gate != "manager_approval" ||
		admin.signalCalls[0].Json != `{"approved":true}` {
		t.Errorf("Signal call did not propagate body: %+v", admin.signalCalls)
	}
}

func TestOperator_Compensate_CallsTapeAdmin(t *testing.T) {
	admin := &fakeTapeAdmin{}
	r, _ := opSetup(t, admin)
	rec := opPost(t, r, "/api/v1/runs/run-x/compensate", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", rec.Code)
	}
	if len(admin.compensateCalls) != 1 {
		t.Errorf("Compensate not called: %+v", admin.compensateCalls)
	}
}

func TestOperator_Compact_CallsTapeAndStampsProjection(t *testing.T) {
	admin := &fakeTapeAdmin{}
	r, store := opSetup(t, admin)
	rec := opPost(t, r, "/api/v1/runs/run-x/compact", nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d: %s", rec.Code, rec.Body.String())
	}
	if len(admin.compactCalls) != 1 || admin.compactCalls[0] != "run-x" {
		t.Errorf("CompactRun not called: %+v", admin.compactCalls)
	}
	got, err := store.GetExecutionRun(context.Background(), "run-x")
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	if !got.Compacted {
		t.Errorf("expected projection to be stamped Compacted=true")
	}
	if got.CompactedAt == nil {
		t.Errorf("expected projection to carry CompactedAt timestamp")
	}
	// The manual compact lands in operator_audit, not events.
	events, _ := store.ListExecutionEvents(context.Background(), "run-x", 0, 100)
	if len(events) != 0 {
		t.Errorf("compact leaked into execution_events: %+v", events)
	}
	audit, _ := store.ListOperatorAudit(context.Background(), "run-x", 100)
	if len(audit) != 1 || audit[0].Action != "compact" {
		t.Errorf("expected 1 operator_audit row with action=compact, got %+v", audit)
	}
}

func TestOperator_TapeFailure_Returns502(t *testing.T) {
	admin := &fakeTapeAdmin{errOn: map[string]error{
		"Redrive": errors.New("tape: unavailable"),
	}}
	r, _ := opSetup(t, admin)
	rec := opPost(t, r, "/api/v1/runs/run-x/redrive", nil)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("expected 502, got %d", rec.Code)
	}
	var apiErr models.APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &apiErr); err != nil || apiErr.Code != "TAPE_ERROR" || !strings.Contains(apiErr.Message, "tape admin call failed: tape: unavailable") {
		t.Errorf("expected AIPlex TAPE_ERROR shape, got %q (%v)", rec.Body.String(), err)
	}
}

func TestOperator_UnknownRun_Returns404(t *testing.T) {
	admin := &fakeTapeAdmin{}
	r, _ := opSetup(t, admin)
	rec := opPost(t, r, "/api/v1/runs/ghost/redrive", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", rec.Code)
	}
	if len(admin.redriveCalls) != 0 {
		t.Error("Tape admin called for nonexistent run")
	}
}

func TestOperator_AuditCarriesActor(t *testing.T) {
	// Unverified caller with X-Aiplex-Actor must NOT trust the spoofed header.
	admin := &fakeTapeAdmin{}
	r, store := opSetup(t, admin)
	opPost(t, r, "/api/v1/runs/run-x/redrive", nil)
	audit, _ := store.ListOperatorAudit(context.Background(), "run-x", 100)
	if len(audit) != 1 || audit[0].Action != "redrive" {
		t.Fatalf("expected 1 operator audit row with action=redrive, got %+v", audit)
	}
	if audit[0].Actor != "unknown" {
		t.Errorf("expected spoofed X-Aiplex-Actor to be ignored (unknown), got %s", audit[0].Actor)
	}

	// Verified WIF identity populates actor from the verified email, ignoring header.
	h := api.NewRunsHandler(store).WithTapeAdmin(admin)
	vr := chi.NewRouter()
	vr.Use(api.RunsTestCaller(&models.ResolvedAccess{
		Identity: models.WIFIdentity{Email: "verified@example.com"},
		Scopes:   []string{"aiplex:runs:redrive"},
	}, false))
	vr.Post("/api/v1/runs/{run_id}/redrive", h.Redrive)
	opPost(t, vr, "/api/v1/runs/run-x/redrive", nil)
	audit, _ = store.ListOperatorAudit(context.Background(), "run-x", 100)
	if len(audit) != 2 {
		t.Fatalf("expected 2 operator audit rows, got %d", len(audit))
	}
	var verifiedFound bool
	for _, row := range audit {
		if row.Actor == "verified@example.com" {
			verifiedFound = true
		}
		if row.Actor == "test@example.com" {
			t.Errorf("unverified X-Aiplex-Actor header leaked into audit actor")
		}
	}
	if !verifiedFound {
		t.Errorf("expected actor=verified@example.com in audit rows, got %+v", audit)
	}
}

// With no Tape admin client wired (TAPE_URL unset) every operator action is
// refused with 503 TAPE_UNAVAILABLE, never answered as accepted. The refusal
// is recorded as a failed audit row, and _health says actions are unavailable.
func TestOperator_NoTapeAdmin_Refuses503(t *testing.T) {
	store := registry.NewMemoryStore()
	ctx := context.Background()
	_ = store.UpsertExecutionRun(ctx, &models.ExecutionRun{RunID: "run-x", TenantID: "acme", Status: models.ExecutionRunRunning, StartedAt: time.Now()})
	h := api.NewRunsHandler(store) // no WithTapeAdmin
	r := chi.NewRouter()
	r.Use(api.RunsTestCaller(&models.ResolvedAccess{Scopes: []string{"aiplex:runs:read:cross_tenant"}}, false))
	r.Route("/api/v1/runs", func(r chi.Router) {
		r.Post("/{run_id}/redrive", h.Redrive)
		r.Post("/{run_id}/reconcile", h.Reconcile)
		r.Post("/{run_id}/cancel", h.Cancel)
		r.Post("/{run_id}/signal", h.Signal)
		r.Post("/{run_id}/compensate", h.Compensate)
		r.Post("/{run_id}/compact", h.Compact)
		r.Get("/_health", h.Health)
	})
	for _, c := range []struct {
		action string
		body   any
	}{{"redrive", nil}, {"reconcile", nil}, {"cancel", nil}, {"signal", map[string]string{"gate_name": "g"}}, {"compensate", nil}, {"compact", nil}} {
		rec := opPost(t, r, "/api/v1/runs/run-x/"+c.action, c.body)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "TAPE_UNAVAILABLE") {
			t.Errorf("%s: want 503 TAPE_UNAVAILABLE, got %d %s", c.action, rec.Code, rec.Body)
		}
	}
	audit, _ := store.ListOperatorAudit(ctx, "run-x", 100)
	if len(audit) != 6 {
		t.Fatalf("want 6 audit rows, got %d", len(audit))
	}
	for _, a := range audit {
		if a.Status != "failed" || !strings.Contains(a.Error, "TAPE_URL") {
			t.Errorf("refused action audited as %+v", a)
		}
	}
	if run, _ := store.GetExecutionRun(ctx, "run-x"); run.Compacted {
		t.Error("a refused compact marked the run compacted")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/_health", nil)
	r.ServeHTTP(rec, req)
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["operator_actions_available"] != false {
		t.Errorf("health without Tape admin: %s", rec.Body)
	}
}

func TestRunsHealth_OperatorActionsAvailableWithTapeAdmin(t *testing.T) {
	store := registry.NewMemoryStore()
	h := api.NewRunsHandler(store).WithTapeAdmin(&fakeTapeAdmin{})
	r := chi.NewRouter()
	r.Use(api.RunsTestCaller(&models.ResolvedAccess{Scopes: []string{"aiplex:runs:read:cross_tenant"}}, false))
	r.Get("/_health", h.Health)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/_health", nil))
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["operator_actions_available"] != true {
		t.Errorf("health with a Tape admin: %s", rec.Body)
	}
}
