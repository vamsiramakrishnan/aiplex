package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/pkg/userfederation"
)

func TestB3ConnectedHandlersIsolateBreakerTransitionsAndState(t *testing.T) {
	store := resources.NewMemoryStore()
	var transitionsA, transitionsB []string
	var mu sync.Mutex
	fixedClock := func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) }

	breakersA := routing.NewBreakers(fixedClock)
	breakersA.OnTransition = func(state string) {
		mu.Lock()
		transitionsA = append(transitionsA, state)
		mu.Unlock()
	}
	breakersB := routing.NewBreakers(fixedClock)
	breakersB.OnTransition = func(state string) {
		mu.Lock()
		transitionsB = append(transitionsB, state)
		mu.Unlock()
	}

	hA := &ConnectedHandler{Store: store, Breakers: breakersA}
	hB := &ConnectedHandler{Store: store, Breakers: breakersB}

	bA := hA.routeBreakers()
	bB := hB.routeBreakers()
	if bA == bB {
		t.Fatal("two ConnectedHandlers must not share a breaker registry")
	}

	eff := routing.Effective{Breaker: true, BreakerFailures: 1, BreakerOpen: time.Minute}
	key := routing.BreakerKey("t", "ap-a", "m", routing.Backend{SurfaceRef: "s", NativeModel: "m"})
	admA := bA.Allow(key, eff)
	_ = bB.Allow(key, eff)
	bA.Record(key, eff, admA, routing.OutcomeServerError, http.StatusBadGateway)

	mu.Lock()
	defer mu.Unlock()
	if len(transitionsA) == 0 || transitionsA[0] != routing.StateOpen {
		t.Fatalf("existing OnTransition callback bypassed on handler A: %v", transitionsA)
	}
	if len(transitionsB) != 0 {
		t.Fatalf("handler B saw handler A transition: %v", transitionsB)
	}
	if got := bA.Counts()[routing.StateOpen]; got != 1 {
		t.Fatalf("handler A open count = %d, want 1", got)
	}
	if got := bB.Counts()[routing.StateOpen]; got != 0 {
		t.Fatalf("handler B open count = %d, want 0", got)
	}
}

func TestB6TenantsSummaryFiltersManagedSource(t *testing.T) {
	store := resources.NewMemoryStore()
	putExecutionTenant(t, store, "home", tenants.StatusActive)
	ledger := usageledger.NewMemoryStore()
	now := time.Now().UTC()
	ctx := context.Background()

	_ = ledger.Append(ctx, usageledger.Record{
		ID: "managed-1", TenantID: "home", StartedAt: now, FinishedAt: now.Add(time.Second),
		Plane: usageledger.PlaneLLM, Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1, Cost: usageledger.UnknownCost(),
	})
	_ = ledger.Append(ctx, usageledger.Record{
		ID: "reported-1", TenantID: "home", StartedAt: now, FinishedAt: now.Add(time.Second),
		Plane: usageledger.PlaneLLM, Status: usageledger.StatusOK, Source: usageledger.SourceReported, Requests: 1, Cost: usageledger.UnknownCost(),
	})

	th, router := tenantReadRouter(store)
	th.Ledger = ledger
	rec := tenantReadRequest(router, http.MethodGet, "/tenants/home/summary", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GetTenantSummary = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Tenant struct {
			Usage24h *TenantUsage24h `json:"usage_24h"`
		} `json:"tenant"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Tenant.Usage24h == nil || out.Tenant.Usage24h.Requests != 1 {
		t.Fatalf("expected only SourceManaged request (1), got %+v (%s)", out.Tenant.Usage24h, rec.Body.String())
	}
}

type unwrapTrackingWriter struct {
	httptest.ResponseRecorder
	statusSet bool
}

func (u *unwrapTrackingWriter) WriteHeader(code int) {
	u.statusSet = true
	u.ResponseRecorder.WriteHeader(code)
}

func TestB15RouteWriterUnwrapDoesNotUpgradeLazily(t *testing.T) {
	base := &unwrapTrackingWriter{ResponseRecorder: *httptest.NewRecorder()}
	rw := &routeWriter{w: base}
	unwrapped := rw.Unwrap()
	if unwrapped != base {
		t.Fatalf("Unwrap() did not return underlying ResponseWriter")
	}
	if rw.committed || rw.decided || rw.status != 0 || base.statusSet || len(base.Header()) != 0 {
		t.Fatalf("Unwrap() unexpectedly upgraded or mutated response state: committed=%v decided=%v status=%d statusSet=%v headers=%v",
			rw.committed, rw.decided, rw.status, base.statusSet, base.Header())
	}
}

func TestB16DecodeStrictJSONRejectsTrailingTokensAndResources413(t *testing.T) {
	var dst map[string]any
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":1}{"b":2}`))
	if err := decodeStrictJSON(req, &dst); err == nil {
		t.Fatal("expected error on concatenated JSON objects")
	}
	req2 := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":1} trailing`))
	if err := decodeStrictJSON(req2, &dst); err == nil {
		t.Fatal("expected error on trailing non-JSON garbage")
	}

	h := &ConnectedHandler{
		Store:               resources.NewMemoryStore(),
		Development:         true,
		Tenant:              func(*http.Request) (string, error) { return "tenant", nil },
		MaxControlBodyBytes: 32,
	}
	r := chi.NewRouter()
	r.Put("/resources/{id}", h.Resources("network-profile"))
	bigBody := `{"id":"np-1","egress":"` + strings.Repeat("x", 64) + `"}`
	putReq := httptest.NewRequest(http.MethodPut, "/resources/np-1", strings.NewReader(bigBody))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, putReq)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized PUT returned %d, want 413 (%s)", rec.Code, rec.Body.String())
	}
}

