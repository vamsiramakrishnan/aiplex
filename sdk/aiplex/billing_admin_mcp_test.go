package aiplex_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func billingFake(t *testing.T, routes map[string]string) (*aiplex.Client, map[string]string) {
	t.Helper()
	bodies := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies[r.Method+" "+r.URL.Path] = string(raw)
		fixture, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if fixture[0] == '!' {
			w.WriteHeader(http.StatusServiceUnavailable)
			fixture = fixture[1:]
		}
		_, _ = w.Write([]byte(fixture))
	}))
	t.Cleanup(server.Close)
	return aiplex.NewClient(server.URL), bodies
}

func TestFetchBillingConfigKeepsMissingAsList(t *testing.T) {
	c, _ := billingFake(t, map[string]string{"GET /api/v1/billing/config": `{"configured":true,"billing_account":"A","export_table":"p.d.t","service":"S","identity":"workload"}`})
	cfg, err := c.FetchBillingConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Configured || cfg.Identity != "workload" || cfg.Missing == nil || len(cfg.Missing) != 0 {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestPlanBillingPricesSendsReplaceAndNeedsDigest(t *testing.T) {
	c, bodies := billingFake(t, map[string]string{"POST /api/v1/billing/prices/plan": `{"plan_digest":"sha256:x","prices":[{"model":"m","status":"new","current":null,"proposed":{"id":"m"},"skus":["S"]}],"unpriced":[{"model":"n","reason":"r"}]}`})
	plan, err := c.PlanBillingPrices(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if bodies["POST /api/v1/billing/prices/plan"] != `{"replace":true}` {
		t.Fatalf("body = %q", bodies["POST /api/v1/billing/prices/plan"])
	}
	if plan.PlanDigest != "sha256:x" || len(plan.Prices) != 1 || string(plan.Prices[0].Current) != "null" || len(plan.Unpriced) != 1 {
		t.Fatalf("plan = %+v", plan)
	}
	c, _ = billingFake(t, map[string]string{"POST /api/v1/billing/prices/plan": `{"prices":[]}`})
	if _, err := c.PlanBillingPrices(context.Background(), false); err == nil {
		t.Fatal("a plan without a digest must be refused")
	}
}

func TestReconcileBillingExportDecodesTheCLIReport(t *testing.T) {
	c, bodies := billingFake(t, map[string]string{"POST /api/v1/billing/reconcile": `{"table":"p.d.t","compare":"net","rows":[{"day":"2026-11-28","status":"unverified","aiplex_unknown_cost_records":3}],"totals":[{"currency":"USD","includes_unknown":true}],"aiplex_unknown_cost_records":3,"failures":1,"ok":false,"ledger_records_scanned":9}`})
	rep, err := c.ReconcileBillingExport(context.Background(), aiplex.BillingReconcileRequest{Since: "72h", Compare: "net"})
	if err != nil {
		t.Fatal(err)
	}
	if bodies["POST /api/v1/billing/reconcile"] != `{"since":"72h","compare":"net"}` {
		t.Fatalf("body = %q", bodies["POST /api/v1/billing/reconcile"])
	}
	if rep.Table != "p.d.t" || rep.OK || rep.Failures != 1 || rep.AIPlexUnknownCostRecords != 3 || rep.LedgerRecordsScanned != 9 || !rep.Totals[0].IncludesUnknown {
		t.Fatalf("report = %+v", rep)
	}
}

func TestBillingRefusalKeepsTheCode(t *testing.T) {
	c, _ := billingFake(t, map[string]string{"POST /api/v1/billing/reconcile": `!{"error":{"code":"BILLING_NOT_CONFIGURED","message":"missing AIPLEX_BILLING_EXPORT_TABLE"}}`})
	_, err := c.ReconcileBillingExport(context.Background(), aiplex.BillingReconcileRequest{})
	var apiErr *aiplex.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "BILLING_NOT_CONFIGURED" || apiErr.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("err = %v", err)
	}
}
