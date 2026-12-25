package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// statusStatsBody is a dashboard stats answer whose daily_cost_usd is a float
// that rounds to $0.00 and whose delegation count has no time window.
const statusStatsBody = `{"total_instances":4,"running_instances":1,"registered_agents":2,"active_planes":3,
"mcplex_instances":1,"a2aplex_instances":0,"skillsplex_instances":2,"llmplex_instances":1,
"daily_cost_usd":0.004,"daily_tokens":120,"daily_requests":5,"daily_unknown_cost_records":1,
"daily_unknown_usage_records":2,"usage_source":"ledger","tool_calls_24h":2,
"a2a_delegations_24h":7,"delegations_recorded_total":7,"policy_denials_24h":1}`

// statusSummaryBody is the usage ledger's managed summary for the same window,
// by plane and tool name: USD 0.004 estimated in all, exactly (3000 and 1000
// at scale 6), and one tool call (a tools/list exchange names no tool).
const statusSummaryBody = `{"group_by":["plane","tool_name"],"groups":[
{"key":{"plane":"llmplex","tool_name":""},"records":3,"requests":3,
 "tokens":{"input_tokens":100,"output_tokens":20},"tokens_unknown":{},"unknown_usage_records":0,
 "cost":[{"currency":"USD","basis":"estimated","amount":"3000","scale":6,"records":3}],"unknown_cost_records":0},
{"key":{"plane":"mcplex","tool_name":"search"},"records":1,"requests":1,
 "tokens":{},"tokens_unknown":{"input_tokens":1,"output_tokens":1},"unknown_usage_records":1,
 "cost":[{"currency":"USD","basis":"estimated","amount":"1000","scale":6,"records":1}],"unknown_cost_records":0},
{"key":{"plane":"mcplex","tool_name":""},"records":1,"requests":1,
 "tokens":{},"tokens_unknown":{"input_tokens":1,"output_tokens":1},"unknown_usage_records":1,
 "cost":[],"unknown_cost_records":1}],"records_scanned":5,"truncated":false}`

// statusAPI stands in for the API: the stats route answers statusStatsBody,
// the usage summary answers summary with summaryStatus. summaryStatus 0 closes
// the connection without an answer. It records the summary query.
func statusAPI(t *testing.T, summaryStatus int, summary string) (*httptest.Server, func() (url.Values, bool)) {
	t.Helper()
	var mu sync.Mutex
	var query url.Values
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/dashboard/stats":
			_, _ = w.Write([]byte(statusStatsBody))
		case "/api/v1/usage/summary":
			mu.Lock()
			query, called = r.URL.Query(), true
			mu.Unlock()
			if summaryStatus == 0 {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = conn.Close()
				}
				return
			}
			w.WriteHeader(summaryStatus)
			_, _ = w.Write([]byte(summary))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AIPLEX_URL", server.URL)
	t.Setenv("AIPLEX_TOKEN", "t")
	return server, func() (url.Values, bool) {
		mu.Lock()
		defer mu.Unlock()
		return query, called
	}
}

// runStatus runs `aiplex status` with args and returns what it wrote to
// standard output, whichever writer the command used.
func runStatus(t *testing.T, args ...string) string {
	t.Helper()
	saved := output
	t.Cleanup(func() { output = saved })
	root := newTestRootCmd(t)
	root.SetArgs(append([]string{"status"}, args...))
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(new(strings.Builder))
	printed, err := captureStdout(t, func() error {
		_, err := root.ExecuteC()
		return err
	})
	if err != nil {
		t.Fatalf("status %v: %v", args, err)
	}
	return printed + out.String()
}

// usageSection returns the lines from the 24-hour usage heading to the next
// blank line.
func usageSection(t *testing.T, out string) []string {
	t.Helper()
	lines := strings.Split(out, "\n")
	for i, line := range lines {
		if strings.Contains(line, "last 24h") && strings.HasSuffix(strings.TrimSpace(line), ":") {
			end := i + 1
			for end < len(lines) && strings.TrimSpace(lines[end]) != "" {
				end++
			}
			return lines[i:end]
		}
	}
	t.Fatalf("no 24-hour usage heading in:\n%s", out)
	return nil
}

