package modelapi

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

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

func TestCloudCodePASurfaceValidationMutualExclusivityAndCoverage(t *testing.T) {
	ops := CloudCodePAOperations()
	if len(ops) != 9 {
		t.Fatalf("expected 9 CloudCodePA operations, got %d", len(ops))
	}
	selected, err := SelectOperations(
		CloudCodePAGenerateOperation,
		CloudCodePAStreamGenerateOperation,
		CloudCodePACompleteCodeOperation,
		CloudCodePAGenerateCodeOperation,
		CloudCodePACountTokensOperation,
		CloudCodePALoadCodeAssistOperation,
		CloudCodePAOnboardUserOperation,
		CloudCodePARetrieveUserQuotaOperation,
		CloudCodePARecordMetricsOperation,
	)
	if err != nil || len(selected) != 9 {
		t.Fatalf("SelectOperations failed: err=%v len=%d", err, len(selected))
	}

	for _, op := range selected {
		cov := Coverage(op)
		if !cov.RequestCount {
			t.Fatalf("expected RequestCount=true for %s", op.ID)
		}
		switch op.ID {
		case CloudCodePAGenerateOperation, CloudCodePAStreamGenerateOperation, CloudCodePACompleteCodeOperation, CloudCodePAGenerateCodeOperation:
			if cov.TokenProfile != "gemini-text" {
				t.Fatalf("expected gemini-text token profile for %s, got %+v", op.ID, cov)
			}
			if IsCloudCodePAControlOperation(op.ID) {
				t.Fatalf("expected %s not to be a control operation", op.ID)
			}
		default:
			if cov.TokenProfile != "" {
				t.Fatalf("expected empty token profile for control op %s, got %+v", op.ID, cov)
			}
			if !IsCloudCodePAControlOperation(op.ID) {
				t.Fatalf("expected %s to be a control operation", op.ID)
			}
		}
	}

	for _, ver := range []string{"v1internal", "v1alpha", "v1beta"} {
		s := Surface{
			ID:         "ccpa-" + ver,
			Protocol:   ProtocolCloudCodePA,
			Origin:     "https://cloudcode-pa.googleapis.com",
			APIVersion: ver,
			Project:    "corp-proj",
			Models:     []string{"gemini-2.5-pro", "gemini-2.5-flash"},
			Operations: selected,
			CloudCodePA: &CloudCodePAConfig{
				ClientUserAgent:            "gemini-cli/1.0 (auth_method=gcp)",
				UserAgentPolicy:            UserAgentPolicyRequireSubstring,
				RequiredUserAgentSubstring: "auth_method=gcp",
			},
		}
		if err := s.Validate(); err != nil {
			t.Fatalf("version %s valid surface failed: %v", ver, err)
		}
		if !s.IsCloudCodePA() || s.IsBusinessAICode() {
			t.Fatalf("unexpected surface flags for %s", ver)
		}
		if s.EffectiveProvider() != ProviderCloudCodePA || s.ProviderID() != ProviderCloudCodePA {
			t.Fatalf("unexpected provider id: effective=%q providerID=%q", s.EffectiveProvider(), s.ProviderID())
		}
	}

	// Custom PSC HTTPS origin with port and deep clone check.
	psc := Surface{
		ID:          "ccpa-psc",
		Protocol:    ProtocolCloudCodePA,
		Origin:      "https://cloudcode-pa-psc.p.googleapis.com:8443",
		APIVersion:  "v1internal",
		Project:     "corp-proj",
		Location:    "global",
		Models:      []string{"gemini-2.5-pro"},
		Operations:  selected,
		CloudCodePA: &CloudCodePAConfig{ClientUserAgent: "ide/1.0", UserAgentPolicy: UserAgentPolicyDefault},
	}
	if err := psc.Validate(); err != nil {
		t.Fatalf("PSC surface validate: %v", err)
	}
	cloned := CanonicalSurface(psc)
	psc.CloudCodePA.ClientUserAgent = "mutated"
	if cloned.CloudCodePA.ClientUserAgent != "ide/1.0" {
		t.Fatalf("CloudCodePA config not deep-cloned: %+v", cloned.CloudCodePA)
	}

	// Reject invalid API versions, origins, projects, models, UA policies, and mixed surfaces.
	invalidCases := []struct {
		name string
		s    Surface
	}{
		{"bad_api_version_v1", func() Surface { s := psc; s.APIVersion = "v1"; return s }()},
		{"bad_api_version_empty", func() Surface { s := psc; s.APIVersion = ""; return s }()},
		{"bad_origin_http", func() Surface { s := psc; s.Origin = "http://cloudcode-pa.googleapis.com"; return s }()},
		{"bad_origin_path", func() Surface { s := psc; s.Origin = "https://cloudcode-pa.googleapis.com/v1"; return s }()},
		{"bad_project_empty", func() Surface { s := psc; s.Project = ""; return s }()},
		{"bad_project_slash", func() Surface { s := psc; s.Project = "a/b"; return s }()},
		{"bad_location", func() Surface { s := psc; s.Location = "us-"; return s }()},
		{"publisher_set", func() Surface { s := psc; s.Publisher = "google"; return s }()},
		{"endpoint_set", func() Surface { s := psc; s.Endpoint = "ep"; return s }()},
		{"agents_set", func() Surface { s := psc; s.Agents = []string{"a1"}; return s }()},
		{"no_models_with_gen", func() Surface { s := psc; s.Models = nil; return s }()},
		{"duplicate_model", func() Surface { s := psc; s.Models = []string{"m1", "m1"}; return s }()},
		{"bad_ua_policy", func() Surface {
			s := psc
			s.CloudCodePA = &CloudCodePAConfig{UserAgentPolicy: UserAgentPolicyOverride}
			return s
		}()},
		{"mix_ccpa_and_baic_config", func() Surface {
			s := psc
			s.BusinessAICode = &BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"}
			return s
		}()},
		{"mix_ccpa_and_provider", func() Surface {
			s := psc
			s.Provider = &Provider{ID: ProviderOpenAI}
			return s
		}()},
		{"mix_baic_proto_and_ccpa_config", func() Surface {
			ops, _ := SelectOperations(BusinessAICodeGenerateOperation)
			return Surface{
				ID:             "mix",
				Protocol:       ProtocolBusinessAICode,
				Origin:         "https://businessaicode.googleapis.com",
				APIVersion:     "v1beta",
				Project:        "p",
				Location:       "global",
				Models:         []string{"gemini-2.5-pro"},
				Operations:     ops,
				BusinessAICode: &BusinessAICodeConfig{UserTier: "gcp-ge-plus-tier"},
				CloudCodePA:    &CloudCodePAConfig{ClientUserAgent: "x/1"},
			}
		}()},
		{"mix_provider_and_ccpa_config", func() Surface {
			ops, _ := SelectProviderOperations(ProviderOpenAI, "openai.v1.chat-completions")
			return Surface{
				ID:          "mix-prov",
				Protocol:    ProtocolOpenAIChat,
				Origin:      "https://api.openai.com",
				Models:      []string{"gpt-4o"},
				Operations:  ops,
				Provider:    &Provider{ID: ProviderOpenAI},
				CloudCodePA: &CloudCodePAConfig{ClientUserAgent: "x/1"},
			}
		}()},
		{"foreign_operation", func() Surface {
			s := psc
			baicOps, _ := SelectOperations(BusinessAICodeGenerateOperation)
			s.Operations = baicOps
			return s
		}()},
	}
	for _, tc := range invalidCases {
		if err := tc.s.Validate(); err == nil {
			t.Errorf("%s: expected validation failure, got nil", tc.name)
		}
	}

	// Control-only surface without Models is allowed.
	ctrlOps, _ := SelectOperations(CloudCodePALoadCodeAssistOperation, CloudCodePARetrieveUserQuotaOperation)
	ctrlSurface := Surface{
		ID:         "ccpa-ctrl",
		Protocol:   ProtocolCloudCodePA,
		Origin:     "https://cloudcode-pa.googleapis.com",
		APIVersion: "v1internal",
		Project:    "corp-proj",
		Operations: ctrlOps,
	}
	if err := ctrlSurface.Validate(); err != nil {
		t.Fatalf("control-only surface validate failed: %v", err)
	}
}

