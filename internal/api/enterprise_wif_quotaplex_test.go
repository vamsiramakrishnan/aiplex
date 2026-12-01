package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
)

func testSignedJWT(sub string) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payloadBytes, _ := json.Marshal(map[string]any{"sub": sub})
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	sig := base64.RawURLEncoding.EncodeToString([]byte("sig-" + sub))
	return hdr + "." + payload + "." + sig
}

type multiCallerVerifier struct {
	now   func() time.Time
	users map[string]struct {
		sub    string
		groups []any
	}
}

func (v multiCallerVerifier) Verify(_ context.Context, token string) (map[string]any, error) {
	u, ok := v.users[token]
	if !ok {
		return nil, fmt.Errorf("invalid token")
	}
	now := v.now()
	return map[string]any{
		"iss":    apIssuer,
		"sub":    u.sub,
		"groups": u.groups,
		"iat":    now.Add(-time.Minute).Unix(),
		"exp":    now.Add(12 * time.Hour).Unix(),
	}, nil
}

func TestEnterpriseWIFGeminiAntigravityMultiIntervalAndPrecedence(t *testing.T) {
	var clockMu sync.Mutex
	curNow := time.Now().UTC().Truncate(24 * time.Hour).Add(26 * time.Hour) // tomorrow 02:00 UTC
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	var (
		mu              sync.Mutex
		stsSubjects     []string
		enterpriseAuths []string
		enterpriseProj  []string
		geminiAuths     []string
		geminiProj      []string
	)

	// Hermetic loopback upstream serving Google STS, IAM Credentials, Gemini Enterprise, and Vertex Gemini.
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/sts/token":
			body, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(body))
			subj := vals.Get("subject_token")
			mu.Lock()
			stsSubjects = append(stsSubjects, subj)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"access_token":"goog-sts-for-%s","token_type":"Bearer","expires_in":3600}`, subj)

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":generateAccessToken"):
			if r.Header.Get("Authorization") != "Bearer base-operator-gcp-token" {
				http.Error(w, "bad base token", http.StatusUnauthorized)
				return
			}
			exp := nowFn().Add(time.Hour).Format(time.RFC3339)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"accessToken":"goog-impersonated-sa-token","expireTime":%q}`, exp)

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":streamAssist"):
			mu.Lock()
			enterpriseAuths = append(enterpriseAuths, r.Header.Get("Authorization"))
			enterpriseProj = append(enterpriseProj, r.Header.Get("X-Goog-User-Project"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[{"answer":{"state":"SUCCEEDED","replies":[{"groundedContent":{"content":{"text":"Enterprise grounded answer"}}}]}}]`)

		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":generateContent"):
			mu.Lock()
			geminiAuths = append(geminiAuths, r.Header.Get("Authorization"))
			geminiProj = append(geminiProj, r.Header.Get("X-Goog-User-Project"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			// 20 uncached + 10 cached = 30 prompt, 5 output + 5 thought = 10 <= maxOutputTokens:
			// cost = 20*500 + 10*50 + 5*1000 + 5*500 = 10000 + 500 + 5000 + 2500 = 18000 micro-USD ($0.018).
			_, _ = io.WriteString(w, `{"modelVersion":"gemini-2.5-pro","candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":"done"}]}}],"usageMetadata":{"promptTokenCount":30,"cachedContentTokenCount":10,"candidatesTokenCount":5,"thoughtsTokenCount":5,"totalTokenCount":40}}`)

		default:
			http.Error(w, "unexpected path: "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer up.Close()

	t.Setenv("TEST_GCP_BASE_TOKEN", "base-operator-gcp-token")

	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()

	allScopes := []string{
		"llm:model:gemini-2.5-pro",
		"llm:surface:gemini-surf:*",
		"a2a:agent:gemini-ent:stream-assist",
		"a2a:agent:gemini-ent:assist",
	}
	if err := iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID:     "alpha-members",
		Group:  "team-alpha",
		Role:   models.RoleViewer,
		Scopes: allScopes,
	}); err != nil {
		t.Fatal(err)
	}
	if err := iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID:     "admins",
		Group:  "admins",
		Role:   models.RoleAdmin,
		Scopes: append([]string{"aiplex:quota:*"}, allScopes...),
	}); err != nil {
		t.Fatal(err)
	}

	jwtAdmin := testSignedJWT("admin")
	jwtAlice := testSignedJWT("alice")
	jwtBob := testSignedJWT("bob")
	jwtCharlie := testSignedJWT("charlie")
	verifier := multiCallerVerifier{
		now: nowFn,
		users: map[string]struct {
			sub    string
			groups []any
		}{
			jwtAdmin:   {sub: "admin", groups: []any{"admins"}},
			jwtAlice:   {sub: "alice", groups: []any{"team-alpha"}},
			jwtBob:     {sub: "bob", groups: []any{"team-alpha"}},
			jwtCharlie: {sub: "charlie", groups: []any{"team-alpha"}},
		},
	}
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier:        verifier,
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})

	runtime, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
		Identities: []connections.Identity{
			{
				ID:                 "wif-sts",
				TenantID:           "tenant",
				Type:               "gcp-wif-sts",
				Audience:           "//iam.googleapis.com/locations/global/workforcePools/people/providers/oidc",
				TokenURL:           up.URL + "/sts/token",
				SubjectTokenSource: "inbound_jwt",
				AllowedOrigins:     []string{up.URL},
			},
			{
				ID:                  "agy-sa",
				TenantID:            "tenant",
				Type:                "gcp-sa-impersonation",
				TokenEnv:            "TEST_GCP_BASE_TOKEN",
				ServiceAccountEmail: "agy-sa@corp.iam.gserviceaccount.com",
				IAMCredentialsURL:   up.URL,
				AllowedOrigins:      []string{up.URL},
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "enterprise-policy",
		Revision:    1,
		EffectiveAt: curNow.Add(-24 * time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"agent_calls":           {ID: "agent_calls", Unit: "requests", Billable: true},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens", Billable: true},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens", Billable: true},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens", Billable: true},
			"thought_tokens":        {ID: "thought_tokens", Unit: "tokens", Billable: true},
			"usd":                   {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
		},
		PriceBooks: []quotaplex.PriceBook{
			{
				ID:       "gemini-prices",
				Revision: 1,
				Match:    quotaplex.Match{Plane: "llmplex", Provider: "google"},
				Prices: []quotaplex.UnitPrice{
					{MeterID: "uncached_input_tokens", MoneyMeterID: "usd", Numerator: 500, Denominator: 1},
					{MeterID: "cached_tokens", MoneyMeterID: "usd", Numerator: 50, Denominator: 1},
					{MeterID: "output_tokens", MoneyMeterID: "usd", Numerator: 1000, Denominator: 1},
					{MeterID: "thought_tokens", MoneyMeterID: "usd", Numerator: 500, Denominator: 1},
				},
			},
			{
				ID:       "gemini-enterprise-prices",
				Revision: 1,
				Match:    quotaplex.Match{Plane: "a2aplex", Provider: string(cloudagents.GeminiEnterprise)},
				Prices: []quotaplex.UnitPrice{
					// Each Gemini Enterprise assist call costs $0.02 (20,000 micro-USD).
					{MeterID: "agent_calls", MoneyMeterID: "usd", Numerator: 20_000, Denominator: 1},
				},
			},
		},
		Accounts:    []quotaplex.Account{{ID: "corp", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "tenant-conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 32}},
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{
			{
				ID:               "gemini-agentic",
				TenantID:         "tenant",
				Plane:            "llmplex",
				ResourceID:       "gemini-surf",
				OperationID:      "models.generateContent",
				Provider:         "google",
				BillingAccount:   "corp-billing",
				Region:           "global",
				Model:            "gemini-2.5-pro",
				ModelVersion:     "gemini-2.5-pro",
				Profile:          quotaProfileGeminiAgentic,
				FundingAccountID: "corp",
				Meters: map[string]string{
					"requests":              "requests",
					"uncached_input_tokens": "uncached_input_tokens",
					"cached_tokens":         "cached_tokens",
					"output_tokens":         "output_tokens",
					"thought_tokens":        "thought_tokens",
				},
			},
			{
				ID:               "gemini-ent-stream-assist",
				TenantID:         "tenant",
				Plane:            "a2aplex",
				ResourceID:       "gemini-ent",
				OperationID:      "stream-assist",
				Provider:         string(cloudagents.GeminiEnterprise),
				BillingAccount:   "corp-billing",
				Region:           "global",
				Profile:          "request-count",
				FundingAccountID: "corp",
				Meters: map[string]string{
					"requests": "agent_calls",
				},
			},
		},
	}, quotaplex.NewMemoryStore(), nowFn, nil, &quotaHostTestBounds{input: 30, expiry: curNow.Add(48 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	h := NewConnectedHandler(resStore, runtime, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	h.AttachBudgets()
	_ = attachLedger(t, h)

	// Save Vertex/GenAI surface + Gemini Enterprise agent connection + AccessPoint.
	geminiOps, err := modelapi.SelectOperations("models.generateContent")
	if err != nil {
		t.Fatal(err)
	}
	cohesionRecord(t, resStore, "model-surface", "gemini-surf", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "gemini-surf",
			Protocol:   "google-genai",
			Origin:     up.URL,
			APIVersion: "v1",
			Project:    "corp",
			Location:   "global",
			Publisher:  "google",
			Models:     []string{"gemini-2.5-pro"},
			Operations: geminiOps,
		},
		IdentityRef:    "agy-sa",
		BillingProject: "corp-billing",
	})
	cohesionRecord(t, resStore, "agent-connection", "gemini-ent", cloudagents.Connection{
		ID:             "gemini-ent",
		TenantID:       "tenant",
		Provider:       cloudagents.GeminiEnterprise,
		Endpoint:       up.URL,
		ResourceID:     "projects/corp/locations/global/collections/default_collection/engines/ent-search/assistants/default_assistant",
		IdentityRef:    "wif-sts",
		BillingProject: "corp-billing",
		APIVersion:     "v1alpha",
		GovernanceMode: "invocation",
	})
	cohesionRecord(t, resStore, AccessPointKind, "agy", AccessPoint{
		ID:          "agy",
		DisplayName: "Antigravity + Gemini Enterprise",
		CallerKinds: []string{CallerUser},
		Models:      []AccessPointModel{{Name: "gemini-2.5-pro", SurfaceRef: "gemini-surf", NativeModel: "gemini-2.5-pro"}},
		Agents:      []AccessPointAgent{{Name: "gemini-enterprise", ConnectionRef: "gemini-ent"}},
	})

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)
	router.Route("/api/v1", func(r chi.Router) {
		r.Use(RequireIdentity(false))
		h.MountBudgets(r)
	})

	do := func(method, path, token, body string, extraHeaders ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for i := 0; i+1 < len(extraHeaders); i += 2 {
			req.Header.Set(extraHeaders[i], extraHeaders[i+1])
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	groupSrc := auth.MembershipSource(apIssuer, "people")
	charliePrincipal := auth.CanonicalPrincipalID(apIssuer, "people", "charlie")
	alicePrincipal := auth.CanonicalPrincipalID(apIssuer, "people", "alice")

	// 1. Configure shared team budget + per_principal seat default + VIP override for Charlie.
	if w := do("PUT", "/api/v1/budgets/team-alpha", jwtAdmin, fmt.Sprintf(`{
		"id":"team-alpha",
		"display_name":"Team Alpha Shared",
		"include_agent_calls":true,
		"windows":[
			{"id":"5h","limit":{"unit":"cost","currency":"USD","amount":"10.00"},"window":{"kind":"rolling","hours":5}},
			{"id":"monthly","limit":{"unit":"cost","currency":"USD","amount":"100.00"},"window":{"kind":"calendar","unit":"month","day_of_month":15,"reset_hour":6,"time_zone":"UTC"}}
		],
		"members":{"groups":[{"source":%q,"id":"team-alpha"}]}
	}`, groupSrc)); w.Code != 200 {
		t.Fatalf("create team-alpha budget: %d %s", w.Code, w.Body.String())
	}
	if w := do("PUT", "/api/v1/budgets/seat-default", jwtAdmin, fmt.Sprintf(`{
		"id":"seat-default",
		"display_name":"Standard Seat",
		"partition":"per_principal",
		"override_group":"seat-tier",
		"precedence":10,
		"include_agent_calls":true,
		"windows":[
			{"id":"5h","limit":{"unit":"cost","currency":"USD","amount":"0.05"},"window":{"kind":"rolling","hours":5}},
			{"id":"daily","limit":{"unit":"cost","currency":"USD","amount":"1.00"},"window":{"kind":"calendar","unit":"day","reset_hour":0,"time_zone":"UTC"}}
		],
		"members":{"groups":[{"source":%q,"id":"team-alpha"}]}
	}`, groupSrc)); w.Code != 200 {
		t.Fatalf("create seat-default budget: %d %s", w.Code, w.Body.String())
	}
	if w := do("PUT", "/api/v1/budgets/seat-vip", jwtAdmin, fmt.Sprintf(`{
		"id":"seat-vip",
		"display_name":"VIP Seat",
		"partition":"per_principal",
		"override_group":"seat-tier",
		"precedence":100,
		"include_agent_calls":true,
		"windows":[
			{"id":"5h","limit":{"unit":"cost","currency":"USD","amount":"5.00"},"window":{"kind":"rolling","hours":5}}
		],
		"members":{"principals":[%q]}
	}`, charliePrincipal)); w.Code != 200 {
		t.Fatalf("create seat-vip budget: %d %s", w.Code, w.Body.String())
	}

	// 2. Antigravity v1beta:recordTelemetry with x-goog-api-key: 200 {} and 0 spend.
	wTel := do("POST", "/ap/agy/v1beta:recordTelemetry", "", `{"events":[{"name":"ide_ping"}]}`, "X-Goog-Api-Key", jwtAlice)
	if wTel.Code != 200 || strings.TrimSpace(wTel.Body.String()) != "{}" {
		t.Fatalf("v1beta:recordTelemetry: %d %s", wTel.Code, wTel.Body.String())
	}

	// 3. Antigravity multi-turn Gemini agentic call (tools + functionCall + functionResponse + thought).
	agenticGeminiBody := `{
		"tools":[{"functionDeclarations":[{"name":"read_file","description":"Read a file"}]}],
		"contents":[
			{"role":"user","parts":[{"text":"inspect main.go"}]},
			{"role":"model","parts":[{"thought":true,"text":"need file"},{"functionCall":{"name":"read_file","args":{"path":"main.go"}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"read_file","response":{"content":"package main"}}}]}
		],
		"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingBudget":5,"includeThoughts":true}}
	}`
	wGem := do("POST", "/ap/agy/v1beta/models/gemini-2.5-pro:generateContent", "", agenticGeminiBody, "X-Goog-Api-Key", jwtAlice)
	if wGem.Code != 200 {
		t.Fatalf("Antigravity Gemini agentic call failed: %d %s", wGem.Code, wGem.Body.String())
	}
	// Server-side grounding tool must fail closed under gemini-agentic-text.
	wServerTool := do("POST", "/ap/agy/v1beta/models/gemini-2.5-pro:generateContent", jwtAlice, `{
		"tools":[{"googleSearch":{}}],
		"contents":[{"role":"user","parts":[{"text":"hi"}]}],
		"generationConfig":{"maxOutputTokens":10}
	}`)
	if wServerTool.Code != 400 && wServerTool.Code != 403 {
		t.Fatalf("expected 400/403 on unpriced googleSearch server tool, got %d %s", wServerTool.Code, wServerTool.Body.String())
	}

	// 4. Gemini Enterprise WIF/STS per-user isolation + shared USD budget draw ($0.02).
	// Alice already spent $0.018 on Gemini (20*500 + 10*50 + 5*1000 + 5*500 = 18000 micro-USD = $0.018).
	// One Gemini Enterprise call ($0.020) brings Alice to $0.038 <= $0.050!
	wEntAlice1 := do("POST", "/ap/agy/agents/gemini-enterprise/invoke", jwtAlice, `{"operation":"stream-assist","payload":{"query":{"text":"find OKRs"}}}`)
	if wEntAlice1.Code != 200 {
		t.Fatalf("Alice Gemini Enterprise invoke #1 failed: %d %s", wEntAlice1.Code, wEntAlice1.Body.String())
	}
	// A second Gemini Enterprise call ($0.020) would require $0.058 > $0.050 in Alice's 5h rolling window -> 429!
	wEntAlice2 := do("POST", "/ap/agy/agents/gemini-enterprise/invoke", jwtAlice, `{"operation":"stream-assist","payload":{"query":{"text":"another query"}}}`)
	if wEntAlice2.Code != 429 || wEntAlice2.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 w/ Retry-After for Alice's exhausted 5h rolling window, got %d Retry-After=%q body=%s", wEntAlice2.Code, wEntAlice2.Header().Get("Retry-After"), wEntAlice2.Body.String())
	}

	// 5. Bob (same team-alpha!) succeeds and uses his own WIF STS token!
	for i := 0; i < 2; i++ {
		wEntBob := do("POST", "/ap/agy/agents/gemini-enterprise/invoke", jwtBob, `{"operation":"stream-assist","payload":{"query":{"text":"bob query"}}}`)
		if wEntBob.Code != 200 {
			t.Fatalf("Bob Gemini Enterprise invoke #%d failed: %d %s", i+1, wEntBob.Code, wEntBob.Body.String())
		}
	}
	mu.Lock()
	if len(enterpriseAuths) < 3 || enterpriseAuths[0] != "Bearer goog-sts-for-"+jwtAlice || enterpriseAuths[1] != "Bearer goog-sts-for-"+jwtBob {
		t.Fatalf("WIF STS outbound tokens were not isolated per caller: %v", enterpriseAuths)
	}
	if enterpriseProj[0] != "corp-billing" || geminiProj[0] != "corp-billing" || geminiAuths[0] != "Bearer goog-impersonated-sa-token" {
		t.Fatalf("unexpected billing project or SA impersonation header: entProj=%v gemProj=%v gemAuth=%v", enterpriseProj, geminiProj, geminiAuths)
	}
	mu.Unlock()

	// 6. VIP Charlie overrides seat-default ($0.05, precedence 10) with seat-vip ($5.00, precedence 100): 4 calls ($0.08 > $0.05) all succeed!
	for i := 0; i < 4; i++ {
		wCharlie := do("POST", "/ap/agy/agents/gemini-enterprise/invoke", jwtCharlie, `{"operation":"stream-assist","payload":{"query":{"text":"vip query"}}}`)
		if wCharlie.Code != 200 {
			t.Fatalf("VIP Charlie invoke #%d failed: %d %s", i+1, wCharlie.Code, wCharlie.Body.String())
		}
	}

	// 7. Budget status privacy: Alice sees her own multi-window status, cannot pass ?scope_key=bob (403), admin can pass ?scope_key=alice.
	wAliceStatus := do("GET", "/api/v1/budgets/seat-default/status", jwtAlice, "")
	if wAliceStatus.Code != 200 || !strings.Contains(wAliceStatus.Body.String(), `"windows"`) || !strings.Contains(wAliceStatus.Body.String(), `"0.038000"`) {
		t.Fatalf("unexpected Alice budget status: %d %s", wAliceStatus.Code, wAliceStatus.Body.String())
	}
	if wForbidden := do("GET", "/api/v1/budgets/seat-default/status?scope_key="+url.QueryEscape("principal:"+charliePrincipal), jwtAlice, ""); wForbidden.Code != 403 {
		t.Fatalf("non-operator ?scope_key= should be 403, got %d %s", wForbidden.Code, wForbidden.Body.String())
	}
	if wAdminScope := do("GET", "/api/v1/budgets/seat-default/status?scope_key="+url.QueryEscape("principal:"+alicePrincipal), jwtAdmin, ""); wAdminScope.Code != 200 || !strings.Contains(wAdminScope.Body.String(), `"0.038000"`) {
		t.Fatalf("admin ?scope_key=alice failed: %d %s", wAdminScope.Code, wAdminScope.Body.String())
	}

	// 8. Advance clock by 5h + 10m: Alice's 5h rolling buckets expire (while her daily $1.00 window still has $0.957 left), so Alice is re-admitted!
	advanceClock(5*time.Hour + 10*time.Minute)
	wEntAliceAfter := do("POST", "/ap/agy/agents/gemini-enterprise/invoke", jwtAlice, `{"operation":"stream-assist","payload":{"query":{"text":"after rolling refresh"}}}`)
	if wEntAliceAfter.Code != 200 {
		t.Fatalf("Alice should be re-admitted after 5h rolling refresh, got %d %s", wEntAliceAfter.Code, wEntAliceAfter.Body.String())
	}

	// 9. Equal-precedence tie in OverrideGroup fails closed with 409 QUOTA_BUDGET_AMBIGUOUS.
	if w := do("PUT", "/api/v1/budgets/seat-vip-tie", jwtAdmin, fmt.Sprintf(`{
		"id":"seat-vip-tie",
		"display_name":"Conflicting VIP Tie",
		"partition":"per_principal",
		"override_group":"seat-tier",
		"precedence":100,
		"include_agent_calls":true,
		"windows":[{"id":"5h","limit":{"unit":"cost","currency":"USD","amount":"3.00"},"window":{"kind":"rolling","hours":5}}],
		"members":{"principals":[%q]}
	}`, charliePrincipal)); w.Code != 200 {
		t.Fatalf("create tie budget: %d %s", w.Code, w.Body.String())
	}
	wTie := do("POST", "/ap/agy/agents/gemini-enterprise/invoke", jwtCharlie, `{"operation":"stream-assist","payload":{"query":{"text":"tie"}}}`)
	if wTie.Code != 409 || !strings.Contains(wTie.Body.String(), "QUOTA_BUDGET_AMBIGUOUS") {
		t.Fatalf("expected 409 QUOTA_BUDGET_AMBIGUOUS on equal-precedence tie, got %d %s", wTie.Code, wTie.Body.String())
	}
}

func TestEnterpriseClaudeAndCodexAcross1PAnd3PClouds(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	nowFn := func() time.Time { return now }

	const bedrockProfileARN = "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-sonnet-4-6-v1:0"

	var (
		mu          sync.Mutex
		seenPaths   []string
		seenRawURIs []string
		seenAuths   []string
		seenExtras  []string
	)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/azure-sts/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"azure-entra-federated-token","token_type":"Bearer","expires_in":3600}`)
			return
		case r.Method == http.MethodPost && r.URL.Path == "/aws-sts":
			exp := now.Add(time.Hour).Format(time.RFC3339)
			w.Header().Set("Content-Type", "text/xml")
			_, _ = fmt.Fprintf(w, `<AssumeRoleWithWebIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>ASIAEXAMPLEKEY123</AccessKeyId><SecretAccessKey>wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY</SecretAccessKey><SessionToken>aws-sts-session-tok</SessionToken><Expiration>%s</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`, exp)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/v1/responses":
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			for {
				_, msg, err := conn.ReadMessage()
				if err != nil {
					return
				}
				var ev map[string]any
				if json.Unmarshal(msg, &ev) != nil || ev["type"] != "response.create" {
					continue
				}
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_ws_1","model":"gpt-5.4","status":"in_progress"}}`))
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_ws_1","model":"gpt-5.4","status":"completed","usage":{"input_tokens":12,"input_tokens_details":{"cached_tokens":2},"output_tokens":4,"output_tokens_details":{"reasoning_tokens":1},"total_tokens":16}}}`))
			}
		}

		reqBody, _ := io.ReadAll(r.Body)
		mu.Lock()
		seenPaths = append(seenPaths, r.URL.Path)
		seenRawURIs = append(seenRawURIs, r.RequestURI)
		seenAuths = append(seenAuths, r.Header.Get("Authorization"))
		seenExtras = append(seenExtras, fmt.Sprintf("beta=%s|ver=%s|proj=%s|amz=%s", r.Header.Get("Anthropic-Beta"), r.Header.Get("Anthropic-Version"), r.Header.Get("OpenAI-Project"), r.Header.Get("X-Amz-Security-Token")))
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/v1/messages"):
			var parsed struct {
				Model string `json:"model"`
			}
			_ = json.Unmarshal(reqBody, &parsed)
			if parsed.Model == "" {
				parsed.Model = "claude-sonnet-4-6"
			}
			_, _ = fmt.Fprintf(w, `{"id":"msg_1","type":"message","role":"assistant","model":%q,"stop_reason":"end_turn","usage":{"input_tokens":15,"cache_read_input_tokens":5,"cache_creation_input_tokens":0,"output_tokens":8}}`, parsed.Model)
		case strings.HasSuffix(r.URL.Path, "/converse"):
			_, _ = io.WriteString(w, `{"output":{"message":{"role":"assistant","content":[{"text":"ok"}]}},"stopReason":"end_turn","usage":{"inputTokens":15,"cacheReadInputTokens":5,"cacheWriteInputTokens":0,"outputTokens":8,"totalTokens":28}}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			_, _ = io.WriteString(w, `{"id":"resp_1","model":"gpt-5.4","status":"completed","usage":{"input_tokens":15,"input_tokens_details":{"cached_tokens":5},"output_tokens":8,"output_tokens_details":{"reasoning_tokens":2},"total_tokens":23}}`)
		default:
			http.Error(w, "unexpected upstream path: "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer up.Close()

	t.Setenv("TEST_ANTHROPIC_KEY", "sk-ant-1p-managed")
	t.Setenv("TEST_OPENAI_KEY", "sk-openai-1p-managed")
	t.Setenv("TEST_MANTLE_TOKEN", "mantle-bearer-tok")

	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()

	scopes := []string{
		"llm:model:claude-sonnet-4-6",
		"llm:model:" + bedrockProfileARN,
		"llm:model:anthropic.claude-sonnet-4-6",
		"llm:model:gpt-5.4",
		"llm:surface:claude-1p:*",
		"llm:surface:claude-bedrock:*",
		"llm:surface:claude-mantle:*",
		"llm:surface:claude-foundry:*",
		"llm:surface:codex-openai:*",
		"llm:surface:codex-azure:*",
	}
	if err := iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "devs", Group: "devs", Role: models.RoleViewer, Scopes: scopes,
	}); err != nil {
		t.Fatal(err)
	}

	jwtDev := testSignedJWT("dev1")
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: nowFn,
			users: map[string]struct {
				sub    string
				groups []any
			}{jwtDev: {sub: "dev1", groups: []any{"devs"}}},
		},
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})

	runtime, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
		Identities: []connections.Identity{
			{ID: "mantle-id", TenantID: "tenant", Type: "bearer-env", TokenEnv: "TEST_MANTLE_TOKEN", AllowedOrigins: []string{up.URL}},
			{
				ID:                 "azure-wif-id",
				TenantID:           "tenant",
				Type:               "azure-wif",
				AzureTenantID:      "00000000-0000-0000-0000-000000000001",
				AzureClientID:      "00000000-0000-0000-0000-000000000002",
				TokenURL:           up.URL + "/azure-sts/token",
				SubjectTokenSource: "inbound_jwt",
				AllowedOrigins:     []string{up.URL},
			},
			{
				ID:                 "aws-wif-id",
				TenantID:           "tenant",
				Type:               "aws-sts-web-identity",
				AWSRoleARN:         "arn:aws:iam::123456789012:role/BedrockCaller",
				AWSRegion:          "us-east-1",
				TokenURL:           up.URL + "/aws-sts",
				SubjectTokenSource: "inbound_jwt",
				AllowedOrigins:     []string{up.URL},
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "claude-codex-policy",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens", Billable: true},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens", Billable: true},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens", Billable: true},
			"usd":                   {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
		},
		PriceBooks: []quotaplex.PriceBook{
			{
				ID: "all-llm", Revision: 1, Match: quotaplex.Match{Plane: "llmplex"},
				Prices: []quotaplex.UnitPrice{
					{MeterID: "uncached_input_tokens", MoneyMeterID: "usd", Numerator: 100, Denominator: 1},
					{MeterID: "cached_tokens", MoneyMeterID: "usd", Numerator: 10, Denominator: 1},
					{MeterID: "output_tokens", MoneyMeterID: "usd", Numerator: 200, Denominator: 1},
				},
			},
		},
		Accounts:    []quotaplex.Account{{ID: "eng", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 32}},
	}
	meters := map[string]string{
		"requests":              "requests",
		"uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens":         "cached_tokens",
		"output_tokens":         "output_tokens",
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants: []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{
			{ID: "b-claude-1p", TenantID: "tenant", Plane: "llmplex", ResourceID: "claude-1p", OperationID: "anthropic.messages", Provider: "anthropic", Model: "claude-sonnet-4-6", ModelVersion: "claude-sonnet-4-6", Profile: quotaProfileAnthropicAgentic, FundingAccountID: "eng", Meters: meters},
			{ID: "b-claude-bedrock", TenantID: "tenant", Plane: "llmplex", ResourceID: "claude-bedrock", OperationID: "bedrock.converse", Provider: "bedrock", Region: "us-east-1", Model: bedrockProfileARN, ModelVersion: bedrockProfileARN, Profile: quotaProfileBedrockConverseAgentic, FundingAccountID: "eng", Meters: meters},
			{ID: "b-claude-mantle", TenantID: "tenant", Plane: "llmplex", ResourceID: "claude-mantle", OperationID: modelapi.BedrockMantleMessagesOperation, Provider: "bedrock", Region: "us-east-1", Model: "anthropic.claude-sonnet-4-6", ModelVersion: "anthropic.claude-sonnet-4-6", Profile: quotaProfileAnthropicAgentic, FundingAccountID: "eng", Meters: meters},
			{ID: "b-claude-foundry", TenantID: "tenant", Plane: "llmplex", ResourceID: "claude-foundry", OperationID: modelapi.AzureAnthropicMessagesOperation, Provider: "azure-openai", Model: "claude-sonnet-4-6", ModelVersion: "claude-sonnet-4-6", Profile: quotaProfileAnthropicAgentic, FundingAccountID: "eng", Meters: meters},
			{ID: "b-codex-http", TenantID: "tenant", Plane: "llmplex", ResourceID: "codex-openai", OperationID: "openai.v1.responses", Provider: "openai", Model: "gpt-5.4", ModelVersion: "gpt-5.4", Profile: quotaProfileOpenAIAgentic, FundingAccountID: "eng", Meters: meters},
			{ID: "b-codex-ws", TenantID: "tenant", Plane: "llmplex", ResourceID: "codex-openai", OperationID: "openai.v1.responses-websocket", Provider: "openai", Model: "gpt-5.4", ModelVersion: "gpt-5.4", Profile: quotaProfileOpenAIAgentic, FundingAccountID: "eng", Meters: meters},
			{ID: "b-codex-azure", TenantID: "tenant", Plane: "llmplex", ResourceID: "codex-azure", OperationID: "azure.v1.responses", Provider: "azure-openai", Model: "gpt-5.4", ModelVersion: "gpt-5.4", Profile: quotaProfileOpenAIAgentic, FundingAccountID: "eng", Meters: meters},
		},
	}, quotaplex.NewMemoryStore(), nowFn, nil, &quotaHostTestBounds{input: 50, expiry: now.Add(24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	h := NewConnectedHandler(resStore, runtime, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	installProviderCredentials(t, h)

	mustOps := func(provider string, ids ...string) []modelapi.Operation {
		ops, err := modelapi.SelectProviderOperations(provider, ids...)
		if err != nil {
			t.Fatal(err)
		}
		return ops
	}

	// 1. 1P Anthropic (API key ref + anthropic_betas)
	cohesionRecord(t, resStore, "model-surface", "claude-1p", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "claude-1p",
			Protocol:   modelapi.ProtocolAnthropicMessages,
			Origin:     up.URL,
			Models:     []string{"claude-sonnet-4-6"},
			Operations: mustOps(modelapi.ProviderAnthropic, "anthropic.messages"),
			Provider:   &modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01", AnthropicBetas: []string{"interleaved-thinking-2025-05-14"}},
		},
		Auth: &toolcredential.Auth{Type: toolcredential.APIKey, In: toolcredential.InHeader, Name: "x-api-key", SecretRef: "provider-key"},
	})
	// 2. AWS Bedrock Runtime w/ Inference Profile ARN + aws-sts-web-identity
	cohesionRecord(t, resStore, "model-surface", "claude-bedrock", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "claude-bedrock",
			Protocol:   modelapi.ProtocolBedrockConverse,
			Origin:     up.URL,
			Models:     []string{bedrockProfileARN},
			Operations: mustOps(modelapi.ProviderBedrock, "bedrock.converse"),
			Provider:   &modelapi.Provider{ID: modelapi.ProviderBedrock, Region: "us-east-1"},
		},
		IdentityRef: "aws-wif-id",
	})
	// 3. AWS Bedrock Mantle w/ Anthropic-Beta
	cohesionRecord(t, resStore, "model-surface", "claude-mantle", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "claude-mantle",
			Protocol:   modelapi.ProtocolAnthropicMessages,
			Origin:     up.URL,
			Models:     []string{"anthropic.claude-sonnet-4-6"},
			Operations: mustOps(modelapi.ProviderBedrock, modelapi.BedrockMantleMessagesOperation),
			Provider:   &modelapi.Provider{ID: modelapi.ProviderBedrock, Region: "us-east-1", AnthropicBetas: []string{"interleaved-thinking-2025-05-14"}},
		},
		IdentityRef: "aws-wif-id",
	})
	// 4. Claude on Azure AI Foundry w/ azure-wif
	cohesionRecord(t, resStore, "model-surface", "claude-foundry", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "claude-foundry",
			Protocol:   modelapi.ProtocolAnthropicMessages,
			Origin:     up.URL,
			Models:     []string{"claude-sonnet-4-6"},
			Operations: mustOps(modelapi.ProviderAzureOpenAI, modelapi.AzureAnthropicMessagesOperation),
			Provider:   &modelapi.Provider{ID: modelapi.ProviderAzureOpenAI, AnthropicVersion: "2023-06-01", AnthropicBetas: []string{"interleaved-thinking-2025-05-14"}},
		},
		IdentityRef: "azure-wif-id",
	})
	// 5. Codex on 1P OpenAI (HTTP + WebSocket w/ OpenAI-Project)
	cohesionRecord(t, resStore, "model-surface", "codex-openai", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "codex-openai",
			Protocol:   modelapi.ProtocolOpenAIResponses,
			Origin:     up.URL,
			Models:     []string{"gpt-5.4"},
			Operations: mustOps(modelapi.ProviderOpenAI, "openai.v1.responses", "openai.v1.responses-websocket"),
			Provider:   &modelapi.Provider{ID: modelapi.ProviderOpenAI, Project: "proj_codex_1p"},
			WebSocket:  &modelapi.WebSocketSessions{Metering: modelapi.SessionMeteringToken},
		},
		Auth: &toolcredential.Auth{Type: toolcredential.Bearer, SecretRef: "provider-key"},
	})
	// 6. Codex on Azure OpenAI w/ azure-wif
	cohesionRecord(t, resStore, "model-surface", "codex-azure", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "codex-azure",
			Protocol:   modelapi.ProtocolOpenAIResponses,
			Origin:     up.URL,
			Models:     []string{"gpt-5.4"},
			Operations: mustOps(modelapi.ProviderAzureOpenAI, "azure.v1.responses"),
			Provider:   &modelapi.Provider{ID: modelapi.ProviderAzureOpenAI},
		},
		IdentityRef: "azure-wif-id",
	})

	cohesionRecord(t, resStore, AccessPointKind, "coding", AccessPoint{
		ID:          "coding",
		DisplayName: "Unified Claude & Codex Access Point",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "claude-1p", SurfaceRef: "claude-1p", NativeModel: "claude-sonnet-4-6"},
			{Name: "claude-bedrock", SurfaceRef: "claude-bedrock", NativeModel: bedrockProfileARN},
			{Name: "claude-mantle", SurfaceRef: "claude-mantle", NativeModel: "anthropic.claude-sonnet-4-6"},
			{Name: "claude-foundry", SurfaceRef: "claude-foundry", NativeModel: "claude-sonnet-4-6"},
			{Name: "gpt-5.4", SurfaceRef: "codex-openai", NativeModel: "gpt-5.4"},
			{Name: "codex-azure", SurfaceRef: "codex-azure", NativeModel: "gpt-5.4"},
		},
	})

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)
	srv := httptest.NewServer(router)
	defer srv.Close()

	claudeTurn := func(model string) string {
		return fmt.Sprintf(`{
			"model":%q,
			"max_tokens":16,
			"thinking":{"type":"adaptive"},
			"tools":[{"name":"bash","description":"run shell","input_schema":{"type":"object"}}],
			"messages":[
				{"role":"user","content":"check git status"},
				{"role":"assistant","content":[{"type":"thinking","thinking":"let me run git","signature":"sig1"},{"type":"tool_use","id":"tu_1","name":"bash","input":{"cmd":"git status"}}]},
				{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"clean"}]}
			]
		}`, model)
	}

	postAP := func(path, body string, headers ...string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// (a) 1P Anthropic via X-Api-Key + Anthropic-Beta
	r1 := postAP("/ap/coding/v1/messages", claudeTurn("claude-1p"), "X-Api-Key", jwtDev, "Anthropic-Beta", "interleaved-thinking-2025-05-14")
	defer r1.Body.Close()
	if r1.StatusCode != 200 {
		b, _ := io.ReadAll(r1.Body)
		t.Fatalf("1P Claude failed: %d %s", r1.StatusCode, b)
	}
	// Disallowed server-billed beta (code-execution) must fail closed!
	rBadBeta := postAP("/ap/coding/v1/messages", claudeTurn("claude-1p"), "X-Api-Key", jwtDev, "Anthropic-Beta", "code-execution-2025-05-22")
	defer rBadBeta.Body.Close()
	if rBadBeta.StatusCode != 400 && rBadBeta.StatusCode != 403 {
		t.Fatalf("expected fail-closed on server-billed code-execution beta, got %d", rBadBeta.StatusCode)
	}

	// (b) AWS Bedrock Converse w/ Inference Profile ARN + aws-sts-web-identity
	bedrockBody := `{
		"toolConfig":{"tools":[{"toolSpec":{"name":"bash","inputSchema":{"json":{"type":"object"}}}}]},
		"messages":[
			{"role":"user","content":[{"text":"run"}]},
			{"role":"assistant","content":[{"toolUse":{"toolUseId":"t1","name":"bash","input":{"cmd":"ls"}}}]},
			{"role":"user","content":[{"toolResult":{"toolUseId":"t1","content":[{"text":"ok"}]}}]}
		],
		"inferenceConfig":{"maxTokens":16}
	}`
	r2 := postAP("/ap/coding/model/claude-bedrock/converse", bedrockBody, "Authorization", "Bearer "+jwtDev)
	defer r2.Body.Close()
	if r2.StatusCode != 200 {
		b, _ := io.ReadAll(r2.Body)
		t.Fatalf("Bedrock ARN converse failed: %d %s", r2.StatusCode, b)
	}

	// (c) AWS Bedrock Mantle via /anthropic/v1/messages + Anthropic-Beta
	r3 := postAP("/ap/coding/anthropic/v1/messages", claudeTurn("claude-mantle"), "X-Api-Key", jwtDev, "Anthropic-Beta", "interleaved-thinking-2025-05-14")
	defer r3.Body.Close()
	if r3.StatusCode != 200 {
		b, _ := io.ReadAll(r3.Body)
		t.Fatalf("Bedrock Mantle failed: %d %s", r3.StatusCode, b)
	}

	// (d) Azure AI Foundry Anthropic Messages via /v1/messages w/ azure-wif
	r4 := postAP("/ap/coding/v1/messages", claudeTurn("claude-foundry"), "Authorization", "Bearer "+jwtDev, "Anthropic-Beta", "interleaved-thinking-2025-05-14")
	defer r4.Body.Close()
	if r4.StatusCode != 200 {
		b, _ := io.ReadAll(r4.Body)
		t.Fatalf("Azure Foundry Claude failed: %d %s", r4.StatusCode, b)
	}

	// (e) Codex multi-turn Responses HTTP on 1P OpenAI (OpenAI-Project) and Azure OpenAI (azure-wif)
	codexTurn := func(model string) string {
		return fmt.Sprintf(`{
			"model":%q,
			"store":false,
			"max_output_tokens":16,
			"reasoning":{"effort":"medium"},
			"tools":[{"type":"function","name":"exec_cmd","parameters":{"type":"object"}}],
			"input":[
				{"type":"message","role":"user","content":"run tests"},
				{"type":"function_call","call_id":"call_1","name":"exec_cmd","arguments":"{}"},
				{"type":"function_call_output","call_id":"call_1","output":"PASS"}
			]
		}`, model)
	}
	r5 := postAP("/ap/coding/v1/responses", codexTurn("gpt-5.4"), "Authorization", "Bearer "+jwtDev)
	defer r5.Body.Close()
	if r5.StatusCode != 200 {
		b, _ := io.ReadAll(r5.Body)
		t.Fatalf("1P Codex HTTP failed: %d %s", r5.StatusCode, b)
	}
	r6 := postAP("/ap/coding/openai/v1/responses", codexTurn("codex-azure"), "Api-Key", jwtDev)
	defer r6.Body.Close()
	if r6.StatusCode != 200 {
		b, _ := io.ReadAll(r6.Body)
		t.Fatalf("Azure Codex HTTP failed: %d %s", r6.StatusCode, b)
	}
	// Server-side web_search tool in Codex must fail closed!
	rWebSearch := postAP("/ap/coding/v1/responses", `{"model":"gpt-5.4","store":false,"max_output_tokens":16,"tools":[{"type":"web_search"}],"input":"hi"}`, "Authorization", "Bearer "+jwtDev)
	defer rWebSearch.Body.Close()
	if rWebSearch.StatusCode != 400 && rWebSearch.StatusCode != 403 {
		t.Fatalf("expected 400/403 on server-side web_search tool, got %d", rWebSearch.StatusCode)
	}

	// (f) Codex OpenAI Responses WebSocket on GET /ap/coding/v1/responses?model=gpt-5.4
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ap/coding/v1/responses?model=gpt-5.4"
	wsHeaders := http.Header{"Authorization": []string{"Bearer " + jwtDev}}
	wsConn, _, err := websocket.DefaultDialer.Dial(wsURL, wsHeaders)
	if err != nil {
		t.Fatalf("Codex Responses WebSocket dial failed: %v", err)
	}
	defer wsConn.Close()
	wsFrame := `{"type":"response.create","model":"gpt-5.4","store":false,"max_output_tokens":16,"tools":[{"type":"function","name":"exec_cmd","parameters":{"type":"object"}}],"input":[{"type":"message","role":"user","content":"ws turn"}]}`
	if err := wsConn.WriteMessage(websocket.TextMessage, []byte(wsFrame)); err != nil {
		t.Fatal(err)
	}
	_, createdMsg, err := wsConn.ReadMessage()
	if err != nil || !strings.Contains(string(createdMsg), `"response.created"`) {
		t.Fatalf("Codex Responses WebSocket created: err=%v body=%s", err, createdMsg)
	}
	_, reply, err := wsConn.ReadMessage()
	if err != nil || !strings.Contains(string(reply), `"response.completed"`) {
		t.Fatalf("Codex Responses WebSocket reply: err=%v body=%s", err, reply)
	}

	mu.Lock()
	defer mu.Unlock()
	// Verify Bedrock Inference Profile ARN had %2F on upstream wire and AWS STS session token was signed.
	wantARNURI := "/model/arn:aws:bedrock:us-east-1:123456789012:inference-profile%2Fus.anthropic.claude-sonnet-4-6-v1:0/converse"
	if len(seenRawURIs) < 6 || seenRawURIs[1] != wantARNURI {
		t.Fatalf("Bedrock ARN upstream URI = %v, want[1] = %q", seenRawURIs, wantARNURI)
	}
	if !strings.Contains(seenExtras[1], "amz=aws-sts-session-tok") {
		t.Fatalf("AWS STS web-identity session token missing on Bedrock Converse: %s", seenExtras[1])
	}
	// Verify Azure AI Foundry received /anthropic/v1/messages and federated Entra Bearer token.
	if seenPaths[3] != "/anthropic/v1/messages" || seenAuths[3] != "Bearer azure-entra-federated-token" {
		t.Fatalf("Azure Foundry upstream = path:%q auth:%q", seenPaths[3], seenAuths[3])
	}
	// Verify 1P OpenAI received OpenAI-Project header.
	if !strings.Contains(seenExtras[4], "proj=proj_codex_1p") {
		t.Fatalf("OpenAI-Project missing on 1P Codex call: %s", seenExtras[4])
	}
}
