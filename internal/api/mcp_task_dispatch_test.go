package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func taskDispatchFixture(t *testing.T) (*apFixture, *atomic.Int32, *http.Request, *accessPointCall, AccessPoint, []quotaplex.BudgetDraw) {
	t.Helper()
	f, calls := codeFixture(t)
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	f.h.authorizationClock = func() time.Time { return now }
	f.as(quotaHostTestIdentity(t, now, nil), apAllScopes...)
	f.h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) { return f.access, nil }
	config := quotaHostTestConfig(now)
	config.Bindings = []QuotaBinding{{
		ID: "search", TenantID: f.tenant, Plane: "mcplex", ResourceID: "catalog", OperationID: "tools/call:search",
		Profile: "request-count", Provider: "mcp", Meters: map[string]string{"requests": "requests"},
	}}
	var err error
	f.h.Quota, err = NewQuotaHost(t.Context(), config, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	scope, revision := discoverCode(t, f)
	route := chi.NewRouteContext()
	route.URLParams.Add("apid", "code")
	ctx := context.WithValue(t.Context(), chi.RouteCtxKey, route)
	ctx = context.WithValue(ctx, keyWIFIdentity, f.identity)
	ctx = context.WithValue(ctx, keyWIFAccess, f.access)
	ctx = context.WithValue(ctx, keyRequestID, "parent")
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, codeEndpoint, nil)
	r.Header.Set("Idempotency-Key", "parent-key")
	r.Header.Set("X-Aiplex-Operation-Id", "parent-op")
	r.Header.Set("X-Aiplex-Funding-Account", "finance")
	_, ap, call, ok := f.h.accessPointGate(httptest.NewRecorder(), r, func(_ http.ResponseWriter, _ *http.Request, code int, reason, message string) {
		t.Fatalf("gate: %d %s %s", code, reason, message)
	})
	if !ok {
		t.Fatal("access point unavailable")
	}
	call.codeMode = &mcpCodeMode{scope: scope, revisions: map[string]string{"catalog": revision}}
	task := quotaplex.TaskBudget{ID: "server-task", Unit: quotaplex.DrawRequests, Limit: 3, VerifyReserve: 1, Period: quotaplex.Period{Kind: "fixed", Start: now.Add(-time.Minute), End: now.Add(time.Minute)}}
	draws, err := task.WorkDraws()
	if err != nil {
		t.Fatal(err)
	}
	return f, calls, r, call, ap, draws
}

func TestMCPTaskDispatchUsesOneAdmissionPerRead(t *testing.T) {
	f, calls, r, call, ap, draws := taskDispatchFixture(t)
	records := attachLedger(t, f.h)
	engine := f.h.Quota.Engines()[f.tenant]
	attempts := map[string]string{}
	invoke := f.h.taskInvoke(r, f.tenant, call, ap, draws, func(ctx context.Context, requestID, attemptID string) error {
		if requestID == "" || requestID == "parent" || attemptID == "" || attempts[requestID] != "" || GetRequestID(ctx) != requestID {
			t.Fatalf("missing or duplicate child correlation: %s %s", requestID, attemptID)
		}
		if _, err := engine.GetAttempt(ctx, f.tenant, attemptID); !errors.Is(err, quotaplex.ErrNotFound) {
			t.Fatalf("callback was not before admission: %v", err)
		}
		attempts[requestID] = attemptID
		return nil
	})
	for range 2 {
		value, err := invoke(r.Context(), "catalog__search", map[string]any{})
		if err != nil || !strings.Contains(string(value.(json.RawMessage)), "found") {
			t.Fatalf("task read: %s %v", value, err)
		}
	}
	if _, err := invoke(r.Context(), "catalog__search", map[string]any{}); !errors.Is(err, errTaskBudgetExhausted) {
		t.Fatalf("work spent verification capacity: %v", err)
	}
	if len(attempts) != 3 || calls.Load() != 2 || call.codeMode.revisions["catalog"] == "" || r.Header.Get("Idempotency-Key") != "parent-key" {
		t.Fatalf("child correlation or dispatch count: %v %d", attempts, calls.Load())
	}
	settled := 0
	for requestID, attemptID := range attempts {
		info, err := engine.GetAttempt(t.Context(), f.tenant, attemptID)
		if err != nil || info.Demand.Context.RequestID != requestID || len(info.Demand.Budgets) != 2 {
			t.Fatalf("missing child draw or evidence: %s %v", requestID, err)
		}
		if info.Decision.State == "settled" {
			settled++
			if len(info.Plan.Budgets) != 4 || info.Plan.PayerID != "team" {
				t.Fatal("task replaced ordinary budgets or changed payer", info.Plan)
			}
		}
	}
	if settled != 2 {
		t.Fatalf("settled %d attempts", settled)
	}
	ledger := records()
	if len(ledger) != 3 {
		t.Fatalf("got %d ledger records", len(ledger))
	}
	for _, row := range ledger {
		if row.ParentRequestID != "parent" || attempts[row.RequestID] == "" {
			t.Fatalf("wrong usage lineage for %s", row.RequestID)
		}
	}
}

