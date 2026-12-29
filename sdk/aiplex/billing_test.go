package aiplex_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestBillingMethodsUseTheBillingRoutes(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(body)))
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/billing/config":
			_, _ = io.WriteString(w, `{"configured":false,"billing_account":"","export_table":"","service":"C7E2-9256-1C43","identity":"workload","missing":["AIPLEX_BILLING_ACCOUNT"]}`)
		case "GET /api/v1/billing/price-mapping", "PUT /api/v1/billing/price-mapping":
			_, _ = io.WriteString(w, `{"mapping":{"version":1,"entries":[{"sku_id":"AAAA-0001","status":"proposed"}]},"revision":2,"digest":"sha256:ab"}`)
		case "POST /api/v1/billing/price-mapping/draft":
			_, _ = io.WriteString(w, `{"proposed":[{"sku_id":"AAAA-0001","status":"proposed"}],"warnings":["asked"]}`)
		case "POST /api/v1/billing/prices/plan":
			_, _ = io.WriteString(w, `{"plan_digest":"sha256:cd","fetched_at":"2026-12-29T09:00:00Z","prices":[{"model":"model-a","surface":"","price_id":"p","status":"new","current":null,"proposed":{"id":"p","model_id":"model-a","currency":"USD","scale":6,"meters":{"input_tokens":{"numerator":1,"denominator":1}}},"skus":["AAAA-0001"]}],"unpriced":[],"skipped":[],"warnings":[]}`)
		case "POST /api/v1/billing/prices/apply":
			_, _ = io.WriteString(w, `{"applied":[{"model":"model-a","price_id":"p","revision":1}],"unchanged":[],"refused":[]}`)
		case "POST /api/v1/billing/reconcile":
			_, _ = io.WriteString(w, `{"table":"t","job_project":"j","service":"Vertex AI","provider":"google","since":"s","until":"u","compare":"gross","tolerance":"2%","incomplete_from":"d","rows":[],"unattributed":[],"totals":[],"aiplex_unknown_cost_records":0,"failures":0,"ok":true,"notes":[],"ledger_records_scanned":0}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	c := aiplex.NewClient(server.URL)
	ctx := context.Background()
	cfg, err := c.GetBillingConfig(ctx)
	if err != nil || cfg.Configured || cfg.Identity != "workload" || cfg.Missing[0] != "AIPLEX_BILLING_ACCOUNT" {
		t.Fatalf("config: %v %+v", err, cfg)
	}
	doc, err := c.GetPriceMapping(ctx)
	if err != nil || doc.Revision != 2 || doc.Mapping.Entries[0].SKUID != "AAAA-0001" {
		t.Fatalf("mapping: %v %+v", err, doc)
	}
	if _, err := c.PutPriceMapping(ctx, doc.Mapping, doc.Digest); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutPriceMapping(ctx, doc.Mapping, "md5:x"); err == nil {
		t.Fatal("a malformed digest was sent")
	}
	if d, err := c.DraftPriceMapping(ctx, "team", "model-x"); err != nil || len(d.Proposed) != 1 {
		t.Fatalf("draft: %v %+v", err, d)
	}
	plan, err := c.PlanBillingPrices(ctx, false)
	if err != nil || plan.PlanDigest != "sha256:cd" || plan.Prices[0].Current != nil || plan.Prices[0].Proposed.ModelID != "model-a" {
		t.Fatalf("plan: %v %+v", err, plan)
	}
	res, err := c.ApplyBillingPrices(ctx, plan.PlanDigest, []string{"model-a"}, false)
	if err != nil || res.Applied[0].Revision != 1 {
		t.Fatalf("apply: %v %+v", err, res)
	}
	rep, err := c.ReconcileBilling(ctx, aiplex.BillingReconcileRequest{Since: "7d", Compare: "net"})
	if err != nil || !rep.OK || rep.Report == nil || rep.Service != "Vertex AI" {
		t.Fatalf("reconcile: %v %+v", err, rep)
	}
	var put struct {
		ExpectedDigest string          `json:"expected_digest"`
		Mapping        json.RawMessage `json:"mapping"`
	}
	if err := json.Unmarshal([]byte(strings.SplitN(seen[2], " ", 3)[2]), &put); err != nil || put.ExpectedDigest != "sha256:ab" || !strings.Contains(string(put.Mapping), `"sku_id":"AAAA-0001"`) {
		t.Fatalf("put body: %v %s", err, seen[2])
	}
	for i, want := range []string{
		`POST /api/v1/billing/price-mapping/draft {"access_point":"team","model":"model-x"}`,
		`POST /api/v1/billing/prices/plan {"replace":false}`,
		`POST /api/v1/billing/prices/apply {"models":["model-a"],"plan_digest":"sha256:cd","replace":false}`,
		`POST /api/v1/billing/reconcile {"since":"7d","compare":"net"}`,
	} {
		if seen[3+i] != want {
			t.Errorf("request %d = %s, want %s", 3+i, seen[3+i], want)
		}
	}
}
