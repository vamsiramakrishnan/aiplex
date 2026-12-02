package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func newAdversarialBAICChain(t *testing.T) (*apFixture, http.Handler, *atomic.Int32) {
	t.Helper()
	var baicUpstreamCalls atomic.Int32
	baicUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		baicUpstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":fetchLicenses"):
			_, _ = io.WriteString(w, `{"licenses":[{"tier":"gcp-ge-enterprise-tier"}]}`)
		case strings.HasSuffix(r.URL.Path, ":fetchQuotaStatus"):
			_, _ = io.WriteString(w, `{"remainingFraction":0.9}`)
		case strings.HasSuffix(r.URL.Path, ":sendTelemetry"):
			_, _ = io.WriteString(w, `{"forwarded":true}`)
		default:
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"baic ok"}]}}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"totalTokenCount":6}}}`)
		}
	}))
	t.Cleanup(baicUp.Close)

	f := newAPFixture(t)
	t.Setenv("TEST_ADV_BAIC_TOK", "baic-upstream-secret")
	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{f.upstream.URL, baicUp.URL},
			AllowLoopback:  true,
		},
		Identities: []connections.Identity{
			{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{f.upstream.URL}},
			{ID: "baic-host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "TEST_ADV_BAIC_TOK", AllowedOrigins: []string{baicUp.URL}},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Runtime = rt
	f.h.PublicURL = "https://aiplex.corp.example"

	baicOps, err := modelapi.SelectOperations(
		modelapi.BusinessAICodeGenerateOperation,
		modelapi.BusinessAICodeStreamGenerateOperation,
		modelapi.BusinessAICodeFetchLicensesOperation,
		modelapi.BusinessAICodeGetQuotaStatusOperation,
		modelapi.BusinessAICodeSendGlobalTelemetryOperation,
	)
	if err != nil {
		t.Fatal(err)
	}
	f.put("model-surface", "baic-global", ModelConnection{
		Surface: modelapi.Surface{
			ID:             "baic-global",
			Protocol:       modelapi.ProtocolBusinessAICode,
			Origin:         baicUp.URL,
			APIVersion:     "v1beta",
			Project:        "corp-ge-prod",
			Location:       "global",
			Models:         []string{"gemini-2.5-pro"},
			Operations:     baicOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{AllowedUserTiers: []string{"gcp-ge-enterprise-tier"}},
		},
		IdentityRef: "baic-host",
	})
	f.put("agent-connection", "gem-ent", cloudagents.Connection{
		ID:             "gem-ent",
		TenantID:       "tenant",
		Provider:       cloudagents.GeminiEnterprise,
		Endpoint:       baicUp.URL,
		ResourceID:     "projects/corp-ge-prod/locations/global/collections/default_collection/engines/e1/assistants/default_assistant",
		IdentityRef:    "baic-host",
		APIVersion:     "v1alpha",
		GovernanceMode: "invocation",
	})

	ap := apSpec()
	ap.Models = append(ap.Models, AccessPointModel{
		Name:        "baic-gemini",
		SurfaceRef:  "baic-global",
		NativeModel: "gemini-2.5-pro",
	})
	ap.Agents = []AccessPointAgent{{Name: "corp-agent", ConnectionRef: "gem-ent"}}
	apRaw, err := json.Marshal(ap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: AccessPointKind, ID: "ide", Spec: apRaw}, 1); err != nil {
		t.Fatal(err)
	}

	allScopes := append([]string{
		"llm:surface:baic-global:*",
		"a2a:agent:gem-ent:*",
	}, apAllScopes...)
	iamStore := registry.NewMemoryStore()
	if err := iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID:     "eng-admin",
		Group:  "platform-eng",
		Role:   models.RoleAdmin,
		Scopes: allScopes,
	}); err != nil {
		t.Fatal(err)
	}
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier:        nativeKeyVerifier{},
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})
	f.h.ResolveAccess = validator.SyncUserScopes
	f.as(nil)

	outer := chi.NewRouter()
	outer.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	f.h.MountAccessPointEndpoints(outer)
	outer.Route("/api/v1", func(r chi.Router) {
		r.Use(RequireIdentity(false))
		f.h.MountAccessPoints(r)
		r.Handle("/llm/gateway/{id}/*", http.HandlerFunc(f.h.ClientGateway))
	})
	return f, outer, &baicUpstreamCalls
}

// TestRepro_NativeKeyGuardBypassedOnGeneralizedBAICRoutesAndRawPaths verifies
// S2-1: NativeKeyHeaders / nativeKeyRoute honors RawPath and generalized BAIC
// and colon-verb routes across /ap/ and /api/v1/llm/gateway/{id}/.
func TestRepro_NativeKeyGuardBypassedOnGeneralizedBAICRoutesAndRawPaths(t *testing.T) {
	_, handler, _ := newAdversarialBAICChain(t)

	// Baseline: v1beta location route with unsupported verb + ?key= is refused 401 by NativeKeyHeaders.
	wBase := nativeKeyDo(handler, http.MethodPost,
		"/ap/ide/v1beta/projects/corp-ge-prod/locations/us:loadCodeAssist?key=AIzaLeakMarker",
		`{}`, "Authorization", "Bearer "+nativeKeyToken)
	if wBase.Code != http.StatusUnauthorized {
		t.Fatalf("baseline v1beta ?key= expected 401, got %d %s", wBase.Code, wBase.Body.String())
	}

	// Sub-case 1a: Same route with v1internal / v2beta must also refuse ?key= with 401 (never pass through to 404).
	for _, path := range []string{
		"/ap/ide/v1internal/projects/corp-ge-prod/locations/us:loadCodeAssist?key=AIzaLeakMarker",
		"/ap/ide/v2beta/projects/corp-ge-prod/locations/us:fetchLicenses?key=AIzaLeakMarker",
		"/ap/ide/v2beta/projects/corp-ge-prod/locations/US:generateContent?key=AIzaLeakMarker",
	} {
		w := nativeKeyDo(handler, http.MethodPost, path, `{}`, "Authorization", "Bearer "+nativeKeyToken)
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "query") {
			t.Errorf("query_key_bypass on %s: observed HTTP %d %s; expected HTTP 401 refusing URL query credentials",
				path, w.Code, strings.TrimSpace(w.Body.String()))
		}
	}

	// Sub-case 1b: Conflicting Authorization + X-Goog-Api-Key on v1internal BAIC location route must be refused 401.
	wConflict := nativeKeyDo(handler, http.MethodPost,
		"/ap/ide/v1internal/projects/corp-ge-prod/locations/us:loadCodeAssist",
		`{}`,
		"Authorization", "Bearer "+nativeKeyToken,
		"X-Goog-Api-Key", "AIzaConflictingProviderKey",
	)
	if wConflict.Code != http.StatusUnauthorized {
		t.Errorf("conflicting_header_bypass on v1internal BAIC route: observed HTTP %d %s; expected HTTP 401 conflicting credentials refusal",
			wConflict.Code, strings.TrimSpace(wConflict.Body.String()))
	}

	// Sub-case 1c: X-Goog-Api-Key alone with valid AIPlex token on v2beta BAIC location route must authenticate (404 unsupported op, not 401).
	wXGoog := nativeKeyDo(handler, http.MethodPost,
		"/ap/ide/v2beta/projects/corp-ge-prod/locations/us:loadCodeAssist",
		`{}`,
		"X-Goog-Api-Key", nativeKeyToken,
	)
	if wXGoog.Code == http.StatusUnauthorized {
		t.Errorf("x_goog_api_key_ignored on v2beta BAIC route: observed HTTP %d %s; expected authenticated caller reaching handler (HTTP 404 UNSUPPORTED_OPERATION)",
			wXGoog.Code, strings.TrimSpace(wXGoog.Body.String()))
	}

	// Sub-case 2: RawPath with '%2F' in {apid} or {gcpProject} matches chi model route and refuses ?key=.
	for _, rawTarget := range []string{
		"/ap/ide%2Fsub/v1beta:recordTelemetry?key=AIzaLeakMarker",
		"/ap/ide/v1internal/projects/corp%2Fsub/locations/us:generateContent?key=AIzaLeakMarker",
	} {
		w := nativeKeyDo(handler, http.MethodPost, rawTarget, `{}`, "Authorization", "Bearer "+nativeKeyToken)
		if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "query") {
			t.Errorf("rawpath_query_key_bypass on %s: observed HTTP %d %s; expected HTTP 401 refusing URL query credentials",
				rawTarget, w.Code, strings.TrimSpace(w.Body.String()))
		}
	}

	// Sub-case 3: /api/v1/llm/gateway/{id}/v1:recordTelemetry with X-Goog-Api-Key must authenticate like v1beta:recordTelemetry (400 unsupported op, not 401).
	wGwBeta := nativeKeyDo(handler, http.MethodPost, "/api/v1/llm/gateway/baic-global/v1beta:recordTelemetry", `{}`, "X-Goog-Api-Key", nativeKeyToken)
	wGwV1 := nativeKeyDo(handler, http.MethodPost, "/api/v1/llm/gateway/baic-global/v1:recordTelemetry", `{}`, "X-Goog-Api-Key", nativeKeyToken)
	if wGwBeta.Code == http.StatusUnauthorized || wGwV1.Code != wGwBeta.Code {
		t.Errorf("gateway_generalized_version_x_goog_api_key_drift: v1beta:recordTelemetry answered %d, but v1:recordTelemetry answered %d %s; expected both to authenticate X-Goog-Api-Key and return %d",
			wGwBeta.Code, wGwV1.Code, strings.TrimSpace(wGwV1.Body.String()), wGwBeta.Code)
	}
}

// TestRepro_BAICAndTelemetryRoutesAcceptDotDotVersionTokens verifies S2-5:
// version and project segments containing ".." are rejected across all BAIC
// and telemetry access-point handlers.
func TestRepro_BAICAndTelemetryRoutesAcceptDotDotVersionTokens(t *testing.T) {
	_, handler, baicUpstreamCalls := newAdversarialBAICChain(t)

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/ap/ide/v1..beta:recordTelemetry", `{"ok":true}`},
		{http.MethodPost, "/ap/ide/v1..beta:sendTelemetry", `{"events":[]}`},
		{http.MethodGet, "/ap/ide/v1..beta:fetchLicenses", ""},
		{http.MethodGet, "/ap/ide/v1..beta/projects/corp-ge-prod/locations/global:fetchQuotaStatus", ""},
		{http.MethodGet, "/ap/ide/v1beta/projects/corp..prod/locations/global:fetchQuotaStatus", ""},
	} {
		before := baicUpstreamCalls.Load()
		w := nativeKeyDo(handler, tc.method, tc.path, tc.body, "Authorization", "Bearer "+nativeKeyToken)
		after := baicUpstreamCalls.Load()
		if w.Code == http.StatusOK || after != before {
			t.Errorf("dotdot_segment_accepted on %s %s: observed HTTP %d %s (upstream_calls_delta=%d); expected 400/404 refusal and 0 upstream calls",
				tc.method, tc.path, w.Code, strings.TrimSpace(w.Body.String()), after-before)
		}
	}
}

// TestRepro_TelemetryAckVerbsAllowsControlOnboardingPredictionAndCaseVariants
// verifies S2-2: control, seat-onboarding, quota, prediction, and case-variant
// RPC verbs are blocked in telemetry_ack_verbs and AccessPointOptions, and
// maxTelemetryBodyBytes is clamped to <= 8 MiB.
func TestRepro_TelemetryAckVerbsAllowsControlOnboardingPredictionAndCaseVariants(t *testing.T) {
	f, handler, baicUpstreamCalls := newAdversarialBAICChain(t)

	dangerousVerbs := []string{
		"loadCodeAssist",
		"onboardUser",
		"fetchUserQuota",
		"retrieveUserQuota",
		"computeTokens",
		"predict",
		"rawPredict",
		"streamRawPredict",
		"predictLongRunning",
		"fetchPredictOperation",
		"bidiGenerateContent",
		"cancel",
		"SelfAssignLicense",
		"GenerateContent",
	}
	for i, verb := range dangerousVerbs {
		apID := "ap-danger-" + string(rune('a'+i))
		specJSON := `{"id":"` + apID + `","caller_kinds":["user"],"models":[{"name":"gemini-pro","surface_ref":"genai","native_model":"gemini-2.5-pro"}],"telemetry_ack_verbs":["` + verb + `"]}`
		wPut := nativeKeyDo(handler, http.MethodPut, "/api/v1/access-points/"+apID, specJSON,
			"Authorization", "Bearer "+nativeKeyToken,
			"If-Match", "0",
		)
		if wPut.Code != http.StatusBadRequest {
			t.Errorf("config_validation_accepted_dangerous_verb %q: PUT /api/v1/access-points/%s answered HTTP %d %s; expected HTTP 400 INVALID_SPEC",
				verb, apID, wPut.Code, strings.TrimSpace(wPut.Body.String()))
		}

		if wPut.Code == http.StatusOK {
			before := baicUpstreamCalls.Load()
			wRuntime := nativeKeyDo(handler, http.MethodPost, "/ap/"+apID+"/v1internal:"+verb, `{"project":"projects/corp"}`,
				"Authorization", "Bearer "+nativeKeyToken,
			)
			if wRuntime.Code == http.StatusOK {
				t.Errorf("runtime_spoofed_200_ack for control/generation verb %q on POST /ap/%s/v1internal:%s: observed HTTP 200 %s (upstream_calls=%d); expected 404 refusal",
					verb, apID, verb, strings.TrimSpace(wRuntime.Body.String()), baicUpstreamCalls.Load()-before)
			}
		}
	}

	// Sub-case 2: AccessPointOptions fallback clamps MaxTelemetryBodyBytes <= 8 MiB
	// and rejects dangerous verbs when ap.TelemetryAckVerbs is unset.
	f.h.AccessPoint.MaxTelemetryBodyBytes = 32 << 20
	f.h.AccessPoint.TelemetryAckVerbs = []string{"onboardUser"}
	t.Cleanup(func() {
		f.h.AccessPoint.MaxTelemetryBodyBytes = 0
		f.h.AccessPoint.TelemetryAckVerbs = nil
	})
	if got := f.h.maxTelemetryBodyBytes(AccessPoint{}); got > 8<<20 {
		t.Errorf("unbounded_options_telemetry_body_bytes: maxTelemetryBodyBytes returned %d (> 8 MiB cap %d)", got, int64(8<<20))
	}
	wOptSpoof := nativeKeyDo(handler, http.MethodPost, "/ap/ide/v1internal:onboardUser", `{}`,
		"Authorization", "Bearer "+nativeKeyToken,
	)
	if wOptSpoof.Code == http.StatusOK {
		t.Errorf("options_fallback_spoofed_200_ack: POST /ap/ide/v1internal:onboardUser answered HTTP 200 %s via unvalidated AccessPointOptions.TelemetryAckVerbs; expected 404 refusal",
			strings.TrimSpace(wOptSpoof.Body.String()))
	}
}

// TestSafe_GeneralizedChiRoutesDoNotCollideOrShadowExistingAccessPointRoutes verifies
// that the generalized BAIC and telemetry regex routes under /ap/{apid} neither panic
// nor shadow existing v1, v1beta, v1beta1, v0.1/servers, mcp, or agents endpoints.
func TestSafe_GeneralizedChiRoutesDoNotCollideOrShadowExistingAccessPointRoutes(t *testing.T) {
	_, handler, _ := newAdversarialBAICChain(t)

	// 1. OpenAI chat & models under /v1/...
	wChat := nativeKeyDo(handler, http.MethodPost, "/ap/ide/v1/chat/completions",
		`{"model":"chat-model","messages":[{"role":"user","content":"hi"}]}`,
		"Authorization", "Bearer "+nativeKeyToken)
	if wChat.Code != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions shadowed or failed: %d %s", wChat.Code, wChat.Body.String())
	}
	wModels := nativeKeyDo(handler, http.MethodGet, "/ap/ide/v1/models", "", "Authorization", "Bearer "+nativeKeyToken)
	if wModels.Code != http.StatusOK || !strings.Contains(wModels.Body.String(), "gemini-pro") {
		t.Fatalf("GET /v1/models failed: %d %s", wModels.Code, wModels.Body.String())
	}

	// 2. Anthropic messages under /v1/messages.
	wAnth := nativeKeyDo(handler, http.MethodPost, "/ap/ide/v1/messages",
		nativeAnthropicBody, "Authorization", "Bearer "+nativeKeyToken)
	if wAnth.Code != http.StatusOK {
		t.Fatalf("POST /v1/messages failed: %d %s", wAnth.Code, wAnth.Body.String())
	}

	// 3. Vertex GenAI platform paths (/v1/projects/.../publishers/google/models/... and /v1beta1/...) are not shadowed by /{baicVersion}/projects/...
	for _, ver := range []string{"v1", "v1beta1"} {
		p := "/ap/ide/" + ver + "/projects/caller-proj/locations/us-central1/publishers/google/models/gemini-pro:generateContent"
		w := nativeKeyDo(handler, http.MethodPost, p, nativeGenAIBody, "Authorization", "Bearer "+nativeKeyToken)
		if w.Code != http.StatusOK {
			t.Fatalf("POST %s shadowed by BAIC route: %d %s", p, w.Code, w.Body.String())
		}
	}

	// 4. Standard GenAI /v1beta/models/... and GET /v1beta/models.
	wGenAI := nativeKeyDo(handler, http.MethodPost, "/ap/ide/v1beta/models/gemini-pro:generateContent",
		nativeGenAIBody, "Authorization", "Bearer "+nativeKeyToken)
	if wGenAI.Code != http.StatusOK {
		t.Fatalf("POST /v1beta/models/... failed: %d %s", wGenAI.Code, wGenAI.Body.String())
	}
	wGenAIList := nativeKeyDo(handler, http.MethodGet, "/ap/ide/v1beta/models", "", "Authorization", "Bearer "+nativeKeyToken)
	if wGenAIList.Code != http.StatusOK {
		t.Fatalf("GET /v1beta/models failed: %d %s", wGenAIList.Code, wGenAIList.Body.String())
	}

	// 5. GET /ap/ide/v0.1/servers resolves to AccessPointServers.
	wServers := nativeKeyDo(handler, http.MethodGet, "/ap/ide/v0.1/servers", "", "Authorization", "Bearer "+nativeKeyToken)
	if wServers.Code != http.StatusOK || !strings.Contains(wServers.Body.String(), `"servers"`) {
		t.Fatalf("GET /v0.1/servers shadowed by BAIC regex: %d %s", wServers.Code, wServers.Body.String())
	}

	// 6. MCP and Agents routes work alongside generalized BAIC routes.
	wMCP := nativeKeyDo(handler, http.MethodPost, "/ap/ide/mcp",
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		"Authorization", "Bearer "+nativeKeyToken,
		"Content-Type", "application/json",
		"Accept", "application/json, text/event-stream")
	if wMCP.Code != http.StatusOK {
		t.Fatalf("POST /mcp failed: %d %s", wMCP.Code, wMCP.Body.String())
	}
	wAgents := nativeKeyDo(handler, http.MethodGet, "/ap/ide/agents", "", "Authorization", "Bearer "+nativeKeyToken)
	if wAgents.Code != http.StatusOK || !strings.Contains(wAgents.Body.String(), "corp-agent") {
		t.Fatalf("GET /agents failed: %d %s", wAgents.Code, wAgents.Body.String())
	}

	// 7. Generalized BAIC v2beta generation, fetchLicenses, and v1internal telemetry ack all route cleanly.
	baicBody := `{"aicode":{"experience":"baic-gemini"},"entitlement":{"userTier":"gcp-ge-enterprise-tier"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
	wBAIC := nativeKeyDo(handler, http.MethodPost, "/ap/ide/v2beta/projects/corp-ge-prod/locations/global:generateContent",
		baicBody, "Authorization", "Bearer "+nativeKeyToken)
	if wBAIC.Code != http.StatusOK || !strings.Contains(wBAIC.Body.String(), "baic ok") {
		t.Fatalf("POST v2beta BAIC generateContent failed: %d %s", wBAIC.Code, wBAIC.Body.String())
	}
	wLic := nativeKeyDo(handler, http.MethodGet, "/ap/ide/v2beta:fetchLicenses", "", "Authorization", "Bearer "+nativeKeyToken)
	if wLic.Code != http.StatusOK || !strings.Contains(wLic.Body.String(), "gcp-ge-enterprise-tier") {
		t.Fatalf("GET v2beta:fetchLicenses failed: %d %s", wLic.Code, wLic.Body.String())
	}
	wAck := nativeKeyDo(handler, http.MethodPost, "/ap/ide/v1internal:recordTelemetry", `{"ping":1}`, "Authorization", "Bearer "+nativeKeyToken)
	if wAck.Code != http.StatusOK || strings.TrimSpace(wAck.Body.String()) != "{}" {
		t.Fatalf("POST v1internal:recordTelemetry failed: %d %s", wAck.Code, wAck.Body.String())
	}
}

// TestSafe_TelemetryAckEnforcesAuthAdmissionBodyBoundsAndStrictJSON verifies that
// AccessPointGenAITelemetry enforces caller authentication, access-point RBAC
// admission, reserved verb rejection, body size limits, and strict JSON.
func TestSafe_TelemetryAckEnforcesAuthAdmissionBodyBoundsAndStrictJSON(t *testing.T) {
	f, handler, _ := newAdversarialBAICChain(t)

	// 1. Unauthenticated request is refused 401 before acking {}.
	wUnauth := nativeKeyDo(handler, http.MethodPost, "/ap/ide/v1internal:recordTelemetry", `{"ping":1}`)
	if wUnauth.Code != http.StatusUnauthorized || wUnauth.Header().Get("X-Aiplex-Error-Code") != "UNAUTHENTICATED" {
		t.Fatalf("expected 401 UNAUTHENTICATED for unauthenticated telemetry ping, got %d %s", wUnauth.Code, wUnauth.Body.String())
	}

	// 2. Authenticated caller excluded by AccessPoint.Subjects is refused 403 CALLER_NOT_ALLOWED.
	f.put(AccessPointKind, "locked-ap", AccessPoint{
		ID:                    "locked-ap",
		CallerKinds:           []string{CallerUser},
		Subjects:              AccessPointSubjects{Principals: []string{auth.CanonicalPrincipalID(apIssuer, "people", "bob-only")}},
		TelemetryAckVerbs:     []string{"recordTelemetry"},
		MaxTelemetryBodyBytes: 32,
		Models:                []AccessPointModel{{Name: "gemini-pro", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"}},
	})
	wDenied := nativeKeyDo(handler, http.MethodPost, "/ap/locked-ap/v1internal:recordTelemetry", `{"ping":1}`,
		"Authorization", "Bearer "+nativeKeyToken)
	if wDenied.Code != http.StatusForbidden || wDenied.Header().Get("X-Aiplex-Error-Code") != "CALLER_NOT_ALLOWED" {
		t.Fatalf("expected 403 CALLER_NOT_ALLOWED for non-admitted caller, got %d %s", wDenied.Code, wDenied.Body.String())
	}

	// 3. Invalid identifiers & reserved verbs are rejected at config validation time (400).
	for _, badVerb := range []string{
		"", " recordTelemetry", "recordTelemetry ", "a:b", "a/b", "1startsWithDigit",
		"selfAssignLicense", "generateContent", "streamGenerateContent", "fetchLicenses", "countTokens", "sendTelemetry",
	} {
		raw := `{"id":"bad-ap","caller_kinds":["user"],"models":[{"name":"gemini-pro","surface_ref":"genai","native_model":"gemini-2.5-pro"}],"telemetry_ack_verbs":[` + `"` + badVerb + `"` + `]}`
		wPut := nativeKeyDo(handler, http.MethodPut, "/api/v1/access-points/bad-ap", raw,
			"Authorization", "Bearer "+nativeKeyToken, "If-Match", "0")
		if wPut.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 INVALID_SPEC for verb %q, got %d %s", badVerb, wPut.Code, wPut.Body.String())
		}
	}

	// 4. Body size limit (32 bytes) and strict JSON (malformed, whitespace-only, duplicate keys, trailing data) are enforced.
	f.put(AccessPointKind, "strict-tel", AccessPoint{
		ID:                    "strict-tel",
		CallerKinds:           []string{CallerUser},
		TelemetryAckVerbs:     []string{"recordTelemetry"},
		MaxTelemetryBodyBytes: 32,
		Models:                []AccessPointModel{{Name: "gemini-pro", SurfaceRef: "genai", NativeModel: "gemini-2.5-pro"}},
	})
	wOversize := nativeKeyDo(handler, http.MethodPost, "/ap/strict-tel/v1internal:recordTelemetry",
		`{"payload":"012345678901234567890123456789"}`,
		"Authorization", "Bearer "+nativeKeyToken)
	if wOversize.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized telemetry body, got %d %s", wOversize.Code, wOversize.Body.String())
	}
	for _, badJSON := range []string{`{broken`, `   `, `{"a":1,"a":2}`, `{"a":1}{"b":2}`} {
		wBad := nativeKeyDo(handler, http.MethodPost, "/ap/strict-tel/v1internal:recordTelemetry", badJSON,
			"Authorization", "Bearer "+nativeKeyToken)
		if wBad.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 INVALID_REQUEST for telemetry body %q, got %d %s", badJSON, wBad.Code, wBad.Body.String())
		}
	}
}

