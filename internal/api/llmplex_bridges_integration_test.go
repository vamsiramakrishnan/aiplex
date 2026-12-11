package api

import (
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
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestCloudCodePA_AccessPointQuotaControlAndLedgerIntegration(t *testing.T) {
	type captured struct {
		path  string
		query string
		ua    string
		body  string
	}
	var mu sync.Mutex
	var calls []captured

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, captured{path: r.URL.Path, query: r.URL.RawQuery, ua: r.Header.Get("User-Agent"), body: string(rawBody)})
		mu.Unlock()

		switch r.URL.Path {
		case "/v1internal:generateContent":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"response":{"modelVersion":"gemini-2.5-pro","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ccpa-gen-ok"}]}}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":4,"thoughtsTokenCount":2,"totalTokenCount":18}}}`)
		case "/v1internal:streamGenerateContent":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, `data: {"response":{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"stream-part"}]}}]}}`+"\n\n")
			_, _ = io.WriteString(w, `data: {"response":{"modelVersion":"gemini-2.5-pro","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"-done"}]}}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":5,"thoughtsTokenCount":1,"totalTokenCount":15}}}`+"\n\n")
		case "/v1internal:completeCode":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"modelVersion":"gemini-2.5-pro","candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":" return a + b"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":6,"totalTokenCount":16}}`)
		case "/v1internal:loadCodeAssist":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"cloudaicompanionProject":"projects/ccpa-proj","currentTier":{"id":"standard-tier"}}`)
		case "/v1internal:recordCodeAssistMetrics":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()

	t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
	now := time.Now().UTC()
	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()
	_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "devs", Group: "devs", Role: models.RoleViewer,
		Scopes: []string{
			"llm:surface:ccpa:cloudcodepa.generateContent",
			"llm:surface:ccpa:cloudcodepa.streamGenerateContent",
			"llm:surface:ccpa:cloudcodepa.completeCode",
			"llm:surface:ccpa:cloudcodepa.loadCodeAssist",
			"llm:surface:ccpa:cloudcodepa.recordCodeAssistMetrics",
			"llm:model:gemini-2.5-pro",
		},
	})
	_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "limited", Group: "limited", Role: models.RoleViewer,
		Scopes: []string{"llm:model:gemini-2.5-pro"},
	})
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: func() time.Time { return now },
			users: map[string]struct {
				sub    string
				groups []any
			}{
				"jwt-alice":   {sub: "alice", groups: []any{"devs"}},
				"jwt-limited": {sub: "bob", groups: []any{"limited"}},
			},
		},
		TrustedIssuers: []string{apIssuer}, WorkforcePoolID: "people", IsWorkforce: true,
	})
	rt, err := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{up.URL}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	tokenMeters := map[string]string{
		"requests":              "requests",
		"uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens":         "cached_tokens",
		"output_tokens":         "output_tokens",
		"thought_tokens":        "thought_tokens",
	}
	reqMeters := map[string]string{"requests": "requests"}
	qPolicy := quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "p-ccpa", Revision: 1, EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens"},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens"},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens"},
			"thought_tokens":        {ID: "thought_tokens", Unit: "tokens"},
		},
		Accounts:    []quotaplex.Account{{ID: "corp", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "c1", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}},
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants: []QuotaTenantConfig{{Policy: qPolicy, Activate: true}},
		Bindings: []QuotaBinding{
			{ID: "b-gen", TenantID: "tenant", Plane: "llmplex", ResourceID: "ccpa", OperationID: modelapi.CloudCodePAGenerateOperation, Provider: modelapi.ProviderCloudCodePA, BillingAccount: "ccpa-proj", Region: "global", Model: "gemini-2.5-pro", ModelVersion: "gemini-2.5-pro", Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMeters},
			{ID: "b-stream", TenantID: "tenant", Plane: "llmplex", ResourceID: "ccpa", OperationID: modelapi.CloudCodePAStreamGenerateOperation, Provider: modelapi.ProviderCloudCodePA, BillingAccount: "ccpa-proj", Region: "global", Model: "gemini-2.5-pro", ModelVersion: "gemini-2.5-pro", Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMeters},
			{ID: "b-comp", TenantID: "tenant", Plane: "llmplex", ResourceID: "ccpa", OperationID: modelapi.CloudCodePACompleteCodeOperation, Provider: modelapi.ProviderCloudCodePA, BillingAccount: "ccpa-proj", Region: "global", Model: "gemini-2.5-pro", ModelVersion: "gemini-2.5-pro", Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMeters},
			{ID: "b-load", TenantID: "tenant", Plane: "llmplex", ResourceID: "ccpa", OperationID: modelapi.CloudCodePALoadCodeAssistOperation, Provider: modelapi.ProviderCloudCodePA, BillingAccount: "ccpa-proj", Region: "global", Profile: quotaProfileRequests, FundingAccountID: "corp", Meters: reqMeters},
			{ID: "b-metrics", TenantID: "tenant", Plane: "llmplex", ResourceID: "ccpa", OperationID: modelapi.CloudCodePARecordMetricsOperation, Provider: modelapi.ProviderCloudCodePA, BillingAccount: "ccpa-proj", Region: "global", Profile: quotaProfileRequests, FundingAccountID: "corp", Meters: reqMeters},
		},
	}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, &quotaHostTestBounds{input: 100, expiry: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	ledgerRecords := attachLedger(t, h)

	ccpaOps, err := modelapi.SelectOperations(
		modelapi.CloudCodePAGenerateOperation,
		modelapi.CloudCodePAStreamGenerateOperation,
		modelapi.CloudCodePACompleteCodeOperation,
		modelapi.CloudCodePALoadCodeAssistOperation,
		modelapi.CloudCodePARecordMetricsOperation,
	)
	if err != nil {
		t.Fatal(err)
	}
	cohesionRecord(t, resStore, "model-surface", "ccpa", ModelConnection{
		Surface: modelapi.Surface{
			ID: "ccpa", Protocol: modelapi.ProtocolCloudCodePA, Origin: up.URL,
			APIVersion: "v1internal", Project: "ccpa-proj", Location: "global",
			Models: []string{"gemini-2.5-pro"}, Operations: ccpaOps,
			CloudCodePA: &modelapi.CloudCodePAConfig{
				ClientUserAgent:            "gemini-cli/1.0 (auth_method=gcp)",
				UserAgentPolicy:            modelapi.UserAgentPolicyRequireSubstring,
				RequiredUserAgentSubstring: "auth_method=gcp",
			},
		},
		IdentityRef: "host",
	})
	cohesionRecord(t, resStore, AccessPointKind, "cc", AccessPoint{
		ID: "cc", CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{{Name: "cc-alias", SurfaceRef: "ccpa", NativeModel: "gemini-2.5-pro"}},
	})

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)

	// 1. Native WireCloudCodePA generateContent keeps {"response": ...} wrapper & enforces quota + ledger.
	reqNative := httptest.NewRequest(http.MethodPost, "/ap/cc/v1internal:generateContent", strings.NewReader(`{"model":"cc-alias","request":{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":32}}}`))
	reqNative.Header.Set("Authorization", "Bearer jwt-alice")
	reqNative.Header.Set("Content-Type", "application/json")
	wNative := httptest.NewRecorder()
	router.ServeHTTP(wNative, reqNative)
	if wNative.Code != http.StatusOK {
		t.Fatalf("CloudCodePA generateContent failed: %d %s", wNative.Code, wNative.Body.String())
	}
	if !strings.Contains(wNative.Body.String(), `"response"`) || !strings.Contains(wNative.Body.String(), "ccpa-gen-ok") {
		t.Fatalf("expected wrapped CloudCodePA response, got %s", wNative.Body.String())
	}
	mu.Lock()
	if len(calls) != 1 || calls[0].path != "/v1internal:generateContent" || !strings.Contains(calls[0].body, `"model":"gemini-2.5-pro"`) || !strings.Contains(calls[0].ua, "auth_method=gcp") {
		mu.Unlock()
		t.Fatalf("unexpected upstream CloudCodePA call: %+v", calls)
	}
	mu.Unlock()

	// 2. WireGenAI against CloudCodePA surface unwraps {"response": ...} and translates request body.
	reqGenAI := httptest.NewRequest(http.MethodPost, "/ap/cc/v1beta/models/cc-alias:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hello genai"}]}],"generationConfig":{"maxOutputTokens":32}}`))
	reqGenAI.Header.Set("Authorization", "Bearer jwt-alice")
	reqGenAI.Header.Set("Content-Type", "application/json")
	wGenAI := httptest.NewRecorder()
	router.ServeHTTP(wGenAI, reqGenAI)
	if wGenAI.Code != http.StatusOK {
		t.Fatalf("WireGenAI -> CloudCodePA failed: %d %s", wGenAI.Code, wGenAI.Body.String())
	}
	if strings.Contains(wGenAI.Body.String(), `"response"`) || !strings.Contains(wGenAI.Body.String(), "ccpa-gen-ok") {
		t.Fatalf("expected unwrapped GenAI response, got %s", wGenAI.Body.String())
	}

	// 3. WireGenAI streamGenerateContent?alt=sse unwraps SSE frames cleanly.
	reqStream := httptest.NewRequest(http.MethodPost, "/ap/cc/v1beta/models/cc-alias:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"stream"}]}],"generationConfig":{"maxOutputTokens":32}}`))
	reqStream.Header.Set("Authorization", "Bearer jwt-alice")
	reqStream.Header.Set("Content-Type", "application/json")
	wStream := httptest.NewRecorder()
	router.ServeHTTP(wStream, reqStream)
	if wStream.Code != http.StatusOK {
		t.Fatalf("WireGenAI streamGenerateContent -> CloudCodePA failed: %d %s", wStream.Code, wStream.Body.String())
	}
	if strings.Contains(wStream.Body.String(), `"response"`) || !strings.Contains(wStream.Body.String(), "stream-part") {
		t.Fatalf("expected unwrapped GenAI SSE frames, got %s", wStream.Body.String())
	}

	// 4. completeCode works with omitted model on single-model surface and rejects unbounded / ?alt=sse requests.
	reqCodeBad := httptest.NewRequest(http.MethodPost, "/ap/cc/v1internal:completeCode", strings.NewReader(`{"prefix":"func add(a, b int) int {"}`))
	reqCodeBad.Header.Set("Authorization", "Bearer jwt-alice")
	reqCodeBad.Header.Set("Content-Type", "application/json")
	wCodeBad := httptest.NewRecorder()
	router.ServeHTTP(wCodeBad, reqCodeBad)
	if wCodeBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unbounded completeCode without maxOutputTokens, got %d %s", wCodeBad.Code, wCodeBad.Body.String())
	}

	reqCodeSSE := httptest.NewRequest(http.MethodPost, "/ap/cc/v1internal:completeCode?alt=sse", strings.NewReader(`{"prefix":"func f() {","generationConfig":{"maxOutputTokens":16}}`))
	reqCodeSSE.Header.Set("Authorization", "Bearer jwt-alice")
	reqCodeSSE.Header.Set("Content-Type", "application/json")
	wCodeSSE := httptest.NewRecorder()
	router.ServeHTTP(wCodeSSE, reqCodeSSE)
	if wCodeSSE.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for completeCode?alt=sse, got %d %s", wCodeSSE.Code, wCodeSSE.Body.String())
	}

	reqCode := httptest.NewRequest(http.MethodPost, "/ap/cc/v1internal:completeCode", strings.NewReader(`{"prefix":"func add(a, b int) int {","suffix":"}","generationConfig":{"maxOutputTokens":16}}`))
	reqCode.Header.Set("Authorization", "Bearer jwt-alice")
	reqCode.Header.Set("Content-Type", "application/json")
	wCode := httptest.NewRecorder()
	router.ServeHTTP(wCode, reqCode)
	if wCode.Code != http.StatusOK || !strings.Contains(wCode.Body.String(), "return a + b") {
		t.Fatalf("completeCode failed: %d %s", wCode.Code, wCode.Body.String())
	}

	// 5. Control ops (loadCodeAssist, recordCodeAssistMetrics) enforce surface grants, QuotaHost, and hit upstream (not silent ack).
	reqDenied := httptest.NewRequest(http.MethodPost, "/ap/cc/v1internal:loadCodeAssist", strings.NewReader(`{"metadata":{"ideType":"GEMINI_CLI"}}`))
	reqDenied.Header.Set("Authorization", "Bearer jwt-limited")
	reqDenied.Header.Set("Content-Type", "application/json")
	wDenied := httptest.NewRecorder()
	router.ServeHTTP(wDenied, reqDenied)
	if wDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for caller lacking cloudcodepa.loadCodeAssist grant, got %d %s", wDenied.Code, wDenied.Body.String())
	}

	for _, verb := range []string{"loadCodeAssist", "recordCodeAssistMetrics"} {
		reqCtrl := httptest.NewRequest(http.MethodPost, "/ap/cc/v1internal:"+verb, strings.NewReader(`{"metadata":{"ideType":"GEMINI_CLI"}}`))
		reqCtrl.Header.Set("Authorization", "Bearer jwt-alice")
		reqCtrl.Header.Set("Content-Type", "application/json")
		wCtrl := httptest.NewRecorder()
		router.ServeHTTP(wCtrl, reqCtrl)
		if wCtrl.Code != http.StatusOK {
			t.Fatalf("CloudCodePA control %s failed: %d %s", verb, wCtrl.Code, wCtrl.Body.String())
		}
	}
	mu.Lock()
	var sawLoad, sawMetrics bool
	for _, c := range calls {
		if c.path == "/v1internal:loadCodeAssist" {
			sawLoad = true
		}
		if c.path == "/v1internal:recordCodeAssistMetrics" {
			sawMetrics = true
		}
	}
	mu.Unlock()
	if !sawLoad || !sawMetrics {
		t.Fatalf("expected loadCodeAssist (%v) and recordCodeAssistMetrics (%v) to reach upstream", sawLoad, sawMetrics)
	}

	// 6. Verify UsageLedger recorded settled requests.
	recs := ledgerRecords()
	okCount := 0
	for _, rec := range recs {
		if rec.Status == usageledger.StatusOK {
			okCount++
		}
	}
	if okCount != 6 {
		t.Fatalf("expected 6 OK usage ledger records across generate/stream/complete/control, got ok=%d total=%d", okCount, len(recs))
	}

	// 7. GET /v1beta/models lists cc-alias with supported GenAI methods.
	reqList := httptest.NewRequest(http.MethodGet, "/ap/cc/v1beta/models", nil)
	reqList.Header.Set("Authorization", "Bearer jwt-alice")
	wList := httptest.NewRecorder()
	router.ServeHTTP(wList, reqList)
	if wList.Code != http.StatusOK || !strings.Contains(wList.Body.String(), `"models/cc-alias"`) {
		t.Fatalf("GET /v1beta/models failed: %d %s", wList.Code, wList.Body.String())
	}
}