// assertDashboardLabels checks the labels `aiplex status` and the TUI share:
// nothing is called LLM usage, planes are counted as having instances (planes,
// the text that says so), the SkillsPlex row is there, and the all-time
// delegation count is outside the 24-hour block.
func assertDashboardLabels(t *testing.T, out, planes string) {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "LLM ") {
			t.Errorf("a usage figure is still labeled LLM: %q", line)
		}
	}
	for _, want := range []string{planes, "SkillsPlex: 2 instances", "Policy denials, last 24h: 1", "Recorded delegations, all time: 7 (reported history"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "3 active") {
		t.Errorf("planes are still counted as active:\n%s", out)
	}
	for _, line := range usageSection(t, out) {
		if strings.Contains(line, "elegation") {
			t.Errorf("delegations are listed under the 24-hour heading: %q", line)
		}
	}
}

// The cost is the ledger's exact total with its basis, not the stats' float
// rounded to $0.00, and every usage figure is labeled as managed usage on
// every plane.
func TestStatusShowsExactManagedCost(t *testing.T) {
	_, summaryQuery := statusAPI(t, http.StatusOK, statusSummaryBody)
	before := time.Now()
	out := runStatus(t)

	if !strings.Contains(out, "USD 0.004000 (estimated)") {
		t.Errorf("cost is not the exact ledger total with its basis:\n%s", out)
	}
	if strings.Contains(out, "$") {
		t.Errorf("cost printed from the float:\n%s", out)
	}
	if !strings.Contains(out, "Managed usage, all planes, last 24h:") {
		t.Errorf("usage block is not labeled as managed usage on every plane:\n%s", out)
	}
	for _, want := range []string{"1 of 5 records (no price)", "120 input + output (of 5 records, 2 have no input count and 2 no output count)", "Requests:     5", "Tool calls:   1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	assertDashboardLabels(t, out, "Planes with instances: 3")

	q, called := summaryQuery()
	if !called {
		t.Fatal("the usage summary was not read")
	}
	if q.Get("source") != "managed" || q.Get("group_by") != "plane,tool_name" {
		t.Errorf("summary query %v, want source=managed and group_by=plane,tool_name", q)
	}
	since, err := time.Parse(time.RFC3339Nano, q.Get("since"))
	if err != nil {
		t.Fatalf("summary since %q: %v", q.Get("since"), err)
	}
	if d := before.Sub(since); d < 24*time.Hour-time.Minute || d > 24*time.Hour+time.Minute {
		t.Errorf("summary window starts %v before now, want 24h", d)
	}
}

// When the usage summary is refused or does not answer, the cost says so,
// never $0.00, and the rest of the dashboard is still printed.
func TestStatusCostWhenSummaryUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		want   string
	}{
		{"unavailable", http.StatusServiceUnavailable, "unavailable"},
		{"no answer", 0, "unavailable"},
		{"refused", http.StatusForbidden, "not visible to your roles"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			statusAPI(t, tc.status, `{"code":"USAGE_LEDGER_UNAVAILABLE","message":"usage ledger is not configured"}`)
			out := runStatus(t)
			if !strings.Contains(out, "Cost:         "+tc.want+"\n") {
				t.Errorf("cost does not read %q:\n%s", tc.want, out)
			}
			// The NOTE line quotes the request URL, whose timestamp can
			// contain "0.00"; no other line may look like an amount.
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "NOTE:") {
					continue
				}
				if strings.Contains(line, "$") || strings.Contains(line, "0.00") {
					t.Errorf("an unread cost was printed as an amount: %q", line)
				}
			}
			for _, want := range []string{"Instances: 4 total, 1 running", "Requests:     5", "120 input + output (2 records reported no usage)", "Tool calls:   2"} {
				if !strings.Contains(out, want) {
					t.Errorf("output missing %q:\n%s", want, out)
				}
			}
			assertDashboardLabels(t, out, "Planes with instances: 3")
		})
	}
}

// Totals of one currency and basis are added exactly across groups, at the
// finer scale; totals of different bases are listed apart, never added.
func TestStatusCostTotalsStayExactPerBasis(t *testing.T) {
	statusAPI(t, http.StatusOK, `{"group_by":["plane","tool_name"],"groups":[
{"key":{"plane":"llmplex","tool_name":""},"records":2,"requests":2,"tokens":{},"tokens_unknown":{},
 "cost":[{"currency":"USD","basis":"estimated","amount":"3000","scale":6,"records":1},
         {"currency":"USD","basis":"settled","amount":"1","scale":2,"records":1}]},
{"key":{"plane":"a2aplex","tool_name":""},"records":1,"requests":1,"tokens":{},"tokens_unknown":{},
 "cost":[{"currency":"USD","basis":"estimated","amount":"1","scale":2,"records":1}]}],"records_scanned":3}`)
	out := runStatus(t)
	if !strings.Contains(out, "Cost:         USD 0.013000 (estimated); USD 0.01 (settled)\n") {
		t.Errorf("cost totals not exact per basis:\n%s", out)
	}
	if !strings.Contains(out, "Tokens:       unknown\n") {
		t.Errorf("tokens no record reported are not unknown:\n%s", out)
	}
}

