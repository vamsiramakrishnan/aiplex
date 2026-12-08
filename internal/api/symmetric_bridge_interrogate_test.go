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
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type recordedSymmetricUpstream struct {
	Path    string
	Headers http.Header
	Body    string
}

func setupSymmetricBridgeAPHandler(t *testing.T, upstreamURL string) (*ConnectedHandler, resources.Store, chi.Router, func() []usageledger.Record, *models.WIFIdentity) {
	t.Helper()
	store := resources.NewMemoryStore()
	t.Setenv("SYMMETRIC_HOST_CRED", "operator-owned-upstream-token")
	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{upstreamURL},
			AllowLoopback:  true,
		},
		Identities: []connections.Identity{{
			ID:             "host",
			TenantID:       "tenant",
			Type:           "bearer-env",
			TokenEnv:       "SYMMETRIC_HOST_CRED",
			AllowedOrigins: []string{upstreamURL},
		}},
	}, nil)
	if err != nil {
		t.Fatalf("connections.New failed: %v", err)
	}

	h := NewConnectedHandler(store, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.PublicURL = "https://gateway.example"
	h.AccessPoint.AuthorizationServers = []string{"https://auth.example"}

	provider, err := toolcredential.NewProvider(toolcredential.Config{
		HTTPClient: rt.HTTP,
		Policy:     rt.Policy,
		Secrets: providerTestSecrets{
			"tenant/provider-key": "operator-owned-secret-cred",
		},
	})
	if err != nil {
		t.Fatalf("toolcredential.NewProvider failed: %v", err)
	}
	h.ToolCredentials = provider

	ledgerStore := usageledger.NewMemoryStore()
	h.Ledger = usageledger.NewRecorder(ledgerStore, usageledger.WithErrorHandler(func(_ usageledger.Record, lErr error) {
		t.Errorf("ledger error: %v", lErr)
	}))
	recordsFn := func() []usageledger.Record {
		h.Ledger.Flush()
		page, lErr := ledgerStore.List(context.Background(), "tenant", usageledger.Query{Limit: usageledger.MaxLimit})
		if lErr != nil {
			t.Fatalf("ledger list failed: %v", lErr)
		}
		return page.Records
	}

	ident := apUser("alice", "platform-eng")
	now := time.Date(2026, 12, 8, 7, 0, 0, 0, time.UTC)
	ident.VerifiedEvidence = &models.IdentityEvidence{
		Issuer:        apIssuer,
		PoolID:        "people",
		Subject:       "alice",
		IssuedAt:      now.Add(-time.Minute),
		ExpiresAt:     apCredentialExpiry(),
		LifetimeValid: true,
		GroupsPresent: true,
		GroupsValid:   true,
		Groups:        []string{"platform-eng"},
	}
	scopes := []string{
		"llm:surface:oai:openai.v1.chat-completions",
		"llm:surface:genai:models.generateContent",
		"llm:surface:genai:models.streamGenerateContent",
		"llm:surface:anth:anthropic.messages",
		"llm:model:gpt-4o",
		"llm:model:gemini-2.5-pro",
		"llm:model:claude-sonnet-4-6",
	}
	access := &models.ResolvedAccess{
		Identity: *ident,
		Scopes:   scopes,
		Roles:    []models.IAMRole{models.RoleAdmin},
	}
	h.ResolveAccess = func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) {
		return access, nil
	}

	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), keyRequestID, "req-sym-1")
			ctx = context.WithValue(ctx, keyWIFIdentity, ident)
			ctx = context.WithValue(ctx, keyWIFAccess, access)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	h.MountAccessPointEndpoints(router)
	router.Route("/api/v1", func(r chi.Router) {
		h.MountAccessPoints(r)
	})
	return h, store, router, recordsFn, ident
}