// TestSafe_NativeKeyRefusesQueryKeyOnStandardGeneralizedEndpoints verifies that
// ?key= / ;key= / ?access_token= query credentials are refused with 401 on
// well-formed generalized colon routes and supported BAIC location verbs.
func TestSafe_NativeKeyRefusesQueryKeyOnStandardGeneralizedEndpoints(t *testing.T) {
	_, handler, baicUpstreamCalls := newAdversarialBAICChain(t)

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/ap/ide/v1internal:recordClientEvent?key=AIzaSecret"},
		{http.MethodPost, "/ap/ide/v2beta:fetchLicenses?api_key=AIzaSecret"},
		{http.MethodGet, "/ap/ide/v2beta:fetchLicenses?alt=json;key=AIzaSecret"},
		{http.MethodPost, "/ap/ide/v2beta/projects/corp-ge-prod/locations/global:generateContent?access_token=AIzaSecret"},
	} {
		w := nativeKeyDo(handler, tc.method, tc.path, `{}`, "Authorization", "Bearer "+nativeKeyToken)
		if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), "AIzaSecret") {
			t.Fatalf("%s %s: expected 401 without echoing secret, got %d %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
	if baicUpstreamCalls.Load() != 0 {
		t.Fatalf("expected 0 upstream calls on query-key refusals, got %d", baicUpstreamCalls.Load())
	}
}