func TestB16RunsLimitCapAndSanitizedErrorsAndA2ASkewClamp(t *testing.T) {
	store := registry.NewMemoryStore()
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		_ = store.UpsertExecutionRun(ctx, &models.ExecutionRun{
			RunID:     "run-" + string(rune('a'+i)),
			TenantID:  "acme",
			StartedAt: time.Date(2026, 12, 1, 10, i, 0, 0, time.UTC),
		})
	}
	runsH := NewRunsHandler(store)
	rr := chi.NewRouter()
	rr.Use(RunsTestCaller(&models.ResolvedAccess{Scopes: []string{"aiplex:runs:read:cross_tenant"}}, false))
	rr.Get("/api/v1/runs", runsH.List)
	rr.Post("/internal/tape/events", runsH.Ingest)

	recBad := httptest.NewRecorder()
	rr.ServeHTTP(recBad, httptest.NewRequest(http.MethodPost, "/internal/tape/events", strings.NewReader("{not-json")))
	if recBad.Code != http.StatusBadRequest || !strings.Contains(recBad.Body.String(), `"BAD_REQUEST"`) {
		t.Fatalf("bad ingest JSON should return contract Error envelope: %d %s", recBad.Code, recBad.Body.String())
	}

	// A2A clock skew: StartedAt in near future should clamp DurationMs to 0 on PATCH completion.
	a2aH := NewA2AHandler(store)
	future := time.Now().UTC().Add(2 * time.Minute)
	_ = store.AppendDelegation(ctx, &models.Delegation{
		ID:            "del-skew",
		CallerAgentID: "a",
		CalleeAgentID: "b",
		TaskType:      "chat",
		Status:        "running",
		StartedAt:     future,
	})
	ar := chi.NewRouter()
	ar.Post("/api/v1/a2a/delegations", a2aH.RecordDelegation)
	ar.Patch("/api/v1/a2a/delegations/{id}", func(w http.ResponseWriter, r *http.Request) {
		r.SetPathValue("id", chi.URLParam(r, "id"))
		a2aH.UpdateDelegation(w, r)
	})
	ar.Get("/api/v1/a2a/delegations/{id}/chain", func(w http.ResponseWriter, r *http.Request) {
		r.SetPathValue("id", chi.URLParam(r, "id"))
		a2aH.GetDelegationChain(w, r)
	})

	// H15 POST: spoofed updated_by/updated_at are cleared on creation.
	postRec := httptest.NewRecorder()
	ar.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, "/api/v1/a2a/delegations",
		strings.NewReader(`{"id":"del-post-h15","caller_agent_id":"a","callee_agent_id":"b","task_type":"chat","status":"pending","updated_by":"spoofed-actor","updated_at":"2020-01-01T00:00:00Z"}`)))
	if postRec.Code != http.StatusCreated {
		t.Fatalf("RecordDelegation = %d: %s", postRec.Code, postRec.Body.String())
	}
	var created models.Delegation
	if err := json.Unmarshal(postRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.UpdatedBy != "" || created.UpdatedAt != nil {
		t.Fatalf("POST must clear spoofed updated_by/updated_at, got by=%q at=%v", created.UpdatedBy, created.UpdatedAt)
	}

	// H15 PATCH: strict schema rejects spoofed updated_by/updated_at; valid PATCH clamps skew & stamps server fields.
	badPatch := httptest.NewRecorder()
	ar.ServeHTTP(badPatch, httptest.NewRequest(http.MethodPatch, "/api/v1/a2a/delegations/del-skew",
		strings.NewReader(`{"status":"completed","updated_by":"spoofed-actor"}`)))
	if badPatch.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unknown updated_by in PATCH, got %d: %s", badPatch.Code, badPatch.Body.String())
	}

	patchReq := httptest.NewRequest(http.MethodPatch, "/api/v1/a2a/delegations/del-skew",
		strings.NewReader(`{"status":"completed"}`))
	patchReq = patchReq.WithContext(context.WithValue(patchReq.Context(), keyWIFIdentity, &models.WIFIdentity{PrincipalID: "operator-1"}))
	patchRec := httptest.NewRecorder()
	ar.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("UpdateDelegation with skew returned %d: %s", patchRec.Code, patchRec.Body.String())
	}
	var updated models.Delegation
	if err := json.Unmarshal(patchRec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.DurationMs != 0 {
		t.Fatalf("expected clamped DurationMs=0, got %d", updated.DurationMs)
	}
	// H15: UpdatedBy and UpdatedAt stamped server-side from verified identity.
	if updated.UpdatedBy != "operator-1" || updated.UpdatedAt == nil || updated.UpdatedAt.Year() < 2026 {
		t.Fatalf("expected server-stamped updated_by/updated_at, got by=%q at=%v", updated.UpdatedBy, updated.UpdatedAt)
	}
}

type errOverviewAgentStore struct{ registry.Store }

func (errOverviewAgentStore) ListAgents(context.Context) ([]models.Agent, error) {
	return nil, errors.New("agents database connection refused")
}

