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
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/billingreconcile"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricesync"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const (
	billingTestAccount = "AAAAAA-BBBBBB-CCCCCC"
	billingTestService = "C7E2-9256-1C43"
	billingTestTable   = "billing-project.billing_export.gcp_billing_export_v1_X"
	billingTestToken   = "server-identity-token"
	billingAdminToken  = "Bearer admin-credential"
)

// fakeGoogle serves the Cloud Billing Pricing API and BigQuery shapes the
// clients read. Its answers can be changed while a test runs.
type fakeGoogle struct {
	mu          sync.Mutex
	inputNanos  int64 // contract price of the input SKU per 1M tokens: 1 unit + nanos
	status      int   // non-zero: every call answers this status
	bqRows      string
	bqQueries   int
	tokensSeen  []string
	unknownPath []string
}

func (g *fakeGoogle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.tokensSeen = append(g.tokensSeen, r.Header.Get("Authorization"))
	if g.status != 0 {
		w.WriteHeader(g.status)
		_, _ = io.WriteString(w, `{"error":{"code":403,"message":"The caller does not have permission","status":"PERMISSION_DENIED"}}`)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/v1beta/billingAccounts/" + billingTestAccount + "/skus":
		_, _ = io.WriteString(w, `{"billingAccountSkus":[
			{"skuId":"AAAA-0001","displayName":"Model A Input Text Tokens","service":"services/`+billingTestService+`"},
			{"skuId":"AAAA-0002","displayName":"Model A Output Text Tokens","service":"services/`+billingTestService+`"},
			{"skuId":"CCCC-0001","displayName":"Model A Context Cache Storage","service":"services/`+billingTestService+`"}]}`)
	case "/v1beta/billingAccounts/" + billingTestAccount + "/skus/-/prices":
		price := func(sku string, units string, nanos int64) string {
			b, _ := json.Marshal(map[string]any{
				"name": "billingAccounts/" + billingTestAccount + "/skus/" + sku + "/price", "currencyCode": "USD", "valueType": "rate",
				"rate": map[string]any{
					"unitInfo": map[string]any{"unit": "token", "unitDescription": "token", "unitQuantity": map[string]any{"value": "1000000"}},
					"tiers": []any{map[string]any{"startAmount": map[string]any{"value": "0"},
						"listPrice":     map[string]any{"currencyCode": "USD", "units": "9", "nanos": 0},
						"contractPrice": map[string]any{"currencyCode": "USD", "units": units, "nanos": nanos}}},
				},
			})
			return string(b)
		}
		_, _ = io.WriteString(w, `{"billingAccountPrices":[`+price("AAAA-0001", "1", g.inputNanos)+`,`+price("AAAA-0002", "5", 0)+`]}`)
	case "/bigquery/v2/projects/billing-project/queries":
		g.bqQueries++
		_, _ = io.WriteString(w, `{"jobComplete":true,"schema":{"fields":[{"name":"day"},{"name":"access_point"},{"name":"surface"},{"name":"currency"},{"name":"cost"},{"name":"credits"},{"name":"line_items"}]},"rows":[`+g.bqRows+`]}`)
	default:
		g.unknownPath = append(g.unknownPath, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (g *fakeGoogle) set(f func(g *fakeGoogle)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(g)
}

type billingFixture struct {
	t       *testing.T
	h       *BillingHandler
	router  http.Handler
	google  *fakeGoogle
	server  *httptest.Server
	store   *resources.MemoryStore
	roles   []models.IAMRole
	gateway []*http.Request
}

func newBillingFixture(t *testing.T) *billingFixture {
	t.Helper()
	g := &fakeGoogle{inputNanos: 250000000}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	f := &billingFixture{t: t, google: g, server: srv, store: resources.NewMemoryStore(), roles: []models.IAMRole{models.RoleAdmin}}
	tokens := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: billingTestToken})
	f.h = &BillingHandler{
		Settings: BillingSettings{Account: billingTestAccount, ExportTable: billingTestTable, Service: billingTestService},
		Store:    f.store, Ledger: usageledger.NewMemoryStore(),
		Tenant:   func(*http.Request) (string, error) { return "tenant", nil },
		Identity: func(context.Context) string { return BillingIdentityWorkload },
		Pricing: func(context.Context) (*pricesync.Client, error) {
			return &pricesync.Client{HTTP: srv.Client(), Tokens: tokens, Endpoint: srv.URL}, nil
		},
		BigQuery: func(context.Context) (*billingreconcile.Client, error) {
			return &billingreconcile.Client{HTTP: srv.Client(), Tokens: tokens, Endpoint: srv.URL}, nil
		},
		Now: func() time.Time { return time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC) },
	}
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) { f.h.Mount(r) })
	f.router = router
	return f
}

