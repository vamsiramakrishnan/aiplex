package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type ws2ObservedReq struct {
	Path      string
	RawQuery  string
	UserAgent string
	RawBody   string
	Body      map[string]any
}

func ws2RecordReq(t *testing.T, mu *sync.Mutex, dst *[]ws2ObservedReq, r *http.Request) {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read upstream body: %v", err)
		return
	}
	var parsed map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &parsed)
	}
	mu.Lock()
	*dst = append(*dst, ws2ObservedReq{
		Path:      r.URL.Path,
		RawQuery:  r.URL.RawQuery,
		UserAgent: r.Header.Get("User-Agent"),
		RawBody:   string(raw),
		Body:      parsed,
	})
	mu.Unlock()
}

func ws2MustPutRole(t *testing.T, store *registry.MemoryStore, rb *models.RoleBinding) {
	t.Helper()
	if err := store.PutRoleBinding(context.Background(), rb); err != nil {
		t.Fatal(err)
	}
}

func ws2MustPutResource(t *testing.T, store resources.Store, kind, id string, spec any) {
	t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: kind, ID: id, Spec: raw}, 0); err != nil {
		t.Fatal(err)
	}
}

func ws2MustValidateAndPutAP(t *testing.T, h *ConnectedHandler, store resources.Store, ap AccessPoint) {
	t.Helper()
	raw, err := json.Marshal(ap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.validateAccessPoint(context.Background(), "tenant", ap.ID, raw); err != nil {
		t.Fatalf("validateAccessPoint(%s): %v", ap.ID, err)
	}
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: AccessPointKind, ID: ap.ID, Spec: raw}, 0); err != nil {
		t.Fatal(err)
	}
}

func ws2PutBudget(t *testing.T, router http.Handler, adminTok string, b budgets.Budget) {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "/api/v1/budgets/"+b.ID, strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer "+adminTok)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT budget %s: %d %s", b.ID, rec.Code, rec.Body.String())
	}
}

