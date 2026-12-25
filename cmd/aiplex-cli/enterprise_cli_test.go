package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnterpriseMeAndTopUpsCLI(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/me/budgets":                                           `{"principal_id":"alice@example.com","as_of":"2026-12-11T00:00:00Z","budgets":[{"id":"eng-seat","tier_category":"standard","unit":"cost","currency":"USD","counters":"0/1","limit":"100.00","spent":"20.00","held":"0.00","remaining":"80.00","estimated_requests":3,"can_request_top_up":true}],"unknown_incomplete":true,"summary":[{"tier_category":"standard","unit":"cost","currency":"USD","budget_count":1,"limit":"100.00","spent":"20.00","held":"0.00","remaining":"80.00","has_unknown":false},{"tier_category":"payg","unit":"cost","currency":"USD","budget_count":2,"limit":null,"spent":"5.00","held":"0.00","remaining":null,"has_unknown":true}]}`,
		"GET /api/v1/me/usage":                                             `{"principal_id":"alice@example.com","bucket":"day","by_model":[{"key":{"model_id":"claude-sonnet"},"requests":3,"tokens":{"total":1500},"cost":[{"currency":"USD","basis":"settled","amount":"50000","scale":6,"records":3}]}],"by_billing_tier":[],"by_workflow_loop":[],"by_window":[],"totals":{"key":{},"records":3,"requests":3,"errors":0,"denied":0,"unknown_status":0,"distinct_principals":1,"distinct_workforce_users":1,"distinct_actors":0,"tokens":{"total":1500},"tokens_unknown":{},"unknown_usage_records":0,"cost":[],"unknown_cost_records":0},"completeness":{"complete":true,"known_write_failures":0},"records_scanned":3,"truncated":false}`,
		"POST /api/v1/me/top-up-requests":                                  `201:{"id":"tur_0123456789abcdef01234567","tenant_id":"t","budget_id":"eng-seat","scope_key":"principal:alice","principal_id":"alice@example.com","unit":"cost","requested_amount":"25.00","justification":"sprint","status":"pending","created_at":"2026-12-11T00:00:00Z","updated_at":"2026-12-11T00:00:00Z","expires_at":"2026-12-12T00:00:00Z"}`,
		"GET /api/v1/me/top-up-requests":                                   `{"top_up_requests":[{"id":"tur_0123456789abcdef01234567","tenant_id":"t","budget_id":"eng-seat","scope_key":"principal:alice","principal_id":"alice@example.com","unit":"cost","requested_amount":"25.00","justification":"sprint","status":"pending","created_at":"2026-12-11T00:00:00Z","updated_at":"2026-12-11T00:00:00Z","expires_at":"2026-12-12T00:00:00Z"}]}`,
		"GET /api/v1/top-up-requests":                                      `{"top_up_requests":[{"id":"tur_0123456789abcdef01234567","tenant_id":"t","budget_id":"eng-seat","scope_key":"principal:alice","principal_id":"alice@example.com","unit":"cost","requested_amount":"25.00","justification":"sprint","status":"pending","created_at":"2026-12-11T00:00:00Z","updated_at":"2026-12-11T00:00:00Z","expires_at":"2026-12-12T00:00:00Z"}]}`,
		"POST /api/v1/top-up-requests/tur_0123456789abcdef01234567/decide": `{"id":"tur_0123456789abcdef01234567","tenant_id":"t","budget_id":"eng-seat","scope_key":"principal:alice","principal_id":"alice@example.com","unit":"cost","requested_amount":"25.00","approved_amount":"20.00","justification":"sprint","status":"approved","created_at":"2026-12-11T00:00:00Z","updated_at":"2026-12-11T00:00:00Z","expires_at":"2026-12-12T00:00:00Z"}`,
	})

	out, err := runSP(t, "", meCmd(), "budgets")
	if err != nil || !strings.Contains(out, "eng-seat") || !strings.Contains(out, "80.00") || !strings.Contains(out, "complete") || !strings.Contains(out, "partial (unknown)") {
		t.Fatalf("me budgets failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "eng-seat: 3 request(s) ended without a usage report") || !strings.Contains(out, "lower bounds") {
		t.Fatalf("estimates and incomplete figures are not named:\n%s", out)
	}

	calls = nil
	out, err = runSP(t, "", meCmd(), "usage", "--bucket", "day", "--billing-tier", "standard", "--workflow-loop", "coding", "--model", "claude-sonnet", "--provider", "anthropic", "--source", "managed", "--merge-sources=false")
	if err != nil || !strings.Contains(out, "claude-sonnet") {
		t.Fatalf("me usage failed: %v\n%s", err, out)
	}
	if len(calls) != 1 || !strings.Contains(calls[0].query, "billing_tier=standard") || !strings.Contains(calls[0].query, "workflow_loop=coding") || !strings.Contains(calls[0].query, "merge_sources=false") {
		t.Fatalf("unexpected me usage query: %+v", calls)
	}

	calls = nil
	out, err = runSP(t, "", meCmd(), "top-up-request", "--budget", "eng-seat", "--window", "monthly", "--amount", "25.00", "--justification", "sprint", "--survey", "team=platform")
	if err != nil || !strings.Contains(out, "Submitted top-up request") {
		t.Fatalf("me top-up-request failed: %v\n%s", err, out)
	}
	if !strings.Contains(calls[0].body, `"team":"platform"`) || !strings.Contains(calls[0].body, `"window_id":"monthly"`) {
		t.Fatalf("unexpected top-up body: %s", calls[0].body)
	}

	out, err = runSP(t, "", meCmd(), "top-up-requests", "--status", "pending", "--budget", "eng-seat", "--limit", "10")
	if err != nil || !strings.Contains(out, "tur_0123456789abcdef01234567") {
		t.Fatalf("me top-up-requests failed: %v\n%s", err, out)
	}

	out, err = runSP(t, "", topUpsCmd(), "list", "--status", "pending", "--principal", "alice@example.com", "--budget", "eng-seat", "--limit", "5")
	if err != nil || !strings.Contains(out, "tur_0123456789abcdef01234567") {
		t.Fatalf("top-ups list failed: %v\n%s", err, out)
	}

	calls = nil
	out, err = runSP(t, "", topUpsCmd(), "approve", "tur_0123456789abcdef01234567", "--amount", "20.00", "--note", "ok")
	if err != nil || !strings.Contains(out, "Approved top-up request") {
		t.Fatalf("top-ups approve failed: %v\n%s", err, out)
	}
	if !strings.Contains(calls[0].body, `"decision":"approve"`) || !strings.Contains(calls[0].body, `"approved_amount":"20.00"`) {
		t.Fatalf("unexpected approve body: %s", calls[0].body)
	}

	calls = nil
	out, err = runSP(t, "", topUpsCmd(), "reject", "tur_0123456789abcdef01234567", "--note", "over cap")
	if err != nil || !strings.Contains(out, "tur_0123456789abcdef01234567") {
		t.Fatalf("top-ups reject failed: %v\n%s", err, out)
	}
	if !strings.Contains(calls[0].body, `"decision":"reject"`) || !strings.Contains(calls[0].body, `"note":"over cap"`) {
		t.Fatalf("unexpected reject body: %s", calls[0].body)
	}
}

