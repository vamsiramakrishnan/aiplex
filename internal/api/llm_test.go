package api_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/catalog"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

func setupLLMRouter() (chi.Router, *registry.MemoryStore) {
	store := registry.NewMemoryStore()
	store.PutTemplate(context.Background(), &models.Template{
		ID:      "gemini-2.5-flash",
		Plane:   models.PlaneLLMPlex,
		ModelID: "gemini-2.5-flash",
		Pricing: &models.Pricing{Input: 0.15, Output: 0.60},
	})

	k8s := deploy.NewNoOpK8sClient()
	h := api.NewLLMHandler(store, k8s, "aiplex-gateway", nil)
	r := chi.NewRouter()
	r.Get("/api/v1/llm/routes", h.ListRouteConfigs)
	r.Get("/api/v1/llm/routes/{modelId}", h.GetRouteConfig)
	r.Put("/api/v1/llm/routes/{modelId}", h.PutRouteConfig)
	r.Delete("/api/v1/llm/routes/{modelId}", h.DeleteRouteConfig)
	r.Get("/api/v1/llm/providers", h.ListProviders)
	r.Put("/api/v1/llm/providers/{provider}", h.PutProvider)
	r.Post("/api/v1/llm/usage", h.RecordUsage)
	r.Get("/api/v1/llm/usage/summary", h.GetUsageSummary)
	return r, store
}