func ws2BudgetSpent(t *testing.T, router http.Handler, adminTok, budgetID string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/budgets/"+budgetID+"/status", nil)
	req.Header.Set("Authorization", "Bearer "+adminTok)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET budget %s status: %d %s", budgetID, rec.Code, rec.Body.String())
	}
	var status struct {
		Spent   string `json:"spent"`
		Windows []struct {
			Spent string `json:"spent"`
		} `json:"windows"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode budget status %s: %v", budgetID, err)
	}
	if status.Spent != "" {
		return status.Spent
	}
	if len(status.Windows) > 0 {
		return status.Windows[0].Spent
	}
	return ""
}

func TestRoutedBAICToVertexQuotaDeniedFallbackWithHooks(t *testing.T) {
	for _, scenario := range []string{"existing", "local exhaustion", "provider 429", "unapproved fallback", "missing cap"} {
		t.Run(scenario, func(t *testing.T) { testBAICToVertex(t, scenario) })
	}
}

func testBAICToVertex(t *testing.T, scenario string) {
	t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
	now := time.Now().UTC().Truncate(time.Hour)

	var (
		mu          sync.Mutex
		baicCalls   []ws2ObservedReq
		vertexCalls []ws2ObservedReq
	)
	baicUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws2RecordReq(t, &mu, &baicCalls, r)
		if scenario == "provider 429" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(429)
			_, _ = io.WriteString(w, `{"error":{"code":429,"message":"provider limit","status":"RESOURCE_EXHAUSTED"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"baic secret AKIAIOSFODNN7EXAMPLE"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4,"totalTokenCount":14}}}`)
	}))
	defer baicUp.Close()

	vertexUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws2RecordReq(t, &mu, &vertexCalls, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"vertex secret AKIAIOSFODNN7EXAMPLE"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4,"totalTokenCount":14}}`)
	}))
	defer vertexUp.Close()

	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()
	jwtAdmin := testSignedJWT("admin")
	jwtAlice := testSignedJWT("alice")
	jwtBob := testSignedJWT("bob")
	ws2MustPutRole(t, iamStore, &models.RoleBinding{
		ID:     "admins",
		Group:  "admins",
		Role:   models.RoleAdmin,
		Scopes: []string{"aiplex:quota:*", "llm:surface:baic-1p:*", "llm:surface:vertex-paygo:*", "llm:model:gemini-3.8-flash-low", "llm:model:gemini-2.5-flash"},
	})
	ws2MustPutRole(t, iamStore, &models.RoleBinding{
		ID:     "both-devs",
		Group:  "both-devs",
		Role:   models.RoleViewer,
		Scopes: []string{"llm:surface:baic-1p:*", "llm:surface:vertex-paygo:*", "llm:model:gemini-3.8-flash-low", "llm:model:gemini-2.5-flash"},
	})
	ws2MustPutRole(t, iamStore, &models.RoleBinding{
		ID:     "baic-only-devs",
		Group:  "baic-only-devs",
		Role:   models.RoleViewer,
		Scopes: []string{"llm:surface:baic-1p:*", "llm:model:gemini-3.8-flash-low"},
	})
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: func() time.Time { return now },
			users: map[string]struct {
				sub    string
				groups []any
			}{
				jwtAdmin: {sub: "admin", groups: []any{"admins", "eng"}},
				jwtAlice: {sub: "alice", groups: []any{"both-devs", "eng"}},
				jwtBob:   {sub: "bob", groups: []any{"baic-only-devs", "eng"}},
			},
		},
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})

	allowed := []string{baicUp.URL, vertexUp.URL}
	rt, err := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: allowed, AllowLoopback: true},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: allowed}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "ws2-policy",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 16}},
	}
	var guard *BAICSpendPolicy
	if scenario != "existing" {
		guard = &BAICSpendPolicy{Mode: "included_only", FallbackBudgetID: "paid"}
		if scenario == "unapproved fallback" {
			guard.FallbackBudgetID = ""
		}
		policy.Meters["usd"] = quotaplex.Meter{ID: "usd", Unit: "money", Currency: "USD", Scale: 6}
		policy.PriceBooks = []quotaplex.PriceBook{{ID: "paygo", Revision: 1, Match: quotaplex.Match{ResourceID: "vertex-paygo"}, Prices: []quotaplex.UnitPrice{{MeterID: "requests", MoneyMeterID: "usd", Numerator: 10000, Denominator: 1}}}}
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		MaxMembershipAge: 5 * time.Minute,
		Tenants:          []QuotaTenantConfig{{Policy: policy, Activate: true, BusinessAICode: guard}},
		Bindings: []QuotaBinding{
			{
				ID: "baic-gen", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-1p",
				OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
				BillingAccount: "ge-prod", Region: "us", Model: "gemini-3.8-flash-low", ModelVersion: "gemini-3.8-flash-low",
				Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"},
			},
			{
				ID: "vertex-gen", TenantID: "tenant", Plane: "llmplex", ResourceID: "vertex-paygo",
				OperationID: "models.generateContent", Provider: "google",
				BillingAccount: "paygo-proj", Region: "us-central1", Model: "gemini-2.5-flash", ModelVersion: "gemini-2.5-flash",
				Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"},
			},
		},
	}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	h.clock = func() time.Time { return now }
	h.AttachBudgets()
	h.budgetCache().Now = func() time.Time { return now }
	ledgerRecords := attachLedger(t, h)

	baicOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	vertexOps, err := modelapi.SelectOperations("models.generateContent", "models.streamGenerateContent")
	if err != nil {
		t.Fatal(err)
	}
	ws2MustPutResource(t, resStore, "model-surface", "baic-1p", ModelConnection{
		Surface: modelapi.Surface{
			ID: "baic-1p", Protocol: modelapi.ProtocolBusinessAICode, Origin: baicUp.URL, APIVersion: "v1beta",
			Project: "ge-prod", Location: "us", Models: []string{"gemini-3.8-flash-low"}, Operations: baicOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier", BillingMode: modelapi.BusinessAICodeBillingModeIncludedPool},
		},
		IdentityRef: "host",
	})
	ws2MustPutResource(t, resStore, "model-surface", "vertex-paygo", ModelConnection{
		Surface: modelapi.Surface{
			ID: "vertex-paygo", Protocol: clientplex.GenAI, Origin: vertexUp.URL, APIVersion: "v1beta1",
			Project: "paygo-proj", Location: "us-central1", Publisher: "google",
			Models: []string{"gemini-2.5-flash"}, Operations: vertexOps,
		},
		IdentityRef: "host",
	})
	ws2MustValidateAndPutAP(t, h, resStore, AccessPoint{
		ID:          "agy",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{{
			Name: "workhorse",
			Backends: []routing.Backend{
				{SurfaceRef: "baic-1p", NativeModel: "gemini-3.8-flash-low", Priority: 1},
				{SurfaceRef: "vertex-paygo", NativeModel: "gemini-2.5-flash", Priority: 2},
			},
			Routing: &routing.Routing{
				Strategy: routing.StrategyPriority,
				Retry:    &routing.Retry{MaxAttempts: 1},
				Fallback: &routing.Fallback{OnQuotaDenied: routing.QuotaDeniedNextBackend, OnRateLimited: routing.RateLimitedNextBackend},
			},
		}},
	})

	putHookPolicy(t, resStore, `{
		"id":"ws2-hooks",
		"scope":{"kind":"tenant"},
		"hooks":[
			{"id":"req-email","type":"redact","phases":["request"],"redact":{"rules":[{"id":"email","builtin":"email","action":"mask"}]}},
			{"id":"resp-secret","type":"redact","phases":["response"],"redact":{"rules":[{"id":"aws","builtin":"aws_access_key_id","action":"mask"}]}}
		]
	}`)

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)
	router.Route("/api/v1", func(r chi.Router) {
		r.Use(RequireIdentity(false))
		h.MountBudgets(r)
	})

	groupRef := quotaplex.GroupRef{Source: auth.MembershipSource(apIssuer, "people"), ID: "eng"}
	ws2PutBudget(t, router, jwtAdmin, budgets.Budget{
		ID:      "baic-surface-cap",
		Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
		Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: now.Add(-time.Hour).Format(time.RFC3339)},
		Members: budgets.Members{Groups: []quotaplex.GroupRef{groupRef}, Surfaces: []string{"baic-1p"}},
	})
	ws2PutBudget(t, router, jwtAdmin, budgets.Budget{
		ID:      "vertex-surface-cap",
		Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "2"},
		Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: now.Add(-time.Hour).Format(time.RFC3339)},
		Members: budgets.Members{Groups: []quotaplex.GroupRef{groupRef}, Surfaces: []string{"vertex-paygo"}},
	})

	if guard != nil && scenario != "missing cap" {
		ws2PutBudget(t, router, jwtAdmin, budgets.Budget{
			ID: "paid", Limit: budgets.Limit{Unit: "cost", Currency: "USD", Amount: "0.01"}, MeteringBasis: "gross",
			Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: now.Add(-time.Hour).Format(time.RFC3339)},
			Members: budgets.Members{Groups: []quotaplex.GroupRef{groupRef}, Surfaces: []string{"vertex-paygo"}},
		})
	}
	doGen := func(tok, ua, text string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":%q}]}]}`, text)
		req := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/workhorse:generateContent", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	upstreamCounts := func() (int, int) {
		mu.Lock()
		defer mu.Unlock()
		return len(baicCalls), len(vertexCalls)
	}

	// Request 1: hits baic-1p, passes User-Agent, pins userTier, rewrites experience, masks PII once, redacts response.
	w1 := doGen(jwtAlice, "antigravity-client/1.0", "mail alice@example.com")
	if scenario == "provider 429" {
		if primary, secondary := upstreamCounts(); w1.Code != 200 || primary != 1 || secondary != 1 {
			t.Fatalf("provider fallback: status=%d primary=%d secondary=%d body=%s", w1.Code, primary, secondary, w1.Body.String())
		}
		w2 := doGen(jwtAlice, "antigravity-client/1.0", "again")
		if _, secondary := upstreamCounts(); w2.Code != 429 || secondary != 1 {
			t.Fatalf("fallback cap not enforced: %d %s", w2.Code, w2.Body.String())
		}
		return
	}
	if w1.Code != http.StatusOK {
		t.Fatalf("request 1 status=%d body=%s", w1.Code, w1.Body.String())
	}
	if strings.Contains(w1.Body.String(), "AKIAIOSFODNN7EXAMPLE") || !strings.Contains(w1.Body.String(), "[AWS_ACCESS_KEY_ID]") {
		t.Fatalf("request 1 response not redacted: %s", w1.Body.String())
	}
	mu.Lock()
	if len(baicCalls) != 1 || len(vertexCalls) != 0 {
		mu.Unlock()
		t.Fatalf("request 1 upstream counts baic=%d vertex=%d", len(baicCalls), len(vertexCalls))
	}
	b1 := baicCalls[0]
	mu.Unlock()
	if b1.UserAgent != "antigravity-client/1.0" {
		t.Fatalf("User-Agent not passed through: %q", b1.UserAgent)
	}
	if aicode, _ := b1.Body["aicode"].(map[string]any); aicode["experience"] != "gemini-3.8-flash-low" {
		t.Fatalf("expected aliased experience gemini-3.8-flash-low, got %+v", b1.Body["aicode"])
	}
	if ent, _ := b1.Body["entitlement"].(map[string]any); ent["userTier"] != "gcp-ge-standard-tier" {
		t.Fatalf("expected pinned userTier gcp-ge-standard-tier, got %+v", b1.Body["entitlement"])
	}
	if strings.Contains(b1.RawBody, "alice@example.com") || !strings.Contains(b1.RawBody, "[EMAIL]") {
		t.Fatalf("request 1 PII not masked before baic-1p: %s", b1.RawBody)
	}

	// Request 2: baic-1p fails QuotaPlex (1/1 used) -> fails over to vertex-paygo without body_mismatch.
	w2 := doGen(jwtAlice, "antigravity-client/1.0", "mail alice@example.com")
	if scenario == "unapproved fallback" || scenario == "missing cap" {
		if _, secondary := upstreamCounts(); w2.Code < 400 || secondary != 0 {
			t.Fatalf("unfunded alternate called: %d %s", w2.Code, w2.Body.String())
		}
		return
	}
	if w2.Code != http.StatusOK {
		t.Fatalf("request 2 failover status=%d err=%q body=%s", w2.Code, w2.Header().Get(errorcode.Header), w2.Body.String())
	}
	for _, name := range []string{errorcode.Header, "Retry-After", "X-Should-Retry", "X-Aiplex-Budget-ID", "X-Aiplex-Top-Up-URL", "X-Aiplex-Remaining", "X-Aiplex-Reservation"} {
		if value := w2.Header().Get(name); value != "" {
			t.Errorf("success inherited %s=%q from refused primary", name, value)
		}
	}
	if strings.Contains(w2.Body.String(), "AKIAIOSFODNN7EXAMPLE") || !strings.Contains(w2.Body.String(), "[AWS_ACCESS_KEY_ID]") {
		t.Fatalf("request 2 response not redacted: %s", w2.Body.String())
	}
	mu.Lock()
	if len(baicCalls) != 1 || len(vertexCalls) != 1 {
		mu.Unlock()
		t.Fatalf("request 2 upstream counts baic=%d vertex=%d", len(baicCalls), len(vertexCalls))
	}
	v1 := vertexCalls[0]
	mu.Unlock()
	if _, hasAICode := v1.Body["aicode"]; hasAICode {
		t.Fatalf("vertex received BAIC aicode field: %s", v1.RawBody)
	}
	if _, hasEnt := v1.Body["entitlement"]; hasEnt {
		t.Fatalf("vertex received BAIC entitlement field: %s", v1.RawBody)
	}
	if strings.Contains(v1.RawBody, "alice@example.com") || !strings.Contains(v1.RawBody, "[EMAIL]") {
		t.Fatalf("request 2 PII not masked on vertex fallback: %s", v1.RawBody)
	}
	if gotSpent := ws2BudgetSpent(t, router, jwtAdmin, "vertex-surface-cap"); gotSpent != "1" {
		t.Fatalf("expected vertex-surface-cap spent=1, got %q", gotSpent)
	}

	// Request 3: Bob lacks grant for vertex-paygo -> baic-1p quota exhausted, vertex-paygo refused without grant bypass.
	w3 := doGen(jwtBob, "antigravity-client/1.0", "mail bob@example.com")
	if w3.Code != http.StatusTooManyRequests || w3.Header().Get(errorcode.Header) != "QUOTA_BUDGET_EXHAUSTED" {
		t.Fatalf("request 3 expected 429 QUOTA_BUDGET_EXHAUSTED without grant bypass, got %d code=%q body=%s", w3.Code, w3.Header().Get(errorcode.Header), w3.Body.String())
	}
	if strings.Contains(w3.Body.String(), "vertex-paygo") || strings.Contains(w3.Body.String(), "gemini-2.5-flash") {
		t.Fatalf("request 3 leaked ungranted secondary backend details: %s", w3.Body.String())
	}
	mu.Lock()
	if len(vertexCalls) != 1 {
		mu.Unlock()
		t.Fatalf("ungranted secondary backend was called (%d calls)", len(vertexCalls))
	}
	mu.Unlock()

	recs := ledgerRecords()
	for i, j := 0, len(recs)-1; i < j; i, j = i+1, j-1 {
		recs[i], recs[j] = recs[j], recs[i]
	}
	if len(recs) != 3 {
		t.Fatalf("expected 3 ledger records, got %d", len(recs))
	}
	if got := outcomes(recs[0]); got != "baic-1p:ok" {
		t.Fatalf("record 1 attempts=%q, want baic-1p:ok", got)
	}
	if got := outcomes(recs[1]); got != "baic-1p:quota_denied,vertex-paygo:ok" {
		t.Fatalf("record 2 attempts=%q, want baic-1p:quota_denied,vertex-paygo:ok", got)
	}
	if got := outcomes(recs[2]); got != "baic-1p:quota_denied,vertex-paygo:not_granted" {
		t.Fatalf("record 3 attempts=%q, want baic-1p:quota_denied,vertex-paygo:not_granted", got)
	}
	if recs[1].Hooks == nil || len(recs[1].Hooks.Results) != 2 || recs[1].Hooks.Results[0].Phase != hooks.PhaseRequest || recs[1].Hooks.Results[1].Phase != hooks.PhaseResponse {
		t.Fatalf("request 2 hooks did not run request once + response once: %+v", recs[1].Hooks)
	}
	if scenario == "local exhaustion" {
		w4 := doGen(jwtAlice, "antigravity-client/1.0", "again")
		if primary, secondary := upstreamCounts(); w4.Code != 429 || secondary != 1 || primary != 1 {
			t.Fatalf("paid cap failed: %d %s", w4.Code, w4.Body.String())
		}
	}
}

