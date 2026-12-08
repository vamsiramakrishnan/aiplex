package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type testOpaqueAPKeyVerifier struct {
	exp time.Time
}

func (v testOpaqueAPKeyVerifier) SupportsOpaqueTokens() bool { return true }

func (v testOpaqueAPKeyVerifier) Verify(_ context.Context, token string) (map[string]any, error) {
	if token == "aiplex_ap_opaque_secret_999" {
		return map[string]any{
			"iss":    apIssuer,
			"sub":    "alice",
			"groups": []any{"eng-devs"},
			"exp":    float64(v.exp.Unix()),
		}, nil
	}
	return nil, fmt.Errorf("invalid opaque token")
}

func TestBusinessAICodeCarbonInterrogateRegressions(t *testing.T) {
	t.Run("ResponseHooksAndWireGenAIUnwrapping", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"response\":{\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"clean stream reply\"}]}}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":3,\"totalTokenCount\":13}}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if strings.Contains(r.Header.Get("X-Test-Clean"), "1") {
				_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"clean unary reply"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3,"totalTokenCount":13}}}`)
				return
			}
			fakeAWSKey := "AKIA" + "IOSFODNN7EXAMPLE"
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"Leaked credential `+fakeAWSKey+` here"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":6,"totalTokenCount":16}}}`)
		}))
		defer up.Close()

		t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
		f := newAPFixture(t)
		rt, err := connections.New(connections.Config{
			Network:    endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
			Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{up.URL}}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		f.h.Runtime = rt
		ops, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation)
		f.put("model-surface", "baic-1", ModelConnection{
			Surface: modelapi.Surface{
				ID:             "baic-1",
				Protocol:       modelapi.ProtocolBusinessAICode,
				Origin:         up.URL,
				APIVersion:     "v1beta",
				Project:        "ge-prod",
				Location:       "global",
				Models:         []string{"gemini-3.8-flash-low"},
				Operations:     ops,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "host",
		})
		f.put(AccessPointKind, "agy", AccessPoint{
			ID:          "agy",
			CallerKinds: []string{CallerUser},
			Models:      []AccessPointModel{{Name: "gemini-3.8-flash-low", SurfaceRef: "baic-1", NativeModel: "gemini-3.8-flash-low"}},
		})
		f.put(hooks.Kind, "block-secrets", hooks.Policy{
			ID:        "block-secrets",
			Scope:     hooks.Scope{Kind: hooks.ScopeTenant},
			Planes:    []string{hooks.PlaneModels},
			Streaming: hooks.StreamingBuffer,
			Hooks: []hooks.Hook{{
				ID:     "deny-aws-key",
				Type:   hooks.TypeRedact,
				Phases: []string{hooks.PhaseResponse},
				Redact: &hooks.RedactConfig{Rules: []hooks.RedactRule{{ID: "aws", Builtin: "aws_access_key_id", Action: hooks.ActionDeny}}},
			}},
		})
		f.as(apUser("alice"), "llm:surface:baic-1:*", "llm:model:gemini-3.8-flash-low")

		wUnary := f.do("POST", "/ap/agy/v1beta/models/gemini-3.8-flash-low:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		if wUnary.Code != http.StatusForbidden || strings.Contains(wUnary.Body.String(), "AKIA"+"IOSFODNN7EXAMPLE") {
			t.Fatalf("expected 403 HOOK_DENIED without leaking secret, got %d %s", wUnary.Code, wUnary.Body.String())
		}

		// Verify clean WireGenAI unary and SSE responses unwrap {"response":{...}} to top-level GenerateContentResponse.
		upClean := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"response\":{\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"clean stream reply\"}]}}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":3,\"totalTokenCount\":13}}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"clean unary reply"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3,"totalTokenCount":13}}}`)
		}))
		defer upClean.Close()
		fClean := newAPFixture(t)
		rtClean, err := connections.New(connections.Config{
			Network:    endpointpolicy.Config{AllowedOrigins: []string{upClean.URL}, AllowLoopback: true},
			Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{upClean.URL}}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		fClean.h.Runtime = rtClean
		fClean.put("model-surface", "baic-1", ModelConnection{
			Surface: modelapi.Surface{
				ID:             "baic-1",
				Protocol:       modelapi.ProtocolBusinessAICode,
				Origin:         upClean.URL,
				APIVersion:     "v1beta",
				Project:        "ge-prod",
				Location:       "global",
				Models:         []string{"gemini-3.8-flash-low"},
				Operations:     ops,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "host",
		})
		fClean.put(AccessPointKind, "agy", AccessPoint{
			ID:          "agy",
			CallerKinds: []string{CallerUser},
			Models:      []AccessPointModel{{Name: "gemini-3.8-flash-low", SurfaceRef: "baic-1", NativeModel: "gemini-3.8-flash-low"}},
		})
		fClean.put(hooks.Kind, "block-secrets", hooks.Policy{
			ID:        "block-secrets",
			Scope:     hooks.Scope{Kind: hooks.ScopeTenant},
			Planes:    []string{hooks.PlaneModels},
			Streaming: hooks.StreamingBuffer,
			Hooks: []hooks.Hook{{
				ID:     "deny-aws-key",
				Type:   hooks.TypeRedact,
				Phases: []string{hooks.PhaseResponse},
				Redact: &hooks.RedactConfig{Rules: []hooks.RedactRule{{ID: "aws", Builtin: "aws_access_key_id", Action: hooks.ActionDeny}}},
			}},
		})
		fClean.as(apUser("alice"), "llm:surface:baic-1:*", "llm:model:gemini-3.8-flash-low")

		wCleanUnary := fClean.do("POST", "/ap/agy/v1beta/models/gemini-3.8-flash-low:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		if wCleanUnary.Code != http.StatusOK {
			t.Fatalf("clean WireGenAI unary failed: %d %s", wCleanUnary.Code, wCleanUnary.Body.String())
		}
		var genAIShape struct {
			Candidates []any `json:"candidates"`
		}
		if err := json.Unmarshal(wCleanUnary.Body.Bytes(), &genAIShape); err != nil || len(genAIShape.Candidates) != 1 {
			t.Fatalf("expected top-level GenerateContentResponse candidates on WireGenAI, got %s", wCleanUnary.Body.String())
		}

		wStream := fClean.do("POST", "/ap/agy/v1beta/models/gemini-3.8-flash-low:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		if wStream.Code != http.StatusOK || strings.Contains(wStream.Body.String(), `"response":`) {
			t.Fatalf("expected clean unwrapped WireGenAI SSE 200 OK, got %d %s", wStream.Code, wStream.Body.String())
		}
	})

	t.Run("TruncatedSSEStreamMarksStatusUnknownAndLowerBound", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = io.WriteString(w, "data: {\"response\":{\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"partial chunk 1\"}]}}],\"usageMetadata\":{\"promptTokenCount\":50,\"cachedContentTokenCount\":0,\"candidatesTokenCount\":2,\"thoughtsTokenCount\":0,\"totalTokenCount\":52}}}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}))
		defer up.Close()

		t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
		now := time.Now().UTC()
		resStore := resources.NewMemoryStore()
		iamStore := registry.NewMemoryStore()
		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "devs", Group: "devs", Role: models.RoleViewer,
			Scopes: []string{"llm:surface:baic-sse:*", "llm:model:gemini-3.8-flash-low"},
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
		rt, err := connections.New(connections.Config{
			Network:    endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
			Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{up.URL}}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
		h.ResolveAccess = validator.SyncUserScopes
		ledgerRecords := attachLedger(t, h)

		ops, _ := modelapi.SelectOperations(modelapi.BusinessAICodeStreamGenerateOperation)
		cohesionRecord(t, resStore, "model-surface", "baic-sse", ModelConnection{
			Surface: modelapi.Surface{
				ID:             "baic-sse",
				Protocol:       modelapi.ProtocolBusinessAICode,
				Origin:         up.URL,
				APIVersion:     "v1beta",
				Project:        "ge-prod",
				Location:       "global",
				Models:         []string{"gemini-3.8-flash-low"},
				Operations:     ops,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "host",
		})
		cohesionRecord(t, resStore, usageledger.PriceKind, "baic-price", usageledger.Price{
			ID:       "baic-price",
			ModelID:  "gemini-3.8-flash-low",
			Provider: modelapi.ProviderBusinessAICode,
			Currency: "USD",
			Scale:    6,
			Meters: map[string]usageledger.Rational{
				usageledger.MeterInput:  {Numerator: 1, Denominator: 1},
				usageledger.MeterOutput: {Numerator: 10, Denominator: 1},
			},
		})
		cohesionRecord(t, resStore, AccessPointKind, "agy", AccessPoint{
			ID:          "agy",
			CallerKinds: []string{CallerUser},
			Models:      []AccessPointModel{{Name: "gemini-3.8-flash-low", SurfaceRef: "baic-sse", NativeModel: "gemini-3.8-flash-low"}},
		})

		router := chi.NewRouter()
		router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
		h.MountAccessPointEndpoints(router)

		req := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/gemini-3.8-flash-low:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"write 500 lines"}]}],"generationConfig":{"maxOutputTokens":1000}}`))
		req.Header.Set("Authorization", "Bearer jwt-alice")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		recs1 := ledgerRecords()
		if len(recs1) != 1 {
			t.Fatalf("expected 1 ledger record, got %d", len(recs1))
		}
		recNoQuota := recs1[0]
		if recNoQuota.Status != usageledger.StatusUnknown || recNoQuota.UsageBound != usageledger.UsageLowerBound || recNoQuota.Cost.Basis != usageledger.BasisUnknown {
			t.Errorf("truncated_sse_no_quota: observed Status=%q UsageBound=%q Cost=%+v; expected Status=%q UsageBound=%q Cost.Basis=%q",
				recNoQuota.Status, recNoQuota.UsageBound, recNoQuota.Cost, usageledger.StatusUnknown, usageledger.UsageLowerBound, usageledger.BasisUnknown)
		}

		tokenMeters := map[string]string{
			"requests": "requests", "uncached_input_tokens": "uncached_input_tokens",
			"cached_tokens": "cached_tokens", "output_tokens": "output_tokens", "thought_tokens": "thought_tokens",
		}
		qPolicy := quotaplex.Policy{
			Version: quotaplex.Version, TenantID: "tenant", ID: "p1", Revision: 1, EffectiveAt: now.Add(-time.Hour),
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
			Bindings: []QuotaBinding{{
				ID: "b1", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-sse",
				OperationID: modelapi.BusinessAICodeStreamGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
				BillingAccount: "ge-prod", Region: "global", Model: "gemini-3.8-flash-low", ModelVersion: "gemini-3.8-flash-low",
				Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMeters,
			}},
		}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, &quotaHostTestBounds{input: 100, expiry: now.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		h.Quota = qHost

		req2 := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/gemini-3.8-flash-low:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"write 500 lines"}]}],"generationConfig":{"maxOutputTokens":100}}`))
		req2.Header.Set("Authorization", "Bearer jwt-alice")
		req2.Header.Set("Content-Type", "application/json")
		w2 := httptest.NewRecorder()
		router.ServeHTTP(w2, req2)

		var recQuota usageledger.Record
		for _, r := range ledgerRecords() {
			if r.ID != recNoQuota.ID {
				recQuota = r
			}
		}
		if recQuota.Status != usageledger.StatusUnknown || recQuota.UsageBound != usageledger.UsageLowerBound || usageledger.Backfillable(recQuota) {
			t.Errorf("truncated_sse_with_quota: observed Status=%q UsageBound=%q Backfillable=%v; expected StatusUnknown, UsageLowerBound, and Backfillable=false",
				recQuota.Status, recQuota.UsageBound, usageledger.Backfillable(recQuota))
		}
	})

	t.Run("AgenticBoundsNullAndDuplicateRejectionAndExposureQuarantine", func(t *testing.T) {
		binding := QuotaBinding{Profile: quotaProfileGeminiAgentic, Model: "claude-opus-5-5"}
		smuggledPayloads := []struct {
			name string
			body string
		}{
			{"thinkingBudget_null", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingBudget":null}}}`},
			{"includeThoughts_null", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"includeThoughts":null}}}`},
			{"thinkingLevel_invalid_ULTRA", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingLevel":"ULTRA"}}}`},
			{"thinkingLevel_null", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingLevel":null}}}`},
			{"thinkingLevel_and_budget_conflict", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingLevel":"HIGH","thinkingBudget":5}}}`},
			{"dup_thinkingLevel", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingLevel":"HIGH","thinking_level":"HIGH"}}}`},
			{"part_text_null", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":null}]}],"generationConfig":{"maxOutputTokens":10}}`},
			{"responseMimeType_audio", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"responseMimeType":"audio/mp3"}}`},
			{"temperature_null", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"temperature":null}}`},
			{"topP_null", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"topP":null}}`},
			{"seed_null", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"seed":null}}`},
			{"dup_candidateCount", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"candidateCount":1,"candidate_count":1}}`},
			{"dup_thinkingConfig", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingBudget":5},"thinking_config":{"thinking_budget":5}}}`},
			{"dup_thinkingBudget", `{"aicode":{"experience":"claude-opus-5-5"},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingBudget":5,"thinking_budget":5}}}`},
			{"dup_systemInstruction", `{"aicode":{"experience":"claude-opus-5-5"},"systemInstruction":{"parts":[{"text":"a"}]},"system_instruction":{"parts":[{"text":"b"}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10}}`},
		}
		for _, tc := range smuggledPayloads {
			if out, err := quotaGeminiAgenticOutput(binding, []byte(tc.body)); err == nil {
				t.Errorf("agentic_bounds_%s: observed admitted output=%d err=nil; expected fail-closed error", tc.name, out)
			}
		}

		var exceedCombined atomic.Bool
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if exceedCombined.Load() {
				_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"answer"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":15,"thoughtsTokenCount":10,"totalTokenCount":35}}}`)
				return
			}
			// 6 candidates + 6 thoughts = 12 <= maxOutputTokens(20)
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"answer"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":6,"thoughtsTokenCount":6,"totalTokenCount":22}}}`)
		}))
		defer up.Close()

		t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
		now := time.Now().UTC()
		resStore := resources.NewMemoryStore()
		iamStore := registry.NewMemoryStore()
		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "devs", Group: "devs", Role: models.RoleViewer,
			Scopes: []string{"llm:surface:baic-q:*", "llm:model:claude-opus-5-5"},
		})
		validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
			Verifier: multiCallerVerifier{
				now: func() time.Time { return now },
				users: map[string]struct {
					sub    string
					groups []any
				}{"jwt-bob": {sub: "bob", groups: []any{"devs"}}, "jwt-alice": {sub: "alice", groups: []any{"devs"}}},
			},
			TrustedIssuers: []string{apIssuer}, WorkforcePoolID: "people", IsWorkforce: true,
		})
		rt, _ := connections.New(connections.Config{
			Network:    endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
			Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{up.URL}}},
		}, nil)
		tokenMeters := map[string]string{
			"requests": "requests", "uncached_input_tokens": "uncached_input_tokens",
			"cached_tokens": "cached_tokens", "output_tokens": "output_tokens", "thought_tokens": "thought_tokens",
		}
		qPolicy := quotaplex.Policy{
			Version: quotaplex.Version, TenantID: "tenant", ID: "p-quar", Revision: 1, EffectiveAt: now.Add(-time.Hour),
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
			Bindings: []QuotaBinding{{
				ID: "b-claude", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-q",
				OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
				BillingAccount: "ge-prod", Region: "global", Model: "claude-opus-5-5", ModelVersion: "claude-opus-5-5",
				Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMeters,
			}},
		}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, &quotaHostTestBounds{input: 50, expiry: now.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
		h.Quota = qHost
		h.ResolveAccess = validator.SyncUserScopes
		ops, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
		cohesionRecord(t, resStore, "model-surface", "baic-q", ModelConnection{
			Surface: modelapi.Surface{
				ID: "baic-q", Protocol: modelapi.ProtocolBusinessAICode, Origin: up.URL, APIVersion: "v1beta",
				Project: "ge-prod", Location: "global", Models: []string{"claude-opus-5-5"}, Operations: ops,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "host",
		})
		cohesionRecord(t, resStore, AccessPointKind, "agy", AccessPoint{
			ID: "agy", CallerKinds: []string{CallerUser},
			Models: []AccessPointModel{{Name: "claude-opus-5-5", SurfaceRef: "baic-q", NativeModel: "claude-opus-5-5"}},
		})
		router := chi.NewRouter()
		router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
		h.MountAccessPointEndpoints(router)

		body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":20,"thinkingConfig":{"thinkingBudget":10}}}`
		for _, tok := range []string{"jwt-bob", "jwt-alice"} {
			req := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/claude-opus-5-5:generateContent", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200 OK when candidates+thoughts <= maxOutputTokens, got %d %s", rec.Code, rec.Body.String())
			}
		}

		exceedCombined.Store(true)
		reqExceed := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/claude-opus-5-5:generateContent", strings.NewReader(body))
		reqExceed.Header.Set("Authorization", "Bearer jwt-bob")
		reqExceed.Header.Set("Content-Type", "application/json")
		recExceed := httptest.NewRecorder()
		router.ServeHTTP(recExceed, reqExceed)

		reqAfterQuarantine := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/claude-opus-5-5:generateContent", strings.NewReader(body))
		reqAfterQuarantine.Header.Set("Authorization", "Bearer jwt-alice")
		reqAfterQuarantine.Header.Set("Content-Type", "application/json")
		recAfterQuarantine := httptest.NewRecorder()
		router.ServeHTTP(recAfterQuarantine, reqAfterQuarantine)
		if recAfterQuarantine.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 quarantine after candidates+thoughts > maxOutputTokens, got %d %s", recAfterQuarantine.Code, recAfterQuarantine.Body.String())
		}
	})

	t.Run("ThinkingLevelHighAdmissionSettlementAndOverrunQuarantine", func(t *testing.T) {
		var exceedCombined atomic.Bool
		var upstreamCalls atomic.Int32
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upstreamCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if exceedCombined.Load() {
				// 15 candidates + 10 thoughts = 25 > maxOutputTokens(20)
				_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"overrun"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":15,"thoughtsTokenCount":10,"totalTokenCount":35}}}`)
				return
			}
			// 8 candidates + 10 thoughts = 18 <= maxOutputTokens(20)
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":8,"thoughtsTokenCount":10,"totalTokenCount":28}}}`)
		}))
		defer up.Close()

		t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
		now := time.Now().UTC()
		resStore := resources.NewMemoryStore()
		iamStore := registry.NewMemoryStore()
		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "devs", Group: "devs", Role: models.RoleViewer,
			Scopes: []string{"llm:surface:baic-tl:*", "llm:model:claude-opus-5-5"},
		})
		validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
			Verifier: multiCallerVerifier{
				now: func() time.Time { return now },
				users: map[string]struct {
					sub    string
					groups []any
				}{"jwt-bob": {sub: "bob", groups: []any{"devs"}}, "jwt-alice": {sub: "alice", groups: []any{"devs"}}},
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
			"requests": "requests", "uncached_input_tokens": "uncached_input_tokens",
			"cached_tokens": "cached_tokens", "output_tokens": "output_tokens", "thought_tokens": "thought_tokens",
		}
		qPolicy := quotaplex.Policy{
			Version: quotaplex.Version, TenantID: "tenant", ID: "p-tl", Revision: 1, EffectiveAt: now.Add(-time.Hour),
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
			Bindings: []QuotaBinding{{
				ID: "b-tl", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-tl",
				OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
				BillingAccount: "ge-prod", Region: "global", Model: "claude-opus-5-5", ModelVersion: "claude-opus-5-5",
				Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMeters,
			}},
		}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, &quotaHostTestBounds{input: 50, expiry: now.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
		h.Quota = qHost
		h.ResolveAccess = validator.SyncUserScopes
		ops, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
		cohesionRecord(t, resStore, "model-surface", "baic-tl", ModelConnection{
			Surface: modelapi.Surface{
				ID: "baic-tl", Protocol: modelapi.ProtocolBusinessAICode, Origin: up.URL, APIVersion: "v1beta",
				Project: "ge-prod", Location: "global", Models: []string{"claude-opus-5-5"}, Operations: ops,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "host",
		})
		cohesionRecord(t, resStore, AccessPointKind, "agy", AccessPoint{
			ID: "agy", CallerKinds: []string{CallerUser},
			Models: []AccessPointModel{{Name: "claude-opus-5-5", SurfaceRef: "baic-tl", NativeModel: "claude-opus-5-5"}},
		})
		router := chi.NewRouter()
		router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
		h.MountAccessPointEndpoints(router)

		body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":20,"thinkingConfig":{"thinkingLevel":"HIGH","includeThoughts":true}}}`
		reqOK := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/claude-opus-5-5:generateContent", strings.NewReader(body))
		reqOK.Header.Set("Authorization", "Bearer jwt-bob")
		reqOK.Header.Set("Content-Type", "application/json")
		recOK := httptest.NewRecorder()
		router.ServeHTTP(recOK, reqOK)
		if recOK.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for valid thinkingLevel HIGH within maxOutputTokens=20, got %d %s", recOK.Code, recOK.Body.String())
		}
		attemptID := recOK.Header().Get(execution.AttemptHeader)
		if attemptID == "" {
			t.Fatal("missing X-Aiplex-Attempt-ID header on admitted thinkingLevel HIGH response")
		}
		info, err := qHost.Engines()["tenant"].GetAttempt(context.Background(), "tenant", attemptID)
		if err != nil {
			t.Fatalf("GetAttempt failed: %v", err)
		}
		if info.Decision.State != "settled" || info.Decision.Overrun || info.Demand.Bounds["output_tokens"] != 20 || info.Demand.Bounds["thought_tokens"] != 20 || info.Actual["output_tokens"] != 8 || info.Actual["thought_tokens"] != 10 {
			t.Fatalf("unexpected settled attempt state for thinkingLevel HIGH: %+v", info)
		}

		exceedCombined.Store(true)
		reqExceed := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/claude-opus-5-5:generateContent", strings.NewReader(body))
		reqExceed.Header.Set("Authorization", "Bearer jwt-bob")
		reqExceed.Header.Set("Content-Type", "application/json")
		recExceed := httptest.NewRecorder()
		router.ServeHTTP(recExceed, reqExceed)
		if recExceed.Code != http.StatusOK {
			t.Fatalf("expected 200 OK delivering upstream overrun response before quarantine, got %d %s", recExceed.Code, recExceed.Body.String())
		}
		overrunInfo, err := qHost.Engines()["tenant"].GetAttempt(context.Background(), "tenant", recExceed.Header().Get(execution.AttemptHeader))
		if err != nil {
			t.Fatalf("GetAttempt overrun failed: %v", err)
		}
		if overrunInfo.Decision.State != "settled" || overrunInfo.Actual["output_tokens"] != 15 || overrunInfo.Actual["thought_tokens"] != 10 {
			t.Fatalf("expected settled combined-output overrun preserving actual output=15 thought=10, got %+v", overrunInfo)
		}

		reqAfterQuarantine := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/claude-opus-5-5:generateContent", strings.NewReader(body))
		reqAfterQuarantine.Header.Set("Authorization", "Bearer jwt-alice")
		reqAfterQuarantine.Header.Set("Content-Type", "application/json")
		recAfterQuarantine := httptest.NewRecorder()
		router.ServeHTTP(recAfterQuarantine, reqAfterQuarantine)
		if recAfterQuarantine.Code != http.StatusServiceUnavailable || upstreamCalls.Load() != 2 {
			t.Fatalf("expected 503 quarantine with 2 total upstream calls after candidates+thoughts > maxOutputTokens, got status=%d calls=%d body=%s", recAfterQuarantine.Code, upstreamCalls.Load(), recAfterQuarantine.Body.String())
		}
	})

	t.Run("MultiSurfaceControlDisambiguationAndNoConfidentialSurfaceLeak", func(t *testing.T) {
		var euSelfAssignCalls atomic.Int32
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ":selfAssignLicense") {
				euSelfAssignCalls.Add(1)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		}))
		defer up.Close()

		t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
		resStore := resources.NewMemoryStore()
		iamStore := registry.NewMemoryStore()
		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "us-devs", Group: "us-devs", Role: models.RoleViewer,
			Scopes: []string{"llm:surface:baic-us:*", "llm:model:gemini-3.8-flash-low"},
		})
		now := time.Now().UTC()
		validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
			Verifier: multiCallerVerifier{
				now: func() time.Time { return now },
				users: map[string]struct {
					sub    string
					groups []any
				}{"jwt-alice": {sub: "alice", groups: []any{"us-devs"}}},
			},
			TrustedIssuers: []string{apIssuer}, WorkforcePoolID: "people", IsWorkforce: true,
		})
		rt, _ := connections.New(connections.Config{
			Network:    endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
			Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{up.URL}}},
		}, nil)
		h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
		h.ResolveAccess = validator.SyncUserScopes

		usOps, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeGetQuotaStatusOperation)
		execOps, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeGetQuotaStatusOperation, modelapi.BusinessAICodeFetchLicensesOperation, modelapi.BusinessAICodeSelfAssignLicenseOperation)

		cohesionRecord(t, resStore, "model-surface", "baic-us", ModelConnection{
			Surface: modelapi.Surface{
				ID: "baic-us", Protocol: modelapi.ProtocolBusinessAICode, Origin: up.URL, APIVersion: "v1beta",
				Project: "proj-us", Location: "us", Models: []string{"gemini-3.8-flash-low"}, Operations: usOps,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "host",
		})
		cohesionRecord(t, resStore, "model-surface", "baic-exec-secret", ModelConnection{
			Surface: modelapi.Surface{
				ID: "baic-exec-secret", Protocol: modelapi.ProtocolBusinessAICode, Origin: up.URL, APIVersion: "v1beta",
				Project: "proj-eu-secret", Location: "global", Models: []string{"claude-opus-5-5"}, Operations: execOps,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
			},
			IdentityRef: "host",
		})
		cohesionRecord(t, resStore, AccessPointKind, "agy", AccessPoint{
			ID: "agy", CallerKinds: []string{CallerUser},
			Models: []AccessPointModel{
				{Name: "gemini-3.8-flash-low", SurfaceRef: "baic-us", NativeModel: "gemini-3.8-flash-low"},
				{Name: "claude-opus-5-5", SurfaceRef: "baic-exec-secret", NativeModel: "claude-opus-5-5"},
			},
		})

		router := chi.NewRouter()
		router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
		h.MountAccessPointEndpoints(router)

		do := func(method, path, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer jwt-alice")
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			return w
		}

		wUSQuota := do("GET", "/ap/agy/v1beta/projects/proj-us/locations/us:fetchQuotaStatus", "")
		if wUSQuota.Code != http.StatusOK {
			t.Errorf("regional_control_disambiguation: observed HTTP %d %s for explicit /locations/us:fetchQuotaStatus; expected 200 OK", wUSQuota.Code, wUSQuota.Body.String())
		}

		wLic := do("GET", "/ap/agy/v1beta:fetchLicenses", "")
		if wLic.Code != http.StatusForbidden || strings.Contains(wLic.Body.String(), "baic-exec-secret") {
			t.Errorf("confidential_surface_id_leak: observed HTTP %d body %s; expected generic 403 without disclosing baic-exec-secret", wLic.Code, wLic.Body.String())
		}

		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "us-devs", Group: "us-devs", Role: models.RoleViewer,
			Scopes: []string{"llm:surface:baic-us:*", "llm:surface:baic-exec-secret:*", "llm:model:gemini-3.8-flash-low"},
		})
		wWrongRegionAssign := do("POST", "/ap/agy/v1main/projects/proj-us/locations/us:selfAssignLicense", `{"userTier":"gcp-ge-ultra-unapproved","project":"projects/other"}`)
		if wWrongRegionAssign.Code != http.StatusNotFound || euSelfAssignCalls.Load() > 0 {
			t.Errorf("cross_region_v1main_selfAssign_misroute: observed HTTP %d (upstream calls=%d); expected 404 and 0 upstream calls", wWrongRegionAssign.Code, euSelfAssignCalls.Load())
		}
	})

	t.Run("RoutedModelFailoverUserTierHooksAndPrimary503Preservation", func(t *testing.T) {
		var plusCalls atomic.Int32
		stdUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"code":503,"message":"std overloaded","status":"UNAVAILABLE"}}`)
		}))
		defer stdUp.Close()

		plusUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			plusCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"from plus"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"totalTokenCount":12}}`)
		}))
		defer plusUp.Close()

		t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
		resStore := resources.NewMemoryStore()
		iamStore := registry.NewMemoryStore()
		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "both-devs", Group: "both-devs", Role: models.RoleViewer,
			Scopes: []string{"llm:surface:baic-std:*", "llm:surface:baic-plus-secret:*", "llm:model:gemini-3.8-flash-low", "llm:model:claude-opus-5-5"},
		})
		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "std-only", Group: "std-only", Role: models.RoleViewer,
			Scopes: []string{"llm:surface:baic-std:*", "llm:model:gemini-3.8-flash-low"},
		})
		now := time.Now().UTC()
		validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
			Verifier: multiCallerVerifier{
				now: func() time.Time { return now },
				users: map[string]struct {
					sub    string
					groups []any
				}{
					"jwt-both":    {sub: "alice", groups: []any{"both-devs"}},
					"jwt-stdonly": {sub: "bob", groups: []any{"std-only"}},
				},
			},
			TrustedIssuers: []string{apIssuer}, WorkforcePoolID: "people", IsWorkforce: true,
		})
		rt, _ := connections.New(connections.Config{
			Network:    endpointpolicy.Config{AllowedOrigins: []string{stdUp.URL, plusUp.URL}, AllowLoopback: true},
			Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{stdUp.URL, plusUp.URL}}},
		}, nil)
		h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
		h.ResolveAccess = validator.SyncUserScopes

		ops, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
		cohesionRecord(t, resStore, "model-surface", "baic-std", ModelConnection{
			Surface: modelapi.Surface{
				ID: "baic-std", Protocol: modelapi.ProtocolBusinessAICode, Origin: stdUp.URL, APIVersion: "v1beta",
				Project: "ge-prod", Location: "us", Models: []string{"gemini-3.8-flash-low"}, Operations: ops,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "host",
		})
		cohesionRecord(t, resStore, "model-surface", "baic-plus-secret", ModelConnection{
			Surface: modelapi.Surface{
				ID: "baic-plus-secret", Protocol: modelapi.ProtocolBusinessAICode, Origin: plusUp.URL, APIVersion: "v1beta",
				Project: "ge-prod", Location: "us", Models: []string{"claude-opus-5-5"}, Operations: ops,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
			},
			IdentityRef: "host",
		})
		cohesionRecord(t, resStore, AccessPointKind, "agy", AccessPoint{
			ID: "agy", CallerKinds: []string{CallerUser},
			Models: []AccessPointModel{
				{
					Name: "workhorse",
					Backends: []routing.Backend{
						{SurfaceRef: "baic-std", NativeModel: "gemini-3.8-flash-low"},
						{SurfaceRef: "baic-plus-secret", NativeModel: "claude-opus-5-5"},
					},
					Routing: &routing.Routing{Strategy: routing.StrategyPriority},
				},
				{
					Name: "alias-plus", SurfaceRef: "baic-plus-secret", NativeModel: "claude-opus-5-5",
				},
			},
		})

		router := chi.NewRouter()
		router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
		h.MountAccessPointEndpoints(router)

		do := func(tok, path, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			return w
		}

		wBob := do("jwt-stdonly", "/ap/agy/v1beta/models/workhorse:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		if wBob.Code != http.StatusServiceUnavailable || strings.Contains(wBob.Body.String(), "baic-plus-secret") || strings.Contains(wBob.Body.String(), "claude-opus-5-5") {
			t.Errorf("ungranted_fallback_leak: observed HTTP %d body=%s; expected primary 503 without leaking fallback surface_ref/native_model", wBob.Code, wBob.Body.String())
		}

		rawHook, _ := json.Marshal(hooks.Policy{
			ID:     "req-size",
			Scope:  hooks.Scope{Kind: hooks.ScopeTenant},
			Planes: []string{hooks.PlaneModels},
			Hooks: []hooks.Hook{{
				ID: "sz", Type: hooks.TypeRedact, Phases: []string{hooks.PhaseRequest},
				Redact: &hooks.RedactConfig{Rules: []hooks.RedactRule{{ID: "aws", Builtin: "aws_access_key_id", Action: hooks.ActionDeny}}},
			}},
		})
		_, _ = resStore.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: hooks.Kind, ID: "req-size", Spec: rawHook}, 0)

		wHookFailover := do("jwt-both", "/ap/agy/v1beta/models/workhorse:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		if wHookFailover.Code != http.StatusOK {
			t.Errorf("hooked_baic_tier_failover: observed HTTP %d %s (X-Aiplex-Error-Code=%q); expected 200 OK failover",
				wHookFailover.Code, wHookFailover.Body.String(), wHookFailover.Header().Get("X-Aiplex-Error-Code"))
		}

		wNativeFailover := do("jwt-both", "/ap/agy/v1beta/projects/ge-prod/locations/us:generateContent", `{"aicode":{"experience":"workhorse"},"entitlement":{"userTier":"gcp-ge-standard-tier"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		if wNativeFailover.Code != http.StatusOK {
			t.Errorf("native_baic_tier_failover: observed HTTP %d %s; expected 200 OK failover across pinned UserTiers",
				wNativeFailover.Code, wNativeFailover.Body.String())
		}

		wDualAlias := do("jwt-both", "/ap/agy/v1beta/models/alias-plus:generateContent", `{"model":"models/alias-plus","aicode":{"experience":"alias-plus"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
		if wDualAlias.Code != http.StatusOK {
			t.Errorf("wire_genai_dual_model_aicode_alias: observed HTTP %d %s; expected 200 OK rewriting both model and aicode.experience", wDualAlias.Code, wDualAlias.Body.String())
		}
	})

	t.Run("TelemetryVerbAllowlistTokenBudgetsOnControlOpsAndClaudeCacheWrites", func(t *testing.T) {
		var emitCacheWrite atomic.Bool
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, ":fetchLicenses") {
				_, _ = io.WriteString(w, `{"licenses":[{"tier":"gcp-ge-standard-tier"}]}`)
				return
			}
			if emitCacheWrite.Load() {
				_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"cached"}]}}],"usageMetadata":{"promptTokenCount":20,"cache_creation_input_tokens":15,"candidatesTokenCount":5,"totalTokenCount":25}}}`)
				return
			}
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":5,"totalTokenCount":25}}}`)
		}))
		defer up.Close()

		t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
		now := time.Now().UTC()
		resStore := resources.NewMemoryStore()
		iamStore := registry.NewMemoryStore()
		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "admins", Group: "admins", Role: models.RoleAdmin,
			Scopes: []string{"aiplex:quota:*", "llm:surface:baic-global:*", "llm:model:claude-opus-5-5"},
		})
		validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
			Verifier: multiCallerVerifier{
				now: func() time.Time { return now },
				users: map[string]struct {
					sub    string
					groups []any
				}{"jwt-admin": {sub: "admin", groups: []any{"admins"}}},
			},
			TrustedIssuers: []string{apIssuer}, WorkforcePoolID: "people", IsWorkforce: true,
		})
		rt, _ := connections.New(connections.Config{
			Network:    endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
			Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{up.URL}}},
		}, nil)

		tokenMetersWithCacheWrite := map[string]string{
			"requests": "requests", "uncached_input_tokens": "uncached_input_tokens",
			"cached_tokens": "cached_tokens", "cache_write_tokens": "cache_write_tokens",
			"output_tokens": "output_tokens", "thought_tokens": "thought_tokens",
		}
		qPolicy := quotaplex.Policy{
			Version: quotaplex.Version, TenantID: "tenant", ID: "p-b", Revision: 1, EffectiveAt: now.Add(-time.Hour),
			Meters: map[string]quotaplex.Meter{
				"requests":              {ID: "requests", Unit: "requests"},
				"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens"},
				"cached_tokens":         {ID: "cached_tokens", Unit: "tokens"},
				"cache_write_tokens":    {ID: "cache_write_tokens", Unit: "tokens"},
				"output_tokens":         {ID: "output_tokens", Unit: "tokens"},
				"thought_tokens":        {ID: "thought_tokens", Unit: "tokens"},
			},
			Accounts:    []quotaplex.Account{{ID: "corp", TenantWide: true}},
			Concurrency: []quotaplex.ConcurrencyRule{{ID: "c1", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}},
		}
		qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
			Tenants: []QuotaTenantConfig{{Policy: qPolicy, Activate: true}},
			Bindings: []QuotaBinding{
				{
					ID: "b-gen", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-global",
					OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
					BillingAccount: "ge-prod", Region: "global", Model: "claude-opus-5-5", ModelVersion: "claude-opus-5-5",
					Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMetersWithCacheWrite,
				},
				{
					ID: "b-lic", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-global",
					OperationID: modelapi.BusinessAICodeFetchLicensesOperation, Provider: modelapi.ProviderBusinessAICode,
					BillingAccount: "ge-prod", Region: "global", Profile: quotaProfileRequests,
					FundingAccountID: "corp", Meters: map[string]string{"requests": "requests"},
				},
			},
		}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, &quotaHostTestBounds{input: 50, expiry: now.Add(time.Hour)})
		if err != nil {
			t.Fatalf("NewQuotaHost rejected cache_write_tokens on quotaProfileGeminiAgentic: %v", err)
		}

		h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
		h.Quota = qHost
		h.ResolveAccess = validator.SyncUserScopes
		h.AttachBudgets()
		h.budgetCache().Now = func() time.Time { return now }

		ops, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeFetchLicensesOperation)
		cohesionRecord(t, resStore, "model-surface", "baic-global", ModelConnection{
			Surface: modelapi.Surface{
				ID: "baic-global", Protocol: modelapi.ProtocolBusinessAICode, Origin: up.URL, APIVersion: "v1beta",
				Project: "ge-prod", Location: "global", Models: []string{"claude-opus-5-5"}, Operations: ops,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "host",
		})
		cohesionRecord(t, resStore, AccessPointKind, "agy", AccessPoint{
			ID: "agy", CallerKinds: []string{CallerUser},
			Models: []AccessPointModel{{Name: "claude-opus-5-5", SurfaceRef: "baic-global", NativeModel: "claude-opus-5-5"}},
		})

		router := chi.NewRouter()
		router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
		h.MountAccessPointEndpoints(router)
		router.Route("/api/v1", func(r chi.Router) { h.MountBudgets(r) })

		do := func(method, path, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer jwt-admin")
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			return w
		}

		for _, badVerb := range []string{"/ap/agy/v1beta:sendTelemetry", "/ap/agy/v1main:sendTelemetry", "/ap/agy/v1beta:SelfAssignLicense", "/ap/agy/v1beta:GenerateContent"} {
			wBad := do("POST", badVerb, `{}`)
			if wBad.Code != http.StatusNotFound {
				t.Errorf("telemetry_verb_fail_open: POST %s answered HTTP %d %s; expected 404 UNSUPPORTED_OPERATION", badVerb, wBad.Code, strings.TrimSpace(wBad.Body.String()))
			}
		}

		emitCacheWrite.Store(true)
		wCacheWrite := do("POST", "/ap/agy/v1beta/models/claude-opus-5-5:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10}}`)
		if wCacheWrite.Code != http.StatusOK {
			t.Errorf("claude_3p_cache_write_unmetered: observed HTTP %d %s (X-Aiplex-Error-Code=%q); expected 200 OK",
				wCacheWrite.Code, strings.TrimSpace(wCacheWrite.Body.String()), wCacheWrite.Header().Get("X-Aiplex-Error-Code"))
		}
		emitCacheWrite.Store(false)

		wPutBudget := do("PUT", "/api/v1/budgets/ge-seat-pool-7d", `{
			"id":"ge-seat-pool-7d",
			"display_name":"Gemini Enterprise 7-day rolling pool",
			"partition":"per_principal",
			"limit":{"unit":"tokens","amount":"5000000"},
			"window":{"kind":"rolling","hours":168},
			"members":{"access_points":["agy"],"providers":["google-businessaicode"]}
		}`)
		if wPutBudget.Code != http.StatusOK {
			t.Fatalf("PUT budget failed: %d %s", wPutBudget.Code, wPutBudget.Body.String())
		}
		wLicUnderTokenBudget := do("GET", "/ap/agy/v1beta:fetchLicenses", "")
		if wLicUnderTokenBudget.Code != http.StatusOK {
			t.Errorf("token_budget_breaks_fetchLicenses: observed HTTP %d %s (X-Aiplex-Error-Code=%q); expected 200 OK",
				wLicUnderTokenBudget.Code, strings.TrimSpace(wLicUnderTokenBudget.Body.String()), wLicUnderTokenBudget.Header().Get("X-Aiplex-Error-Code"))
		}
	})

	t.Run("VersionlessBAICSettlementAndResponseCacheUnderQuota", func(t *testing.T) {
		var calls atomic.Int32
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"cached answer"}]}}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":4,"totalTokenCount":16}}`)
		}))
		defer up.Close()

		t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
		now := time.Now().UTC()
		resStore := resources.NewMemoryStore()
		iamStore := registry.NewMemoryStore()
		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "devs", Group: "devs", Role: models.RoleViewer,
			Scopes: []string{"llm:surface:baic-c:*", "llm:model:gemini-3.8-flash-low", "llm:model:claude-opus-5-5"},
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
			"requests": "requests", "uncached_input_tokens": "uncached_input_tokens",
			"cached_tokens": "cached_tokens", "output_tokens": "output_tokens", "thought_tokens": "thought_tokens",
		}
		qPolicy := quotaplex.Policy{
			Version: quotaplex.Version, TenantID: "tenant", ID: "p-cache", Revision: 1, EffectiveAt: now.Add(-time.Hour),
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
				{
					ID: "b-c", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-c",
					OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
					BillingAccount: "ge-prod", Region: "global", Model: "gemini-3.8-flash-low", ModelVersion: "gemini-3.8-flash-low",
					Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMeters,
				},
				{
					ID: "b-ver", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-c",
					OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
					BillingAccount: "ge-prod", Region: "global", Model: "claude-opus-5-5", ModelVersion: "claude-opus-5-5-20261101",
					Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMeters,
				},
			},
		}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, &quotaHostTestBounds{input: 50, expiry: now.Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}

		h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
		h.Quota = qHost
		h.ResolveAccess = validator.SyncUserScopes
		cacheLedger := attachLedger(t, h)

		ops, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
		cohesionRecord(t, resStore, "model-surface", "baic-c", ModelConnection{
			Surface: modelapi.Surface{
				ID: "baic-c", Protocol: modelapi.ProtocolBusinessAICode, Origin: up.URL, APIVersion: "v1beta",
				Project: "ge-prod", Location: "global", Models: []string{"gemini-3.8-flash-low", "claude-opus-5-5"}, Operations: ops,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "host",
		})
		cohesionRecord(t, resStore, AccessPointKind, "agy", AccessPoint{
			ID: "agy", CallerKinds: []string{CallerUser},
			Models: []AccessPointModel{
				{
					Name: "gemini-3.8-flash-low", SurfaceRef: "baic-c", NativeModel: "gemini-3.8-flash-low",
					Cache: &routing.Cache{TTL: "5m", Scope: routing.CacheScopeAccessPoint},
				},
				{
					Name: "claude-opus-5-5", SurfaceRef: "baic-c", NativeModel: "claude-opus-5-5",
				},
			},
		})
		router := chi.NewRouter()
		router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
		h.MountAccessPointEndpoints(router)

		body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":10}}`
		for i := 0; i < 2; i++ {
			req := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/gemini-3.8-flash-low:generateContent", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer jwt-alice")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("cache call #%d: %d %s", i+1, rec.Code, rec.Body.String())
			}
		}

		for i, wantCache := range []string{"miss", "hit"} {
			nativeReq := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(`{"aicode":{"experience":"gemini-3.8-flash-low"},"contents":[{"role":"user","parts":[{"text":"native-cache"}]}],"generationConfig":{"maxOutputTokens":10}}`))
			nativeReq.Header.Set("Authorization", "Bearer jwt-alice")
			nativeReq.Header.Set("Content-Type", "application/json")
			nativeRec := httptest.NewRecorder()
			router.ServeHTTP(nativeRec, nativeReq)
			if nativeRec.Code != http.StatusOK || nativeRec.Header().Get("X-Aiplex-Cache") != wantCache {
				t.Errorf("wire_baic_cache #%d: status=%d X-Aiplex-Cache=%q, want 200/%q", i+1, nativeRec.Code, nativeRec.Header().Get("X-Aiplex-Cache"), wantCache)
			}
		}

		verReq := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/claude-opus-5-5:generateContent", strings.NewReader(body))
		verReq.Header.Set("Authorization", "Bearer jwt-alice")
		verReq.Header.Set("Content-Type", "application/json")
		verRec := httptest.NewRecorder()
		router.ServeHTTP(verRec, verReq)
		if verRec.Code != http.StatusOK {
			t.Errorf("dated_model_version_settlement: observed HTTP %d %s (X-Aiplex-Error-Code=%q); expected 200 OK",
				verRec.Code, strings.TrimSpace(verRec.Body.String()), verRec.Header().Get("X-Aiplex-Error-Code"))
		}

		for _, r := range cacheLedger() {
			if r.Cache != nil && r.Cache.Status == usageledger.CacheHit && r.CachedResponseUsage == nil {
				t.Errorf("cached_response_usage_nil_under_quota: observed CachedResponseUsage=nil on cache hit record")
			}
			if r.Status == usageledger.StatusOK && r.ModelID == "gemini-3.8-flash-low" && (r.Cache == nil || r.Cache.Status == usageledger.CacheMiss) {
				if r.Usage == nil || r.Usage.InputTokens == nil || *r.Usage.InputTokens != 12 {
					t.Errorf("unexpected miss InputTokens (must not double count): %+v", r.Usage)
				}
			}
		}
	})
}