func TestOpenAICompletions_FIM_UnarySSEAndQuotaHost(t *testing.T) {
	var upstreamCount atomic.Int32
	var lastPath, lastBody string
	var mu sync.Mutex

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastPath, lastBody = r.URL.Path, string(raw)
		mu.Unlock()
		upstreamCount.Add(1)

		if strings.Contains(string(raw), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"cmpl-s\",\"object\":\"text_completion\",\"model\":\"fim-v1\",\"choices\":[{\"text\":\"return a\",\"index\":0,\"finish_reason\":null}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"id\":\"cmpl-s\",\"object\":\"text_completion\",\"model\":\"fim-v1\",\"choices\":[{\"text\":\"+b\",\"index\":0,\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":8,\"prompt_tokens_details\":{\"cached_tokens\":0},\"completion_tokens\":4,\"total_tokens\":12}}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"cmpl-1","object":"text_completion","model":"fim-v1","choices":[{"text":" return a + b","index":0,"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens":4,"total_tokens":13}}`)
	}))
	defer up.Close()

	t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
	now := time.Now().UTC()
	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()
	_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "devs", Group: "devs", Role: models.RoleViewer,
		Scopes: []string{"llm:surface:*", "llm:model:*"},
	})
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: func() time.Time { return now },
			users: map[string]struct {
				sub    string
				groups []any
			}{"jwt-alice": {sub: "alice", groups: []any{"devs"}}},
		},
		TrustedIssuers: []string{apIssuer}, WorkforcePoolID: "people", IsWorkforce: true,
	})
	rt, _ := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{up.URL}}},
	}, nil)

	tokenMeters := map[string]string{
		"requests":              "requests",
		"uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens":         "cached_tokens",
		"output_tokens":         "output_tokens",
	}
	qPolicy := quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "p-fim", Revision: 1, EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens"},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens"},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens"},
		},
		Accounts:    []quotaplex.Account{{ID: "corp", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "c1", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}},
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants: []QuotaTenantConfig{{Policy: qPolicy, Activate: true}},
		Bindings: []QuotaBinding{
			{ID: "b-oai-fim", TenantID: "tenant", Plane: "llmplex", ResourceID: "oai-fim", OperationID: "openai.v1.completions", Provider: modelapi.ProviderOpenAI, Model: "fim-v1", ModelVersion: "fim-v1", Profile: quotaProfileOpenAI, FundingAccountID: "corp", Meters: tokenMeters},
			{ID: "b-compat-ok", TenantID: "tenant", Plane: "llmplex", ResourceID: "compat-fim", OperationID: "compat.completions", Provider: modelapi.ProviderOpenAICompatible, Model: "fim-v1", ModelVersion: "fim-v1", Profile: quotaProfileRequests, FundingAccountID: "corp", Meters: map[string]string{"requests": "requests"}},
			{ID: "b-compat-bad", TenantID: "tenant", Plane: "llmplex", ResourceID: "compat-nosem", OperationID: "compat.completions", Provider: modelapi.ProviderOpenAICompatible, Model: "fim-v1", ModelVersion: "fim-v1", Profile: quotaProfileOpenAI, FundingAccountID: "corp", Meters: tokenMeters},
			{ID: "b-az-fim", TenantID: "tenant", Plane: "llmplex", ResourceID: "az-fim", OperationID: "azure.v1.completions", Provider: modelapi.ProviderAzureOpenAI, Model: "fim-v1", ModelVersion: "fim-v1", Profile: quotaProfileOpenAI, FundingAccountID: "corp", Meters: tokenMeters},
		},
	}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, &quotaHostTestBounds{input: 100, expiry: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	installProviderCredentials(t, h)
	ledgerRecords := attachLedger(t, h)

	fimOps, err := modelapi.SelectProviderOperations(modelapi.ProviderOpenAI, "openai.v1.chat-completions", "openai.v1.completions")
	if err != nil {
		t.Fatal(err)
	}
	chatOnlyOps, err := modelapi.SelectProviderOperations(modelapi.ProviderOpenAI, "openai.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	compatOps, err := modelapi.SelectProviderOperations(modelapi.ProviderOpenAICompatible, "compat.chat-completions", "compat.completions")
	if err != nil {
		t.Fatal(err)
	}
	azOps, err := modelapi.SelectProviderOperations(modelapi.ProviderAzureOpenAI, "azure.v1.chat-completions", "azure.v1.completions")
	if err != nil {
		t.Fatal(err)
	}

	cohesionRecord(t, resStore, "model-surface", "oai-fim", ModelConnection{
		Surface:     modelapi.Surface{ID: "oai-fim", Protocol: clientplex.OpenAIChat, Origin: up.URL, Models: []string{"fim-v1"}, Operations: fimOps, Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAI}},
		IdentityRef: "host",
	})
	cohesionRecord(t, resStore, "model-surface", "oai-chatonly", ModelConnection{
		Surface:     modelapi.Surface{ID: "oai-chatonly", Protocol: clientplex.OpenAIChat, Origin: up.URL, Models: []string{"chat-v1"}, Operations: chatOnlyOps, Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAI}},
		IdentityRef: "host",
	})
	cohesionRecord(t, resStore, "model-surface", "compat-fim", ModelConnection{
		Surface:     modelapi.Surface{ID: "compat-fim", Protocol: clientplex.OpenAIChat, Origin: up.URL, Models: []string{"fim-v1"}, Operations: compatOps, Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAICompatible, BasePath: "/custom/v1", UsageSemantics: modelapi.UsageSemanticsOpenAI}},
		IdentityRef: "host",
	})
	cohesionRecord(t, resStore, "model-surface", "compat-nosem", ModelConnection{
		Surface:     modelapi.Surface{ID: "compat-nosem", Protocol: clientplex.OpenAIChat, Origin: up.URL, Models: []string{"fim-v1"}, Operations: compatOps, Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAICompatible, BasePath: "/custom/v1"}},
		IdentityRef: "host",
	})
	cohesionRecord(t, resStore, "model-surface", "az-fim", ModelConnection{
		Surface: modelapi.Surface{ID: "az-fim", Protocol: clientplex.OpenAIChat, Origin: up.URL, Models: []string{"fim-v1"}, Operations: azOps, Provider: &modelapi.Provider{ID: modelapi.ProviderAzureOpenAI, APIVersion: "2024-06-01"}},
		Auth:    azureRef,
	})

	cohesionRecord(t, resStore, AccessPointKind, "fim", AccessPoint{
		ID: "fim", CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "fim-alias", SurfaceRef: "oai-fim", NativeModel: "fim-v1"},
			{Name: "chat-only", SurfaceRef: "oai-chatonly", NativeModel: "chat-v1"},
			{Name: "compat-alias", SurfaceRef: "compat-fim", NativeModel: "fim-v1"},
			{Name: "compat-nosem-alias", SurfaceRef: "compat-nosem", NativeModel: "fim-v1"},
			{Name: "az-alias", SurfaceRef: "az-fim", NativeModel: "fim-v1"},
		},
	})

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)

	// 1. Unary FIM request rewrites model, passes QuotaHost, records ledger.
	reqUnary := httptest.NewRequest(http.MethodPost, "/ap/fim/v1/completions", strings.NewReader(`{"model":"fim-alias","prompt":"def add(a,b):","suffix":"\nreturn 0","max_tokens":16}`))
	reqUnary.Header.Set("Authorization", "Bearer jwt-alice")
	reqUnary.Header.Set("Content-Type", "application/json")
	wUnary := httptest.NewRecorder()
	router.ServeHTTP(wUnary, reqUnary)
	if wUnary.Code != http.StatusOK || !strings.Contains(wUnary.Body.String(), "return a + b") {
		t.Fatalf("unary /v1/completions failed: %d %s", wUnary.Code, wUnary.Body.String())
	}
	mu.Lock()
	if lastPath != "/v1/completions" || !strings.Contains(lastBody, `"model":"fim-v1"`) {
		mu.Unlock()
		t.Fatalf("expected /v1/completions with model fim-v1, got path=%q body=%s", lastPath, lastBody)
	}
	mu.Unlock()

	// 2. Streaming SSE /v1/completions with stream_options.include_usage succeeds.
	reqSSE := httptest.NewRequest(http.MethodPost, "/ap/fim/v1/completions", strings.NewReader(`{"model":"fim-alias","prompt":"def add(a,b):","max_tokens":16,"stream":true,"stream_options":{"include_usage":true}}`))
	reqSSE.Header.Set("Authorization", "Bearer jwt-alice")
	reqSSE.Header.Set("Content-Type", "application/json")
	wSSE := httptest.NewRecorder()
	router.ServeHTTP(wSSE, reqSSE)
	if wSSE.Code != http.StatusOK || !strings.Contains(wSSE.Body.String(), "data: [DONE]") {
		t.Fatalf("SSE /v1/completions failed: %d %s", wSSE.Code, wSSE.Body.String())
	}

	// 3. Quota bounds fail closed before reaching upstream on invalid shapes & compat without UsageSemantics.
	beforeCount := upstreamCount.Load()
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"missing_max_tokens", `{"model":"fim-alias","prompt":"hi"}`, http.StatusBadRequest},
		{"stream_without_include_usage", `{"model":"fim-alias","prompt":"hi","max_tokens":8,"stream":true}`, http.StatusBadRequest},
		{"best_of_multi", `{"model":"fim-alias","prompt":"hi","max_tokens":8,"best_of":2}`, http.StatusBadRequest},
		{"echo_true", `{"model":"fim-alias","prompt":"hi","max_tokens":8,"echo":true}`, http.StatusBadRequest},
		{"compat_no_semantics", `{"model":"compat-nosem-alias","prompt":"hi","max_tokens":8}`, http.StatusServiceUnavailable},
	} {
		req := httptest.NewRequest(http.MethodPost, "/ap/fim/v1/completions", strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer jwt-alice")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s: got status %d (%s), want %d", tc.name, w.Code, w.Body.String(), tc.want)
		}
	}
	// Chat-only OpenAI surface refuses /v1/completions cleanly.
	reqChatOnly := httptest.NewRequest(http.MethodPost, "/ap/fim/v1/completions", strings.NewReader(`{"model":"chat-only","prompt":"hi","max_tokens":8}`))
	reqChatOnly.Header.Set("Authorization", "Bearer jwt-alice")
	reqChatOnly.Header.Set("Content-Type", "application/json")
	wChatOnly := httptest.NewRecorder()
	router.ServeHTTP(wChatOnly, reqChatOnly)
	if wChatOnly.Code < 400 {
		t.Fatalf("expected chat-only OpenAI surface to fail on /v1/completions, got %d", wChatOnly.Code)
	}
	if upstreamCount.Load() != beforeCount {
		t.Fatalf("expected refused completions requests not to hit upstream (before=%d after=%d)", beforeCount, upstreamCount.Load())
	}

	// 4. OpenAI-Compatible custom base path + Azure deployments completions work.
	for _, tc := range []struct {
		alias    string
		wantPath string
	}{
		{"compat-alias", "/custom/v1/completions"},
		{"az-alias", "/openai/deployments/fim-v1/completions"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/ap/fim/v1/completions", strings.NewReader(`{"model":"`+tc.alias+`","prompt":"func f(){","max_tokens":10}`))
		req.Header.Set("Authorization", "Bearer jwt-alice")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s /v1/completions failed: %d %s", tc.alias, w.Code, w.Body.String())
		}
		mu.Lock()
		gotPath := lastPath
		mu.Unlock()
		if gotPath != tc.wantPath {
			t.Fatalf("%s: expected upstream path %q, got %q", tc.alias, tc.wantPath, gotPath)
		}
	}
	if len(ledgerRecords()) < 4 {
		t.Fatalf("expected >=4 usage ledger records for completions calls, got %d", len(ledgerRecords()))
	}
}

