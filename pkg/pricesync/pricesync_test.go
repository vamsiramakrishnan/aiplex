package pricesync

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const (
	testAccount = "AAAAAA-BBBBBB-CCCCCC"
	testService = "C7E2-9256-1C43"
	testToken   = "ya29.secret-test-token"
)

// fakePricing serves realistic Pricing API shapes. Prices come in two pages.
func fakePricing(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	sku := func(id, name string) map[string]any {
		return map[string]any{
			"name": "billingAccounts/" + testAccount + "/skus/" + id, "skuId": id, "displayName": name,
			"service":         "services/" + testService,
			"productTaxonomy": map[string]any{"taxonomyCategories": []any{map[string]any{"category": "GCP"}}},
			"geoTaxonomy":     map[string]any{"type": "GLOBAL"},
		}
	}
	price := func(id, unit, desc, qty string, tiers ...map[string]any) map[string]any {
		return map[string]any{
			"name": "billingAccounts/" + testAccount + "/skus/" + id + "/price", "currencyCode": "USD", "valueType": "rate",
			"rate": map[string]any{
				"unitInfo":        map[string]any{"unit": unit, "unitDescription": desc, "unitQuantity": map[string]any{"value": qty}},
				"aggregationInfo": map[string]any{"level": "ACCOUNT", "interval": "MONTHLY"},
				"tiers":           tiers,
			},
			"priceReason": map[string]any{"type": "fixed-discount"},
		}
	}
	tier := func(start, units string, nanos int64, contract bool) map[string]any {
		m := map[string]any{"currencyCode": "USD", "units": units, "nanos": nanos}
		t := map[string]any{"startAmount": map[string]any{"value": start}, "listPrice": map[string]any{"currencyCode": "USD", "units": "9", "nanos": 0}}
		if contract {
			t["contractPrice"] = m
			t["effectiveDiscountPercent"] = map[string]any{"value": "10"}
		} else {
			t["listPrice"] = m
		}
		return t
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"code":401,"message":"Request had invalid authentication credentials.","status":"UNAUTHENTICATED"}}`))
			return
		}
		switch r.URL.Path {
		case "/v1beta/billingAccounts/" + testAccount + "/skus":
			if got := r.URL.Query().Get("filter"); got != `service="services/`+testService+`"` {
				t.Errorf("filter = %q", got)
			}
			writeJSON(w, map[string]any{"billingAccountSkus": []any{
				sku("AAAA-0001", "Gemini X Pro Input Text Tokens"),
				sku("AAAA-0002", "Gemini X Pro Output Text Tokens"),
				sku("AAAA-0003", "Gemini X Pro Cached Input Text Tokens"),
				sku("BBBB-0001", "Gemini X Lite Input Characters"),
				sku("BBBB-0002", "Gemini X Lite Output Text Tokens"),
				sku("CCCC-0001", "Gemini X Pro Context Cache Storage"),
				sku("DDDD-0001", "Gemini X Flash Input Text Tokens"),
			}})
		case "/v1beta/billingAccounts/" + testAccount + "/skus/-/prices":
			if r.URL.Query().Get("pageToken") == "" {
				writeJSON(w, map[string]any{"billingAccountPrices": []any{
					price("AAAA-0001", "count", "count", "1000000", tier("0", "1", 125000000, true)),
					price("AAAA-0002", "count", "count", "1000000", tier("0", "9", 0, true)),
					price("AAAA-0003", "count", "count", "1000", tier("0", "0", 312500, false)),
				}, "nextPageToken": "page-2"})
				return
			}
			writeJSON(w, map[string]any{"billingAccountPrices": []any{
				price("BBBB-0001", "count", "count", "1000", tier("0", "0", 18750, false)),
				price("BBBB-0002", "count", "count", "1000000", tier("0", "0", 300000000, false)),
				price("CCCC-0001", "GiBy.h", "gibibyte hour", "1", tier("0", "4", 500000000, false)),
				price("DDDD-0001", "count", "count", "1000000", tier("0", "0", 100000000, false), tier("1000000000", "0", 50000000, false)),
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func testClient(srv *httptest.Server, token string) *Client {
	return &Client{HTTP: srv.Client(), Endpoint: srv.URL, Tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token, TokenType: "Bearer"})}
}

func testCatalog(t *testing.T) *pricecatalog.Catalog {
	t.Helper()
	raw := `{"meta":{"catalog":"test"},"entries":[{"provider":"google","model":"gemini-x-pro","mode":"chat","upstream":"x","per_mtok":{"input":"1.25","output":"10","cache_read":"0.3125"}}]}`
	c, err := pricecatalog.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func fetch(t *testing.T, m Mapping) (Input, Plan) {
	t.Helper()
	srv, _ := fakePricing(t)
	c := testClient(srv, testToken)
	ctx := context.Background()
	skus, err := c.ListSKUs(ctx, testAccount, testService)
	if err != nil {
		t.Fatal(err)
	}
	prices, bad, err := c.ListPrices(ctx, testAccount)
	if err != nil {
		t.Fatal(err)
	}
	in := Input{BillingAccount: testAccount, FetchedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), SKUs: skus, Prices: prices, PriceErrors: bad, Mapping: m, Catalog: testCatalog(t)}
	return in, Build(in)
}

func accepted(sku, desc, model, meter string) Entry {
	return Entry{SKUID: sku, SKUDescription: desc, Model: model, Provider: "google", Meter: meter, Status: StatusAccepted}
}

func unpricedBy(p Plan) map[string]Unpriced {
	out := map[string]Unpriced{}
	for _, u := range p.Unpriced {
		key := u.SKU
		if u.Model != "" {
			key = "model:" + u.Model
		}
		out[key] = u
	}
	return out
}

func TestSyncPlansExactContractPricesAndListsTheRest(t *testing.T) {
	m := Mapping{Version: 1, Entries: []Entry{
		accepted("AAAA-0001", "Gemini X Pro Input Text Tokens", "gemini-x-pro", usageledger.MeterInput),
		accepted("AAAA-0002", "Gemini X Pro Output Text Tokens", "gemini-x-pro", usageledger.MeterOutput),
		accepted("AAAA-0003", "", "gemini-x-pro", usageledger.MeterCacheRead),
		accepted("BBBB-0001", "", "gemini-x-lite", usageledger.MeterInput),
		accepted("BBBB-0002", "", "gemini-x-lite", usageledger.MeterOutput),
		{SKUID: "CCCC-0001", Status: StatusIgnored},
		{SKUID: "DDDD-0001", Model: "gemini-x-flash", Provider: "google", Meter: usageledger.MeterInput, Status: StatusProposed},
		accepted("EEEE-0001", "", "gemini-x-gone", usageledger.MeterInput),
	}}
	_, plan := fetch(t, m)
	if len(plan.Prices) != 1 {
		t.Fatalf("prices = %+v, unpriced = %+v", plan.Prices, plan.Unpriced)
	}
	p := plan.Prices[0].Price
	if p.ID != "gcp-google-gemini-x-pro" || p.ModelID != "gemini-x-pro" || p.Provider != "google" || p.Currency != "USD" {
		t.Fatalf("price = %+v", p)
	}
	// 1.125 USD per 1M tokens at scale 6 is 1.125 millionths per token = 9/8.
	want := map[string]usageledger.Rational{
		usageledger.MeterInput:     {Numerator: 9, Denominator: 8},
		usageledger.MeterOutput:    {Numerator: 9, Denominator: 1},
		usageledger.MeterCacheRead: {Numerator: 5, Denominator: 16}, // 0.0003125 USD per 1K tokens
	}
	for meter, r := range want {
		if p.Meters[meter] != r {
			t.Errorf("%s = %+v, want %+v", meter, p.Meters[meter], r)
		}
	}
	if p.Source == nil || p.Source.Catalog != SourceCatalog || !strings.Contains(p.Source.Commit, "AAAA-0001") || !strings.Contains(p.Source.SourceURL, testAccount) || p.Source.RetrievedAt != "2026-12-01T00:00:00Z" {
		t.Fatalf("source = %+v", p.Source)
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	un := unpricedBy(plan)
	for key, status := range map[string]string{
		"BBBB-0001":           "invalid",    // characters
		"model:gemini-x-lite": "incomplete", // lost its input meter
		"CCCC-0001":           "ignored",
		"DDDD-0001":           "proposed",
	} {
		if un[key].Status != status {
			t.Errorf("%s: status %q, want %q (%+v)", key, un[key].Status, status, un[key])
		}
	}
	if !strings.Contains(un["BBBB-0001"].Reason, "character") {
		t.Errorf("character reason = %q", un["BBBB-0001"].Reason)
	}
	if !hasWarning(plan, "EEEE-0001") {
		t.Errorf("no warning for the retired SKU: %v", plan.Warnings)
	}
	if hasWarning(plan, "differs by more than") {
		t.Errorf("unexpected disagreement: %v", plan.Warnings)
	}
}

func hasWarning(p Plan, s string) bool {
	for _, w := range p.Warnings {
		if strings.Contains(w, s) {
			return true
		}
	}
	return false
}

func TestSyncRefusesUnsafeMappings(t *testing.T) {
	base := []Entry{
		accepted("AAAA-0001", "", "gemini-x-pro", usageledger.MeterInput),
		accepted("AAAA-0002", "", "gemini-x-pro", usageledger.MeterOutput),
	}
	cases := map[string]struct {
		entries []Entry
		key     string
		status  string
		reason  string
	}{
		"two SKUs one meter":  {append(append([]Entry{}, base...), accepted("AAAA-0003", "", "gemini-x-pro", usageledger.MeterInput)), "model:gemini-x-pro", "conflict", "both map to input_tokens"},
		"SKU mapped twice":    {append(append([]Entry{}, base...), accepted("AAAA-0001", "", "gemini-x-other", usageledger.MeterInput)), "AAAA-0001", "invalid", "more than once"},
		"meter outside list":  {[]Entry{accepted("AAAA-0001", "", "gemini-x-pro", usageledger.MeterReasoning), base[1]}, "AAAA-0001", "invalid", "is not one of"},
		"unknown provider":    {[]Entry{{SKUID: "AAAA-0001", Model: "gemini-x-pro", Provider: "someone", Meter: usageledger.MeterInput, Status: StatusAccepted}, base[1]}, "AAAA-0001", "invalid", "provider"},
		"description changed": {[]Entry{accepted("AAAA-0001", "Gemini X Pro Input Text Tokens (old)", "gemini-x-pro", usageledger.MeterInput), base[1]}, "AAAA-0001", "invalid", "changed since it was reviewed"},
		"tiered price":        {[]Entry{accepted("DDDD-0001", "", "gemini-x-flash", usageledger.MeterInput)}, "DDDD-0001", "invalid", "tiers"},
		"non-token unit":      {[]Entry{accepted("CCCC-0001", "", "gemini-x-pro", usageledger.MeterCacheWrite)}, "CCCC-0001", "invalid", "not a token unit"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, plan := fetch(t, Mapping{Version: 1, Entries: tc.entries})
			got := unpricedBy(plan)[tc.key]
			if got.Status != tc.status || !strings.Contains(got.Reason, tc.reason) {
				t.Fatalf("%s = %+v, want %s containing %q (all: %+v)", tc.key, got, tc.status, tc.reason, plan.Unpriced)
			}
			for _, p := range plan.Prices {
				for meter, r := range p.Price.Meters {
					if r.Denominator <= 0 {
						t.Fatalf("%s has an invalid rate for %s", p.Price.ID, meter)
					}
				}
			}
		})
	}
}

func TestSyncWarnsOnCatalogueDisagreement(t *testing.T) {
	in, _ := fetch(t, Mapping{})
	raw := `{"meta":{"catalog":"test"},"entries":[{"provider":"google","model":"gemini-x-pro","mode":"chat","upstream":"x","per_mtok":{"input":"0.5","output":"10"}}]}`
	c, err := pricecatalog.Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	in.Catalog = c
	in.Mapping = Mapping{Version: 1, Entries: []Entry{
		accepted("AAAA-0001", "", "gemini-x-pro", usageledger.MeterInput),
		accepted("AAAA-0002", "", "gemini-x-pro", usageledger.MeterOutput),
	}}
	plan := Build(in)
	if len(plan.Prices) != 1 || !hasWarning(plan, "input_tokens: synced 1.125") {
		t.Fatalf("prices %d, warnings %v", len(plan.Prices), plan.Warnings)
	}
}

func TestSyncRequiresCredentialsAndNeverLeaksToken(t *testing.T) {
	srv, _ := fakePricing(t)
	_, err := testClient(srv, "wrong-"+testToken).ListSKUs(context.Background(), testAccount, testService)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatal("the error carries the token")
	}
}

func TestMoneyAndRationalConversionIsExact(t *testing.T) {
	cases := []struct {
		units string
		nanos int64
		qty   string
		want  usageledger.Rational
	}{
		{"0", 75000000, "1000000", usageledger.Rational{Numerator: 3, Denominator: 40}}, // 0.075 per 1M
		{"0", 1, "1", usageledger.Rational{Numerator: 1, Denominator: 1000}},            // 1 nano per token
		{"2", 500000000, "1000", usageledger.Rational{Numerator: 2500, Denominator: 1}}, // 2.5 per 1K
		{"0", 333333333, "1000000", usageledger.Rational{Numerator: 333333333, Denominator: 1000000000}},
		{"15", 0, "1000000", usageledger.Rational{Numerator: 15, Denominator: 1}},
	}
	for _, c := range cases {
		p := SKUPrice{Unit: "count", UnitQuantity: c.qty, CurrencyCode: "USD", Tiers: []Tier{{Start: "0", ListPrice: &Money{CurrencyCode: "USD", Units: c.units, Nanos: c.nanos}}}}
		exact, cur, basis, err := PerUnit(p, "Input Tokens")
		if err != nil || cur != "USD" || basis != "list" {
			t.Fatalf("%+v: %v %s %s", c, err, cur, basis)
		}
		got, err := ToRational(exact, Scale)
		if err != nil || got != c.want {
			t.Errorf("%+v: got %+v (%v), want %+v", c, got, err, c.want)
		}
		back := new(big.Rat).SetFrac64(got.Numerator, got.Denominator)
		qty, _ := new(big.Rat).SetString(c.qty)
		back.Mul(back, qty)
		back.Quo(back, big.NewRat(1_000_000, 1))
		money, _ := MoneyRat(Money{Units: c.units, Nanos: c.nanos})
		if back.Cmp(money) != 0 {
			t.Errorf("%+v: round trip %s != %s", c, back.RatString(), money.RatString())
		}
	}
	for name, m := range map[string]Money{
		"opposite signs": {Units: "1", Nanos: -1},
		"nanos too big":  {Units: "0", Nanos: 1_000_000_000},
		"not integer":    {Units: "1.5"},
		"negative":       {Units: "-1", Nanos: 0},
	} {
		if _, err := MoneyRat(m); err == nil {
			t.Errorf("%s: accepted %+v", name, m)
		}
	}
	for name, p := range map[string]SKUPrice{
		"zero quantity":    {Unit: "count", UnitQuantity: "0", Tiers: []Tier{{Start: "0", ListPrice: &Money{CurrencyCode: "USD", Units: "1"}}}},
		"missing quantity": {Unit: "count", Tiers: []Tier{{Start: "0", ListPrice: &Money{CurrencyCode: "USD", Units: "1"}}}},
		"no price":         {Unit: "count", UnitQuantity: "1", Tiers: []Tier{{Start: "0"}}},
		"bad currency":     {Unit: "count", UnitQuantity: "1", Tiers: []Tier{{Start: "0", ListPrice: &Money{CurrencyCode: "usd", Units: "1"}}}},
		"currency differs": {Unit: "count", UnitQuantity: "1", CurrencyCode: "EUR", Tiers: []Tier{{Start: "0", ListPrice: &Money{CurrencyCode: "USD", Units: "1"}}}},
		"tier not at 0":    {Unit: "count", UnitQuantity: "1", Tiers: []Tier{{Start: "5", ListPrice: &Money{CurrencyCode: "USD", Units: "1"}}}},
		"not a rate":       {ValueType: "flat", Unit: "count", UnitQuantity: "1", Tiers: []Tier{{Start: "0", ListPrice: &Money{CurrencyCode: "USD", Units: "1"}}}},
		"no unit":          {UnitQuantity: "1", Tiers: []Tier{{Start: "0", ListPrice: &Money{CurrencyCode: "USD", Units: "1"}}}},
	} {
		if _, _, _, err := PerUnit(p, "Input Tokens"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A generic count unit needs the SKU text to say tokens.
	p := SKUPrice{Unit: "count", UnitQuantity: "1", Tiers: []Tier{{Start: "0", ListPrice: &Money{CurrencyCode: "USD", Units: "1"}}}}
	if _, _, _, err := PerUnit(p, "Grounding requests"); err == nil {
		t.Error("a count of requests was accepted as tokens")
	}
	// A value that does not fit int64 is refused, not rounded.
	tiny := new(big.Rat).SetFrac(big.NewInt(1), new(big.Int).Exp(big.NewInt(10), big.NewInt(30), nil))
	if _, err := ToRational(tiny, Scale); err == nil {
		t.Error("an unrepresentable rate was accepted")
	}
}

func TestMappingRoundTripAndStrictness(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prices-mapping.yaml")
	m, err := LoadMapping(path)
	if err != nil || len(m.Entries) != 0 {
		t.Fatalf("missing file: %+v %v", m, err)
	}
	m.Entries = []Entry{{SKUID: "BBBB-0001", Status: StatusIgnored}, {SKUID: "AAAA-0001", Model: "gemini-x-pro", Provider: "google", Meter: "input_tokens", Status: StatusProposed}}
	if missing := m.Accept([]string{"AAAA-0001", "ZZZZ-0001"}); len(missing) != 1 || missing[0] != "ZZZZ-0001" {
		t.Fatalf("missing = %v", missing)
	}
	if err := SaveMapping(path, m); err != nil {
		t.Fatal(err)
	}
	back, err := LoadMapping(path)
	if err != nil || len(back.Entries) != 2 || back.Entries[0].SKUID != "AAAA-0001" || back.Entries[0].Status != StatusAccepted {
		t.Fatalf("round trip: %+v %v", back, err)
	}
	for name, raw := range map[string]string{
		"unknown field": "version: 1\nentries:\n  - sku_id: A-1\n    status: accepted\n    price: 0\n",
		"bad status":    "version: 1\nentries:\n  - sku_id: A-1\n    status: approved\n",
		"bad version":   "version: 2\nentries: []\n",
		"bad sku":       "version: 1\nentries:\n  - sku_id: \"a b\"\n    status: ignored\n",
	} {
		if _, err := ParseMapping([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("#", MaxMappingBytes+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadMapping(path); err == nil {
		t.Error("an oversized mapping file was accepted")
	}
}

func TestIdentifiersAreValidated(t *testing.T) {
	if id, err := NormalizeBillingAccount("billingAccounts/aaaaaa-bbbbbb-cccccc"); err != nil || id != testAccount {
		t.Fatalf("%q %v", id, err)
	}
	for _, bad := range []string{"", "AAAAAA", `AAAAAA-BBBBBB-CCCCCC"`, "../x"} {
		if _, err := NormalizeBillingAccount(bad); err == nil {
			t.Errorf("billing account %q accepted", bad)
		}
	}
	if _, err := NormalizeService(`C7E2-9256-1C43" OR service="x`); err == nil {
		t.Error("a filter injection was accepted as a service id")
	}
	if id, err := NormalizeService("services/c7e2-9256-1c43"); err != nil || id != testService {
		t.Fatalf("%q %v", id, err)
	}
}

func TestPaginationStopsOnRepeatedToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"billingAccountSkus": []any{}, "nextPageToken": "same"})
	}))
	defer srv.Close()
	_, err := testClient(srv, testToken).ListSKUs(context.Background(), testAccount, testService)
	if err == nil || !strings.Contains(err.Error(), "repeated") {
		t.Fatalf("err = %v", err)
	}
}

func TestPriceListKeepsUnreadablePricesOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"billingAccountPrices":[
		 {"name":"billingAccounts/`+testAccount+`/skus/AAAA-0001/price","currencyCode":"USD","rate":{"tiers":[{"listPrice":{"units":"x"}}]}},
		 {"name":"billingAccounts/`+testAccount+`/skus/AAAA-0002/price","currencyCode":"USD","rate":{"tiers":[{"listPrice":{"units":"1"}}]}},
		 {"name":"billingAccounts/`+testAccount+`/skus/AAAA-0002/price","currencyCode":"USD","rate":{"tiers":[{"listPrice":{"units":"2"}}]}}]}`)
	}))
	defer srv.Close()
	prices, bad, err := testClient(srv, testToken).ListPrices(context.Background(), testAccount)
	if err != nil {
		t.Fatal(err)
	}
	if len(prices) != 0 || bad["AAAA-0001"] == "" || bad["AAAA-0002"] == "" {
		t.Fatalf("prices %+v bad %+v", prices, bad)
	}
}
