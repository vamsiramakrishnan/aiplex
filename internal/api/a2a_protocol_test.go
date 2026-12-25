package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type recordingAlertSink struct {
	mu     sync.Mutex
	events []alerts.Event
}

func (s *recordingAlertSink) Enqueue(ev alerts.Event) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return true
}

func (s *recordingAlertSink) Events() []alerts.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]alerts.Event, len(s.events))
	copy(out, s.events)
	return out
}

type a2aTestFixture struct {
	t          *testing.T
	store      resources.Store
	regStore   registry.Store
	ledger     *usageledger.MemoryStore
	alerts     *recordingAlertSink
	connected  *ConnectedHandler
	gateway    *A2AGatewayHandler
	router     http.Handler
	now        time.Time
	nowMu      sync.Mutex
	idMu       sync.Mutex
	identity   *models.WIFIdentity
	roles      []models.IAMRole
	scopes     []string
	tenantID   string
	upstream   *httptest.Server
	upstreamFn func(http.ResponseWriter, *http.Request)
	calls      atomic.Int64
	lastToken  string
	tokenMu    sync.Mutex
}

func newA2ATestFixture(t *testing.T, handler http.HandlerFunc) *a2aTestFixture {
	t.Helper()
	t.Setenv("TEST_A2A_SECRET", "super-secret-a2a-token-value")

	fx := &a2aTestFixture{
		t:          t,
		store:      resources.NewMemoryStore(),
		regStore:   registry.NewMemoryStore(),
		ledger:     usageledger.NewMemoryStore(),
		alerts:     &recordingAlertSink{},
		now:        time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC),
		tenantID:   "tenant-a",
		upstreamFn: handler,
	}
	fx.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fx.calls.Add(1)
		fx.tokenMu.Lock()
		fx.lastToken = r.Header.Get("Authorization")
		fx.tokenMu.Unlock()
		if fx.upstreamFn != nil {
			fx.upstreamFn(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":"req-1","result":{"id":"task-1","status":{"state":"completed"}}}`))
	}))
	t.Cleanup(fx.upstream.Close)

	rt, err := connections.New(connections.Config{
		Identities: []connections.Identity{{
			ID:             "a2a-cred",
			TenantID:       "tenant-a",
			Type:           "bearer-env",
			TokenEnv:       "TEST_A2A_SECRET",
			AllowedOrigins: []string{fx.upstream.URL},
		}},
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{fx.upstream.URL},
			AllowLoopback:  true,
			Timeout:        5 * time.Second,
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	tenantFn := func(*http.Request) (string, error) {
		fx.idMu.Lock()
		defer fx.idMu.Unlock()
		return fx.tenantID, nil
	}

	ch := NewConnectedHandler(fx.store, rt, tenantFn, nil, true)
	ch.PublicURL = "https://gateway.example"
	ch.Alerts = fx.alerts
	ch.AccessPoint = AccessPointOptions{Agents: fx.regStore, Skills: fx.regStore}
	ch.Ledger = usageledger.NewRecorder(fx.ledger, usageledger.WithErrorHandler(func(_ usageledger.Record, wErr error) {
		t.Errorf("ledger write error: %v", wErr)
	}))
	ch.ConfigureSharingAndTrust(fx.ledger, usageledger.NewMemoryFeedbackStore(0))

	ch.clock = fx.clock
	gw := NewA2AGatewayHandler(ch)

	r := chi.NewRouter()
	r.Use(RequestID)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			fx.idMu.Lock()
			id := fx.identity
			roles := append([]models.IAMRole(nil), fx.roles...)
			scopes := append([]string(nil), fx.scopes...)
			fx.idMu.Unlock()

			ctx := req.Context()
			if id != nil {
				idCopy := *id
				ctx = context.WithValue(ctx, keyWIFIdentity, &idCopy)
				ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{
					Identity: idCopy,
					Roles:    roles,
					Scopes:   scopes,
				})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	ch.MountAccessPointEndpoints(r, gw.MountAP)
	r.Post("/api/v1/a2a/connections/{id}/invoke", ch.InvokeAgent)
	r.Post("/api/v1/a2a/shared/{id}/invoke", ch.InvokeSharedAgent)

	fx.connected = ch
	fx.gateway = gw
	fx.router = r
	return fx
}

func (fx *a2aTestFixture) clock() time.Time {
	fx.nowMu.Lock()
	defer fx.nowMu.Unlock()
	return fx.now
}

func (fx *a2aTestFixture) advance(d time.Duration) {
	fx.nowMu.Lock()
	defer fx.nowMu.Unlock()
	fx.now = fx.now.Add(d)
}

func (fx *a2aTestFixture) asUser(subject string, actor string, roles []models.IAMRole, groups []string, scopes ...string) string {
	pid := auth.CanonicalPrincipalID(apIssuer, "people", subject)
	fx.idMu.Lock()
	fx.identity = &models.WIFIdentity{
		PrincipalID: pid,
		Subject:     subject,
		Provider:    apIssuer,
		PoolID:      "people",
		IsWorkforce: true,
		ActorID:     actor,
		Groups:      groups,
		GroupsKnown: true,
	}
	fx.roles = roles
	fx.scopes = scopes
	fx.idMu.Unlock()
	return pid
}

func (fx *a2aTestFixture) unauthenticated() {
	fx.idMu.Lock()
	fx.identity = nil
	fx.roles = nil
	fx.scopes = nil
	fx.idMu.Unlock()
}

func (fx *a2aTestFixture) putAgentConn(id string, provider cloudagents.Provider, endpoint string, acl *AgentConnectionACL) string {
	fx.t.Helper()
	conn := cloudagents.Connection{
		ID:             id,
		TenantID:       "tenant-a",
		Provider:       provider,
		Endpoint:       endpoint,
		ResourceID:     id,
		IdentityRef:    "a2a-cred",
		GovernanceMode: "invocation",
	}
	raw, err := json.Marshal(conn)
	if err != nil {
		fx.t.Fatal(err)
	}
	if _, err := fx.store.Put(context.Background(), resources.Record{
		TenantID: "tenant-a",
		Kind:     agentplex.KindAgentConnection,
		ID:       id,
		Spec:     raw,
	}, 0); err != nil {
		fx.t.Fatal(err)
	}
	if acl != nil {
		acl.ConnectionID = id
		acl.TenantID = "tenant-a"
		aclRaw, _ := json.Marshal(acl)
		if _, err := fx.store.Put(context.Background(), resources.Record{
			TenantID: "tenant-a",
			Kind:     KindAgentConnectionACL,
			ID:       id,
			Spec:     aclRaw,
		}, 0); err != nil {
			fx.t.Fatal(err)
		}
	}
	return agentConnectionDigest(raw)
}

func (fx *a2aTestFixture) putAP(ap AccessPoint) {
	fx.t.Helper()
	raw, err := json.Marshal(ap)
	if err != nil {
		fx.t.Fatal(err)
	}
	if _, err := fx.store.Put(context.Background(), resources.Record{
		TenantID: "tenant-a",
		Kind:     AccessPointKind,
		ID:       ap.ID,
		Spec:     raw,
	}, 0); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *a2aTestFixture) do(method, target, body string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rd)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	fx.router.ServeHTTP(rec, req)
	return rec
}