// call sends one billing request as a verified caller with f.roles.
func (f *billingFixture) call(method, path string, body any) (int, map[string]any) {
	f.t.Helper()
	var rd io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		rd = strings.NewReader(string(raw))
	}
	r := httptest.NewRequest(method, "/api/v1/billing"+path, rd)
	r.Header.Set("Authorization", billingAdminToken)
	identity := &models.WIFIdentity{PrincipalID: "admin", Subject: "admin"}
	ctx := context.WithValue(r.Context(), keyWIFIdentity, identity)
	ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{Identity: *identity, Roles: f.roles})
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r.WithContext(ctx))
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		f.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), billingTestToken) || strings.Contains(w.Body.String(), "admin-credential") {
		f.t.Fatalf("a credential reached the response: %s", w.Body.String())
	}
	return w.Code, out
}

// The API's error envelope is {"code": ..., "message": ...}.
func errorCode(out map[string]any) string {
	code, _ := out["code"].(string)
	return code
}

func errorMessage(out map[string]any) string {
	msg, _ := out["message"].(string)
	return msg
}

func acceptedMapping() pricesync.Mapping {
	return pricesync.Mapping{Version: 1, Entries: []pricesync.Entry{
		{SKUID: "AAAA-0001", SKUDescription: "Model A Input Text Tokens", Model: "model-a", Provider: "google", Meter: usageledger.MeterInput, Status: pricesync.StatusAccepted},
		{SKUID: "AAAA-0002", SKUDescription: "Model A Output Text Tokens", Model: "model-a", Provider: "google", Meter: usageledger.MeterOutput, Status: pricesync.StatusAccepted},
	}}
}

func (f *billingFixture) saveMapping(m pricesync.Mapping) string {
	f.t.Helper()
	code, doc := f.call("GET", "/price-mapping", nil)
	if code != 200 {
		f.t.Fatalf("get mapping: %d %v", code, doc)
	}
	code, doc = f.call("PUT", "/price-mapping", map[string]any{"mapping": m, "expected_digest": doc["digest"]})
	if code != 200 {
		f.t.Fatalf("put mapping: %d %v", code, doc)
	}
	return doc["digest"].(string)
}

func TestBillingConfigReportsSettingsAndIdentity(t *testing.T) {
	f := newBillingFixture(t)
	code, out := f.call("GET", "/config", nil)
	if code != 200 || out["configured"] != true || out["billing_account"] != billingTestAccount || out["export_table"] != billingTestTable ||
		out["service"] != billingTestService || out["identity"] != "workload" || len(out["missing"].([]any)) != 0 {
		t.Fatalf("config: %d %v", code, out)
	}
	f.h.Settings = BillingSettings{Service: billingTestService}
	f.h.Identity = func(context.Context) string { return BillingIdentityUnavailable }
	code, out = f.call("GET", "/config", nil)
	missing, _ := json.Marshal(out["missing"])
	if code != 200 || out["configured"] != false || out["identity"] != "unavailable" || string(missing) != `["AIPLEX_BILLING_ACCOUNT","AIPLEX_BILLING_EXPORT_TABLE"]` {
		t.Fatalf("unconfigured config: %d %v", code, out)
	}
}