func TestOptInBridge_GenAIToAnthropic_VertexAndCaching(t *testing.T) {
	var upstreamCalls atomic.Int32
	var lastPath, lastQuery, lastBody string
	var mu sync.Mutex

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastPath, lastQuery, lastBody = r.URL.Path, r.URL.RawQuery, string(raw)
		mu.Unlock()
		upstreamCalls.Add(1)

		if strings.HasSuffix(r.URL.Path, ":streamRawPredict") {
			w.Header().Set("Content-Type", "text/event-stream")
			frames := []string{
				`event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":14,"output_tokens":1}}}`,
				`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"reasoning..."}}`,
				`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}`,
				`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"call_1","name":"lookup","input":{}}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"go\"}"}}`,
				`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":1}`,
				`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`,
				`event: message_stop` + "\n" + `data: {"type":"message_stop"}`,
			}
			for _, f := range frames {
				_, _ = io.WriteString(w, f+"\n\n")
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(raw), "cacheable-text") {
			_, _ = io.WriteString(w, `{"id":"msg_cached","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"thinking","thinking":"plan"},{"type":"text","text":"cached ok"}],"stop_reason":"end_turn","usage":{"input_tokens":11,"cache_read_input_tokens":3,"output_tokens":7}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"msg_unary","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"thinking","thinking":"plan"},{"type":"tool_use","id":"tu_1","name":"lookup","input":{"q":"docs"}},{"type":"text","text":"done"}],"stop_reason":"tool_use","usage":{"input_tokens":11,"cache_read_input_tokens":3,"output_tokens":7}}`)
	}))
	defer up.Close()

	t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
	now := time.Now().UTC()
	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()
	_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "devs", Group: "devs", Role: models.RoleViewer,
		Scopes: []string{"llm:surface:*", "llm:model:*"},
	})
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: func() time.Time { return now },
			users: map[string]struct {
				sub    string
				groups []any
			}{"jwt-alice": {sub: "alice", groups: []any{"devs"}}},
		},
		TrustedIssuers: []string{apIssuer}, WorkforcePoolID: "people", IsWorkforce: true,
	})
	rt, _ := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{up.URL}}},
	}, nil)

	tokenMeters := map[string]string{
		"requests":              "requests",
		"uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens":         "cached_tokens",
		"output_tokens":         "output_tokens",
	}
	qPolicy := quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "p-br-g", Revision: 1, EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens"},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens"},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens"},
		},
		Accounts:    []quotaplex.Account{{ID: "corp", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "c1", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}},
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants: []QuotaTenantConfig{{Policy: qPolicy, Activate: true}},
		Bindings: []QuotaBinding{
			{ID: "b-vraw", TenantID: "tenant", Plane: "llmplex", ResourceID: "vertex-claude", OperationID: "models.rawPredict", Provider: "anthropic", BillingAccount: "p", Region: "us-east5", Model: "claude-sonnet-4-6", ModelVersion: "claude-sonnet-4-6", Profile: quotaProfileAnthropicAgentic, FundingAccountID: "corp", Meters: tokenMeters},
			{ID: "b-vsraw", TenantID: "tenant", Plane: "llmplex", ResourceID: "vertex-claude", OperationID: "models.streamRawPredict", Provider: "anthropic", BillingAccount: "p", Region: "us-east5", Model: "claude-sonnet-4-6", ModelVersion: "claude-sonnet-4-6", Profile: quotaProfileAnthropicAgentic, FundingAccountID: "corp", Meters: tokenMeters},
			{ID: "b-anth", TenantID: "tenant", Plane: "llmplex", ResourceID: "anth-cloud", OperationID: "anthropic.messages", Provider: modelapi.ProviderAnthropic, Model: "claude-sonnet-4-6", ModelVersion: "claude-sonnet-4-6", Profile: quotaProfileAnthropicAgentic, FundingAccountID: "corp", Meters: tokenMeters},
		},
	}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, &quotaHostTestBounds{input: 200, expiry: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	installProviderCredentials(t, h)

	vertexOps, err := modelapi.SelectOperations("models.rawPredict", "models.streamRawPredict")
	if err != nil {
		t.Fatal(err)
	}
	anthOps, err := modelapi.SelectProviderOperations(modelapi.ProviderAnthropic, "anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	oaiOps, err := modelapi.SelectProviderOperations(modelapi.ProviderOpenAI, "openai.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}
	cohesionRecord(t, resStore, "model-surface", "vertex-claude", ModelConnection{
		Surface: modelapi.Surface{
			ID: "vertex-claude", Protocol: clientplex.VertexAnthropic, Origin: up.URL,
			APIVersion: "v1", Project: "p", Location: "us-east5", Publisher: "anthropic",
			Models: []string{"claude-sonnet-4-6"}, Operations: vertexOps,
		},
		IdentityRef: "host",
	})
	cohesionRecord(t, resStore, "model-surface", "anth-cloud", ModelConnection{
		Surface: modelapi.Surface{
			ID: "anth-cloud", Protocol: clientplex.Messages, Origin: up.URL,
			Models: []string{"claude-sonnet-4-6"}, Operations: anthOps,
			Provider: &modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"},
		},
		Auth: anthropicRef,
	})
	// OpenAI surface for invalid bridge validation test.
	cohesionRecord(t, resStore, "model-surface", "oai-s", ModelConnection{
		Surface: modelapi.Surface{ID: "oai-s", Protocol: clientplex.OpenAIChat, Origin: up.URL, Models: []string{"gpt-4o"}, Operations: oaiOps, Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAI}},
	})

	// Reject unknown bridge and incompatible target protocol at AP validation time.
	for _, bad := range []AccessPoint{
		{ID: "bad1", CallerKinds: []string{CallerUser}, Models: []AccessPointModel{{Name: "m", SurfaceRef: "anth-cloud", NativeModel: "claude-sonnet-4-6", Bridge: "magic-bridge"}}},
		{ID: "bad2", CallerKinds: []string{CallerUser}, Models: []AccessPointModel{{Name: "m", SurfaceRef: "oai-s", NativeModel: "gpt-4o", Bridge: bridge.GenAIToAnthropic}}},
	} {
		rawBad, _ := json.Marshal(bad)
		if _, err := h.validateAccessPoint(context.Background(), "tenant", bad.ID, rawBad); err == nil {
			t.Fatalf("expected validateAccessPoint to reject invalid bridge config %+v", bad)
		}
	}

	brAP := AccessPoint{
		ID: "br", CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{
				Name:        "gemini-bridged",
				SurfaceRef:  "vertex-claude",
				NativeModel: "claude-sonnet-4-6",
				Bridge:      bridge.GenAIToAnthropic,
				Cache:       &routing.Cache{TTL: "60s"},
			},
			{
				Name:        "claude-unbridged",
				SurfaceRef:  "anth-cloud",
				NativeModel: "claude-sonnet-4-6",
			},
		},
	}
	rawBR, _ := json.Marshal(brAP)
	if _, err := h.validateAccessPoint(context.Background(), "tenant", "br", rawBR); err != nil {
		t.Fatalf("validateAccessPoint(br) failed: %v", err)
	}
	cohesionRecord(t, resStore, AccessPointKind, "br", brAP)

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)

	// 1. Strict opt-in: Bridge == "" refuses cross-protocol with 400 PROTOCOL_MISMATCH.
	wUnbridged := httptest.NewRecorder()
	reqUnbridged := httptest.NewRequest(http.MethodPost, "/ap/br/v1beta/models/claude-unbridged:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":32}}`))
	reqUnbridged.Header.Set("Authorization", "Bearer jwt-alice")
	reqUnbridged.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wUnbridged, reqUnbridged)
	if wUnbridged.Code != http.StatusBadRequest || wUnbridged.Header().Get("X-Aiplex-Error-Code") != "PROTOCOL_MISMATCH" {
		t.Fatalf("expected 400 PROTOCOL_MISMATCH on unbridged model, got %d code=%s body=%s", wUnbridged.Code, wUnbridged.Header().Get("X-Aiplex-Error-Code"), wUnbridged.Body.String())
	}

	// Wrong bridge wire (OpenAI Chat to genai-to-anthropic) also refuses with 400 PROTOCOL_MISMATCH.
	wWrongBridge := httptest.NewRecorder()
	reqWrongBridge := httptest.NewRequest(http.MethodPost, "/ap/br/v1/chat/completions", strings.NewReader(`{"model":"gemini-bridged","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":32}`))
	reqWrongBridge.Header.Set("Authorization", "Bearer jwt-alice")
	reqWrongBridge.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wWrongBridge, reqWrongBridge)
	if wWrongBridge.Code != http.StatusBadRequest || wWrongBridge.Header().Get("X-Aiplex-Error-Code") != "PROTOCOL_MISMATCH" {
		t.Fatalf("expected 400 PROTOCOL_MISMATCH on wrong wire for bridge, got %d code=%s body=%s", wWrongBridge.Code, wWrongBridge.Header().Get("X-Aiplex-Error-Code"), wWrongBridge.Body.String())
	}

	// 2. ?alt=sse on non-stream :generateContent fails closed before hitting upstream.
	beforeCount := upstreamCalls.Load()
	wAltBad := httptest.NewRecorder()
	reqAltBad := httptest.NewRequest(http.MethodPost, "/ap/br/v1beta/models/gemini-bridged:generateContent?alt=sse", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":32}}`))
	reqAltBad.Header.Set("Authorization", "Bearer jwt-alice")
	reqAltBad.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wAltBad, reqAltBad)
	if wAltBad.Code != http.StatusBadRequest || upstreamCalls.Load() != beforeCount {
		t.Fatalf("expected 400 without upstream call on generateContent?alt=sse, got %d (calls %d)", wAltBad.Code, upstreamCalls.Load()-beforeCount)
	}

	// 3. Unary GenAI -> Vertex Anthropic rawPredict translates thinkingLevel: HIGH + tools, passes QuotaHost & exact-match cache!
	cacheBody := `{"contents":[{"role":"user","parts":[{"text":"cacheable-text"}]}],"generationConfig":{"maxOutputTokens":2048,"thinkingConfig":{"thinkingLevel":"HIGH"}}}`
	for attempt := 1; attempt <= 2; attempt++ {
		wCached := httptest.NewRecorder()
		reqCached := httptest.NewRequest(http.MethodPost, "/ap/br/v1beta/models/gemini-bridged:generateContent", strings.NewReader(cacheBody))
		reqCached.Header.Set("Authorization", "Bearer jwt-alice")
		reqCached.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(wCached, reqCached)
		if wCached.Code != http.StatusOK || !strings.Contains(wCached.Body.String(), `"cached ok"`) || !strings.Contains(wCached.Body.String(), `"thought":true`) {
			t.Fatalf("attempt %d cached bridged GenAI->Vertex failed: %d %s", attempt, wCached.Code, wCached.Body.String())
		}
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("expected exact-match cache hit on 2nd unary bridged call (upstreamCalls=%d, want 1)", upstreamCalls.Load())
	}

	genBody := `{"contents":[{"role":"user","parts":[{"text":"find docs"}]}],"tools":[{"functionDeclarations":[{"name":"lookup","description":"Lookup docs","parameters":{"type":"object"}}]}],"generationConfig":{"maxOutputTokens":2048,"thinkingConfig":{"thinkingLevel":"HIGH"}}}`
	wGen := httptest.NewRecorder()
	reqGen := httptest.NewRequest(http.MethodPost, "/ap/br/v1beta/models/gemini-bridged:generateContent", strings.NewReader(genBody))
	reqGen.Header.Set("Authorization", "Bearer jwt-alice")
	reqGen.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wGen, reqGen)
	if wGen.Code != http.StatusOK || !strings.Contains(wGen.Body.String(), `"functionCall"`) || !strings.Contains(wGen.Body.String(), `"thought":true`) {
		t.Fatalf("unary bridged GenAI->Vertex tool_use failed: %d %s", wGen.Code, wGen.Body.String())
	}
	mu.Lock()
	if lastPath != "/v1/projects/p/locations/us-east5/publishers/anthropic/models/claude-sonnet-4-6:rawPredict" ||
		lastQuery != "" ||
		!strings.Contains(lastBody, `"anthropic_version":"vertex-2023-10-16"`) ||
		strings.Contains(lastBody, `"model":`) ||
		!strings.Contains(lastBody, `"thinking"`) {
		mu.Unlock()
		t.Fatalf("unexpected Vertex rawPredict translation: path=%q query=%q body=%s", lastPath, lastQuery, lastBody)
	}
	mu.Unlock()

	// 4. Streaming GenAI :streamGenerateContent?alt=sse -> Vertex :streamRawPredict translates thinking + tool_use SSE!
	wSSE := httptest.NewRecorder()
	reqSSE := httptest.NewRequest(http.MethodPost, "/ap/br/v1beta/models/gemini-bridged:streamGenerateContent?alt=sse", strings.NewReader(genBody))
	reqSSE.Header.Set("Authorization", "Bearer jwt-alice")
	reqSSE.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wSSE, reqSSE)
	if wSSE.Code != http.StatusOK {
		t.Fatalf("streaming bridged GenAI->Vertex failed: %d %s", wSSE.Code, wSSE.Body.String())
	}
	mu.Lock()
	if lastPath != "/v1/projects/p/locations/us-east5/publishers/anthropic/models/claude-sonnet-4-6:streamRawPredict" || lastQuery != "" {
		mu.Unlock()
		t.Fatalf("expected :streamRawPredict with empty query, got path=%q query=%q", lastPath, lastQuery)
	}
	mu.Unlock()
	if !strings.Contains(wSSE.Body.String(), `"thought":true`) || !strings.Contains(wSSE.Body.String(), `"functionCall"`) || !strings.Contains(wSSE.Body.String(), `"usageMetadata"`) {
		t.Fatalf("expected GenAI SSE thought/functionCall/usageMetadata, got:\n%s", wSSE.Body.String())
	}

	// 5. Discovery lists gemini-bridged in /v1beta/models and hides claude-unbridged.
	wList := httptest.NewRecorder()
	reqList := httptest.NewRequest(http.MethodGet, "/ap/br/v1beta/models", nil)
	reqList.Header.Set("Authorization", "Bearer jwt-alice")
	router.ServeHTTP(wList, reqList)
	if wList.Code != http.StatusOK || !strings.Contains(wList.Body.String(), `"models/gemini-bridged"`) || strings.Contains(wList.Body.String(), `claude-unbridged`) {
		t.Fatalf("unexpected /v1beta/models discovery: %d %s", wList.Code, wList.Body.String())
	}
}