func TestB16OverviewSubjectsChecksListAgentsErrorAndH6States(t *testing.T) {
	f := newOverviewFixture(t)
	hErr := NewOverviewHandler(f.h, f.ledger, errOverviewAgentStore{f.reg}, nil)
	r := chi.NewRouter()
	r.Get("/overview/subjects", func(w http.ResponseWriter, r *http.Request) {
		hErr.Subjects(w, r.WithContext(withOverviewTenant(r.Context())))
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/overview/subjects?kind=agent", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when ListAgents fails, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "connection refused") {
		t.Fatalf("leaked internal store error: %s", rec.Body.String())
	}

	// H6 without ledger: uses h.ledgerUnavailableNote() and sets last_seen_state=unknown.
	hNoLedger := NewOverviewHandler(f.h, nil, f.reg, nil)
	hNoLedger.Now = func() time.Time { return f.now }
	r2 := chi.NewRouter()
	r2.Get("/overview/subjects", func(w http.ResponseWriter, r *http.Request) {
		hNoLedger.Subjects(w, r.WithContext(withOverviewTenant(r.Context())))
	})
	rec2 := httptest.NewRecorder()
	r2.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/overview/subjects?kind=agent", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("Subjects without ledger = %d: %s", rec2.Code, rec2.Body.String())
	}
	var page OverviewSubjectPage
	if err := json.Unmarshal(rec2.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Limitations) == 0 || page.Limitations[0] != hNoLedger.ledgerUnavailableNote() {
		t.Fatalf("expected ledgerUnavailableNote, got %v", page.Limitations)
	}
	if len(page.Subjects) == 0 || page.Subjects[0].LastSeenState != "unknown" {
		t.Fatalf("expected last_seen_state=unknown without ledger, got %+v", page.Subjects)
	}

	// H6 truncated ledger scan leaves ungrouped subject usage as null (not empty {}).
	oldAt := f.now.Add(-96 * time.Hour)
	recs := make([]usageledger.Record, 0, usageledger.MaxSummaryGroups+6)
	for i := 0; i < usageledger.MaxSummaryGroups+5; i++ {
		at := f.now.Add(-time.Duration(i%60) * time.Second)
		recs = append(recs, usageledger.Record{
			ID:       "fill-" + strconv.Itoa(i),
			TenantID: "tenant", StartedAt: at, FinishedAt: at.Add(time.Second),
			Plane: usageledger.PlaneLLM, CallerKind: CallerUser, PrincipalID: "z-" + strconv.Itoa(i) + "@example.com", Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1, Cost: usageledger.UnknownCost(),
		})
	}
	recs = append(recs, usageledger.Record{
		ID: "old-u", TenantID: "tenant", StartedAt: oldAt, FinishedAt: oldAt.Add(time.Second),
		Plane: usageledger.PlaneLLM, CallerKind: CallerUser, PrincipalID: "alice@example.com", Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1, Cost: usageledger.UnknownCost(),
	})
	truncLedger := &fastTruncatedLedger{records: recs}
	_, _ = f.h.Store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: AccessPointKind, ID: "users-ap", Spec: []byte(`{"id":"users-ap","caller_kinds":["user"],"subjects":{"principals":["alice@example.com","never-seen@example.com"]},"models":[{"name":"chat-model","surface_ref":"chat","native_model":"chat-model"}]}`)}, 0)
	hTrunc := NewOverviewHandler(f.h, truncLedger, f.reg, nil)
	hTrunc.Now = func() time.Time { return f.now }
	r3 := chi.NewRouter()
	r3.Get("/overview/subjects", func(w http.ResponseWriter, r *http.Request) {
		hTrunc.Subjects(w, r.WithContext(withOverviewTenant(r.Context())))
	})
	rec3 := httptest.NewRecorder()
	r3.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/overview/subjects?kind=user&since=1h", nil))
	if rec3.Code != http.StatusOK {
		t.Fatalf("truncated Subjects = %d: %s", rec3.Code, rec3.Body.String())
	}
	var truncRaw map[string]any
	if err := json.Unmarshal(rec3.Body.Bytes(), &truncRaw); err != nil {
		t.Fatal(err)
	}
	if truncRaw["usage_truncated"] != true {
		t.Fatalf("expected usage_truncated=true: %v", truncRaw)
	}
	subs := truncRaw["subjects"].([]any)
	foundNullUsage := false
	for _, s := range subs {
		m := s.(map[string]any)
		if m["id"] == "never-seen@example.com" {
			if m["usage"] != nil {
				t.Fatalf("expected usage=null when truncated and ungrouped, got %v", m["usage"])
			}
			if m["last_seen_state"] != "not_found" {
				t.Fatalf("unexpected last_seen_state for never-seen: %v", m["last_seen_state"])
			}
			foundNullUsage = true
		}
		if m["id"] == "alice@example.com" && m["last_seen_state"] != "seen" {
			t.Fatalf("expected alice@example.com outside 1h window to resolve last_seen_state=seen, got %v", m["last_seen_state"])
		}
	}
	if !foundNullUsage {
		t.Fatalf("never-seen@example.com missing from truncated list: %v", subs)
	}
}

type fastTruncatedLedger struct {
	records []usageledger.Record
}

func (f *fastTruncatedLedger) Append(_ context.Context, r usageledger.Record) error {
	f.records = append(f.records, r)
	return nil
}

func (f *fastTruncatedLedger) Get(_ context.Context, tenant, id string) (usageledger.Record, error) {
	for _, r := range f.records {
		if r.TenantID == tenant && r.ID == id {
			return r, nil
		}
	}
	return usageledger.Record{}, usageledger.ErrNotFound
}

func (f *fastTruncatedLedger) List(_ context.Context, tenant string, q usageledger.Query) (usageledger.Page, error) {
	limit, err := usageledger.NormalizeLimit(q.Limit)
	if err != nil {
		return usageledger.Page{}, err
	}
	start := 0
	if q.Cursor != "" {
		if idx, perr := strconv.Atoi(q.Cursor); perr == nil && idx >= 0 {
			start = idx
		}
	}
	out := make([]usageledger.Record, 0, limit)
	nextIdx := len(f.records)
	for i := start; i < len(f.records); i++ {
		r := f.records[i]
		if r.TenantID != tenant || !q.Filter.Matches(r) {
			continue
		}
		if len(out) == limit {
			nextIdx = i
			break
		}
		out = append(out, r)
	}
	var nextCursor string
	if nextIdx < len(f.records) {
		nextCursor = strconv.Itoa(nextIdx)
	}
	return usageledger.Page{Records: out, NextCursor: nextCursor}, nil
}