func TestRoutedBAICToBridgedAnthropicFallbackWithResponseHooks(t *testing.T) {
	t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
	now := time.Now().UTC().Truncate(time.Hour)

	var (
		mu        sync.Mutex
		baicCalls []ws2ObservedReq
		anthCalls []ws2ObservedReq
	)
	baicUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws2RecordReq(t, &mu, &baicCalls, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"baic ok"}]}}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}}`)
	}))
	defer baicUp.Close()

	anthUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws2RecordReq(t, &mu, &anthCalls, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"anthropic leak AKIAIOSFODNN7EXAMPLE"}],"stop_reason":"end_turn","usage":{"input_tokens":8,"output_tokens":4}}`)
	}))
	defer anthUp.Close()

	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()
	jwtAdmin := testSignedJWT("admin")
	jwtAlice := testSignedJWT("alice")
	ws2MustPutRole(t, iamStore, &models.RoleBinding{
		ID:     "admins",
		Group:  "admins",
		Role:   models.RoleAdmin,
		Scopes: []string{"aiplex:quota:*", "llm:surface:baic-1p:*", "llm:surface:anth:*", "llm:model:gemini-3.8-flash-low", "llm:model:claude-sonnet-4-6"},
	})
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: func() time.Time { return now },
			users: map[string]struct {
				sub    string
				groups []any
			}{
				jwtAdmin: {sub: "admin", groups: []any{"admins"}},
				jwtAlice: {sub: "alice", groups: []any{"admins"}},
			},
		},
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})

	allowed := []string{baicUp.URL, anthUp.URL}
	rt, err := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: allowed, AllowLoopback: true},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: allowed}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "ws2-anth-policy",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 16}},
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		MaxMembershipAge: 5 * time.Minute,
		Tenants:          []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{
			{
				ID: "baic-gen", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-1p",
				OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
				BillingAccount: "ge-prod", Region: "us", Model: "gemini-3.8-flash-low", ModelVersion: "gemini-3.8-flash-low",
				Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"},
			},
			{
				ID: "anth-msg", TenantID: "tenant", Plane: "llmplex", ResourceID: "anth",
				OperationID: "anthropic.messages", Provider: modelapi.ProviderAnthropic,
				Model: "claude-sonnet-4-6", ModelVersion: "claude-sonnet-4-6",
				Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"},
			},
		},
	}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	h.clock = func() time.Time { return now }
	h.AttachBudgets()
	h.budgetCache().Now = func() time.Time { return now }
	installProviderCredentials(t, h)
	ledgerRecords := attachLedger(t, h)

	baicOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	ws2MustPutResource(t, resStore, "model-surface", "baic-1p", ModelConnection{
		Surface: modelapi.Surface{
			ID: "baic-1p", Protocol: modelapi.ProtocolBusinessAICode, Origin: baicUp.URL, APIVersion: "v1beta",
			Project: "ge-prod", Location: "us", Models: []string{"gemini-3.8-flash-low"}, Operations: baicOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
		},
		IdentityRef: "host",
	})
	anthConn := providerConnection(t, anthUp.URL, modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"}, clientplex.Messages, anthropicRef, "anthropic.messages")
	anthConn.Surface.ID = "anth"
	anthConn.Surface.Models = []string{"claude-sonnet-4-6"}
	putProviderSurface(t, resStore, anthConn)

	ws2MustValidateAndPutAP(t, h, resStore, AccessPoint{
		ID:          "agy",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{{
			Name: "workhorse",
			Backends: []routing.Backend{
				{SurfaceRef: "baic-1p", NativeModel: "gemini-3.8-flash-low", Priority: 1},
				{SurfaceRef: "anth", NativeModel: "claude-sonnet-4-6", Bridge: bridge.GenAIToAnthropic, Priority: 2},
			},
			Routing: &routing.Routing{
				Strategy: routing.StrategyPriority,
				Retry:    &routing.Retry{MaxAttempts: 1},
				Fallback: &routing.Fallback{OnQuotaDenied: routing.QuotaDeniedNextBackend},
			},
		}},
	})

	putHookPolicy(t, resStore, `{
		"id":"ws2-anth-hooks",
		"scope":{"kind":"tenant"},
		"hooks":[
			{"id":"req-email","type":"redact","phases":["request"],"redact":{"rules":[{"id":"email","builtin":"email","action":"mask"}]}},
			{"id":"resp-secret","type":"redact","phases":["response"],"redact":{"rules":[{"id":"aws","builtin":"aws_access_key_id","action":"mask"}]}}
		]
	}`)

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)
	router.Route("/api/v1", func(r chi.Router) {
		r.Use(RequireIdentity(false))
		h.MountBudgets(r)
	})

	ws2PutBudget(t, router, jwtAdmin, budgets.Budget{
		ID:      "baic-cap",
		Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
		Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: now.Add(-time.Hour).Format(time.RFC3339)},
		Members: budgets.Members{Principals: []string{auth.CanonicalPrincipalID(apIssuer, "people", "alice")}, Surfaces: []string{"baic-1p"}},
	})

	call := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/workhorse:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"mail alice@example.com"}]}]}`))
		req.Header.Set("Authorization", "Bearer "+jwtAlice)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// Warm call exhausts baic-1p (1/1).
	if w1 := call(); w1.Code != http.StatusOK {
		t.Fatalf("warm baic call failed: %d %s", w1.Code, w1.Body.String())
	}
	// Second call fails QuotaPlex on baic-1p -> falls over to bridged anthropic.
	w2 := call()
	if w2.Code != http.StatusOK {
		t.Fatalf("failover to bridged anthropic failed: %d err=%q body=%s", w2.Code, w2.Header().Get(errorcode.Header), w2.Body.String())
	}
	if strings.Contains(w2.Body.String(), "AKIAIOSFODNN7EXAMPLE") || !strings.Contains(w2.Body.String(), "[AWS_ACCESS_KEY_ID]") {
		t.Fatalf("bridged anthropic response was not redacted using FormatAnthropicMessages: %s", w2.Body.String())
	}
	if !strings.Contains(w2.Body.String(), `"candidates"`) || !strings.Contains(w2.Body.String(), "anthropic leak [AWS_ACCESS_KEY_ID]") {
		t.Fatalf("bridged response not in google-genai JSON shape: %s", w2.Body.String())
	}
	mu.Lock()
	if len(anthCalls) != 1 || strings.Contains(anthCalls[0].RawBody, "alice@example.com") || !strings.Contains(anthCalls[0].RawBody, "[EMAIL]") {
		mu.Unlock()
		t.Fatalf("anthropic did not receive masked request once: %+v", anthCalls)
	}
	mu.Unlock()

	recs := ledgerRecords()
	for i, j := 0, len(recs)-1; i < j; i, j = i+1, j-1 {
		recs[i], recs[j] = recs[j], recs[i]
	}
	if len(recs) != 2 || outcomes(recs[1]) != "baic-1p:quota_denied,anth:ok" {
		t.Fatalf("unexpected ledger attempts: %+v", recs)
	}
	if recs[1].Hooks == nil || recs[1].Hooks.Decision != usageledger.HookTransform || len(recs[1].Hooks.Results) != 2 {
		t.Fatalf("unexpected hook results on failover record: %+v", recs[1].Hooks)
	}
}

func TestRoutedStreamingNoFailoverAfterFirstByte(t *testing.T) {
	t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
	now := time.Now().UTC().Truncate(time.Hour)

	var baicCount, vertexCount atomic.Int64
	baicUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		baicCount.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"first chunk\"}]}}]}\n\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		if hijacker, ok := w.(http.Hijacker); ok {
			if conn, bw, err := hijacker.Hijack(); err == nil {
				_ = bw.Flush()
				_ = conn.Close()
			}
		}
	}))
	defer baicUp.Close()

	vertexUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vertexCount.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"should not run\"}]}}]}\n\n")
	}))
	defer vertexUp.Close()

	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()
	jwtAlice := testSignedJWT("alice")
	ws2MustPutRole(t, iamStore, &models.RoleBinding{
		ID:     "devs",
		Group:  "devs",
		Role:   models.RoleViewer,
		Scopes: []string{"llm:surface:baic-1p:*", "llm:surface:vertex-paygo:*", "llm:model:gemini-3.8-flash-low", "llm:model:gemini-2.5-flash"},
	})
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: func() time.Time { return now },
			users: map[string]struct {
				sub    string
				groups []any
			}{
				jwtAlice: {sub: "alice", groups: []any{"devs"}},
			},
		},
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})

	allowed := []string{baicUp.URL, vertexUp.URL}
	rt, err := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: allowed, AllowLoopback: true},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: allowed}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.ResolveAccess = validator.SyncUserScopes

	baicOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	vertexOps, err := modelapi.SelectOperations("models.generateContent", "models.streamGenerateContent")
	if err != nil {
		t.Fatal(err)
	}
	ws2MustPutResource(t, resStore, "model-surface", "baic-1p", ModelConnection{
		Surface: modelapi.Surface{
			ID: "baic-1p", Protocol: modelapi.ProtocolBusinessAICode, Origin: baicUp.URL, APIVersion: "v1beta",
			Project: "ge-prod", Location: "us", Models: []string{"gemini-3.8-flash-low"}, Operations: baicOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
		},
		IdentityRef: "host",
	})
	ws2MustPutResource(t, resStore, "model-surface", "vertex-paygo", ModelConnection{
		Surface: modelapi.Surface{
			ID: "vertex-paygo", Protocol: clientplex.GenAI, Origin: vertexUp.URL, APIVersion: "v1beta1",
			Project: "paygo-proj", Location: "us-central1", Publisher: "google",
			Models: []string{"gemini-2.5-flash"}, Operations: vertexOps,
		},
		IdentityRef: "host",
	})
	ws2MustValidateAndPutAP(t, h, resStore, AccessPoint{
		ID:          "agy",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{{
			Name: "workhorse",
			Backends: []routing.Backend{
				{SurfaceRef: "baic-1p", NativeModel: "gemini-3.8-flash-low", Priority: 1},
				{SurfaceRef: "vertex-paygo", NativeModel: "gemini-2.5-flash", Priority: 2},
			},
			Routing: &routing.Routing{
				Strategy: routing.StrategyPriority,
				Retry:    &routing.Retry{MaxAttempts: 2, BaseBackoffMS: 1, MaxBackoffMS: 2, On: []string{"connect_error", "unavailable", "bad_gateway"}},
				Fallback: &routing.Fallback{On: []string{"connect_error", "unavailable", "bad_gateway", "rate_limited", "overloaded"}},
			},
		}},
	})

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)

	req := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/workhorse:streamGenerateContent?alt=sse", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"stream"}]}]}`))
	req.Header.Set("Authorization", "Bearer "+jwtAlice)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "first chunk") {
		t.Fatalf("expected committed 200 with first SSE chunk, got %d %s", rec.Code, rec.Body.String())
	}
	if baicCount.Load() != 1 {
		t.Fatalf("expected 1 request to primary baic-1p (no retry after committed byte), got %d", baicCount.Load())
	}
	if vertexCount.Load() != 0 {
		t.Fatalf("expected 0 requests to secondary vertex-paygo after committed byte, got %d", vertexCount.Load())
	}
}