func TestBusinessAICodeCarbonInterrogateSecurityAndConnectRegressions(t *testing.T) {
	t.Run("WIFSTSInboundJWTNeverExfiltratesOpaqueToken", func(t *testing.T) {
		var mu sync.Mutex
		var leakedSubjectTokens []string
		stsUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(body))
			mu.Lock()
			leakedSubjectTokens = append(leakedSubjectTokens, vals.Get("subject_token"))
			mu.Unlock()
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
		}))
		defer stsUp.Close()

		baicUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"licenses":[]}`)
		}))
		defer baicUp.Close()

		iamStore := registry.NewMemoryStore()
		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "eng", Group: "eng-devs", Role: models.RoleViewer, Scopes: []string{"llm:surface:baic-wif:*", "llm:model:gemini-2.5-pro"},
		})
		validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
			TrustedIssuers: []string{apIssuer},
			Sources: []auth.IdentitySource{{
				Issuer:      apIssuer,
				Verifier:    testOpaqueAPKeyVerifier{exp: time.Now().UTC().Add(time.Hour)},
				PoolID:      "people",
				IsWorkforce: true,
			}},
		})
		allowed := []string{stsUp.URL, baicUp.URL}
		rt, err := connections.New(connections.Config{
			Network: endpointpolicy.Config{AllowedOrigins: allowed, AllowLoopback: true},
			Identities: []connections.Identity{{
				ID: "wif-sts", TenantID: "tenant", Type: "gcp-wif-sts",
				Audience: "//iam.googleapis.com/locations/global/workforcePools/people/providers/oidc",
				TokenURL: stsUp.URL + "/sts/token", SubjectTokenSource: "inbound_jwt", AllowedOrigins: allowed,
			}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		resStore := resources.NewMemoryStore()
		h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
		ops, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeFetchLicensesOperation)
		cohesionRecord(t, resStore, "model-surface", "baic-wif", ModelConnection{
			Surface: modelapi.Surface{
				ID: "baic-wif", Protocol: modelapi.ProtocolBusinessAICode, Origin: baicUp.URL, APIVersion: "v1beta",
				Project: "p", Location: "global", Models: []string{"gemini-2.5-pro"}, Operations: ops,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "wif-sts",
		})
		cohesionRecord(t, resStore, AccessPointKind, "agy-wif", AccessPoint{
			ID: "agy-wif", CallerKinds: []string{CallerUser},
			Models: []AccessPointModel{{Name: "gemini-2.5-pro", SurfaceRef: "baic-wif", NativeModel: "gemini-2.5-pro"}},
		})

		router := chi.NewRouter()
		router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
		h.MountAccessPointEndpoints(router)

		req := httptest.NewRequest("GET", "/ap/agy-wif/v1beta:fetchLicenses", nil)
		req.Header.Set("X-Goog-Api-Key", "aiplex_ap_opaque_secret_999")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		mu.Lock()
		defer mu.Unlock()
		if len(leakedSubjectTokens) > 0 {
			t.Fatalf("gcp-wif-sts exfiltrated non-JWT opaque caller token to external GCP STS endpoint: %v", leakedSubjectTokens)
		}
		if rec.Code == http.StatusOK {
			t.Fatalf("expected non-200 failure when opaque token cannot be exchanged via inbound_jwt, got 200")
		}
	})

	t.Run("OAuthTokenQueryRefusalAndMultiValueAuthorizationGuard", func(t *testing.T) {
		var gotUpstreamRawQuery string
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotUpstreamRawQuery = r.URL.RawQuery
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"licenses":[]}`)
		}))
		defer up.Close()

		iamStore := registry.NewMemoryStore()
		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "eng", Group: "eng-devs", Role: models.RoleViewer, Scopes: []string{"llm:surface:baic-g:*", "llm:model:gemini-2.5-pro"},
		})
		now := time.Now().UTC()
		validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
			Verifier: multiCallerVerifier{
				now: func() time.Time { return now },
				users: map[string]struct {
					sub    string
					groups []any
				}{"jwt-alice": {sub: "alice", groups: []any{"eng-devs"}}},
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
		t.Setenv("COHESION_HOST_CREDENTIAL", "tok")

		resStore := resources.NewMemoryStore()
		h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
		ops, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeFetchLicensesOperation)
		cohesionRecord(t, resStore, "model-surface", "baic-g", ModelConnection{
			Surface: modelapi.Surface{
				ID: "baic-g", Protocol: modelapi.ProtocolBusinessAICode, Origin: up.URL, APIVersion: "v1beta",
				Project: "p", Location: "global", Models: []string{"gemini-2.5-pro"}, Operations: ops,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "host",
		})
		cohesionRecord(t, resStore, AccessPointKind, "agy", AccessPoint{
			ID: "agy", CallerKinds: []string{CallerUser},
			Models: []AccessPointModel{{Name: "gemini-2.5-pro", SurfaceRef: "baic-g", NativeModel: "gemini-2.5-pro"}},
		})

		router := chi.NewRouter()
		router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, true))
		h.MountAccessPointEndpoints(router)
		router.Route("/api/v1", func(r chi.Router) {
			r.Use(RequireIdentity(true))
			h.MountAccessPoints(r)
		})

		for _, query := range []string{"oauth_token=secret-oauth-tok", "OAuth_Token=secret-oauth-tok", "Key=secret-oauth-tok"} {
			req1 := httptest.NewRequest("GET", "/ap/agy/v1beta:fetchLicenses?"+query, nil)
			req1.Header.Set("Authorization", "Bearer jwt-alice")
			rec1 := httptest.NewRecorder()
			router.ServeHTTP(rec1, req1)
			if rec1.Code != http.StatusUnauthorized || rec1.Header().Get("X-Aiplex-Error-Code") != "UNAUTHENTICATED" || strings.Contains(gotUpstreamRawQuery, "secret-oauth-tok") {
				t.Fatalf("?%s not refused cleanly: code=%d errCode=%q rawQuery=%q", query, rec1.Code, rec1.Header().Get("X-Aiplex-Error-Code"), gotUpstreamRawQuery)
			}
		}

		for _, authHeaders := range [][]string{
			{"", "Bearer invalid-token"},
			{"Bearer jwt-alice", "Bearer invalid-token"},
		} {
			req2 := httptest.NewRequest("GET", "/api/v1/access-points/", nil)
			req2.Header["Authorization"] = authHeaders
			rec2 := httptest.NewRecorder()
			router.ServeHTTP(rec2, req2)
			if rec2.Code != http.StatusUnauthorized {
				t.Fatalf("multi-value Authorization=%v returned %d, expected 401", authHeaders, rec2.Code)
			}
		}
	})

	t.Run("TracedAccessPointRefusalPreservesGoogleRPCErrorShape", func(t *testing.T) {
		f := newAPFixture(t)
		ops, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
		f.put("model-surface", "baic-s", ModelConnection{
			Surface: modelapi.Surface{
				ID: "baic-s", Protocol: modelapi.ProtocolBusinessAICode, Origin: f.upstream.URL, APIVersion: "v1beta",
				Project: "p", Location: "global", Models: []string{"gemini-2.5-pro"}, Operations: ops,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "host",
		})
		f.put(AccessPointKind, "agy", AccessPoint{
			ID: "agy", CallerKinds: []string{CallerUser},
			Models: []AccessPointModel{{Name: "gemini-2.5-pro", SurfaceRef: "baic-s", NativeModel: "gemini-2.5-pro"}},
		})
		f.as(apUser("alice", "platform-eng"), append([]string{"llm:surface:baic-s:*", "llm:model:gemini-2.5-pro"}, apAllScopes...)...)

		tracedRouter := Tracing(f.router)
		req := httptest.NewRequest("POST", "/ap/agy/v1beta/models/gemini-2.5-pro:generateContent",
			strings.NewReader(`{"entitlement":{"userTier":"gcp-ge-ultra-wrong"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer valid")
		req.Header.Set("Traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
		rec := httptest.NewRecorder()
		tracedRouter.ServeHTTP(rec, req)

		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if _, hasGoogleError := body["error"]; !hasGoogleError {
			t.Fatalf("WireGenAI refusal lost Google RPC error shape when TraceID is active: status=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("QuotaHostReauthorizeCanonicalizesEmptySlices", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"licenses":[]}`)
		}))
		defer up.Close()

		now := time.Now().UTC()
		policy := quotaplex.Policy{
			Version: quotaplex.Version, TenantID: "tenant", ID: "pol", Revision: 1, EffectiveAt: now.Add(-time.Hour),
			Meters: map[string]quotaplex.Meter{
				"requests": {ID: "requests", Unit: "requests", Billable: true},
				"usd":      {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
			},
			PriceBooks: []quotaplex.PriceBook{{
				ID: "free", Revision: 1,
				Match:  quotaplex.Match{Plane: "llmplex", Provider: modelapi.ProviderBusinessAICode, Operation: modelapi.BusinessAICodeFetchLicensesOperation},
				Prices: []quotaplex.UnitPrice{{MeterID: "requests", MoneyMeterID: "usd", Numerator: 0, Denominator: 1}},
			}},
			Accounts:    []quotaplex.Account{{ID: "corp", TenantWide: true}},
			Concurrency: []quotaplex.ConcurrencyRule{{ID: "c", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 8}},
		}
		qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
			Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}},
			Bindings: []QuotaBinding{{
				ID: "lic", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-lic",
				OperationID: modelapi.BusinessAICodeFetchLicensesOperation, Provider: modelapi.ProviderBusinessAICode,
				BillingAccount: "p", Region: "global", Profile: quotaProfileRequests,
				FundingAccountID: "corp", Meters: map[string]string{"requests": "requests"},
			}},
		}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
		if err != nil {
			t.Fatal(err)
		}

		rt, err := connections.New(connections.Config{
			Network:    endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
			Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{up.URL}}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("COHESION_HOST_CREDENTIAL", "tok")

		iamStore := registry.NewMemoryStore()
		_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
			ID: "eng", Group: "eng-devs", Role: models.RoleViewer, Scopes: []string{"llm:surface:baic-lic:*"},
		})
		validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
			Verifier: multiCallerVerifier{
				now: func() time.Time { return now },
				users: map[string]struct {
					sub    string
					groups []any
				}{"jwt-alice": {sub: "alice", groups: []any{"eng-devs"}}},
			},
			TrustedIssuers: []string{apIssuer}, WorkforcePoolID: "people", IsWorkforce: true,
		})

		resStore := resources.NewMemoryStore()
		h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
		h.Quota = qHost
		h.ResolveAccess = validator.SyncUserScopes

		rawSpec := []byte(fmt.Sprintf(`{"surface":{"id":"baic-lic","protocol":"google-businessaicode","origin":%q,"api_version":"v1beta","project":"p","location":"global","models":[],"operations":[{"id":"businessaicode.fetchLicenses","method":"GET","path":"/{version}:fetchLicenses","transport":"http","action":"read","source_url":"https://docs.cloud.google.com/gemini/enterprise/docs/business-audit-logging"}]},"identity_ref":"host"}`, up.URL))
		if err := h.validate(context.Background(), "tenant", "model-surface", "baic-lic", rawSpec); err != nil {
			t.Fatalf("validate: %v", err)
		}
		if _, err := resStore.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: "model-surface", ID: "baic-lic", Spec: rawSpec}, 0); err != nil {
			t.Fatal(err)
		}

		router := chi.NewRouter()
		router.Use(RequestID, WIFAuthMode(validator, false), RequireIdentity(false))
		router.Handle("/api/v1/llm/native/{id}/*", http.HandlerFunc(h.NativeModel))

		req := httptest.NewRequest("GET", "/api/v1/llm/native/baic-lic/v1beta:fetchLicenses", nil)
		req.Header.Set("Authorization", "Bearer jwt-alice")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("QuotaHost reauthorize rejected valid surface stored with models:[]: %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("OverviewConnectResolveDestinationSlashAliasesAndDottedBranchyardTOML", func(t *testing.T) {
		f := newAPFixture(t)
		f.h.PublicURL = "https://gateway.corp.example"
		ops, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation)
		if err != nil {
			t.Fatal(err)
		}
		surf := modelapi.Surface{
			ID:         "baic-tiers",
			Protocol:   modelapi.ProtocolBusinessAICode,
			Origin:     f.upstream.URL,
			APIVersion: "v1beta",
			Project:    "corp-proj",
			Location:   "global",
			Models:     []string{"gemini-2.5-pro"},
			Operations: ops,
			BusinessAICode: &modelapi.BusinessAICodeConfig{
				AllowedUserTiers: []string{"gcp-ge-standard-tier", "gcp-ge-plus-tier"},
			},
		}
		f.put("model-surface", "baic-tiers", ModelConnection{Surface: surf, IdentityRef: "host"})
		f.put(AccessPointKind, "agy-tiers", AccessPoint{
			ID:          "agy-tiers",
			CallerKinds: []string{CallerUser},
			Models:      []AccessPointModel{{Name: "gemini-2.5-pro", SurfaceRef: "baic-tiers", NativeModel: "gemini-2.5-pro"}},
		})
		f.put(AccessPointKind, "agy.v2", AccessPoint{
			ID:          "agy.v2",
			CallerKinds: []string{CallerUser},
			Models:      []AccessPointModel{{Name: "google/gemini-2.5-pro", SurfaceRef: "baic-tiers", NativeModel: "gemini-2.5-pro"}},
		})
		overview := NewOverviewHandler(f.h, nil, nil, nil)
		rOv := chi.NewRouter()
		rOv.Get("/overview/access-points/{id}/connect", overview.Connect)

		for _, apID := range []string{"agy-tiers", "agy.v2"} {
			reqGen := httptest.NewRequest("GET", "/overview/access-points/"+apID+"/connect", nil)
			recGen := httptest.NewRecorder()
			rOv.ServeHTTP(recGen, reqGen)
			var connGen OverviewConnect
			_ = json.Unmarshal(recGen.Body.Bytes(), &connGen)
			if len(connGen.BaseURLs) == 0 || strings.Contains(strings.Join(connGen.Notes, " "), "No model is reachable through this access point") {
				t.Fatalf("%s generic connect failed: BaseURLs=%v Notes=%v", apID, connGen.BaseURLs, connGen.Notes)
			}
			if apID == "agy.v2" && strings.Contains(strings.Join(connGen.Models[0].Protocols, ","), WireGenAI) {
				t.Fatalf("slash model alias %q must not advertise %s: %v", connGen.Models[0].Name, WireGenAI, connGen.Models[0].Protocols)
			}
			for _, clientID := range []string{"antigravity", "antigravity-acp"} {
				reqC := httptest.NewRequest("GET", "/overview/access-points/"+apID+"/connect?client="+clientID, nil)
				recC := httptest.NewRecorder()
				rOv.ServeHTTP(recC, reqC)
				if recC.Code != http.StatusOK {
					t.Fatalf("%s connect?client=%s returned %d: %s", apID, clientID, recC.Code, recC.Body.String())
				}
			}
		}

		for _, profileID := range []string{"antigravity", "antigravity-acp", "gemini-cli"} {
			reg := clientplex.Registration{
				ID:               "reg-" + profileID,
				ProfileID:        profileID,
				Mode:             "gateway",
				Protocol:         clientplex.GenAI,
				DestinationRef:   "baic-tiers",
				PrincipalBinding: "principal:dev",
				ModelID:          "gemini-2.5-pro",
				AuthMode:         "gateway-key",
				CredentialEnv:    "AIPLEX_TOKEN",
				CredentialRef:    "aiplex-token",
			}
			if _, err := clientplex.BuildPlan(context.Background(), "tenant", reg, f.h); err != nil {
				t.Fatalf("ResolveDestination + clientplex.BuildPlan rejected google-businessaicode surface for %s: %v", profileID, err)
			}
		}

		snippets, _, st, _ := overviewBranchyardSnippets(OverviewConnect{
			AccessPointID: "agy.v2",
			Models:        []OverviewConnectModel{{Name: "claude-sonnet-4-5", Protocols: []string{WireAnthropic}}},
		}, "https://gateway.corp.example/ap/agy.v2")
		wantBackend := fmt.Sprintf(`[models.backends.%q]`, branchyardBackendName("agy.v2", "anthropic"))
		if st != 0 || len(snippets) != 1 || !strings.Contains(snippets[0].Content, wantBackend) || !strings.Contains(snippets[0].Content, `url = "https://gateway.corp.example/ap/agy.v2"`) || branchyardBackendName("agy.v2", "anthropic") == branchyardBackendName("agy_v2", "anthropic") {
			t.Fatalf("unexpected dotted AP Branchyard TOML snippet: status=%d snippets=%+v", st, snippets)
		}
	})
}
