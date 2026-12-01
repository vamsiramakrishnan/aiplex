package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestCarbonSwarmAgenticBoundsStrictAllowlists(t *testing.T) {
	now := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	authority := &quotaHostTestBounds{input: 1000, expiry: now.Add(time.Hour)}
	meters := map[string]string{
		"requests":              "requests",
		"uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens":         "cached_tokens",
		"output_tokens":         "output_tokens",
	}
	geminiMeters := map[string]string{
		"requests":              "requests",
		"uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens":         "cached_tokens",
		"output_tokens":         "output_tokens",
		"thought_tokens":        "thought_tokens",
	}
	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "agentic-bounds-regression",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens", Billable: true},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens", Billable: true},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens", Billable: true},
			"thought_tokens":        {ID: "thought_tokens", Unit: "tokens", Billable: true},
		},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 16}},
	}
	cfg := QuotaHostConfig{
		Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{
			{ID: "bedrock-agentic", TenantID: "tenant", Plane: "llmplex", ResourceID: "surface", OperationID: "bedrock.converse", Provider: modelapi.ProviderBedrock, Model: "claude-bedrock", ModelVersion: "claude-bedrock", Profile: quotaProfileBedrockConverseAgentic, FundingAccountID: "team", Meters: meters},
			{ID: "anthropic-agentic", TenantID: "tenant", Plane: "llmplex", ResourceID: "surface", OperationID: "anthropic.messages", Provider: modelapi.ProviderAnthropic, Model: "claude-sonnet-4-6", ModelVersion: "claude-sonnet-4-6", Profile: quotaProfileAnthropicAgentic, FundingAccountID: "team", Meters: meters},
			{ID: "openai-agentic", TenantID: "tenant", Plane: "llmplex", ResourceID: "surface", OperationID: "openai.v1.responses", Provider: modelapi.ProviderOpenAI, Model: "gpt-5.4", ModelVersion: "gpt-5.4", Profile: quotaProfileOpenAIAgentic, FundingAccountID: "team", Meters: meters},
			{ID: "gemini-agentic", TenantID: "tenant", Plane: "llmplex", ResourceID: "surface", OperationID: "models.generateContent", Provider: "google", BillingAccount: "proj", Region: "global", Model: "gemini-2.5-pro", ModelVersion: "gemini-2.5-pro", Profile: quotaProfileGeminiAgentic, FundingAccountID: "team", Meters: geminiMeters},
		},
	}
	host, err := NewQuotaHost(context.Background(), cfg, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, authority)
	if err != nil {
		t.Fatal(err)
	}
	identity := quotaHostTestIdentity(t, now, nil)
	scopes := []string{"llm:surface:surface:*", "llm:model:claude-bedrock", "llm:model:claude-sonnet-4-6", "llm:model:gpt-5.4", "llm:model:gemini-2.5-pro"}
	seq := 0
	prepare := func(op, model, body string) error {
		seq++
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		ctx := context.WithValue(r.Context(), keyWIFIdentity, identity)
		ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{Identity: *identity, Scopes: scopes})
		r = r.WithContext(ctx)
		r.Header.Set("Idempotency-Key", fmt.Sprintf("reg-%d", seq))
		target := quotaplex.Target{Provider: modelapi.ProviderBedrock, ResourceID: "surface", Operation: op, ModelVersion: model}
		switch op {
		case "anthropic.messages":
			target.Provider = modelapi.ProviderAnthropic
		case "openai.v1.responses":
			target.Provider = modelapi.ProviderOpenAI
		case "models.generateContent":
			target.Provider, target.BillingAccount, target.Region = "google", "proj", "global"
		}
		in := QuotaInvocation{
			Context:       contracts.RequestContext{Version: contracts.Version, TenantID: "tenant", RequestID: "r1", PrincipalID: identity.PrincipalID, ResourceID: "surface"},
			Plane:         "llmplex",
			ResourceID:    "surface",
			OperationID:   op,
			Model:         model,
			Target:        target,
			Body:          []byte(body),
			Method:        http.MethodPost,
			Path:          "/",
			Headers:       r.Header.Clone(),
			Configuration: map[string]any{"rev": 1},
			Reauthorize:   func(context.Context) error { return nil },
		}
		lease, prepErr := host.Prepare(r.Context(), r, in)
		if prepErr == nil && lease != nil {
			_ = lease.Abort(context.Background())
		}
		return prepErr
	}

	mustReject := []struct {
		name, op, model, body string
	}{
		{"bedrock_anthropic_beta_code_exec", "bedrock.converse", "claude-bedrock", `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"inferenceConfig":{"maxTokens":16},"additionalModelRequestFields":{"anthropic_beta":["code-execution-2025-05-22"]}}`},
		{"bedrock_tool_result_image", "bedrock.converse", "claude-bedrock", `{"messages":[{"role":"user","content":[{"toolResult":{"toolUseId":"t1","content":[{"image":{"format":"png","source":{"bytes":"AAAA"}}}]}}]}],"inferenceConfig":{"maxTokens":16}}`},
		{"bedrock_system_tool", "bedrock.converse", "claude-bedrock", `{"toolConfig":{"tools":[{"systemTool":{"name":"nova_grounding"}}]},"messages":[{"role":"user","content":[{"text":"search"}]}],"inferenceConfig":{"maxTokens":16}}`},
		{"anthropic_bash_server_tool", "anthropic.messages", "claude-sonnet-4-6", `{"model":"claude-sonnet-4-6","max_tokens":16,"tools":[{"type":"bash_20250124","name":"bash"}],"messages":[{"role":"user","content":"hi"}]}`},
		{"anthropic_text_editor_server_tool", "anthropic.messages", "claude-sonnet-4-6", `{"model":"claude-sonnet-4-6","max_tokens":16,"tools":[{"type":"text_editor_20250728","name":"str_replace"}],"messages":[{"role":"user","content":"hi"}]}`},
		{"anthropic_computer_server_tool", "anthropic.messages", "claude-sonnet-4-6", `{"model":"claude-sonnet-4-6","max_tokens":16,"tools":[{"type":"computer_20250124","name":"computer"}],"messages":[{"role":"user","content":"hi"}]}`},
		{"openai_item_reference", "openai.v1.responses", "gpt-5.4", `{"model":"gpt-5.4","max_output_tokens":16,"input":[{"type":"item_reference","id":"item_other"}]}`},
		{"gemini_function_response_inline_data", "models.generateContent", "gemini-2.5-pro", `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"read","response":{"out":"ok"},"parts":[{"inlineData":{"mimeType":"image/png","data":"AAAA"}}]}}]}],"generationConfig":{"maxOutputTokens":16}}`},
		{"gemini_retrieval_tool_config", "models.generateContent", "gemini-2.5-pro", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"toolConfig":{"retrievalConfig":{"latLng":{"latitude":1,"longitude":2}}},"generationConfig":{"maxOutputTokens":16}}`},
	}
	for _, tc := range mustReject {
		if err := prepare(tc.op, tc.model, tc.body); err == nil {
			t.Fatalf("%s: expected fail-closed rejection, got nil", tc.name)
		}
	}

	validConverse := `{"toolConfig":{"tools":[{"toolSpec":{"name":"read_file","inputSchema":{"json":{"type":"object"}}}}]},"messages":[{"role":"user","content":[{"toolResult":{"toolUseId":"t1","content":[{"text":"file contents"}]}}]}],"inferenceConfig":{"maxTokens":16}}`
	if err := prepare("bedrock.converse", "claude-bedrock", validConverse); err != nil {
		t.Fatalf("expected valid Converse client tool turn to succeed, got %v", err)
	}
	validAnthropic := `{"model":"claude-sonnet-4-6","max_tokens":16,"tools":[{"type":"custom","name":"read_file","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":"hi"}]}`
	if err := prepare("anthropic.messages", "claude-sonnet-4-6", validAnthropic); err != nil {
		t.Fatalf("expected valid Anthropic custom tool turn to succeed, got %v", err)
	}
}

func TestCarbonSwarmMultiTurnResponsesWebSocketLedgerAndAgentFailures(t *testing.T) {
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(26 * time.Hour)
	nowFn := func() time.Time { return now }
	authority := &quotaHostTestBounds{input: 1000, expiry: now.Add(time.Hour)}
	meters := map[string]string{
		"requests":              "requests",
		"uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens":         "cached_tokens",
		"output_tokens":         "output_tokens",
	}
	turn := 0
	agentMode := "403-large"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if websocket.IsWebSocketUpgrade(r) {
			conn, uerr := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if uerr != nil {
				return
			}
			defer conn.Close()
			for {
				if _, _, rerr := conn.ReadMessage(); rerr != nil {
					return
				}
				turn++
				if turn == 1 {
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`))
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_1","model":"gpt-5.4","status":"completed","usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":0},"output_tokens":50,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":150}}}`))
				} else {
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_2","status":"in_progress"}}`))
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_2","model":"gpt-5.4","status":"completed","usage":{"input_tokens":40,"input_tokens_details":{"cached_tokens":0},"output_tokens":10,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":50}}}`))
				}
			}
		}
		if strings.HasSuffix(r.URL.Path, ":streamAssist") {
			switch agentMode {
			case "403-large":
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(strings.Repeat("x", 100<<10)))
			case "429":
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"code":429,"message":"rate limited"}}`))
			}
			return
		}
	}))
	defer up.Close()

	t.Setenv("REG_UP_TOKEN", "tok")
	iamStore := registry.NewMemoryStore()
	allScopes := []string{
		"llm:surface:codex-s:*",
		"llm:surface:foundry-claude:*",
		"llm:model:gpt-5.4",
		"llm:model:claude-sonnet-4-6",
		"a2a:agent:gem-ent:*",
		"a2a:agent:dead-agent:*",
		"a2a:agent:foundry-ag:*",
		"a2a:agent:copilot-ag:*",
	}
	if err := iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "rb-admin", Group: "admins", Role: models.RoleAdmin,
		Scopes: append([]string{"aiplex:quota:*"}, allScopes...),
	}); err != nil {
		t.Fatal(err)
	}
	if err := iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "rb-alice", Group: "eng", Role: models.RoleViewer,
		Scopes: allScopes,
	}); err != nil {
		t.Fatal(err)
	}
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: nowFn,
			users: map[string]struct {
				sub    string
				groups []any
			}{
				"jwt-admin": {sub: "admin", groups: []any{"admins"}},
				"jwt-alice": {sub: "alice", groups: []any{"eng"}},
			},
		},
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})

	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{up.URL, "http://127.0.0.1:1"}, AllowLoopback: true},
		Identities: []connections.Identity{
			{ID: "static", TenantID: "tenant", Type: "bearer-env", TokenEnv: "REG_UP_TOKEN", AllowedOrigins: []string{up.URL, "http://127.0.0.1:1"}},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "ws-and-agent-regression",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"agent_calls":           {ID: "agent_calls", Unit: "requests", Billable: true},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens", Billable: true},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens", Billable: true},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens", Billable: true},
			"usd":                   {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
		},
		PriceBooks: []quotaplex.PriceBook{
			{
				ID: "pb-ws", Revision: 1, Match: quotaplex.Match{Plane: "llmplex", Provider: modelapi.ProviderOpenAI},
				Prices: []quotaplex.UnitPrice{
					{MeterID: "uncached_input_tokens", MoneyMeterID: "usd", Numerator: 100, Denominator: 1},
					{MeterID: "cached_tokens", MoneyMeterID: "usd", Numerator: 10, Denominator: 1},
					{MeterID: "output_tokens", MoneyMeterID: "usd", Numerator: 200, Denominator: 1},
				},
			},
			{
				ID: "pb-agent", Revision: 1, Match: quotaplex.Match{Plane: "a2aplex", Provider: string(cloudagents.GeminiEnterprise)},
				Prices: []quotaplex.UnitPrice{{MeterID: "agent_calls", MoneyMeterID: "usd", Numerator: 20000, Denominator: 1}},
			},
		},
		Accounts:    []quotaplex.Account{{ID: "eng", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}},
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{
			{ID: "codex-ws", TenantID: "tenant", Plane: "llmplex", ResourceID: "codex-s", OperationID: "openai.v1.responses-websocket", Provider: modelapi.ProviderOpenAI, Model: "gpt-5.4", ModelVersion: "gpt-5.4", Profile: quotaProfileOpenAIAgentic, FundingAccountID: "eng", Meters: meters},
			{ID: "gem-ent", TenantID: "tenant", Plane: "a2aplex", ResourceID: "gem-ent", OperationID: "stream-assist", Provider: string(cloudagents.GeminiEnterprise), Region: "global", Profile: "request-count", FundingAccountID: "eng", Meters: map[string]string{"requests": "agent_calls"}},
			{ID: "dead-ent", TenantID: "tenant", Plane: "a2aplex", ResourceID: "dead-agent", OperationID: "stream-assist", Provider: string(cloudagents.GeminiEnterprise), Region: "global", Profile: "request-count", FundingAccountID: "eng", Meters: map[string]string{"requests": "agent_calls"}},
		},
	}, quotaplex.NewMemoryStore(), nowFn, nil, authority)
	if err != nil {
		t.Fatal(err)
	}

	resStore := resources.NewMemoryStore()
	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	installProviderCredentials(t, h)
	h.AttachBudgets()
	ledgerRecords := attachLedger(t, h)

	ops, _ := modelapi.SelectProviderOperations(modelapi.ProviderOpenAI, "openai.v1.responses", "openai.v1.responses-websocket")
	cohesionRecord(t, resStore, "model-surface", "codex-s", ModelConnection{
		Surface: modelapi.Surface{ID: "codex-s", Protocol: modelapi.ProtocolOpenAIResponses, Origin: up.URL, Models: []string{"gpt-5.4"}, Operations: ops, Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAI}, WebSocket: &modelapi.WebSocketSessions{Metering: modelapi.SessionMeteringToken}},
		Auth:    &toolcredential.Auth{Type: toolcredential.Bearer, SecretRef: "provider-key"},
	})
	azureAnthOps, _ := modelapi.SelectProviderOperations(modelapi.ProviderAzureOpenAI, modelapi.AzureAnthropicMessagesOperation)
	cohesionRecord(t, resStore, "model-surface", "foundry-claude", ModelConnection{
		Surface: modelapi.Surface{ID: "foundry-claude", Protocol: modelapi.ProtocolAnthropicMessages, Origin: up.URL, Models: []string{"claude-sonnet-4-6"}, Operations: azureAnthOps, Provider: &modelapi.Provider{ID: modelapi.ProviderAzureOpenAI}},
		Auth:    &toolcredential.Auth{Type: toolcredential.APIKey, In: toolcredential.InHeader, Name: "api-key", SecretRef: "provider-key"},
	})
	cohesionRecord(t, resStore, "agent-connection", "gem-ent", cloudagents.Connection{ID: "gem-ent", TenantID: "tenant", Provider: cloudagents.GeminiEnterprise, Endpoint: up.URL, ResourceID: "projects/p1/locations/global/collections/default_collection/engines/e1/assistants/default_assistant", IdentityRef: "static", APIVersion: "v1alpha", GovernanceMode: "invocation"})
	cohesionRecord(t, resStore, "agent-connection", "dead-agent", cloudagents.Connection{ID: "dead-agent", TenantID: "tenant", Provider: cloudagents.GeminiEnterprise, Endpoint: "http://127.0.0.1:1", ResourceID: "projects/p1/locations/global/collections/default_collection/engines/e1/assistants/default_assistant", IdentityRef: "static", APIVersion: "v1alpha", GovernanceMode: "invocation"})
	cohesionRecord(t, resStore, "agent-connection", "foundry-ag", cloudagents.Connection{ID: "foundry-ag", TenantID: "tenant", Provider: cloudagents.FoundryAgent, Endpoint: up.URL, ResourceID: "asst_1", Project: "p1", APIVersion: "2025-05-15-preview", IdentityRef: "static", GovernanceMode: "invocation"})
	cohesionRecord(t, resStore, "agent-connection", "copilot-ag", cloudagents.Connection{ID: "copilot-ag", TenantID: "tenant", Provider: cloudagents.CopilotStudio, Endpoint: up.URL, ResourceID: "bots/bot1", IdentityRef: "static", GovernanceMode: "invocation"})
	cohesionRecord(t, resStore, AccessPointKind, "coding", AccessPoint{
		ID: "coding", CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gpt-5.4", SurfaceRef: "codex-s", NativeModel: "gpt-5.4"},
			{Name: "claude-sonnet-4-6", SurfaceRef: "foundry-claude", NativeModel: "claude-sonnet-4-6"},
		},
		Agents: []AccessPointAgent{
			{Name: "gem-ent", ConnectionRef: "gem-ent"},
			{Name: "dead", ConnectionRef: "dead-agent"},
			{Name: "foundry", ConnectionRef: "foundry-ag"},
			{Name: "copilot", ConnectionRef: "copilot-ag"},
		},
	})
	cohesionRecord(t, resStore, BudgetKind, "cap", budgets.Budget{
		ID:                "cap",
		Limit:             budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "1.000000"},
		Window:            budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
		Members:           budgets.Members{AccessPoints: []string{"coding"}, Providers: []string{modelapi.ProviderOpenAI, string(cloudagents.GeminiEnterprise)}},
		IncludeAgentCalls: true,
	})
	// Cross-plane override_group regression: high-precedence LLM-only budget must not suppress mcplex tool budget.
	cohesionRecord(t, resStore, BudgetKind, "high-llm-only", budgets.Budget{
		ID: "high-llm-only", Partition: budgets.PartitionPerPrincipal, OverrideGroup: "tier", Precedence: 100,
		Limit:   budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "10.000000"},
		Window:  budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
		Members: budgets.Members{AccessPoints: []string{"coding"}},
	})
	cohesionRecord(t, resStore, BudgetKind, "low-with-tools", budgets.Budget{
		ID: "low-with-tools", Partition: budgets.PartitionPerPrincipal, OverrideGroup: "tier", Precedence: 10,
		Limit:            budgets.Limit{Unit: budgets.UnitCost, Currency: "USD", Amount: "2.000000"},
		Window:           budgets.Window{Kind: budgets.WindowCalendar, Unit: "day", TimeZone: "UTC"},
		Members:          budgets.Members{AccessPoints: []string{"coding"}},
		IncludeToolCalls: true,
	})

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)
	router.Route("/api/v1", func(r chi.Router) {
		r.Use(RequireIdentity(false))
		h.MountBudgets(r)
	})
	wsDone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		router.ServeHTTP(w, r)
		if websocket.IsWebSocketUpgrade(r) {
			close(wsDone)
		}
	}))
	defer srv.Close()

	// 1. Semicolon-delimited query credential (?alt=sse;key=secret) must be rejected 401 by NativeKeyHeaders.
	semiReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/ap/coding/v1/responses?alt=sse;key=secret-key", strings.NewReader(`{}`))
	semiReq.Header.Set("Authorization", "Bearer jwt-alice")
	semiResp, err := http.DefaultClient.Do(semiReq)
	if err != nil {
		t.Fatal(err)
	}
	semiResp.Body.Close()
	if semiResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for semicolon query credential, got %d", semiResp.StatusCode)
	}

	// 2. Multi-turn Responses WebSocket sums tokens (140 in, 60 out, 200 total), requests (2), and settled USD ($0.026).
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ap/coding/v1/responses?model=gpt-5.4"
	wsHdr := http.Header{"Authorization": []string{"Bearer jwt-alice"}}
	wsConn, hsResp, err := websocket.DefaultDialer.Dial(wsURL, wsHdr)
	if err != nil {
		var hsBody []byte
		hsCode := 0
		if hsResp != nil {
			hsCode = hsResp.StatusCode
			hsBody, _ = io.ReadAll(hsResp.Body)
			hsResp.Body.Close()
		}
		t.Fatalf("ws dial failed: %v (status=%d body=%s)", err, hsCode, hsBody)
	}
	for i := 0; i < 2; i++ {
		if err := wsConn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"gpt-5.4","max_output_tokens":64,"input":"hi"}`)); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 2; j++ {
			if _, _, err := wsConn.ReadMessage(); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = wsConn.Close()
	select {
	case <-wsDone:
	case <-time.After(3 * time.Second):
		t.Fatal("ws session handler did not return")
	}
	var wsRec *usageledger.Record
	for _, item := range ledgerRecords() {
		if item.Operation == "openai.v1.responses-websocket" {
			cp := item
			wsRec = &cp
			break
		}
	}
	if wsRec == nil {
		t.Fatalf("expected 1 WS ledger record")
	}
	rec := *wsRec
	if rec.Usage == nil || *rec.Usage.InputTokens != 140 || *rec.Usage.OutputTokens != 60 || *rec.Usage.TotalTokens != 200 {
		t.Fatalf("expected summed WS usage 140/60/200, got %+v", rec.Usage)
	}
	if rec.Requests != 2 || rec.Cost.Amount != "26000" {
		t.Fatalf("expected 2 requests and 26000 micro-USD settled cost, got requests=%d cost=%+v", rec.Requests, rec.Cost)
	}

	// 3. Azure Foundry /v1/messages/count_tokens is rejected (never executes billable /anthropic/v1/messages).
	ctReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/ap/coding/v1/messages/count_tokens", strings.NewReader(`{"model":"claude-sonnet-4-6","messages":[{"role":"user","content":"hi"}]}`))
	ctReq.Header.Set("Authorization", "Bearer jwt-alice")
	ctReq.Header.Set("Content-Type", "application/json")
	ctResp, err := http.DefaultClient.Do(ctReq)
	if err != nil {
		t.Fatal(err)
	}
	ctResp.Body.Close()
	if ctResp.StatusCode == http.StatusOK {
		t.Fatalf("expected Azure Foundry count_tokens to fail closed, got 200 OK")
	}

	// 4. AccessPointListAgents exposes Foundry (responses) and Copilot Studio (start-conversation).
	agReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/ap/coding/agents", nil)
	agReq.Header.Set("Authorization", "Bearer jwt-alice")
	agResp, err := http.DefaultClient.Do(agReq)
	if err != nil {
		t.Fatal(err)
	}
	agBody, _ := io.ReadAll(agResp.Body)
	agResp.Body.Close()
	if !strings.Contains(string(agBody), `"foundry"`) || !strings.Contains(string(agBody), `"copilot"`) || !strings.Contains(string(agBody), `"start-conversation"`) {
		t.Fatalf("expected Foundry and Copilot agents in /ap/coding/agents, got %s", agBody)
	}

	// 5. InvokeAgent 403 (>=64 KiB) & 429 do not charge budget or strand unknown hold, and 502 INVOCATION_FAILED hides internal URL.
	for _, m := range []string{"403-large", "429"} {
		agentMode = m
		invReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/ap/coding/agents/gem-ent/invoke", strings.NewReader(`{"operation":"stream-assist","payload":{"query":{"text":"hi"}}}`))
		invReq.Header.Set("Authorization", "Bearer jwt-alice")
		invReq.Header.Set("Content-Type", "application/json")
		resp, ierr := http.DefaultClient.Do(invReq)
		if ierr != nil {
			t.Fatal(ierr)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
	}
	// Direct member Alice can read provider-scoped agent budget status (callerFacts includes ap.Agents).
	stReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/budgets/cap/status", nil)
	stReq.Header.Set("Authorization", "Bearer jwt-alice")
	stResp, err := http.DefaultClient.Do(stReq)
	if err != nil {
		t.Fatal(err)
	}
	if stResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(stResp.Body)
		stResp.Body.Close()
		t.Fatalf("expected 200 OK for Alice on provider-scoped budget status, got %d %s", stResp.StatusCode, b)
	}
	var st BudgetStatus
	_ = json.NewDecoder(stResp.Body).Decode(&st)
	stResp.Body.Close()
	if st.Spent != "0.026000" || st.Reserved != "0.000000" {
		t.Fatalf("expected agent 403/429 to charge 0 and hold 0 (leaving only $0.026 WS spend), got spent=%s reserved=%s", st.Spent, st.Reserved)
	}

	deadReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/ap/coding/agents/dead/invoke", strings.NewReader(`{"operation":"stream-assist","payload":{"query":{"text":"hi"}}}`))
	deadReq.Header.Set("Authorization", "Bearer jwt-alice")
	deadReq.Header.Set("Content-Type", "application/json")
	deadResp, err := http.DefaultClient.Do(deadReq)
	if err != nil {
		t.Fatal(err)
	}
	deadBody, _ := io.ReadAll(deadResp.Body)
	deadResp.Body.Close()
	if deadResp.StatusCode != http.StatusBadGateway || strings.Contains(string(deadBody), "127.0.0.1:1") {
		t.Fatalf("expected sanitized 502 INVOCATION_FAILED without internal addr, got %d %s", deadResp.StatusCode, deadBody)
	}

	// 6. Cross-plane override_group preview: low-with-tools draws on mcplex even though high-llm-only has higher precedence on llmplex.
	prevReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/budgets/preview", strings.NewReader(`{"subject":{"principal":"alice"},"access_point":"coding","plane":"mcplex"}`))
	prevReq.Header.Set("Authorization", "Bearer jwt-admin")
	prevReq.Header.Set("Content-Type", "application/json")
	prevResp, err := http.DefaultClient.Do(prevReq)
	if err != nil {
		t.Fatal(err)
	}
	prevBody, _ := io.ReadAll(prevResp.Body)
	prevResp.Body.Close()
	if prevResp.StatusCode != http.StatusOK || !strings.Contains(string(prevBody), `"low-with-tools"`) {
		t.Fatalf("expected low-with-tools to draw on mcplex preview, got %d %s", prevResp.StatusCode, prevBody)
	}
}

func TestCodexReviewMultiTurnWSInterruptedSecondTurnPreservesUnknownCost(t *testing.T) {
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(26 * time.Hour)
	nowFn := func() time.Time { return now }
	authority := &quotaHostTestBounds{input: 1000, expiry: now.Add(time.Hour)}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		// Turn 1: complete and settle.
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_1","model":"gpt-5.4","status":"in_progress"}}`))
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_1","model":"gpt-5.4","status":"completed","output":[],"usage":{"input_tokens":50,"input_tokens_details":{"cached_tokens":10},"output_tokens":20,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":70}}}`))
		// Turn 2: accept response.create + emit response.created, then drop socket before completion!
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_2","model":"gpt-5.4","status":"in_progress"}}`))
	}))
	defer up.Close()

	iamStore := registry.NewMemoryStore()
	if err := iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "rb-alice", Group: "eng", Role: models.RoleViewer,
		Scopes: []string{"llm:surface:codex-s:*", "llm:model:gpt-5.4"},
	}); err != nil {
		t.Fatal(err)
	}
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: nowFn,
			users: map[string]struct {
				sub    string
				groups []any
			}{"jwt-alice": {sub: "alice", groups: []any{"eng"}}},
		},
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})
	rt, err := connections.New(connections.Config{Network: endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	meters := map[string]string{
		"requests":              "requests",
		"uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens":         "cached_tokens",
		"output_tokens":         "output_tokens",
	}
	policy := quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "ws-interrupted-policy", Revision: 1, EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens", Billable: true},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens", Billable: true},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens", Billable: true},
			"usd":                   {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
		},
		PriceBooks: []quotaplex.PriceBook{{
			ID: "pb", Revision: 1, Match: quotaplex.Match{Plane: "llmplex", Provider: modelapi.ProviderOpenAI},
			Prices: []quotaplex.UnitPrice{
				{MeterID: "uncached_input_tokens", MoneyMeterID: "usd", Numerator: 100, Denominator: 1},
				{MeterID: "cached_tokens", MoneyMeterID: "usd", Numerator: 10, Denominator: 1},
				{MeterID: "output_tokens", MoneyMeterID: "usd", Numerator: 200, Denominator: 1},
			},
		}},
		Accounts:    []quotaplex.Account{{ID: "eng", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}},
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{
			{ID: "codex-ws", TenantID: "tenant", Plane: "llmplex", ResourceID: "codex-s", OperationID: "openai.v1.responses-websocket", Provider: modelapi.ProviderOpenAI, Model: "gpt-5.4", ModelVersion: "gpt-5.4", Profile: quotaProfileOpenAIAgentic, FundingAccountID: "eng", Meters: meters},
		},
	}, quotaplex.NewMemoryStore(), nowFn, nil, authority)
	if err != nil {
		t.Fatal(err)
	}
	resStore := resources.NewMemoryStore()
	// Configure an operator ModelPrice as well to prove fallback Estimate does not price partial Turn 1 tokens as total session cost.
	putModelPrice(t, resStore, `{"id":"gpt-5-4-usd","model_id":"gpt-5.4","currency":"USD","scale":6,"meters":{"input_tokens":{"numerator":100,"denominator":1},"cache_read_tokens":{"numerator":10,"denominator":1},"output_tokens":{"numerator":200,"denominator":1}}}`)
	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	installProviderCredentials(t, h)
	ledgerRecords := attachLedger(t, h)

	ops, _ := modelapi.SelectProviderOperations(modelapi.ProviderOpenAI, "openai.v1.responses", "openai.v1.responses-websocket")
	cohesionRecord(t, resStore, "model-surface", "codex-s", ModelConnection{
		Surface: modelapi.Surface{ID: "codex-s", Protocol: modelapi.ProtocolOpenAIResponses, Origin: up.URL, Models: []string{"gpt-5.4"}, Operations: ops, Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAI}, WebSocket: &modelapi.WebSocketSessions{Metering: modelapi.SessionMeteringToken}},
		Auth:    &toolcredential.Auth{Type: toolcredential.Bearer, SecretRef: "provider-key"},
	})
	cohesionRecord(t, resStore, AccessPointKind, "coding", AccessPoint{
		ID: "coding", CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{{Name: "gpt-5.4", SurfaceRef: "codex-s", NativeModel: "gpt-5.4"}},
	})
	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)
	wsDone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		router.ServeHTTP(w, r)
		if websocket.IsWebSocketUpgrade(r) {
			close(wsDone)
		}
	}))
	defer srv.Close()

	wsConn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ap/coding/v1/responses?model=gpt-5.4", http.Header{"Authorization": []string{"Bearer jwt-alice"}})
	if err != nil {
		t.Fatal(err)
	}
	// Turn 1
	if err := wsConn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"gpt-5.4","max_output_tokens":64,"input":"turn1"}`)); err != nil {
		t.Fatal(err)
	}
	for j := 0; j < 2; j++ {
		if _, _, err := wsConn.ReadMessage(); err != nil {
			t.Fatal(err)
		}
	}
	// Turn 2 (interrupted after response.created)
	if err := wsConn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"gpt-5.4","max_output_tokens":64,"input":"turn2"}`)); err != nil {
		t.Fatal(err)
	}
	for {
		if _, _, err := wsConn.ReadMessage(); err != nil {
			break
		}
	}
	_ = wsConn.Close()
	select {
	case <-wsDone:
	case <-time.After(3 * time.Second):
		t.Fatal("ws session handler did not return")
	}

	var wsRec *usageledger.Record
	for _, item := range ledgerRecords() {
		if item.Operation == "openai.v1.responses-websocket" {
			cp := item
			wsRec = &cp
			break
		}
	}
	if wsRec == nil {
		t.Fatalf("expected WS ledger record")
	}
	if wsRec.Status != usageledger.StatusUnknown || wsRec.UsageBound != usageledger.UsageLowerBound {
		t.Fatalf("expected interrupted multi-turn WS session to record StatusUnknown + UsageLowerBound, got status=%s bound=%s", wsRec.Status, wsRec.UsageBound)
	}
	if wsRec.Cost.Basis != usageledger.BasisUnknown {
		t.Fatalf("expected interrupted multi-turn WS session to preserve unknown cost (never partial Turn 1 cost), got %+v", wsRec.Cost)
	}
}