func TestBillingRoutesRefuseWhenNotConfigured(t *testing.T) {
	f := newBillingFixture(t)
	f.h.Settings = BillingSettings{Service: billingTestService}
	routes := []struct {
		method, path string
		body         any
	}{
		{"GET", "/price-mapping", nil},
		{"PUT", "/price-mapping", map[string]any{"mapping": acceptedMapping(), "expected_digest": ""}},
		{"POST", "/price-mapping/draft", map[string]string{"access_point": "team", "model": "model-a"}},
		{"POST", "/prices/plan", map[string]any{}},
		{"POST", "/prices/apply", map[string]any{"plan_digest": "sha256:00", "models": []string{"model-a"}}},
		{"POST", "/reconcile", map[string]any{}},
	}
	for _, rt := range routes {
		code, out := f.call(rt.method, rt.path, rt.body)
		if code != http.StatusServiceUnavailable || errorCode(out) != "BILLING_NOT_CONFIGURED" || !strings.Contains(errorMessage(out), "AIPLEX_BILLING_ACCOUNT, AIPLEX_BILLING_EXPORT_TABLE") {
			t.Errorf("%s %s: %d %v", rt.method, rt.path, code, out)
		}
	}
	// Price sync needs only the account; reconciliation the export table.
	f.h.Settings = BillingSettings{Account: billingTestAccount, Service: billingTestService}
	if code, out := f.call("POST", "/reconcile", map[string]any{}); code != 503 || !strings.Contains(errorMessage(out), "AIPLEX_BILLING_EXPORT_TABLE is not set") {
		t.Fatalf("reconcile without a table: %d %v", code, out)
	}
	if code, out := f.call("GET", "/price-mapping", nil); code != 200 {
		t.Fatalf("mapping with an account: %d %v", code, out)
	}
	if len(f.google.tokensSeen) != 0 {
		t.Fatalf("Google was called: %v", f.google.tokensSeen)
	}
}

func TestBillingRoutesRefuseNonAdmins(t *testing.T) {
	f := newBillingFixture(t)
	for _, roles := range [][]models.IAMRole{nil, {models.RoleDeployer}, {models.RoleViewer}} {
		f.roles = roles
		for _, rt := range [][2]string{{"GET", "/config"}, {"GET", "/price-mapping"}, {"PUT", "/price-mapping"}, {"POST", "/price-mapping/draft"}, {"POST", "/prices/plan"}, {"POST", "/prices/apply"}, {"POST", "/reconcile"}} {
			if code, out := f.call(rt[0], rt[1], map[string]any{}); code != http.StatusForbidden || errorCode(out) != "FORBIDDEN" {
				t.Errorf("%v %s %s: %d %v", roles, rt[0], rt[1], code, out)
			}
		}
	}
	if len(f.google.tokensSeen) != 0 || f.store.KindVersion("tenant", PriceMappingKind) != 0 {
		t.Fatal("a refused caller reached Google or the store")
	}
}

