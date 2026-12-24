package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestExplainErrorDispatch(t *testing.T) {
	oldURL := apiURL
	apiURL = "http://127.0.0.1:8080"
	defer func() { apiURL = oldURL }()

	cases := []struct {
		name     string
		err      error
		wantCode int
		wantSub  string
		notSub   string
	}{
		{
			name:     "QUOTAPLEX_REQUIRED_409",
			err:      &aiplex.Error{StatusCode: 409, Code: "QUOTAPLEX_REQUIRED", Message: "QuotaPlex is disabled"},
			wantCode: exitConflict,
			wantSub:  "aiplex dev --quota",
		},
		{
			name:     "QUOTAPLEX_REQUIRED_503",
			err:      &aiplex.Error{StatusCode: 503, Code: "QUOTAPLEX_REQUIRED", Message: "QuotaPlex is disabled"},
			wantCode: exitError,
			wantSub:  "aiplex dev --quota",
		},
		{
			name:     "BUDGET_HAS_CHILDREN",
			err:      &aiplex.Error{StatusCode: 409, Code: "BUDGET_HAS_CHILDREN", Message: "budget has child budgets"},
			wantCode: exitConflict,
			wantSub:  "child budgets",
			notSub:   "changed since you read it",
		},
		{
			name:     "QUOTA_BUDGET_EXHAUSTED",
			err:      &aiplex.Error{StatusCode: 429, Code: "QUOTA_BUDGET_EXHAUSTED", Message: "budget team exhausted", RetryAfter: 30 * time.Second},
			wantCode: exitError,
			wantSub:  "aiplex budgets status",
		},
		{
			name:     "QUOTA_BUDGET_COST_UNKNOWN",
			err:      &aiplex.Error{StatusCode: 403, Code: "QUOTA_BUDGET_COST_UNKNOWN", Message: "model has no price"},
			wantCode: exitAuth,
			wantSub:  "aiplex dev --quota-tariff",
		},
		{
			name:     "QUOTA_MEMBERSHIP_UNAVAILABLE",
			err:      &aiplex.Error{StatusCode: 503, Code: "QUOTA_MEMBERSHIP_UNAVAILABLE", Message: "membership store down"},
			wantCode: exitError,
			wantSub:  "aiplex whoami --server",
		},
		{
			name:     "QUOTA_ACTOR_MEMBERSHIP_UNAVAILABLE",
			err:      &aiplex.Error{StatusCode: 503, Code: "QUOTA_ACTOR_MEMBERSHIP_UNAVAILABLE", Message: "actor authority down"},
			wantCode: exitError,
			wantSub:  "aiplex whoami --server",
		},
		{
			name:     "QUOTA_BUDGETS_UNAVAILABLE",
			err:      &aiplex.Error{StatusCode: 503, Code: "QUOTA_BUDGETS_UNAVAILABLE", Message: "budget store down"},
			wantCode: exitError,
			wantSub:  "budget evaluation or the quota store is unavailable",
		},
		{
			name:     "other_409_preserves_message",
			err:      &aiplex.Error{StatusCode: 409, Code: "CUSTOM_CONFLICT", Message: "specific conflict detail"},
			wantCode: exitConflict,
			wantSub:  "specific conflict detail",
			notSub:   "changed since you read it",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ce := explain(nil, nil, tc.err)
			if ce.code != tc.wantCode {
				t.Fatalf("code=%d want %d (msg=%q hints=%v)", ce.code, tc.wantCode, ce.msg, ce.hints)
			}
			full := ce.msg + "\n" + strings.Join(ce.hints, "\n")
			if !strings.Contains(full, tc.wantSub) {
				t.Errorf("expected %q in %q", tc.wantSub, full)
			}
			if tc.notSub != "" && strings.Contains(full, tc.notSub) {
				t.Errorf("unexpected %q in %q", tc.notSub, full)
			}
		})
	}
}

