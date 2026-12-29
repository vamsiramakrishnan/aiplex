package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/oauth2"

	"github.com/vamsiramakrishnan/aiplex/pkg/pricesync"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const syncAccount = "AAAAAA-BBBBBB-CCCCCC"

func fakeGooglePricing(t *testing.T) {
	t.Helper()
	sku := func(id, name string) string {
		return fmt.Sprintf(`{"name":"billingAccounts/%s/skus/%s","skuId":"%s","displayName":"%s","service":"services/%s"}`, syncAccount, id, id, name, vertexAIServiceID)
	}
	price := func(id, units string, nanos int) string {
		return fmt.Sprintf(`{"name":"billingAccounts/%s/skus/%s/price","currencyCode":"USD","valueType":"rate","rate":{"unitInfo":{"unit":"count","unitDescription":"count","unitQuantity":{"value":"1000000"}},"tiers":[{"startAmount":{"value":"0"},"listPrice":{"currencyCode":"USD","units":"9"},"contractPrice":{"currencyCode":"USD","units":"%s","nanos":%d}}]}}`, syncAccount, id, units, nanos)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1beta/billingAccounts/" + syncAccount + "/skus":
			fmt.Fprintf(w, `{"billingAccountSkus":[%s,%s,%s]}`, sku("AAAA-0001", "Gemini X Pro Input Text Tokens"), sku("AAAA-0002", "Gemini X Pro Output Text Tokens"), sku("CCCC-0001", "Gemini X Pro Context Cache Storage"))
		case "/v1beta/billingAccounts/" + syncAccount + "/skus/-/prices":
			fmt.Fprintf(w, `{"billingAccountPrices":[%s,%s]}`, price("AAAA-0001", "1", 125000000), price("AAAA-0002", "9", 0))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	old := newPricingClient
	newPricingClient = func(context.Context, string, string) (*pricesync.Client, error) {
		return &pricesync.Client{HTTP: srv.Client(), Endpoint: srv.URL, Tokens: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "google-token"})}, nil
	}
	t.Cleanup(func() { newPricingClient = old })
}

type syncAPI struct {
	mu       sync.Mutex
	existing string
	puts     map[string]json.RawMessage
	drafts   []string
	reply    string
}