func TestA2AGateway_AgentCardPolicyAndZeroSecrets(t *testing.T) {
	fx := newA2ATestFixture(t, nil)
	ctx := context.Background()

	aliceID := auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	bobID := auth.CanonicalPrincipalID(apIssuer, "people", "bob")

	// Allowed A2A connection shared tenant-wide
	fx.putAgentConn("conn-public", cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
		Owner:      sharing.Owner{PrincipalID: bobID},
		Visibility: sharing.VisibilityTenant,
	})
	// Quarantined A2A connection
	qDigest := fx.putAgentConn("conn-quarantined", cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
		Owner:      sharing.Owner{PrincipalID: bobID},
		Visibility: sharing.VisibilityTenant,
	})
	ts := fx.connected.trustService()
	if _, err := ts.Quarantine(ctx, sharing.Caller{TenantID: "tenant-a", PrincipalID: "admin-1", CallerKind: CallerUser, IsAdmin: true}, usageledger.PlaneA2A, "conn-quarantined", qDigest, "security review"); err != nil {
		t.Fatal(err)
	}
	// AccessPolicy-denied connection
	fx.putAgentConn("conn-policy-blocked", cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
		Owner:      sharing.Owner{PrincipalID: bobID},
		Visibility: sharing.VisibilityTenant,
	})
	polRaw, _ := json.Marshal(accesspolicy.Policy{
		ID:     "deny-blocked-agent",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneAgent},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{{
			ID:      "block-secret-agent",
			Planes:  []string{accesspolicy.PlaneAgent},
			When:    `agent.id == "conn-policy-blocked"`,
			Effect:  accesspolicy.EffectDeny,
			Message: "policy restricted",
		}},
	})
	if _, err := fx.store.Put(ctx, resources.Record{
		TenantID: "tenant-a",
		Kind:     accesspolicy.Kind,
		ID:       "deny-blocked-agent",
		Spec:     polRaw,
	}, 0); err != nil {
		t.Fatal(err)
	}
	// Unshared private connection owned by bob (not shared with alice)
	fx.putAgentConn("conn-private-bob", cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
		Owner:      sharing.Owner{PrincipalID: bobID},
		Visibility: sharing.VisibilityPrivate,
	})

	// Admitted shared agent + unshared private shared agent
	agSvc := fx.connected.agentPlexService()
	if _, _, err := agSvc.Create(ctx, sharing.Caller{TenantID: "tenant-a", PrincipalID: bobID, CallerKind: CallerUser}, agentplex.CreateInput{
		ID:         "shared-helper",
		Visibility: sharing.VisibilityTenant,
		Version:    "v1",
		Spec: agentplex.AgentSpec{
			Name:         "Shared Helper",
			Description:  "Admitted shared helper",
			Tags:         map[string]string{"env": "prod"},
			Instructions: "Help carefully",
			Model:        "mock-gpt",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := agSvc.Create(ctx, sharing.Caller{TenantID: "tenant-a", PrincipalID: bobID, CallerKind: CallerUser}, agentplex.CreateInput{
		ID:         "shared-private",
		Visibility: sharing.VisibilityPrivate,
		Version:    "v1",
		Spec: agentplex.AgentSpec{
			Name:         "Private Only",
			Instructions: "Private",
			Model:        "mock-gpt",
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Policy-stripped by AgentRules (separate connection so AccessPoint refs stay unique)
	fx.putAgentConn("conn-admin-only", cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
		Owner:      sharing.Owner{PrincipalID: bobID},
		Visibility: sharing.VisibilityTenant,
	})
	fx.putAP(AccessPoint{
		ID:          "dev-ap",
		CallerKinds: []string{CallerUser},
		Subjects:    AccessPointSubjects{Principals: []string{aliceID}},
		Agents: []AccessPointAgent{
			{Name: "alpha", ConnectionRef: "conn-public"},
			{Name: "quarantined", ConnectionRef: "conn-quarantined"},
			{Name: "blocked", ConnectionRef: "conn-policy-blocked"},
			{Name: "private-bob", ConnectionRef: "conn-private-bob"},
			{Name: "admin-only", ConnectionRef: "conn-admin-only"},
		},
		AgentRules: []toolpolicy.Rule{{
			ID:     "hide-admin-only",
			When:   `tool.name == "admin-only"`,
			Effect: toolpolicy.Deny,
		}},
	})

	// 1. Unauthenticated -> 401
	fx.unauthenticated()
	rec := fx.do(http.MethodGet, "/ap/dev-ap/.well-known/agent.json", "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET agent.json = %d, want 401 (%s)", rec.Code, rec.Body.String())
	}

	// 2. Unadmitted principal (bob) -> 403
	fx.asUser("bob", "", nil, nil)
	rec = fx.do(http.MethodGet, "/ap/dev-ap/.well-known/agent.json", "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unadmitted GET agent.json = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	// 3. Admitted alice -> 200, stripped card, zero secrets
	fx.asUser("alice", "", nil, nil)
	rec = fx.do(http.MethodGet, "/ap/dev-ap/.well-known/agent.json", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("admitted GET agent.json = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	rawBody := rec.Body.String()
	for _, forbidden := range []string{"super-secret", "a2a-cred", fx.upstream.URL, "quarantined", "blocked", "private-bob", "admin-only", "shared-private"} {
		if strings.Contains(rawBody, forbidden) {
			t.Fatalf("AgentCard leaked stripped/secret value %q in: %s", forbidden, rawBody)
		}
	}
	card, err := a2aprotocol.ParseAgentCard(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("ParseAgentCard failed: %v (%s)", err, rawBody)
	}
	if card.URL != "https://gateway.example/ap/dev-ap/a2a" {
		t.Fatalf("card.URL = %q, want https://gateway.example/ap/dev-ap/a2a", card.URL)
	}
	gotIDs := make(map[string]bool)
	for _, s := range card.Skills {
		gotIDs[s.ID] = true
	}
	if !gotIDs["alpha"] || !gotIDs["shared-helper"] || len(gotIDs) != 2 {
		t.Fatalf("unexpected AgentCard skills: %+v", card.Skills)
	}
}

func TestA2AGateway_JSONRPCValidationAndTaskOwnership(t *testing.T) {
	fx := newA2ATestFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var env struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				ID string `json:"id"`
			} `json:"params"`
		}
		_ = json.Unmarshal(body, &env)
		state := "completed"
		if env.Method == a2aprotocol.MethodTasksCancel {
			state = "canceled"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      env.ID,
			"result": map[string]any{
				"id": env.Params.ID,
				"status": map[string]any{
					"state": state,
				},
			},
		})
	})

	aliceID := auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	bobID := auth.CanonicalPrincipalID(apIssuer, "people", "bob")

	fx.putAgentConn("conn-alpha", cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
		Owner:      sharing.Owner{PrincipalID: aliceID},
		Visibility: sharing.VisibilityTenant,
	})
	fx.putAgentConn("conn-beta", cloudagents.ProviderA2A, fx.upstream.URL+"/beta", &AgentConnectionACL{
		Owner:      sharing.Owner{PrincipalID: aliceID},
		Visibility: sharing.VisibilityTenant,
	})
	fx.putAP(AccessPoint{
		ID:          "ap-main",
		CallerKinds: []string{CallerUser, CallerAgent},
		Subjects:    AccessPointSubjects{Principals: []string{aliceID, bobID}},
		Agents: []AccessPointAgent{
			{Name: "alpha", ConnectionRef: "conn-alpha"},
			{Name: "beta", ConnectionRef: "conn-beta"},
		},
	})

	fx.asUser("alice", "", nil, nil, "a2a:agent:conn-alpha:*", "a2a:agent:conn-beta:*")

	// Reject batch & invalid JSON-RPC methods & missing task_id on tasks/get
	for _, tc := range []struct {
		name string
		body string
	}{
		{"batch", `[{"jsonrpc":"2.0","id":1,"method":"tasks/send"}]`},
		{"unknown-method", `{"jsonrpc":"2.0","id":1,"method":"foo/bar"}`},
		{"missing-task-id-get", `{"jsonrpc":"2.0","id":1,"method":"tasks/get","params":{}}`},
		{"bad-version", `{"jsonrpc":"1.0","id":1,"method":"tasks/send","params":{"id":"t1"}}`},
	} {
		rec := fx.do(http.MethodPost, "/ap/ap-main/a2a/alpha", tc.body)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400 (%s)", tc.name, rec.Code, rec.Body.String())
		}
	}

	// 1. Alice sends task-1
	rec := fx.do(http.MethodPost, "/ap/ap-main/a2a/alpha", `{"jsonrpc":"2.0","id":"req-1","method":"tasks/send","params":{"id":"task-1","message":{"role":"user","parts":[{"text":"hi"}]}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("alice tasks/send = %d (%s)", rec.Code, rec.Body.String())
	}
	if fx.calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", fx.calls.Load())
	}

	// 2. Bob tries to steal task-1 via tasks/send and tasks/get -> 403 TASK_FORBIDDEN before upstream call!
	fx.asUser("bob", "", nil, nil, "a2a:agent:conn-alpha:*")
	for _, method := range []string{"tasks/send", "tasks/get", "tasks/cancel"} {
		rec = fx.do(http.MethodPost, "/ap/ap-main/a2a/alpha", `{"jsonrpc":"2.0","id":"req-2","method":"`+method+`","params":{"id":"task-1"}}`)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("bob %s task-1 = %d, want 403 (%s)", method, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "TASK_FORBIDDEN") {
			t.Fatalf("expected TASK_FORBIDDEN error code, got %s", rec.Body.String())
		}
	}
	if fx.calls.Load() != 1 {
		t.Fatalf("upstream was called on forbidden task steal attempt! calls=%d", fx.calls.Load())
	}

	// 3. Alice with different ActorID trying to hijack task-1 -> 403 TASK_FORBIDDEN
	fx.asUser("alice", "rogue-actor", nil, nil, "a2a:agent:conn-alpha:*")
	rec = fx.do(http.MethodPost, "/ap/ap-main/a2a/alpha", `{"jsonrpc":"2.0","id":"req-3","method":"tasks/get","params":{"id":"task-1"}}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("different actor tasks/get = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	// 4. The same ID at another agent is another task, which alice has not started -> 404 TASK_NOT_FOUND
	fx.asUser("alice", "", nil, nil, "a2a:agent:conn-alpha:*", "a2a:agent:conn-beta:*")
	rec = fx.do(http.MethodPost, "/ap/ap-main/a2a/beta", `{"jsonrpc":"2.0","id":"req-4","method":"tasks/get","params":{"id":"task-1"}}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("wrong connection tasks/get = %d, want 404 (%s)", rec.Code, rec.Body.String())
	}

	// 5. Non-existent task -> 404 TASK_NOT_FOUND
	rec = fx.do(http.MethodPost, "/ap/ap-main/a2a/alpha", `{"jsonrpc":"2.0","id":"req-5","method":"tasks/get","params":{"id":"task-missing"}}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing task tasks/get = %d, want 404 (%s)", rec.Code, rec.Body.String())
	}

	// 6. Owner Alice calls tasks/get and tasks/cancel -> 200
	rec = fx.do(http.MethodPost, "/ap/ap-main/a2a/alpha", `{"jsonrpc":"2.0","id":"req-6","method":"tasks/get","params":{"id":"task-1"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner tasks/get = %d (%s)", rec.Code, rec.Body.String())
	}
	rec = fx.do(http.MethodPost, "/ap/ap-main/a2a/alpha", `{"jsonrpc":"2.0","id":"req-7","method":"tasks/cancel","params":{"id":"task-1"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("owner tasks/cancel = %d (%s)", rec.Code, rec.Body.String())
	}

	// 7. A task keeps its owner however old it is
	fx.advance(25 * time.Hour)
	for user, want := range map[string]int{"alice": http.StatusOK, "bob": http.StatusForbidden} {
		fx.asUser(user, "", nil, nil, "a2a:agent:conn-alpha:*")
		rec = fx.do(http.MethodPost, "/ap/ap-main/a2a/alpha", `{"jsonrpc":"2.0","id":"req-8","method":"tasks/get","params":{"id":"task-1"}}`)
		if rec.Code != want {
			t.Fatalf("%s's tasks/get a day later = %d, want %d (%s)", user, rec.Code, want, rec.Body.String())
		}
	}

	// Verify content-free policy alerts & PlaneA2A ledger records
	evs := fx.alerts.Events()
	if len(evs) == 0 {
		t.Fatal("expected content-free task_forbidden alert")
	}
	for _, ev := range evs {
		if err := ev.ValidateContentFree(); err != nil {
			t.Fatalf("alert not content-free: %v (%+v)", err, ev)
		}
	}

	page, err := fx.ledger.List(context.Background(), "tenant-a", usageledger.Query{Filter: usageledger.Filter{Plane: usageledger.PlaneA2A}})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) < 3 {
		t.Fatalf("expected >= 3 PlaneA2A usage records, got %d", len(page.Records))
	}
	for _, r := range page.Records {
		if r.Plane != usageledger.PlaneA2A || r.AccessPointID != "ap-main" {
			t.Fatalf("unexpected ledger record: %+v", r)
		}
	}
}

func TestA2AGateway_StreamingSSEBoundsAndDelegatedOAuthPrincipal(t *testing.T) {
	var streamMode atomic.Value
	streamMode.Store("valid")

	fx := newA2ATestFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch streamMode.Load().(string) {
		case "valid":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":\"s-1\",\"result\":{\"id\":\"task-sse-1\",\"status\":{\"state\":\"working\"}}}\n\n"))
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":\"s-1\",\"result\":{\"id\":\"task-sse-1\",\"status\":{\"state\":\"completed\"},\"final\":true}}\n\n"))
		case "too-many-events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			for i := 0; i < 5; i++ {
				_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":\"s-2\",\"result\":{\"id\":\"task-sse-2\",\"status\":{\"state\":\"working\"}}}\n\n"))
			}
		case "no-terminal":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"id\":\"s-3\",\"result\":{\"id\":\"task-sse-3\",\"status\":{\"state\":\"working\"}}}\n\n"))
		case "hang":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		}
	})
	fx.gateway.deps.MaxStreamEvents = 3
	fx.gateway.deps.MaxStreamDuration = 40 * time.Millisecond

	var observedTenant, observedPrincipal string
	var observedOK bool
	origToken := fx.gateway.deps.Token
	fx.gateway.deps.Token = func(ctx context.Context, tenant, ref string) (string, error) {
		observedTenant, observedPrincipal, observedOK = connections.DelegatedPrincipalFromContext(ctx)
		return origToken(ctx, tenant, ref)
	}

	aliceID := auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	fx.putAgentConn("conn-sse", cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
		Owner:      sharing.Owner{PrincipalID: aliceID},
		Visibility: sharing.VisibilityTenant,
	})
	fx.putAP(AccessPoint{
		ID:          "ap-sse",
		CallerKinds: []string{CallerUser},
		Subjects:    AccessPointSubjects{Principals: []string{aliceID}},
		Agents:      []AccessPointAgent{{Name: "streamer", ConnectionRef: "conn-sse"}},
	})
	fx.asUser("alice", "", nil, nil, "a2a:agent:conn-sse:*")

	// Valid bounded SSE + delegated OAuth principal propagation check
	rec := fx.do(http.MethodPost, "/ap/ap-sse/a2a/streamer", `{"jsonrpc":"2.0","id":"s-1","method":"tasks/sendSubscribe","params":{"id":"task-sse-1","message":{"role":"user","parts":[{"text":"stream"}]}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid SSE = %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", rec.Header().Get("Content-Type"))
	}
	if !observedOK || observedTenant != "tenant-a" || observedPrincipal != aliceID {
		t.Fatalf("delegated principal mismatch: ok=%v tenant=%q principal=%q want (%q,%q)", observedOK, observedTenant, observedPrincipal, "tenant-a", aliceID)
	}
	if err := a2aprotocol.ValidateTaskStreamContext(context.Background(), bytes.NewReader(rec.Body.Bytes()), a2aprotocol.StreamOptions{
		MaxBytes: 1 << 20, MaxEvents: 10, MaxDuration: time.Second, RequestID: json.RawMessage(`"s-1"`),
	}); err != nil {
		t.Fatalf("returned SSE failed ValidateTaskStreamContext: %v", err)
	}

	// Exceeding MaxStreamEvents -> 502 A2A_STREAM_INVALID
	streamMode.Store("too-many-events")
	rec = fx.do(http.MethodPost, "/ap/ap-sse/a2a/streamer", `{"jsonrpc":"2.0","id":"s-2","method":"tasks/sendSubscribe","params":{"id":"task-sse-2"}}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("too-many-events = %d, want 502 (%s)", rec.Code, rec.Body.String())
	}

	// Missing terminal event -> 502 A2A_STREAM_INVALID
	streamMode.Store("no-terminal")
	rec = fx.do(http.MethodPost, "/ap/ap-sse/a2a/streamer", `{"jsonrpc":"2.0","id":"s-3","method":"tasks/sendSubscribe","params":{"id":"task-sse-3"}}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("no-terminal = %d, want 502 (%s)", rec.Code, rec.Body.String())
	}

	// Hanging upstream -> deterministic MaxStreamDuration timeout -> 504 UPSTREAM_TIMEOUT (zero time.Sleep)
	streamMode.Store("hang")
	rec = fx.do(http.MethodPost, "/ap/ap-sse/a2a/streamer", `{"jsonrpc":"2.0","id":"s-4","method":"tasks/sendSubscribe","params":{"id":"task-sse-4"}}`)
	if rec.Code != http.StatusGatewayTimeout || !strings.Contains(rec.Body.String(), "UPSTREAM_TIMEOUT") {
		t.Fatalf("hang stream = %d, want 504 UPSTREAM_TIMEOUT (%s)", rec.Code, rec.Body.String())
	}
}

func TestA2AGateway_SharedAgentExecutionAndNonA2AProviderRejected(t *testing.T) {
	fx := newA2ATestFixture(t, nil)
	ctx := context.Background()
	aliceID := auth.CanonicalPrincipalID(apIssuer, "people", "alice")

	// Non-A2A connection must fail closed on /a2a/{agent}
	nonA2ARaw, _ := json.Marshal(cloudagents.Connection{
		ID:             "conn-vertex",
		TenantID:       "tenant-a",
		Provider:       cloudagents.GoogleRuntime,
		Endpoint:       fx.upstream.URL,
		ResourceID:     "projects/demo/locations/us-central1/reasoningEngines/re-1",
		IdentityRef:    "a2a-cred",
		GovernanceMode: "invocation",
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: agentplex.KindAgentConnection, ID: "conn-vertex", Spec: nonA2ARaw}, 0); err != nil {
		t.Fatal(err)
	}
	nonA2AACL, _ := json.Marshal(AgentConnectionACL{
		ConnectionID: "conn-vertex",
		TenantID:     "tenant-a",
		Owner:        sharing.Owner{PrincipalID: aliceID},
		Visibility:   sharing.VisibilityTenant,
	})
	if _, err := fx.store.Put(ctx, resources.Record{TenantID: "tenant-a", Kind: KindAgentConnectionACL, ID: "conn-vertex", Spec: nonA2AACL}, 0); err != nil {
		t.Fatal(err)
	}

	// Shared agent that needs zero real upstream call if execution handler succeeds,
	// so stub ExecuteSharedAgent to verify end-to-end A2A wrapper + task ownership + SSE.
	agSvc := fx.connected.agentPlexService()
	if _, _, err := agSvc.Create(ctx, sharing.Caller{TenantID: "tenant-a", PrincipalID: aliceID, CallerKind: CallerUser}, agentplex.CreateInput{
		ID:         "shared-a2a",
		Visibility: sharing.VisibilityTenant,
		Version:    "v1",
		Spec:       agentplex.AgentSpec{Name: "Shared A2A Agent", Instructions: "Answer concisely", Model: "mock-gpt"},
	}); err != nil {
		t.Fatal(err)
	}
	fx.gateway.deps.ExecuteSharedAgent = func(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, agentID string, rawBody []byte, ap *AccessPoint, call *accessPointCall) {
		JSON(w, http.StatusOK, map[string]any{"agent_id": agentID, "reply": "shared-ok"})
	}

	fx.putAP(AccessPoint{
		ID:          "ap-mix",
		CallerKinds: []string{CallerUser},
		Subjects:    AccessPointSubjects{Principals: []string{aliceID}},
		Agents:      []AccessPointAgent{{Name: "vertex", ConnectionRef: "conn-vertex"}},
	})
	fx.asUser("alice", "", nil, nil, "a2a:agent:conn-vertex:*")

	// Non-A2A connection rejected fail closed without touching upstream
	rec := fx.do(http.MethodPost, "/ap/ap-mix/a2a/vertex", `{"jsonrpc":"2.0","id":"1","method":"tasks/send","params":{"id":"t1"}}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_AGENT_PROVIDER") {
		t.Fatalf("non-a2a connection = %d (%s)", rec.Code, rec.Body.String())
	}
	if fx.calls.Load() != 0 {
		t.Fatalf("expected 0 upstream calls on non-a2a connection, got %d", fx.calls.Load())
	}

	// Shared agent unary + streaming + tasks/get + steal rejection
	rec = fx.do(http.MethodPost, "/ap/ap-mix/a2a/shared-a2a", `{"jsonrpc":"2.0","id":"sh-1","method":"tasks/send","params":{"id":"task-sh-1","message":{"role":"user","parts":[{"text":"hello"}]}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("shared agent send = %d (%s)", rec.Code, rec.Body.String())
	}
	rec = fx.do(http.MethodPost, "/ap/ap-mix/a2a/shared-a2a", `{"jsonrpc":"2.0","id":"sh-2","method":"tasks/sendSubscribe","params":{"id":"task-sh-2","message":{"role":"user","parts":[{"text":"stream"}]}}}`)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("shared agent sendSubscribe = %d ct=%q (%s)", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if err := a2aprotocol.ValidateTaskStreamContext(context.Background(), bytes.NewReader(rec.Body.Bytes()), a2aprotocol.StreamOptions{
		MaxBytes: 1 << 20, MaxEvents: 4, MaxDuration: time.Second, RequestID: json.RawMessage(`"sh-2"`),
	}); err != nil {
		t.Fatalf("shared agent SSE failed validation: %v", err)
	}
}

// An agent that answers in one piece may work longer than the limit Runtime.HTTP
// puts on a whole call.
func TestA2AUnaryLongerThanRequestLimit(t *testing.T) {
	var fx *a2aTestFixture
	fx = newA2ATestFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/never" {
			<-r.Context().Done()
			return
		}
		// This call starts after the gateway's and lasts as long as the request
		// limit allows, so the agent answers when that limit is over for both.
		if resp, err := fx.connected.Runtime.HTTP.Get(fx.upstream.URL + "/never"); err == nil {
			resp.Body.Close()
			t.Error("the request limit did not end the call")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":"req-1","result":{"id":"task-1","status":{"state":"completed"}}}`))
	})
	cfg := fx.connected.Runtime.Config
	cfg.Network.RequestTimeout = 50 * time.Millisecond
	rt, err := connections.New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	fx.connected.Runtime, fx.gateway.deps.Runtime = rt, rt

	aliceID := auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	fx.putAgentConn("conn-slow", cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
		Owner:      sharing.Owner{PrincipalID: aliceID},
		Visibility: sharing.VisibilityTenant,
	})
	fx.putAP(AccessPoint{
		ID:          "ap-slow",
		CallerKinds: []string{CallerUser},
		Subjects:    AccessPointSubjects{Principals: []string{aliceID}},
		Agents:      []AccessPointAgent{{Name: "slow", ConnectionRef: "conn-slow"}},
	})
	fx.asUser("alice", "", nil, nil, "a2a:agent:conn-slow:*")

	rec := fx.do(http.MethodPost, "/ap/ap-slow/a2a/slow", `{"jsonrpc":"2.0","id":"req-1","method":"tasks/send","params":{"id":"task-1","message":{"role":"user","parts":[{"text":"think"}]}}}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"completed"`) {
		t.Fatalf("tasks/send = %d (%s)", rec.Code, rec.Body.String())
	}
}