func TestSPExplainOnlyTreatsRevisionConflictsAsRevisionConflicts(t *testing.T) {
	revErr := spExplain("save budget", &aiplex.Error{StatusCode: 409, Code: "REVISION_CONFLICT", Message: "changed"})
	if !strings.Contains(revErr.Error(), "latest revision") {
		t.Fatalf("expected revision conflict hint, got: %v", revErr)
	}
	if ce := explain(nil, nil, revErr); ce.code != exitConflict {
		t.Fatalf("expected exitConflict, got: %+v", ce)
	}

	childErr := spExplain("delete budget", &aiplex.Error{StatusCode: 409, Code: "BUDGET_HAS_CHILDREN", Message: "budget has children"})
	if strings.Contains(childErr.Error(), "latest revision") {
		t.Fatalf("BUDGET_HAS_CHILDREN should not be mislabeled as revision conflict: %v", childErr)
	}
	explained := explain(nil, nil, childErr)
	if !strings.Contains(explained.msg+strings.Join(explained.hints, " "), "child") {
		t.Fatalf("expected child budget explanation, got: %+v", explained)
	}
}

// Quota and budget wording is for the gateway's own refusals, which it marks
// with X-Aiplex-Error-Code. The same JSON-RPC body without the mark is the tool
// server's own error: the call reached the tool, so it is not a quota refusal.
func TestExplainToolCallQuotaErrors(t *testing.T) {
	call := func(t *testing.T, status int, code, body string) error {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if code != "" {
				w.Header().Set("X-Aiplex-Error-Code", code)
			}
			w.WriteHeader(status)
			w.Write([]byte(body))
		}))
		defer server.Close()
		_, err := aiplex.NewClient(server.URL).CallConnectionTool(context.Background(), "local-tools", "echo", nil)
		if err == nil {
			t.Fatal("expected an error")
		}
		return explainToolCall("local-tools", "echo", err)
	}
	text := func(err error) string {
		var ce *cliError
		if !errors.As(err, &ce) {
			t.Fatalf("expected cliError, got %T: %v", err, err)
		}
		return ce.msg + "\n" + strings.Join(ce.hints, "\n")
	}
	exhausted := `{"jsonrpc":"2.0","id":1,"error":{"code":-32003,"message":"budget exhausted","data":{"reason":"quota_budget_exhausted"}}}`
	full := text(call(t, http.StatusTooManyRequests, "QUOTA_BUDGET_EXHAUSTED", exhausted))
	if !strings.Contains(full, "aiplex budgets status") {
		t.Errorf("expected budget status hint, got: %s", full)
	}
	if strings.Contains(full, "rules list") {
		t.Errorf("quota error must not suggest tool policy rules: %s", full)
	}

	cost := `{"jsonrpc":"2.0","id":1,"error":{"code":-32003,"message":"unknown tool cost","data":{"reason":"quota_budget_cost_unknown"}}}`
	if full := text(call(t, http.StatusForbidden, "QUOTA_BUDGET_COST_UNKNOWN", cost)); !strings.Contains(full, "aiplex dev --quota-tariff") {
		t.Fatalf("expected tariff hint for quota_budget_cost_unknown, got: %s", full)
	}

	membership := `{"jsonrpc":"2.0","id":1,"error":{"code":-32003,"message":"membership invalid","data":{"reason":"quota_membership_invalid"}}}`
	if full := text(call(t, http.StatusTooManyRequests, "QUOTA_MEMBERSHIP_INVALID", membership)); !strings.Contains(full, "aiplex whoami --server") {
		t.Fatalf("expected whoami hint for quota_membership_invalid, got: %s", full)
	}

	rate := `{"jsonrpc":"2.0","id":1,"error":{"code":-32003,"message":"rate exhausted","data":{"reason":"quota_rate_exhausted"}}}`
	if full := text(call(t, http.StatusTooManyRequests, "QUOTA_RATE_EXHAUSTED", rate)); !strings.Contains(full, "Wait a moment and try again.") {
		t.Fatalf("expected retry hint for quota_rate_exhausted, got: %s", full)
	}

	// A tool server that uses -32003 or a quota_* reason for its own error.
	for _, body := range []string{exhausted, cost} {
		full := text(call(t, http.StatusOK, "", body))
		if !strings.Contains(full, "the tool server answered echo on local-tools") || strings.Contains(full, "refused by") || strings.Contains(full, "budgets status") || strings.Contains(full, "quota-tariff") {
			t.Errorf("tool server error shown as an AIPlex refusal: %s", full)
		}
		if !strings.Contains(full, "not marked as an AIPlex refusal") {
			t.Errorf("tool server error does not say the call reached the tool: %s", full)
		}
	}
}