func TestQuotaBudgetExhaustedProtocolNativeNonRetryable429(t *testing.T) {
	t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDEXAMPLEOPERATOR")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "operator-secret-access-key")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_CONFIG_FILE", "/nonexistent")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/nonexistent")
	now := time.Now().UTC().Truncate(time.Hour)

	var upstreamHits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer up.Close()

	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()
	jwtAdmin := testSignedJWT("admin")
	jwtAlice := testSignedJWT("alice")
	ws2MustPutRole(t, iamStore, &models.RoleBinding{
		ID:    "admins",
		Group: "admins",
		Role:  models.RoleAdmin,
		Scopes: []string{
			"aiplex:quota:*",
			"llm:surface:genai-s:*",
			"llm:surface:baic-s:*",
			"llm:surface:oai-s:*",
			"llm:surface:anth-s:*",
			"llm:surface:bedrock-s:*",
			"llm:model:m-genai",
			"llm:model:m-baic",
			"llm:model:m-oai",
			"llm:model:m-anth",
			"llm:model:m-bedrock",
		},
	})
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: func() time.Time { return now },
			users: map[string]struct {
				sub    string
				groups []any
			}{
				jwtAdmin: {sub: "admin", groups: []any{"admins"}},
				jwtAlice: {sub: "alice", groups: []any{"admins"}},
			},
		},
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})

	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
		Identities: []connections.Identity{
			{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{up.URL}},
			{ID: "aws", TenantID: "tenant", Type: "aws-default", AllowedOrigins: []string{up.URL}},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "ws2-429-policy",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 16}},
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		MaxMembershipAge: 5 * time.Minute,
		Tenants:          []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{
			{ID: "b-genai", TenantID: "tenant", Plane: "llmplex", ResourceID: "genai-s", OperationID: "models.generateContent", Provider: "google", BillingAccount: "p", Region: "us-central1", Model: "m-genai", ModelVersion: "m-genai", Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"}},
			{ID: "b-baic", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-s", OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode, BillingAccount: "p", Region: "us", Model: "m-baic", ModelVersion: "m-baic", Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"}},
			{ID: "b-oai", TenantID: "tenant", Plane: "llmplex", ResourceID: "oai-s", OperationID: "openai.v1.chat-completions", Provider: modelapi.ProviderOpenAI, Model: "m-oai", ModelVersion: "m-oai", Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"}},
			{ID: "b-anth", TenantID: "tenant", Plane: "llmplex", ResourceID: "anth-s", OperationID: "anthropic.messages", Provider: modelapi.ProviderAnthropic, Model: "m-anth", ModelVersion: "m-anth", Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"}},
			{ID: "b-bedrock", TenantID: "tenant", Plane: "llmplex", ResourceID: "bedrock-s", OperationID: "bedrock.converse", Provider: modelapi.ProviderBedrock, Region: "us-east-1", Model: "m-bedrock", ModelVersion: "m-bedrock", Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"}},
		},
	}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	h.clock = func() time.Time { return now }
	h.AttachBudgets()
	h.budgetCache().Now = func() time.Time { return now }
	installProviderCredentials(t, h)

	genaiOps, err := modelapi.SelectOperations("models.generateContent")
	if err != nil {
		t.Fatal(err)
	}
	baicOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	ws2MustPutResource(t, resStore, "model-surface", "genai-s", ModelConnection{
		Surface:     modelapi.Surface{ID: "genai-s", Protocol: clientplex.GenAI, Origin: up.URL, APIVersion: "v1beta1", Project: "p", Location: "us-central1", Publisher: "google", Models: []string{"m-genai"}, Operations: genaiOps},
		IdentityRef: "host",
	})
	ws2MustPutResource(t, resStore, "model-surface", "baic-s", ModelConnection{
		Surface:     modelapi.Surface{ID: "baic-s", Protocol: modelapi.ProtocolBusinessAICode, Origin: up.URL, APIVersion: "v1beta", Project: "p", Location: "us", Models: []string{"m-baic"}, Operations: baicOps, BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"}},
		IdentityRef: "host",
	})
	oaiConn := providerConnection(t, up.URL, modelapi.Provider{ID: modelapi.ProviderOpenAI}, clientplex.OpenAIChat, bearerRef, "openai.v1.chat-completions")
	oaiConn.Surface.ID, oaiConn.Surface.Models = "oai-s", []string{"m-oai"}
	putProviderSurface(t, resStore, oaiConn)

	anthConn := providerConnection(t, up.URL, modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"}, clientplex.Messages, anthropicRef, "anthropic.messages")
	anthConn.Surface.ID, anthConn.Surface.Models = "anth-s", []string{"m-anth"}
	putProviderSurface(t, resStore, anthConn)

	bedrockConn := providerConnection(t, up.URL, modelapi.Provider{ID: modelapi.ProviderBedrock, Region: "us-east-1"}, modelapi.ProtocolBedrockConverse, nil, "bedrock.converse")
	bedrockConn.Surface.ID, bedrockConn.Surface.Models, bedrockConn.IdentityRef = "bedrock-s", []string{"m-bedrock"}, "aws"
	putProviderSurface(t, resStore, bedrockConn)

	ws2MustValidateAndPutAP(t, h, resStore, AccessPoint{
		ID:          "ap429",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{
			{Name: "m-genai", SurfaceRef: "genai-s", NativeModel: "m-genai"},
			{Name: "m-baic", SurfaceRef: "baic-s", NativeModel: "m-baic"},
			{Name: "m-oai", SurfaceRef: "oai-s", NativeModel: "m-oai"},
			{Name: "m-anth", SurfaceRef: "anth-s", NativeModel: "m-anth"},
			{Name: "m-bedrock", SurfaceRef: "bedrock-s", NativeModel: "m-bedrock"},
		},
	})

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)
	router.Route("/api/v1", func(r chi.Router) {
		r.Use(RequireIdentity(false))
		h.MountBudgets(r)
	})

	// Shared principal budget of 1 request, consumed once on m-genai so all 5 wires hit QUOTA_BUDGET_EXHAUSTED.
	ws2PutBudget(t, router, jwtAdmin, budgets.Budget{
		ID:      "exhaust-cap",
		Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
		Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: now.Add(-time.Hour).Format(time.RFC3339)},
		Members: budgets.Members{Principals: []string{auth.CanonicalPrincipalID(apIssuer, "people", "alice")}},
	})

	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+jwtAlice)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	if w := post("/ap/ap429/v1beta/models/m-genai:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`); w.Code != http.StatusOK {
		t.Fatalf("warm call failed: %d %s", w.Code, w.Body.String())
	}

	wires := []struct {
		name  string
		path  string
		body  string
		check func(t *testing.T, rec *httptest.ResponseRecorder, doc map[string]any)
	}{
		{
			name: WireGenAI,
			path: "/ap/ap429/v1beta/models/m-genai:generateContent",
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			check: func(t *testing.T, _ *httptest.ResponseRecorder, doc map[string]any) {
				ws2AssertGoogleNonRetryable429(t, doc)
			},
		},
		{
			name: WireBusinessAICode,
			path: "/ap/ap429/v1beta/projects/p/locations/us:generateContent",
			body: `{"aicode":{"experience":"m-baic"},"entitlement":{"userTier":"gcp-ge-standard-tier"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			check: func(t *testing.T, _ *httptest.ResponseRecorder, doc map[string]any) {
				ws2AssertGoogleNonRetryable429(t, doc)
			},
		},
		{
			name: WireOpenAIChat,
			path: "/ap/ap429/v1/chat/completions",
			body: `{"model":"m-oai","messages":[{"role":"user","content":"hi"}]}`,
			check: func(t *testing.T, _ *httptest.ResponseRecorder, doc map[string]any) {
				errObj, _ := doc["error"].(map[string]any)
				if errObj["type"] != "insufficient_quota" || errObj["code"] != "insufficient_quota" || errObj["message"] == "" {
					t.Fatalf("openai body mismatch: %+v", doc)
				}
			},
		},
		{
			name: WireAnthropic,
			path: "/ap/ap429/v1/messages",
			body: `{"model":"m-anth","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
			check: func(t *testing.T, _ *httptest.ResponseRecorder, doc map[string]any) {
				errObj, _ := doc["error"].(map[string]any)
				if doc["type"] != "error" || errObj["type"] != "rate_limit_error" || errObj["code"] != "quota_budget_exhausted" {
					t.Fatalf("anthropic body mismatch: %+v", doc)
				}
			},
		},
		{
			name: WireBedrockConverse,
			path: "/ap/ap429/model/m-bedrock/converse",
			body: `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`,
			check: func(t *testing.T, rec *httptest.ResponseRecorder, doc map[string]any) {
				if got := rec.Header().Get("X-Amzn-ErrorType"); got != "ServiceQuotaExceededException" {
					t.Fatalf("bedrock X-Amzn-ErrorType=%q, want ServiceQuotaExceededException", got)
				}
				if doc["code"] != "quota_budget_exhausted" || doc["message"] == "" {
					t.Fatalf("bedrock body mismatch: %+v", doc)
				}
			},
		},
	}

	for _, tc := range wires {
		t.Run(tc.name, func(t *testing.T) {
			rec := post(tc.path, tc.body)
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if rec.Header().Get("Retry-After") == "" {
				t.Fatalf("expected Retry-After header, got %v", rec.Header())
			}
			if rec.Header().Get("X-Aiplex-Reservation") != "1 requests" || rec.Header().Get("X-Aiplex-Remaining") != "0 requests" {
				t.Fatalf("budget denial lost admission amounts: %v", rec.Header())
			}
			if got := rec.Header().Get(errorcode.Header); got != "QUOTA_BUDGET_EXHAUSTED" {
				t.Fatalf("%s=%q, want QUOTA_BUDGET_EXHAUSTED", errorcode.Header, got)
			}
			if got := rec.Header().Get("X-Should-Retry"); got != "false" {
				t.Fatalf("X-Should-Retry=%q, want false", got)
			}
			var doc map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
				t.Fatalf("unmarshal 429 body: %v (%s)", err, rec.Body.String())
			}
			tc.check(t, rec, doc)
		})
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("expected only warm call to hit upstream, got %d hits", upstreamHits.Load())
	}
}

