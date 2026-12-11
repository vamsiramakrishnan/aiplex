package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestPriceCatalogImportWithDiscountsAndQuotaPriceBookConversion(t *testing.T) {
	rs := resources.NewMemoryStore()
	h := &PriceCatalogHandler{Store: rs, Tenant: fixedTenantResolver("acme")}
	r := chi.NewRouter()
	h.Mount(r)

	sReq := httptest.NewRequest(http.MethodGet, "/price-catalog?q=claude&limit=3", nil)
	sRec := httptest.NewRecorder()
	r.ServeHTTP(sRec, sReq)
	if sRec.Code != http.StatusOK {
		t.Fatalf("GET /price-catalog = %d: %s", sRec.Code, sRec.Body.String())
	}
	var searchResp struct {
		Entries []struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(sRec.Body.Bytes(), &searchResp); err != nil || len(searchResp.Entries) == 0 {
		t.Fatalf("unexpected search response: err=%v body=%s", err, sRec.Body.String())
	}
	cid := searchResp.Entries[0].Provider + "/" + searchResp.Entries[0].Model

	from := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

	// Invalid discount fails closed cleanly before importing any entry.
	badPayload, _ := json.Marshal(map[string]any{
		"ids":            []string{cid},
		"accept_partial": true,
		"discounts":      []map[string]any{{"id": "bad", "percent_basis_points": 20000, "effective_from": from}},
	})
	badReq := withTenantIdentity(httptest.NewRequest(http.MethodPost, "/price-catalog/import", bytes.NewReader(badPayload)), "admin", "acme", models.RoleAdmin)
	badRec := httptest.NewRecorder()
	r.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid import discount, got %d %s", badRec.Code, badRec.Body.String())
	}

	goodPayload, _ := json.Marshal(map[string]any{
		"ids":            []string{cid},
		"accept_partial": true,
		"discounts": []map[string]any{
			{"id": "ea-20", "percent_basis_points": 2000, "effective_from": from, "effective_until": until},
		},
	})
	iReq := withTenantIdentity(httptest.NewRequest(http.MethodPost, "/price-catalog/import", bytes.NewReader(goodPayload)), "admin", "acme", models.RoleAdmin)
	iRec := httptest.NewRecorder()
	r.ServeHTTP(iRec, iReq)
	if iRec.Code != http.StatusOK {
		t.Fatalf("POST /price-catalog/import = %d: %s", iRec.Code, iRec.Body.String())
	}
	var importResp struct {
		Imported int `json:"imported"`
		Results  []struct {
			PriceID string `json:"price_id"`
			Action  string `json:"action"`
		} `json:"results"`
	}
	_ = json.Unmarshal(iRec.Body.Bytes(), &importResp)
	if importResp.Imported < 1 || len(importResp.Results) == 0 || importResp.Results[0].PriceID == "" {
		t.Fatalf("expected imported price result, got %s", iRec.Body.String())
	}

	rec, err := rs.Get(context.Background(), "acme", usageledger.PriceKind, importResp.Results[0].PriceID)
	if err != nil {
		t.Fatalf("stored price missing: %v", err)
	}
	stored, err := usageledger.DecodePrice(rec.ID, rec.Spec)
	if err != nil {
		t.Fatalf("DecodePrice: %v", err)
	}
	if len(stored.Discounts) != 1 || stored.Discounts[0].ID != "ea-20" || stored.Discounts[0].PercentBasisPoints != 2000 {
		t.Fatalf("expected persisted ContractDiscount on imported price, got %+v", stored.Discounts)
	}

	pb, err := QuotaPriceBookFromModelPrice("pb-cat", 1, quotaplex.Match{Plane: "llmplex"}, stored, "usd", map[string]string{
		"uncached_input_tokens": usageledger.MeterInput,
		"output_tokens":         usageledger.MeterOutput,
	})
	if err != nil {
		t.Fatalf("QuotaPriceBookFromModelPrice: %v", err)
	}
	if len(pb.Discounts) != 1 || pb.Discounts[0].ID != "ea-20" || len(pb.Prices) != 2 {
		t.Fatalf("unexpected converted PriceBook: %+v", pb)
	}
}