func TestUsageSummaryCacheHitAndUncachedInput(t *testing.T) {
	ratio := 0.75
	uncached := int64(250)
	summary := &usageledger.Summary{
		GroupBy: []string{"tag:by_dag"},
		Groups: []usageledger.SummaryGroup{
			{
				Key:                 map[string]string{"tag:by_dag": "dag-known"},
				Records:             2,
				Requests:            2,
				Tokens:              map[string]int64{usageledger.CounterInput: 1000, usageledger.CounterCacheRead: 750, usageledger.CounterOutput: 100},
				TokensUnknown:       map[string]int64{},
				CacheHitRatio:       &ratio,
				UncachedInputTokens: &uncached,
			},
			{
				Key:           map[string]string{"tag:by_dag": "dag-unknown"},
				Records:       1,
				Requests:      1,
				Tokens:        map[string]int64{usageledger.CounterInput: 100},
				TokensUnknown: map[string]int64{usageledger.CounterCacheRead: 1},
			},
		},
	}

	oldOutput := output
	output = "wide"
	defer func() { output = oldOutput }()

	var buf bytes.Buffer
	usageSummaryTable(summary).render(&buf)
	out := buf.String()
	for _, want := range []string{"CACHE-R", "CACHE HIT", "UNCACHED IN", "75.0%", "250"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in summary table:\n%s", want, out)
		}
	}
	var unknownLine string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "dag-unknown") {
			unknownLine = l
		}
	}
	if unknownLine == "" {
		t.Fatalf("dag-unknown row missing:\n%s", out)
	}
	if strings.Contains(unknownLine, "0.0%") || strings.Contains(unknownLine, " 0% ") {
		t.Errorf("nil cache_hit_ratio must render unknown, never 0%%: %q", unknownLine)
	}
	if strings.Count(unknownLine, "unknown") < 4 {
		t.Errorf("expected unknown for unreported cache/uncached/cost fields: %q", unknownLine)
	}
}

func TestUsageDetailShowsBudgetIDsAndToolPolicyRuleAndStatusErrorClass(t *testing.T) {
	rec := usageledger.Record{
		ID:             "ul_1",
		Plane:          usageledger.PlaneMCP,
		ToolName:       "files.delete",
		Status:         usageledger.StatusDenied,
		ErrorClass:     "tool_policy_denied",
		ToolPolicyRule: "deny-delete",
		BudgetIDs:      []string{"team-a", "org-root"},
		Source:         usageledger.SourceManaged,
		Requests:       1,
		Cost:           usageledger.UnknownCost(),
	}
	if got := usageStatusCell(rec); got != "denied (tool_policy_denied)" {
		t.Fatalf("usageStatusCell = %q, want denied (tool_policy_denied)", got)
	}
	rows := usageRecordDetail(rec)
	got := map[string]string{}
	for _, r := range rows {
		got[r[0]] = r[1]
	}
	if got["budget_ids"] != "team-a, org-root" {
		t.Errorf("budget_ids = %q", got["budget_ids"])
	}
	if got["tool_policy_rule"] != "deny-delete" {
		t.Errorf("tool_policy_rule = %q", got["tool_policy_rule"])
	}
}