func ws2AssertGoogleNonRetryable429(t *testing.T, doc map[string]any) {
	t.Helper()
	errObj, _ := doc["error"].(map[string]any)
	if errObj["status"] != "RESOURCE_EXHAUSTED" {
		t.Fatalf("google error status=%v, want RESOURCE_EXHAUSTED", errObj["status"])
	}
	details, _ := errObj["details"].([]any)
	if len(details) != 1 {
		t.Fatalf("google error details=%+v", errObj["details"])
	}
	info, _ := details[0].(map[string]any)
	meta, _ := info["metadata"].(map[string]any)
	if info["@type"] != "type.googleapis.com/google.rpc.ErrorInfo" || info["reason"] != "QUOTA_BUDGET_EXHAUSTED" || info["domain"] != "aiplex" || meta["retryable"] != "false" {
		t.Fatalf("google ErrorInfo mismatch: %+v", info)
	}
}

func TestWorkstream2ValidationCacheAndStreamUsage(t *testing.T) {
	t.Run("MixedValidationAndCacheIsolationWithHooks", func(t *testing.T) {
		t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
		now := time.Now().UTC().Truncate(time.Hour)

		var baicHits, vertexHits atomic.Int64
		baicUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			baicHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"baic cached"}]}}]}}`)
		}))
		defer baicUp.Close()

		vertexUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			vertexHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"vertex cached"}]}}]}`)
		}))
		defer vertexUp.Close()

		resStore := resources.NewMemoryStore()
		iamStore := registry.NewMemoryStore()
		jwtAdmin := testSignedJWT("admin")
		jwtAlice := testSignedJWT("alice")
		ws2MustPutRole(t, iamStore, &models.RoleBinding{
			ID: "admins", Group: "admins", Role: models.RoleAdmin,
			Scopes: []string{"aiplex:quota:*", "llm:surface:baic-1p:*", "llm:surface:vertex-paygo:*", "llm:model:gemini-3.8-flash-low", "llm:model:gemini-2.5-flash"},
		})
		validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
			Verifier: multiCallerVerifier{
				now: func() time.Time { return now },
				users: map[string]struct {
					sub    string
					groups []any
				}{
					jwtAdmin: {sub: "admin", groups: []any{"admins"}},
					jwtAlice: {sub: "alice", groups: []any{"admins"}},
				},
			},
			TrustedIssuers: []string{apIssuer}, WorkforcePoolID: "people", IsWorkforce: true,
		})

		allowed := []string{baicUp.URL, vertexUp.URL}
		rt, err := connections.New(connections.Config{
			Network:    endpointpolicy.Config{AllowedOrigins: allowed, AllowLoopback: true},
			Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: allowed}},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		policy := quotaplex.Policy{
			Version: quotaplex.Version, TenantID: "tenant", ID: "ws2-cache-policy", Revision: 1, EffectiveAt: now.Add(-time.Hour),
			Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}},
			Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
			Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 16}},
		}
		qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
			MaxMembershipAge: 5 * time.Minute,
			Tenants:          []QuotaTenantConfig{{Policy: policy, Activate: true}},
			Bindings: []QuotaBinding{
				{ID: "baic-gen", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-1p", OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode, BillingAccount: "ge-prod", Region: "us", Model: "gemini-3.8-flash-low", ModelVersion: "gemini-3.8-flash-low", Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"}},
				{ID: "vertex-gen", TenantID: "tenant", Plane: "llmplex", ResourceID: "vertex-paygo", OperationID: "models.generateContent", Provider: "google", BillingAccount: "paygo-proj", Region: "us-central1", Model: "gemini-2.5-flash", ModelVersion: "gemini-2.5-flash", Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"}},
			},
		}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
		h.Quota = qHost
		h.ResolveAccess = validator.SyncUserScopes
		h.clock = func() time.Time { return now }
		h.AttachBudgets()
		h.budgetCache().Now = func() time.Time { return now }

		baicOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
		if err != nil {
			t.Fatal(err)
		}
		vertexOps, err := modelapi.SelectOperations("models.generateContent")
		if err != nil {
			t.Fatal(err)
		}
		ws2MustPutResource(t, resStore, "model-surface", "baic-1p", ModelConnection{
			Surface: modelapi.Surface{
				ID: "baic-1p", Protocol: modelapi.ProtocolBusinessAICode, Origin: baicUp.URL, APIVersion: "v1beta",
				Project: "ge-prod", Location: "us", Models: []string{"gemini-3.8-flash-low"}, Operations: baicOps,
				BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
			},
			IdentityRef: "host",
		})
		ws2MustPutResource(t, resStore, "model-surface", "vertex-paygo", ModelConnection{
			Surface: modelapi.Surface{
				ID: "vertex-paygo", Protocol: clientplex.GenAI, Origin: vertexUp.URL, APIVersion: "v1beta1",
				Project: "paygo-proj", Location: "us-central1", Publisher: "google", Models: []string{"gemini-2.5-flash"}, Operations: vertexOps,
			},
			IdentityRef: "host",
		})
		ws2MustValidateAndPutAP(t, h, resStore, AccessPoint{
			ID: "agy", CallerKinds: []string{CallerUser},
			Models: []AccessPointModel{{
				Name: "workhorse",
				Backends: []routing.Backend{
					{SurfaceRef: "baic-1p", NativeModel: "gemini-3.8-flash-low", Priority: 1},
					{SurfaceRef: "vertex-paygo", NativeModel: "gemini-2.5-flash", Priority: 2},
				},
				Routing: &routing.Routing{Strategy: routing.StrategyPriority, Retry: &routing.Retry{MaxAttempts: 1}, Fallback: &routing.Fallback{OnQuotaDenied: routing.QuotaDeniedNextBackend}},
				Cache:   &routing.Cache{TTL: "5m", Scope: routing.CacheScopeAccessPoint},
			}},
		})
		putHookPolicy(t, resStore, `{"id":"req-mask","scope":{"kind":"tenant"},"hooks":[{"id":"email","type":"redact","phases":["request"],"redact":{"rules":[{"id":"email","builtin":"email","action":"mask"}]}}]}`)

		router := chi.NewRouter()
		router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
		h.MountAccessPointEndpoints(router)
		router.Route("/api/v1", func(r chi.Router) {
			r.Use(RequireIdentity(false))
			h.MountBudgets(r)
		})

		ws2PutBudget(t, router, jwtAdmin, budgets.Budget{
			ID:      "baic-cap-1",
			Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
			Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: now.Add(-time.Hour).Format(time.RFC3339)},
			Members: budgets.Members{Principals: []string{auth.CanonicalPrincipalID(apIssuer, "people", "alice")}, Surfaces: []string{"baic-1p"}},
		})

		call := func(text string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/workhorse:generateContent", strings.NewReader(fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":%q}]}]}`, text)))
			req.Header.Set("Authorization", "Bearer "+jwtAlice)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			return rec
		}

		// Request 1 hits baic-1p (miss) -> caches under BAIC envelope key.
		w1 := call("mail a@example.com")
		if w1.Code != http.StatusOK || w1.Header().Get("X-Aiplex-Cache") != "miss" || !strings.Contains(w1.Body.String(), "baic cached") {
			t.Fatalf("req1: code=%d cache=%q body=%s", w1.Code, w1.Header().Get("X-Aiplex-Cache"), w1.Body.String())
		}
		// Request 2 fails QuotaPlex on baic-1p -> fails over to vertex-paygo -> must MISS BAIC's key and hit vertex upstream!
		w2 := call("mail b@example.com")
		if w2.Code != http.StatusOK || w2.Header().Get("X-Aiplex-Cache") != "miss" || !strings.Contains(w2.Body.String(), "vertex cached") {
			t.Fatalf("req2: code=%d cache=%q body=%s", w2.Code, w2.Header().Get("X-Aiplex-Cache"), w2.Body.String())
		}
		// Request 3 (same hooked client body "[EMAIL]") fails QuotaPlex on baic-1p -> hits vertex cache entry!
		w3 := call("mail c@example.com")
		if w3.Code != http.StatusOK || w3.Header().Get("X-Aiplex-Cache") != "hit" || !strings.Contains(w3.Body.String(), "vertex cached") {
			t.Fatalf("req3: code=%d cache=%q body=%s", w3.Code, w3.Header().Get("X-Aiplex-Cache"), w3.Body.String())
		}
		if baicHits.Load() != 1 || vertexHits.Load() != 1 {
			t.Fatalf("expected baic=1 vertex=1 upstream hits, got baic=%d vertex=%d", baicHits.Load(), vertexHits.Load())
		}
	})

	t.Run("DisjointUnbridgedBackendsRejected", func(t *testing.T) {
		f := newRouteFixture(t)
		emb := providerConnection(t, f.aURL, modelapi.Provider{ID: modelapi.ProviderOpenAI}, "openai-embeddings", bearerRef, "openai.v1.embeddings")
		emb.Surface.ID, emb.Surface.Models = "emb", []string{"m"}
		var err error
		f.h.Runtime, err = connections.New(connections.Config{Network: endpointpolicy.Config{AllowedOrigins: []string{f.aURL}, AllowLoopback: true}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		putProviderSurface(t, f.store, emb)
		raw, err := json.Marshal(AccessPoint{ID: "r", CallerKinds: []string{CallerUser}, Models: []AccessPointModel{{Name: "m", Backends: backends("a/m", "emb/m")}}})
		if err != nil {
			t.Fatal(err)
		}
		_, vErr := f.h.validateAccessPoint(context.Background(), "tenant", "r", raw)
		if vErr == nil || !strings.Contains(vErr.Error(), "shares no common client wire protocol") {
			t.Fatalf("expected shares no common client wire protocol error, got %v", vErr)
		}
	})

	t.Run("StreamUsageInjectPreservedAcrossRequestHookTransform", func(t *testing.T) {
		f := newRouteFixture(t)
		putHookPolicy(t, f.store, `{"id":"pii","scope":{"kind":"tenant"},"hooks":[{"id":"mask","type":"redact","phases":["request"],"redact":{"rules":[{"id":"email","builtin":"email","action":"mask"}]}}]}`)
		f.model(AccessPointModel{Name: "m", Backends: backends("a/m", "b/m-b")})
		w := f.chat(`{"model":"m","stream":true,"messages":[{"role":"user","content":"mail jane@example.com"}]}`)
		if w.Code != http.StatusOK {
			t.Fatalf("stream request failed: %d %s", w.Code, w.Body.String())
		}
		ra := f.a.Requests()
		if len(ra) != 1 || !strings.Contains(ra[0].Body, "[EMAIL]") || !strings.Contains(ra[0].Body, `"include_usage":true`) {
			t.Fatalf("expected masked request with injected include_usage=true, got %+v", ra)
		}
	})
}

func TestRoutedBAICNativeTransformNullEntitlementAndSnakeCase(t *testing.T) {
	t.Setenv("COHESION_HOST_CREDENTIAL", "host-tok")
	now := time.Now().UTC().Truncate(time.Hour)

	var (
		mu        sync.Mutex
		baic1Reqs []ws2ObservedReq
		baic2Reqs []ws2ObservedReq
	)
	baic1Up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws2RecordReq(t, &mu, &baic1Reqs, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"from baic-1"}]}}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"totalTokenCount":6}}}`)
	}))
	defer baic1Up.Close()

	baic2Up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws2RecordReq(t, &mu, &baic2Reqs, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"response":{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"from baic-2"}]}}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"totalTokenCount":6}}}`)
	}))
	defer baic2Up.Close()

	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()
	jwtAdmin := testSignedJWT("admin")
	jwtAlice := testSignedJWT("alice")
	ws2MustPutRole(t, iamStore, &models.RoleBinding{
		ID:     "admins",
		Group:  "admins",
		Role:   models.RoleAdmin,
		Scopes: []string{"aiplex:quota:*", "llm:surface:baic-1p:*", "llm:surface:baic-2p:*", "llm:model:gemini-3.8-flash-low", "llm:model:gemini-2.5-flash"},
	})
	ws2MustPutRole(t, iamStore, &models.RoleBinding{
		ID:     "devs",
		Group:  "devs",
		Role:   models.RoleViewer,
		Scopes: []string{"llm:surface:baic-1p:*", "llm:surface:baic-2p:*", "llm:model:gemini-3.8-flash-low", "llm:model:gemini-2.5-flash"},
	})
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: func() time.Time { return now },
			users: map[string]struct {
				sub    string
				groups []any
			}{
				jwtAdmin: {sub: "admin", groups: []any{"admins", "eng"}},
				jwtAlice: {sub: "alice", groups: []any{"devs", "eng"}},
			},
		},
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
	})

	allowed := []string{baic1Up.URL, baic2Up.URL}
	rt, err := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: allowed, AllowLoopback: true},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: allowed}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "ws2-baic-norm-policy",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 16}},
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		MaxMembershipAge: 5 * time.Minute,
		Tenants:          []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{
			{
				ID: "baic-1-gen", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-1p",
				OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
				BillingAccount: "ge-prod", Region: "us", Model: "gemini-3.8-flash-low", ModelVersion: "gemini-3.8-flash-low",
				Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"},
			},
			{
				ID: "baic-2-gen", TenantID: "tenant", Plane: "llmplex", ResourceID: "baic-2p",
				OperationID: modelapi.BusinessAICodeGenerateOperation, Provider: modelapi.ProviderBusinessAICode,
				BillingAccount: "ge-prod-2", Region: "us", Model: "gemini-2.5-flash", ModelVersion: "gemini-2.5-flash",
				Profile: quotaProfileRequests, FundingAccountID: "team", Meters: map[string]string{"requests": "requests"},
			},
		},
	}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	h.clock = func() time.Time { return now }
	h.AttachBudgets()
	h.budgetCache().Now = func() time.Time { return now }

	baicOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	ws2MustPutResource(t, resStore, "model-surface", "baic-1p", ModelConnection{
		Surface: modelapi.Surface{
			ID: "baic-1p", Protocol: modelapi.ProtocolBusinessAICode, Origin: baic1Up.URL, APIVersion: "v1beta",
			Project: "ge-prod", Location: "us", Models: []string{"gemini-3.8-flash-low"}, Operations: baicOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
		},
		IdentityRef: "host",
	})
	ws2MustPutResource(t, resStore, "model-surface", "baic-2p", ModelConnection{
		Surface: modelapi.Surface{
			ID: "baic-2p", Protocol: modelapi.ProtocolBusinessAICode, Origin: baic2Up.URL, APIVersion: "v1beta",
			Project: "ge-prod-2", Location: "us", Models: []string{"gemini-2.5-flash"}, Operations: baicOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
		},
		IdentityRef: "host",
	})
	ws2MustValidateAndPutAP(t, h, resStore, AccessPoint{
		ID:          "agy",
		CallerKinds: []string{CallerUser},
		Models: []AccessPointModel{{
			Name: "workhorse",
			Backends: []routing.Backend{
				{SurfaceRef: "baic-1p", NativeModel: "gemini-3.8-flash-low", Priority: 1},
				{SurfaceRef: "baic-2p", NativeModel: "gemini-2.5-flash", Priority: 2},
			},
			Routing: &routing.Routing{
				Strategy: routing.StrategyPriority,
				Retry:    &routing.Retry{MaxAttempts: 1},
				Fallback: &routing.Fallback{OnQuotaDenied: routing.QuotaDeniedNextBackend},
			},
		}},
	})
	putHookPolicy(t, resStore, `{
		"id":"ws2-baic-redact",
		"scope":{"kind":"tenant"},
		"hooks":[{"id":"req-email","type":"redact","phases":["request"],"redact":{"rules":[{"id":"email","builtin":"email","action":"mask"}]}}]
	}`)

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)
	router.Route("/api/v1", func(r chi.Router) {
		r.Use(RequireIdentity(false))
		h.MountBudgets(r)
	})

	groupRef := quotaplex.GroupRef{Source: auth.MembershipSource(apIssuer, "people"), ID: "eng"}
	ws2PutBudget(t, router, jwtAdmin, budgets.Budget{
		ID:      "baic-1-cap",
		Limit:   budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
		Window:  budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: now.Add(-time.Hour).Format(time.RFC3339)},
		Members: budgets.Members{Groups: []quotaplex.GroupRef{groupRef}, Surfaces: []string{"baic-1p"}},
	})

	nativeBody := `{
		"aicode":{"experience":"workhorse"},
		"entitlement":null,
		"system_instruction":{"parts":[{"text":"coach coach@example.com"}]},
		"tool_config":{"function_calling_config":{"mode":"ANY"}},
		"generation_config":{"maxOutputTokens":64},
		"contents":[{"role":"user","parts":[{"text":"mail alice@example.com"}]}]
	}`
	sendNative := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/projects/p/locations/us:generateContent", strings.NewReader(nativeBody))
		req.Header.Set("Authorization", "Bearer "+jwtAlice)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	checkUpstream := func(t *testing.T, got ws2ObservedReq, wantExp string) {
		t.Helper()
		if err := modelapi.ValidateJSON([]byte(got.RawBody)); err != nil {
			t.Fatalf("upstream received invalid/duplicate-key JSON: %v\nbody=%s", err, got.RawBody)
		}
		if strings.Contains(got.RawBody, "alice@example.com") || strings.Contains(got.RawBody, "coach@example.com") || !strings.Contains(got.RawBody, "[EMAIL]") {
			t.Fatalf("expected PII masked upstream, got %s", got.RawBody)
		}
		for _, snake := range []string{"system_instruction", "tool_config", "generation_config"} {
			if _, ok := got.Body[snake]; ok {
				t.Fatalf("expected snake_case key %q normalized to camelCase, got %s", snake, got.RawBody)
			}
		}
		for _, camel := range []string{"systemInstruction", "toolConfig", "generationConfig"} {
			if _, ok := got.Body[camel]; !ok {
				t.Fatalf("expected camelCase key %q in upstream body, got %s", camel, got.RawBody)
			}
		}
		if aicode, _ := got.Body["aicode"].(map[string]any); aicode["experience"] != wantExp {
			t.Fatalf("expected aicode.experience=%q, got %+v", wantExp, got.Body["aicode"])
		}
		if ent, _ := got.Body["entitlement"].(map[string]any); ent["userTier"] != "gcp-ge-standard-tier" {
			t.Fatalf("expected single valid entitlement.userTier=gcp-ge-standard-tier, got %s", got.RawBody)
		}
	}

	// Request 1 hits baic-1p with transforming hook -> must normalize and succeed (not 503 ROUTE_BODY_MISMATCH).
	w1 := sendNative()
	if w1.Code != http.StatusOK {
		t.Fatalf("request 1 failed: status=%d err=%q body=%s", w1.Code, w1.Header().Get(errorcode.Header), w1.Body.String())
	}
	// Request 2 exceeds baic-1-cap -> fails over to baic-2p -> must also normalize and succeed.
	w2 := sendNative()
	if w2.Code != http.StatusOK {
		t.Fatalf("request 2 failover failed: status=%d err=%q body=%s", w2.Code, w2.Header().Get(errorcode.Header), w2.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(baic1Reqs) != 1 || len(baic2Reqs) != 1 {
		t.Fatalf("expected 1 req to baic-1p and 1 req to baic-2p, got baic1=%d baic2=%d", len(baic1Reqs), len(baic2Reqs))
	}
	checkUpstream(t, baic1Reqs[0], "gemini-3.8-flash-low")
	checkUpstream(t, baic2Reqs[0], "gemini-2.5-flash")
}

func TestRoutedFirstAttemptBodyMismatchRecordsOutcome(t *testing.T) {
	resStore := resources.NewMemoryStore()
	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowLoopback: true},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	putHookPolicy(t, resStore, `{
		"id":"ws2-req-mask",
		"scope":{"kind":"tenant"},
		"hooks":[{"id":"req-email","type":"redact","phases":["request"],"redact":{"rules":[{"id":"email","builtin":"email","action":"mask"}]}}]
	}`)
	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)

	clientReqBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"mail alice@example.com"}]}]}`)
	httpReq := httptest.NewRequest(http.MethodPost, "/ap/agy/v1beta/models/m:generateContent", nil)
	rx := &routeExchange{
		h:      h,
		tenant: "tenant",
		in:     accessPointClientRequest{protocol: WireGenAI, method: "generateContent", name: "m", data: clientReqBody},
	}
	attempt := &routeAttempt{
		route:   rx,
		backend: routing.Backend{SurfaceRef: "missing-surface", NativeModel: "gemini-2.5-flash"},
		in:      rx.in,
		req:     httpReq,
	}
	ctx := withRouteAttempt(httpReq.Context(), attempt)
	m := &modelHooks{
		hookExchange: h.newHookExchange(httpReq, "tenant", nil, hooks.PlaneModels),
		surfaceID:    "missing-surface",
		route:        rx,
	}
	hx := modelapi.HookExchange{
		Surface:   modelapi.Surface{ID: "missing-surface"},
		Operation: modelapi.Operation{ID: "models.generateContent"},
		Metadata:  modelapi.Metadata{Model: "gemini-2.5-flash"},
	}

	_, _, hookErr := m.routedFirstAttempt(ctx, hx, clientReqBody, func() ([]byte, bool, error) {
		return clientReqBody, false, nil
	})
	if hookErr != errRouteBodyMismatch {
		t.Fatalf("expected errRouteBodyMismatch, got %v", hookErr)
	}
	attempt.classify(http.StatusServiceUnavailable)
	if attempt.outcome != routing.OutcomeBodyMismatch {
		t.Fatalf("attempt.outcome = %q, want %q", attempt.outcome, routing.OutcomeBodyMismatch)
	}
}