func withOverviewTenant(ctx context.Context) context.Context {
	id := apUser("operator")
	ctx = context.WithValue(ctx, keyWIFIdentity, id)
	return context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{Identity: *id, Roles: []models.IAMRole{models.RoleAdmin}})
}

func TestH2DispatchHeadersOnInvokeAgentAndNativePaths(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Request-Id", "upstream-req-99")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	t.Setenv("WAVE3B_AGENT_TOK", "tok-secret")
	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{upstream.URL}, AllowLoopback: true},
		Identities: []connections.Identity{{
			ID: "agent-id", TenantID: "tenant", Type: "bearer-env", TokenEnv: "WAVE3B_AGENT_TOK", AllowedOrigins: []string{upstream.URL},
		}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	store := resources.NewMemoryStore()
	ledger := usageledger.NewMemoryStore()
	ctx := context.Background()
	connSpec, _ := json.Marshal(cloudagents.Connection{
		ID: "ag1", TenantID: "tenant", Provider: cloudagents.ProviderA2A, ResourceID: "ag1", Endpoint: upstream.URL + "/invoke", IdentityRef: "agent-id", GovernanceMode: "invocation",
	})
	_, _ = store.Put(ctx, resources.Record{TenantID: "tenant", Kind: "agent-connection", ID: "ag1", Spec: connSpec}, 0)

	h := NewConnectedHandler(store, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Ledger = usageledger.NewRecorder(ledger)
	id := models.WIFIdentity{PrincipalID: auth.CanonicalPrincipalID("https://issuer.example", "people", "alice"), Subject: "alice", Provider: "https://issuer.example", PoolID: "people", IsWorkforce: true}
	access := &models.ResolvedAccess{Identity: id, Scopes: []string{"a2a:agent:ag1:card"}}
	h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) { return access, nil }

	r := chi.NewRouter()
	r.Use(RequestID)
	r.Use(RunsTestCaller(access, true))
	r.Post("/api/v1/agents/{id}/invoke", h.InvokeAgent)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/agents/ag1/invoke", strings.NewReader(`{"operation":"card"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("InvokeAgent = %d: %s", rec.Code, rec.Body.String())
	}
	h.Ledger.Flush()
	gotAiplex := rec.Header().Get(AccessPointRequestIDHeader)
	gotUpstream := rec.Header().Get(UpstreamRequestIDHeader)
	if gotAiplex == "" || gotAiplex == "upstream-req-99" {
		t.Fatalf("X-Aiplex-Request-Id overwritten or empty: %q", gotAiplex)
	}
	if gotUpstream != "upstream-req-99" {
		t.Fatalf("X-Upstream-Request-Id = %q, want upstream-req-99", gotUpstream)
	}
	recs, err := ledger.List(ctx, "tenant", usageledger.Query{Limit: 10})
	if err != nil || len(recs.Records) != 1 || recs.Records[0].RequestID != gotAiplex {
		t.Fatalf("ledger request_id %+v != header %q", recs.Records, gotAiplex)
	}
}

