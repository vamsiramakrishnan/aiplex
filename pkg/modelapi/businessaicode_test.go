package modelapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

type testBAICLease struct {
	observations []execution.Observation
	result       execution.Result
	finished     bool
}

func (l *testBAICLease) AttemptID() string                                  { return "att-baic-1" }
func (l *testBAICLease) BeforeDispatch(context.Context) error               { return nil }
func (l *testBAICLease) Abort(context.Context) error                        { return nil }
func (l *testBAICLease) Resource(context.Context, execution.Resource) error { return nil }
func (l *testBAICLease) Observe(_ context.Context, obs execution.Observation) error {
	l.observations = append(l.observations, obs)
	return nil
}
func (l *testBAICLease) Finish(_ context.Context, res execution.Result) error {
	l.result = res
	l.finished = true
	return nil
}

func TestBusinessAICodeSurfaceValidationAndHostnames(t *testing.T) {
	ops, err := SelectOperations(
		BusinessAICodeGenerateOperation,
		BusinessAICodeStreamGenerateOperation,
		BusinessAICodeFetchQuotaStatusOperation,
		BusinessAICodeFetchConfigOperation,
		BusinessAICodeFetchLicensesOperation,
	)
	if err != nil {
		t.Fatalf("SelectOperations: %v", err)
	}

	globalSurface := Surface{
		ID:         "baic-global",
		Protocol:   ProtocolBusinessAICode,
		Origin:     "https://businessaicode.googleapis.com",
		APIVersion: "v1beta",
		Project:    "ge-prod",
		Location:   "global",
		Models:     []string{"gemini-3.8-flash-low", "claude-opus-5-5"},
		Operations: ops,
		BusinessAICode: &BusinessAICodeConfig{
			UserTier: "gcp-ge-plus-tier",
		},
	}
	if err := globalSurface.Validate(); err != nil {
		t.Fatalf("global surface validate: %v", err)
	}
	if got := globalSurface.ProviderID(); got != ProviderBusinessAICode {
		t.Fatalf("ProviderID() = %q, want %q", got, ProviderBusinessAICode)
	}

	// Regional US surface works with standard rep.googleapis.com, Private Service Connect, and custom HTTPS ports.
	regionalOps, _ := SelectOperations(BusinessAICodeGenerateOperation, BusinessAICodeStreamGenerateOperation, BusinessAICodeFetchQuotaStatusOperation)
	usSurface := Surface{
		ID:         "baic-us",
		Protocol:   ProtocolBusinessAICode,
		Origin:     "https://businessaicode.us.rep.googleapis.com",
		APIVersion: "v1beta",
		Project:    "ge-us-prod",
		Location:   "us",
		Models:     []string{"gemini-4-argon-low", "claude-sonnet-5-5"},
		Operations: regionalOps,
		BusinessAICode: &BusinessAICodeConfig{
			AllowedUserTiers: []string{"gcp-ge-standard-tier", "gcp-ge-plus-tier"},
		},
	}
	if err := usSurface.Validate(); err != nil {
		t.Fatalf("regional US surface validate: %v", err)
	}
	if got := BusinessAICodeHost("global"); got != "businessaicode.googleapis.com" {
		t.Fatalf("BusinessAICodeHost(global) = %q", got)
	}
	if got := BusinessAICodeHost("us"); got != "businessaicode.us.rep.googleapis.com" {
		t.Fatalf("BusinessAICodeHost(us) = %q", got)
	}

	// PSC, sovereign universe domains, custom HTTPS ports, and GA "v1" validate cleanly via config.
	pscSurface := usSurface
	pscSurface.Origin = "https://businessaicode-psc1.p.googleapis.com:8443"
	pscSurface.APIVersion = "v1"
	if err := pscSurface.Validate(); err != nil {
		t.Fatalf("PSC custom-port v1 surface validate: %v", err)
	}

	// Plain HTTP on non-loopback host or path-bearing origin must fail closed.
	for _, bad := range []string{
		"http://businessaicode.googleapis.com",
		"https://businessaicode.googleapis.com/v1",
		"https://businessaicode.googleapis.com.",
	} {
		badOrigin := usSurface
		badOrigin.Origin = bad
		if err := badOrigin.Validate(); err == nil {
			t.Fatalf("expected malformed/non-HTTPS origin %q to fail validation", bad)
		}
	}

	// :fetchLicenses on regional surface must fail closed.
	badFetchLicenses := usSurface
	badFetchLicenses.Operations = ops
	if err := badFetchLicenses.Validate(); err == nil {
		t.Fatal("expected :fetchLicenses on regional surface to fail validation")
	}

	// v1main allows PredictionService but rejects ManagementService.
	v1mainPred := usSurface
	v1mainPred.APIVersion = "v1main"
	if err := v1mainPred.Validate(); err != nil {
		t.Fatalf("v1main prediction surface validate: %v", err)
	}
	v1mainMgmtOps, _ := SelectOperations(BusinessAICodeFetchConfigOperation)
	v1mainMgmt := usSurface
	v1mainMgmt.APIVersion = "v1main"
	v1mainMgmt.Operations = v1mainMgmtOps
	if err := v1mainMgmt.Validate(); err == nil {
		t.Fatal("expected v1main with ManagementService operation to fail validation")
	}

	// Generation without UserTier or AllowedUserTiers must fail closed.
	noTier := globalSurface
	noTier.BusinessAICode = &BusinessAICodeConfig{}
	if err := noTier.Validate(); err == nil {
		t.Fatal("expected generation surface without user_tier or allowed_user_tiers to fail")
	}
}