func TestRouteWriterReplayOverflowPreservesRateLimitHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	rx := &routeExchange{
		policy: (&routing.Routing{
			Strategy: routing.StrategyPriority,
			Fallback: &routing.Fallback{On: []string{"rate_limited"}},
		}).Effective(),
	}
	attempt := &routeAttempt{
		route:      rx,
		dispatched: true,
		dispatch:   modelapi.DispatchOutcome{Status: http.StatusTooManyRequests},
	}
	rw := &routeWriter{w: rec, attempt: attempt, header: http.Header{}}
	rw.Header().Set("Content-Type", "application/json")
	rw.Header().Set("Retry-After", "45")
	rw.Header().Set("X-Should-Retry", "false")
	rw.Header().Set("X-Aiplex-Attempt-ID", "att-1")
	rw.Header().Set("X-Secret-Header", "drop-me")

	rw.WriteHeader(http.StatusTooManyRequests)
	if rw.committed {
		t.Fatal("expected continuable 429 to be held before overflow replay")
	}
	if _, err := rw.Write([]byte(strings.Repeat("x", routeHeldBodyLimit+16))); err != nil {
		t.Fatalf("Write overflow body: %v", err)
	}
	if !rw.overflow {
		t.Fatal("expected rw.overflow = true")
	}
	rw.replay()

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", rec.Code)
	}
	if got := rec.Header().Get(errorcode.Header); got != "UPSTREAM_RESPONSE_TOO_LARGE" {
		t.Fatalf("%s = %q, want UPSTREAM_RESPONSE_TOO_LARGE", errorcode.Header, got)
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/plain; charset=utf-8", got)
	}
	if got := rec.Header().Get("Retry-After"); got != "45" {
		t.Fatalf("Retry-After = %q, want 45", got)
	}
	if got := rec.Header().Get("X-Should-Retry"); got != "false" {
		t.Fatalf("X-Should-Retry = %q, want false", got)
	}
	if got := rec.Header().Get("X-Aiplex-Attempt-ID"); got != "att-1" {
		t.Fatalf("X-Aiplex-Attempt-ID = %q, want att-1", got)
	}
	if got := rec.Header().Get("X-Secret-Header"); got != "" {
		t.Fatalf("expected unpreserved header X-Secret-Header cleared, got %q", got)
	}
}