func TestLLM_RouteConfig_CRUD(t *testing.T) {
	r, _ := setupLLMRouter()

	// Create route config
	body := `{
		"backends": [
			{"provider": "google", "model_id": "gemini-2.5-flash", "weight": 80, "enabled": true},
			{"provider": "anthropic", "model_id": "claude-sonnet-4", "weight": 20, "enabled": true}
		],
		"cache_ttl_seconds": 300,
		"budget": {"max_daily_cost_usd": 100, "alert_threshold_pct": 80}
	}`
	req := httptest.NewRequest("PUT", "/api/v1/llm/routes/gemini-2.5-flash", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("put route: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var rc models.LLMRouteConfig
	json.NewDecoder(w.Body).Decode(&rc)
	if len(rc.Backends) != 2 {
		t.Errorf("expected 2 backends, got %d", len(rc.Backends))
	}
	if rc.Budget == nil || rc.Budget.MaxDailyCostUSD != 100 {
		t.Error("budget not set correctly")
	}

	// Get
	req = httptest.NewRequest("GET", "/api/v1/llm/routes/gemini-2.5-flash", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("get route: expected 200, got %d", w.Code)
	}

	// List
	req = httptest.NewRequest("GET", "/api/v1/llm/routes", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var routes []models.LLMRouteConfig
	json.NewDecoder(w.Body).Decode(&routes)
	if len(routes) != 1 {
		t.Errorf("expected 1 route, got %d", len(routes))
	}

	// Delete
	req = httptest.NewRequest("DELETE", "/api/v1/llm/routes/gemini-2.5-flash", nil)
	req.Header.Set("If-Match", strconv.FormatInt(rc.Revision, 10))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 204 {
		t.Errorf("delete route: expected 204, got %d", w.Code)
	}
}

func TestLLM_RouteConfig_BadWeights(t *testing.T) {
	r, _ := setupLLMRouter()

	body := `{
		"backends": [
			{"provider": "google", "model_id": "gemini", "weight": 50, "enabled": true},
			{"provider": "anthropic", "model_id": "claude", "weight": 30, "enabled": true}
		]
	}`
	req := httptest.NewRequest("PUT", "/api/v1/llm/routes/test-model", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 400 {
		t.Errorf("expected 400 for bad weights, got %d", w.Code)
	}
}

func TestLLM_Provider(t *testing.T) {
	r, _ := setupLLMRouter()

	body := `{"display_name": "Google AI", "enabled": true, "secret_ref": "gemini-api-key"}`
	req := httptest.NewRequest("PUT", "/api/v1/llm/providers/google", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("put provider: expected 200, got %d", w.Code)
	}

	req = httptest.NewRequest("GET", "/api/v1/llm/providers", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var providers []models.ProviderConfig
	json.NewDecoder(w.Body).Decode(&providers)
	if len(providers) != 1 || providers[0].Provider != "google" {
		t.Errorf("expected 1 google provider, got %+v", providers)
	}
}

func TestLLM_UsageTracking(t *testing.T) {
	r, _ := setupLLMRouter()

	// Record usage
	body := `{
		"id": "u1",
		"model_id": "gemini-2.5-flash",
		"provider": "google",
		"agent_id": "tutor-agent",
		"user_id": "student@school.edu",
		"input_tokens": 1000,
		"output_tokens": 500,
		"latency_ms": 250
	}`
	req := httptest.NewRequest("POST", "/api/v1/llm/usage", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 201 {
		t.Fatalf("record usage: expected 201, got %d: %s", w.Code, w.Body.String())
	}

	var record models.UsageRecord
	json.NewDecoder(w.Body).Decode(&record)
	if record.TotalTokens == nil || *record.TotalTokens != 1500 {
		t.Errorf("expected 1500 total tokens, got %v", record.TotalTokens)
	}
	if record.CostUSD == 0 {
		t.Error("expected auto-calculated cost")
	}

	// Get summary
	req = httptest.NewRequest("GET", "/api/v1/llm/usage/summary?model_id=gemini-2.5-flash&period=day", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var summary models.UsageSummary
	json.NewDecoder(w.Body).Decode(&summary)
	if summary.RequestCount != 1 {
		t.Errorf("expected 1 request, got %d", summary.RequestCount)
	}
	if summary.TotalTokens != 1500 {
		t.Errorf("expected 1500 tokens, got %d", summary.TotalTokens)
	}
}

func TestLLM_MonthlyBudgetWarningsPreserveUsage(t *testing.T) {
	r, store := setupLLMRouter()

	// Set up a route with $1 monthly budget
	routeBody := `{
		"backends": [{"provider": "google", "model_id": "gemini-2.5-flash", "weight": 100, "enabled": true}],
		"budget": {"max_monthly_cost_usd": 1.0}
	}`
	req := httptest.NewRequest("PUT", "/api/v1/llm/routes/gemini-2.5-flash", strings.NewReader(routeBody))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("put route: expected 200, got %d", w.Code)
	}

	// Record usage that approaches the monthly budget
	usageBody := `{
		"model_id": "gemini-2.5-flash",
		"provider": "google",
		"agent_id": "test-agent",
		"user_id": "user@test.com",
		"input_tokens": 500000,
		"output_tokens": 500000,
		"cost_usd": 0.75
	}`
	req = httptest.NewRequest("POST", "/api/v1/llm/usage", strings.NewReader(usageBody))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("first usage: expected 201, got %d: %s", w.Code, w.Body.String())
	}

	// Verify monthly summary
	monthlySummary, _ := store.GetUsageSummary(context.Background(), "gemini-2.5-flash", "", "month")
	if monthlySummary.TotalCostUSD != 0.75 {
		t.Errorf("expected $0.75 monthly cost, got $%.2f", monthlySummary.TotalCostUSD)
	}

	// Try to record usage that exceeds monthly budget
	usageBody2 := `{
		"model_id": "gemini-2.5-flash",
		"provider": "google",
		"agent_id": "test-agent",
		"user_id": "user@test.com",
		"input_tokens": 300000,
		"output_tokens": 300000,
		"cost_usd": 0.30
	}`
	req = httptest.NewRequest("POST", "/api/v1/llm/usage", strings.NewReader(usageBody2))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 201 {
		t.Errorf("expected persisted usage with advisory warning, got %d: %s", w.Code, w.Body.String())
	}
	monthlySummary, _ = store.GetUsageSummary(context.Background(), "gemini-2.5-flash", "", "month")
	if monthlySummary.RequestCount != 2 || monthlySummary.TotalCostUSD != 1.05 {
		t.Fatalf("over-budget usage was lost: %+v", monthlySummary)
	}

	warning := w.Header().Get("X-Budget-Warning")
	if warning != "monthly_cost_exceeded" {
		t.Errorf("expected X-Budget-Warning header, got %q", warning)
	}
}

func TestLLM_RequestRateWarningsPreserveUsage(t *testing.T) {
	r, _ := setupLLMRouter()

	// Set up a route with 2 requests/minute limit
	routeBody := `{
		"backends": [{"provider": "google", "model_id": "gemini-2.5-flash", "weight": 100, "enabled": true}],
		"rate_limit": {"requests_per_minute": 2, "tokens_per_minute": 10000}
	}`
	req := httptest.NewRequest("PUT", "/api/v1/llm/routes/gemini-2.5-flash", strings.NewReader(routeBody))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("put route: expected 200, got %d", w.Code)
	}

	// Make 2 requests (should succeed)
	for i := 0; i < 2; i++ {
		usageBody := `{
			"model_id": "gemini-2.5-flash",
			"provider": "google",
			"agent_id": "test-agent",
			"user_id": "user@test.com",
			"input_tokens": 100,
			"output_tokens": 100
		}`
		req = httptest.NewRequest("POST", "/api/v1/llm/usage", strings.NewReader(usageBody))
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != 201 {
			t.Fatalf("request %d: expected 201, got %d: %s", i+1, w.Code, w.Body.String())
		}
	}

	// Report the third completed request; retain it with an advisory warning.
	usageBody := `{
		"model_id": "gemini-2.5-flash",
		"provider": "google",
		"agent_id": "test-agent",
		"user_id": "user@test.com",
		"input_tokens": 100,
		"output_tokens": 100
	}`
	req = httptest.NewRequest("POST", "/api/v1/llm/usage", strings.NewReader(usageBody))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 201 {
		t.Errorf("expected persisted rate-limit report, got %d: %s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-RateLimit-Warning") != "requests_per_minute_exceeded" {
		t.Fatal("missing request-rate advisory")
	}

	retryAfter := w.Header().Get("Retry-After")
	if retryAfter != "" {
		t.Errorf("persisted reports must not invite a duplicate retry, got %q", retryAfter)
	}
}

func TestLLM_TokenRateWarningsPreserveUsage(t *testing.T) {
	r, _ := setupLLMRouter()

	// Set up a route with 500 tokens/minute limit
	routeBody := `{
		"backends": [{"provider": "google", "model_id": "gemini-2.5-flash", "weight": 100, "enabled": true}],
		"rate_limit": {"requests_per_minute": 100, "tokens_per_minute": 500}
	}`
	req := httptest.NewRequest("PUT", "/api/v1/llm/routes/gemini-2.5-flash", strings.NewReader(routeBody))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("put route: expected 200, got %d", w.Code)
	}

	// Use 300 tokens (should succeed)
	usageBody := `{
		"model_id": "gemini-2.5-flash",
		"provider": "google",
		"agent_id": "test-agent",
		"user_id": "user@test.com",
		"input_tokens": 200,
		"output_tokens": 100
	}`
	req = httptest.NewRequest("POST", "/api/v1/llm/usage", strings.NewReader(usageBody))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("first request: expected 201, got %d: %s", w.Code, w.Body.String())
	}

	// Try to use 300 more tokens (should exceed 500 token limit)
	usageBody2 := `{
		"model_id": "gemini-2.5-flash",
		"provider": "google",
		"agent_id": "test-agent",
		"user_id": "user@test.com",
		"input_tokens": 200,
		"output_tokens": 100
	}`
	req = httptest.NewRequest("POST", "/api/v1/llm/usage", strings.NewReader(usageBody2))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != 201 {
		t.Errorf("expected persisted token-rate report, got %d: %s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-RateLimit-Warning") != "tokens_per_minute_exceeded" {
		t.Fatal("missing token-rate advisory")
	}

	retryAfter := w.Header().Get("Retry-After")
	if retryAfter != "" {
		t.Errorf("persisted reports must not invite a duplicate retry, got %q", retryAfter)
	}
}

func TestLLM_UsagePricingCatalogUnknownAndLegacy(t *testing.T) {
	store := registry.NewMemoryStore()
	builtinTemplates, err := catalog.NewBuiltInProviders().Fetch(context.Background())
	if err != nil {
		t.Fatalf("fetch built-in providers: %v", err)
	}
	for i := range builtinTemplates {
		if err := store.PutTemplate(context.Background(), &builtinTemplates[i]); err != nil {
			t.Fatalf("put built-in template %s: %v", builtinTemplates[i].ID, err)
		}
	}
	// Legacy unsourced template row (no catalog source).
	if err := store.PutTemplate(context.Background(), &models.Template{
		ID:      "legacy-model",
		Plane:   models.PlaneLLMPlex,
		ModelID: "legacy-model",
		Pricing: &models.Pricing{Input: 1.0, Output: 2.0},
	}); err != nil {
		t.Fatalf("put legacy template: %v", err)
	}

	// Reading the legacy row back from the store flags it legacy_unsourced.
	legacyTmpl, err := store.GetTemplate(context.Background(), "legacy-model")
	if err != nil {
		t.Fatalf("get legacy template: %v", err)
	}
	if legacyTmpl.PricingStatus != models.PricingStatusLegacyUnsourced || legacyTmpl.Pricing == nil || legacyTmpl.Pricing.Status != models.PricingStatusLegacyUnsourced {
		t.Fatalf("expected legacy_unsourced flag on store read, got status=%q pricing=%+v", legacyTmpl.PricingStatus, legacyTmpl.Pricing)
	}

	k8s := deploy.NewNoOpK8sClient()
	h := api.NewLLMHandler(store, k8s, "aiplex-gateway", nil)
	r := chi.NewRouter()
	r.Post("/api/v1/llm/usage", h.RecordUsage)

	// 1. Catalog-sourced built-in model computes cost cleanly without warning.
	req := httptest.NewRequest("POST", "/api/v1/llm/usage", strings.NewReader(`{
		"model_id": "gemini-2.5-flash",
		"provider": "google",
		"input_tokens": 1000000,
		"output_tokens": 1000000
	}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("catalogued usage: got %d: %s", w.Code, w.Body.String())
	}
	if warn := w.Header().Get("X-LLM-Price-Warning"); warn != "" {
		t.Errorf("catalogued model should not emit price warning, got %q", warn)
	}
	var rec models.UsageRecord
	if err := json.NewDecoder(w.Body).Decode(&rec); err != nil {
		t.Fatalf("decode catalogued record: %v", err)
	}
	if rec.CostUSD != 2.8 { // 0.30 input + 2.50 output from pricecatalog
		t.Errorf("expected catalog cost 2.8, got %v", rec.CostUSD)
	}

	// 2. Uncatalogued built-in model (unknown price) emits reporting_price_unavailable.
	req = httptest.NewRequest("POST", "/api/v1/llm/usage", strings.NewReader(`{
		"model_id": "claude-opus-4",
		"provider": "anthropic",
		"input_tokens": 1000,
		"output_tokens": 1000
	}`))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("unknown-price usage: got %d: %s", w.Code, w.Body.String())
	}
	if warn := w.Header().Get("X-LLM-Price-Warning"); warn != "reporting_price_unavailable" {
		t.Errorf("expected X-LLM-Price-Warning=reporting_price_unavailable, got %q", warn)
	}

	// 3. Legacy unsourced row flags legacy_unsourced warning while preserving cost calculation.
	req = httptest.NewRequest("POST", "/api/v1/llm/usage", strings.NewReader(`{
		"model_id": "legacy-model",
		"provider": "openai",
		"input_tokens": 1000000,
		"output_tokens": 1000000
	}`))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("legacy usage: got %d: %s", w.Code, w.Body.String())
	}
	if warn := w.Header().Get("X-LLM-Price-Warning"); warn != models.PricingStatusLegacyUnsourced {
		t.Errorf("expected X-LLM-Price-Warning=%q, got %q", models.PricingStatusLegacyUnsourced, warn)
	}
}
