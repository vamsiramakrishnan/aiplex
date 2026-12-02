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
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type baicObservedCall struct {
	SurfaceHost string
	Method      string
	Path        string
	RawQuery    string
	Auth        string
	UserProject string
	Trajectory  string
	UserAgent   string
	Body        map[string]any
}

func TestBusinessAICodeAntigravityEnterpriseGateway(t *testing.T) {
	var clockMu sync.Mutex
	curNow := time.Now().UTC().Truncate(24 * time.Hour).Add(26 * time.Hour)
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
		mu          sync.Mutex
		stsSubjects []string
		globalCalls []baicObservedCall
		usCalls     []baicObservedCall
	)

	recordCall := func(dst *[]baicObservedCall, tag string, r *http.Request, rawBody []byte) {
		var parsed map[string]any
		if len(rawBody) > 0 {
			_ = json.Unmarshal(rawBody, &parsed)
		}
		mu.Lock()
		*dst = append(*dst, baicObservedCall{
			SurfaceHost: tag,
			Method:      r.Method,
			Path:        r.URL.Path,
			RawQuery:    r.URL.RawQuery,
			Auth:        r.Header.Get("Authorization"),
			UserProject: r.Header.Get("X-Goog-User-Project"),
			Trajectory:  r.Header.Get("X-Aicode-Trajectory-Id"),
			UserAgent:   r.Header.Get("User-Agent"),
			Body:        parsed,
		})
		mu.Unlock()
	}

	serveBAIC := func(tag string, dst *[]baicObservedCall) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			rawBody, _ := io.ReadAll(r.Body)
			recordCall(dst, tag, r, rawBody)

			switch {
			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, ":fetchLicenses"):
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"licenses":[{"tier":"gcp-ge-standard-tier","state":"ACTIVE"}]}`)

			case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, ":fetchQuotaStatus"):
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"quotaStatus":{"remainingFraction":0.85,"resetDuration":"604800s"}}`)

			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":sendTelemetry"):
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"accepted":true}`)

			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":streamGenerateContent") && r.URL.Query().Get("alt") == "sse":
				w.Header().Set("Content-Type", "text/event-stream")
				flusher, _ := w.(http.Flusher)
				_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"stream \"}]}}]}\n\n")
				if flusher != nil {
					flusher.Flush()
				}
				_, _ = io.WriteString(w, "data: {\"candidates\":[{\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"done\"}]}}],\"usageMetadata\":{\"promptTokenCount\":20,\"candidatesTokenCount\":5,\"thoughtsTokenCount\":5,\"totalTokenCount\":30}}\n\n")
				if flusher != nil {
					flusher.Flush()
				}

			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":generateContent"):
				w.Header().Set("Content-Type", "application/json")
				// 20 uncached + 0 cached = 20 prompt, 5 output + 5 thought = 10 <= maxOutputTokens(10):
				// settled cost = 20*500 + 5*1000 + 5*500 = 17,500 micro-USD ($0.017500).
				_, _ = io.WriteString(w, `{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":"enterprise response"}]}}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":5,"thoughtsTokenCount":5,"totalTokenCount":30}}`)

			default:
				http.Error(w, "unexpected BAIC path: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
			}
		}
	}

	stsUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/sts/token" {
			http.Error(w, "unexpected STS path", http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		vals, _ := url.ParseQuery(string(body))
		subj := vals.Get("subject_token")
		mu.Lock()
		stsSubjects = append(stsSubjects, subj)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":"goog-sts-for-%s","token_type":"Bearer","expires_in":3600}`, subj)
	}))
	defer stsUp.Close()

	globalUp := httptest.NewServer(serveBAIC("global", &globalCalls))
	defer globalUp.Close()

	usUp := httptest.NewServer(serveBAIC("us", &usCalls))
	defer usUp.Close()

	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()

	devScopes := []string{
		"llm:model:gemini-3.8-flash-low",
		"llm:model:claude-opus-5-5",
		"llm:surface:baic-global:*",
		"llm:surface:baic-us:*",
	}
	if err := iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID:     "eng-devs",
		Group:  "eng-devs",
		Role:   models.RoleViewer,
		Scopes: devScopes,
	}); err != nil {
		t.Fatal(err)
	}
	if err := iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID:     "admins",
		Group:  "admins",
		Role:   models.RoleAdmin,
		Scopes: append([]string{"aiplex:quota:*"}, devScopes...),
	}); err != nil {
		t.Fatal(err)
	}

	jwtAdmin := testSignedJWT("admin")
	jwtAlice := testSignedJWT("alice")
	jwtBob := testSignedJWT("bob")
	verifier := multiCallerVerifier{
		now: nowFn,
		users: map[string]struct {
			sub    string
			groups []any
		}{
			jwtAdmin: {sub: "admin", groups: []any{"admins"}},
			jwtAlice: {sub: "alice", groups: []any{"eng-devs"}},
			jwtBob:   {sub: "bob", groups: []any{"eng-devs"}},
		},
	}
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier:        verifier,
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})

	allowedOrigins := []string{stsUp.URL, globalUp.URL, usUp.URL}
	runtime, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: allowedOrigins, AllowLoopback: true},
		Identities: []connections.Identity{
			{
				ID:                 "wif-sts",
				TenantID:           "tenant",
				Type:               "gcp-wif-sts",
				Audience:           "//iam.googleapis.com/locations/global/workforcePools/people/providers/oidc",
				TokenURL:           stsUp.URL + "/sts/token",
				SubjectTokenSource: "inbound_jwt",
				AllowedOrigins:     allowedOrigins,
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	tokenMeters := map[string]string{
		"requests":              "requests",
		"uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens":         "cached_tokens",
		"output_tokens":         "output_tokens",
		"thought_tokens":        "thought_tokens",
	}
	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "baic-enterprise-policy",
		Revision:    1,
		EffectiveAt: curNow.Add(-24 * time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"control_calls":         {ID: "control_calls", Unit: "requests", Billable: true},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens", Billable: true},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens", Billable: true},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens", Billable: true},
			"thought_tokens":        {ID: "thought_tokens", Unit: "tokens", Billable: true},
			"usd":                   {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
		},
		PriceBooks: []quotaplex.PriceBook{
			{
				ID:       "baic-gemini-prices",
				Revision: 1,
				Match:    quotaplex.Match{Plane: "llmplex", Provider: modelapi.ProviderBusinessAICode, ModelVersion: "gemini-3.8-flash-low"},
				Prices: []quotaplex.UnitPrice{
					{MeterID: "uncached_input_tokens", MoneyMeterID: "usd", Numerator: 500, Denominator: 1},
					{MeterID: "cached_tokens", MoneyMeterID: "usd", Numerator: 50, Denominator: 1},
					{MeterID: "output_tokens", MoneyMeterID: "usd", Numerator: 1000, Denominator: 1},
					{MeterID: "thought_tokens", MoneyMeterID: "usd", Numerator: 500, Denominator: 1},
				},
			},
			{
				ID:       "baic-claude-prices",
				Revision: 1,
				Match:    quotaplex.Match{Plane: "llmplex", Provider: modelapi.ProviderBusinessAICode, ModelVersion: "claude-opus-5-5"},
				Prices: []quotaplex.UnitPrice{
					{MeterID: "uncached_input_tokens", MoneyMeterID: "usd", Numerator: 500, Denominator: 1},
					{MeterID: "cached_tokens", MoneyMeterID: "usd", Numerator: 50, Denominator: 1},
					{MeterID: "output_tokens", MoneyMeterID: "usd", Numerator: 1000, Denominator: 1},
					{MeterID: "thought_tokens", MoneyMeterID: "usd", Numerator: 500, Denominator: 1},
				},
			},
			{
				ID:       "baic-fetch-licenses-free",
				Revision: 1,
				Match:    quotaplex.Match{Plane: "llmplex", Provider: modelapi.ProviderBusinessAICode, Operation: modelapi.BusinessAICodeFetchLicensesOperation},
				Prices:   []quotaplex.UnitPrice{{MeterID: "control_calls", MoneyMeterID: "usd", Numerator: 0, Denominator: 1}},
			},
			{
				ID:       "baic-get-quota-free",
				Revision: 1,
				Match:    quotaplex.Match{Plane: "llmplex", Provider: modelapi.ProviderBusinessAICode, Operation: modelapi.BusinessAICodeGetQuotaStatusOperation},
				Prices:   []quotaplex.UnitPrice{{MeterID: "control_calls", MoneyMeterID: "usd", Numerator: 0, Denominator: 1}},
			},
		},
		Accounts:    []quotaplex.Account{{ID: "corp", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "tenant-conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 32}},
	}

	bindings := []QuotaBinding{
		{
			ID: "global-claude-gen", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-global",
			OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
			BillingAccount: "corp-billing", Region: "global", Model: "claude-opus-5-5", ModelVersion: "claude-opus-5-5",
			Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMeters,
		},
		{
			ID: "global-claude-stream", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-global",
			OperationID: modelapi.BusinessAICodeStreamGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
			BillingAccount: "corp-billing", Region: "global", Model: "claude-opus-5-5", ModelVersion: "claude-opus-5-5",
			Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMeters,
		},
		{
			ID: "us-gemini-gen", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-us",
			OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
			BillingAccount: "corp-billing", Region: "us", Model: "gemini-3.8-flash-low", ModelVersion: "gemini-3.8-flash-low",
			Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMeters,
		},
		{
			ID: "us-gemini-stream", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-us",
			OperationID: modelapi.BusinessAICodeStreamGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
			BillingAccount: "corp-billing", Region: "us", Model: "gemini-3.8-flash-low", ModelVersion: "gemini-3.8-flash-low",
			Profile: quotaProfileGeminiAgentic, FundingAccountID: "corp", Meters: tokenMeters,
		},
		{
			ID: "global-fetch-licenses", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-global",
			OperationID: modelapi.BusinessAICodeFetchLicensesOperation, Provider: modelapi.ProviderBusinessAICode,
			BillingAccount: "corp-billing", Region: "global", Profile: quotaProfileRequests,
			FundingAccountID: "corp", Meters: map[string]string{"requests": "control_calls"},
		},
		{
			ID: "global-get-quota", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-global",
			OperationID: modelapi.BusinessAICodeGetQuotaStatusOperation, Provider: modelapi.ProviderBusinessAICode,
			BillingAccount: "corp-billing", Region: "global", Profile: quotaProfileRequests,
			FundingAccountID: "corp", Meters: map[string]string{"requests": "control_calls"},
		},
	}

	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants:  []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: bindings,
	}, quotaplex.NewMemoryStore(), nowFn, nil, &quotaHostTestBounds{input: 30, expiry: curNow.Add(240 * time.Hour)})
	if err != nil {
		t.Fatalf("NewQuotaHost: %v", err)
	}

	h := NewConnectedHandler(resStore, runtime, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.PublicURL = "https://gateway.corp.example"
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	h.AttachBudgets()
	h.budgetCache().Now = nowFn
	ledgerRecords := attachLedger(t, h)
	overview := NewOverviewHandler(h, nil, iamStore, nil)

	// Note: neither surface installs businessaicode.selfAssignLicense, so seat
	// self-assignment is blocked fail-closed at the gateway.
	globalOps, err := modelapi.SelectOperations(
		modelapi.BusinessAICodeGenerateOperation,
		modelapi.BusinessAICodeStreamGenerateOperation,
		modelapi.BusinessAICodeFetchLicensesOperation,
		modelapi.BusinessAICodeGetQuotaStatusOperation,
	)
	if err != nil {
		t.Fatalf("SelectOperations global: %v", err)
	}
	usOps, err := modelapi.SelectOperations(
		modelapi.BusinessAICodeGenerateOperation,
		modelapi.BusinessAICodeStreamGenerateOperation,
	)
	if err != nil {
		t.Fatalf("SelectOperations us: %v", err)
	}

	cohesionRecord(t, resStore, "model-surface", "baic-global", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "baic-global",
			Protocol:   modelapi.ProtocolBusinessAICode,
			Origin:     globalUp.URL,
			APIVersion: "v1beta",
			Project:    "corp-proj",
			Location:   "global",
			Models:     []string{"claude-opus-5-5"},
			Operations: globalOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{
				UserTier:         "gcp-ge-standard-tier",
				AllowedUserTiers: []string{"gcp-ge-standard-tier"},
			},
		},
		IdentityRef:    "wif-sts",
		BillingProject: "corp-billing",
	})
	cohesionRecord(t, resStore, "model-surface", "baic-us", ModelConnection{
		Surface: modelapi.Surface{
			ID:         "baic-us",
			Protocol:   modelapi.ProtocolBusinessAICode,
			Origin:     usUp.URL,
			APIVersion: "v1beta",
			Project:    "corp-proj",
			Location:   "us",
			Models:     []string{"gemini-3.8-flash-low"},
			Operations: usOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{
				UserTier:         "gcp-ge-standard-tier",
				AllowedUserTiers: []string{"gcp-ge-standard-tier"},
			},
		},
		IdentityRef:    "wif-sts",
		BillingProject: "corp-billing",
	})

	apSpec := AccessPoint{
		ID:          "agy",
		DisplayName: "Antigravity Enterprise",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-3.8-flash-low", SurfaceRef: "baic-us", NativeModel: "gemini-3.8-flash-low"},
			{Name: "workhorse", SurfaceRef: "baic-us", NativeModel: "gemini-3.8-flash-low"},
			{Name: "claude-opus-5-5", SurfaceRef: "baic-global", NativeModel: "claude-opus-5-5"},
		},
	}
	rawAP, _ := json.Marshal(apSpec)
	if _, err := h.validateAccessPoint(context.Background(), "tenant", "agy", rawAP); err != nil {
		t.Fatalf("validateAccessPoint: %v", err)
	}
	cohesionRecord(t, resStore, AccessPointKind, "agy", apSpec)

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)
	router.Route("/api/v1", func(r chi.Router) {
		r.Use(RequireIdentity(false))
		h.MountBudgets(r)
		overview.Mount(r)
		r.Handle("/llm/gateway/{id}/*", http.HandlerFunc(h.ClientGateway))
		r.Handle("/llm/native/{id}/*", http.HandlerFunc(h.NativeModel))
	})

	tokMap := map[string]string{
		"jwt-admin": jwtAdmin,
		"jwt-alice": jwtAlice,
		"jwt-bob":   jwtBob,
	}
	do := func(method, path, token, body string, extraHeaders ...string) *httptest.ResponseRecorder {
		t.Helper()
		if mapped, ok := tokMap[token]; ok {
			token = mapped
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for i := 0; i+1 < len(extraHeaders); i += 2 {
			val := extraHeaders[i+1]
			if mapped, ok := tokMap[val]; ok {
				val = mapped
			}
			req.Header.Set(extraHeaders[i], val)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// ── 1. Configure Gemini Enterprise AI developer tools QuotaPlex budgets ──
	// (a) 7-day (168h) rolling seat-pool budget across Providers: ["google-businessaicode"].
	if w := do("PUT", "/api/v1/budgets/seat-pool-7d", "jwt-admin", `{
		"id":"seat-pool-7d",
		"display_name":"Gemini Enterprise 7d Seat Pool",
		"windows":[
			{"id":"7d","limit":{"unit":"cost","currency":"USD","amount":"5.00"},"window":{"kind":"rolling","hours":168}}
		],
		"members":{"access_points":["agy"],"providers":["google-businessaicode"]}
	}`); w.Code != 200 {
		t.Fatalf("create seat-pool-7d budget: %d %s", w.Code, w.Body.String())
	}
	// (b) Strict daily PAYG USD budget on 3P partner model claude-opus-5-5 ($0.05/day).
	// Each call reserves $0.0315 and settles $0.0175: 2 calls settle $0.0350 ($0.0150 left < $0.0315), so call #3 hits 429!
	if w := do("PUT", "/api/v1/budgets/claude-payg-daily", "jwt-admin", `{
		"id":"claude-payg-daily",
		"display_name":"3P Partner Claude Daily PAYG Cap",
		"windows":[
			{"id":"daily","limit":{"unit":"cost","currency":"USD","amount":"0.05"},"window":{"kind":"calendar","unit":"day","reset_hour":0,"time_zone":"UTC"}}
		],
		"members":{"access_points":["agy"],"models":["claude-opus-5-5"]}
	}`); w.Code != 200 {
		t.Fatalf("create claude-payg-daily budget: %d %s", w.Code, w.Body.String())
	}

	// ── 2. Discovery & Overview Connect (antigravity, antigravity-acp, gemini-cli) ──
	wModels := do("GET", "/ap/agy/v1beta/models", "", "", "X-Goog-Api-Key", "jwt-alice")
	if wModels.Code != 200 {
		t.Fatalf("GET /ap/agy/v1beta/models: %d %s", wModels.Code, wModels.Body.String())
	}
	if strings.Contains(wModels.Body.String(), "countTokens") || strings.Contains(wModels.Body.String(), "embedContent") {
		t.Fatalf("Business AI Code GenAI model list must not advertise countTokens/embedContent: %s", wModels.Body.String())
	}
	for _, wantModel := range []string{"models/gemini-3.8-flash-low", "models/workhorse", "models/claude-opus-5-5"} {
		if !strings.Contains(wModels.Body.String(), wantModel) {
			t.Fatalf("GenAI model list missing %s: %s", wantModel, wModels.Body.String())
		}
	}

	for _, clientProfile := range []string{"antigravity", "antigravity-acp", "gemini-cli"} {
		wConn := do("GET", "/api/v1/overview/access-points/agy/connect?client="+clientProfile, "jwt-alice", "")
		if wConn.Code != 200 {
			t.Fatalf("connect?client=%s failed: %d %s", clientProfile, wConn.Code, wConn.Body.String())
		}
		if !strings.Contains(wConn.Body.String(), `"genai":"https://gateway.corp.example/ap/agy"`) {
			t.Fatalf("connect?client=%s missing genai base_url: %s", clientProfile, wConn.Body.String())
		}
		if strings.HasPrefix(clientProfile, "antigravity") && !strings.Contains(wConn.Body.String(), "claude-opus-5-5") {
			t.Fatalf("connect?client=%s missing allowed model claude-opus-5-5: %s", clientProfile, wConn.Body.String())
		}
	}

	// ── 3. Mandatory Request Paths & Outbound WIF Token Exchange ──
	agenticGenAIBody := `{
		"safetySettings":[{"category":"HARM_CATEGORY_HATE_SPEECH","threshold":"BLOCK_ONLY_HIGH"}],
		"tools":[{"functionDeclarations":[{"name":"edit_file","description":"Edit file"}]}],
		"contents":[{"role":"user","parts":[{"text":"refactor router"}]}],
		"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingBudget":5,"includeThoughts":true}}
	}`

	// (a) Short GenAI path -> regional "us" surface with X-Goog-Api-Key & X-Aicode-Trajectory-Id.
	wShort := do("POST", "/ap/agy/v1beta/models/gemini-3.8-flash-low:generateContent", "", agenticGenAIBody,
		"X-Goog-Api-Key", "jwt-alice",
		"X-Aicode-Trajectory-Id", "traj-short-001",
	)
	if wShort.Code != 200 {
		t.Fatalf("short GenAI path failed: %d %s", wShort.Code, wShort.Body.String())
	}

	// (b) Full Gemini Platform paths (v1beta1 & v1) with model alias workhorse -> gemini-3.8-flash-low.
	// Caller project/location/publisher ("caller-proj"/"eu"/"google") must NOT override surface "corp-proj"/"us".
	for _, platPath := range []string{
		"/ap/agy/v1beta1/projects/caller-proj/locations/us/publishers/google/models/workhorse:generateContent",
		"/ap/agy/v1/projects/caller-proj/locations/eu/publishers/google/models/workhorse:generateContent",
	} {
		wPlat := do("POST", platPath, "", agenticGenAIBody,
			"X-Goog-Api-Key", "jwt-bob",
			"X-Aicode-Trajectory-Id", "traj-plat-002",
		)
		if wPlat.Code != 200 {
			t.Fatalf("full Gemini platform path %s failed: %d %s", platPath, wPlat.Code, wPlat.Body.String())
		}
	}

	// (c) Native businessaicode SSE streaming path (?alt=sse) with alias workhorse -> gemini-3.8-flash-low.
	nativeStreamBody := `{
		"aicode":{"experience":"workhorse"},
		"entitlement":{"userTier":"gcp-ge-standard-tier"},
		"contents":[{"role":"user","parts":[{"text":"stream diff"}]}],
		"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingBudget":5}}
	}`
	wStream := do("POST", "/ap/agy/v1beta/projects/caller-override/locations/europe-west1:streamGenerateContent?alt=sse", "jwt-alice", nativeStreamBody,
		"X-Aicode-Trajectory-Id", "traj-sse-003",
	)
	if wStream.Code != 200 {
		t.Fatalf("native streamGenerateContent?alt=sse failed: %d %s", wStream.Code, wStream.Body.String())
	}
	if got := wStream.Header().Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("expected X-Accel-Buffering=no on SSE response, got %q", got)
	}
	if !strings.Contains(wStream.Body.String(), "stream ") || !strings.Contains(wStream.Body.String(), "done") {
		t.Fatalf("unexpected SSE body: %s", wStream.Body.String())
	}

	// Verify outbound WIF STS exchange, pinned project/location, stripped safetySettings, injected entitlement, and trajectory header!
	mu.Lock()
	if len(usCalls) != 4 {
		mu.Unlock()
		t.Fatalf("expected 4 calls on regional us surface, got %d", len(usCalls))
	}
	firstUS, secondUS, fourthUS := usCalls[0], usCalls[1], usCalls[3]
	mu.Unlock()

	if firstUS.Path != "/v1beta/projects/corp-proj/locations/us:generateContent" ||
		firstUS.Auth != "Bearer goog-sts-for-"+jwtAlice ||
		firstUS.UserProject != "corp-billing" ||
		firstUS.Trajectory != "traj-short-001" {
		t.Fatalf("unexpected short GenAI upstream request: %+v", firstUS)
	}
	if _, hasSafety := firstUS.Body["safetySettings"]; hasSafety {
		t.Fatalf("TranslateGenAIToBusinessAICode must strip safetySettings: %+v", firstUS.Body)
	}
	if aicodeMap, _ := firstUS.Body["aicode"].(map[string]any); aicodeMap["experience"] != "gemini-3.8-flash-low" {
		t.Fatalf("expected experience gemini-3.8-flash-low, got %+v", firstUS.Body["aicode"])
	}
	if entMap, _ := firstUS.Body["entitlement"].(map[string]any); entMap["userTier"] != "gcp-ge-standard-tier" {
		t.Fatalf("expected entitlement.userTier gcp-ge-standard-tier, got %+v", firstUS.Body["entitlement"])
	}
	if secondUS.Path != "/v1beta/projects/corp-proj/locations/us:generateContent" ||
		secondUS.Auth != "Bearer goog-sts-for-"+jwtBob ||
		secondUS.Trajectory != "traj-plat-002" {
		t.Fatalf("full Gemini platform alias call did not pin surface project/location or isolate Bob's WIF token: %+v", secondUS)
	}
	if aicodeMap, _ := secondUS.Body["aicode"].(map[string]any); aicodeMap["experience"] != "gemini-3.8-flash-low" {
		t.Fatalf("alias workhorse was not rewritten to gemini-3.8-flash-low: %+v", secondUS.Body["aicode"])
	}
	if fourthUS.Path != "/v1beta/projects/corp-proj/locations/us:streamGenerateContent" ||
		fourthUS.RawQuery != "alt=sse" ||
		fourthUS.Trajectory != "traj-sse-003" {
		t.Fatalf("native streamGenerateContent call mismatch: %+v", fourthUS)
	}
	if aicodeMap, _ := fourthUS.Body["aicode"].(map[string]any); aicodeMap["experience"] != "gemini-3.8-flash-low" {
		t.Fatalf("native wire alias workhorse was not rewritten to gemini-3.8-flash-low: %+v", fourthUS.Body["aicode"])
	}

	// (d) Native management/quota & background telemetry endpoints.
	wLic := do("GET", "/ap/agy/v1beta:fetchLicenses", "jwt-alice", "")
	if wLic.Code != 200 || !strings.Contains(wLic.Body.String(), "gcp-ge-standard-tier") {
		t.Fatalf("GET /ap/agy/v1beta:fetchLicenses failed: %d %s", wLic.Code, wLic.Body.String())
	}
	wQuota := do("GET", "/ap/agy/v1beta/projects/caller-proj/locations/global:fetchQuotaStatus", "jwt-alice", "")
	if wQuota.Code != 200 || !strings.Contains(wQuota.Body.String(), "remainingFraction") {
		t.Fatalf("GET fetchQuotaStatus failed: %d %s", wQuota.Code, wQuota.Body.String())
	}
	for _, telMethod := range []string{"/ap/agy/v1beta:recordTelemetry", "/ap/agy/v1beta:logMetrics", "/ap/agy/v1alpha:logMetrics", "/ap/agy/v1main:recordTelemetry"} {
		wTel := do("POST", telMethod, "", `{"client":"antigravity","latencyMs":42}`, "X-Goog-Api-Key", "jwt-alice")
		if wTel.Code != 200 || strings.TrimSpace(wTel.Body.String()) != "{}" {
			t.Fatalf("POST %s failed: %d %s", telMethod, wTel.Code, wTel.Body.String())
		}
	}

	mu.Lock()
	if len(globalCalls) != 2 ||
		globalCalls[0].Path != "/v1beta:fetchLicenses" ||
		globalCalls[1].Path != "/v1beta/projects/corp-proj/locations/global:fetchQuotaStatus" ||
		globalCalls[0].UserProject != "corp-billing" ||
		globalCalls[0].Auth != "Bearer goog-sts-for-"+jwtAlice {
		mu.Unlock()
		t.Fatalf("unexpected global control calls: %+v", globalCalls)
	}
	mu.Unlock()

	// ── 4. Multi-Interval QuotaPlex Governance (7d Seat Pool + Daily 3P Claude PAYG Cap) ──
	nativeClaudeBody := `{
		"aicode":{"experience":"claude-opus-5-5"},
		"entitlement":{"userTier":"gcp-ge-standard-tier"},
		"contents":[{"role":"user","parts":[{"text":"design distributed lock"}]}],
		"generationConfig":{"maxOutputTokens":10,"thinkingConfig":{"thinkingBudget":5}}
	}`
	// Calls #1 and #2 to 3P partner model claude-opus-5-5 succeed on global surface ($0.0175 each = $0.0350 settled).
	for i := 1; i <= 2; i++ {
		wClaude := do("POST", "/ap/agy/v1beta/projects/corp-proj/locations/global:generateContent", "jwt-alice", nativeClaudeBody,
			"X-Aicode-Trajectory-Id", fmt.Sprintf("traj-claude-%d", i),
		)
		if wClaude.Code != 200 {
			t.Fatalf("claude-opus-5-5 call #%d failed: %d %s", i, wClaude.Code, wClaude.Body.String())
		}
	}
	// Call #3 to claude-opus-5-5 exceeds daily $0.05 PAYG cap ($0.0350 settled + $0.0315 bound > $0.0500) -> 429 + Retry-After!
	wClaudeCap := do("POST", "/ap/agy/v1beta/projects/corp-proj/locations/global:generateContent", "jwt-bob", nativeClaudeBody)
	if wClaudeCap.Code != 429 || wClaudeCap.Header().Get("Retry-After") == "" || !strings.Contains(wClaudeCap.Body.String(), "RESOURCE_EXHAUSTED") {
		t.Fatalf("expected 429 RESOURCE_EXHAUSTED with Retry-After for claude-opus-5-5 daily cap, got %d Retry-After=%q body=%s",
			wClaudeCap.Code, wClaudeCap.Header().Get("Retry-After"), wClaudeCap.Body.String())
	}

	// Meanwhile, Gemini experiences continue unimpeded under the 7-day rolling seat-pool budget!
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i, caller := range []string{"jwt-alice", "jwt-bob", "jwt-alice", "jwt-bob"} {
		wg.Add(1)
		go func(idx int, tok string) {
			defer wg.Done()
			w := do("POST", "/ap/agy/v1beta/models/workhorse:generateContent", tok, agenticGenAIBody,
				"X-Aicode-Trajectory-Id", fmt.Sprintf("traj-concurrent-%d", idx),
			)
			if w.Code != 200 {
				errs <- fmt.Errorf("concurrent Gemini call #%d (%s): %d %s", idx, tok, w.Code, w.Body.String())
			}
		}(i, caller)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}

	// Advance clock by 24h (next UTC day, still within 168h 7-day rolling window):
	// claude-opus-5-5 daily PAYG cap resets while 7-day rolling pool retains prior spend!
	advanceClock(24 * time.Hour)
	wClaudeNextDay := do("POST", "/ap/agy/v1beta/models/claude-opus-5-5:generateContent", "jwt-alice", agenticGenAIBody)
	if wClaudeNextDay.Code != 200 {
		t.Fatalf("claude-opus-5-5 should be re-admitted on next UTC day, got %d %s", wClaudeNextDay.Code, wClaudeNextDay.Body.String())
	}

	wPoolStatus := do("GET", "/api/v1/budgets/seat-pool-7d/status", "jwt-admin", "")
	// 11 settled generation calls (4 initial + 2 claude + 4 concurrent gemini + 1 next-day claude) * $0.0175 = $0.192500.
	if wPoolStatus.Code != 200 || !strings.Contains(wPoolStatus.Body.String(), `"0.192500"`) {
		t.Fatalf("7-day rolling seat pool did not accumulate all 11 calls ($0.192500): %d %s", wPoolStatus.Code, wPoolStatus.Body.String())
	}

	// ── 5. Fail-Closed Security Checks ──
	// (a) Unapproved model on access point -> 404 MODEL_NOT_FOUND; unapproved model on ClientGateway/NativeModel -> 403 MODEL_NOT_ALLOWED.
	wUnapprovedAP := do("POST", "/ap/agy/v1beta/models/gemini-ultra-unapproved:generateContent", "jwt-alice", agenticGenAIBody)
	if wUnapprovedAP.Code != 404 || !strings.Contains(wUnapprovedAP.Body.String(), "NOT_FOUND") {
		t.Fatalf("expected 404 NOT_FOUND on unapproved access-point model, got %d %s", wUnapprovedAP.Code, wUnapprovedAP.Body.String())
	}
	wUnapprovedNativeAP := do("POST", "/ap/agy/v1beta/projects/corp-proj/locations/us:generateContent", "jwt-alice", `{
		"aicode":{"experience":"gemini-ultra-unapproved"},
		"entitlement":{"userTier":"gcp-ge-standard-tier"},
		"contents":[{"role":"user","parts":[{"text":"hi"}]}],
		"generationConfig":{"maxOutputTokens":10}
	}`)
	if wUnapprovedNativeAP.Code != 404 {
		t.Fatalf("expected 404 on unapproved native access-point experience, got %d %s", wUnapprovedNativeAP.Code, wUnapprovedNativeAP.Body.String())
	}
	wUnapprovedGW := do("POST", "/api/v1/llm/gateway/baic-us/v1beta/models/gemini-ultra-unapproved:generateContent", "jwt-alice", agenticGenAIBody)
	if wUnapprovedGW.Code != 403 {
		t.Fatalf("expected 403 MODEL_NOT_ALLOWED on direct ClientGateway unapproved model, got %d %s", wUnapprovedGW.Code, wUnapprovedGW.Body.String())
	}

	// (b) Wrong entitlement.userTier -> 403 PERMISSION_DENIED on both native wire and GenAI wire.
	wWrongTierNative := do("POST", "/ap/agy/v1beta/projects/corp-proj/locations/us:generateContent", "jwt-alice", `{
		"aicode":{"experience":"gemini-3.8-flash-low"},
		"entitlement":{"userTier":"gcp-ge-ultra-unauthorized"},
		"contents":[{"role":"user","parts":[{"text":"hi"}]}],
		"generationConfig":{"maxOutputTokens":10}
	}`)
	if wWrongTierNative.Code != 403 || !strings.Contains(wWrongTierNative.Body.String(), "PERMISSION_DENIED") {
		t.Fatalf("expected 403 PERMISSION_DENIED on wrong native entitlement.userTier, got %d %s", wWrongTierNative.Code, wWrongTierNative.Body.String())
	}
	wWrongTierGenAI := do("POST", "/ap/agy/v1beta/models/gemini-3.8-flash-low:generateContent", "jwt-alice", `{
		"entitlement":{"userTier":"gcp-ge-ultra-unauthorized"},
		"contents":[{"role":"user","parts":[{"text":"hi"}]}],
		"generationConfig":{"maxOutputTokens":10}
	}`)
	if wWrongTierGenAI.Code != 403 || !strings.Contains(wWrongTierGenAI.Body.String(), "PERMISSION_DENIED") {
		t.Fatalf("expected 403 PERMISSION_DENIED on wrong GenAI entitlement.userTier, got %d %s", wWrongTierGenAI.Code, wWrongTierGenAI.Body.String())
	}

	// (c) Missing/malformed aicode.experience on native wire -> 400 INVALID_ARGUMENT.
	wMissingExp := do("POST", "/ap/agy/v1beta/projects/corp-proj/locations/us:generateContent", "jwt-alice", `{
		"entitlement":{"userTier":"gcp-ge-standard-tier"},
		"contents":[{"role":"user","parts":[{"text":"hi"}]}],
		"generationConfig":{"maxOutputTokens":10}
	}`)
	if wMissingExp.Code != 400 || !strings.Contains(wMissingExp.Body.String(), "INVALID_ARGUMENT") {
		t.Fatalf("expected 400 INVALID_ARGUMENT on missing aicode.experience, got %d %s", wMissingExp.Code, wMissingExp.Body.String())
	}

	// (d) Unsupported GenAI utility method (countTokens) -> rejected, never forwarded.
	wCountTokens := do("POST", "/ap/agy/v1beta/models/gemini-3.8-flash-low:countTokens", "jwt-alice", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	if wCountTokens.Code != 400 && wCountTokens.Code != 404 {
		t.Fatalf("expected 400/404 on unsupported countTokens, got %d %s", wCountTokens.Code, wCountTokens.Body.String())
	}

	// (e) Uninstalled selfAssignLicense on location path -> 404 NOT_FOUND;
	//     POST /ap/agy/v1beta:selfAssignLicense -> 404 NOT_FOUND (never 200 {}!).
	wSelfAssignLoc := do("POST", "/ap/agy/v1beta/projects/corp-proj/locations/global:selfAssignLicense", "jwt-alice", `{}`)
	if wSelfAssignLoc.Code != 404 || strings.TrimSpace(wSelfAssignLoc.Body.String()) == "{}" {
		t.Fatalf("expected 404 on uninstalled location :selfAssignLicense, got %d %s", wSelfAssignLoc.Code, wSelfAssignLoc.Body.String())
	}
	for _, forbiddenGlobal := range []string{
		"/ap/agy/v1beta:selfAssignLicense",
		"/ap/agy/v1alpha:selfAssignLicense",
		"/ap/agy/v1beta:fetchLicenses",
		"/ap/agy/v1beta:fetchConfig",
		"/ap/agy/v1beta:queryConfig",
		"/ap/agy/v1beta:fetchQuotaStatus",
	} {
		wForb := do("POST", forbiddenGlobal, "jwt-alice", `{}`)
		if wForb.Code != 404 || strings.TrimSpace(wForb.Body.String()) == "{}" {
			t.Fatalf("POST %s must be refused with 404 (never 200 {}), got %d %s", forbiddenGlobal, wForb.Code, wForb.Body.String())
		}
	}

	// ── 6. Usage Ledger Attribution Verification ──
	recs := ledgerRecords()
	seenGeminiOK, seenClaudeOK := false, false
	for _, rec := range recs {
		if rec.Status != "ok" || rec.Operation == modelapi.BusinessAICodeFetchLicensesOperation || rec.Operation == modelapi.BusinessAICodeGetQuotaStatusOperation {
			continue
		}
		if rec.Provider != modelapi.ProviderBusinessAICode {
			t.Fatalf("expected ledger Provider=%q, got %q on record %+v", modelapi.ProviderBusinessAICode, rec.Provider, rec)
		}
		switch rec.ModelID {
		case "gemini-3.8-flash-low":
			seenGeminiOK = true
		case "claude-opus-5-5":
			seenClaudeOK = true
		}
	}
	if !seenGeminiOK || !seenClaudeOK {
		t.Fatalf("expected settled usage records for both gemini-3.8-flash-low (%v) and claude-opus-5-5 (%v)", seenGeminiOK, seenClaudeOK)
	}
}

func TestBusinessAICodeWireCapabilitiesAndGlobalTelemetryForwarding(t *testing.T) {
	var seenGlobalTelemetry int
	var mu sync.Mutex
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1alpha:sendTelemetry" {
			mu.Lock()
			seenGlobalTelemetry++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"forwarded":true}`)
			return
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, ":fetchQuotaStatus") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		http.Error(w, "unexpected", http.StatusNotFound)
	}))
	defer up.Close()

	// 1. Stream-only surface with pinned UserTier serves BOTH WireGenAI and WireBusinessAICode.
	streamOnlyOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeStreamGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	streamSurf := modelapi.Surface{
		ID:             "baic-stream-only",
		Protocol:       modelapi.ProtocolBusinessAICode,
		Origin:         up.URL,
		APIVersion:     "v1beta",
		Project:        "proj",
		Location:       "us",
		Models:         []string{"gemini-3.8-flash-low"},
		Operations:     streamOnlyOps,
		BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
	}
	wires := accessPointServedWires(streamSurf, "gemini-3.8-flash-low")
	if strings.Join(wires, ",") != WireGenAI+","+WireBusinessAICode {
		t.Fatalf("stream-only surface with UserTier should serve [%s, %s], got %v", WireGenAI, WireBusinessAICode, wires)
	}

	// 2. Surface with AllowedUserTiers only serves BOTH WireGenAI (caller supplies entitlement.userTier) and WireBusinessAICode.
	multiTierOps, err := modelapi.SelectOperations(
		modelapi.BusinessAICodeGenerateOperation,
		modelapi.BusinessAICodeSendGlobalTelemetryOperation,
		modelapi.BusinessAICodeGetQuotaStatusOperation,
	)
	if err != nil {
		t.Fatal(err)
	}
	multiTierSurf := modelapi.Surface{
		ID:             "baic-multi-tier",
		Protocol:       modelapi.ProtocolBusinessAICode,
		Origin:         up.URL,
		APIVersion:     "v1alpha",
		Project:        "proj",
		Location:       "global",
		Models:         []string{"gemini-3.8-pro"},
		Operations:     multiTierOps,
		BusinessAICode: &modelapi.BusinessAICodeConfig{AllowedUserTiers: []string{"gcp-ge-standard-tier", "gcp-ge-plus-tier"}},
	}
	multiWires := accessPointServedWires(multiTierSurf, "gemini-3.8-pro")
	if strings.Join(multiWires, ",") != WireGenAI+","+WireBusinessAICode {
		t.Fatalf("AllowedUserTiers-only surface should serve [%s, %s], got %v", WireGenAI, WireBusinessAICode, multiWires)
	}

	// 3. Global telemetry forwarding when businessaicode.sendGlobalTelemetry is installed, and 409 AMBIGUOUS_SURFACE on duplicate control surfaces in the same location.
	f := newAPFixture(t)
	runtime, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
		Identities: []connections.Identity{
			{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{up.URL}},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Runtime = runtime
	f.put("model-surface", "baic-multi-tier", ModelConnection{Surface: multiTierSurf, IdentityRef: "host"})

	quotaOps2, _ := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeGetQuotaStatusOperation)
	secondSurf := modelapi.Surface{
		ID:             "baic-second",
		Protocol:       modelapi.ProtocolBusinessAICode,
		Origin:         up.URL,
		APIVersion:     "v1beta",
		Project:        "proj",
		Location:       "global",
		Models:         []string{"gemini-3.8-flash-low"},
		Operations:     quotaOps2,
		BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
	}
	f.put("model-surface", "baic-second", ModelConnection{Surface: secondSurf, IdentityRef: "host"})
	f.put(AccessPointKind, "baic-ap", AccessPoint{
		ID:          "baic-ap",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "gemini-3.8-pro", SurfaceRef: "baic-multi-tier", NativeModel: "gemini-3.8-pro"},
			{Name: "gemini-3.8-flash-low", SurfaceRef: "baic-second", NativeModel: "gemini-3.8-flash-low"},
		},
	})
	scopes := append([]string{
		"llm:surface:baic-multi-tier:*",
		"llm:surface:baic-second:*",
		"llm:model:gemini-3.8-pro",
		"llm:model:gemini-3.8-flash-low",
	}, apAllScopes...)
	f.as(apUser("alice", "platform-eng"), scopes...)

	// Unique surface installing sendGlobalTelemetry forwards POST /ap/baic-ap/v1beta:sendTelemetry to /v1alpha:sendTelemetry!
	wSendTel := f.do("POST", "/ap/baic-ap/v1beta:sendTelemetry", `{"trajectoryId":"t-1"}`, "Content-Type", "application/json")
	if wSendTel.Code != 200 || !strings.Contains(wSendTel.Body.String(), `"forwarded":true`) {
		t.Fatalf("expected POST v1beta:sendTelemetry to forward to unique sendGlobalTelemetry surface, got %d %s", wSendTel.Code, wSendTel.Body.String())
	}
	mu.Lock()
	gotTel := seenGlobalTelemetry
	mu.Unlock()
	if gotTel != 1 {
		t.Fatalf("expected 1 forwarded global telemetry call, got %d", gotTel)
	}

	// Both surfaces install getQuotaStatus -> 409 AMBIGUOUS_SURFACE!
	wAmbig := f.do("GET", "/ap/baic-ap/v1beta/projects/proj/locations/global:fetchQuotaStatus", "")
	if wAmbig.Code != 409 || !strings.Contains(wAmbig.Body.String(), "ABORTED") {
		t.Fatalf("expected 409 ABORTED on ambiguous control surface, got %d %s", wAmbig.Code, wAmbig.Body.String())
	}
}