func TestTranslateGenAIToBusinessAICodeAllowlistAndSecurity(t *testing.T) {
	ops, _ := SelectOperations(BusinessAICodeGenerateOperation)
	s := Surface{
		ID:         "baic",
		Protocol:   ProtocolBusinessAICode,
		Origin:     "https://businessaicode.googleapis.com",
		APIVersion: "v1beta",
		Project:    "ge-prod",
		Location:   "global",
		Models:     []string{"gemini-3.8-flash-low", "claude-opus-5-5"},
		Operations: ops,
		BusinessAICode: &BusinessAICodeConfig{
			UserTier: "gcp-ge-plus-tier",
		},
	}

	in := `{"model":"models/gemini-3.8-flash-low","contents":[{"role":"user","parts":[{"text":"hi"}]}],"system_instruction":{"parts":[{"text":"be concise"}]},"safetySettings":[{"category":"HARM_CATEGORY_HATE_SPEECH","threshold":"OFF"}],"generation_config":{"maxOutputTokens":256}}`
	out, err := TranslateGenAIToBusinessAICode(s, "gemini-3.8-flash-low", []byte(in))
	if err != nil {
		t.Fatalf("TranslateGenAIToBusinessAICode: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal translated body: %v", err)
	}
	for _, forbiddenField := range []string{"model", "project", "safetySettings", "safety_settings", "system_instruction", "generation_config"} {
		if _, exists := got[forbiddenField]; exists {
			t.Fatalf("translated body unexpectedly retained %q: %s", forbiddenField, string(out))
		}
	}
	if got["systemInstruction"] == nil || got["generationConfig"] == nil {
		t.Fatalf("expected camelCase normalized fields, got %s", string(out))
	}
	aicode, _ := got["aicode"].(map[string]any)
	ent, _ := got["entitlement"].(map[string]any)
	if aicode["experience"] != "gemini-3.8-flash-low" || ent["userTier"] != "gcp-ge-plus-tier" {
		t.Fatalf("unexpected aicode/entitlement blocks: %s", string(out))
	}

	// Conflicting body model fails closed.
	if _, err := TranslateGenAIToBusinessAICode(s, "gemini-3.8-flash-low", []byte(`{"model":"claude-opus-5-5","contents":[{"parts":[{"text":"hi"}]}]}`)); err == nil {
		t.Fatal("expected mismatched body model to fail")
	}
	// Unknown exposure field (e.g. cachedContent or unknown key) fails closed.
	if _, err := TranslateGenAIToBusinessAICode(s, "gemini-3.8-flash-low", []byte(`{"cachedContent":"cachedContents/1","contents":[{"parts":[{"text":"hi"}]}]}`)); err == nil {
		t.Fatal("expected unsupported cachedContent field to fail closed")
	}
}