func TestTranslateGenAIToCloudCodePAAndValidation(t *testing.T) {
	ops, _ := SelectOperations(CloudCodePAGenerateOperation, CloudCodePAStreamGenerateOperation)
	s := Surface{
		ID:         "ccpa",
		Protocol:   ProtocolCloudCodePA,
		Origin:     "https://cloudcode-pa.googleapis.com",
		APIVersion: "v1internal",
		Project:    "pinned-proj",
		Models:     []string{"gemini-2.5-pro"},
		Operations: ops,
	}

	genAIBody := `{
		"model": "models/gemini-2.5-pro",
		"contents": [{"role": "user", "parts": [{"text": "hello"}]}],
		"system_instruction": {"parts": [{"text": "be helpful"}]},
		"generation_config": {"maxOutputTokens": 128},
		"tool_config": {"functionCallingConfig": {"mode": "AUTO"}},
		"safetySettings": [{"category": "HARM_CATEGORY_HATE_SPEECH", "threshold": "OFF"}],
		"user_prompt_id": "up-123"
	}`
	translated, err := TranslateGenAIToCloudCodePA(s, "gemini-2.5-pro", []byte(genAIBody))
	if err != nil {
		t.Fatalf("TranslateGenAIToCloudCodePA: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(translated, &doc); err != nil {
		t.Fatalf("unmarshal translated: %v", err)
	}
	if doc["model"] != "gemini-2.5-pro" || doc["project"] != "pinned-proj" || doc["user_prompt_id"] != "up-123" {
		t.Fatalf("unexpected envelope fields: %s", translated)
	}
	reqObj, ok := doc["request"].(map[string]any)
	if !ok || reqObj["systemInstruction"] == nil || reqObj["generationConfig"] == nil || reqObj["toolConfig"] == nil {
		t.Fatalf("expected camelCase request fields, got %s", translated)
	}
	if reqObj["safetySettings"] != nil || reqObj["system_instruction"] != nil {
		t.Fatalf("unexpected retained/snake field: %s", translated)
	}

	// Pass translated payload through Gateway validation.
	gw := &Gateway{surface: s}
	md := Metadata{}
	validated, err := gw.validateCloudCodePABody(ops[0], &md, translated)
	if err != nil || md.Model != "gemini-2.5-pro" || len(validated) == 0 {
		t.Fatalf("validateCloudCodePABody on translated payload failed: err=%v md=%+v", err, md)
	}

	// Fail-closed cases on TranslateGenAIToCloudCodePA.
	for _, bad := range []string{
		`{"model":"other-model","contents":[{"parts":[{"text":"hi"}]}]}`,
		`{"project":"other-proj","contents":[{"parts":[{"text":"hi"}]}]}`,
		`{"cachedContent":"cachedContents/1","contents":[{"parts":[{"text":"hi"}]}]}`,
		`{"unknownField":1,"contents":[{"parts":[{"text":"hi"}]}]}`,
		`{"systemInstruction":{"parts":[]},"system_instruction":{"parts":[]},"contents":[{"parts":[{"text":"hi"}]}]}`,
		`{"contents":[{"parts":[{"text":"hi"}]}],"contents":[]}`,
	} {
		if _, err := TranslateGenAIToCloudCodePA(s, "gemini-2.5-pro", []byte(bad)); err == nil {
			t.Fatalf("expected TranslateGenAIToCloudCodePA to reject %s", bad)
		}
	}
}

func TestCloudCodePAGatewayValidationUnwrapUsageAndControlOps(t *testing.T) {
	var upstreamCalls atomic.Int32
	var lastPath, lastQuery, lastUA string
	var lastReqBody string
	var respMode string

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		lastPath = r.URL.Path
		lastQuery = r.URL.RawQuery
		lastUA = r.Header.Get("User-Agent")
		b, _ := io.ReadAll(r.Body)
		lastReqBody = string(b)

		switch respMode {
		case "gen_wrapped":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"hello world"}]}}],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":10,"thoughtsTokenCount":5,"totalTokenCount":65}},"traceId":"tr-1","modelVersion":"gemini-2.5-pro-001"}`)
		case "sse_wrapped":
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = io.WriteString(w, "data: {\"response\":{\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Hel\"}]}}]}}\n\n")
			fl.Flush()
			_, _ = io.WriteString(w, "data: {\"response\":{\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"lo\"}]}}],\"usageMetadata\":{\"promptTokenCount\":40,\"cachedContentTokenCount\":10,\"candidatesTokenCount\":12,\"thoughtsTokenCount\":4,\"totalTokenCount\":56}},\"modelVersion\":\"gemini-2.5-pro-001\"}\n\n")
			fl.Flush()
		case "complete_code_bare":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"completionItems":[{"completion":{"text":"return x + 1"}}],"usageMetadata":{"promptTokenCount":30,"candidatesTokenCount":6,"totalTokenCount":36}}`)
		case "generate_code_wrapped":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"func f() {}"}]}}],"usageMetadata":{"promptTokenCount":25,"candidatesTokenCount":8,"totalTokenCount":33}}}`)
		case "count_tokens":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"totalTokens":42,"usageMetadata":{"promptTokenCount":42}}`)
		case "load_code_assist":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"cloudaicompanionProject":"corp-proj","currentTier":{"id":"standard-tier"}}`)
		case "retrieve_quota":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"buckets":[{"remainingFraction":0.95}]}`)
		case "onboard_user":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"done":true}`)
		case "record_metrics":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	defer up.Close()

	ops := CloudCodePAOperations()
	s := Surface{
		ID:         "ccpa-gw",
		Protocol:   ProtocolCloudCodePA,
		Origin:     up.URL,
		APIVersion: "v1internal",
		Project:    "corp-proj",
		Models:     []string{"gemini-2.5-pro", "gemini-2.5-flash"},
		Operations: ops,
		CloudCodePA: &CloudCodePAConfig{
			ClientUserAgent:            "gemini-cli/2.0 (auth_method=gcp)",
			UserAgentPolicy:            UserAgentPolicyRequireSubstring,
			RequiredUserAgentSubstring: "auth_method=gcp",
		},
	}

	var currentLease *strictTokenBAICLease
	cache := &memTestCache{}
	gw, err := NewGateway(s, Options{
		HTTPClient:        up.Client(),
		AllowHTTPForTests: true,
		Cache:             cache,
		Hooks:             newGeminiRedactingHooks(),
		TokenSource:       TokenSourceFunc(func(context.Context) (string, error) { return "gcp-tok", nil }),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "ccpa-gw"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		Execution: ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
			currentLease = &strictTokenBAICLease{}
			return currentLease, nil
		}),
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}

	// 1. generateContent: project injection, snake->camel normalization, UA enforcement, response unwrap & cache!
	respMode = "gen_wrapped"
	genReqBody := `{"model":"gemini-2.5-pro","request":{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"system_instruction":{"parts":[{"text":"sys"}]}}}`
	req1 := httptest.NewRequest(http.MethodPost, "/v1internal:generateContent", strings.NewReader(genReqBody))
	req1 = req1.WithContext(WithUnwrapCloudCodePAResponse(req1.Context()))
	req1.Header.Set("User-Agent", "spoofed-agent/1.0")
	rec1 := httptest.NewRecorder()
	gw.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("generateContent status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	if lastPath != "/v1internal:generateContent" || lastUA != "gemini-cli/2.0 (auth_method=gcp)" {
		t.Fatalf("unexpected upstream path/UA: path=%q ua=%q", lastPath, lastUA)
	}
	if !strings.Contains(lastReqBody, `"project":"corp-proj"`) || !strings.Contains(lastReqBody, `"systemInstruction"`) || strings.Contains(lastReqBody, `"system_instruction"`) {
		t.Fatalf("expected injected project and camelCase normalization, got %s", lastReqBody)
	}
	if strings.Contains(rec1.Body.String(), `"response":{`) || !strings.Contains(rec1.Body.String(), `"candidates":[`) || !strings.Contains(rec1.Body.String(), `"traceId":"tr-1"`) {
		t.Fatalf("expected unwrapped GenAI response, got %s", rec1.Body.String())
	}
	if !currentLease.finished || !currentLease.result.Terminal {
		t.Fatalf("expected settled lease: %+v", currentLease)
	}
	obs1 := currentLease.observations[len(currentLease.observations)-1]
	if obs1.Counters["uncached_input_tokens"] != 50 || obs1.Counters["cached_tokens"] != 0 || obs1.Counters["output_tokens"] != 10 || obs1.Counters["thought_tokens"] != 5 {
		t.Fatalf("unexpected unary settled counters: %+v", obs1.Counters)
	}

	// Cache hit without WithUnwrapCloudCodePAResponse keeps native {"response":{...}} envelope!
	callsBefore := upstreamCalls.Load()
	reqHit := httptest.NewRequest(http.MethodPost, "/v1internal:generateContent", strings.NewReader(genReqBody))
	recHit := httptest.NewRecorder()
	gw.ServeHTTP(recHit, reqHit)
	if recHit.Code != http.StatusOK || upstreamCalls.Load() != callsBefore || !strings.Contains(recHit.Body.String(), `"response":{`) {
		t.Fatalf("expected cached native wrapped response without upstream call: code=%d calls=%d body=%s", recHit.Code, upstreamCalls.Load()-callsBefore, recHit.Body.String())
	}

	// 2. streamGenerateContent with hooks + unwrap + SSE settlement.
	respMode = "sse_wrapped"
	sseReqBody := `{"model":"gemini-2.5-pro","project":"corp-proj","request":{"contents":[{"role":"user","parts":[{"text":"stream"}]}]}}`
	reqSSE := httptest.NewRequest(http.MethodPost, "/v1internal:streamGenerateContent?alt=sse", strings.NewReader(sseReqBody))
	reqSSE = reqSSE.WithContext(WithUnwrapCloudCodePAResponse(reqSSE.Context()))
	reqSSE.Header.Set("User-Agent", "custom-cli/1.0 (auth_method=gcp)")
	recSSE := httptest.NewRecorder()
	gw.ServeHTTP(recSSE, reqSSE)
	if recSSE.Code != http.StatusOK || lastQuery != "alt=sse" || lastUA != "custom-cli/1.0 (auth_method=gcp)" {
		t.Fatalf("streamGenerateContent failed: code=%d query=%q ua=%q body=%s", recSSE.Code, lastQuery, lastUA, recSSE.Body.String())
	}
	if strings.Contains(recSSE.Body.String(), `"response":{`) || !strings.Contains(recSSE.Body.String(), `"candidates":[`) {
		t.Fatalf("expected unwrapped SSE frames, got %s", recSSE.Body.String())
	}
	obsSSE := currentLease.observations[len(currentLease.observations)-1]
	if obsSSE.Counters["uncached_input_tokens"] != 30 || obsSSE.Counters["cached_tokens"] != 10 || obsSSE.Counters["output_tokens"] != 12 || obsSSE.Counters["thought_tokens"] != 4 {
		t.Fatalf("unexpected SSE settled counters: %+v", obsSSE.Counters)
	}

	// 3. completeCode & generateCode: explicit model required when len(Models)>1, usageMetadata settles.
	// Gemini-only content hooks refuse uninspectable completionItems responses fail-closed,
	// while an execution-controlled CloudCodePA gateway settles completeCode usageMetadata.
	gwExecNoHooks, err := NewGateway(s, Options{
		HTTPClient:        up.Client(),
		AllowHTTPForTests: true,
		TokenSource:       TokenSourceFunc(func(context.Context) (string, error) { return "gcp-tok", nil }),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "ccpa-gw"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		Execution: ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
			currentLease = &strictTokenBAICLease{}
			return currentLease, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}

	before := upstreamCalls.Load()
	badNoModel := httptest.NewRequest(http.MethodPost, "/v1internal:completeCode", strings.NewReader(`{"prefix":"func main() {"}`))
	recBadNoModel := httptest.NewRecorder()
	gwExecNoHooks.ServeHTTP(recBadNoModel, badNoModel)
	if recBadNoModel.Code != http.StatusBadRequest || upstreamCalls.Load() != before {
		t.Fatalf("expected 400 for omitted model with multi-model surface, got %d", recBadNoModel.Code)
	}

	respMode = "complete_code_bare"
	reqCC := httptest.NewRequest(http.MethodPost, "/v1internal:completeCode", strings.NewReader(`{"model":"gemini-2.5-flash","prefix":"func f() int {\n","suffix":"\n}","file_path":"main.go","language":"go","generation_config":{"maxOutputTokens":64},"metadata":{"ide":"vscode"}}`))
	recCC := httptest.NewRecorder()
	gwExecNoHooks.ServeHTTP(recCC, reqCC)
	if recCC.Code != http.StatusOK || !currentLease.result.Terminal {
		t.Fatalf("completeCode failed: code=%d body=%s lease=%+v", recCC.Code, recCC.Body.String(), currentLease)
	}
	if !strings.Contains(lastReqBody, `"project":"corp-proj"`) || !strings.Contains(lastReqBody, `"generationConfig"`) {
		t.Fatalf("expected completeCode project injection & camelCase normalization, got %s", lastReqBody)
	}
	obsCC := currentLease.observations[len(currentLease.observations)-1]
	if obsCC.Counters["uncached_input_tokens"] != 30 || obsCC.Counters["output_tokens"] != 6 {
		t.Fatalf("unexpected completeCode counters: %+v", obsCC.Counters)
	}

	// On gw with Gemini-candidates-only response hooks, completionItems is uninspectable and fails closed (403 HOOK_DENIED).
	recCCBlocked := httptest.NewRecorder()
	gw.ServeHTTP(recCCBlocked, httptest.NewRequest(http.MethodPost, "/v1internal:completeCode", strings.NewReader(`{"model":"gemini-2.5-flash","prefix":"func f() int {\n"}`)))
	if recCCBlocked.Code != http.StatusForbidden {
		t.Fatalf("expected 403 HOOK_DENIED for completeCode under FormatGemini-only hooks, got %d %s", recCCBlocked.Code, recCCBlocked.Body.String())
	}

	respMode = "generate_code_wrapped"
	reqGC := httptest.NewRequest(http.MethodPost, "/v1internal:generateCode", strings.NewReader(`{"model":"gemini-2.5-pro","project":"corp-proj","contents":[{"role":"user","parts":[{"text":"write func f"}]}]}`))
	recGC := httptest.NewRecorder()
	gw.ServeHTTP(recGC, reqGC)
	if recGC.Code != http.StatusOK || !currentLease.result.Terminal {
		t.Fatalf("generateCode failed: code=%d body=%s lease=%+v", recGC.Code, recGC.Body.String(), currentLease)
	}

	// Single-model surface injects s.Models[0] for completeCode when omitted.
	singleModelOps, _ := SelectOperations(CloudCodePACompleteCodeOperation)
	singleSurface := Surface{
		ID:         "ccpa-single",
		Protocol:   ProtocolCloudCodePA,
		Origin:     up.URL,
		APIVersion: "v1internal",
		Project:    "corp-proj",
		Models:     []string{"gemini-2.5-flash"},
		Operations: singleModelOps,
	}
	gwSingle, err := NewGateway(singleSurface, Options{
		HTTPClient:        up.Client(),
		AllowHTTPForTests: true,
		TokenSource:       TokenSourceFunc(func(context.Context) (string, error) { return "gcp-tok", nil }),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "ccpa-single"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	respMode = "complete_code_bare"
	recSingle := httptest.NewRecorder()
	gwSingle.ServeHTTP(recSingle, httptest.NewRequest(http.MethodPost, "/v1internal:completeCode", strings.NewReader(`{"prefix":"func a()"}`)))
	if recSingle.Code != http.StatusOK || !strings.Contains(lastReqBody, `"model":"gemini-2.5-flash"`) || !strings.Contains(lastReqBody, `"project":"corp-proj"`) {
		t.Fatalf("single-model completeCode failed: code=%d body=%s req=%s", recSingle.Code, recSingle.Body.String(), lastReqBody)
	}

	// 4. Reject mismatched project, unknown/smuggled fields, query credentials, and bad models fail-closed before upstream.
	before = upstreamCalls.Load()
	rejectCases := []struct {
		path string
		body string
		want int
	}{
		{"/v1internal:generateContent", `{"model":"gemini-2.5-pro","project":"victim-proj","request":{"contents":[{"parts":[{"text":"hi"}]}]}}`, http.StatusForbidden},
		{"/v1internal:generateContent", `{"model":"evil-model","project":"corp-proj","request":{"contents":[{"parts":[{"text":"hi"}]}]}}`, http.StatusForbidden},
		{"/v1internal:generateContent", `{"model":"gemini-2.5-pro","project":"corp-proj","request":{"cachedContent":"cachedContents/1","contents":[{"parts":[{"text":"hi"}]}]}}`, http.StatusBadRequest},
		{"/v1internal:generateContent", `{"model":"gemini-2.5-pro","project":"corp-proj","request":{"safetySettings":[],"contents":[{"parts":[{"text":"hi"}]}]}}`, http.StatusBadRequest},
		{"/v1internal:generateContent", `{"model":"gemini-2.5-pro","project":"corp-proj","extra":1,"request":{"contents":[{"parts":[{"text":"hi"}]}]}}`, http.StatusBadRequest},
		{"/v1internal:streamGenerateContent?alt=sse&key=secret", sseReqBody, http.StatusBadRequest},
		{"/v1internal:generateContent?alt=sse", sseReqBody, http.StatusBadRequest},
		{"/v1internal:completeCode", `{"model":"gemini-2.5-pro","project":"victim-proj","prefix":"x"}`, http.StatusForbidden},
		{"/v1internal:completeCode", `{"model":"gemini-2.5-pro","prefix":"x","cachedContent":"c/1"}`, http.StatusBadRequest},
		{"/v1internal:loadCodeAssist", `{"cloudaicompanionProject":"victim-proj"}`, http.StatusForbidden},
		{"/v1internal:onboardUser", `{"cloudaicompanionProject":"projects/victim-proj"}`, http.StatusForbidden},
		{"/v1internal:retrieveUserQuota", `{"project":"projects/victim-proj"}`, http.StatusForbidden},
		{"/v1internal:recordCodeAssistMetrics", `{"project":"victim-proj"}`, http.StatusForbidden},
		{"/v1internal:loadCodeAssist", `{"a":1,"a":2}`, http.StatusBadRequest},
		{"/v1internal:countTokens", `{"model":"evil-model","request":{"contents":[]}}`, http.StatusForbidden},
	}
	for _, tc := range rejectCases {
		rec := httptest.NewRecorder()
		gw.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body)))
		if rec.Code != tc.want || upstreamCalls.Load() != before {
			t.Fatalf("%s %s: got status=%d want=%d upstreamDelta=%d body=%s", tc.path, tc.body, rec.Code, tc.want, upstreamCalls.Load()-before, rec.Body.String())
		}
	}

	// 5. Control ops: allowed for matching project/omitted project, and NEVER record token usage!
	var legacyMu sync.Mutex
	var legacyObs []UsageObservation
	gwObs, err := NewGateway(s, Options{
		HTTPClient:        up.Client(),
		AllowHTTPForTests: true,
		TokenSource:       TokenSourceFunc(func(context.Context) (string, error) { return "gcp-tok", nil }),
		Context: func(*http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "r1", PrincipalID: "u1", ResourceID: "ccpa-gw"}, nil
		},
		Authorize: func(context.Context, contracts.RequestContext, Surface, Operation, Metadata) error { return nil },
		Observe: func(_ context.Context, _ Owner, obs UsageObservation) {
			legacyMu.Lock()
			legacyObs = append(legacyObs, obs)
			legacyMu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode string
		path string
		body string
	}{
		{"count_tokens", "/v1internal:countTokens", `{"request":{"model":"models/gemini-2.5-pro","contents":[{"parts":[{"text":"hi"}]}]}}`},
		{"load_code_assist", "/v1internal:loadCodeAssist", `{"cloudaicompanionProject":"corp-proj"}`},
		{"onboard_user", "/v1internal:onboardUser", `{"cloudaicompanionProject":"projects/corp-proj"}`},
		{"retrieve_quota", "/v1internal:retrieveUserQuota", `{"project":"projects/corp-proj"}`},
		{"record_metrics", "/v1internal:recordCodeAssistMetrics", `{"project":"corp-proj","metrics":[]}`},
	} {
		respMode = tc.mode
		rec := httptest.NewRecorder()
		gwObs.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s failed: %d %s", tc.path, rec.Code, rec.Body.String())
		}
	}
	legacyMu.Lock()
	if len(legacyObs) != 0 {
		t.Fatalf("expected 0 token usage observations for CloudCodePA control ops, got %+v", legacyObs)
	}
	legacyMu.Unlock()
}

