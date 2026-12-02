package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

func TestBusinessAICodeGAV1RoutesAndConfigurableTelemetryAckVerbs(t *testing.T) {
	var upstreamPaths []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamPaths = append(upstreamPaths, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":fetchLicenses"):
			_, _ = io.WriteString(w, `{"licenses":[{"tier":"gcp-ge-enterprise-tier"}]}`)
		case strings.HasSuffix(r.URL.Path, ":sendTelemetry"):
			_, _ = io.WriteString(w, `{}`)
		default:
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"v1 ga ok"}]}}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"totalTokenCount":6}}}`)
		}
	}))
	defer up.Close()

	t.Setenv("TEST_BAIC_GA_TOK", "upstream-tok")
	f := newAPFixture(t)
	rt, err := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "TEST_BAIC_GA_TOK", AllowedOrigins: []string{up.URL}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Runtime = rt
	f.h.PublicURL = "https://aiplex.corp.example"

	ops, err := modelapi.SelectOperations(
		modelapi.BusinessAICodeGenerateOperation,
		modelapi.BusinessAICodeStreamGenerateOperation,
		modelapi.BusinessAICodeFetchLicensesOperation,
		modelapi.BusinessAICodeSendGlobalTelemetryOperation,
	)
	if err != nil {
		t.Fatal(err)
	}
	usOps, err := modelapi.SelectOperations(
		modelapi.BusinessAICodeGenerateOperation,
		modelapi.BusinessAICodeStreamGenerateOperation,
	)
	if err != nil {
		t.Fatal(err)
	}
	// Global surface for fetchLicenses / sendTelemetry, plus regional "us" surface for generateContent.
	f.put("model-surface", "baic-global", ModelConnection{
		Surface: modelapi.Surface{
			ID:             "baic-global",
			Protocol:       modelapi.ProtocolBusinessAICode,
			Origin:         up.URL,
			APIVersion:     "v1beta",
			Project:        "corp-ge-prod",
			Location:       "global",
			Models:         []string{"claude-sonnet-4-5"},
			Operations:     ops,
			BusinessAICode: &modelapi.BusinessAICodeConfig{AllowedUserTiers: []string{"gcp-ge-enterprise-tier"}},
		},
		IdentityRef: "host",
	})
	f.put("model-surface", "baic-us", ModelConnection{
		Surface: modelapi.Surface{
			ID:             "baic-us",
			Protocol:       modelapi.ProtocolBusinessAICode,
			Origin:         up.URL,
			APIVersion:     "v1beta",
			Project:        "corp-ge-prod",
			Location:       "us",
			Models:         []string{"gemini-2.5-pro"},
			Operations:     usOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{AllowedUserTiers: []string{"gcp-ge-enterprise-tier"}},
		},
		IdentityRef: "host",
	})
	f.put(AccessPointKind, "agy-ga", AccessPoint{
		ID:                    "agy-ga",
		CallerKinds:           []string{CallerUser},
		TelemetryAckVerbs:     []string{"customAckMetric"},
		MaxTelemetryBodyBytes: 64,
		Models: []AccessPointModel{
			{Name: "gemini-2.5-pro", SurfaceRef: "baic-us", NativeModel: "gemini-2.5-pro"},
			{Name: "claude-sonnet-4-5", SurfaceRef: "baic-global", NativeModel: "claude-sonnet-4-5"},
		},
	})
	f.as(apUser("alice"),
		"llm:surface:baic-global:*",
		"llm:surface:baic-us:*",
		"llm:model:gemini-2.5-pro",
		"llm:model:claude-sonnet-4-5",
		"llm:operation:"+modelapi.BusinessAICodeFetchLicensesOperation,
		"llm:operation:"+modelapi.BusinessAICodeSendGlobalTelemetryOperation,
	)

	// 1. GA v1 generateContent on /ap/agy-ga/v1/projects/corp-ge-prod/locations/us:generateContent
	genBody := `{"aicode":{"experience":"gemini-2.5-pro"},"entitlement":{"userTier":"gcp-ge-enterprise-tier"},"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`
	wGen := f.do("POST", "/ap/agy-ga/v1/projects/corp-ge-prod/locations/us:generateContent", genBody)
	if wGen.Code != http.StatusOK || !strings.Contains(wGen.Body.String(), "v1 ga ok") {
		t.Fatalf("expected 200 on GA v1 BAIC generateContent, got %d %s", wGen.Code, wGen.Body.String())
	}

	// 2. GA v1 global control route GET /ap/agy-ga/v1:fetchLicenses (whereas v1main:fetchLicenses is still 404).
	wLic := f.do("GET", "/ap/agy-ga/v1:fetchLicenses", "")
	if wLic.Code != http.StatusOK || !strings.Contains(wLic.Body.String(), "gcp-ge-enterprise-tier") {
		t.Fatalf("expected 200 on GET /ap/agy-ga/v1:fetchLicenses, got %d %s", wLic.Code, wLic.Body.String())
	}
	wMainLic := f.do("GET", "/ap/agy-ga/v1main:fetchLicenses", "")
	if wMainLic.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on v1main:fetchLicenses, got %d", wMainLic.Code)
	}

	// 3. GA v1 global sendTelemetry forwards to surface; v1main:sendTelemetry is 404.
	wSend := f.do("POST", "/ap/agy-ga/v1:sendTelemetry", `{"events":[]}`)
	if wSend.Code != http.StatusOK {
		t.Fatalf("expected 200 on POST /ap/agy-ga/v1:sendTelemetry, got %d %s", wSend.Code, wSend.Body.String())
	}
	wMainSend := f.do("POST", "/ap/agy-ga/v1main:sendTelemetry", `{"events":[]}`)
	if wMainSend.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on POST /ap/agy-ga/v1main:sendTelemetry, got %d", wMainSend.Code)
	}

	// 4. Custom TelemetryAckVerbs and MaxTelemetryBodyBytes on AccessPoint.
	wCustomAck := f.do("POST", "/ap/agy-ga/v1:customAckMetric", `{"ok":true}`)
	if wCustomAck.Code != http.StatusOK {
		t.Fatalf("expected 200 on configured customAckMetric, got %d %s", wCustomAck.Code, wCustomAck.Body.String())
	}
	// Default verb recordTelemetry is replaced when TelemetryAckVerbs is explicitly set on the AccessPoint.
	wReplaced := f.do("POST", "/ap/agy-ga/v1:recordTelemetry", `{"ok":true}`)
	if wReplaced.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on unconfigured verb when TelemetryAckVerbs is explicit, got %d", wReplaced.Code)
	}
	// Exceeding MaxTelemetryBodyBytes (64 bytes) returns 413.
	largeTelemetry := `{"payload":"` + strings.Repeat("x", 80) + `"}`
	wTooLarge := f.do("POST", "/ap/agy-ga/v1:customAckMetric", largeTelemetry)
	if wTooLarge.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 when exceeding MaxTelemetryBodyBytes, got %d %s", wTooLarge.Code, wTooLarge.Body.String())
	}

	// 5. nativeKeyRoute recognizes GA v1 and custom version tokens for x-goog-api-key.
	for _, p := range []string{
		"/ap/agy-ga/v1/projects/corp-ge-prod/locations/us:generateContent",
		"/ap/agy-ga/v1:fetchLicenses",
		"/ap/agy-ga/v2alpha1/projects/corp-ge-prod/locations/global:generateContent",
		"/api/v1/llm/gateway/baic-us/v1/projects/corp-ge-prod/locations/us:generateContent",
		"/api/v1/llm/gateway/baic-global/v1:fetchLicenses",
	} {
		req := httptest.NewRequest("POST", p, nil)
		isModel, kind, _ := nativeKeyRoute(req)
		if !isModel || kind != nativeKeyGenAI {
			t.Fatalf("expected nativeKeyRoute(%q) -> model=true, nativeKeyGenAI; got model=%v kind=%v", p, isModel, kind)
		}
	}

	// 6. Overview connect derives dynamic api_version, project, location, and user_tier from the surface!
	ovFix := newOverviewFixture(t)
	ovFix.h.PublicURL = "https://aiplex.corp.example"
	ovFix.put("model-surface", "baic-us", ModelConnection{
		Surface: modelapi.Surface{
			ID:             "baic-us",
			Protocol:       modelapi.ProtocolBusinessAICode,
			Origin:         up.URL,
			APIVersion:     "v1beta",
			Project:        "corp-ge-prod",
			Location:       "us",
			Models:         []string{"gemini-2.5-pro"},
			Operations:     usOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{AllowedUserTiers: []string{"gcp-ge-enterprise-tier"}},
		},
		IdentityRef: "host",
	})
	ovFix.put(AccessPointKind, "agy-ga", AccessPoint{
		ID:          "agy-ga",
		CallerKinds: []string{CallerUser},
		Models:      []AccessPointModel{{Name: "gemini-2.5-pro", SurfaceRef: "baic-us", NativeModel: "gemini-2.5-pro"}},
	})
	wOv := ovFix.get("/api/v1/overview/access-points/agy-ga/connect?client=generic")
	if wOv.Code != http.StatusOK {
		t.Fatalf("overview connect generic = %d %s", wOv.Code, wOv.Body.String())
	}
	var connectResp OverviewConnect
	if err := json.Unmarshal(wOv.Body.Bytes(), &connectResp); err != nil {
		t.Fatal(err)
	}
	foundBAICSnippet := false
	for _, s := range connectResp.Snippets {
		if strings.Contains(s.Title, "Business AI Code") {
			foundBAICSnippet = true
			for _, want := range []string{
				"https://aiplex.corp.example/ap/agy-ga/v1beta/projects/corp-ge-prod/locations/us:generateContent",
				`"userTier":"gcp-ge-enterprise-tier"`,
			} {
				if !strings.Contains(s.Content, want) {
					t.Fatalf("BAIC snippet missing %q:\n%s", want, s.Content)
				}
			}
		}
	}
	if !foundBAICSnippet {
		t.Fatalf("expected Business AI Code curl snippet in %+v", connectResp.Snippets)
	}
	// Also verify dynamic APIVersion ("v1") on overviewEndpointsWithSurfaces.
	epV1 := overviewEndpointsWithSurfaces(
		"https://aiplex.corp.example",
		"https://aiplex.corp.example/ap/agy-ga",
		map[string]string{WireBusinessAICode: "gemini-2.5-pro"},
		map[string]modelapi.Surface{WireBusinessAICode: {APIVersion: "v1"}},
		[]OverviewConnectModel{{Name: "gemini-2.5-pro", Protocols: []string{WireBusinessAICode}}},
	)
	if len(epV1) == 0 || !strings.Contains(epV1[0].URL, "/ap/agy-ga/v1/projects/{project}/locations/{location}:generateContent") {
		t.Fatalf("expected dynamic v1 endpoint URL, got %+v", epV1)
	}

	// 7. Overview connect for branchyard prefers genai when model serves both genai and businessaicode,
	// and uses google-businessaicode when a model only serves google-businessaicode.
	bySnippets, _, byStatus, byMsg := overviewBranchyardSnippets(OverviewConnect{
		AccessPointID: "agy-ga",
		Models: []OverviewConnectModel{
			{Name: "gemini-2.5-pro", Protocols: []string{WireGenAI, WireBusinessAICode}},
			{Name: "baic-only-model", Protocols: []string{WireBusinessAICode}},
		},
	}, "https://aiplex.corp.example/ap/agy-ga")
	if byStatus != 0 || len(bySnippets) != 1 {
		t.Fatalf("overviewBranchyardSnippets failed: %d %s", byStatus, byMsg)
	}
	tomlText := bySnippets[0].Content
	for _, want := range []string{
		`[models.backends."aiplex-agy-ga-genai"]`,
		`api = "genai"`,
		`[models.backends."aiplex-agy-ga-google-businessaicode"]`,
		`api = "google-businessaicode"`,
		"model = \"gemini-2.5-pro\"\nbackends = [\"aiplex-agy-ga-genai\"]",
		"model = \"baic-only-model\"\nbackends = [\"aiplex-agy-ga-google-businessaicode\"]",
	} {
		if !strings.Contains(tomlText, want) {
			t.Fatalf("branchyard snippet missing %q:\n%s", want, tomlText)
		}
	}
	if strings.Contains(tomlText, "model = \"gemini-2.5-pro\"\nbackends = [\"aiplex-agy-ga-google-businessaicode\"]") {
		t.Fatalf("expected gemini-2.5-pro to prefer genai without duplicate google-businessaicode route:\n%s", tomlText)
	}
}