func TestEnterpriseBudgetsMeteringAndBulkAdjustCLI(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/budgets/eng-cost":                   `{"tenant_id":"t","kind":"budget","id":"eng-cost","revision":2,"spec":{"id":"eng-cost","limit":{"unit":"cost","currency":"USD","amount":"100.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"metering_basis":"net"}}`,
		"PUT /api/v1/budgets/eng-cost":                   `{"tenant_id":"t","kind":"budget","id":"eng-cost","revision":3,"spec":{"id":"eng-cost","limit":{"unit":"cost","currency":"USD","amount":"100.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"metering_basis":"gross"}}`,
		"PUT /api/v1/budgets/new-cost":                   `{"tenant_id":"t","kind":"budget","id":"new-cost","revision":1,"spec":{"id":"new-cost","limit":{"unit":"cost","currency":"USD","amount":"50.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"metering_basis":"net"}}`,
		"POST /api/v1/budgets/eng-cost/adjustments:bulk": `{"id":"bulk-1","budget_id":"eng-cost","idempotency_key":"batch-1","request_sha256":"abc","dry_run":true,"created_at":"2026-12-11T00:00:00Z","total":1,"applied":0,"failed":0,"valid":1,"invalid":0,"results":[{"row":0,"scope_key":"principal:alice","status":"valid"}]}`,
	})

	if _, err := runSP(t, "", budgetsCmd(), "create", "new-cost", "--unit", "cost", "--currency", "USD", "--amount", "50.00", "--window", "month", "--metering-basis", "net"); err != nil {
		t.Fatalf("budgets create --metering-basis failed: %v", err)
	}
	if len(calls) < 2 || !strings.Contains(calls[1].body, `"metering_basis":"net"`) {
		t.Fatalf("create missing metering_basis: %+v", calls)
	}

	calls = nil
	if _, err := runSP(t, "", budgetsCmd(), "update", "eng-cost", "--metering-basis", "gross"); err != nil {
		t.Fatalf("budgets update --metering-basis failed: %v", err)
	}
	if len(calls) < 2 || !strings.Contains(calls[1].body, `"metering_basis":"gross"`) {
		t.Fatalf("update missing metering_basis: %+v", calls)
	}

	itemsPath := filepath.Join(t.TempDir(), "items.yaml")
	if err := os.WriteFile(itemsPath, []byte("- principal_id: alice\n  amount: \"25.00\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls = nil
	out, err := runSP(t, "", budgetsCmd(), "bulk-adjust", "eng-cost",
		"--file", itemsPath, "--dry-run", "--idempotency-key", "batch-1",
		"--mode", "top_up", "--unit", "cost", "--currency", "USD",
		"--window", "w1", "--model", "claude-sonnet", "--expires-in-seconds", "3600", "--reason", "oncall")
	if err != nil || !strings.Contains(out, "Validated (dry-run)") {
		t.Fatalf("budgets bulk-adjust failed: %v\n%s", err, out)
	}
	if !strings.Contains(calls[0].body, `"idempotency_key":"batch-1"`) || !strings.Contains(calls[0].body, `"dry_run":true`) || !strings.Contains(calls[0].body, `"expires_in_seconds":3600`) {
		t.Fatalf("unexpected bulk-adjust body: %s", calls[0].body)
	}
}

func TestEnterpriseUsageExportDiscountsSeatsCLI(t *testing.T) {
	var seenExportQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/export":
			seenExportQuery = r.URL.RawQuery
			w.Header().Set("Content-Type", "text/csv")
			w.Header().Set("X-Aiplex-Export-Status", "complete")
			_, _ = w.Write([]byte("principal_id,net_cost_usd\nalice,1.00\n"))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/discounts":
			_, _ = w.Write([]byte(`[{"tenant_id":"t","kind":"contract-discount","id":"ent-25","revision":2,"spec":{"id":"ent-25","provider":"anthropic","effective_from":"2026-01-01T00:00:00Z","discount_pct":"25"}}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/discounts/ent-25":
			w.Header().Set("ETag", `"2"`)
			_, _ = w.Write([]byte(`{"tenant_id":"t","kind":"contract-discount","id":"ent-25","revision":2,"spec":{"id":"ent-25","provider":"anthropic","effective_from":"2026-01-01T00:00:00Z","discount_pct":"25"}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/usage/discounts/ent-25":
			_, _ = w.Write([]byte(`{"tenant_id":"t","kind":"contract-discount","id":"ent-25","revision":3,"spec":{"id":"ent-25","provider":"anthropic","effective_from":"2026-01-01T00:00:00Z","discount_pct":"30"}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/usage/discounts/ent-25":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/licensed-seats":
			_, _ = w.Write([]byte(`[{"tenant_id":"t","kind":"licensed-seat","id":"seat-alice","revision":1,"spec":{"principal_id":"alice@example.com","license_tier":"pro","active":true}}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/licensed-seats/seat-alice":
			_, _ = w.Write([]byte(`{"tenant_id":"t","kind":"licensed-seat","id":"seat-alice","revision":1,"spec":{"principal_id":"alice@example.com","license_tier":"pro","active":true}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/usage/licensed-seats/seat-alice":
			_, _ = w.Write([]byte(`{"tenant_id":"t","kind":"licensed-seat","id":"seat-alice","revision":2,"spec":{"principal_id":"alice@example.com","license_tier":"enterprise","active":true}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/usage/licensed-seats":
			_, _ = w.Write([]byte(`{"total":1,"created":1,"updated":0,"failed":0}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/records":
			seenExportQuery = r.URL.RawQuery
			_, _ = w.Write([]byte(`{"records":[]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/usage/summary":
			seenExportQuery = r.URL.RawQuery
			_, _ = w.Write([]byte(`{"groups":[],"records_scanned":0}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/usage/licensed-seats/seat-alice":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	oldURL, oldToken, oldOutput := apiURL, token, output
	apiURL, token, output = srv.URL, "admin", "table"
	t.Cleanup(func() { apiURL, token, output = oldURL, oldToken, oldOutput })

	if _, err := runSP(t, "", usageCmd(), "records", "--billing-tier", "standard", "--workflow-loop", "coding", "--actor-origin", "ide"); err != nil {
		t.Fatalf("usage records FinOps filters failed: %v", err)
	}
	for _, want := range []string{"billing_tier=standard", "workflow_loop=coding", "actor_origin=ide"} {
		if !strings.Contains(seenExportQuery, want) {
			t.Fatalf("usage records query %q missing %q", seenExportQuery, want)
		}
	}
	if _, err := runSP(t, "", usageCmd(), "summary", "--by", "billing-tier,workflow-loop,actor-origin", "--billing-tier", "standard"); err != nil {
		t.Fatalf("usage summary FinOps filters failed: %v", err)
	}
	if !strings.Contains(seenExportQuery, "by=billing_tier%2Cworkflow_loop%2Cactor_origin") || !strings.Contains(seenExportQuery, "billing_tier=standard") {
		t.Fatalf("usage summary query unexpected: %q", seenExportQuery)
	}

	out, err := runSP(t, "", usageCmd(), "export", "--format", "csv", "--by", "billing-tier,workflow-loop", "--bucket", "day", "--merge-sources", "--include-zero-usage-seats", "--billing-tier", "standard", "--workflow-loop", "coding", "--actor-origin", "ide")
	if err != nil || !strings.Contains(out, "alice,1.00") {
		t.Fatalf("usage export failed: %v\n%s", err, out)
	}
	if strings.Contains(seenExportQuery, "group=") {
		t.Fatalf("grouped export without --group should not set group= query filter: %q", seenExportQuery)
	}
	for _, want := range []string{"format=csv", "by=billing_tier%2Cworkflow_loop", "bucket=day", "merge_sources=true", "include_zero_usage_seats=true", "billing_tier=standard", "workflow_loop=coding", "actor_origin=ide"} {
		if !strings.Contains(seenExportQuery, want) {
			t.Fatalf("export query %q missing %q", seenExportQuery, want)
		}
	}
	out, err = runSP(t, "", usageCmd(), "export", "--format", "csv", "--group", "eng", "--by", "billing-tier,workflow-loop", "--bucket", "day")
	if err != nil || !strings.Contains(out, "alice,1.00") {
		t.Fatalf("usage export --group eng failed: %v\n%s", err, out)
	}
	if !strings.Contains(seenExportQuery, "group=eng") || !strings.Contains(seenExportQuery, "by=billing_tier%2Cworkflow_loop") {
		t.Fatalf("export --group eng query unexpected: %q", seenExportQuery)
	}

	if out, err = runSP(t, "", usageCmd(), "discounts", "list"); err != nil || !strings.Contains(out, "ent-25") {
		t.Fatalf("discounts list failed: %v\n%s", err, out)
	}
	if out, err = runSP(t, "", usageCmd(), "discounts", "apply", "ent-25", "--provider", "anthropic", "--discount-pct", "30", "--effective-from", "2026-01-01T00:00:00Z"); err != nil || !strings.Contains(out, "ent-25") {
		t.Fatalf("discounts apply failed: %v\n%s", err, out)
	}
	if out, err = runSP(t, "", usageCmd(), "discounts", "delete", "ent-25", "--yes"); err != nil || !strings.Contains(out, "Deleted contract discount") {
		t.Fatalf("discounts delete failed: %v\n%s", err, out)
	}

	if out, err = runSP(t, "", usageCmd(), "licensed-seats", "list", "--active"); err != nil || !strings.Contains(out, "seat-alice") {
		t.Fatalf("licensed-seats list failed: %v\n%s", err, out)
	}
	if out, err = runSP(t, "", usageCmd(), "licensed-seats", "put", "seat-alice", "--principal", "alice@example.com", "--license-tier", "enterprise", "--active"); err != nil || !strings.Contains(out, "Saved licensed seat seat-alice") {
		t.Fatalf("licensed-seats put failed: %v\n%s", err, out)
	}
	seatsFile := filepath.Join(t.TempDir(), "seats.json")
	if err := os.WriteFile(seatsFile, []byte(`[{"principal_id":"bob@example.com","active":true}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err = runSP(t, "", usageCmd(), "licensed-seats", "sync", "-f", seatsFile); err != nil || !strings.Contains(out, "Synced 1 seats") {
		t.Fatalf("licensed-seats sync failed: %v\n%s", err, out)
	}
	if out, err = runSP(t, "", usageCmd(), "licensed-seats", "delete", "seat-alice", "--yes"); err != nil || !strings.Contains(out, "Deleted licensed seat") {
		t.Fatalf("licensed-seats delete failed: %v\n%s", err, out)
	}
}

func TestEnterpriseMDMFlashLiteAndSurfaceCapabilityFlagsCLI(t *testing.T) {
	oldURL, oldToken, oldOutput := apiURL, token, output
	t.Cleanup(func() { apiURL, token, output = oldURL, oldToken, oldOutput })
	out, err := runSP(t, "", newTestRootCmd(t), "mdm", "export", "--target", "files", "--os", "macos", "--access-point", "team", "--base-url", "https://ai.example.com", "--clients", "antigravity", "--flash-lite-model", "gemini-2.5-flash-lite", "-o", "json")
	if err != nil {
		t.Fatalf("mdm export --flash-lite-model failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "gemini-2.5-flash-lite") {
		t.Fatalf("expected flash-lite model in MDM export output: %s", out)
	}

	var putSurfaceBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/modules":
			_, _ = w.Write([]byte(`[{"name":"llmplex","contract_version":"v1"}]`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/llm/operations":
			_, _ = w.Write([]byte(`{"provider":{"id":"anthropic"},"operations":[{"id":"anthropic.messages","protocol":"anthropic-messages","method":"POST","path":"/v1/messages"},{"id":"anthropic.messages-count-tokens","protocol":"anthropic-messages","method":"POST","path":"/v1/messages/count_tokens"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/llm/surfaces/claude":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","message":"not found"}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/llm/surfaces/claude":
			raw, _ := io.ReadAll(r.Body)
			putSurfaceBody = string(raw)
			_, _ = w.Write([]byte(`{"id":"claude","revision":1,"spec":{"surface":{"id":"claude","protocol":"anthropic-messages","origin":"https://api.anthropic.com","models":["claude-sonnet-4-5"]}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	_, err = runLLMX(t, srv, "table", "llm", "surfaces", "create", "claude", "--provider", "anthropic", "--models", "claude-sonnet-4-5", "--secret-ref", "anthropic-key", "--prompt-cache-injection", "auto", "--input-token-limit", "200000", "--output-token-limit", "16384", "--thinking-supported", "--default-tier", "standard")
	if err != nil {
		t.Fatalf("llm surfaces create with capabilities failed: %v", err)
	}
	for _, want := range []string{`"prompt_cache_injection":"auto"`, `"input_token_limit":200000`, `"output_token_limit":16384`, `"thinking_supported":true`, `"default_tier":"standard"`} {
		if !strings.Contains(putSurfaceBody, want) {
			t.Fatalf("surface PUT body missing %s: %s", want, putSurfaceBody)
		}
	}

	var calls []spCall
	spServer(t, &calls, map[string]string{
		"PUT /api/v1/access-points/team": `{"tenant_id":"t","kind":"access-point","id":"team","revision":1,"spec":{"id":"team","caller_kinds":["user"],"models":[{"name":"claude-sonnet","surface_ref":"claude"}]}}`,
	})
	if _, err := runSP(t, "", accessPointsCmd(), "create", "team", "--model", "claude-sonnet=claude", "--input-token-limit", "200000", "--output-token-limit", "8192", "--thinking-supported", "--default-tier", "priority"); err != nil {
		t.Fatalf("access-points create with capability flags failed: %v", err)
	}
	if len(calls) < 2 || !strings.Contains(calls[1].body, `"input_token_limit":200000`) || !strings.Contains(calls[1].body, `"default_tier":"priority"`) {
		t.Fatalf("access-points create body missing capabilities: %+v", calls)
	}
}