func TestFIMCompletionsOperationsAndSSEUsage(t *testing.T) {
	opsOAI, err := SelectProviderOperations(ProviderOpenAI, openAICompletionsOperation)
	if err != nil || len(opsOAI) != 1 || opsOAI[0].Path != "/v1/completions" || opsOAI[0].Transport != SSE {
		t.Fatalf("openai.v1.completions op unexpected: %+v err=%v", opsOAI, err)
	}
	if cov := Coverage(opsOAI[0]); cov != (ExecutionCoverage{RequestCount: true, TokenProfile: "openai-text"}) {
		t.Fatalf("openai.v1.completions coverage = %+v", cov)
	}

	opsAz, err := SelectProviderOperations(ProviderAzureOpenAI, azureCompletionsOperation)
	if err != nil || len(opsAz) != 1 || opsAz[0].Path != "/openai/deployments/{model}/completions" || opsAz[0].Transport != SSE {
		t.Fatalf("azure.v1.completions op unexpected: %+v err=%v", opsAz, err)
	}
	if cov := Coverage(opsAz[0]); cov != (ExecutionCoverage{RequestCount: true, TokenProfile: "openai-text"}) {
		t.Fatalf("azure.v1.completions coverage = %+v", cov)
	}

	opsCompat, err := SelectProviderOperations(ProviderOpenAICompatible, compatCompletionsOperation)
	if err != nil || len(opsCompat) != 1 || opsCompat[0].Path != "{base}/completions" || opsCompat[0].Transport != SSE {
		t.Fatalf("compat.completions op unexpected: %+v err=%v", opsCompat, err)
	}
	if cov := Coverage(opsCompat[0]); cov != (ExecutionCoverage{RequestCount: true}) {
		t.Fatalf("compat.completions coverage = %+v", cov)
	}

	// Azure deployment completions require APIVersion.
	badAz := Surface{
		ID:         "az-no-ver",
		Protocol:   ProtocolOpenAIChat,
		Origin:     "https://my-res.openai.azure.com",
		Models:     []string{"dep-fim"},
		Operations: opsAz,
		Provider:   &Provider{ID: ProviderAzureOpenAI},
	}
	if err := badAz.Validate(); err == nil {
		t.Fatal("expected azure.v1.completions without api_version to fail validation")
	}

	// Test unary + SSE with [DONE] and interrupted SSE without [DONE] on OpenAI & Azure & Compat.
	streamMode := "normal"
	up := newProviderUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch streamMode {
		case "unary":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"cmpl-1","object":"text_completion","model":"gpt-3.5-turbo-instruct","choices":[{"text":"return 42","index":0,"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":4,"total_tokens":16,"prompt_tokens_details":{"cached_tokens":2}}}`)
		case "sse_done":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"cmpl-2\",\"object\":\"text_completion\",\"model\":\"gpt-3.5-turbo-instruct\",\"choices\":[{\"text\":\"return \",\"index\":0,\"finish_reason\":null}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"id\":\"cmpl-2\",\"object\":\"text_completion\",\"model\":\"gpt-3.5-turbo-instruct\",\"choices\":[{\"text\":\"42\",\"index\":0,\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":4,\"total_tokens\":16,\"prompt_tokens_details\":{\"cached_tokens\":2}}}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		case "sse_no_done":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"cmpl-3\",\"object\":\"text_completion\",\"model\":\"gpt-3.5-turbo-instruct\",\"choices\":[{\"text\":\"42\",\"index\":0,\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":4,\"total_tokens\":16,\"prompt_tokens_details\":{\"cached_tokens\":2}}}\n\n")
		}
	})

	// OpenAI unary & SSE + interrupted SSE without [DONE].
	lease := &modelLease{}
	gwOAI := providerGateway(t, providerSurface(t, up.URL, Provider{ID: ProviderOpenAI}, ProtocolOpenAIChat, []string{"gpt-3.5-turbo-instruct"}, openAICompletionsOperation), headerCredential("Authorization", "Bearer "), lease, nil)

	streamMode = "unary"
	w1 := providerServe(gwOAI, http.MethodPost, "/v1/completions", `{"model":"gpt-3.5-turbo-instruct","prompt":"func f() int { ","suffix":"}"}`, nil)
	if w1.Code != http.StatusOK || !lease.isSettled() {
		t.Fatalf("OpenAI unary completions failed: code=%d settled=%v body=%s", w1.Code, lease.isSettled(), w1.Body.String())
	}
	v1 := singleTerminal(t, lease)
	if v1.Counters["uncached_input_tokens"] != 10 || v1.Counters["cached_tokens"] != 2 || v1.Counters["output_tokens"] != 4 {
		t.Fatalf("unexpected OpenAI completions usage: %+v", v1.Counters)
	}

	lease = &modelLease{}
	gwOAI = providerGateway(t, providerSurface(t, up.URL, Provider{ID: ProviderOpenAI}, ProtocolOpenAIChat, []string{"gpt-3.5-turbo-instruct"}, openAICompletionsOperation), headerCredential("Authorization", "Bearer "), lease, nil)
	streamMode = "sse_done"
	w2 := providerServe(gwOAI, http.MethodPost, "/v1/completions", `{"model":"gpt-3.5-turbo-instruct","prompt":"x","stream":true,"stream_options":{"include_usage":true}}`, nil)
	if w2.Code != http.StatusOK || !lease.isSettled() {
		t.Fatalf("OpenAI SSE completions failed: code=%d settled=%v", w2.Code, lease.isSettled())
	}

	// Missing [DONE] fails closed on controlled SSE.
	lease = &modelLease{}
	gwOAI = providerGateway(t, providerSurface(t, up.URL, Provider{ID: ProviderOpenAI}, ProtocolOpenAIChat, []string{"gpt-3.5-turbo-instruct"}, openAICompletionsOperation), headerCredential("Authorization", "Bearer "), lease, nil)
	streamMode = "sse_no_done"
	w3 := providerServe(gwOAI, http.MethodPost, "/v1/completions", `{"model":"gpt-3.5-turbo-instruct","prompt":"x","stream":true,"stream_options":{"include_usage":true}}`, nil)
	if w3.Code != http.StatusBadGateway || lease.isSettled() || len(lease.terminalObservations()) != 0 {
		t.Fatalf("expected missing [DONE] stream to fail closed with 502: code=%d settled=%v obs=%+v", w3.Code, lease.isSettled(), lease.observations)
	}

	// Azure deployment completions with StreamUsageInject and pinned api-version.
	lease = &modelLease{}
	gwAz := providerGateway(t, providerSurface(t, up.URL, Provider{ID: ProviderAzureOpenAI, APIVersion: "2024-10-21", StreamUsage: StreamUsageInject}, ProtocolOpenAIChat, []string{"dep-fim"}, azureCompletionsOperation), headerCredential("api-key", ""), lease, nil)
	streamMode = "sse_done"
	wAz := providerServe(gwAz, http.MethodPost, "/openai/deployments/dep-fim/completions?api-version=evil", `{"prompt":"x","stream":true}`, nil)
	if wAz.Code != http.StatusOK || !lease.isSettled() {
		t.Fatalf("Azure SSE completions failed: code=%d settled=%v body=%s", wAz.Code, lease.isSettled(), wAz.Body.String())
	}
	lastAz := up.calls()[len(up.calls())-1]
	if lastAz.query != "api-version=2024-10-21" || !strings.Contains(lastAz.body, `"include_usage":true`) {
		t.Fatalf("unexpected Azure call query/body: %+v", lastAz)
	}

	// Compat completions with legacy Observe.
	var compatObs []UsageObservation
	gwCompat := providerGateway(t, providerSurface(t, up.URL, Provider{ID: ProviderOpenAICompatible, BasePath: "/v1", UsageSemantics: UsageSemanticsOpenAI}, ProtocolOpenAIChat, []string{"qwen-coder"}, compatCompletionsOperation), NoCredential(), nil, func(o *Options) {
		o.Observe = func(_ context.Context, _ Owner, obs UsageObservation) {
			compatObs = append(compatObs, obs)
		}
	})
	streamMode = "sse_done"
	wCompat := providerServe(gwCompat, http.MethodPost, "/v1/completions", `{"model":"qwen-coder","prompt":"def f():","stream":true}`, nil)
	if wCompat.Code != http.StatusOK || len(compatObs) != 1 || !compatObs[0].Terminal || compatObs[0].Counters["input_tokens"] != 12 {
		t.Fatalf("compat SSE completions unexpected: code=%d obs=%+v", wCompat.Code, compatObs)
	}
}