func TestRenderBudgetStatusTopSpendersUnknownAndBudgetsGetUnit(t *testing.T) {
	var buf bytes.Buffer
	st := &aiplex.BudgetStatus{
		ID:        "team",
		Unit:      "cost",
		Currency:  "USD",
		Limit:     "10.00",
		Spent:     "1.50",
		Reserved:  "0.00",
		Remaining: "8.50",
		TopSpenders: []aiplex.BudgetSpender{
			{PrincipalID: "p1", Display: "alice@example.com", Requests: 2, UnknownCostRecords: 2},
			{PrincipalID: "p2", Display: "bob@example.com", Requests: 3, Cost: []usageledger.CostTotal{{Currency: "USD", Basis: "estimated", Amount: "150", Scale: 2, Records: 2}}, UnknownCostRecords: 1},
		},
	}
	renderBudgetStatus(&buf, st)
	out := buf.String()
	if strings.Contains(out, "- +2 unknown") {
		t.Fatalf("TopSpenders must not render '- +N unknown':\n%s", out)
	}
	if !strings.Contains(out, "unknown (2 records)") {
		t.Fatalf("expected 'unknown (2 records)' in:\n%s", out)
	}
	if !strings.Contains(out, "(+1 unknown)") {
		t.Fatalf("expected '(+1 unknown)' in:\n%s", out)
	}
	for _, c := range []struct {
		spenders []aiplex.BudgetSpender
		none     bool
	}{{spenders: []aiplex.BudgetSpender{}, none: true}, {spenders: nil}} { // summed, and not known or not asked for
		buf.Reset()
		st.TopSpenders = c.spenders
		renderBudgetStatus(&buf, st)
		if got := strings.Contains(buf.String(), "none in this window"); got != c.none {
			t.Errorf("%#v: says none: %t\n%s", c.spenders, got, buf.String())
		}
	}

	// Verify budgets get includes unit on counters.
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/budgets/platform":        budgetRecord,
		"GET /api/v1/budgets/platform/status": budgetStatusJSON,
	})
	getOut, err := runSP(t, "", budgetsCmd(), "get", "platform")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(getOut, "of 250.000000 USD") {
		t.Fatalf("budgets get must show unit/currency on counters line:\n%s", getOut)
	}

	// Verify dev try surfaces decoded API error body instead of generic message.
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "application/json")
	rec.Header().Set("X-Aiplex-Request-Id", "req-try-1")
	rec.WriteHeader(http.StatusTooManyRequests)
	rec.WriteString(`{"error":{"code":"QUOTA_BUDGET_EXHAUSTED","message":"budget team exhausted"}}`)
	apiErr := decodeDevTryError(rec.Result(), "req-try-1")
	if apiErr.Code != "QUOTA_BUDGET_EXHAUSTED" || !strings.Contains(apiErr.Message, "budget team exhausted") || apiErr.RequestID != "req-try-1" {
		t.Fatalf("expected decoded API error from dev try, got: %+v", apiErr)
	}
}

func TestExplainGateway503CredentialUnavailable(t *testing.T) {
	oldURL := apiURL
	apiURL = "http://127.0.0.1:8080"
	defer func() { apiURL = oldURL }()

	err := explainGateway503("tools/list", "keyed-missing", &aiplex.Error{
		StatusCode: http.StatusServiceUnavailable,
		Code:       "CREDENTIAL_UNAVAILABLE",
		Message:    "operator tool credential unavailable",
	})
	var ce *cliError
	if !errors.As(err, &ce) {
		t.Fatalf("expected cliError, got %T: %v", err, err)
	}
	full := ce.msg + "\n" + strings.Join(ce.hints, "\n")
	for _, want := range []string{"aiplex mcp connections get keyed-missing", "AIPLEX_TOOL_SECRET_<NAME>"} {
		if !strings.Contains(full, want) {
			t.Errorf("expected %q in:\n%s", want, full)
		}
	}
}
