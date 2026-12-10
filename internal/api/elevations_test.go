package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/elevation"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type elevationAlertSink struct {
	events []alerts.Event
}

func (s *elevationAlertSink) Enqueue(ev alerts.Event) bool {
	s.events = append(s.events, ev)
	return true
}

func TestJITStepUpApprovalLifecycleModelsAndTools(t *testing.T) {
	store := resources.NewMemoryStore()
	elevStore := elevation.NewStore(store)
	ledger := usageledger.NewMemoryStore()
	recorder := usageledger.NewRecorder(ledger)
	alertSink := &elevationAlertSink{}

	// Upstream mock LLM + mock MCP servers.
	llmUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`))
	}))
	defer llmUp.Close()

	mcpUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req["id"], "result": map[string]any{"content": []map[string]any{{"type": "text", "text": "transferred"}}}})
		_, _ = w.Write(resp)
	}))
	defer mcpUp.Close()

	t.Setenv("ELEV_TEST_HOST_CREDENTIAL", "test-upstream-token")
	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{llmUp.URL, mcpUp.URL},
			AllowLoopback:  true,
		},
		Identities: []connections.Identity{{
			ID:             "host",
			TenantID:       "acme",
			Type:           "bearer-env",
			TokenEnv:       "ELEV_TEST_HOST_CREDENTIAL",
			AllowedOrigins: []string{llmUp.URL, mcpUp.URL},
		}},
	}, nil)
	if err != nil {
		t.Fatalf("connections.New: %v", err)
	}
	tenantFn := func(r *http.Request) (string, error) { return "acme", nil }
	h := NewConnectedHandler(store, rt, tenantFn, nil, true)
	h.EnabledModules = map[string]bool{"llmplex": true, "mcplex": true}
	h.Elevations = elevStore
	h.Alerts = alertSink
	h.Ledger = recorder
	h.PublicURL = "https://aiplex.example.com"

	// Seed LLM surface and MCP tool connection in resources store.
	ops, err := modelapi.SelectOperations("openai.chat-completions")
	if err != nil {
		t.Fatalf("SelectOperations: %v", err)
	}
	surfSpec, err := json.Marshal(ModelConnection{
		Surface: modelapi.Surface{
			ID:         "prod-llm",
			Protocol:   clientplex.OpenAIChat,
			APIVersion: "v1",
			Project:    "project",
			Location:   "global",
			Publisher:  "google",
			Endpoint:   "openapi",
			Origin:     llmUp.URL,
			Models:     []string{"gpt-4o"},
			Operations: ops,
		},
		IdentityRef: "host",
	})
	if err != nil {
		t.Fatalf("marshal model surface: %v", err)
	}
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: "model-surface", ID: "prod-llm", Spec: surfSpec}, 0); err != nil {
		t.Fatalf("put model surface: %v", err)
	}
	toolSpec, err := json.Marshal(ToolConnection{
		ID:          "bank-mcp",
		ResourceURL: mcpUp.URL,
		Execution: &toolexec.Connection{
			ID:              "bank-mcp",
			Endpoint:        mcpUp.URL,
			IdentityRef:     "host",
			AllowedTools:    []string{"wire_transfer"},
			ProtocolVersion: "2025-06-18",
			Mode:            toolexec.StatelessJSON,
		},
	})
	if err != nil {
		t.Fatalf("marshal tool connection: %v", err)
	}
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: "tool-connection", ID: "bank-mcp", Spec: toolSpec}, 0); err != nil {
		t.Fatalf("put tool connection: %v", err)
	}
	apSpec, _ := json.Marshal(map[string]any{
		"id":           "local",
		"caller_kinds": []string{"user", "agent", "client"},
		"subjects":     map[string]any{},
		"models":       []map[string]any{{"name": "gpt-4o", "surface_ref": "prod-llm", "native_model": "gpt-4o"}},
		"tools":        []map[string]any{{"connection_ref": "bank-mcp"}},
	})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: AccessPointKind, ID: "local", Spec: apSpec}, 0); err != nil {
		t.Fatalf("put access point: %v", err)
	}

	// Seed access policy with require_approval on both gpt-4o and high-value wire_transfer.
	polSpec, _ := json.Marshal(accesspolicy.Policy{
		ID:     "stepup-policy",
		Mode:   accesspolicy.ModeEnforce,
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel, accesspolicy.PlaneTool},
		Rules: []accesspolicy.Rule{
			{
				ID:     "model-stepup",
				Planes: []string{accesspolicy.PlaneModel},
				Effect: accesspolicy.EffectRequireApproval,
				When:   `model.id == "gpt-4o"`,
				Approval: &accesspolicy.ApprovalSpec{
					ApproverRoles:        []string{string(models.RoleAdmin)},
					RequireJustification: true,
					TTLSeconds:           300,
					MaxUses:              1,
				},
			},
			{
				ID:     "wire-stepup",
				Planes: []string{accesspolicy.PlaneTool},
				Effect: accesspolicy.EffectRequireApproval,
				When:   `tool.name == "wire_transfer" && args.amount > 100`,
				Approval: &accesspolicy.ApprovalSpec{
					ApproverRoles:        []string{string(models.RoleAdmin)},
					RequireJustification: true,
					TTLSeconds:           300,
					MaxUses:              1,
				},
			},
		},
	})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "acme", Kind: AccessPolicyKind, ID: "stepup-policy", Spec: polSpec}, 0); err != nil {
		t.Fatalf("put policy: %v", err)
	}

	elevH := NewElevationHandler(elevStore, tenantFn, alertSink, h.PublicURL, false)
	withCaller := func(principal string, roles []models.IAMRole, next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := &models.WIFIdentity{PrincipalID: principal}
			acc := &models.ResolvedAccess{
				Identity: *id,
				Roles:    roles,
				Scopes: []string{
					"mcp:tools:wire_transfer",
					"llm:surface:prod-llm:openai.chat-completions",
					"llm:model:gpt-4o",
				},
			}
			ctx := context.WithValue(context.WithValue(r.Context(), keyWIFIdentity, id), keyWIFAccess, acc)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	aliceWrap := func(next http.HandlerFunc) http.Handler {
		return withCaller("alice@acme.test", nil, next)
	}
	adminWrap := func(next http.HandlerFunc) http.Handler {
		return withCaller("sec-admin@acme.test", []models.IAMRole{models.RoleAdmin}, next)
	}

	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/approvals", aliceWrap(elevH.List).ServeHTTP)
		r.Get("/approvals/{id}", aliceWrap(elevH.Get).ServeHTTP)
		r.Post("/approvals/{id}/approve", adminWrap(elevH.Approve).ServeHTTP)
		r.Post("/approvals/{id}/self-approve", aliceWrap(elevH.Approve).ServeHTTP)
		r.Post("/approvals/{id}/deny", adminWrap(elevH.Deny).ServeHTTP)
		r.Post("/approvals/{id}/revoke", adminWrap(elevH.Revoke).ServeHTTP)
	})
	r.Group(func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return withCaller("alice@acme.test", nil, next)
		})
		h.MountAccessPointEndpoints(r)
	})

	// 1. Call MCP wire_transfer amount=500 -> blocked with 403 APPROVAL_REQUIRED & RFC 9470 challenge.
	mcpBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"bank-mcp__wire_transfer","arguments":{"amount":500,"to":"acct-9"}}}`
	mcpReq := httptest.NewRequest(http.MethodPost, "/ap/local/mcp", strings.NewReader(mcpBody))
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpRec := httptest.NewRecorder()
	r.ServeHTTP(mcpRec, mcpReq)
	if mcpRec.Code != http.StatusOK && mcpRec.Code != http.StatusForbidden {
		t.Fatalf("unexpected HTTP code %d body=%s", mcpRec.Code, mcpRec.Body.String())
	}
	elevID := mcpRec.Header().Get(elevationHeaderID)
	wwwAuth := mcpRec.Header().Get("WWW-Authenticate")
	if elevID == "" || !strings.Contains(wwwAuth, `error="insufficient_approval"`) {
		t.Fatalf("missing RFC 9470 challenge headers: elevID=%q wwwAuth=%q body=%s", elevID, wwwAuth, mcpRec.Body.String())
	}

	// Verify approval.required alert was queued.
	if len(alertSink.events) == 0 || alertSink.events[0].Type != alerts.EventApprovalRequired {
		t.Fatalf("expected %s alert, got %+v", alerts.EventApprovalRequired, alertSink.events)
	}

	// 2. Self-approval must fail with 403 FORBIDDEN even if Alice tries.
	selfRec := httptest.NewRecorder()
	r.ServeHTTP(selfRec, httptest.NewRequest(http.MethodPost, "/api/v1/approvals/"+elevID+"/self-approve", strings.NewReader(`{"reason":"please"}`)))
	if selfRec.Code != http.StatusForbidden {
		t.Fatalf("self-approve = %d, want 403 body=%s", selfRec.Code, selfRec.Body.String())
	}

	// 3. Approve without justification must fail with 400.
	noJustRec := httptest.NewRecorder()
	r.ServeHTTP(noJustRec, httptest.NewRequest(http.MethodPost, "/api/v1/approvals/"+elevID+"/approve", strings.NewReader(`{}`)))
	if noJustRec.Code != http.StatusBadRequest {
		t.Fatalf("approve without justification = %d, want 400 body=%s", noJustRec.Code, noJustRec.Body.String())
	}

	// 4. Security admin approves with justification.
	appRec := httptest.NewRecorder()
	r.ServeHTTP(appRec, httptest.NewRequest(http.MethodPost, "/api/v1/approvals/"+elevID+"/approve", strings.NewReader(`{"reason":"verified ticket INC-42"}`)))
	if appRec.Code != http.StatusOK {
		t.Fatalf("admin approve = %d, want 200 body=%s", appRec.Code, appRec.Body.String())
	}
	if len(alertSink.events) < 2 || alertSink.events[1].Type != alerts.EventApprovalDecided {
		t.Fatalf("expected %s alert, got %+v", alerts.EventApprovalDecided, alertSink.events)
	}

	// 5. Args-tampering replay with amount=9999 using the same elevID must fail closed!
	tamperedBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"bank-mcp__wire_transfer","arguments":{"amount":9999,"to":"acct-9"}}}`
	tamperedReq := httptest.NewRequest(http.MethodPost, "/ap/local/mcp", strings.NewReader(tamperedBody))
	tamperedReq.Header.Set("Content-Type", "application/json")
	tamperedReq.Header.Set(elevationHeaderID, elevID)
	tamperedRec := httptest.NewRecorder()
	r.ServeHTTP(tamperedRec, tamperedReq)
	if !strings.Contains(tamperedRec.Body.String(), "does not match") && !strings.Contains(tamperedRec.Body.String(), "approval_invalid") {
		t.Fatalf("tampered args replay succeeded or wrong error: status=%d body=%s", tamperedRec.Code, tamperedRec.Body.String())
	}

	// 6. Exact matching replay (with key order flipped to test canonical args digest!) must succeed!
	reorderedBody := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"bank-mcp__wire_transfer","arguments":{"to":"acct-9","amount":500}}}`
	replayReq := httptest.NewRequest(http.MethodPost, "/ap/local/mcp", strings.NewReader(reorderedBody))
	replayReq.Header.Set("Content-Type", "application/json")
	replayReq.Header.Set(elevationHeaderID, elevID)
	replayRec := httptest.NewRecorder()
	r.ServeHTTP(replayRec, replayReq)
	if replayRec.Code != http.StatusOK || !strings.Contains(replayRec.Body.String(), "transferred") {
		t.Fatalf("valid step-up replay failed: status=%d body=%s", replayRec.Code, replayRec.Body.String())
	}

	// 7. Second replay after max_uses=1 must fail closed!
	secondReq := httptest.NewRequest(http.MethodPost, "/ap/local/mcp", strings.NewReader(reorderedBody))
	secondReq.Header.Set("Content-Type", "application/json")
	secondReq.Header.Set(elevationHeaderID, elevID)
	secondRec := httptest.NewRecorder()
	r.ServeHTTP(secondRec, secondReq)
	if !strings.Contains(secondRec.Body.String(), "approval_invalid") {
		t.Fatalf("second replay after max_uses=1 should fail: body=%s", secondRec.Body.String())
	}

	// 8. Check model step-up approval flow as well.
	modelBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	m1Req := httptest.NewRequest(http.MethodPost, "/ap/local/v1/chat/completions", strings.NewReader(modelBody))
	m1Req.Header.Set("Content-Type", "application/json")
	m1Rec := httptest.NewRecorder()
	r.ServeHTTP(m1Rec, m1Req)
	if m1Rec.Code != http.StatusForbidden {
		t.Fatalf("model step-up expected 403, got %d body=%s", m1Rec.Code, m1Rec.Body.String())
	}
	modelElevID := m1Rec.Header().Get(elevationHeaderID)
	if modelElevID == "" || !strings.Contains(m1Rec.Header().Get("WWW-Authenticate"), modelElevID) {
		t.Fatalf("missing model step-up challenge headers: id=%q auth=%q", modelElevID, m1Rec.Header().Get("WWW-Authenticate"))
	}
	appModelRec := httptest.NewRecorder()
	r.ServeHTTP(appModelRec, httptest.NewRequest(http.MethodPost, "/api/v1/approvals/"+modelElevID+"/approve", strings.NewReader(`{"reason":"approved model use"}`)))
	if appModelRec.Code != http.StatusOK {
		t.Fatalf("approve model = %d body=%s", appModelRec.Code, appModelRec.Body.String())
	}
	m2Req := httptest.NewRequest(http.MethodPost, "/ap/local/v1/chat/completions", bytes.NewBufferString(modelBody))
	m2Req.Header.Set("Content-Type", "application/json")
	m2Req.Header.Set(elevationHeaderID, modelElevID)
	m2Rec := httptest.NewRecorder()
	r.ServeHTTP(m2Rec, m2Req)
	if m2Rec.Code != http.StatusOK {
		t.Fatalf("replayed model call = %d body=%s", m2Rec.Code, m2Rec.Body.String())
	}

	// Flush ledger and confirm ApprovalID was stamped onto at least one ok record.
	recorder.Flush()
	page, err := ledger.List(context.Background(), "acme", usageledger.Query{Limit: 50})
	if err != nil {
		t.Fatalf("ledger.List: %v", err)
	}
	foundApproval := false
	for _, rec := range page.Records {
		if rec.ApprovalID == elevID || rec.ApprovalID == modelElevID {
			foundApproval = true
			break
		}
	}
	if !foundApproval {
		t.Fatalf("expected consumed approval_id stamped in ledger records, got %+v", page.Records)
	}
}