func TestCodexReviewAzureMessagesNormalizesCacheInputAcrossQuotaModes(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	nowFn := func() time.Time { return now }
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/anthropic/v1/messages":
			_, _ = w.Write([]byte(`{"id":"msg_az","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"cache_read_input_tokens":100,"cache_creation_input_tokens":20,"output_tokens":15}}`))
		case "/openai/v1/chat/completions":
			_, _ = w.Write([]byte(`{"id":"chatcmpl_az","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":80},"completion_tokens":12,"total_tokens":112}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()

	iamStore := registry.NewMemoryStore()
	if err := iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "rb-alice", Group: "eng", Role: models.RoleViewer,
		Scopes: []string{"llm:surface:azure-claude:*", "llm:surface:azure-chat:*", "llm:model:claude-sonnet-4-6", "llm:model:gpt-5.4"},
	}); err != nil {
		t.Fatal(err)
	}
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: nowFn,
			users: map[string]struct {
				sub    string
				groups []any
			}{"jwt-alice": {sub: "alice", groups: []any{"eng"}}},
		},
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})
	rt, err := connections.New(connections.Config{Network: endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	resStore := resources.NewMemoryStore()
	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	// Quota nil exercises raw upstream counter normalization directly in usageCapture!
	h.Quota = nil
	h.ResolveAccess = validator.SyncUserScopes
	installProviderCredentials(t, h)
	ledgerRecords := attachLedger(t, h)

	azAnthOps, err := modelapi.SelectProviderOperations(modelapi.ProviderAzureOpenAI, modelapi.AzureAnthropicMessagesOperation)
	if err != nil {
		t.Fatal(err)
	}
	azChatOps, err := modelapi.SelectProviderOperations(modelapi.ProviderAzureOpenAI, "azure.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	cohesionRecord(t, resStore, "model-surface", "azure-claude", ModelConnection{
		Surface: modelapi.Surface{
			ID: "azure-claude", Protocol: modelapi.ProtocolAnthropicMessages, Origin: up.URL,
			Models: []string{"claude-sonnet-4-6"}, Operations: azAnthOps,
			Provider: &modelapi.Provider{ID: modelapi.ProviderAzureOpenAI, AnthropicVersion: "2023-06-01"},
		},
		Auth: &toolcredential.Auth{Type: toolcredential.APIKey, In: toolcredential.InHeader, Name: "api-key", SecretRef: "provider-key"},
	})
	cohesionRecord(t, resStore, "model-surface", "azure-chat", ModelConnection{
		Surface: modelapi.Surface{
			ID: "azure-chat", Protocol: modelapi.ProtocolOpenAIChat, Origin: up.URL,
			Models: []string{"gpt-5.4"}, Operations: azChatOps,
			Provider: &modelapi.Provider{ID: modelapi.ProviderAzureOpenAI},
		},
		Auth: &toolcredential.Auth{Type: toolcredential.APIKey, In: toolcredential.InHeader, Name: "api-key", SecretRef: "provider-key"},
	})
	cohesionRecord(t, resStore, AccessPointKind, "coding", AccessPoint{
		ID: "coding", CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "claude-sonnet-4-6", SurfaceRef: "azure-claude", NativeModel: "claude-sonnet-4-6"},
			{Name: "gpt-5.4", SurfaceRef: "azure-chat", NativeModel: "gpt-5.4"},
		},
	})

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)
	srv := httptest.NewServer(router)
	defer srv.Close()

	// 1. Azure Foundry /v1/messages: fresh=10, cache_read=100, cache_write=20 -> total input_tokens=130, uncached_input_tokens=10.
	msgReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/ap/coding/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-6","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`))
	msgReq.Header.Set("Authorization", "Bearer jwt-alice")
	msgReq.Header.Set("Content-Type", "application/json")
	msgResp, err := http.DefaultClient.Do(msgReq)
	if err != nil {
		t.Fatal(err)
	}
	msgBody, _ := io.ReadAll(msgResp.Body)
	msgResp.Body.Close()
	if msgResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK on Azure messages, got %d %s", msgResp.StatusCode, msgBody)
	}

	// 2. Azure OpenAI /v1/chat/completions on the SAME provider: prompt_tokens=100 (includes cached=80) -> input_tokens=100 (not 180!).
	chatReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/ap/coding/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hi"}]}`))
	chatReq.Header.Set("Authorization", "Bearer jwt-alice")
	chatReq.Header.Set("Content-Type", "application/json")
	chatResp, err := http.DefaultClient.Do(chatReq)
	if err != nil {
		t.Fatal(err)
	}
	chatBody, _ := io.ReadAll(chatResp.Body)
	chatResp.Body.Close()
	if chatResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK on Azure chat completions, got %d %s", chatResp.StatusCode, chatBody)
	}

	var azMsgRec, azChatRec *usageledger.Record
	for _, r := range ledgerRecords() {
		cp := r
		switch r.Operation {
		case modelapi.AzureAnthropicMessagesOperation:
			azMsgRec = &cp
		case "azure.v1.chat-completions":
			azChatRec = &cp
		}
	}
	if azMsgRec == nil || azMsgRec.Usage == nil {
		t.Fatalf("missing Azure Messages ledger record")
	}
	if *azMsgRec.Usage.InputTokens != 130 || *azMsgRec.Usage.CacheReadTokens != 100 || *azMsgRec.Usage.CacheWriteTokens != 20 || *azMsgRec.Usage.OutputTokens != 15 {
		t.Fatalf("expected Azure Messages input=130 cache_read=100 cache_write=20 output=15, got %+v", azMsgRec.Usage)
	}
	if azChatRec == nil || azChatRec.Usage == nil {
		t.Fatalf("missing Azure Chat ledger record")
	}
	if *azChatRec.Usage.InputTokens != 100 || *azChatRec.Usage.CacheReadTokens != 80 {
		t.Fatalf("expected Azure Chat input=100 cache_read=80 (no double-add), got %+v", azChatRec.Usage)
	}
}