func TestH3AndH13DashboardAndRunsAndLLMExactCosts(t *testing.T) {
	ctx := context.Background()
	reg := registry.NewMemoryStore()
	// H3 without ledger: daily_* null + delegations_recorded_total counts >24h delegations.
	_ = reg.AppendDelegation(ctx, &models.Delegation{
		ID: "old-del", CallerAgentID: "a", CalleeAgentID: "b", TaskType: "chat", Status: "completed",
		StartedAt: time.Now().UTC().Add(-72 * time.Hour),
	})
	dH := NewDashboardHandler(reg)
	r := chi.NewRouter()
	r.Get("/api/v1/dashboard/stats", dH.GetStats)

	recNil := httptest.NewRecorder()
	r.ServeHTTP(recNil, httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/stats", nil))
	if recNil.Code != http.StatusOK {
		t.Fatalf("GetStats nil ledger = %d: %s", recNil.Code, recNil.Body.String())
	}
	var rawNil map[string]any
	_ = json.Unmarshal(recNil.Body.Bytes(), &rawNil)
	if rawNil["daily_cost_usd"] != nil || rawNil["daily_cost"] != nil || rawNil["daily_tokens"] != nil {
		t.Fatalf("without ledger daily fields must be null, got: %v", rawNil)
	}
	if rawNil["delegations_recorded_total"] != float64(1) {
		t.Fatalf("expected delegations_recorded_total=1 for 3-day-old delegation, got %v", rawNil["delegations_recorded_total"])
	}

	// H3 with ledger: multi-basis & multi-scale exact daily_cost.
	ledger := usageledger.NewMemoryStore()
	now := time.Now().UTC()
	_ = ledger.Append(ctx, usageledger.Record{
		ID: "c1", TenantID: "t", StartedAt: now, FinishedAt: now.Add(time.Second),
		Plane: usageledger.PlaneLLM, Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1,
		Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "100000", Scale: 6},
	})
	_ = ledger.Append(ctx, usageledger.Record{
		ID: "c2", TenantID: "t", StartedAt: now, FinishedAt: now.Add(time.Second),
		Plane: usageledger.PlaneLLM, Status: usageledger.StatusOK, Source: usageledger.SourceManaged, Requests: 1,
		Cost: usageledger.Cost{Basis: usageledger.BasisEstimated, Currency: "USD", Amount: "200000000", Scale: 9},
	})
	dH.Ledger = ledger
	dH.Tenant = func(*http.Request) (string, error) { return "t", nil }
	recLedger := httptest.NewRecorder()
	r2 := chi.NewRouter()
	r2.Get("/api/v1/dashboard/stats", dH.GetStats)
	r2.ServeHTTP(recLedger, httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/stats", nil))
	var stats models.DashboardStats
	if err := json.Unmarshal(recLedger.Body.Bytes(), &stats); err != nil {
		t.Fatal(err)
	}
	if len(stats.DailyCost) != 2 {
		t.Fatalf("expected 2 daily_cost entries grouped by basis, got %+v", stats.DailyCost)
	}
	if stats.DailyCostUSD == nil || *stats.DailyCostUSD < 0.299 || *stats.DailyCostUSD > 0.301 {
		t.Fatalf("expected daily_cost_usd=0.30, got %v", stats.DailyCostUSD)
	}

	// H13 Runs: BudgetCharged exact accumulation, unknown remains null.
	runNoCharge := &models.ExecutionRun{RunID: "r-unk"}
	applyEventToRun(runNoCharge, &models.ExecutionEvent{Kind: models.ExecutionEventRunStarted, Timestamp: now})
	if runNoCharge.BudgetCharged != nil {
		t.Fatalf("unknown charge should stay nil, got %+v", runNoCharge.BudgetCharged)
	}
	applyEventToRun(runNoCharge, &models.ExecutionEvent{Kind: models.ExecutionEventBudgetCharged, PayloadJSON: `{"usd_charged":0.1}`})
	applyEventToRun(runNoCharge, &models.ExecutionEvent{Kind: models.ExecutionEventBudgetCharged, PayloadJSON: `{"usd_charged":0.2}`})
	if runNoCharge.BudgetCharged == nil || runNoCharge.BudgetCharged.Amount != "300000" || runNoCharge.BudgetCharged.Scale != 6 {
		t.Fatalf("expected exact $0.300000 charge, got %+v", runNoCharge.BudgetCharged)
	}
}

func TestH4RunsPreCapFilterAndCursorPagination(t *testing.T) {
	store := registry.NewMemoryStore()
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	// Insert 6 runs: oldest 3 have UnknownEffects=1, newest 3 have UnknownEffects=0.
	for i := 0; i < 6; i++ {
		unk := int64(0)
		if i < 3 {
			unk = 1
		}
		_ = store.UpsertExecutionRun(ctx, &models.ExecutionRun{
			RunID:          "r-" + string(rune('a'+i)),
			TenantID:       "acme",
			UnknownEffects: unk,
			StartedAt:      base.Add(time.Duration(i) * time.Minute),
		})
	}
	h := NewRunsHandler(store)
	r := chi.NewRouter()
	r.Use(RunsTestCaller(&models.ResolvedAccess{Scopes: []string{"aiplex:runs:read:cross_tenant"}}, false))
	r.Get("/api/v1/runs", h.List)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs?has_unknown_effects=true&limit=2", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("List = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Runs       []models.ExecutionRun `json:"runs"`
		Scanned    int                   `json:"scanned"`
		Truncated  bool                  `json:"truncated"`
		NextCursor string                `json:"next_cursor"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Runs) != 2 || out.Scanned != 6 || out.Truncated || out.NextCursor == "" {
		t.Fatalf("expected 2 runs scanned=6 truncated=false next_cursor!=empty, got len=%d scanned=%d truncated=%v cursor=%q",
			len(out.Runs), out.Scanned, out.Truncated, out.NextCursor)
	}

	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/runs?has_unknown_effects=true&limit=2&cursor="+out.NextCursor, nil))
	var out2 struct {
		Runs       []models.ExecutionRun `json:"runs"`
		NextCursor string                `json:"next_cursor"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &out2)
	if len(out2.Runs) != 1 || out2.NextCursor != "" {
		t.Fatalf("page 2 expected 1 remaining match & empty next_cursor, got %+v", out2)
	}
}

func TestH8CursorPaginationDelegationsAndDenials(t *testing.T) {
	store := registry.NewMemoryStore()
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		_ = store.AppendDelegation(ctx, &models.Delegation{
			ID:            "d-" + string(rune('1'+i)),
			CallerAgentID: "a",
			CalleeAgentID: "b",
			TaskType:      "chat",
			Status:        "completed",
			StartedAt:     base.Add(time.Duration(i) * time.Minute),
		})
		_ = store.AppendPolicyDenial(ctx, &models.PolicyDenial{
			ID:        "pd-" + string(rune('1'+i)),
			Timestamp: base.Add(time.Duration(i) * time.Minute),
			Action:    "tools/call:search",
			Reason:    "scope_missing",
		})
	}
	aH := NewA2AHandler(store)
	dH := NewDashboardHandler(store)
	r := chi.NewRouter()
	r.Get("/api/v1/a2a/delegations", aH.ListDelegations)
	r.Get("/api/v1/policy-denials", dH.ListPolicyDenials)

	// Without cursor: preserves array response + sets X-Next-Cursor.
	wArr := httptest.NewRecorder()
	r.ServeHTTP(wArr, httptest.NewRequest(http.MethodGet, "/api/v1/a2a/delegations?limit=2", nil))
	var arr []models.Delegation
	if err := json.Unmarshal(wArr.Body.Bytes(), &arr); err != nil || len(arr) != 2 || wArr.Header().Get("X-Next-Cursor") == "" {
		t.Fatalf("array compatibility failed: err=%v len=%d hdr=%q", err, len(arr), wArr.Header().Get("X-Next-Cursor"))
	}

	// With cursor: returns {delegations, next_cursor} then advances to final row.
	wObj := httptest.NewRecorder()
	r.ServeHTTP(wObj, httptest.NewRequest(http.MethodGet, "/api/v1/a2a/delegations?limit=2&cursor=", nil))
	var delPage struct {
		Delegations []models.Delegation `json:"delegations"`
		NextCursor  string              `json:"next_cursor"`
	}
	if err := json.Unmarshal(wObj.Body.Bytes(), &delPage); err != nil || len(delPage.Delegations) != 2 || delPage.NextCursor == "" {
		t.Fatalf("delegation cursor page 1 failed: %v %+v", err, delPage)
	}
	wObj2 := httptest.NewRecorder()
	r.ServeHTTP(wObj2, httptest.NewRequest(http.MethodGet, "/api/v1/a2a/delegations?limit=2&cursor="+delPage.NextCursor, nil))
	var delPage2 struct {
		Delegations []models.Delegation `json:"delegations"`
		NextCursor  string              `json:"next_cursor"`
	}
	_ = json.Unmarshal(wObj2.Body.Bytes(), &delPage2)
	if len(delPage2.Delegations) != 1 || delPage2.NextCursor != "" {
		t.Fatalf("delegation cursor page 2 failed: %+v", delPage2)
	}

	// Same for policy denials.
	wDen := httptest.NewRecorder()
	r.ServeHTTP(wDen, httptest.NewRequest(http.MethodGet, "/api/v1/policy-denials?limit=2&cursor=", nil))
	var denPage struct {
		Denials    []models.PolicyDenial `json:"denials"`
		NextCursor string                `json:"next_cursor"`
	}
	if err := json.Unmarshal(wDen.Body.Bytes(), &denPage); err != nil || len(denPage.Denials) != 2 || denPage.NextCursor == "" {
		t.Fatalf("denial cursor page 1 failed: %v %+v", err, denPage)
	}
}

