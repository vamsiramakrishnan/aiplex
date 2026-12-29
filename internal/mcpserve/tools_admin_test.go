package mcpserve

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// The billing fixtures are the server's own types (internal/api), encoded as
// the server encodes them, so the tools are tested against the real wire.
func billingFixtures(t *testing.T) (config, plan string) {
	t.Helper()
	enc := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	price := func(id string) usageledger.Price {
		return usageledger.Price{ID: id, ModelID: id, Provider: "google", Currency: "USD", Scale: 9}
	}
	current := price("gcp-m3")
	config = enc(api.BillingConfig{Configured: false, BillingAccount: "", ExportTable: "", Service: "svc", Identity: "workload",
		Missing: []string{api.BillingAccountSetting, api.BillingExportTableSetting}})
	plan = enc(api.BillingPricePlan{
		PlanDigest: "sha256:plan", FetchedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Prices: []api.BillingPlannedPrice{
			{Model: "m1", Surface: "", PriceID: "gcp-m1", Status: api.BillingPriceNew, Proposed: price("gcp-m1"), SKUs: []string{"S1", "S2"}},
			{Model: "m3", Surface: "", PriceID: "gcp-m3", Status: api.BillingPriceKeptManual, Detail: "a price with this id was set by hand; plan with replace to overwrite it", Current: &current, Proposed: price("gcp-m3"), SKUs: []string{"S3"}},
		},
		Unpriced: []api.BillingUnpriced{{Model: "m2", Status: "incomplete", Reason: "output_tokens not mapped"}},
		Skipped:  []api.BillingSkipped{{SKU: "S9", Status: "proposed", Reason: "proposed, not accepted"}},
		Warnings: []string{},
	})
	return config, plan
}

type adminFake struct {
	billingStatus  int    // 0 serves the fixtures
	billingCode    string // error code when billingStatus is set
	setupForbidden bool
	planQuery      string
	priceBody      string
	reconcileBody  string
	config         string // replaces the billing config fixture
	methods        map[string]string
}

func (f *adminFake) server(t *testing.T) *Server {
	t.Helper()
	f.methods = map[string]string{}
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
	// The API's flat error envelope: {"code", "message"}.
	refuse := func(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
		api.Error(w, r, status, code, msg)
	}
	config, plan := billingFixtures(t)
	billing := func(path, fixture string, capture *string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			f.methods[path] = r.Method
			if capture != nil {
				raw, _ := io.ReadAll(r.Body)
				*capture = string(raw)
			}
			if f.billingStatus != 0 {
				refuse(w, r, f.billingStatus, f.billingCode, "refused: needs bigquery.jobs.create on project p")
				return
			}
			write(w, fixture)
		})
	}
	mux.HandleFunc("/api/v1/setup/checks", func(w http.ResponseWriter, r *http.Request) {
		f.methods["/api/v1/setup/checks"] = r.Method
		if f.setupForbidden {
			refuse(w, r, http.StatusForbidden, "FORBIDDEN", "admin role required")
			return
		}
		write(w, `{"tenant_id":"acme","checks":[{"code":"MODEL_UNPRICED","severity":"warning","subject":"m1","message":"no price for m1 `+secret+`","fix":"aiplex usage prices set m1"},{"code":"ROLE_BINDING_EMPTY","severity":"error","message":"binding matches nobody","fix":"aiplex iam bindings get x"}],"errors":1,"warnings":1}`)
	})
	mux.HandleFunc("/api/v1/quota/deployment-plan", func(w http.ResponseWriter, r *http.Request) {
		f.methods["/api/v1/quota/deployment-plan"] = r.Method
		f.planQuery = r.URL.RawQuery
		write(w, `{"tenant_id":"acme","policy":{"id":"p"},"bindings":[{"id":"b1"}],"generated":3,"kept":1,"dropped":["old"],"price_books":["pb1"],"unpriced":[{"resource":"s1","model":"m2","reason":"no saved price"}],"validation":{"valid":true,"validator":"quotaplex","reference":{"id":"p","revision":4,"digest":"sha256:aa"}},"warnings":["w1"]}`)
	})
	if f.config != "" {
		config = f.config
	}
	billing("/api/v1/billing/config", config, nil)
	billing("/api/v1/billing/prices/plan", plan, &f.priceBody)
	billing("/api/v1/billing/reconcile", `{"table":"p.d.t","job_project":"p","service":"Vertex AI","provider":"google","since":"2026-11-28T00:00:00Z","until":"2026-12-01T00:00:00Z","compare":"gross","tolerance":"2%","incomplete_from":"2026-11-30","rows":[{"day":"2026-11-28","access_point":"ide","surface":"s1","currency":"USD","billed":"1.00","aiplex_cost":"0.90","aiplex_unknown_cost_records":2,"difference":"0.10","status":"unverified"},{"day":"2026-11-30","currency":"USD","status":"ok","incomplete":true}],"totals":[{"currency":"USD","billed":"1.00","aiplex_cost":"0.90","includes_unknown":true}],"aiplex_unknown_cost_records":2,"failures":1,"ok":false,"notes":[],"ledger_records_scanned":12}`, &f.reconcileBody)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	c := aiplex.NewClient(ts.URL)
	c.SetToken(secret)
	return &Server{Client: c, Version: "test", Secrets: []string{secret}}
}