func TestSymmetricBridgeInterrogateCredentialStripAndSingleBackend(t *testing.T) {
	var mu sync.Mutex
	var seen []recordedSymmetricUpstream

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, recordedSymmetricUpstream{
			Path:    r.URL.Path,
			Headers: r.Header.Clone(),
			Body:    string(body),
		})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/chat/completions":
			_, _ = io.WriteString(w, `{"id":"chatcmpl-sym-1","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok-from-openai"},"finish_reason":"stop"}],"usage":{"prompt_tokens":15,"completion_tokens":6,"total_tokens":21,"prompt_tokens_details":{"cached_tokens":3}}}`)
		case strings.Contains(r.URL.Path, "generateContent"):
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok-from-genai"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":18,"candidatesTokenCount":7,"thoughtsTokenCount":2,"cachedContentTokenCount":4}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	_, store, router, recordsFn, _ := setupSymmetricBridgeAPHandler(t, upstream.URL)

	// OpenAI Chat surface (bearer credential from store/env, not caller).
	oaiConn := providerConnection(t, upstream.URL, modelapi.Provider{ID: modelapi.ProviderOpenAI}, clientplex.OpenAIChat, bearerRef, "openai.v1.chat-completions")
	oaiConn.Surface.ID = "oai"
	oaiConn.Surface.Models = []string{"gpt-4o"}
	putProviderSurface(t, store, oaiConn)

	// GenAI surface using connections.Runtime identity credential ("host", not caller creds).
	genaiOps, err := modelapi.SelectOperations("models.generateContent", "models.streamGenerateContent")
	if err != nil {
		t.Fatal(err)
	}
	genaiConn := ModelConnection{
		Surface: modelapi.Surface{
			ID:         "genai",
			Protocol:   clientplex.GenAI,
			Origin:     upstream.URL,
			APIVersion: "v1beta",
			Project:    "project",
			Location:   "global",
			Publisher:  "google",
			Models:     []string{"gemini-2.5-pro"},
			Operations: genaiOps,
		},
		IdentityRef: "host",
	}
	putProviderSurface(t, store, genaiConn)

	// Exercise the PUT /api/v1/access-points/{id} endpoint directly to prove single-backend
	// symmetric bridge validation accepts both anthropic-to-openai-chat and anthropic-to-genai.
	ap := AccessPoint{
		ID:          "sym-single",
		DisplayName: "Symmetric Single-Backend AP",
		CallerKinds: []string{CallerUser, CallerClient},
		Models: []AccessPointModel{
			{
				Name:        "claude-via-oai",
				SurfaceRef:  "oai",
				NativeModel: "gpt-4o",
				Bridge:      bridge.AnthropicToOpenAIChat,
			},
			{
				Name:        "claude-via-genai",
				SurfaceRef:  "genai",
				NativeModel: "gemini-2.5-pro",
				Bridge:      bridge.AnthropicToGenAI,
			},
		},
	}
	apBytes, _ := json.Marshal(ap)
	putReq := httptest.NewRequest(http.MethodPut, "/api/v1/access-points/sym-single", strings.NewReader(string(apBytes)))
	putRec := httptest.NewRecorder()
	router.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK && putRec.Code != http.StatusCreated {
		t.Fatalf("PUT single-backend symmetric AP failed (%d): %s", putRec.Code, putRec.Body.String())
	}

	assertCredsStripped := func(t *testing.T, rec recordedSymmetricUpstream, wantAuth, wantGoog string) {
		t.Helper()
		for _, forbidden := range []string{
			"X-Api-Key",
			"Proxy-Authorization",
			"Cookie",
			"X-Tenant-Id",
			"X-Principal-Id",
			"X-Upstream-Token",
			"X-Smuggle-Header",
		} {
			if v := rec.Headers.Get(forbidden); v != "" {
				t.Fatalf("upstream leaked caller header %s = %q", forbidden, v)
			}
		}
		if rec.Headers.Get("Authorization") != wantAuth {
			t.Fatalf("upstream Authorization = %q, want %q", rec.Headers.Get("Authorization"), wantAuth)
		}
		if rec.Headers.Get("X-Goog-Api-Key") != wantGoog {
			t.Fatalf("upstream X-Goog-Api-Key = %q, want %q", rec.Headers.Get("X-Goog-Api-Key"), wantGoog)
		}
	}

	sendWithSmugglingHeaders := func(modelName string) *httptest.ResponseRecorder {
		body := `{"model":"` + modelName + `","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`
		req := httptest.NewRequest(http.MethodPost, "/ap/sym-single/v1/messages", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer caller-rogue-token")
		req.Header.Set("X-Api-Key", "caller-rogue-anthropic-key")
		req.Header.Set("X-Goog-Api-Key", "caller-rogue-google-key")
		req.Header.Set("Proxy-Authorization", "Basic cm9ndWU=")
		req.Header.Set("Cookie", "session=caller-secret-cookie")
		req.Header.Set("X-Tenant-Id", "evil-tenant")
		req.Header.Set("X-Principal-Id", "evil-principal")
		req.Header.Set("X-Upstream-Token", "caller-smuggle")
		req.Header.Set("X-Smuggle-Header", "smuggled-value")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	// 1. anthropic-to-openai-chat
	w1 := sendWithSmugglingHeaders("claude-via-oai")
	if w1.Code != http.StatusOK {
		t.Fatalf("anthropic-to-openai-chat failed (%d): %s", w1.Code, w1.Body.String())
	}
	var msg1 map[string]any
	if err := json.Unmarshal(w1.Body.Bytes(), &msg1); err != nil {
		t.Fatalf("decode Anthropic response failed: %v", err)
	}
	if msg1["type"] != "message" || !strings.Contains(w1.Body.String(), "ok-from-openai") {
		t.Fatalf("unexpected Anthropic translated response from OpenAI: %s", w1.Body.String())
	}

	// 2. anthropic-to-genai
	w2 := sendWithSmugglingHeaders("claude-via-genai")
	if w2.Code != http.StatusOK {
		t.Fatalf("anthropic-to-genai failed (%d): %s", w2.Code, w2.Body.String())
	}
	var msg2 map[string]any
	if err := json.Unmarshal(w2.Body.Bytes(), &msg2); err != nil {
		t.Fatalf("decode Anthropic response from GenAI failed: %v", err)
	}
	if msg2["type"] != "message" || !strings.Contains(w2.Body.String(), "ok-from-genai") {
		t.Fatalf("unexpected Anthropic translated response from GenAI: %s", w2.Body.String())
	}

	mu.Lock()
	captured := append([]recordedSymmetricUpstream(nil), seen...)
	mu.Unlock()
	if len(captured) != 2 {
		t.Fatalf("expected 2 upstream requests, got %d", len(captured))
	}
	assertCredsStripped(t, captured[0], "Bearer operator-owned-secret-cred", "")
	assertCredsStripped(t, captured[1], "Bearer operator-owned-upstream-token", "")

	recs := recordsFn()
	if len(recs) != 2 {
		t.Fatalf("expected 2 usage ledger records, got %d", len(recs))
	}
}

func TestSymmetricBridgeInterrogateThinkingConflictsAndCeilingsZeroUpstream(t *testing.T) {
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "chat/completions") {
			_, _ = io.WriteString(w, `{"id":"chatcmpl-pos","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":4,"total_tokens":14,"prompt_tokens_details":{"cached_tokens":0}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4,"thoughtsTokenCount":0,"cachedContentTokenCount":0}}`)
	}))
	t.Cleanup(upstream.Close)

	h, store, router, _, ident := setupSymmetricBridgeAPHandler(t, upstream.URL)

	// Wire QuotaHost with bounded policy & authority so output/thinking ceiling checks execute pre-dispatch.
	now := time.Date(2026, 12, 8, 7, 0, 0, 0, time.UTC)
	stdMeters := map[string]string{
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
		Version: quotaplex.Version, TenantID: "tenant", ID: "sym-bounds", Revision: 1, EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens"},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens"},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens"},
			"thought_tokens":        {ID: "thought_tokens", Unit: "tokens"},
		},
		Accounts: []quotaplex.Account{{ID: "corp", TenantWide: true}},
		Budgets: []quotaplex.BudgetRule{
			{ID: "out-cap", Scope: quotaplex.Scope{Kind: "tenant"}, MeterID: "output_tokens", Period: quotaplex.Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(time.Hour)}, Limit: 100},
		},
	}
	qCfg := QuotaHostConfig{
		Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{
			{
				ID: "oai-bind", TenantID: "tenant", Plane: "llmplex", ResourceID: "oai",
				OperationID: "openai.v1.chat-completions", Provider: modelapi.ProviderOpenAI,
				Model: "gpt-4o", ModelVersion: "gpt-4o", Profile: quotaProfileOpenAI,
				FundingAccountID: "corp", Meters: stdMeters,
			},
			{
				ID: "gem-bind", TenantID: "tenant", Plane: "llmplex", ResourceID: "genai",
				OperationID: "models.generateContent", Provider: "google",
				BillingAccount: "project", Region: "global",
				Model: "gemini-2.5-pro", ModelVersion: "gemini-2.5-pro", Profile: quotaProfileGemini,
				FundingAccountID: "corp", Meters: geminiMeters,
			},
		},
	}
	authority := &quotaHostTestRecordingBounds{quotaHostTestBounds: quotaHostTestBounds{input: 1000, expiry: now.Add(time.Hour)}}
	qHost, err := NewQuotaHost(context.Background(), qCfg, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, authority)
	if err != nil {
		t.Fatalf("NewQuotaHost failed: %v", err)
	}
	h.Quota = qHost
	_ = ident

	oaiConn := providerConnection(t, upstream.URL, modelapi.Provider{ID: modelapi.ProviderOpenAI}, clientplex.OpenAIChat, bearerRef, "openai.v1.chat-completions")
	oaiConn.Surface.ID, oaiConn.Surface.Models = "oai", []string{"gpt-4o"}
	putProviderSurface(t, store, oaiConn)

	genaiOps, _ := modelapi.SelectOperations("models.generateContent", "models.streamGenerateContent")
	putProviderSurface(t, store, ModelConnection{
		Surface: modelapi.Surface{
			ID: "genai", Protocol: clientplex.GenAI, Origin: upstream.URL, APIVersion: "v1beta",
			Project: "project", Location: "global", Publisher: "google",
			Models: []string{"gemini-2.5-pro"}, Operations: genaiOps,
		},
		IdentityRef: "host",
	})

	ap := AccessPoint{
		ID:          "sym-bounds",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "claude-via-oai", SurfaceRef: "oai", NativeModel: "gpt-4o", Bridge: bridge.AnthropicToOpenAIChat},
			{Name: "claude-via-genai", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro", Bridge: bridge.AnthropicToGenAI},
		},
	}
	apBytes, _ := json.Marshal(ap)
	putRec := httptest.NewRecorder()
	router.ServeHTTP(putRec, httptest.NewRequest(http.MethodPut, "/api/v1/access-points/sym-bounds", strings.NewReader(string(apBytes))))
	if putRec.Code != http.StatusOK && putRec.Code != http.StatusCreated {
		t.Fatalf("PUT AP failed (%d): %s", putRec.Code, putRec.Body.String())
	}

	// Positive control: within-ceiling request succeeds and hits upstream once.
	posReq := httptest.NewRequest(http.MethodPost, "/ap/sym-bounds/v1/messages", strings.NewReader(`{"model":"claude-via-oai","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	posReq.Header.Set("Content-Type", "application/json")
	posRec := httptest.NewRecorder()
	router.ServeHTTP(posRec, posReq)
	if posRec.Code != http.StatusOK {
		t.Fatalf("within-ceiling positive control failed (%d): %s", posRec.Code, posRec.Body.String())
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("expected 1 upstream call for positive control, got %d", upstreamCalls.Load())
	}

	badBodies := []struct {
		name string
		body string
	}{
		{
			name: "disabled_thinking_with_high_effort_conflict",
			body: `{"model":"%s","max_tokens":32,"thinking":{"type":"disabled"},"output_config":{"effort":"high"},"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "enabled_thinking_with_low_effort_conflict",
			body: `{"model":"%s","max_tokens":32,"thinking":{"type":"enabled","budget_tokens":16},"output_config":{"effort":"low"},"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "top_level_thinkingLevel_smuggling",
			body: `{"model":"%s","max_tokens":32,"thinking":{"type":"enabled","budget_tokens":8},"thinkingLevel":"HIGH","messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "top_level_thinking_budget_smuggling",
			body: `{"model":"%s","max_tokens":32,"thinking_budget":16,"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "nested_thinkingLevel_inside_thinking",
			body: `{"model":"%s","max_tokens":32,"thinking":{"type":"enabled","budget_tokens":8,"thinkingLevel":"HIGH"},"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "disabled_thinking_with_budget_tokens",
			body: `{"model":"%s","max_tokens":32,"thinking":{"type":"disabled","budget_tokens":8},"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "thinking_budget_exceeds_max_tokens",
			body: `{"model":"%s","max_tokens":16,"thinking":{"type":"enabled","budget_tokens":64},"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "effort_exceeds_allowed_enum_xhigh",
			body: `{"model":"%s","max_tokens":32,"thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"},"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "effort_exceeds_allowed_enum_ultra",
			body: `{"model":"%s","max_tokens":32,"output_config":{"effort":"ultra"},"messages":[{"role":"user","content":"hi"}]}`,
		},
		{
			name: "output_exceeds_quota_ceiling",
			body: `{"model":"%s","max_tokens":200,"messages":[{"role":"user","content":"hi"}]}`,
		},
	}

	for _, targetModel := range []string{"claude-via-oai", "claude-via-genai"} {
		for _, tc := range badBodies {
			t.Run(targetModel+"/"+tc.name, func(t *testing.T) {
				before := upstreamCalls.Load()
				payload := strings.Replace(tc.body, "%s", targetModel, 1)
				req := httptest.NewRequest(http.MethodPost, "/ap/sym-bounds/v1/messages", strings.NewReader(payload))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				if w.Code < 400 || w.Code >= 500 {
					t.Fatalf("expected 4xx fail-closed rejection, got %d body=%s", w.Code, w.Body.String())
				}
				if got := upstreamCalls.Load(); got != before {
					t.Fatalf("dispatched to upstream on invalid/over-ceiling request (%d calls): body=%s", got-before, payload)
				}
			})
		}
	}
}

func TestSymmetricBridgeInterrogateMixedProtocol503Failover(t *testing.T) {
	var anthHits, oaiHits, genaiHits atomic.Int64
	var oaiMode503 atomic.Bool

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/messages":
			anthHits.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"primary anthropic down"}}`)
		case r.URL.Path == "/v1/chat/completions":
			oaiHits.Add(1)
			if oaiMode503.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"error":{"message":"openai backend overloaded"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"chatcmpl-failover","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"failover-oai-ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":17,"completion_tokens":9,"total_tokens":26,"prompt_tokens_details":{"cached_tokens":5}}}`)
		case strings.Contains(r.URL.Path, "generateContent"):
			genaiHits.Add(1)
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"reasoning step","thought":true},{"text":"failover-genai-ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":21,"candidatesTokenCount":11,"thoughtsTokenCount":4,"cachedContentTokenCount":6}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	_, store, router, recordsFn, _ := setupSymmetricBridgeAPHandler(t, upstream.URL)

	anthConn := providerConnection(t, upstream.URL, modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"}, clientplex.Messages, anthropicRef, "anthropic.messages")
	anthConn.Surface.ID, anthConn.Surface.Models = "anth", []string{"claude-sonnet-4-6"}
	putProviderSurface(t, store, anthConn)

	oaiConn := providerConnection(t, upstream.URL, modelapi.Provider{ID: modelapi.ProviderOpenAI}, clientplex.OpenAIChat, bearerRef, "openai.v1.chat-completions")
	oaiConn.Surface.ID, oaiConn.Surface.Models = "oai", []string{"gpt-4o"}
	putProviderSurface(t, store, oaiConn)

	genaiOps, _ := modelapi.SelectOperations("models.generateContent", "models.streamGenerateContent")
	putProviderSurface(t, store, ModelConnection{
		Surface: modelapi.Surface{
			ID: "genai", Protocol: clientplex.GenAI, Origin: upstream.URL, APIVersion: "v1beta",
			Project: "project", Location: "global", Publisher: "google",
			Models: []string{"gemini-2.5-pro"}, Operations: genaiOps,
		},
		IdentityRef: "host",
	})

	ap := AccessPoint{
		ID:          "sym-failover",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{
				Name: "anth-then-oai",
				Backends: []routing.Backend{
					{SurfaceRef: "anth", NativeModel: "claude-sonnet-4-6", Priority: 1},
					{SurfaceRef: "oai", NativeModel: "gpt-4o", Bridge: bridge.AnthropicToOpenAIChat, Priority: 2},
				},
				Routing: &routing.Routing{
					Strategy: routing.StrategyPriority,
					Retry:    &routing.Retry{MaxAttempts: 1},
					Fallback: &routing.Fallback{On: []string{"unavailable", "overloaded"}},
				},
			},
			{
				Name: "oai-then-genai",
				Backends: []routing.Backend{
					{SurfaceRef: "oai", NativeModel: "gpt-4o", Bridge: bridge.AnthropicToOpenAIChat, Priority: 1},
					{SurfaceRef: "genai", NativeModel: "gemini-2.5-pro", Bridge: bridge.AnthropicToGenAI, Priority: 2},
				},
				Routing: &routing.Routing{
					Strategy: routing.StrategyPriority,
					Retry:    &routing.Retry{MaxAttempts: 1},
					Fallback: &routing.Fallback{On: []string{"unavailable", "overloaded"}},
				},
			},
		},
	}
	apBytes, _ := json.Marshal(ap)
	putRec := httptest.NewRecorder()
	router.ServeHTTP(putRec, httptest.NewRequest(http.MethodPut, "/api/v1/access-points/sym-failover", strings.NewReader(string(apBytes))))
	if putRec.Code != http.StatusOK && putRec.Code != http.StatusCreated {
		t.Fatalf("PUT failover AP failed (%d): %s", putRec.Code, putRec.Body.String())
	}

	// Case 1: Native Anthropic 503 -> symmetric anthropic-to-openai-chat failover.
	req1 := httptest.NewRequest(http.MethodPost, "/ap/sym-failover/v1/messages", strings.NewReader(`{"model":"anth-then-oai","max_tokens":64,"messages":[{"role":"user","content":"ping"}]}`))
	req1.Header.Set("Content-Type", "application/json")
	w1 := httptest.NewRecorder()
	router.ServeHTTP(w1, req1)
	if w1.Code != http.StatusOK {
		t.Fatalf("native->oai failover status=%d body=%s", w1.Code, w1.Body.String())
	}
	if anthHits.Load() != 1 || oaiHits.Load() != 1 {
		t.Fatalf("expected 1 anth hit + 1 oai hit, got anth=%d oai=%d", anthHits.Load(), oaiHits.Load())
	}
	var out1 struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens          int64 `json:"input_tokens"`
			CacheReadInputTokens int64 `json:"cache_read_input_tokens"`
			OutputTokens         int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &out1); err != nil {
		t.Fatalf("decode Anthropic failover response 1: %v body=%s", err, w1.Body.String())
	}
	if out1.Type != "message" || len(out1.Content) == 0 || out1.Content[0].Text != "failover-oai-ok" {
		t.Fatalf("unexpected translated failover response 1: %+v", out1)
	}
	if out1.Usage.InputTokens != 12 || out1.Usage.CacheReadInputTokens != 5 || out1.Usage.OutputTokens != 9 {
		t.Fatalf("unexpected translated failover usage 1: %+v", out1.Usage)
	}

	// Case 2: Symmetric anthropic-to-openai-chat 503 -> symmetric anthropic-to-genai failover.
	oaiMode503.Store(true)
	req2 := httptest.NewRequest(http.MethodPost, "/ap/sym-failover/v1/messages", strings.NewReader(`{"model":"oai-then-genai","max_tokens":64,"messages":[{"role":"user","content":"ping"}]}`))
	req2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("oai->genai failover status=%d body=%s", w2.Code, w2.Body.String())
	}
	if oaiHits.Load() != 2 || genaiHits.Load() != 1 {
		t.Fatalf("expected oaiHits=2 genaiHits=1, got oai=%d genai=%d", oaiHits.Load(), genaiHits.Load())
	}
	if !strings.Contains(w2.Body.String(), "failover-genai-ok") {
		t.Fatalf("expected translated GenAI text in Anthropic response, got %s", w2.Body.String())
	}

	recs := recordsFn()
	var oaiRec, genaiRec *usageledger.Record
	for i := range recs {
		r := &recs[i]
		if r.HTTPStatus == http.StatusOK && r.ResourceID == "oai" {
			oaiRec = r
		}
		if r.HTTPStatus == http.StatusOK && r.ResourceID == "genai" {
			genaiRec = r
		}
	}
	if oaiRec == nil || oaiRec.Usage == nil || oaiRec.Usage.OutputTokens == nil || *oaiRec.Usage.OutputTokens != 9 {
		t.Fatalf("missing or wrong ledger record for secondary oai surface: %+v", recs)
	}
	if genaiRec == nil || genaiRec.Usage == nil || genaiRec.Usage.OutputTokens == nil || *genaiRec.Usage.OutputTokens != 11 {
		t.Fatalf("missing or wrong ledger record for secondary genai surface: %+v", recs)
	}
}
