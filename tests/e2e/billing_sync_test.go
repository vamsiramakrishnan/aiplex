//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricesync"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const (
	e2eBillingAccount = "AAAAAA-BBBBBB-CCCCCC"
	e2eBillingService = "C7E2-9256-1C43"
	e2eExportTable    = "billing-project.billing_export.gcp_billing_export_v1_X"
	e2eGoogleToken    = "e2e-server-identity-token"
)

// billingGoogle is a loopback stand-in for Google: the OAuth token endpoint
// of a service account key, the Cloud Billing Pricing API and BigQuery.
type billingGoogle struct {
	mu        sync.Mutex
	inputUnit string // contract price of the input SKU per 1M tokens, in whole units
	auth      []string
	unknown   []string
}

func (g *billingGoogle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/token" {
		// The JWT bearer grant of a service account key.
		if err := r.ParseForm(); err != nil || r.PostForm.Get("assertion") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"`+e2eGoogleToken+`","token_type":"Bearer","expires_in":3600}`)
		return
	}
	g.auth = append(g.auth, r.Header.Get("Authorization"))
	switch r.URL.Path {
	case "/v1beta/billingAccounts/" + e2eBillingAccount + "/skus":
		_, _ = io.WriteString(w, `{"billingAccountSkus":[
			{"skuId":"AAAA-0001","displayName":"Model A Input Text Tokens","service":"services/`+e2eBillingService+`"},
			{"skuId":"AAAA-0002","displayName":"Model A Output Text Tokens","service":"services/`+e2eBillingService+`"}]}`)
	case "/v1beta/billingAccounts/" + e2eBillingAccount + "/skus/-/prices":
		price := func(sku, units string) any {
			return map[string]any{
				"name": "billingAccounts/" + e2eBillingAccount + "/skus/" + sku + "/price", "currencyCode": "USD", "valueType": "rate",
				"rate": map[string]any{
					"unitInfo": map[string]any{"unit": "token", "unitDescription": "token", "unitQuantity": map[string]any{"value": "1000000"}},
					"tiers": []any{map[string]any{"startAmount": map[string]any{"value": "0"},
						"listPrice":     map[string]any{"currencyCode": "USD", "units": "9", "nanos": 0},
						"contractPrice": map[string]any{"currencyCode": "USD", "units": units, "nanos": 0}}},
				},
			}
		}
		raw, _ := json.Marshal(map[string]any{"billingAccountPrices": []any{price("AAAA-0001", g.inputUnit), price("AAAA-0002", "5")}})
		_, _ = w.Write(raw)
	case "/bigquery/v2/projects/billing-project/queries":
		_, _ = io.WriteString(w, `{"jobComplete":true,"schema":{"fields":[{"name":"day"},{"name":"access_point"},{"name":"surface"},{"name":"currency"},{"name":"cost"},{"name":"credits"},{"name":"line_items"}]},"rows":[]}`)
	default:
		g.unknown = append(g.unknown, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// serviceAccountKey writes a service account key file whose token endpoint is
// the fake: Application Default Credentials find it through
// GOOGLE_APPLICATION_CREDENTIALS, as they would a real key.
func serviceAccountKey(t *testing.T, tokenURL string) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return writeFile(t, "service-account.json", map[string]string{
		"type": "service_account", "project_id": "billing-project", "private_key_id": "e2e",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": "aiplex-e2e@billing-project.iam.gserviceaccount.com", "client_id": "1",
		"token_uri": tokenURL,
	})
}

// An administrator syncs prices through the API with the server's own Google
// identity: save a reviewed mapping, plan, apply with the plan's digest and
// replace flag, and read the written price back through the CLI. Then the
// server reconciles with the export table. The admin's machine holds no
// Google credential.
func TestBillingPriceSyncThroughTheAPI(t *testing.T) {
	g := &billingGoogle{inputUnit: "1"}
	google := httptest.NewServer(g)
	t.Cleanup(google.Close)
	e := start(t, func(o *devstack.Options) {
		o.Env = append(o.Env,
			"AIPLEX_BILLING_ACCOUNT="+e2eBillingAccount,
			"AIPLEX_BILLING_PRICING_ENDPOINT="+google.URL,
			"GOOGLE_APPLICATION_CREDENTIALS="+serviceAccountKey(t, google.URL+"/token"),
		)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c := aiplex.NewClient(e.stack.APIURL)
	c.SetToken(e.stack.Token)

	cfg, err := c.GetBillingConfig(ctx)
	if err != nil || cfg.Configured || cfg.BillingAccount != e2eBillingAccount || cfg.Identity != "adc" || len(cfg.Missing) != 1 || cfg.Missing[0] != "AIPLEX_BILLING_EXPORT_TABLE" {
		t.Fatalf("config: %v %+v", err, cfg)
	}
	// Reconciliation needs the export table, which is not set: refused in the
	// flat envelope, before Google is asked.
	_, err = c.ReconcileBilling(ctx, aiplex.BillingReconcileRequest{})
	var apiErr *aiplex.Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusServiceUnavailable || apiErr.Code != "BILLING_NOT_CONFIGURED" || !strings.Contains(apiErr.Message, "AIPLEX_BILLING_EXPORT_TABLE") {
		t.Fatalf("reconcile without a table: %v", err)
	}

	doc, err := c.GetPriceMapping(ctx)
	if err != nil || doc.Revision != 0 {
		t.Fatalf("mapping: %v %+v", err, doc)
	}
	mapping := aiplex.PriceMapping{Version: 1, Entries: []aiplex.PriceMappingEntry{
		{SKUID: "AAAA-0001", SKUDescription: "Model A Input Text Tokens", Model: "model-a", Provider: "google", Meter: usageledger.MeterInput, Status: pricesync.StatusAccepted},
		{SKUID: "AAAA-0002", SKUDescription: "Model A Output Text Tokens", Model: "model-a", Provider: "google", Meter: usageledger.MeterOutput, Status: pricesync.StatusAccepted},
	}}
	if doc, err = c.PutPriceMapping(ctx, mapping, doc.Digest); err != nil || doc.Revision != 1 {
		t.Fatalf("save mapping: %v %+v", err, doc)
	}

	plan, err := c.PlanBillingPrices(ctx, false)
	if err != nil || len(plan.Prices) != 1 || plan.Prices[0].Status != "new" || plan.Prices[0].Model != "model-a" || plan.Prices[0].Surface != "" {
		t.Fatalf("plan: %v %+v", err, plan)
	}
	priceID := plan.Prices[0].PriceID
	if _, err := c.GetModelPrice(ctx, priceID); err == nil {
		t.Fatal("planning wrote a price")
	}
	// Apply with another replace than the plan's is a different plan: stale.
	if _, err := c.ApplyBillingPrices(ctx, plan.PlanDigest, []string{"model-a"}, true); !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "PRICE_PLAN_STALE" {
		t.Fatalf("apply with another replace: %v", err)
	}
	res, err := c.ApplyBillingPrices(ctx, plan.PlanDigest, []string{"model-a", "not-in-plan"}, false)
	if err != nil || len(res.Applied) != 1 || res.Applied[0].PriceID != priceID || len(res.Refused) != 1 || res.Refused[0].Model != "not-in-plan" {
		t.Fatalf("apply: %v %+v", err, res)
	}

	r := e.mustCLI("usage", "prices", "get", priceID, "-o", "json")
	contains(t, r.Out, `"model_id": "model-a"`, "synced price")
	contains(t, r.Out, `"currency": "USD"`, "synced price currency")

	// The account's price changed: the reviewed plan is stale, and a new
	// plan shows the change.
	g.mu.Lock()
	g.inputUnit = "2"
	g.mu.Unlock()
	if _, err := c.ApplyBillingPrices(ctx, plan.PlanDigest, []string{"model-a"}, false); !errors.As(err, &apiErr) || apiErr.Code != "PRICE_PLAN_STALE" {
		t.Fatalf("apply a stale plan: %v", err)
	}
	again, err := c.PlanBillingPrices(ctx, false)
	if err != nil || len(again.Prices) != 1 || again.Prices[0].Status != "changed" || again.Prices[0].Current == nil {
		t.Fatalf("plan after a price change: %v %+v", err, again)
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.auth) == 0 || len(g.unknown) != 0 {
		t.Fatalf("Google calls: auth %v, unknown paths %v", g.auth, g.unknown)
	}
	for _, a := range g.auth {
		if a != "Bearer "+e2eGoogleToken {
			t.Fatalf("Google was called with %q, not the server identity's token", a)
		}
	}
	if strings.Contains(e.log.String(), e2eGoogleToken) {
		t.Fatal("the server identity's token reached the API log")
	}
}

// Reconciliation through the API reads the export table with the server's
// identity and the tenant's ledger in process.
func TestBillingReconcileThroughTheAPI(t *testing.T) {
	g := &billingGoogle{inputUnit: "1"}
	google := httptest.NewServer(g)
	t.Cleanup(google.Close)
	e := start(t, func(o *devstack.Options) {
		o.Env = append(o.Env,
			"AIPLEX_BILLING_EXPORT_TABLE="+e2eExportTable,
			"AIPLEX_BILLING_BIGQUERY_ENDPOINT="+google.URL,
			"GOOGLE_APPLICATION_CREDENTIALS="+serviceAccountKey(t, google.URL+"/token"),
		)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c := aiplex.NewClient(e.stack.APIURL)
	c.SetToken(e.stack.Token)
	// Price sync needs the billing account, which is not set.
	_, err := c.PlanBillingPrices(ctx, false)
	var apiErr *aiplex.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "BILLING_NOT_CONFIGURED" || !strings.Contains(apiErr.Message, "AIPLEX_BILLING_ACCOUNT") {
		t.Fatalf("plan without an account: %v", err)
	}
	rep, err := c.ReconcileBilling(ctx, aiplex.BillingReconcileRequest{Since: "48h", Until: "24h"})
	if err != nil || rep.Report == nil || rep.Table != e2eExportTable || rep.Provider != "google" || !rep.OK {
		t.Fatalf("reconcile: %v %+v", err, rep)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.auth) != 1 || g.auth[0] != "Bearer "+e2eGoogleToken || len(g.unknown) != 0 {
		t.Fatalf("BigQuery calls: auth %v, unknown paths %v", g.auth, g.unknown)
	}
}
