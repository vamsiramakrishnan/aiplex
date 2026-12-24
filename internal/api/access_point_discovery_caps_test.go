package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func int64Ptr(v int64) *int64 { return &v }

func boolPtr(v bool) *bool { return &v }

func TestAccessPointDiscoveryDynamicPolicyCallerKindAndGroups(t *testing.T) {
	f := newAPFixture(t)
	groupSrc := auth.MembershipSource(apIssuer, "people")

	// Deny-by-default model policy with:
	// - chat-model allowed for everyone
	// - gemini-2.5-pro allowed ONLY for caller_kinds=["client"]
	// - claude-sonnet-4-5 allowed ONLY for verified group "eng"
	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:            "dynamic-discovery-policy",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectDeny,
		Rules: []accesspolicy.Rule{
			{
				ID:       "allow-chat",
				Planes:   []string{accesspolicy.PlaneModel},
				Effect:   accesspolicy.EffectAllow,
				Subjects: accesspolicy.SubjectSpec{Any: true},
				Targets:  accesspolicy.TargetSpec{Models: []string{"chat-model"}},
			},
			{
				ID:      "allow-gemini-client-only",
				Planes:  []string{accesspolicy.PlaneModel},
				Effect:  accesspolicy.EffectAllow,
				When:    `caller.kind == "client"`,
				Targets: accesspolicy.TargetSpec{Models: []string{"gemini-2.5-pro"}},
			},
			{
				ID:       "allow-claude-eng",
				Planes:   []string{accesspolicy.PlaneModel},
				Effect:   accesspolicy.EffectAllow,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: groupSrc, ID: "eng"}}},
				Targets:  accesspolicy.TargetSpec{Models: []string{"claude-sonnet-4-5"}},
			},
		},
	})

	modelNames := func(w *httptest.ResponseRecorder, key, field string) map[string]bool {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("unexpected status %d: %s", w.Code, w.Body.String())
		}
		got := decodeJSON(t, w)
		arr, _ := got[key].([]any)
		out := make(map[string]bool, len(arr))
		for _, item := range arr {
			m, _ := item.(map[string]any)
			name, _ := m[field].(string)
			out[name] = true
		}
		return out
	}

	// 1. Plain user caller (no AuthorizedParty -> CallerUser) with verified group "eng":
	//    sees chat-model + claude, does NOT see gemini-pro (requires CallerClient).
	alice := apUser("alice", "eng")
	f.as(alice, apAllScopes...)
	names := modelNames(f.do("GET", "/ap/ide/v1/models", ""), "data", "id")
	if !names["chat-model"] || !names["claude"] || names["gemini-pro"] {
		t.Fatalf("CallerUser listing mismatch: %v", names)
	}
	genaiNames := modelNames(f.do("GET", "/ap/ide/v1beta/models", ""), "models", "name")
	if genaiNames["models/gemini-pro"] {
		t.Fatalf("CallerUser unexpectedly saw client-only gemini-pro in /v1beta/models: %v", genaiNames)
	}
	// Direct invocation of client-only gemini-pro by CallerUser fails closed 403.
	if w := f.do("POST", "/ap/ide/v1beta/models/gemini-pro:generateContent", `{"contents":[]}`); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for CallerUser direct invoke of client-only model, got %d %s", w.Code, w.Body.String())
	}

	// 2. Registered client caller (AuthorizedParty="ide" -> CallerClient) with verified group "eng":
	//    sees chat-model + claude + gemini-pro across both /v1/models and /v1beta/models.
	bob := apUser("bob", "eng")
	bob.AuthorizedParty = "ide"
	f.as(bob, apAllScopes...)
	names = modelNames(f.do("GET", "/ap/ide/v1/models", ""), "data", "id")
	if !names["chat-model"] || !names["claude"] || !names["gemini-pro"] {
		t.Fatalf("CallerClient listing mismatch: %v", names)
	}
	genaiNames = modelNames(f.do("GET", "/ap/ide/v1beta/models", ""), "models", "name")
	if !genaiNames["models/gemini-pro"] {
		t.Fatalf("CallerClient missing gemini-pro in /v1beta/models: %v", genaiNames)
	}

	// 3. Unverified groups (GroupsKnown=false) hides group-restricted claude cleanly.
	bobUnverifiedGroups := apUser("bob", "eng")
	bobUnverifiedGroups.AuthorizedParty = "ide"
	bobUnverifiedGroups.VerifiedEvidence = &models.IdentityEvidence{GroupsPresent: false}
	f.as(bobUnverifiedGroups, apAllScopes...)
	names = modelNames(f.do("GET", "/ap/ide/v1/models", ""), "data", "id")
	if names["claude"] || !names["chat-model"] || !names["gemini-pro"] {
		t.Fatalf("GroupsKnown=false leaked group-restricted model: %v", names)
	}

	// 4. Dynamic policy revocation takes effect immediately on listing and direct POST without MDM re-push.
	f.as(bob, apAllScopes...)
	putAccessPolicy(t, f.store, accesspolicy.Policy{
		ID:            "dynamic-discovery-policy",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectDeny,
		Rules: []accesspolicy.Rule{
			{
				ID:       "allow-chat",
				Planes:   []string{accesspolicy.PlaneModel},
				Effect:   accesspolicy.EffectAllow,
				Subjects: accesspolicy.SubjectSpec{Any: true},
				Targets:  accesspolicy.TargetSpec{Models: []string{"chat-model"}},
			},
		},
	})
	names = modelNames(f.do("GET", "/ap/ide/v1/models", ""), "data", "id")
	if names["claude"] || names["gemini-pro"] || !names["chat-model"] {
		t.Fatalf("revoked policies still exposed in /v1/models: %v", names)
	}
	anthNames := modelNames(f.do("GET", "/ap/ide/v1/models", "", "anthropic-version", "2023-06-01"), "data", "id")
	if anthNames["claude"] || anthNames["gemini-pro"] || !anthNames["chat-model"] {
		t.Fatalf("revoked policies still exposed in anthropic /v1/models: %v", anthNames)
	}
	genaiNames = modelNames(f.do("GET", "/ap/ide/v1beta/models", ""), "models", "name")
	if len(genaiNames) != 0 {
		t.Fatalf("revoked policies still exposed in /v1beta/models: %v", genaiNames)
	}
	if w := f.do("POST", "/ap/ide/v1/messages", `{"model":"claude","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on revoked model direct POST, got %d %s", w.Code, w.Body.String())
	}
}

func TestAccessPointCapabilitiesMetadataMergeAndUnknownOmission(t *testing.T) {
	f := newAPFixture(t)
	genaiOps, _ := modelapi.SelectOperations("models.generateContent", "models.streamGenerateContent")
	if rec, err := f.store.Get(context.Background(), "tenant", "model-surface", "genai"); err == nil {
		raw, _ := json.Marshal(ModelConnection{
			Surface: modelapi.Surface{
				ID:         "genai",
				Origin:     f.upstream.URL,
				APIVersion: "v1",
				Project:    "project",
				Location:   "global",
				Protocol:   clientplex.GenAI,
				Publisher:  "google",
				Models:     []string{"gemini-2.5-pro", "gemini-2.5-flash"},
				Operations: genaiOps,
				ModelCapabilities: map[string]modelapi.ModelCapabilities{
					"gemini-2.5-pro": {
						InputTokenLimit:   int64Ptr(1_000_000),
						ThinkingSupported: boolPtr(false),
						DefaultTier:       "pro",
					},
				},
			},
			IdentityRef: "host",
		})
		if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: "model-surface", ID: "genai", Spec: raw}, rec.Revision); err != nil {
			t.Fatal(err)
		}
	}

	// Negative token limit in AccessPointModel.Capabilities must fail validation cleanly.
	badAP := AccessPoint{
		ID:          "bad-caps",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-pro", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro", Capabilities: &modelapi.ModelCapabilities{InputTokenLimit: int64Ptr(-1)}},
		},
	}
	rawBad, _ := json.Marshal(badAP)
	if err := f.h.validate(context.Background(), "tenant", AccessPointKind, "bad-caps", rawBad); err == nil {
		t.Fatal("expected negative input_token_limit in AccessPointModel capabilities to fail validation")
	}

	capsAP := AccessPoint{
		ID:          "caps-ap",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{
				Name:         "gemini-pro",
				SurfaceRef:   "genai",
				NativeModel:  "gemini-2.5-pro",
				Capabilities: &modelapi.ModelCapabilities{OutputTokenLimit: int64Ptr(65536)},
			},
			{
				Name:         "gemini-partial",
				SurfaceRef:   "genai",
				NativeModel:  "gemini-2.5-flash",
				Capabilities: &modelapi.ModelCapabilities{InputTokenLimit: int64Ptr(128000)},
			},
			{
				Name:         "claude",
				SurfaceRef:   "claude",
				NativeModel:  "claude-sonnet-4-5",
				Capabilities: &modelapi.ModelCapabilities{DefaultTier: "pro"},
			},
			{
				Name:        "chat-model",
				SurfaceRef:  "chat",
				NativeModel: "chat-model",
			},
		},
	}
	f.put(AccessPointKind, "caps-ap", capsAP)
	f.as(apUser("alice"), append(append([]string{}, apAllScopes...), "llm:model:gemini-2.5-flash")...)

	// 1. OpenAI shape (/v1/models) and Anthropic shape (/v1/models with anthropic-version).
	for _, hdr := range [][]string{nil, {"anthropic-version", "2023-06-01"}} {
		w := f.do("GET", "/ap/caps-ap/v1/models", "", hdr...)
		if w.Code != http.StatusOK {
			t.Fatalf("/v1/models status %d: %s", w.Code, w.Body.String())
		}
		got := decodeJSON(t, w)
		data, _ := got["data"].([]any)
		byID := map[string]map[string]any{}
		for _, raw := range data {
			item, _ := raw.(map[string]any)
			id, _ := item["id"].(string)
			byID[id] = item
		}
		gemCaps, ok := byID["gemini-pro"]["capabilities"].(map[string]any)
		if !ok || gemCaps["input_token_limit"] != float64(1_000_000) || gemCaps["output_token_limit"] != float64(65536) || gemCaps["thinking_supported"] != false || gemCaps["default_tier"] != "pro" {
			t.Fatalf("merged gemini-pro capabilities mismatch (%v): %#v", hdr, byID["gemini-pro"])
		}
		clCaps, ok := byID["claude"]["capabilities"].(map[string]any)
		if !ok || clCaps["default_tier"] != "pro" {
			t.Fatalf("claude capabilities mismatch (%v): %#v", hdr, byID["claude"])
		}
		for _, omitted := range []string{"input_token_limit", "output_token_limit", "thinking_supported"} {
			if _, exists := clCaps[omitted]; exists {
				t.Fatalf("unset capability %q must be omitted on claude, got %#v", omitted, clCaps)
			}
		}
		if _, exists := byID["chat-model"]["capabilities"]; exists {
			t.Fatalf("unconfigured chat-model must omit capabilities object, got %#v", byID["chat-model"])
		}
	}

	// 2. GenAI shape (/v1beta/models): conditional emission, unset fields omitted completely.
	w := f.do("GET", "/ap/caps-ap/v1beta/models", "")
	if w.Code != http.StatusOK {
		t.Fatalf("/v1beta/models status %d: %s", w.Code, w.Body.String())
	}
	got := decodeJSON(t, w)
	modelsList, _ := got["models"].([]any)
	byName := map[string]map[string]any{}
	for _, raw := range modelsList {
		item, _ := raw.(map[string]any)
		name, _ := item["name"].(string)
		byName[name] = item
	}
	gemPro := byName["models/gemini-pro"]
	if gemPro["inputTokenLimit"] != float64(1_000_000) || gemPro["outputTokenLimit"] != float64(65536) || gemPro["thinking"] != false || gemPro["defaultTier"] != "pro" {
		t.Fatalf("GenAI gemini-pro capabilities mismatch: %#v", gemPro)
	}
	gemPartial := byName["models/gemini-partial"]
	if gemPartial["inputTokenLimit"] != float64(128000) {
		t.Fatalf("GenAI gemini-partial missing inputTokenLimit: %#v", gemPartial)
	}
	for _, omitted := range []string{"outputTokenLimit", "thinking", "defaultTier"} {
		if _, exists := gemPartial[omitted]; exists {
			t.Fatalf("unset GenAI capability %q must be omitted (not 0/false), got %#v", omitted, gemPartial)
		}
	}
}

func TestAccessPointPromptCacheInjectionBridgeE2E(t *testing.T) {
	t.Setenv("COHESION_HOST_CREDENTIAL", "operator-upstream-token")
	var mu sync.Mutex
	var upstreamBodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		upstreamBodies = append(upstreamBodies, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":3}}`)
	}))
	t.Cleanup(upstream.Close)

	store := resources.NewMemoryStore()
	h := cohesionHandler(t, store, upstream.URL)
	put := func(kind, id string, spec any) {
		raw, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: kind, ID: id, Spec: raw}, 0); err != nil {
			t.Fatal(err)
		}
	}

	vertexOps, err := modelapi.SelectOperations("models.rawPredict", "models.streamRawPredict")
	if err != nil {
		t.Fatal(err)
	}
	putVertexSurface := func(id, mode string) {
		put("model-surface", id, ModelConnection{
			Surface: modelapi.Surface{
				ID:                   id,
				Origin:               upstream.URL,
				APIVersion:           "v1",
				Project:              "project",
				Location:             "us-east5",
				Protocol:             clientplex.VertexAnthropic,
				Publisher:            "anthropic",
				Models:               []string{"claude-sonnet-4-5"},
				Operations:           vertexOps,
				PromptCacheInjection: mode,
			},
			IdentityRef: "host",
		})
	}
	putVertexSurface("vertex-claude-auto", modelapi.PromptCacheInjectionAuto)
	putVertexSurface("vertex-claude-off", modelapi.PromptCacheInjectionOff)

	put(AccessPointKind, "bridge-cache", AccessPoint{
		ID:          "bridge-cache",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "genai-auto", SurfaceRef: "vertex-claude-auto", NativeModel: "claude-sonnet-4-5", Bridge: bridge.GenAIToAnthropic},
			{Name: "oai-auto", SurfaceRef: "vertex-claude-auto", NativeModel: "claude-sonnet-4-5", Bridge: bridge.OpenAIChatToAnthropic},
			{Name: "genai-off", SurfaceRef: "vertex-claude-off", NativeModel: "claude-sonnet-4-5", Bridge: bridge.GenAIToAnthropic},
		},
	})

	alice := apUser("alice")
	access := &models.ResolvedAccess{
		Identity: *alice,
		Roles:    []models.IAMRole{models.RoleAdmin},
		Scopes: []string{
			"llm:surface:vertex-claude-auto:models.rawPredict",
			"llm:surface:vertex-claude-off:models.rawPredict",
			"llm:model:claude-sonnet-4-5",
		},
	}
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), keyRequestID, "request-1")
			ctx = context.WithValue(ctx, keyWIFIdentity, alice)
			ctx = context.WithValue(ctx, keyWIFAccess, access)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	h.MountAccessPointEndpoints(router)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	genaiReq := `{"systemInstruction":{"parts":[{"text":"Be concise."}]},"contents":[{"role":"user","parts":[{"text":"Hello"}]}]}`
	w := do("POST", "/ap/bridge-cache/v1beta/models/genai-auto:generateContent", genaiReq)
	if w.Code != http.StatusOK {
		t.Fatalf("genai-auto status %d: %s", w.Code, w.Body.String())
	}
	oaiReq := `{"model":"oai-auto","messages":[{"role":"system","content":"Be concise."},{"role":"user","content":"Hello"}]}`
	w = do("POST", "/ap/bridge-cache/v1/chat/completions", oaiReq)
	if w.Code != http.StatusOK {
		t.Fatalf("oai-auto status %d: %s", w.Code, w.Body.String())
	}
	w = do("POST", "/ap/bridge-cache/v1beta/models/genai-off:generateContent", genaiReq)
	if w.Code != http.StatusOK {
		t.Fatalf("genai-off status %d: %s", w.Code, w.Body.String())
	}

	mu.Lock()
	calls := append([]string(nil), upstreamBodies...)
	mu.Unlock()
	if len(calls) != 3 {
		t.Fatalf("expected 3 upstream calls, got %d: %+v", len(calls), calls)
	}
	if !strings.Contains(calls[0], `"cache_control":{"type":"ephemeral"}`) {
		t.Fatalf("genai-auto upstream body missing ephemeral cache_control: %s", calls[0])
	}
	if !strings.Contains(calls[1], `"cache_control":{"type":"ephemeral"}`) {
		t.Fatalf("oai-auto upstream body missing ephemeral cache_control: %s", calls[1])
	}
	if strings.Contains(calls[2], `"cache_control"`) {
		t.Fatalf("genai-off upstream body unexpectedly injected cache_control: %s", calls[2])
	}
}