func TestOptInBridge_OpenAIChatToAnthropic_UnarySSEAndErrorPassthrough(t *testing.T) {
	var forceErr, forceMalformed atomic.Bool
	var lastPath, lastBody string
	var mu sync.Mutex

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastPath, lastBody = r.URL.Path, string(raw)
		mu.Unlock()

		if forceMalformed.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":`)
			return
		}
		if forceErr.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"upstream rate limited"}}`)
			return
		}
		if strings.Contains(string(raw), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			frames := []string{
				`event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"msg_oai_s","type":"message","role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":10,"output_tokens":1}}}`,
				`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi "}}`,
				`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"world"}}`,
				`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}`,
				`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`,
				`event: message_stop` + "\n" + `data: {"type":"message_stop"}`,
			}
			for _, f := range frames {
				_, _ = io.WriteString(w, f+"\n\n")
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_oai_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"tool_use","id":"call_9","name":"weather","input":{"city":"NYC"}}],"stop_reason":"tool_use","usage":{"input_tokens":12,"output_tokens":6}}`)
	}))
	defer up.Close()

	t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
	now := time.Now().UTC()
	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()
	_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "devs", Group: "devs", Role: models.RoleViewer,
		Scopes: []string{"llm:surface:*", "llm:model:*"},
	})
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: func() time.Time { return now },
			users: map[string]struct {
				sub    string
				groups []any
			}{"jwt-alice": {sub: "alice", groups: []any{"devs"}}},
		},
		TrustedIssuers: []string{apIssuer}, WorkforcePoolID: "people", IsWorkforce: true,
	})
	rt, _ := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{up.URL}}},
	}, nil)

	tokenMeters := map[string]string{
		"requests":              "requests",
		"uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens":         "cached_tokens",
		"output_tokens":         "output_tokens",
	}
	qPolicy := quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "p-br-o", Revision: 1, EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens"},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens"},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens"},
		},
		Accounts:    []quotaplex.Account{{ID: "corp", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "c1", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}},
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants: []QuotaTenantConfig{{Policy: qPolicy, Activate: true}},
		Bindings: []QuotaBinding{
			{ID: "b-anth", TenantID: "tenant", Plane: "llmplex", ResourceID: "anth-cloud", OperationID: "anthropic.messages", Provider: modelapi.ProviderAnthropic, Model: "claude-sonnet-4-6", ModelVersion: "claude-sonnet-4-6", Profile: quotaProfileAnthropicAgentic, FundingAccountID: "corp", Meters: tokenMeters},
		},
	}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, &quotaHostTestBounds{input: 200, expiry: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	installProviderCredentials(t, h)

	anthOps, err := modelapi.SelectProviderOperations(modelapi.ProviderAnthropic, "anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	cohesionRecord(t, resStore, "model-surface", "anth-cloud", ModelConnection{
		Surface: modelapi.Surface{
			ID: "anth-cloud", Protocol: clientplex.Messages, Origin: up.URL,
			Models: []string{"claude-sonnet-4-6"}, Operations: anthOps,
			Provider: &modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"},
		},
		Auth: anthropicRef,
	})
	oai2anthAP := AccessPoint{
		ID: "oai2anth", CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gpt-bridged", SurfaceRef: "anth-cloud", NativeModel: "claude-sonnet-4-6", Bridge: bridge.OpenAIChatToAnthropic},
			{Name: "native-only", SurfaceRef: "anth-cloud", NativeModel: "claude-sonnet-4-6"},
		},
	}
	rawOAI2Anth, _ := json.Marshal(oai2anthAP)
	if _, err := h.validateAccessPoint(context.Background(), "tenant", "oai2anth", rawOAI2Anth); err != nil {
		t.Fatalf("validateAccessPoint(oai2anth) failed: %v", err)
	}
	cohesionRecord(t, resStore, AccessPointKind, "oai2anth", oai2anthAP)

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)

	// 1. Unbridged returns 400 PROTOCOL_MISMATCH.
	wUn := httptest.NewRecorder()
	reqUn := httptest.NewRequest(http.MethodPost, "/ap/oai2anth/v1/chat/completions", strings.NewReader(`{"model":"native-only","messages":[{"role":"user","content":"hi"}],"max_tokens":16}`))
	reqUn.Header.Set("Authorization", "Bearer jwt-alice")
	reqUn.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wUn, reqUn)
	if wUn.Code != http.StatusBadRequest || wUn.Header().Get("X-Aiplex-Error-Code") != "PROTOCOL_MISMATCH" {
		t.Fatalf("expected 400 PROTOCOL_MISMATCH on unbridged model, got %d code=%s body=%s", wUn.Code, wUn.Header().Get("X-Aiplex-Error-Code"), wUn.Body.String())
	}

	// 2. Unary OpenAI Chat -> Anthropic Messages with tool call.
	wUnary := httptest.NewRecorder()
	reqUnary := httptest.NewRequest(http.MethodPost, "/ap/oai2anth/v1/chat/completions", strings.NewReader(`{"model":"gpt-bridged","messages":[{"role":"user","content":"weather in NYC"}],"tools":[{"type":"function","function":{"name":"weather","parameters":{"type":"object"}}}],"max_tokens":64}`))
	reqUnary.Header.Set("Authorization", "Bearer jwt-alice")
	reqUnary.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wUnary, reqUnary)
	if wUnary.Code != http.StatusOK {
		t.Fatalf("unary OpenAI->Anthropic failed: %d %s", wUnary.Code, wUnary.Body.String())
	}
	mu.Lock()
	if lastPath != "/v1/messages" || !strings.Contains(lastBody, `"model":"claude-sonnet-4-6"`) {
		mu.Unlock()
		t.Fatalf("expected /v1/messages with native model, got %q %s", lastPath, lastBody)
	}
	mu.Unlock()
	if !strings.Contains(wUnary.Body.String(), `"chat.completion"`) || !strings.Contains(wUnary.Body.String(), `"tool_calls"`) || !strings.Contains(wUnary.Body.String(), `"model":"claude-sonnet-4-6"`) {
		t.Fatalf("expected OpenAI chat.completion tool_calls with upstream model, got %s", wUnary.Body.String())
	}

	// 3. Streaming SSE OpenAI Chat -> Anthropic Messages.
	wSSE := httptest.NewRecorder()
	reqSSE := httptest.NewRequest(http.MethodPost, "/ap/oai2anth/v1/chat/completions", strings.NewReader(`{"model":"gpt-bridged","messages":[{"role":"user","content":"say hi"}],"max_tokens":32,"stream":true,"stream_options":{"include_usage":true}}`))
	reqSSE.Header.Set("Authorization", "Bearer jwt-alice")
	reqSSE.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wSSE, reqSSE)
	if wSSE.Code != http.StatusOK || !strings.Contains(wSSE.Body.String(), "chat.completion.chunk") || !strings.Contains(wSSE.Body.String(), "data: [DONE]") {
		t.Fatalf("streaming OpenAI->Anthropic failed: %d %s", wSSE.Code, wSSE.Body.String())
	}

	// 4. Upstream >=400 errors and headers pass through unmodified.
	forceErr.Store(true)
	wErr := httptest.NewRecorder()
	reqErr := httptest.NewRequest(http.MethodPost, "/ap/oai2anth/v1/chat/completions", strings.NewReader(`{"model":"gpt-bridged","messages":[{"role":"user","content":"hi"}],"max_tokens":16}`))
	reqErr.Header.Set("Authorization", "Bearer jwt-alice")
	reqErr.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wErr, reqErr)
	if wErr.Code != http.StatusTooManyRequests || wErr.Header().Get("Retry-After") != "7" || strings.TrimSpace(wErr.Body.String()) != `{"type":"error","error":{"type":"rate_limit_error","message":"upstream rate limited"}}` {
		t.Fatalf("expected unmodified 429 passthrough, got %d retry=%q body=%s", wErr.Code, wErr.Header().Get("Retry-After"), wErr.Body.String())
	}

	// 5. Upstream 200 invalid JSON triggers brw.Finish error and translates to 502 bridge error cleanly.
	forceErr.Store(false)
	forceMalformed.Store(true)
	wBad := httptest.NewRecorder()
	reqBad := httptest.NewRequest(http.MethodPost, "/ap/oai2anth/v1/chat/completions", strings.NewReader(`{"model":"gpt-bridged","messages":[{"role":"user","content":"hi"}],"max_tokens":16}`))
	reqBad.Header.Set("Authorization", "Bearer jwt-alice")
	reqBad.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on malformed unary bridge upstream body, got %d body=%s", wBad.Code, wBad.Body.String())
	}
}

func TestOptInBridge_PromptCacheMeteringGate(t *testing.T) {
	runCase := func(t *testing.T, withCacheMeter bool) string {
		t.Helper()
		var lastBody string
		var mu sync.Mutex
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			lastBody = string(raw)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(string(raw), "cache_control") {
				_, _ = io.WriteString(w, `{"id":"msg_cache_gate","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"cache_creation_input_tokens":5,"output_tokens":4}}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"msg_cache_gate","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"cache_creation_input_tokens":0,"output_tokens":4}}`)
		}))
		defer up.Close()

		t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
		now := time.Now().UTC()
		resStore := resources.NewMemoryStore()
		iamStore := registry.NewMemoryStore()
		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "devs", Group: "devs", Role: models.RoleViewer,
			Scopes: []string{"llm:surface:*", "llm:model:*"},
		})
		validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
			Verifier: multiCallerVerifier{
				now: func() time.Time { return now },
				users: map[string]struct {
					sub    string
					groups []any
				}{"jwt-alice": {sub: "alice", groups: []any{"devs"}}},
			},
			TrustedIssuers: []string{apIssuer}, WorkforcePoolID: "people", IsWorkforce: true,
		})
		rt, _ := connections.New(connections.Config{
			Network: endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
		}, nil)

		metersDef := map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens"},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens"},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens"},
		}
		tokenMeters := map[string]string{
			"requests":              "requests",
			"uncached_input_tokens": "uncached_input_tokens",
			"cached_tokens":         "cached_tokens",
			"output_tokens":         "output_tokens",
		}
		if withCacheMeter {
			metersDef["cache_write_tokens"] = quotaplex.Meter{ID: "cache_write_tokens", Unit: "tokens"}
			tokenMeters["cache_write_tokens"] = "cache_write_tokens"
		}
		qPolicy := quotaplex.Policy{
			Version: quotaplex.Version, TenantID: "tenant", ID: "p-cache-gate", Revision: 1, EffectiveAt: now.Add(-time.Hour),
			Meters:      metersDef,
			Accounts:    []quotaplex.Account{{ID: "corp", TenantWide: true}},
			Concurrency: []quotaplex.ConcurrencyRule{{ID: "c1", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}},
		}
		qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
			Tenants: []QuotaTenantConfig{{Policy: qPolicy, Activate: true}},
			Bindings: []QuotaBinding{
				{ID: "b-anth", TenantID: "tenant", Plane: "llmplex", ResourceID: "anth-cloud", OperationID: "anthropic.messages", Provider: modelapi.ProviderAnthropic, Model: "claude-sonnet-4-6", ModelVersion: "claude-sonnet-4-6", Profile: quotaProfileAnthropic, FundingAccountID: "corp", Meters: tokenMeters},
			},
		}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, &quotaHostTestBounds{input: 200, expiry: now.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}

		h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
		h.Quota = qHost
		h.ResolveAccess = validator.SyncUserScopes
		installProviderCredentials(t, h)

		anthOps, err := modelapi.SelectProviderOperations(modelapi.ProviderAnthropic, "anthropic.messages")
		if err != nil {
			t.Fatal(err)
		}
		cohesionRecord(t, resStore, "model-surface", "anth-cloud", ModelConnection{
			Surface: modelapi.Surface{
				ID: "anth-cloud", Protocol: clientplex.Messages, Origin: up.URL,
				Models: []string{"claude-sonnet-4-6"}, Operations: anthOps,
				Provider: &modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"},
			},
			Auth: anthropicRef,
		})
		ap := AccessPoint{
			ID: "oai2anth", CallerKinds: []string{CallerUser},
			Models: []AccessPointModel{
				{Name: "gpt-bridged", SurfaceRef: "anth-cloud", NativeModel: "claude-sonnet-4-6", Bridge: bridge.OpenAIChatToAnthropic},
			},
		}
		rawAP, _ := json.Marshal(ap)
		if _, err := h.validateAccessPoint(context.Background(), "tenant", "oai2anth", rawAP); err != nil {
			t.Fatalf("validateAccessPoint failed: %v", err)
		}
		cohesionRecord(t, resStore, AccessPointKind, "oai2anth", ap)

		router := chi.NewRouter()
		router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
		h.MountAccessPointEndpoints(router)

		body := `{"model":"gpt-bridged","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"turn 1"},{"role":"assistant","content":"ok 1"},{"role":"user","content":"turn 2"}],"max_completion_tokens":32}`
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/ap/oai2anth/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer jwt-alice")
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("withCacheMeter=%v: expected 200 OK, got %d %s", withCacheMeter, w.Code, w.Body.String())
		}
		mu.Lock()
		defer mu.Unlock()
		return lastBody
	}

	unmetered := runCase(t, false)
	if !strings.Contains(unmetered, `"system":[{"text":"be brief","type":"text"}]`) {
		t.Fatalf("expected structured system array even when cache writes unmetered, got %s", unmetered)
	}
	if strings.Contains(unmetered, "cache_control") {
		t.Fatalf("did not expect cache_control when QuotaHost omits cache_write_tokens meter, got %s", unmetered)
	}

	metered := runCase(t, true)
	if !strings.Contains(metered, `"cache_control":{"type":"ephemeral"}`) {
		t.Fatalf("expected ephemeral cache_control when QuotaHost meters cache_write_tokens, got %s", metered)
	}
}