func TestMCPTaskDispatchStopsBeforeUntrackedRead(t *testing.T) {
	f, calls, r, call, ap, draws := taskDispatchFixture(t)
	recorded := 0
	invoke := f.h.taskInvoke(r, f.tenant, call, ap, draws, func(context.Context, string, string) error {
		recorded++
		return errors.New("private storage detail")
	})
	for _, name := range []string{memoryMCPNamespace + "__search", "catalog__delete", "missing__search", "catalog__search"} {
		if _, err := invoke(r.Context(), name, map[string]any{}); !errors.Is(err, errTaskRead) {
			t.Fatalf("task accepted read or leaked error: %v", err)
		}
	}
	if recorded != 1 || calls.Load() != 0 || len(quotaHostTestAttempts(t, f.h.Quota.store)) != 0 {
		t.Fatalf("failed correlation reached admission: recorded=%d sends=%d", recorded, calls.Load())
	}
	f.h.Quota = nil
	if _, err := invoke(r.Context(), "catalog__search", map[string]any{}); err == nil || calls.Load() != 0 {
		t.Fatal("missing quota did not prevent read")
	}
}

func TestMCPTaskDispatchDoesNotRetryLostReply(t *testing.T) {
	f, sends, r, call, ap, draws := taskDispatchFixture(t)
	// Drop a reply only after the mock server has processed the request.
	next := f.h.Runtime.Streaming
	if next == nil {
		next = f.h.Runtime.HTTP
	}
	f.h.Runtime.Streaming = &http.Client{Transport: accountRoundTripper(func(req *http.Request) (*http.Response, error) {
		res, err := next.Do(req)
		if err != nil {
			return nil, err
		}
		_ = res.Body.Close()
		return nil, errors.New("private transport failure")
	})}
	var attempt string
	invoke := f.h.taskInvoke(r, f.tenant, call, ap, draws, func(_ context.Context, _ string, id string) error { attempt = id; return nil })
	if _, err := invoke(r.Context(), "catalog__search", map[string]any{}); !errors.Is(err, errTaskRead) || sends.Load() != 1 || attempt == "" {
		t.Fatalf("lost read reply: sends=%d attempt=%q err=%v", sends.Load(), attempt, err)
	}
	engine := f.h.Quota.Engines()[f.tenant]
	info, err := engine.GetAttempt(t.Context(), f.tenant, attempt)
	if err != nil || info.Decision.State != "unknown" {
		t.Fatalf("lost reply did not preserve uncertainty: %s %v", info.Decision.State, err)
	}
	for _, draw := range draws {
		b, err := engine.DrawBalance(t.Context(), f.tenant, draw, f.h.Quota.now())
		if err != nil || b.Held != 1 || b.Consumed != 0 || b.Available != draw.Limit-1 {
			t.Fatalf("uncertain dispatch lost its hold: %+v %v", b, err)
		}
	}
}

func TestMCPTaskDispatchRequiresCompleteResult(t *testing.T) {
	id := json.RawMessage(`"child"`)
	const prefix = `{"jsonrpc":"2.0","id":"child","result":`
	for _, raw := range []string{
		`{}`, `{"content":null}`, `{"content":[null]}`, `{"content":[],"isError":true}`,
		`{"content":[],"resultType":"input_required"}`, `{"content":[],"inputRequests":{}}`,
		`{"content":[],"_meta":{"io.aiplex/truncated":true}}`, `{"content":[],"content":[]}`,
		`{"content":[],"isError":true,"IsError":false}`,
	} {
		if _, err := taskReadResult([]byte(prefix+raw+"}"), "application/json", id); !errors.Is(err, errTaskRead) {
			t.Fatalf("accepted incomplete tool response %s", raw)
		}
	}
	const exact = `{"content":[],"structuredContent":{"id":9007199254740993}}`
	data := []byte("data: " + prefix + exact + "}\n\n")
	got, err := taskReadResult(data, "text/event-stream", id)
	if err != nil || string(got) != exact {
		t.Fatalf("tool SSE result %s %v", got, err)
	}
	if _, err := taskReadResult(data, "text/event-stream", json.RawMessage(`"other"`)); err == nil {
		t.Fatal("accepted reply to another child")
	}
}