func TestAccessPoint429TopUpURLInNativeBodyAndMCPHeaders(t *testing.T) {
	const topUpURL = "https://billing.example/topup?budget=b-1"

	renderThroughNativeWriter := func(protocol string, status int, hdrURL string) (int, http.Header, map[string]any) {
		rec := httptest.NewRecorder()
		nw := &nativeErrorWriter{ResponseWriter: rec, protocol: protocol}
		if hdrURL != "" {
			nw.Header().Set("X-Aiplex-Top-Up-URL", hdrURL)
			nw.Header().Set("Link", `<`+hdrURL+`>; rel="payment"`)
		}
		nw.Header().Set("Content-Type", "application/json")
		nw.Header().Set("X-Aiplex-Error-Code", "QUOTA_BUDGET_EXHAUSTED")
		nw.WriteHeader(status)
		_, _ = nw.Write([]byte(`{"code":"QUOTA_BUDGET_EXHAUSTED","message":"budget exhausted"}`))
		nw.finish()
		return rec.Code, rec.Header(), decodeJSON(t, rec)
	}

	// OpenAI
	code, hdr, body := renderThroughNativeWriter(WireOpenAIChat, http.StatusTooManyRequests, topUpURL)
	if code != 429 || hdr.Get("X-Aiplex-Top-Up-URL") != topUpURL {
		t.Fatalf("openai 429 header mismatch: %d %+v", code, hdr)
	}
	if errObj, _ := body["error"].(map[string]any); errObj == nil || errObj["self_service_topup_url"] != topUpURL {
		t.Fatalf("openai 429 missing self_service_topup_url: %#v", body)
	}

	// Plain-text execution error with X-Aiplex-Error-Code (the writeExecutionError path).
	recPlain := httptest.NewRecorder()
	nwPlain := &nativeErrorWriter{ResponseWriter: recPlain, protocol: WireOpenAIChat}
	nwPlain.Header().Set("Content-Type", "text/plain; charset=utf-8")
	nwPlain.Header().Set("X-Aiplex-Error-Code", "QUOTA_BUDGET_EXHAUSTED")
	nwPlain.Header().Set("X-Aiplex-Top-Up-URL", topUpURL)
	nwPlain.WriteHeader(http.StatusTooManyRequests)
	_, _ = nwPlain.Write([]byte("QUOTA_BUDGET_EXHAUSTED: budget exhausted"))
	nwPlain.finish()
	plainBody := decodeJSON(t, recPlain)
	if errObj, _ := plainBody["error"].(map[string]any); errObj == nil || errObj["self_service_topup_url"] != topUpURL {
		t.Fatalf("plain execution 429 missing self_service_topup_url: %#v", plainBody)
	}

	// Anthropic
	_, _, body = renderThroughNativeWriter(WireAnthropic, http.StatusTooManyRequests, topUpURL)
	if errObj, _ := body["error"].(map[string]any); errObj == nil || errObj["self_service_topup_url"] != topUpURL {
		t.Fatalf("anthropic 429 missing self_service_topup_url: %#v", body)
	}

	// GenAI, BAIC, CloudCodePA
	for _, proto := range []string{WireGenAI, WireBusinessAICode, WireCloudCodePA} {
		_, _, body = renderThroughNativeWriter(proto, http.StatusTooManyRequests, topUpURL)
		errObj, _ := body["error"].(map[string]any)
		details, _ := errObj["details"].([]any)
		if len(details) == 0 {
			t.Fatalf("%s 429 missing error.details: %#v", proto, body)
		}
		info, _ := details[0].(map[string]any)
		meta, _ := info["metadata"].(map[string]any)
		if meta == nil || meta["self_service_topup_url"] != topUpURL || meta["retryable"] != "false" {
			t.Fatalf("%s 429 metadata mismatch: %#v", proto, body)
		}
	}

	// Bedrock
	_, _, body = renderThroughNativeWriter(WireBedrockConverse, http.StatusTooManyRequests, topUpURL)
	if body["self_service_topup_url"] != topUpURL {
		t.Fatalf("bedrock 429 missing self_service_topup_url: %#v", body)
	}

	// Non-429 must NOT emit self_service_topup_url even if header was present.
	_, _, body = renderThroughNativeWriter(WireOpenAIChat, http.StatusForbidden, topUpURL)
	if errObj, _ := body["error"].(map[string]any); errObj["self_service_topup_url"] != nil {
		t.Fatalf("non-429 unexpectedly emitted self_service_topup_url: %#v", body)
	}

	// CRLF-tainted header is sanitized away cleanly.
	_, _, body = renderThroughNativeWriter(WireOpenAIChat, http.StatusTooManyRequests, "https://billing.example/ok\r\nEvil: 1")
	if errObj, _ := body["error"].(map[string]any); errObj["self_service_topup_url"] != nil {
		t.Fatalf("CRLF top-up URL must not be emitted: %#v", body)
	}

	// MCP header forwarding whitelist copies X-Aiplex-Top-Up-URL and Link.
	mcpRec := httptest.NewRecorder()
	mcpHdr := http.Header{}
	mcpHdr.Set("Content-Type", "application/json")
	mcpHdr.Set("X-Aiplex-Error-Code", "QUOTA_BUDGET_EXHAUSTED")
	mcpHdr.Set("X-Aiplex-Top-Up-URL", topUpURL)
	mcpHdr.Set("Link", `<`+topUpURL+`>; rel="payment"`)
	mcpHdr.Set("X-Upstream-Leak-Only", "secret")
	mcpHdr.Set("X-Aiplex-Budget-ID", "b-1")
	mcpHdr.Set("X-Aiplex-Remaining", "1.25 USD")
	mcpHdr.Set("X-Aiplex-Reservation", "2.00 USD")
	out := &bufferedResponse{
		header: mcpHdr,
		status: http.StatusTooManyRequests,
	}
	_, _ = out.body.WriteString(`{"code":"QUOTA_BUDGET_EXHAUSTED","message":"budget exhausted"}`)
	writeManagedToolResponse(mcpRec, json.RawMessage(`1`), out)
	for _, name := range []string{"X-Aiplex-Budget-ID", "X-Aiplex-Remaining", "X-Aiplex-Reservation"} {
		if mcpRec.Header().Get(name) != mcpHdr.Get(name) {
			t.Errorf("lost MCP %s", name)
		}
	}
	rpc := decodeJSON(t, mcpRec)
	data := rpc["error"].(map[string]any)["data"].(map[string]any)
	if mcpRec.Header().Get("X-Should-Retry") != "false" || data["automatic_retry"] != false || data["budget_id"] != "b-1" || data["remaining"] != "1.25 USD" || data["reservation"] != "2.00 USD" {
		t.Fatalf("missing MCP recovery information: %v %v", mcpRec.Header(), data)
	}
	if mcpRec.Header().Get("X-Aiplex-Top-Up-URL") != topUpURL {
		t.Fatalf("MCP response did not copy X-Aiplex-Top-Up-URL: %+v", mcpRec.Header())
	}
	if mcpRec.Header().Get("Link") != `<`+topUpURL+`>; rel="payment"` {
		t.Fatalf("MCP response did not copy Link header: %+v", mcpRec.Header())
	}
	if mcpRec.Header().Get("X-Upstream-Leak-Only") != "" {
		t.Fatalf("MCP response leaked un-whitelisted header: %+v", mcpRec.Header())
	}
}

