package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

func enforcementRequest(f *apFixture, method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	ctx := context.WithValue(r.Context(), keyWIFIdentity, f.identity)
	ctx = context.WithValue(ctx, keyWIFAccess, f.access)
	ctx = context.WithValue(ctx, keyRequestID, "enforced-request")
	return r.WithContext(ctx)
}

func TestRequiredAccessPointBlocksEveryDirectExecutionTransport(t *testing.T) {
	f := newAPFixture(t)
	router := chi.NewRouter()
	router.Handle("/api/v1/llm/native/{id}/*", http.HandlerFunc(f.h.NativeModel))
	router.Handle("/api/v1/llm/gateway/{id}/*", http.HandlerFunc(f.h.ClientGateway))
	router.Post("/api/v1/mcp/connections/{id}/invoke", f.h.NativeTool)
	router.Post("/api/v1/a2a/connections/{id}/invoke", f.h.InvokeAgent)
	router.Post("/api/v1/a2a/shared/{id}/invoke", f.h.InvokeSharedAgent)
	const native = "/api/v1/llm/native/genai/v1/projects/project/locations/global/publishers/google/models/gemini-2.5-pro:generateContent"
	const body = `{"contents":[{"parts":[{"text":"hello"}]}]}`
	// The default remains compatible. This valid, authorized request reaches
	// the upstream before the operator selects the mandatory-AP mode.
	w := httptest.NewRecorder()
	router.ServeHTTP(w, enforcementRequest(f, http.MethodPost, native, body))
	if w.Code != http.StatusOK || len(f.upstreamCalls()) != 1 {
		t.Fatalf("default direct execution failed: %d %s", w.Code, w.Body.String())
	}
	f.h.RequireAccessPoint = true
	tests := []struct{ name, method, path, body string }{
		{"native unary", http.MethodPost, native, body},
		{"native streaming", http.MethodPost, strings.Replace(native, ":generateContent", ":streamGenerateContent", 1), body},
		{"client facade", http.MethodPost, "/api/v1/llm/gateway/genai/v1beta/models/gemini-2.5-pro:generateContent", body},
		{"realtime upgrade", http.MethodGet, "/api/v1/llm/native/genai/v1/realtime?model=gemini-2.5-pro", ""},
		{"responses upgrade", http.MethodGet, "/api/v1/llm/gateway/genai/v1/responses", ""},
		{"batch submission", http.MethodPost, "/api/v1/llm/native/genai/v1/batches", `{}`},
		{"batch polling", http.MethodGet, "/api/v1/llm/native/genai/v1/batches/batch-1", ""},
		{"batch cancellation", http.MethodPost, "/api/v1/llm/gateway/genai/v1/batches/batch-1/cancel", `{}`},
		{"file upload", http.MethodPost, "/api/v1/llm/native/genai/v1/files", "upload"},
		{"async provider operation", http.MethodGet, "/api/v1/llm/native/genai/v1/operations/job-1", ""},
		{"tool call", http.MethodPost, "/api/v1/mcp/connections/github/invoke", managedToolBody},
		{"tool listing", http.MethodPost, "/api/v1/mcp/connections/github/invoke", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`},
		{"connected agent", http.MethodPost, "/api/v1/a2a/connections/agent/invoke", `{}`},
		{"shared agent", http.MethodPost, "/api/v1/a2a/shared/agent/invoke?access_point=ide", `{"access_point_id":"ide"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := enforcementRequest(f, tc.method, tc.path, tc.body)
			// None of these client-controlled labels establishes admission.
			r.Header.Set("X-Aiplex-Access-Point", "ide")
			r.Header.Set("X-Aiplex-Access-Point-ID", "ide")
			r.Header.Set("X-Forwarded-Uri", "/ap/ide/v1beta/models/gemini-pro:generateContent")
			if tc.method == http.MethodGet {
				r.Header.Set("Connection", "Upgrade")
				r.Header.Set("Upgrade", "websocket")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "ACCESS_POINT_REQUIRED") {
				t.Fatalf("direct execution not refused at admission: %d %s", w.Code, w.Body.String())
			}
			if len(f.upstreamCalls()) != 1 {
				t.Fatal("refused execution reached the upstream")
			}
		})
	}
}

func TestRequiredAccessPointAllowsAdmittedModelsAndTools(t *testing.T) {
	f := newAPFixture(t)
	f.h.RequireAccessPoint = true
	for _, tc := range []struct{ path, body string }{
		{"/ap/ide/v1beta/models/gemini-pro:generateContent", `{"contents":[{"parts":[{"text":"hello"}]}]}`},
		{"/ap/ide/v1beta/models/gemini-pro:streamGenerateContent", `{"contents":[{"parts":[{"text":"hello"}]}]}`},
		{"/ap/ide/mcp/github", managedToolBody},
	} {
		w := f.do(http.MethodPost, tc.path, tc.body, "Content-Type", "application/json")
		if w.Code != http.StatusOK {
			t.Fatalf("admitted request failed: %s: %d %s", tc.path, w.Code, w.Body.String())
		}
	}
	if len(f.upstreamCalls()) != 3 {
		t.Fatalf("expected three admitted executions, got %d", len(f.upstreamCalls()))
	}
	// Listing saved control-plane resources remains available; the switch
	// closes execution entry points, not administrative discovery.
	if w := f.do(http.MethodGet, "/api/v1/access-points/ide", ""); w.Code != http.StatusOK {
		t.Fatalf("read-only access-point configuration blocked: %d %s", w.Code, w.Body.String())
	}
}