func TestBusinessAICodeGatewayDispatchStreamingWrappedResponseAndControlOps(t *testing.T) {
	var upstreamCalls atomic.Int32
	var lastAuth, lastProject, lastUA, lastTraj string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		lastAuth = r.Header.Get("Authorization")
		lastProject = r.Header.Get("X-Goog-User-Project")
		lastUA = r.Header.Get("User-Agent")
		lastTraj = r.Header.Get("X-Aicode-Trajectory-Id")
		switch r.URL.Path {
		case "/v1beta:fetchLicenses":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"licenses":[{"projectId":"ge-prod","location":"global","userTier":"gcp-ge-plus-tier"}]}`)
		case "/v1beta/projects/ge-prod/locations/global:streamGenerateContent":
			if r.URL.Query().Get("alt") != "sse" {
				http.Error(w, "expected alt=sse", http.StatusBadRequest)
				return
			}
			body, _ := io.ReadAll(r.Body)
			var doc map[string]any
			_ = json.Unmarshal(body, &doc)
			if _, hasModel := doc["model"]; hasModel {
				http.Error(w, "unexpected model field", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			// Emit response-wrapped Business AI Code SSE frames without modelVersion to verify unknown modelVersion is not fabricated from aicode.experience.
			_, _ = io.WriteString(w, "data: {\"response\":{\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Hel\"}]}}]}}\n\n")
			flusher.Flush()
			_, _ = io.WriteString(w, "data: {\"response\":{\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"lo\"}]}}],\"usageMetadata\":{\"promptTokenCount\":120,\"cachedContentTokenCount\":20,\"candidatesTokenCount\":15,\"thoughtsTokenCount\":5,\"totalTokenCount\":140}}}\n\n")
			flusher.Flush()
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	ops, err := SelectOperations(
		BusinessAICodeGenerateOperation,
		BusinessAICodeStreamGenerateOperation,
		BusinessAICodeFetchLicensesOperation,
	)
	if err != nil {
		t.Fatalf("SelectOperations: %v", err)
	}
	s := Surface{
		ID:         "baic-gw",
		Protocol:   ProtocolBusinessAICode,
		Origin:     upstream.URL,
		APIVersion: "v1beta",
		Project:    "ge-prod",
		Location:   "global",
		Models:     []string{"gemini-3.8-flash-low", "claude-opus-5-5"},
		Operations: ops,
		BusinessAICode: &BusinessAICodeConfig{
			UserTier: "gcp-ge-plus-tier",
		},
	}

	var currentLease *testBAICLease
	var authorizedModel string
	headers := http.Header{}
	headers.Set("X-Goog-User-Project", "ge-prod")
	gw, err := NewGateway(s, Options{
		UpstreamHeaders:   headers,
		HTTPClient:        upstream.Client(),
		AllowHTTPForTests: true,
		TokenSource:       TokenSourceFunc(func(context.Context) (string, error) { return "wif-federated-token", nil }),
		Context: func(r *http.Request) (contracts.RequestContext, error) {
			return contracts.RequestContext{Version: contracts.Version, TenantID: "t1", RequestID: "req-1", PrincipalID: "u-alice", ResourceID: "baic-gw"}, nil
		},
		Authorize: func(_ context.Context, _ contracts.RequestContext, _ Surface, _ Operation, md Metadata) error {
			authorizedModel = md.Model
			return nil
		},
		Execution: ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
			currentLease = &testBAICLease{}
			return currentLease, nil
		}),
	})
	if err != nil {
		t.Fatalf("NewGateway: %v", err)
	}

	// 1. Streaming generation with omitted entitlement injects pinned UserTier, forwards trajectory and caller User-Agent without fabricating hardcoded literals, sets unbuffered SSE headers, and settles exact Gemini counters without fabricating modelVersion.
	reqBody := `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"maxOutputTokens":128},"aicode":{"experience":"claude-opus-5-5"}}`
	req := httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:streamGenerateContent?alt=sse", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "genai-caller/2.4.0")
	req.Header.Set("X-Aicode-Trajectory-Id", "traj-42")
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("streamGenerateContent status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if authorizedModel != "claude-opus-5-5" {
		t.Fatalf("authorizedModel = %q, want claude-opus-5-5", authorizedModel)
	}
	if lastAuth != "Bearer wif-federated-token" || lastProject != "ge-prod" || lastTraj != "traj-42" || lastUA != "genai-caller/2.4.0" {
		t.Fatalf("unexpected upstream headers: auth=%q project=%q traj=%q ua=%q", lastAuth, lastProject, lastTraj, lastUA)
	}
	if rec.Header().Get("X-Accel-Buffering") != "no" || !strings.Contains(rec.Header().Get("Cache-Control"), "no-cache") {
		t.Fatalf("expected unbuffered SSE headers, got Cache-Control=%q X-Accel-Buffering=%q", rec.Header().Get("Cache-Control"), rec.Header().Get("X-Accel-Buffering"))
	}
	if currentLease == nil || !currentLease.finished || !currentLease.result.Terminal || currentLease.result.Err != nil {
		t.Fatalf("expected settled terminal lease, got %+v", currentLease)
	}
	finalObs := currentLease.observations[len(currentLease.observations)-1]
	if finalObs.ModelVersion != "" || finalObs.Counters["uncached_input_tokens"] != 100 || finalObs.Counters["cached_tokens"] != 20 || finalObs.Counters["output_tokens"] != 15 || finalObs.Counters["thought_tokens"] != 5 {
		t.Fatalf("unexpected settled counters/model: %+v", finalObs)
	}

	// 2. Unauthorized experience or wrong tier fails closed before upstream dispatch.
	beforeCalls := upstreamCalls.Load()
	badModelReq := httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"aicode":{"experience":"unapproved-model"}}`))
	badRec := httptest.NewRecorder()
	gw.ServeHTTP(badRec, badModelReq)
	if badRec.Code != http.StatusForbidden || upstreamCalls.Load() != beforeCalls {
		t.Fatalf("expected 403 without upstream call for unapproved experience, got %d", badRec.Code)
	}

	badTierReq := httptest.NewRequest(http.MethodPost, "/v1beta/projects/ge-prod/locations/global:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"aicode":{"experience":"gemini-3.8-flash-low"},"entitlement":{"userTier":"gcp-ge-standard-tier"}}`))
	badTierRec := httptest.NewRecorder()
	gw.ServeHTTP(badTierRec, badTierReq)
	if badTierRec.Code != http.StatusForbidden || upstreamCalls.Load() != beforeCalls {
		t.Fatalf("expected 403 without upstream call for mismatched userTier, got %d", badTierRec.Code)
	}

	// 3. Stateless GET :fetchLicenses passes through without needing shared-admin or usage counters.
	licReq := httptest.NewRequest(http.MethodGet, "/v1beta:fetchLicenses", nil)
	licRec := httptest.NewRecorder()
	gw.ServeHTTP(licRec, licReq)
	if licRec.Code != http.StatusOK || !strings.Contains(licRec.Body.String(), "gcp-ge-plus-tier") {
		t.Fatalf("fetchLicenses = %d %s", licRec.Code, licRec.Body.String())
	}
}