// The gateways write a refusal in plain text. The longest one reaches the caller
// whole; only a provider's error that is longer still is cut, at a character.
func TestCallersReadTheWholeBudgetRefusal(t *testing.T) {
	message := strings.Repeat("\U0001f6d1", budgets.MaxRefusalMessageLength) + ` (budget "` + strings.Repeat("\u0915", budgets.MaxDisplayNameLength) + `" (team) is exhausted; remaining 0 USD); request a top-up at https://aiplex.example.com/me/budgets`
	refuse := func(w http.ResponseWriter) {
		errorcode.Refuse(w, http.StatusTooManyRequests, "QUOTA_BUDGET_EXHAUSTED", message)
	}
	out := &bufferedResponse{header: http.Header{}}
	refuse(out)
	rec := httptest.NewRecorder()
	writeManagedToolResponse(rec, json.RawMessage(`1`), out)
	if got := decodeJSON(t, rec)["error"].(map[string]any)["message"]; got != message {
		t.Errorf("a tool's caller got %.80q", got)
	}
	for _, wire := range []string{WireOpenAIChat, WireOpenAIResponses, WireAnthropic, WireGenAI} {
		rec := httptest.NewRecorder()
		w := &nativeErrorWriter{ResponseWriter: rec, protocol: wire}
		refuse(w)
		w.finish()
		if got := decodeJSON(t, rec)["error"].(map[string]any)["message"]; got != message {
			t.Errorf("a caller of %s got %.80q", wire, got)
		}
	}
	if _, got, ok := aiplexError("text/plain", []byte("x"+strings.Repeat("\u0915", 9000))); !ok || len(got) > maxPlainErrorBytes || len(got) < maxPlainErrorBytes-3 || !utf8.ValidString(got) {
		t.Errorf("a long plain error became %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
}

func TestWriteNativeErrorPreservesWWWAuthenticate(t *testing.T) {
	// Pre-populated RFC 6750 / delegated_oauth_required challenge must survive protocol rendering.
	challenge := `Bearer realm="aiplex", error="delegated_oauth_required", error_description="delegated OAuth authorization required", oauth_profile_ref="corp-ws", authorize_path="/api/v1/identity/oauth-profiles/corp-ws/authorize"`
	rec := httptest.NewRecorder()
	rec.Header().Set("WWW-Authenticate", challenge)
	refuseNative(rec, WireGenAI, http.StatusUnauthorized, "DELEGATED_OAUTH_REQUIRED", `delegated OAuth authorization required for profile "corp-ws"`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d, want 401", rec.Code)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != challenge {
		t.Fatalf("WWW-Authenticate clobbered: got %q, want %q", got, challenge)
	}
	if got := rec.Header().Get("X-Aiplex-Error-Code"); got != "DELEGATED_OAUTH_REQUIRED" {
		t.Fatalf("X-Aiplex-Error-Code=%q, want DELEGATED_OAUTH_REQUIRED", got)
	}

	// Empty WWW-Authenticate still defaults to Bearer.
	recDefault := httptest.NewRecorder()
	refuseNative(recDefault, WireGenAI, http.StatusUnauthorized, "UNAUTHENTICATED", "missing token")
	if got := recDefault.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Fatalf("default WWW-Authenticate=%q, want Bearer", got)
	}
}

func TestUnmarkedProvider429KeepsOriginalBody(t *testing.T) {
	for _, tc := range []struct{ media, body string }{
		{"application/json", `{"code":"quota_budget_exhausted","message":"provider account limit"}`},
		{"text/plain", "upstream busy\n"},
	} {
		rec := httptest.NewRecorder()
		nw := &nativeErrorWriter{ResponseWriter: rec, protocol: WireOpenAIChat}
		nw.Header().Set("Content-Type", tc.media)
		nw.Header().Set("Retry-After", "7")
		nw.WriteHeader(http.StatusTooManyRequests)
		_, _ = nw.Write([]byte(tc.body))
		nw.finish()
		if rec.Code != 429 || rec.Body.String() != tc.body || rec.Header().Get("Content-Type") != tc.media ||
			rec.Header().Get("X-Should-Retry") != "" || rec.Header().Get("X-Aiplex-Error-Code") != "" || rec.Header().Get("Retry-After") != "7" {
			t.Errorf("provider error rewritten as local refusal: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
		}
	}
}