func TestRuntimeContractDiscountEndToEndQuotaAndUsageLedgerAndLowestCost(t *testing.T) {
	from := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	clockNow := from.Add(time.Hour)
	clock := func() time.Time { return clockNow }

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chat-1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150,"prompt_tokens_details":{"cached_tokens":0}}}`))
	}))
	defer up.Close()

	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()
	_ = iamStore.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID: "devs", Group: "devs", Role: models.RoleViewer,
		Scopes: []string{"llm:surface:*", "llm:model:*"},
	})
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: clock,
			users: map[string]struct {
				sub    string
				groups []any
			}{"jwt-alice": {sub: "alice", groups: []any{"devs"}}},
		},
		TrustedIssuers: []string{apIssuer}, WorkforcePoolID: "people", IsWorkforce: true, Now: clock,
	})
	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{up.URL}, AllowLoopback: true},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Build a ledger price with a 25% discount and derive the QuotaPlex PriceBook from it.
	basePrice := usageledger.Price{
		ID:       "p-m",
		ModelID:  "m",
		Provider: modelapi.ProviderOpenAICompatible,
		Currency: "USD",
		Scale:    6,
		Meters: map[string]usageledger.Rational{
			usageledger.MeterRequests: {Numerator: 0, Denominator: 1},
			usageledger.MeterInput:    {Numerator: 10, Denominator: 1},
			usageledger.MeterOutput:   {Numerator: 20, Denominator: 1},
		},
		Discounts: []usageledger.ContractDiscount{
			{ID: "ent-25", PercentBasisPoints: 2500, EffectiveFrom: from, EffectiveUntil: &until},
		},
	}
	pb, err := QuotaPriceBookFromModelPrice("pb-m", 1, quotaplex.Match{Plane: "llmplex", ResourceID: "s-main"}, basePrice, "usd", map[string]string{
		"requests":              usageledger.MeterRequests,
		"uncached_input_tokens": usageledger.MeterInput,
		"cached_tokens":         usageledger.MeterInput,
		"output_tokens":         usageledger.MeterOutput,
	})
	if err != nil {
		t.Fatal(err)
	}

	tokenMeters := map[string]string{
		"requests":              "requests",
		"uncached_input_tokens": "uncached_input_tokens",
		"cached_tokens":         "cached_tokens",
		"output_tokens":         "output_tokens",
	}
	qPolicy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "p-disc-e2e",
		Revision:    1,
		EffectiveAt: from.Add(-24 * time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests":              {ID: "requests", Unit: "requests"},
			"uncached_input_tokens": {ID: "uncached_input_tokens", Unit: "tokens", Billable: true},
			"cached_tokens":         {ID: "cached_tokens", Unit: "tokens", Billable: true},
			"output_tokens":         {ID: "output_tokens", Unit: "tokens", Billable: true},
			"usd":                   {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
		},
		PriceBooks:  []quotaplex.PriceBook{pb},
		Accounts:    []quotaplex.Account{{ID: "corp", TenantWide: true}},
		Budgets:     []quotaplex.BudgetRule{{ID: "daily-usd", Scope: quotaplex.Scope{Kind: "tenant"}, Match: quotaplex.Match{Plane: "llmplex"}, MeterID: "usd", Period: quotaplex.Period{Kind: "fixed", Start: from.Add(-24 * time.Hour), End: until.Add(72 * time.Hour)}, Limit: 100000}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "c1", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 4}},
	}
	qHost, err := NewQuotaHost(context.Background(), QuotaHostConfig{
		Tenants: []QuotaTenantConfig{{Policy: qPolicy, Activate: true}},
		Bindings: []QuotaBinding{
			{ID: "b-compat", TenantID: "tenant", Plane: "llmplex", ResourceID: "s-main", OperationID: "compat.chat-completions", Provider: modelapi.ProviderOpenAICompatible, Model: "m", ModelVersion: "m", Profile: quotaProfileOpenAI, FundingAccountID: "corp", Meters: tokenMeters},
		},
	}, quotaplex.NewMemoryStore(), clock, nil, &quotaHostTestBounds{input: 500, expiry: from.Add(72 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	ledgerStore := usageledger.NewMemoryStore()
	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.clock = clock
	h.authorizationClock = clock
	h.ResolveAccess = validator.SyncUserScopes
	h.Ledger = usageledger.NewRecorder(ledgerStore, usageledger.WithErrorHandler(func(_ usageledger.Record, wErr error) {
		t.Errorf("ledger write error: %v", wErr)
	}))
	installProviderCredentials(t, h)

	conn := providerConnection(t, up.URL, modelapi.Provider{ID: modelapi.ProviderOpenAICompatible, UsageSemantics: modelapi.UsageSemanticsOpenAI}, "openai-chat", bearerRef, "compat.chat-completions")
	conn.Surface.ID, conn.Surface.Models = "s-main", []string{"m"}
	putProviderSurface(t, resStore, conn)
	cohesionRecord(t, resStore, AccessPointKind, "ap1", AccessPoint{
		ID:          "ap1",
		CallerKinds: []string{CallerUser},
		Models:      []AccessPointModel{{Name: "m", SurfaceRef: "s-main", NativeModel: "m"}},
	})

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	h.MountAccessPointEndpoints(router)

	callOnce := func(key string) {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/ap/ap1/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":50}`))
		req.Header.Set("Authorization", "Bearer jwt-alice")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("chat call %s failed: %d %s", key, w.Code, w.Body.String())
		}
	}

	// 1. Inside effective window: gross = 100*10 + 50*20 = 2000; 25% discount => net = 1500.
	callOnce("in-window")
	// 2. Past EffectiveUntil: no discount => net = 2000, gross fields omitted.
	clockNow = until.Add(time.Minute)
	callOnce("post-window")
	h.Ledger.Flush()

	page, err := ledgerStore.List(context.Background(), "tenant", usageledger.Query{Limit: 10})
	if err != nil || len(page.Records) != 2 {
		t.Fatalf("expected 2 usage ledger records, got len=%d err=%v", len(page.Records), err)
	}
	var sawDiscounted, sawUndiscounted bool
	for _, r := range page.Records {
		if r.Cost.Basis != usageledger.BasisSettled {
			t.Fatalf("expected BasisSettled, got %+v", r.Cost)
		}
		if r.Cost.DiscountID == "ent-25" {
			sawDiscounted = true
			if r.Cost.Amount != "1500" || r.Cost.GrossAmount != "2000" || r.Cost.DiscountBasisPoints != 2500 {
				t.Fatalf("unexpected discounted ledger cost: %+v", r.Cost)
			}
		} else {
			sawUndiscounted = true
			if r.Cost.Amount != "2000" || r.Cost.GrossAmount != "" || r.Cost.DiscountBasisPoints != 0 {
				t.Fatalf("unexpected post-expiry ledger cost: %+v", r.Cost)
			}
		}
	}
	if !sawDiscounted || !sawUndiscounted {
		t.Fatalf("expected both discounted and post-expiry records, got %+v", page.Records)
	}

	// Verify lowest_cost routing respects effective discount transitions!
	f := newRouteFixture(t)
	f.a.Name = "a"
	rtClock := from.Add(time.Hour)
	f.h.clock = func() time.Time { return rtClock }
	rawA, _ := json.Marshal(usageledger.Price{
		ID: "m", ModelID: "m", Currency: "USD", Scale: 6,
		Meters: map[string]usageledger.Rational{
			usageledger.MeterInput:  {Numerator: 8, Denominator: 1},
			usageledger.MeterOutput: {Numerator: 8, Denominator: 1},
		},
	})
	rawB, _ := json.Marshal(usageledger.Price{
		ID: "m-b", ModelID: "m-b", Currency: "USD", Scale: 6,
		Meters: map[string]usageledger.Rational{
			usageledger.MeterInput:  {Numerator: 10, Denominator: 1},
			usageledger.MeterOutput: {Numerator: 10, Denominator: 1},
		},
		Discounts: []usageledger.ContractDiscount{
			{ID: "b-50pct", PercentBasisPoints: 5000, EffectiveFrom: from, EffectiveUntil: &until},
		},
	})
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: usageledger.PriceKind, ID: "m", Spec: rawA}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: usageledger.PriceKind, ID: "m-b", Spec: rawB}, 0); err != nil {
		t.Fatal(err)
	}
	f.model(AccessPointModel{Name: "m", Backends: backends("a/m", "b/m-b"), Routing: &routing.Routing{Strategy: routing.StrategyLowestCost}})

	w1 := f.chat(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	if w1.Code != http.StatusOK || !strings.Contains(w1.Body.String(), "[b]") {
		t.Fatalf("expected discounted backend b to win during window, got %d %s", w1.Code, w1.Body.String())
	}
	rtClock = until.Add(time.Minute)
	w2 := f.chat(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	if w2.Code != http.StatusOK || !strings.Contains(w2.Body.String(), "[a]") {
		t.Fatalf("expected lower list-price backend a to win after discount expiry, got %d %s", w2.Code, w2.Body.String())
	}
}