// -o json is the stats object, unchanged, and reads nothing else.
func TestStatusJSONIsTheStatsObject(t *testing.T) {
	_, summaryQuery := statusAPI(t, http.StatusOK, statusSummaryBody)
	out := runStatus(t, "-o", "json")

	var got, want map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("-o json is not one JSON object: %v\n%s", err, out)
	}
	if err := json.Unmarshal([]byte(statusStatsBody), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("-o json changed:\n got %v\nwant %v", got, want)
	}
	if _, called := summaryQuery(); called {
		t.Error("-o json read the usage summary")
	}
}

// The TUI dashboard shows the same figures with the same labels.
func TestTUIDashboardLabels(t *testing.T) {
	var stats aiplex.DashboardStats
	if err := json.Unmarshal([]byte(statusStatsBody), &stats); err != nil {
		t.Fatal(err)
	}
	var summary aiplex.UsageLedgerSummary
	if err := json.Unmarshal([]byte(statusSummaryBody), &summary); err != nil {
		t.Fatal(err)
	}
	render := func(u managedUsage) string {
		var model tea.Model = newTUIModel(nil)
		model, _ = model.Update(statsMsg{stats: &stats})
		model, _ = model.Update(usageMsg{u})
		return model.(tuiModel).renderDashboard()
	}

	out := render(managedUsage{summary: &summary})
	if !strings.Contains(out, "USD 0.004000 (estimated)") || strings.Contains(out, "$") {
		t.Errorf("TUI cost is not the exact ledger total:\n%s", out)
	}
	assertDashboardLabels(t, out, "3 with instances")

	out = render(managedUsage{err: &aiplex.Error{StatusCode: http.StatusServiceUnavailable, Code: "USAGE_LEDGER_UNAVAILABLE"}})
	if !strings.Contains(out, "Cost:         unavailable") || strings.Contains(out, "$") {
		t.Errorf("TUI cost with no summary:\n%s", out)
	}
	assertDashboardLabels(t, out, "3 with instances")
}

// `aiplex health` counts planes that have instances, of any status, and does
// not call them active.
func TestHealthNamesPlanesWithInstances(t *testing.T) {
	server, _ := statusAPI(t, http.StatusOK, statusSummaryBody)
	healthEnv(t, server.URL, "t")
	out, _ := runHealth(t, false)
	if !strings.Contains(out, "Planes with instances: 3") || strings.Contains(out, "3 active") {
		t.Errorf("health planes line:\n%s", out)
	}
}

// Token counts are per counter: one record with only input and another with
// only output are both missing a count, and a side nobody reported is
// unknown, not part of "input + output". A window of cached responses was
// not charged; its cost is not unknown.
func TestStatusTokenAndCachedCostWording(t *testing.T) {
	mixed := usageledger.SummaryGroup{
		Records:       2,
		Tokens:        map[string]int64{usageledger.CounterInput: 3, usageledger.CounterOutput: 4},
		TokensUnknown: map[string]int64{usageledger.CounterInput: 1, usageledger.CounterOutput: 1},
	}
	if got, want := dashLedgerTokens(mixed), "7 input + output (of 2 records, 1 have no input count and 1 no output count)"; got != want {
		t.Errorf("mixed: got %q, want %q", got, want)
	}
	inputOnly := usageledger.SummaryGroup{
		Records:       2,
		Tokens:        map[string]int64{usageledger.CounterInput: 3},
		TokensUnknown: map[string]int64{usageledger.CounterOutput: 2},
	}
	if got, want := dashLedgerTokens(inputOnly), "3 input, output unknown"; got != want {
		t.Errorf("input only: got %q, want %q", got, want)
	}
	cached, _ := mergeDashGroups([]usageledger.SummaryGroup{{Records: 2, CachedResponseRecords: 2, Cost: []usageledger.CostTotal{}}})
	if got, want := dashCostTotals(cached), "none charged (2 cached responses)"; got != want {
		t.Errorf("cached: got %q, want %q", got, want)
	}
	unpriced, _ := mergeDashGroups([]usageledger.SummaryGroup{{Records: 2, CachedResponseRecords: 1, UnknownCostRecords: 1}})
	if got := dashCostTotals(unpriced); got != usageUnknown {
		t.Errorf("a window with an unpriced record must read unknown, got %q", got)
	}
}