func TestBillingPriceMappingIsDigestGuarded(t *testing.T) {
	f := newBillingFixture(t)
	code, empty := f.call("GET", "/price-mapping", nil)
	if code != 200 || empty["revision"].(float64) != 0 || !strings.HasPrefix(empty["digest"].(string), "sha256:") {
		t.Fatalf("empty mapping: %d %v", code, empty)
	}
	code, saved := f.call("PUT", "/price-mapping", map[string]any{"mapping": acceptedMapping(), "expected_digest": ""})
	if code != 200 || saved["revision"].(float64) != 1 || saved["digest"] == empty["digest"] {
		t.Fatalf("first save: %d %v", code, saved)
	}
	// A second editor working from the empty mapping is refused.
	if code, out := f.call("PUT", "/price-mapping", map[string]any{"mapping": acceptedMapping(), "expected_digest": empty["digest"]}); code != 409 || errorCode(out) != "PRICE_MAPPING_CONFLICT" {
		t.Fatalf("stale digest: %d %v", code, out)
	}
	if code, out := f.call("PUT", "/price-mapping", map[string]any{"mapping": acceptedMapping(), "expected_digest": ""}); code != 409 || errorCode(out) != "PRICE_MAPPING_CONFLICT" {
		t.Fatalf("empty digest over a saved mapping: %d %v", code, out)
	}
	// Entries keep their status; a rejected draft stays rejected.
	next := acceptedMapping()
	next.Entries = append(next.Entries, pricesync.Entry{SKUID: "CCCC-0001", Model: "model-a", Provider: "google", Meter: usageledger.MeterCacheRead, Status: pricesync.StatusRejected, Note: "storage, not tokens"})
	code, out := f.call("PUT", "/price-mapping", map[string]any{"mapping": next, "expected_digest": saved["digest"]})
	entries, _ := json.Marshal(out["mapping"].(map[string]any)["entries"])
	if code != 200 || out["revision"].(float64) != 2 || !strings.Contains(string(entries), `"status":"rejected"`) {
		t.Fatalf("update: %d %v", code, out)
	}
	for name, bad := range map[string]pricesync.Mapping{
		"accepted without meter": {Version: 1, Entries: []pricesync.Entry{{SKUID: "AAAA-0001", Model: "model-a", Provider: "google", Status: pricesync.StatusAccepted}}},
		"unknown status":         {Version: 1, Entries: []pricesync.Entry{{SKUID: "AAAA-0001", Status: "maybe"}}},
		"duplicate sku":          {Version: 1, Entries: []pricesync.Entry{{SKUID: "AAAA-0001", Status: pricesync.StatusIgnored}, {SKUID: "AAAA-0001", Status: pricesync.StatusIgnored}}},
		"unknown meter":          {Version: 1, Entries: []pricesync.Entry{{SKUID: "AAAA-0001", Model: "model-a", Provider: "google", Meter: "reasoning_tokens", Status: pricesync.StatusProposed}}},
		"unsupported version":    {Version: 2},
	} {
		if code, out := f.call("PUT", "/price-mapping", map[string]any{"mapping": bad, "expected_digest": out["digest"]}); code != 400 || errorCode(out) != "INVALID_PRICE_MAPPING" {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if code, out := f.call("PUT", "/price-mapping", map[string]any{"mapping": next, "expected_digest": out["digest"], "extra": true}); code != 400 {
		t.Fatalf("unknown field: %d %v", code, out)
	}
	// A saved mapping that does not validate is unavailable, never empty.
	rec, err := f.store.Get(context.Background(), "tenant", PriceMappingKind, billingMappingID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Spec = json.RawMessage(`{"version":1,"entries":[{"sku_id":"AAAA-0001","status":"maybe"}]}`)
	if _, err := f.store.Put(context.Background(), rec, rec.Revision); err != nil {
		t.Fatal(err)
	}
	if code, out := f.call("GET", "/price-mapping", nil); code != 503 || errorCode(out) != "PRICE_MAPPING_UNAVAILABLE" {
		t.Fatalf("corrupt mapping: %d %v", code, out)
	}
	if code, out := f.call("POST", "/prices/plan", nil); code != 503 || errorCode(out) != "PRICE_MAPPING_UNAVAILABLE" {
		t.Fatalf("plan over a corrupt mapping: %d %v", code, out)
	}
	if code, out := f.call("PUT", "/price-mapping", map[string]any{"mapping": acceptedMapping(), "expected_digest": ""}); code != 200 {
		t.Fatalf("replace a corrupt mapping: %d %v", code, out)
	}
}

func TestBillingPricePlanAndApply(t *testing.T) {
	f := newBillingFixture(t)
	f.saveMapping(acceptedMapping())
	code, plan := f.call("POST", "/prices/plan", map[string]any{})
	if code != 200 {
		t.Fatalf("plan: %d %v", code, plan)
	}
	prices := plan["prices"].([]any)
	if len(prices) != 1 {
		t.Fatalf("plan prices: %v", plan)
	}
	p := prices[0].(map[string]any)
	proposed := p["proposed"].(map[string]any)
	meters, _ := json.Marshal(proposed["meters"])
	if p["model"] != "model-a" || p["surface"] != "" || p["status"] != "new" || p["current"] != nil || p["price_id"] != "gcp-google-model-a" ||
		string(meters) != `{"input_tokens":{"denominator":4,"numerator":5},"output_tokens":{"denominator":1,"numerator":5}}` {
		t.Fatalf("planned price: %v", p)
	}
	skipped, _ := json.Marshal(plan["skipped"])
	if !strings.Contains(string(skipped), `"sku":"CCCC-0001","status":"unmapped"`) || plan["fetched_at"] != "2026-12-29T09:00:00Z" {
		t.Fatalf("skipped / fetched_at: %v", plan)
	}
	if f.store.KindVersion("tenant", usageledger.PriceKind) != 0 {
		t.Fatal("plan wrote a price")
	}
	for _, tok := range f.google.tokensSeen {
		if tok != "Bearer "+billingTestToken {
			t.Fatalf("Google saw %q, not the server identity", tok)
		}
	}
	code, out := f.call("POST", "/prices/apply", map[string]any{"plan_digest": plan["plan_digest"], "models": []string{"model-a", "model-b"}})
	applied, _ := json.Marshal(out["applied"])
	refused, _ := json.Marshal(out["refused"])
	if code != 200 || string(applied) != `[{"model":"model-a","price_id":"gcp-google-model-a","revision":1}]` || !strings.Contains(string(refused), `"model":"model-b"`) {
		t.Fatalf("apply: %d %v", code, out)
	}
	rec, err := f.store.Get(context.Background(), "tenant", usageledger.PriceKind, "gcp-google-model-a")
	if err != nil {
		t.Fatal(err)
	}
	if price, err := usageledger.DecodePrice(rec.ID, rec.Spec); err != nil || price.Source == nil || price.Source.Catalog != pricesync.SourceCatalog {
		t.Fatalf("stored price: %v %+v", err, price)
	}
	// Planning again finds it unchanged; applying it writes nothing.
	_, again := f.call("POST", "/prices/plan", nil)
	if again["prices"].([]any)[0].(map[string]any)["status"] != "unchanged" {
		t.Fatalf("second plan: %v", again)
	}
	_, out = f.call("POST", "/prices/apply", map[string]any{"plan_digest": again["plan_digest"], "models": []string{"model-a"}})
	if unchanged, _ := json.Marshal(out["unchanged"]); string(unchanged) != `["model-a"]` || len(out["applied"].([]any)) != 0 {
		t.Fatalf("apply unchanged: %v", out)
	}
}

func TestBillingApplyRefusesAStalePlan(t *testing.T) {
	f := newBillingFixture(t)
	digest := f.saveMapping(acceptedMapping())
	_, plan := f.call("POST", "/prices/plan", nil)
	f.google.set(func(g *fakeGoogle) { g.inputNanos = 500000000 }) // the account's price changed
	code, out := f.call("POST", "/prices/apply", map[string]any{"plan_digest": plan["plan_digest"], "models": []string{"model-a"}})
	if code != 409 || errorCode(out) != "PRICE_PLAN_STALE" || f.store.KindVersion("tenant", usageledger.PriceKind) != 0 {
		t.Fatalf("price changed: %d %v", code, out)
	}
	_, plan = f.call("POST", "/prices/plan", nil)
	next := acceptedMapping()
	next.Entries[0].Status = pricesync.StatusRejected
	code, doc := f.call("PUT", "/price-mapping", map[string]any{"mapping": next, "expected_digest": digest})
	if code != 200 {
		t.Fatalf("mapping change: %d %v", code, doc)
	}
	if code, out := f.call("POST", "/prices/apply", map[string]any{"plan_digest": plan["plan_digest"], "models": []string{"model-a"}}); code != 409 || errorCode(out) != "PRICE_PLAN_STALE" {
		t.Fatalf("mapping changed: %d %v", code, out)
	}
	// replace is part of what was reviewed.
	f.call("PUT", "/price-mapping", map[string]any{"mapping": acceptedMapping(), "expected_digest": doc["digest"]})
	_, plan = f.call("POST", "/prices/plan", nil)
	if code, out := f.call("POST", "/prices/apply", map[string]any{"plan_digest": plan["plan_digest"], "models": []string{"model-a"}, "replace": true}); code != 409 || errorCode(out) != "PRICE_PLAN_STALE" {
		t.Fatalf("replace differs from the plan: %d %v", code, out)
	}
	if code, out := f.call("POST", "/prices/apply", map[string]any{"plan_digest": "nope", "models": []string{"model-a"}}); code != 400 {
		t.Fatalf("bad digest: %d %v", code, out)
	}
}

func TestBillingPlanKeepsManualPrices(t *testing.T) {
	f := newBillingFixture(t)
	f.saveMapping(acceptedMapping())
	manual := usageledger.Price{ID: "gcp-google-model-a", ModelID: "model-a", Provider: "google", Currency: "USD", Scale: 6,
		Meters: map[string]usageledger.Rational{usageledger.MeterInput: {Numerator: 1, Denominator: 1}, usageledger.MeterOutput: {Numerator: 2, Denominator: 1}}}
	raw, _ := json.Marshal(manual)
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: usageledger.PriceKind, ID: manual.ID, Spec: raw}, 0); err != nil {
		t.Fatal(err)
	}
	_, plan := f.call("POST", "/prices/plan", nil)
	p := plan["prices"].([]any)[0].(map[string]any)
	if p["status"] != "kept_manual" || p["current"] == nil || !strings.Contains(p["detail"].(string), "did not come from this sync") {
		t.Fatalf("manual price: %v", p)
	}
	code, out := f.call("POST", "/prices/apply", map[string]any{"plan_digest": plan["plan_digest"], "models": []string{"model-a"}})
	if code != 200 || len(out["applied"].([]any)) != 0 || len(out["refused"].([]any)) != 1 {
		t.Fatalf("apply over a manual price: %d %v", code, out)
	}
	// With replace the admin reviews a change, and applying it replaces.
	_, plan = f.call("POST", "/prices/plan", map[string]any{"replace": true})
	if plan["prices"].([]any)[0].(map[string]any)["status"] != "changed" {
		t.Fatalf("replace plan: %v", plan)
	}
	_, out = f.call("POST", "/prices/apply", map[string]any{"plan_digest": plan["plan_digest"], "models": []string{"model-a"}, "replace": true})
	if applied, _ := json.Marshal(out["applied"]); string(applied) != `[{"model":"model-a","price_id":"gcp-google-model-a","revision":2}]` {
		t.Fatalf("replace apply: %v", out)
	}
}

func TestBillingGoogleRefusalsAndOutages(t *testing.T) {
	f := newBillingFixture(t)
	f.saveMapping(acceptedMapping())
	f.google.set(func(g *fakeGoogle) { g.status = http.StatusForbidden })
	code, out := f.call("POST", "/prices/plan", nil)
	if code != 403 || errorCode(out) != "BILLING_PERMISSION_DENIED" || !strings.Contains(errorMessage(out), "billing.billingAccounts.get") {
		t.Fatalf("pricing refused: %d %v", code, out)
	}
	code, out = f.call("POST", "/reconcile", map[string]any{})
	if code != 403 || errorCode(out) != "BILLING_PERMISSION_DENIED" || !strings.Contains(errorMessage(out), "bigquery.jobs.create") || !strings.Contains(errorMessage(out), "bigquery.tables.getData") {
		t.Fatalf("BigQuery refused: %d %v", code, out)
	}
	f.google.set(func(g *fakeGoogle) { g.status = http.StatusInternalServerError })
	if code, out := f.call("POST", "/prices/plan", nil); code != 502 || errorCode(out) != "UPSTREAM_UNAVAILABLE" {
		t.Fatalf("pricing error: %d %v", code, out)
	}
	f.server.Close()
	if code, out := f.call("POST", "/prices/plan", nil); code != 502 || errorCode(out) != "UPSTREAM_UNAVAILABLE" {
		t.Fatalf("pricing unreachable: %d %v", code, out)
	}
	if code, out := f.call("POST", "/reconcile", map[string]any{}); code != 502 || errorCode(out) != "UPSTREAM_UNAVAILABLE" {
		t.Fatalf("BigQuery unreachable: %d %v", code, out)
	}
	f.h.Pricing = func(context.Context) (*pricesync.Client, error) { return nil, io.EOF }
	if code, out := f.call("POST", "/prices/plan", nil); code != 503 || errorCode(out) != "BILLING_NOT_CONFIGURED" || !strings.Contains(errorMessage(out), "no Google identity") {
		t.Fatalf("no identity: %d %v", code, out)
	}
}

func TestBillingDraftUsesTheAccessPointAndStoresNothing(t *testing.T) {
	f := newBillingFixture(t)
	m := acceptedMapping()
	f.saveMapping(m)
	f.h.Gateway = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.gateway = append(f.gateway, r)
		if r.URL.Path != "/ap/team/v1/chat/completions" || r.Header.Get("Authorization") != billingAdminToken {
			t.Errorf("drafting call %s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "model-x" || len(req.Messages) != 2 ||
			!strings.Contains(req.Messages[1].Content, "CCCC-0001") || strings.Contains(req.Messages[1].Content, "AAAA-0001") || strings.Contains(req.Messages[1].Content, billingTestAccount) {
			t.Errorf("drafting request: %v %+v", err, req)
		}
		content := `{"mappings":[{"sku_id":"CCCC-0001","model":"model-a","provider":"google","meter":"cache_read_tokens","confidence":0.4,"reason":"cache"},{"sku_id":"ZZZZ-0001","model":"model-z","provider":"google","meter":"input_tokens","confidence":1,"reason":"invented"}]}`
		reply, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(reply)
	})
	code, out := f.call("POST", "/price-mapping/draft", map[string]string{"access_point": "team", "model": "model-x"})
	proposed, _ := json.Marshal(out["proposed"])
	if code != 200 || len(f.gateway) != 1 || !strings.Contains(string(proposed), `"sku_id":"CCCC-0001"`) || !strings.Contains(string(proposed), `"status":"proposed"`) || strings.Contains(string(proposed), "ZZZZ") {
		t.Fatalf("draft: %d %v", code, out)
	}
	if rec, err := f.store.Get(context.Background(), "tenant", PriceMappingKind, billingMappingID); err != nil || rec.Revision != 1 {
		t.Fatalf("the draft was stored: %v %d", err, rec.Revision)
	}
	for _, bad := range []map[string]string{{"access_point": "", "model": "m"}, {"access_point": "a/../b", "model": "m"}, {"access_point": "team"}} {
		if code, _ := f.call("POST", "/price-mapping/draft", bad); code != 400 {
			t.Errorf("draft %v: %d", bad, code)
		}
	}
	f.h.Gateway = nil
	if code, out := f.call("POST", "/price-mapping/draft", map[string]string{"access_point": "team", "model": "model-x"}); code != 503 || errorCode(out) != "DRAFTING_UNAVAILABLE" {
		t.Fatalf("no gateway: %d %v", code, out)
	}
}

func TestLimitDraftBoundsTheSKUsSent(t *testing.T) {
	snap := pricesync.Snapshot{SKUs: []pricesync.SKU{{ID: "D"}, {ID: "A"}, {ID: "C"}, {ID: "B"}, {ID: "C"}}}
	m := pricesync.Mapping{Version: 1, Entries: []pricesync.Entry{{SKUID: "B", Status: pricesync.StatusIgnored}}}
	got, left := limitDraft(snap, m, 2)
	ids := []string{}
	for _, s := range got.SKUs {
		ids = append(ids, s.ID)
	}
	if strings.Join(ids, ",") != "A,B,C,C" || left != 1 || len(snap.SKUs) != 5 || snap.SKUs[0].ID != "D" {
		t.Fatalf("kept %v, left %d, input %v", ids, left, snap.SKUs)
	}
}

func TestBillingGatewayServesInProcessWithTheCallersCredential(t *testing.T) {
	from := httptest.NewRequest("POST", "/api/v1/billing/price-mapping/draft", nil)
	from.Header.Set("Authorization", billingAdminToken)
	from.RemoteAddr = "192.0.2.7:4100"
	var seen *http.Request
	g := billingGateway{from: from, handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		if chi.RouteContext(r.Context()) != nil || GetWIFIdentity(r.Context()) != nil {
			t.Error("the drafting request inherited the billing request's context")
		}
		w.WriteHeader(201)
		_, _ = io.WriteString(w, "ok")
	})}
	from = from.WithContext(context.WithValue(from.Context(), keyWIFIdentity, &models.WIFIdentity{PrincipalID: "admin"}))
	g.from = from
	req, _ := http.NewRequestWithContext(from.Context(), "POST", draftHost+"/ap/team/v1/chat/completions", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer something-else")
	resp, err := g.RoundTrip(req)
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("round trip: %v %+v", err, resp)
	}
	_ = resp.Body.Close()
	if seen.URL.Path != "/ap/team/v1/chat/completions" || seen.Header.Values("Authorization")[0] != billingAdminToken || len(seen.Header.Values("Authorization")) != 1 || seen.RemoteAddr != from.RemoteAddr {
		t.Fatalf("in-process request: %s %v %s", seen.URL.Path, seen.Header, seen.RemoteAddr)
	}
}