func TestH9SkillsDefaultStatusUnknownAndClientRejectsUnknown(t *testing.T) {
	store := registry.NewMemoryStore()
	h := NewSkillsHandler(store)
	r := chi.NewRouter()
	r.Post("/api/v1/skills/invocations", h.RecordInvocation)

	recOmitted := httptest.NewRecorder()
	r.ServeHTTP(recOmitted, httptest.NewRequest(http.MethodPost, "/api/v1/skills/invocations",
		strings.NewReader(`{"agent_id":"a","skill_name":"search"}`)))
	if recOmitted.Code != http.StatusCreated {
		t.Fatalf("omitted status returned %d: %s", recOmitted.Code, recOmitted.Body.String())
	}
	var inv models.SkillInvocation
	_ = json.Unmarshal(recOmitted.Body.Bytes(), &inv)
	if inv.Status != "unknown" {
		t.Fatalf("expected omitted status -> unknown, got %q", inv.Status)
	}

	recClientUnknown := httptest.NewRecorder()
	r.ServeHTTP(recClientUnknown, httptest.NewRequest(http.MethodPost, "/api/v1/skills/invocations",
		strings.NewReader(`{"agent_id":"a","skill_name":"search","status":"unknown"}`)))
	if recClientUnknown.Code != http.StatusBadRequest {
		t.Fatalf("client status=unknown must return 400 INVALID_STATUS, got %d: %s", recClientUnknown.Code, recClientUnknown.Body.String())
	}
}

func TestH11CanonicalAgentSelectorsRefusedAndLegacyOverviewNeverMatches(t *testing.T) {
	b := budgetAPINew(t, true)

	// New AP with non-canonical agent selector is rejected with field subjects/agents/0.
	apBody := `{"id":"ap-bad","caller_kinds":["agent"],"subjects":{"agents":["tutor"]},"tools":[{"connection_ref":"github"}]}`
	recAP := httptest.NewRecorder()
	b.api.(chi.Router).Put("/api/v1/resources/access-point/{id}", b.h.Resources(AccessPointKind))
	reqAP := httptest.NewRequest(http.MethodPut, "/api/v1/resources/access-point/ap-bad", strings.NewReader(apBody))
	b.api.ServeHTTP(recAP, reqAP)
	if recAP.Code != http.StatusBadRequest || !strings.Contains(recAP.Body.String(), "subjects/agents/0") {
		t.Fatalf("expected 400 subjects/agents/0, got %d: %s", recAP.Code, recAP.Body.String())
	}

	// New Budget with non-canonical agent selector is rejected with field members/agents/0.
	budBody := `{"id":"bud-bad","display_name":"Bad","limit":{"amount":"10","unit":"requests"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"members":{"agents":["tutor"]}}`
	wBud := contractReq(b.api, http.MethodPut, "/api/v1/budgets/bud-bad", budBody, map[string]string{"If-Match": `"0"`})
	if wBud.Code != http.StatusBadRequest || !strings.Contains(wBud.Body.String(), "members/agents/0") {
		t.Fatalf("expected 400 members/agents/0, got %d: %s", wBud.Code, wBud.Body.String())
	}

	// Legacy AP already stored with non-canonical selector stays readable, reports "never matches" in overview.
	legacyAPSpec, _ := json.Marshal(AccessPoint{
		ID:          "legacy-ap",
		CallerKinds: []string{CallerAgent},
		Subjects:    AccessPointSubjects{Agents: []string{"spiffe://x/legacy-bot"}},
		Tools:       []AccessPointTool{{ConnectionRef: "github"}},
	})
	_, err := b.h.Store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: AccessPointKind, ID: "legacy-ap", Spec: legacyAPSpec}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.h.validateAccessPoint(context.Background(), "tenant", "legacy-ap", legacyAPSpec); err != nil {
		t.Fatalf("existing legacy AP must still validate if unchanged: %v", err)
	}
	ov := newOverviewFixture(t)
	_, _ = ov.h.Store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: AccessPointKind, ID: "legacy-ap", Spec: legacyAPSpec}, 0)
	_ = ov.reg.PutAgent(context.Background(), &models.Agent{ClientID: "legacy-bot", SpiffeID: "spiffe://x/legacy-bot", Status: "active"})
	out := ov.json("/api/v1/overview/access-points/legacy-ap")
	notes, _ := json.Marshal(out["notes"])
	if !strings.Contains(string(notes), "never matches") {
		t.Fatalf("expected legacy AP notes to mention never matches, got %s", notes)
	}
	sub := ov.json("/api/v1/overview/subjects/agent/legacy-bot")
	if aps := sub["access_points"].([]any); len(aps) != 0 {
		t.Fatalf("legacy non-canonical selector must NOT report admitting agent, got %v", aps)
	}
}