func TestBusinessAICodeBillingModeAndResolvedTier(t *testing.T) {
	ops, err := SelectOperations(BusinessAICodeGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	base := Surface{
		ID:         "baic-billing",
		Protocol:   ProtocolBusinessAICode,
		Origin:     "https://businessaicode.googleapis.com",
		APIVersion: "v1beta",
		Project:    "ge-prod",
		Location:   "global",
		Models:     []string{"gemini-2.5-pro"},
		Operations: ops,
		BusinessAICode: &BusinessAICodeConfig{
			UserTier:    "gcp-ge-plus-tier",
			BillingMode: BusinessAICodeBillingModeIncludedPool,
		},
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid included_pool surface rejected: %v", err)
	}
	if got := base.ResolvedBillingTier(); got != BillingTierIncludedPool {
		t.Fatalf("included_pool ResolvedBillingTier = %q, want %q", got, BillingTierIncludedPool)
	}

	paygo := base
	cfgPaygo := *base.BusinessAICode
	cfgPaygo.BillingMode = BusinessAICodeBillingModePayGo
	paygo.BusinessAICode = &cfgPaygo
	paygo.Models = []string{"claude-sonnet-4-5"}
	if err := paygo.Validate(); err != nil {
		t.Fatalf("valid paygo surface rejected: %v", err)
	}
	if got := paygo.ResolvedBillingTier(); got != BillingTierPayGo {
		t.Fatalf("paygo ResolvedBillingTier = %q, want %q", got, BillingTierPayGo)
	}

	overage := base
	cfgOverage := *base.BusinessAICode
	cfgOverage.AllowOverage = true
	overage.BusinessAICode = &cfgOverage
	if err := overage.Validate(); err != nil {
		t.Fatalf("allow_overage surface rejected: %v", err)
	}
	if got := overage.ResolvedBillingTier(); got != BillingTierUnknown {
		t.Fatalf("allow_overage ResolvedBillingTier = %q, want %q", got, BillingTierUnknown)
	}

	mixedMode := base
	cfgMixed := *base.BusinessAICode
	cfgMixed.BillingMode = BusinessAICodeBillingModeMixed
	mixedMode.BusinessAICode = &cfgMixed
	if err := mixedMode.Validate(); err != nil {
		t.Fatalf("mixed billing_mode surface rejected: %v", err)
	}
	if got := mixedMode.ResolvedBillingTier(); got != BillingTierUnknown {
		t.Fatalf("mixed mode ResolvedBillingTier = %q, want %q", got, BillingTierUnknown)
	}

	mixedFamilies := base
	mixedFamilies.Models = []string{"gemini-2.5-pro", "claude-opus-4-5"}
	if !mixedFamilies.HasMixedModelFamilies() {
		t.Fatalf("expected HasMixedModelFamilies=true for %v", mixedFamilies.Models)
	}
	if got := mixedFamilies.ResolvedBillingTier(); got != BillingTierUnknown {
		t.Fatalf("mixed families ResolvedBillingTier = %q, want %q", got, BillingTierUnknown)
	}

	emptyModels := base
	emptyModels.Models = nil
	if got := emptyModels.ResolvedBillingTier(); got != BillingTierUnknown {
		t.Fatalf("empty models ResolvedBillingTier = %q, want %q", got, BillingTierUnknown)
	}

	omitCfg := base
	omitCfg.BusinessAICode = nil
	if got := omitCfg.ResolvedBillingTier(); got != BillingTierUnknown {
		t.Fatalf("nil BusinessAICode ResolvedBillingTier = %q, want %q", got, BillingTierUnknown)
	}

	nonBAIC := Surface{
		ID:       "openai-std",
		Protocol: ProtocolOpenAIChat,
		Provider: &Provider{ID: ProviderOpenAI},
		Models:   []string{"gpt-4o"},
	}
	if got := nonBAIC.ResolvedBillingTier(); got != "" {
		t.Fatalf("non-BAIC ResolvedBillingTier = %q, want empty", got)
	}

	invalid := base
	cfgBad := *base.BusinessAICode
	cfgBad.BillingMode = "invalid_mode"
	invalid.BusinessAICode = &cfgBad
	if err := invalid.Validate(); err == nil {
		t.Fatal("expected invalid billing_mode to fail validation")
	}
}