func TestBillingReconcileReadsTheExportAndTheLedger(t *testing.T) {
	f := newBillingFixture(t)
	f.google.set(func(g *fakeGoogle) {
		g.bqRows = `{"f":[{"v":"2026-12-26"},{"v":"ide"},{"v":"vertex-main"},{"v":"USD"},{"v":"10.00"},{"v":"0"},{"v":"4"}]}`
	})
	code, out := f.call("POST", "/reconcile", map[string]any{"since": "72h", "tolerance": "2%", "compare": "net"})
	if code != 200 || out["table"] != billingTestTable || out["job_project"] != "billing-project" || out["compare"] != "net" || out["ok"] != false ||
		out["since"] != "2026-12-26T09:00:00Z" || out["until"] != "2026-12-29T09:00:00Z" {
		t.Fatalf("reconcile: %d %v", code, out)
	}
	rows := out["rows"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["status"] != billingreconcile.StatusOutside || f.google.bqQueries != 1 {
		t.Fatalf("rows: %v", rows)
	}
	for _, bad := range []map[string]any{{"since": "-1h"}, {"since": "400d"}, {"compare": "both"}, {"tolerance": "200%"}, {"since": "1h", "until": "2h"}, {"extra": 1}} {
		if code, out := f.call("POST", "/reconcile", bad); code != 400 {
			t.Errorf("reconcile %v: %d %v", bad, code, out)
		}
	}
	f.h.Ledger = nil
	if code, out := f.call("POST", "/reconcile", nil); code != 503 || errorCode(out) != "USAGE_LEDGER_UNAVAILABLE" {
		t.Fatalf("no ledger: %d %v", code, out)
	}
}

func TestSetupChecksReportBillingNotConfigured(t *testing.T) {
	if got := billingChecks(nil); len(got) != 0 {
		t.Fatalf("no settings known: %v", got)
	}
	if got := billingChecks(&BillingSettings{Account: billingTestAccount, ExportTable: billingTestTable}); len(got) != 0 {
		t.Fatalf("configured: %v", got)
	}
	got := billingChecks(&BillingSettings{Account: billingTestAccount})
	if len(got) != 1 || got[0].Code != SetupBillingNotConfigured || got[0].Severity != SetupSeverityInfo || got[0].Subject != BillingExportTableSetting || !strings.Contains(got[0].Fix, "AIPLEX_BILLING_EXPORT_TABLE") {
		t.Fatalf("partly configured: %+v", got)
	}
}