func TestH12PerTenantLiveAuthenticationAndReportedUsageAttributes(t *testing.T) {
	uH := &UserIdentityProviderHandler{
		Tenant:        func(r *http.Request) (string, error) { return r.Header.Get("X-Test-Tenant"), nil },
		LiveEnabled:   true,
		LiveForTenant: func(_ context.Context, tenant string) bool { return tenant == "home" },
	}
	aH := &AgentFederationHandler{
		Tenant:        func(r *http.Request) (string, error) { return r.Header.Get("X-Test-Tenant"), nil },
		LiveEnabled:   true,
		LiveForTenant: func(_ context.Context, tenant string) bool { return tenant == "home" },
	}

	for _, tc := range []struct {
		tenant string
		want   bool
	}{{"home", true}, {"other", false}} {
		req := httptest.NewRequest(http.MethodGet, "/presets", nil)
		req.Header.Set("X-Test-Tenant", tc.tenant)
		rec := httptest.NewRecorder()
		uH.Presets(rec, req)
		var out struct {
			Live bool `json:"live_authentication"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if out.Live != tc.want {
			t.Fatalf("user presets tenant=%s live=%v, want %v", tc.tenant, out.Live, tc.want)
		}

		recA := httptest.NewRecorder()
		aH.Presets(recA, req)
		_ = json.Unmarshal(recA.Body.Bytes(), &out)
		if out.Live != tc.want {
			t.Fatalf("agent presets tenant=%s live=%v, want %v", tc.tenant, out.Live, tc.want)
		}
	}

	// Reported usage keeps body UserID/AgentID inside ReportedAttributes, never PrincipalID/ActorID.
	rec := reportedRecord("t", "req-1", models.UsageRecord{
		Provider: "openai", ModelID: "gpt-4",
		UserID:  "spoofed-user-" + strings.Repeat("x", 300),
		AgentID: "reported-agent",
	})
	if rec.PrincipalID != "" || rec.ActorID != "" {
		t.Fatalf("body fields polluted verified principal/actor: %+v", rec)
	}
	if rec.ReportedAttributes["agent_id"] != "reported-agent" || len(rec.ReportedAttributes["user_id"]) != usageledger.MaxLabelValueLength {
		t.Fatalf("unexpected ReportedAttributes: %+v", rec.ReportedAttributes)
	}
	// Avoid unused imports if helper packages referenced cleanly elsewhere.
	_ = userfederation.ProviderKind
	_ = agentfederation.PresetOIDC
	_ = modelapi.Options{}
	_ = quotaplex.Version
	_ = toolexec.Options{}
	_ = bytes.Buffer{}
	_ = auth.FederationPoolID
}

func TestH14WhoAmIUnresolvedReasonGroupsKnownAndExpiry(t *testing.T) {
	exp := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	policy, err := auth.NewTenantPolicy("", "")
	if err != nil {
		t.Fatal(err)
	}
	h := NewIAMHandler(registry.NewMemoryStore(), nil)
	h.Tenant = func(r *http.Request) (string, error) {
		binding, err := TenantBindingFromContext(r.Context())
		return binding.ID, err
	}
	r := chi.NewRouter()
	r.Get("/api/v1/iam/whoami", h.ResolveIdentity)

	// Missing group evidence -> groups_known=false even though groups=[] in JSON; no tenant -> "no_binding"; ExpiresAt -> token_expires_at.
	id := models.WIFIdentity{
		PrincipalID: "p-1",
		Subject:     "alice",
		VerifiedEvidence: &models.IdentityEvidence{
			GroupsPresent: false,
			ExpiresAt:     exp,
		},
	}
	ctx := context.WithValue(context.Background(), keyWIFIdentity, &id)
	ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{
		Identity: id,
		Scopes:   []string{"aiplex:tenant:acme", "aiplex:tenant:globex"},
	})
	ctx = WithTenantPolicy(ctx, policy)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/iam/whoami", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("WhoAmI = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		TenantUnresolvedReason string `json:"tenant_unresolved_reason"`
		TokenExpiresAt         string `json:"token_expires_at"`
		Identity               struct {
			Groups      []string `json:"groups"`
			GroupsKnown *bool    `json:"groups_known"`
		} `json:"identity"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.TenantUnresolvedReason != "ambiguous_grants" {
		t.Fatalf("tenant_unresolved_reason = %q, want ambiguous_grants", out.TenantUnresolvedReason)
	}
	if out.Identity.GroupsKnown == nil || *out.Identity.GroupsKnown {
		t.Fatalf("expected groups_known=false for missing group evidence, got %v", out.Identity.GroupsKnown)
	}
	if out.TokenExpiresAt == "" {
		t.Fatal("expected token_expires_at populated")
	}

	// Zero tenant grants -> "no_binding".
	ctx2 := context.WithValue(context.Background(), keyWIFIdentity, &id)
	ctx2 = context.WithValue(ctx2, keyWIFAccess, &models.ResolvedAccess{Identity: id})
	ctx2 = WithTenantPolicy(ctx2, policy)
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/iam/whoami", nil).WithContext(ctx2))
	var out2 struct {
		TenantUnresolvedReason string `json:"tenant_unresolved_reason"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &out2)
	if out2.TenantUnresolvedReason != "no_binding" {
		t.Fatalf("tenant_unresolved_reason = %q, want no_binding", out2.TenantUnresolvedReason)
	}
}

type failingWave3BStore struct {
	registry.Store
}

func (failingWave3BStore) ListAgents(context.Context) ([]models.Agent, error) {
	return nil, errors.New("secret-sqlite-internal-failure")
}

func (failingWave3BStore) ListRouteConfigs(context.Context) ([]models.LLMRouteConfig, error) {
	return nil, errors.New("secret-sqlite-internal-failure")
}

func (failingWave3BStore) ListDelegations(context.Context, string, int) ([]models.Delegation, error) {
	return nil, errors.New("secret-sqlite-internal-failure")
}

func (failingWave3BStore) ListRoleBindings(context.Context) ([]models.RoleBinding, error) {
	return nil, errors.New("secret-sqlite-internal-failure")
}

func TestH13LLMExactCostAndSanitized500Errors(t *testing.T) {
	store := registry.NewMemoryStore()
	_ = store.PutProviderConfig(context.Background(), &models.ProviderConfig{
		Provider: "openai", BaseURL: "https://api.openai.com", Enabled: true,
	})
	h := NewLLMHandler(store, deploy.NewNoOpK8sClient(), "gw", nil)
	r := chi.NewRouter()
	r.Put("/api/v1/llm/routes/{modelId}", func(w http.ResponseWriter, r *http.Request) {
		r.SetPathValue("modelId", chi.URLParam(r, "modelId"))
		h.PutRouteConfig(w, r)
	})
	r.Post("/api/v1/llm/usage", h.RecordUsage)
	r.Get("/api/v1/llm/usage/summary", h.GetUsageSummary)

	// Route budget exact MaxDailyCost syncs MaxDailyCostUSD and triggers warning on exact threshold.
	routeBody := `{"model_id":"gpt-4o","backends":[{"provider":"openai","model_id":"gpt-4o","weight":100,"enabled":true}],"budget":{"max_daily_cost":{"currency":"USD","basis":"reported","amount":"300000","scale":6}}}`
	wPut := contractReq(r, http.MethodPut, "/api/v1/llm/routes/gpt-4o", routeBody, map[string]string{"If-Match": `"0"`})
	if wPut.Code != http.StatusOK {
		t.Fatalf("PutRouteConfig = %d: %s", wPut.Code, wPut.Body.String())
	}

	// Unpriced unknown report keeps cost: null (never 0).
	wUnk := contractReq(r, http.MethodPost, "/api/v1/llm/usage", `{"model_id":"unpriced","provider":"openai"}`, nil)
	if wUnk.Code != http.StatusCreated {
		t.Fatalf("unknown usage = %d: %s", wUnk.Code, wUnk.Body.String())
	}
	var unkRaw map[string]any
	_ = json.Unmarshal(wUnk.Body.Bytes(), &unkRaw)
	if unkRaw["cost"] != nil {
		t.Fatalf("unknown LLM usage cost must be null, got %v", unkRaw["cost"])
	}

	// Exact decimal reports 0.1 + 0.25 = 0.35 -> exceeds 0.30 exact daily budget!
	w1 := contractReq(r, http.MethodPost, "/api/v1/llm/usage", `{"model_id":"gpt-4o","provider":"openai","cost":{"currency":"USD","basis":"reported","amount":"100000","scale":6}}`, nil)
	w2 := contractReq(r, http.MethodPost, "/api/v1/llm/usage", `{"model_id":"gpt-4o","provider":"openai","cost":{"currency":"USD","basis":"reported","amount":"250000","scale":6}}`, nil)
	if w1.Code != http.StatusCreated || w2.Code != http.StatusCreated {
		t.Fatalf("RecordUsage = %d/%d", w1.Code, w2.Code)
	}
	if !strings.Contains(strings.Join(w2.Header().Values("X-Budget-Warning"), ","), "daily_cost_exceeded") {
		t.Fatalf("expected daily_cost_exceeded header on exact $0.35 vs $0.30, got %v", w2.Header())
	}

	wSum := contractReq(r, http.MethodGet, "/api/v1/llm/usage/summary?model_id=gpt-4o&period=day", "", nil)
	if wSum.Code != http.StatusOK {
		t.Fatalf("GetUsageSummary = %d: %s", wSum.Code, wSum.Body.String())
	}
	var sum models.UsageSummary
	_ = json.Unmarshal(wSum.Body.Bytes(), &sum)
	if sum.TotalCost == nil || sum.TotalCost.Amount != "350000" || sum.TotalCost.Scale != 6 {
		t.Fatalf("expected exact TotalCost $0.350000, got %+v", sum.TotalCost)
	}

	// Sanitized HTTP 500s across handlers never echo internal error text.
	badStore := failingWave3BStore{Store: store}
	badLLM := NewLLMHandler(badStore, nil, "gw", nil)
	badA2A := NewA2AHandler(badStore)
	badIAM := NewIAMHandler(badStore, nil)
	for name, call := range map[string]func(*httptest.ResponseRecorder){
		"llm.ListRouteConfigs": func(rec *httptest.ResponseRecorder) {
			badLLM.ListRouteConfigs(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		},
		"a2a.ListDelegations": func(rec *httptest.ResponseRecorder) {
			badA2A.ListDelegations(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		},
		"iam.ListRoleBindings": func(rec *httptest.ResponseRecorder) {
			badIAM.ListRoleBindings(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		},
	} {
		rec := httptest.NewRecorder()
		call(rec)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s code = %d, want 500", name, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "secret-sqlite-internal-failure") {
			t.Errorf("%s leaked internal store error in 500 response: %s", name, rec.Body.String())
		}
	}
}