func callTool(t *testing.T, s *Server, name, args string) (map[string]any, string, bool) {
	t.Helper()
	res := roundTrip(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`)
	result := res[0]["result"].(map[string]any)
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(text, secret) {
		t.Fatalf("%s leaked the token: %s", name, text)
	}
	structured, _ := result["structuredContent"].(map[string]any)
	return structured, text, result["isError"] == true
}

func TestAdminToolsAreListedReadOnlyAndSayUnknownIsNotZero(t *testing.T) {
	f := &adminFake{}
	res := roundTrip(t, f.server(t), `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	byName := map[string]map[string]any{}
	for _, raw := range res[0]["result"].(map[string]any)["tools"].([]any) {
		tl := raw.(map[string]any)
		byName[tl["name"].(string)] = tl
	}
	for _, name := range []string{"setup_checks", "quota_deployment_plan", "billing_config", "price_sync_plan", "billing_reconcile"} {
		tl, ok := byName[name]
		if !ok {
			t.Fatalf("tool %s is not listed", name)
		}
		if tl["annotations"].(map[string]any)["readOnlyHint"] != true {
			t.Fatalf("tool %s must be read-only", name)
		}
		desc := tl["description"].(string)
		if !strings.Contains(desc, "admin role") {
			t.Errorf("tool %s does not say it needs the admin role: %s", name, desc)
		}
		if name != "billing_config" && !strings.Contains(desc, "never") {
			t.Errorf("tool %s does not say unknown cost is never zero: %s", name, desc)
		}
	}
	if !strings.Contains(byName["price_sync_plan"]["description"].(string), "writes nothing") {
		t.Error("price_sync_plan must say it writes nothing")
	}
}

func TestSetupChecksToolSummarizesAndExplainsRole(t *testing.T) {
	f := &adminFake{}
	s := f.server(t)
	out, _, isErr := callTool(t, s, "setup_checks", `{}`)
	if isErr {
		t.Fatalf("setup_checks failed: %+v", out)
	}
	if f.methods["/api/v1/setup/checks"] != http.MethodGet {
		t.Fatalf("setup_checks used %s", f.methods["/api/v1/setup/checks"])
	}
	if out["summary"] != "1 error(s), 1 warning(s) in 2 finding(s) for tenant acme." {
		t.Fatalf("summary = %v", out["summary"])
	}
	by := out["by_severity"].(map[string]any)
	if by["error"] != float64(1) {
		t.Fatalf("by_severity = %+v", by)
	}
	if _, _, isErr := callTool(t, s, "setup_checks", `{"tenant_id":"other"}`); !isErr {
		t.Fatal("setup_checks must reject arguments, including a tenant override")
	}
	f.setupForbidden = true
	_, text, isErr := callTool(t, s, "setup_checks", `{}`)
	if !isErr || !strings.Contains(text, "admin role") || !strings.Contains(text, "aiplex doctor --setup") || !strings.Contains(text, "whoami") {
		t.Fatalf("a 403 must explain the role and the fallback: %q", text)
	}
}

func TestQuotaDeploymentPlanToolPassesConcurrencyAndCountsUnpriced(t *testing.T) {
	f := &adminFake{}
	s := f.server(t)
	out, _, isErr := callTool(t, s, "quota_deployment_plan", `{"concurrency":16}`)
	if isErr {
		t.Fatalf("quota_deployment_plan failed: %+v", out)
	}
	if f.planQuery != "concurrency=16" {
		t.Fatalf("query = %q", f.planQuery)
	}
	sum := out["summary"].(map[string]any)
	if sum["valid"] != true || sum["unpriced_models"] != float64(1) {
		t.Fatalf("summary = %+v", sum)
	}
	if !strings.Contains(sum["note"].(string), "unknown cost, never zero") || !strings.Contains(sum["next"].(string), "aiplex quota deployment-file") {
		t.Fatalf("summary note/next = %+v", sum)
	}
	if sum["policy"].(map[string]any)["digest"] != "sha256:aa" {
		t.Fatalf("policy = %+v", sum["policy"])
	}
	if out["plan"].(map[string]any)["bindings"] == nil {
		t.Fatal("the full plan must be returned")
	}
	if _, _, isErr := callTool(t, s, "quota_deployment_plan", `{"concurrency":100001}`); !isErr {
		t.Fatal("an out-of-range concurrency must be refused")
	}
	if _, _, err := callTool(t, s, "quota_deployment_plan", `{}`); err || f.planQuery != "" {
		t.Fatalf("no concurrency must send no query, got %q", f.planQuery)
	}
}

func TestBillingConfigToolNamesMissingSettings(t *testing.T) {
	f := &adminFake{}
	out, _, isErr := callTool(t, f.server(t), "billing_config", `{}`)
	if isErr {
		t.Fatalf("billing_config failed: %+v", out)
	}
	if !strings.Contains(out["summary"].(string), "AIPLEX_BILLING_ACCOUNT, AIPLEX_BILLING_EXPORT_TABLE") {
		t.Fatalf("summary = %v", out["summary"])
	}
	if !strings.Contains(out["next"].(string), "No key") {
		t.Fatalf("next must say no key is configured: %v", out["next"])
	}
	if out["price_sync_available"] != false || out["reconcile_available"] != false {
		t.Fatalf("availability = %+v", out)
	}
}

func TestBillingConfigToolReportsEachRouteOnItsOwnSetting(t *testing.T) {
	f := &adminFake{config: `{"configured":false,"billing_account":"012345-6789AB-CDEF01","export_table":"","service":"svc","identity":"workload","missing":["AIPLEX_BILLING_EXPORT_TABLE"]}`}
	out, _, isErr := callTool(t, f.server(t), "billing_config", `{}`)
	if isErr {
		t.Fatalf("billing_config failed: %+v", out)
	}
	if out["price_sync_available"] != true || out["reconcile_available"] != false {
		t.Fatalf("availability = %+v", out)
	}
	if sum := out["summary"].(string); !strings.Contains(sum, "Price sync is configured") || !strings.Contains(sum, "missing AIPLEX_BILLING_EXPORT_TABLE") {
		t.Fatalf("summary = %v", sum)
	}
	if !strings.Contains(out["next"].(string), "price_sync_plan") {
		t.Fatalf("next = %v", out["next"])
	}
}

func TestPriceSyncPlanToolWritesNothingAndPointsToApply(t *testing.T) {
	f := &adminFake{}
	s := f.server(t)
	out, _, isErr := callTool(t, s, "price_sync_plan", `{"replace":true}`)
	if isErr {
		t.Fatalf("price_sync_plan failed: %+v", out)
	}
	if f.methods["/api/v1/billing/prices/plan"] != http.MethodPost || !strings.Contains(f.priceBody, `"replace":true`) {
		t.Fatalf("plan request = %s %s", f.methods["/api/v1/billing/prices/plan"], f.priceBody)
	}
	if _, called := f.methods["/api/v1/billing/prices/apply"]; called {
		t.Fatal("price_sync_plan must never call apply")
	}
	sum := out["summary"].(map[string]any)
	if sum["written"] != false || sum["plan_digest"] != "sha256:plan" {
		t.Fatalf("summary = %+v", sum)
	}
	by := sum["by_status"].(map[string]any)
	if len(by) != 2 || by["new"] == nil || by["kept_manual"] == nil {
		t.Fatalf("by_status = %+v", by)
	}
	if sum["replace"] != true || sum["fetched_at"] != "2026-12-01T00:00:00Z" {
		t.Fatalf("summary = %+v", sum)
	}
	if apl := sum["applicable_models"].([]any); len(apl) != 1 || apl[0] != "m1" {
		t.Fatalf("applicable_models = %+v", apl)
	}
	if kept := sum["kept_manual"].([]any); len(kept) != 1 || !strings.Contains(kept[0].(string), "m3: a price with this id was set by hand") {
		t.Fatalf("kept_manual = %+v", kept)
	}
	if !strings.Contains(sum["next"].(string), "Sync from Google Cloud") || !strings.Contains(sum["next"].(string), "--apply") || !strings.Contains(sum["next"].(string), "same replace") {
		t.Fatalf("next = %v", sum["next"])
	}
	planOut := out["plan"].(map[string]any)
	if first := planOut["prices"].([]any)[0].(map[string]any); first["price_id"] != "gcp-m1" || first["surface"] != "" {
		t.Fatalf("plan row = %+v", first)
	}
	if _, _, isErr := callTool(t, s, "price_sync_plan", `{}`); isErr || f.priceBody != `{"replace":false}` {
		t.Fatalf("default body = %q", f.priceBody)
	}
}

func TestBillingReconcileToolSendsWindowAndFlagsLowerBounds(t *testing.T) {
	f := &adminFake{}
	s := f.server(t)
	out, _, isErr := callTool(t, s, "billing_reconcile", `{"since":"7d","until":"24h","tolerance":"1%","compare":"net"}`)
	if isErr {
		t.Fatalf("billing_reconcile failed: %+v", out)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(f.reconcileBody), &body); err != nil {
		t.Fatal(err)
	}
	if body["since"] != "7d" || body["until"] != "24h" || body["tolerance"] != "1%" || body["compare"] != "net" {
		t.Fatalf("body = %+v", body)
	}
	sum := out["summary"].(map[string]any)
	if sum["ok"] != false || len(sum["lower_bound_currencies"].([]any)) != 1 {
		t.Fatalf("summary = %+v", sum)
	}
	if !strings.Contains(sum["note"].(string), "never zero") {
		t.Fatalf("note = %v", sum["note"])
	}
	if out["report"].(map[string]any)["table"] != "p.d.t" {
		t.Fatalf("report = %+v", out["report"])
	}
	if _, _, isErr := callTool(t, s, "billing_reconcile", `{"compare":"list"}`); !isErr {
		t.Fatal("compare other than gross or net must be refused")
	}
}

func TestBillingToolsExplainRefusals(t *testing.T) {
	cases := []struct {
		status    int
		code      string
		tool      string
		wantParts []string
	}{
		{http.StatusServiceUnavailable, "BILLING_NOT_CONFIGURED", "price_sync_plan", []string{"not configured", "billing_config", "No key", "price_sync_plan needs AIPLEX_BILLING_ACCOUNT"}},
		{http.StatusServiceUnavailable, "PRICE_MAPPING_UNAVAILABLE", "price_sync_plan", []string{"price mapping cannot be read", "nothing was written"}},
		{http.StatusServiceUnavailable, "USAGE_LEDGER_UNAVAILABLE", "billing_reconcile", []string{"usage ledger cannot be read"}},
		{http.StatusUnprocessableEntity, "USAGE_SUMMARY_TRUNCATED", "billing_reconcile", []string{"shorter window", "since and until"}},
		{http.StatusBadRequest, "BAD_REQUEST", "billing_reconcile", []string{"refused the arguments of billing_reconcile"}},
		{http.StatusForbidden, "BILLING_PERMISSION_DENIED", "billing_reconcile", []string{"Google refused", "bigquery.jobs.create", "billing_reconcile again"}},
		{http.StatusBadGateway, "UPSTREAM_UNAVAILABLE", "billing_reconcile", []string{"could not be reached", "nothing was written"}},
		{http.StatusForbidden, "FORBIDDEN", "billing_config", []string{"admin role", "whoami"}},
		{http.StatusNotFound, "NOT_FOUND", "price_sync_plan", []string{"earlier release", "aiplex usage prices sync"}},
	}
	for _, tc := range cases {
		f := &adminFake{billingStatus: tc.status, billingCode: tc.code}
		_, text, isErr := callTool(t, f.server(t), tc.tool, `{}`)
		if !isErr {
			t.Fatalf("%s on %d must fail", tc.tool, tc.status)
		}
		for _, part := range tc.wantParts {
			if !strings.Contains(text, part) {
				t.Errorf("%s on %d %s: %q lacks %q", tc.tool, tc.status, tc.code, text, part)
			}
		}
		if tc.code == "BILLING_PERMISSION_DENIED" && strings.Contains(text, "may require an operator role") {
			t.Errorf("a Google permission refusal must not be described as a role problem: %q", text)
		}
	}
}