func TestVertexAnthropicClientNativePathHonorsConfiguredAnthropicVersion(t *testing.T) {
	rawOps, err := modelapi.SelectOperations("models.rawPredict")
	if err != nil {
		t.Fatal(err)
	}
	surface := modelapi.Surface{
		ID:         "vertex-claude",
		Protocol:   "anthropic-messages",
		Origin:     "https://us-east5-aiplatform.googleapis.com",
		APIVersion: "v1",
		Project:    "corp-proj",
		Location:   "us-east5",
		Publisher:  "anthropic",
		Models:     []string{"claude-sonnet-4-5"},
		Operations: rawOps,
		Provider:   &modelapi.Provider{AnthropicVersion: "vertex-2024-10-22"},
	}
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-sonnet-4-5","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`))
	nativePath, body, err := clientNativePath(surface, req, "/v1/messages")
	if err != nil {
		t.Fatal(err)
	}
	if nativePath != "/v1/projects/corp-proj/locations/us-east5/publishers/anthropic/models/claude-sonnet-4-5:rawPredict" {
		t.Fatalf("unexpected nativePath %q", nativePath)
	}
	if !strings.Contains(string(body), `"anthropic_version":"vertex-2024-10-22"`) {
		t.Fatalf("expected custom anthropic_version in translated body, got %s", string(body))
	}

	// Overview Anthropic snippet also honors s.Provider.AnthropicVersion.
	snippets := overviewGenericSnippetsWithSurfaces(
		OverviewConnect{BaseURLs: map[string]string{"anthropic": "https://aiplex.example/ap/team"}},
		map[string]string{WireAnthropic: "claude-sonnet-4-5"},
		map[string]modelapi.Surface{WireAnthropic: {Provider: &modelapi.Provider{AnthropicVersion: "2024-06-01"}}},
	)
	foundAnth := false
	for _, s := range snippets {
		if strings.Contains(s.Title, "Anthropic messages") {
			foundAnth = true
			if !strings.Contains(s.Content, "anthropic-version: 2024-06-01") {
				t.Fatalf("expected custom anthropic-version header in snippet:\n%s", s.Content)
			}
		}
	}
	if !foundAnth {
		t.Fatal("expected Anthropic messages snippet")
	}
}

func TestQuotaHostSupportsMoreThan64BudgetDrawsAndHonorsMaxBudgetDraws(t *testing.T) {
	var eighty []budgets.Budget
	for i := 0; i < 80; i++ {
		b := reqBudget(fmt.Sprintf("b-%03d", i), "", fmt.Sprintf("Budget %d", i), "100", "engineering")
		b.OverrideGroup = fmt.Sprintf("group-%03d", i)
		eighty = append(eighty, b)
	}
	f := budgetHostNew(t, eighty...)
	if _, err := f.call(t, "alice", "engineering", "draw-80", ""); err != nil {
		t.Fatalf("expected 80 budget draws (> old 64 cap) to succeed under 1024 default cap, got %v", err)
	}
	if bal := f.balance(t, eighty[0]); bal.Consumed != 1 {
		t.Fatalf("expected first of 80 budgets to record 1 consumed draw, got %+v", bal)
	}
	if bal := f.balance(t, eighty[79]); bal.Consumed != 1 {
		t.Fatalf("expected 80th budget to record 1 consumed draw, got %+v", bal)
	}

	f.host.MaxBudgetDraws = 10
	_, err := f.call(t, "alice", "engineering", "draw-80-capped", "")
	failure := quotaHostTestStatus(t, err, 403)
	if failure.Code != "QUOTA_BUDGET_TOO_MANY" {
		t.Fatalf("expected QUOTA_BUDGET_TOO_MANY when exceeding MaxBudgetDraws=10, got %+v", failure)
	}
}