func TestSettledCostAllAbortedVsUnsettledAttempts(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	nowFn := func() time.Time { return now }
	policy := quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "p-aborted-vs-unknown", Revision: 1, EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":      {ID: "requests", Unit: "requests"},
			"output_tokens": {ID: "output_tokens", Unit: "tokens", Billable: true},
			"usd":           {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
		},
		PriceBooks: []quotaplex.PriceBook{{
			ID: "pb", Revision: 1, Match: quotaplex.Match{Plane: "llmplex", Provider: "openai"},
			Prices: []quotaplex.UnitPrice{{MeterID: "output_tokens", MoneyMeterID: "usd", Numerator: 100, Denominator: 1}},
		}},
		Accounts:    []quotaplex.Account{{ID: "eng", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}},
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants:  []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{{ID: "b1", TenantID: "tenant", Plane: "llmplex", ResourceID: "s1", OperationID: "openai.v1.responses", Provider: "openai", Model: "gpt-5.4", ModelVersion: "gpt-5.4", Profile: "request-count", FundingAccountID: "eng", Meters: map[string]string{"requests": "requests"}}},
	}, quotaplex.NewMemoryStore(), nowFn, nil, &quotaHostTestBounds{input: 100, expiry: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	eng := qHost.tenants["tenant"].engine
	mkDemand := func(id string) quotaplex.Demand {
		ref := contracts.SnapshotRef{ID: "m1", Version: "1"}
		return quotaplex.Demand{
			Version: quotaplex.Version,
			Context: contracts.RequestContext{Version: contracts.Version, TenantID: "tenant", RequestID: "req-" + id, PrincipalID: "alice", ResourceID: "s1", MembershipSnapshotRef: &ref},
			Principal: quotaplex.Subject{
				ID: "alice", Kind: "human",
				Membership: quotaplex.Membership{TenantID: "tenant", SubjectID: "alice", Ref: ref, IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour)},
			},
			Target:             quotaplex.Target{Plane: "llmplex", Provider: "openai", ResourceID: "s1", Operation: "op", ConfigurationDigest: strings.Repeat("a", 64)},
			LogicalOperationID: "log-" + id, AttemptID: id, PayloadDigest: strings.Repeat("b", 64),
			Bounds: quotaplex.Vector{"requests": 1, "output_tokens": 10}, FundingAccountID: "eng",
		}
	}
	// a1: settled (500 micro-USD)
	d1 := mkDemand("a1")
	if dec, aerr := eng.Admit(context.Background(), d1); aerr != nil || !dec.Allowed {
		t.Fatalf("admit a1: %v %+v", aerr, dec)
	}
	c1, err := eng.ClaimDispatch(context.Background(), "tenant", "a1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Settle(context.Background(), quotaplex.Settlement{TenantID: "tenant", AttemptID: "a1", EventID: "ev1", Claim: c1, Usage: quotaplex.Vector{"requests": 1, "output_tokens": 5}}); err != nil {
		t.Fatal(err)
	}
	// a2: admitted then aborted before dispatch
	d2 := mkDemand("a2")
	if dec, aerr := eng.Admit(context.Background(), d2); aerr != nil || !dec.Allowed {
		t.Fatalf("admit a2: %v %+v", aerr, dec)
	}
	if err := eng.Abort(context.Background(), "tenant", "a2"); err != nil {
		t.Fatal(err)
	}
	// [settled, aborted] -> exact settled cost (500), 1 settled turn, unsettled=false!
	cost, turns, ok, unsettled := qHost.settledCostAll(context.Background(), "tenant", []string{"a1", "a2"})
	if !ok || unsettled || turns != 1 || cost.Amount != "500" {
		t.Fatalf("expected [settled, aborted] -> ok=true unsettled=false turns=1 amount=500, got ok=%v unsettled=%v turns=%d cost=%+v", ok, unsettled, turns, cost)
	}
	// [settled, missing-attempt] -> unsettled=true!
	if _, _, ok, unsettled := qHost.settledCostAll(context.Background(), "tenant", []string{"a1", "nonexistent"}); ok || !unsettled {
		t.Fatalf("expected missing attempt lookup to set unsettled=true, got ok=%v unsettled=%v", ok, unsettled)
	}
}