func TestRequiredAccessPointPreservesAdmittedWebSocketSession(t *testing.T) {
	f := newAPFixture(t)
	addProviderAccessPointSurfaces(t, f)
	f.h.RequireAccessPoint = true
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		f.router.ServeHTTP(w, r)
	}))
	defer server.Close()
	conn, response, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ap/prov/v1/realtime?model=voice", nil)
	if err != nil {
		t.Fatalf("admitted WebSocket failed: response=%v error=%v", response, err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	events := 0
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			break
		}
		events++
	}
	if events != 2 || len(f.upstreamCalls()) != 1 {
		t.Fatalf("admitted session did not relay native frames: events=%d calls=%d", events, len(f.upstreamCalls()))
	}
	_ = conn.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("session did not clean up")
	}
}

func TestRequiredAccessPointPreservesNestedSharedAgentModelCall(t *testing.T) {
	env := newSharingTrustEnv(t)
	env.h.RequireAccessPoint = true
	env.putAccessPoint(AccessPoint{
		ID: "agents", CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})
	env.asUser("alice", nil, nil, "llm:surface:openai-surf:*", "llm:model:mock-gpt")
	w := env.do(http.MethodPost, "/ap/agents/agents/shared", `{"id":"reviewer","version":"v1","visibility":"private","spec":{"name":"Reviewer","instructions":"Review code.","model":"mock-gpt"}}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create shared agent: %d %s", w.Code, w.Body.String())
	}
	w = env.do(http.MethodPost, "/ap/agents/agents/reviewer/invoke", `{"input":"Review this change."}`)
	if w.Code != http.StatusOK || len(env.mockLLM.Requests()) != 1 {
		t.Fatalf("nested model invocation lost admission: %d %s", w.Code, w.Body.String())
	}
	w = env.do(http.MethodPost, "/api/v1/a2a/shared/reviewer/invoke?access_point=agents", `{"input":"Review this change."}`)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "ACCESS_POINT_REQUIRED") || len(env.mockLLM.Requests()) != 1 {
		t.Fatalf("direct shared agent synthesized AP admission: %d %s", w.Code, w.Body.String())
	}
}

func TestAccessPointExecutionProofIsCallerTenantAndRevisionBound(t *testing.T) {
	f := newAPFixture(t)
	f.h.RequireAccessPoint = true
	r := enforcementRequest(f, http.MethodPost, "/ap/ide/v1beta/models/gemini-pro:generateContent", "")
	route := chi.NewRouteContext()
	route.URLParams.Add("apid", "ide")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route))
	w := httptest.NewRecorder()
	tenant, _, call, ok := f.h.accessPointGate(w, r, Error)
	if !ok {
		t.Fatalf("gate failed: %d %s", w.Code, w.Body.String())
	}
	delegated := delegateRequest(r, call, "/api/v1/llm/native/genai/anything", "genai", nil)
	if err := f.h.accessPointExecutionAdmission(delegated, tenant); err != nil {
		t.Fatal(err)
	}
	// Delegated request contexts retain the proof when cancellation is detached
	// for cleanup. There is no header or URL round-trip that reconstructs it.
	ctx, cancel := context.WithCancel(delegated.Context())
	cancel()
	if err := f.h.accessPointExecutionAdmission(delegated.WithContext(context.WithoutCancel(ctx)), tenant); err != nil {
		t.Fatalf("derived context lost admission: %v", err)
	}
	for _, tc := range []struct {
		name   string
		req    *http.Request
		tenant string
	}{
		{"different tenant", delegated, "other"},
		{"different principal", delegated.WithContext(context.WithValue(delegated.Context(), keyWIFIdentity, apUser("mallory"))), tenant},
		{"different actor", delegated.WithContext(context.WithValue(delegated.Context(), keyWIFIdentity, &models.WIFIdentity{PrincipalID: f.identity.PrincipalID, ActorID: "actor:other"})), tenant},
		{"attribution without admission", delegated.WithContext(withAccessPointCall(delegated.Context(), &accessPointCall{ID: "ide", Revision: call.Revision, recheck: call.recheck})), tenant},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := f.h.accessPointExecutionAdmission(tc.req, tc.tenant); err == nil {
				t.Fatal("unbound admission was accepted")
			}
		})
	}
	record, err := f.store.Get(context.Background(), tenant, AccessPointKind, "ide")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Put(context.Background(), record, record.Revision); err != nil {
		t.Fatal(err)
	}
	if err := f.h.accessPointExecutionAdmission(delegated, tenant); err == nil {
		t.Fatal("admission survived a changed saved access point")
	}
}
