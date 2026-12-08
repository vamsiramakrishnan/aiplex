package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestInterrogate_UnauthorizedBridgeFailClosedAndOptInGovernance(t *testing.T) {
	f := newAPFixture(t)
	installProviderCredentials(t, f.h)

	// Add an Anthropic direct Messages surface ("anth-direct") supporting claude-opus-4-6.
	anthOps, err := modelapi.SelectProviderOperations(modelapi.ProviderAnthropic, "anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	anthSurf := modelapi.Surface{
		ID:         "anth-direct",
		Protocol:   clientplex.Messages,
		Origin:     f.upstream.URL,
		Models:     []string{"claude-opus-4-6"},
		Operations: anthOps,
		Provider:   &modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"},
	}
	f.put("model-surface", "anth-direct", ModelConnection{Surface: anthSurf, Auth: anthropicRef})

	// 1. Sending Anthropic wire payload (x-api-key + /v1/messages) to OpenAI or Gemini AP model with Bridge=="" MUST fail closed (0 upstream hits).
	before := len(f.upstreamCalls())
	for _, tc := range []struct {
		name  string
		path  string
		model string
	}{
		{"anthropic_to_openai_chat", "/ap/ide/v1/messages", "chat-model"},
		{"anthropic_to_gemini", "/ap/ide/v1/messages", "gemini-pro"},
		{"openai_to_gemini", "/ap/ide/v1/chat/completions", "gemini-pro"},
		{"genai_to_openai", "/ap/ide/v1beta/models/chat-model:generateContent", "chat-model"},
	} {
		t.Run("no_bridge_"+tc.name, func(t *testing.T) {
			f.as(apUser("alice", "platform-eng"), append(apAllScopes, "llm:surface:anth-direct:anthropic.messages", "llm:model:claude-opus-4-6")...)
			body := `{"model":"` + tc.model + `","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
			if tc.name == "genai_to_openai" {
				body = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
			}
			w := f.do(http.MethodPost, tc.path, body, "X-Api-Key", "spoofed-key", "Anthropic-Version", "2023-06-01")
			if w.Code < 400 || w.Code >= 500 {
				t.Fatalf("expected 4xx fail-closed when Bridge==\"\" for %s, got %d (%s)", tc.name, w.Code, w.Body.String())
			}
			if len(f.upstreamCalls()) != before {
				t.Fatalf("upstream called without opt-in Bridge for %s", tc.name)
			}
		})
	}

	// 2. AccessPoint validation/decode MUST reject invalid Bridge strings and Bridge on non-Anthropic surfaces.
	badAPs := []map[string]any{
		{
			"id": "bad-bridge-1", "display_name": "Bad", "caller_kinds": []string{"user"},
			"models": []map[string]any{{"name": "m1", "surface_ref": "anth-direct", "native_model": "claude-opus-4-6", "bridge": "anthropic-to-openai"}},
		},
		{
			"id": "bad-bridge-2", "display_name": "Bad", "caller_kinds": []string{"user"},
			"models": []map[string]any{{"name": "m1", "surface_ref": "anth-direct", "native_model": "claude-opus-4-6", "bridge": "auto"}},
		},
		{
			"id": "bad-bridge-3", "display_name": "Bad", "caller_kinds": []string{"user"},
			"models": []map[string]any{{"name": "m1", "surface_ref": "anth-direct", "native_model": "claude-opus-4-6", "bridge": "genai-to-anthropic "}},
		},
		{
			"id": "bad-bridge-target-openai", "display_name": "Bad", "caller_kinds": []string{"user"},
			"models": []map[string]any{{"name": "m1", "surface_ref": "chat", "native_model": "chat-model", "bridge": bridge.OpenAIChatToAnthropic}},
		},
		{
			"id": "bad-bridge-target-genai", "display_name": "Bad", "caller_kinds": []string{"user"},
			"models": []map[string]any{{"name": "m1", "surface_ref": "genai", "native_model": "gemini-2.5-pro", "bridge": bridge.GenAIToAnthropic}},
		},
		{
			"id": "bad-routed-bridge", "display_name": "Bad", "caller_kinds": []string{"user"},
			"models": []map[string]any{{
				"name":   "m1",
				"bridge": bridge.GenAIToAnthropic,
				"backends": []map[string]any{
					{"surface_ref": "anth-direct", "native_model": "claude-opus-4-6", "weight": 1},
					{"surface_ref": "genai", "native_model": "gemini-2.5-pro", "weight": 1},
				},
			}},
		},
	}
	for i, spec := range badAPs {
		raw, _ := json.Marshal(spec)
		w := f.do(http.MethodPut, "/api/v1/access-points/"+spec["id"].(string), string(raw), "If-Match", `"0"`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("badAPs[%d] returned %d, want 400 (%s)", i, w.Code, w.Body.String())
		}
	}

	// 3. Opt-in Bridge AP: verify AccessPolicy denial and Quota bounds enforce BEFORE upstream dispatch.
	bridgedSpecRaw, _ := json.Marshal(AccessPoint{
		ID:          "bridged-ap",
		DisplayName: "Bridged AP",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-via-claude", SurfaceRef: "anth-direct", NativeModel: "claude-opus-4-6", Bridge: bridge.GenAIToAnthropic},
			{Name: "openai-via-claude", SurfaceRef: "anth-direct", NativeModel: "claude-opus-4-6", Bridge: bridge.OpenAIChatToAnthropic},
		},
	})
	if wPutAP := f.do(http.MethodPut, "/api/v1/access-points/bridged-ap", string(bridgedSpecRaw), "If-Match", `"0"`); wPutAP.Code != http.StatusCreated && wPutAP.Code != http.StatusOK {
		t.Fatalf("PUT bridged-ap = %d (%s)", wPutAP.Code, wPutAP.Body.String())
	}

	// Attach tight QuotaHost covering anthropic.messages with max 100 output tokens.
	now := time.Now().UTC()
	qPolicy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "bridge-quota",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens"},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens"},
			"cache_write_tokens":    {ID: "cache_write_tokens", Unit: "tokens"},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens"},
		},
		Accounts: []quotaplex.Account{{ID: "team", Priority: 10, TenantWide: true}},
		Budgets: []quotaplex.BudgetRule{
			{ID: "out-cap", Scope: quotaplex.Scope{Kind: "tenant"}, MeterID: "output_tokens", Limit: 100, Period: quotaplex.Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(time.Hour)}},
		},
		Rates:       []quotaplex.RateRule{{ID: "r1", Scope: quotaplex.Scope{Kind: "tenant"}, MeterID: "requests", Rate: 100, Interval: time.Second, Burst: 100, Basis: "admitted"}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "c1", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 4}},
	}
	authority := &quotaHostTestBounds{input: 10, expiry: now.Add(time.Hour)}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		MaxMembershipAge: 5 * time.Minute,
		Tenants:          []QuotaTenantConfig{{Policy: qPolicy, Activate: true}},
		Bindings: []QuotaBinding{{
			ID:           "anth-msg",
			TenantID:     "tenant",
			Plane:        "llmplex",
			ResourceID:   "anth-direct",
			OperationID:  "anthropic.messages",
			Model:        "claude-opus-4-6",
			Profile:      quotaProfileAnthropic,
			Provider:     "anthropic",
			ModelVersion: "claude-opus-4-6",
			Meters: map[string]string{
				"requests":              "requests",
				"uncached_input_tokens": "uncached_input_tokens",
				"cached_tokens":         "cached_tokens",
				"cache_write_tokens":    "cache_write_tokens",
				"output_tokens":         "output_tokens",
			},
		}},
	}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, authority)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Quota = qHost

	// Set identity with valid membership claims for QuotaHost.
	id := quotaHostTestIdentity(t, now, nil)
	f.as(id, "llm:surface:anth-direct:anthropic.messages", "llm:model:claude-opus-4-6")

	// 3a. Quota bounds must reject smuggled/over-ceiling bridged request BEFORE upstream dispatch.
	beforeQuota := len(f.upstreamCalls())
	// Over-limit maxOutputTokens (500 > 100 ceiling) via GenAIToAnthropic bridge -> 429!
	wOver := f.do(http.MethodPost, "/ap/bridged-ap/v1beta/models/gemini-via-claude:generateContent",
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":500}}`)
	if wOver.Code != http.StatusTooManyRequests {
		t.Fatalf("over-ceiling bridged request = %d, want 429 (%s)", wOver.Code, wOver.Body.String())
	}
	// Smuggled simultaneous thinkingBudget+thinkingLevel via bridge -> 400!
	wSmug := f.do(http.MethodPost, "/ap/bridged-ap/v1beta/models/gemini-via-claude:generateContent",
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":50,"thinkingConfig":{"thinkingBudget":10,"thinkingLevel":"HIGH"}}}`)
	if wSmug.Code != http.StatusBadRequest {
		t.Fatalf("smuggled bridged request = %d, want 400 (%s)", wSmug.Code, wSmug.Body.String())
	}
	if len(f.upstreamCalls()) != beforeQuota {
		t.Fatal("upstream dispatched despite quota/bounds rejection on bridged model")
	}

	// 3b. AccessPolicy deny on native model claude-opus-4-6 must block bridged models BEFORE upstream dispatch.
	f.put(accesspolicy.Kind, "deny-bridged", accesspolicy.Policy{
		ID:            "deny-bridged",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{{
			ID:       "deny-opus",
			Effect:   accesspolicy.EffectDeny,
			Subjects: accesspolicy.SubjectSpec{Any: true},
			Targets:  accesspolicy.TargetSpec{Models: []string{"claude-opus-4-6"}},
		}},
	})
	wDenyGenAI := f.do(http.MethodPost, "/ap/bridged-ap/v1beta/models/gemini-via-claude:generateContent",
		`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":32}}`)
	if wDenyGenAI.Code != http.StatusForbidden {
		t.Fatalf("denied GenAI bridged model = %d, want 403 (%s)", wDenyGenAI.Code, wDenyGenAI.Body.String())
	}
	wDenyOAI := f.do(http.MethodPost, "/ap/bridged-ap/v1/chat/completions",
		`{"model":"openai-via-claude","max_completion_tokens":32,"messages":[{"role":"user","content":"hi"}]}`)
	if wDenyOAI.Code != http.StatusForbidden {
		t.Fatalf("denied OpenAI bridged model = %d, want 403 (%s)", wDenyOAI.Code, wDenyOAI.Body.String())
	}
	if len(f.upstreamCalls()) != beforeQuota {
		t.Fatal("upstream dispatched despite access policy deny on bridged model")
	}
}