func (a *syncAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/prices/":
		w.Write([]byte(a.existing))
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/usage/prices/"):
		body, _ := io.ReadAll(r.Body)
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/usage/prices/")
		a.puts[id] = body
		w.Write([]byte(`{"id":"` + id + `","revision":3,"spec":` + string(body) + `}`))
	case r.Method == http.MethodPost && r.URL.Path == "/ap/team/v1/chat/completions":
		body, _ := io.ReadAll(r.Body)
		a.drafts = append(a.drafts, string(body))
		content, _ := json.Marshal(a.reply)
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` + string(content) + `}}]}`))
	default:
		http.NotFound(w, r)
	}
}

func TestPriceSyncDraftsThenAppliesOnlyAccepted(t *testing.T) {
	fakeGooglePricing(t)
	api := &syncAPI{existing: "[]", puts: map[string]json.RawMessage{}, reply: `{"mappings":[
	 {"sku_id":"AAAA-0001","model":"gemini-x-pro","provider":"google","meter":"input_tokens","confidence":0.9,"reason":"input"},
	 {"sku_id":"AAAA-0002","model":"gemini-x-pro","provider":"google","meter":"output_tokens","confidence":0.9,"reason":"output"},
	 {"sku_id":"CCCC-0001","model":"gemini-x-pro","provider":"google","meter":"price_override","confidence":1,"reason":"x"}]}`}
	server := httptest.NewServer(api)
	defer server.Close()
	mapping := filepath.Join(t.TempDir(), "prices-mapping.yaml")

	out, err := runUsage(t, server, "table", "prices", "sync", "--billing-account", syncAccount, "--mapping", mapping, "--draft-with", "team/drafter", "--apply", "--yes")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(api.puts) != 0 {
		t.Fatalf("drafts were applied: %v", api.puts)
	}
	if len(api.drafts) != 1 || strings.Contains(api.drafts[0], syncAccount) || strings.Contains(api.drafts[0], "google-token") {
		t.Fatalf("draft requests = %v", api.drafts)
	}
	for _, want := range []string{"2 proposed, 1 dropped", "dropped CCCC-0001", "proposed", "No price passes the checks"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	raw, err := os.ReadFile(mapping)
	if err != nil || strings.Count(string(raw), "    status: proposed") != 2 {
		t.Fatalf("mapping file:\n%s (%v)", raw, err)
	}

	// A plan without --apply writes nothing.
	out, err = runUsage(t, server, "table", "prices", "sync", "--billing-account", syncAccount, "--mapping", mapping, "--accept", "AAAA-0001", "--accept", "AAAA-0002")
	if err != nil || len(api.puts) != 0 || !strings.Contains(out, "Plan only") || !strings.Contains(out, "USD 1.125 per 1M tokens (contract price") {
		t.Fatalf("plan: %v puts=%v\n%s", err, api.puts, out)
	}
	out, err = runUsage(t, server, "table", "prices", "sync", "--billing-account", syncAccount, "--mapping", mapping, "--apply", "--yes")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	body, ok := api.puts["gcp-google-gemini-x-pro"]
	if !ok || !strings.Contains(out, "created") {
		t.Fatalf("puts = %v\n%s", api.puts, out)
	}
	var p usageledger.Price
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatal(err)
	}
	if p.Meters[usageledger.MeterInput] != (usageledger.Rational{Numerator: 9, Denominator: 8}) || p.Source == nil || p.Source.Catalog != pricesync.SourceCatalog {
		t.Fatalf("price = %+v", p)
	}
}

func TestPriceSyncNeverOverwritesAnotherPrice(t *testing.T) {
	fakeGooglePricing(t)
	existing := `[{"id":"gcp-google-gemini-x-pro","revision":2,"spec":{"id":"gcp-google-gemini-x-pro","model_id":"gemini-x-pro","provider":"google","currency":"USD","scale":6,"meters":{"input_tokens":{"numerator":1,"denominator":1}}}}]`
	api := &syncAPI{existing: existing, puts: map[string]json.RawMessage{}}
	server := httptest.NewServer(api)
	defer server.Close()
	mapping := filepath.Join(t.TempDir(), "prices-mapping.yaml")
	m := pricesync.Mapping{Version: 1, Entries: []pricesync.Entry{
		{SKUID: "AAAA-0001", Model: "gemini-x-pro", Provider: "google", Meter: "input_tokens", Status: pricesync.StatusAccepted},
		{SKUID: "AAAA-0002", Model: "gemini-x-pro", Provider: "google", Meter: "output_tokens", Status: pricesync.StatusAccepted},
	}}
	if err := pricesync.SaveMapping(mapping, m); err != nil {
		t.Fatal(err)
	}
	out, err := runUsage(t, server, "table", "prices", "sync", "--billing-account", syncAccount, "--mapping", mapping, "--apply", "--yes")
	if err != nil || len(api.puts) != 0 || !strings.Contains(out, "did not come from this sync") {
		t.Fatalf("%v puts=%v\n%s", err, api.puts, out)
	}
}

func TestPriceSyncRejectsBadArguments(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	for _, args := range [][]string{
		{"--billing-account", "nope"},
		{"--billing-account", syncAccount, "--service", `x" OR 1`},
		{"--billing-account", syncAccount, "--draft-with", "no-model"},
	} {
		if _, err := runUsage(t, server, "table", append([]string{"prices", "sync"}, args...)...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

func TestClassifySyncKeepsEditedPrices(t *testing.T) {
	synced := &usageledger.PriceSource{Catalog: pricesync.SourceCatalog}
	p := usageledger.Price{ID: "gcp-google-m", ModelID: "m", Provider: "google", Currency: "USD", Scale: 6,
		Meters: map[string]usageledger.Rational{"input_tokens": {Numerator: 1, Denominator: 1}, "output_tokens": {Numerator: 2, Denominator: 1}}, Source: synced}
	older := p
	older.Meters = map[string]usageledger.Rational{"input_tokens": {Numerator: 3, Denominator: 1}, "output_tokens": {Numerator: 2, Denominator: 1}}
	discounted := older
	discounted.Discounts = []usageledger.ContractDiscount{{ID: "d", PercentBasisPoints: 100}}
	other := older
	other.Source = nil
	cover := older
	cover.ID, cover.Source = "hand-written", nil
	for name, tc := range map[string]struct {
		existing usageledger.Price
		replace  bool
		want     string
	}{
		"identical":           {p, false, "unchanged"},
		"synced before":       {older, false, "replace"},
		"discount added":      {discounted, false, "exists"},
		"discount, --replace": {discounted, true, "replace"},
		"hand written":        {other, false, "exists"},
		"covers same model":   {cover, false, "conflict"},
	} {
		got, _, _ := classifySync(p, []aiplex.ModelPriceResource{{ID: tc.existing.ID, Revision: 4, Price: tc.existing}}, tc.replace)
		if got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}
