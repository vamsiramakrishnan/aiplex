package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const budgetRecord = `{"tenant_id":"t","kind":"budget","id":"platform","revision":2,"spec":{"id":"platform","display_name":"Platform team","limit":{"unit":"cost","currency":"USD","amount":"250.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"members":{"groups":[{"source":"source-x","id":"platform-eng"}]}}}`

const budgetStatusJSON = `{"id":"platform","display_name":"Platform team","unit":"cost","currency":"USD","limit":"250.000000","spent":"12.500000","reserved":"1.000000","remaining":"236.500000","window":{"start":"2026-11-01T00:00:00Z","end":"2026-12-01T00:00:00Z"},"unknown_cost_requests":3,"estimated_requests":2,"on_unknown_cost":"allow_and_flag","threshold_events":[{"percent":50,"at":"2026-11-05T10:00:00Z","consumed":"125.000000"}],"children":[{"id":"chat","limit":"10","spent":"1","reserved":"0","remaining":"9","unit":"cost"}]}`

func TestBudgetsListGetStatusAndDelete(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/budgets/":                "[" + budgetRecord + "]",
		"GET /api/v1/budgets/platform":        budgetRecord,
		"GET /api/v1/budgets/platform/status": budgetStatusJSON,
		"DELETE /api/v1/budgets/platform":     "204",
	})
	out, err := runSP(t, "", budgetsCmd(), "list")
	if err != nil || !strings.Contains(out, "250.00 USD") || !strings.Contains(out, "month (UTC)") || !strings.Contains(out, "Platform team") {
		t.Fatalf("list: %v\n%s", err, out)
	}
	out, err = runSP(t, "", budgetsCmd(), "get", "platform")
	if err != nil || !strings.Contains(out, "Unknown cost: deny") || !strings.Contains(out, "group platform-eng") || !strings.Contains(out, "remaining 236.500000") || !strings.Contains(out, "Alerts:   50, 80, 100 %") {
		t.Fatalf("get: %v\n%s", err, out)
	}
	if strings.Contains(out, "Counts:") {
		t.Fatalf("a budget that does not count tool calls prints no Counts line:\n%s", out)
	}
	out, err = runSP(t, "", budgetsCmd(), "status", "platform")
	if err == nil && strings.Contains(out, "Counts:") {
		t.Fatalf("status of a budget that does not count tool calls prints no Counts line:\n%s", out)
	}
	if err != nil || !strings.Contains(out, "Unknown cost: 3 request(s) (on_unknown_cost allow_and_flag)") || !strings.Contains(out, "Estimated: 2 request(s)") || !strings.Contains(out, "THRESHOLD") || !strings.Contains(out, "Child budgets") {
		t.Fatalf("status: %v\n%s", err, out)
	}
	if last := calls[len(calls)-1]; last.query != "" {
		t.Fatalf("status asked for %q", last.query)
	}
	if _, err = runSP(t, "", budgetsCmd(), "status", "platform", "--top-spenders"); err != nil || calls[len(calls)-1].query != "include_top_spenders=true" {
		t.Fatalf("status --top-spenders: %v, asked for %q", err, calls[len(calls)-1].query)
	}
	output = "json"
	out, err = runSP(t, "", budgetsCmd(), "status", "platform")
	output = "table"
	if err != nil || !strings.Contains(out, `"unknown_cost_requests": 3`) {
		t.Fatalf("json passthrough: %v\n%s", err, out)
	}
	// No terminal and no --yes: refuse before deleting anything.
	calls = nil
	if _, err = runSP(t, "", budgetsCmd(), "delete", "platform"); err == nil {
		t.Fatal("delete without --yes ran")
	}
	for _, c := range calls {
		if c.method == "DELETE" {
			t.Fatalf("delete was sent: %+v", c)
		}
	}
	calls = nil
	if out, err = runSP(t, "", budgetsCmd(), "delete", "platform", "--yes"); err != nil || !strings.Contains(out, "Deleted budget platform") {
		t.Fatalf("delete: %v %s", err, out)
	}
	if last := calls[len(calls)-1]; last.method != "DELETE" || last.ifMatch != "2" {
		t.Fatalf("delete must carry the revision it read: %+v", calls)
	}
}

func TestBudgetsFiltersAloneNeverSelectMembers(t *testing.T) {
	const spec = `{"id":"seat","partition":"per_principal","limit":{"unit":"requests","amount":"1"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},"members":{"providers":["google"],"model_prefixes":["gemini-"]}}`
	const legacy = `{"id":"seat","revision":1,"spec":` + spec + `}`
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/budgets/seat": legacy,
		"GET /api/v1/budgets/team": strings.ReplaceAll(strings.Replace(legacy, `"providers"`, `"projects":["team"],"providers"`, 1), "seat", "team"),
		"PUT /api/v1/budgets/seat": legacy,
		"PUT /api/v1/budgets/org":  `{"id":"org","revision":1}`,
	})
	for _, args := range [][]string{
		{"create", "seat", "--unit", "requests", "--amount", "1", "--window", "day", "--partition", "per_principal", "--provider", "google", "--model-prefix", "gemini-"},
		{"create", "seat", "-f", "-"},
		{"update", "team", "--remove", "project=team"},
	} {
		if _, err := runSP(t, spec, budgetsCmd(), args...); err == nil || !strings.Contains(err.Error(), "matches no requests") {
			t.Fatalf("%v: %v", args, err)
		}
	}
	for _, call := range calls {
		if call.method == "PUT" {
			t.Fatalf("sent ineffective budget: %+v", call)
		}
	}
	out, err := runSP(t, "", budgetsCmd(), "get", "seat")
	if err != nil || !strings.Contains(out, "matches no requests") || strings.Contains(out, "child budgets") {
		t.Fatalf("legacy budget warning: %v\n%s", err, out)
	}
	out, err = runSP(t, "", budgetsCmd(), "update", "seat", "--add", "project=team")
	if err != nil || strings.Contains(out, "Warning") || !strings.Contains(calls[len(calls)-1].body, `"projects":["team"]`) {
		t.Fatalf("repair: %v\n%s", err, out)
	}
	out, err = runSP(t, "", budgetsCmd(), "create", "org", "--unit", "requests", "--amount", "1", "--window", "day", "--model", "gemini-pro")
	if err != nil || !strings.Contains(out, "Only child budgets") {
		t.Fatalf("shared parent: %v\n%s", err, out)
	}
}

func TestBudgetsCreateBuildsTheSpecAndRefusesWithoutUpdate(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"PUT /api/v1/budgets/ci":       `{"tenant_id":"t","kind":"budget","id":"ci","revision":1,"spec":{"id":"ci"}}`,
		"GET /api/v1/budgets/platform": budgetRecord,
	})
	out, err := runSP(t, "", budgetsCmd(), "create", "ci", "--unit", "requests", "--amount", "5000", "--window", "6h", "--agent", "spiffe://x/ci", "--access-point", "ide", "--project", "apollo", "--threshold", "90")
	if err != nil || !strings.Contains(out, "Created budget ci") {
		t.Fatalf("create: %v\n%s", err, out)
	}
	var put spCall
	for _, c := range calls {
		if c.method == "PUT" {
			put = c
		}
	}
	for _, want := range []string{`"unit":"requests"`, `"amount":"5000"`, `"kind":"tumbling"`, `"hours":6`, `"agents":["spiffe://x/ci"]`, `"access_points":["ide"]`, `"projects":["apollo"]`, `"thresholds":[90]`} {
		if !strings.Contains(put.body, want) {
			t.Errorf("PUT body lacks %s: %s", want, put.body)
		}
	}
	if put.ifMatch != "0" {
		t.Fatalf("a new budget is created with revision 0: %q", put.ifMatch)
	}
	_, err = runSP(t, "", budgetsCmd(), "create", "platform", "--unit", "requests", "--amount", "1", "--window", "day")
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("an existing budget needs --update: %v", err)
	}
	if _, err = runSP(t, "", budgetsCmd(), "create", "x", "--unit", "requests", "--amount", "1", "--window", "rolling24h"); err == nil {
		t.Fatal("a rolling window was accepted")
	}
	if _, err = runSP(t, "", budgetsCmd(), "create", "x"); err == nil || !strings.Contains(err.Error(), "--unit") {
		t.Fatalf("missing flags: %v", err)
	}
}

func TestBudgetsPreviewRendersDrawsAndWhy(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"POST /api/v1/budgets/preview": `{"hypothetical":true,"plane":"llmplex","access_point":"ide","draws":[{"id":"team","direct":true,"reasons":["group:platform-eng"],"unit":"requests","limit":"20","window":{"kind":"calendar","unit":"month","time_zone":"UTC"}},{"id":"org","direct":false,"via_child":"team","unit":"requests","limit":"50","window":{"kind":"calendar","unit":"month","time_zone":"UTC"}}],"skipped":[{"id":"spend","reason":"tokens budgets count model traffic only"}],"notes":["The subject is hypothetical"]}`,
		"GET /api/v1/iam/whoami":       `{"identity":{"provider":"https://idp.example","pool_id":"people"}}`,
	})
	out, err := runSP(t, "", budgetsCmd(), "preview", "--group", "platform-eng", "--access-point", "ide")
	if err != nil || !strings.Contains(out, "group:platform-eng") || !strings.Contains(out, "via team") || !strings.Contains(out, "Skipped spend") || !strings.Contains(out, "hypothetical") {
		t.Fatalf("%v\n%s", err, out)
	}
	var post spCall
	for _, c := range calls {
		if c.method == "POST" {
			post = c
		}
	}
	if !strings.Contains(post.body, `"id":"platform-eng"`) || !strings.Contains(post.body, `"source":"source-`) {
		t.Fatalf("groups must be qualified with the signed-in identity provider: %s", post.body)
	}
}

func TestBudgetsIncludeToolCallsIsOptInOnCreateAndUpdate(t *testing.T) {
	var calls []spCall
	opted := strings.Replace(budgetRecord, `"members"`, `"include_tool_calls":true,"members"`, 1)
	spServer(t, &calls, map[string]string{
		"PUT /api/v1/budgets/spend":           `{"tenant_id":"t","kind":"budget","id":"spend","revision":1,"spec":{"id":"spend"}}`,
		"PUT /api/v1/budgets/platform":        opted,
		"GET /api/v1/budgets/platform":        opted,
		"GET /api/v1/budgets/platform/status": strings.Replace(budgetStatusJSON, `"unit":"cost"`, `"unit":"cost","include_tool_calls":true`, 1),
	})
	lastPut := func() string {
		for i := len(calls) - 1; i >= 0; i-- {
			if calls[i].method == "PUT" {
				return calls[i].body
			}
		}
		return ""
	}
	if _, err := runSP(t, "", budgetsCmd(), "create", "spend", "--unit", "cost", "--currency", "USD", "--amount", "5.00", "--window", "month"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(lastPut(), "include_tool_calls") {
		t.Fatalf("a budget created without the flag must not opt in: %s", lastPut())
	}
	if _, err := runSP(t, "", budgetsCmd(), "create", "spend", "--unit", "cost", "--currency", "USD", "--amount", "5.00", "--window", "month", "--include-tool-calls"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastPut(), `"include_tool_calls":true`) {
		t.Fatalf("create --include-tool-calls: %s", lastPut())
	}
	// update keeps the saved value unless the flag is given.
	if _, err := runSP(t, "", budgetsCmd(), "update", "platform", "--amount", "300.00"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lastPut(), `"include_tool_calls":true`) {
		t.Fatalf("update dropped the opt-in: %s", lastPut())
	}
	if _, err := runSP(t, "", budgetsCmd(), "update", "platform", "--include-tool-calls=false"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(lastPut(), "include_tool_calls") {
		t.Fatalf("update --include-tool-calls=false did not turn it off: %s", lastPut())
	}
	out, err := runSP(t, "", budgetsCmd(), "get", "platform")
	if err != nil || !strings.Contains(out, "Counts:   model and tool calls") {
		t.Fatalf("get: %v\n%s", err, out)
	}
	out, err = runSP(t, "", budgetsCmd(), "status", "platform")
	if err != nil || !strings.Contains(out, "Counts:    model and tool calls") {
		t.Fatalf("status: %v\n%s", err, out)
	}
}

func TestBudgetsEnterpriseMultiWindowRollingPartitionOverrideAndScopeKey(t *testing.T) {
	multiWindowSpec := `{"tenant_id":"t","kind":"budget","id":"seat-default","revision":4,"spec":{"id":"seat-default","display_name":"Standard Seat","partition":"per_principal","override_group":"seat-tier","precedence":10,"include_agent_calls":true,"windows":[{"id":"5h","limit":{"unit":"cost","currency":"USD","amount":"10.00"},"window":{"kind":"rolling","hours":5}},{"id":"monthly","limit":{"unit":"cost","currency":"USD","amount":"100.00"},"window":{"kind":"calendar","unit":"month","day_of_month":15,"reset_hour":6,"time_zone":"UTC"}}],"members":{"groups":[{"source":"source-x","id":"eng"}],"providers":["google-gemini-enterprise"],"models":["gemini-2.5-pro"]}}}`
	singleWindowSpec := `{"tenant_id":"t","kind":"budget","id":"seat-single","revision":2,"spec":{"id":"seat-single","partition":"per_principal","windows":[{"id":"5h","limit":{"unit":"cost","currency":"USD","amount":"10.00"},"window":{"kind":"rolling","hours":5}}],"members":{"groups":[{"source":"source-x","id":"eng"}]}}}`
	multiWindowStatus := `{"id":"seat-default","display_name":"Standard Seat","unit":"cost","currency":"USD","limit":"10.000000","spent":"2.500000","reserved":"0.000000","remaining":"7.500000","window":{"start":"2026-12-01T21:10:00Z","end":"2026-12-02T02:10:00Z"},"windows":[{"id":"5h","limit":"10.000000","spent":"2.500000","reserved":"0.000000","remaining":"7.500000","window":{"start":"2026-12-01T21:10:00Z","end":"2026-12-02T02:10:00Z"}},{"id":"monthly","limit":"100.000000","spent":"42.000000","reserved":"1.000000","remaining":"57.000000","window":{"start":"2026-11-15T06:00:00Z","end":"2026-12-15T06:00:00Z"}}],"partition":"per_principal","scope_key":"principal:alice","include_agent_calls":true,"override_group":"seat-tier","precedence":10}`
	previewResp := `{"hypothetical":true,"plane":"a2aplex","draws":[{"id":"seat-default","display_name":"Standard Seat","direct":true,"reasons":["group:eng","provider:google-gemini-enterprise"],"unit":"cost","currency":"USD","limit":"10.00","window":{"kind":"rolling","hours":5},"windows":[{"id":"5h","limit":{"unit":"cost","currency":"USD","amount":"10.00"},"window":{"kind":"rolling","hours":5}},{"id":"monthly","limit":{"unit":"cost","currency":"USD","amount":"100.00"},"window":{"kind":"calendar","unit":"month","day_of_month":15,"reset_hour":6,"time_zone":"UTC"}}],"partition":"per_principal","override_group":"seat-tier","precedence":10,"include_agent_calls":true}],"skipped":[],"notes":[]}`

	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/budgets/":                    "[" + multiWindowSpec + "]",
		"GET /api/v1/budgets/seat-default":        multiWindowSpec,
		"PUT /api/v1/budgets/seat-default":        multiWindowSpec,
		"GET /api/v1/budgets/seat-single":         singleWindowSpec,
		"PUT /api/v1/budgets/seat-single":         singleWindowSpec,
		"PUT /api/v1/budgets/roll-seat":           `{"tenant_id":"t","kind":"budget","id":"roll-seat","revision":1,"spec":{"id":"roll-seat"}}`,
		"GET /api/v1/budgets/seat-default/status": multiWindowStatus,
		"POST /api/v1/budgets/preview":            previewResp,
		"GET /api/v1/iam/whoami":                  `{"identity":{"provider":"https://idp.example","pool_id":"people"}}`,
	})

	// 1. list: only the group counts as a member. Provider and model are filters.
	listOut, err := runSP(t, "", budgetsCmd(), "list")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(listOut, " ()") || !strings.Contains(listOut, "5h:10.00 USD") || !strings.Contains(listOut, "5h:rolling 5h") || !strings.Contains(listOut, " 1 ") {
		t.Fatalf("unexpected multi-window list output:\n%s", listOut)
	}

	// 2. get: renders per-window lines, partition, override, counts, provider/model filters.
	getOut, err := runSP(t, "", budgetsCmd(), "get", "seat-default")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Window 5h: 10.00 USD per rolling 5h", "Window monthly: 100.00 USD per month (UTC)", "Partition: per_principal", "Override: group seat-tier (precedence 10)", "Counts:   model and agent calls", "provider google-gemini-enterprise", "model gemini-2.5-pro"} {
		if !strings.Contains(getOut, want) {
			t.Fatalf("get output missing %q:\n%s", want, getOut)
		}
	}

	// 3. status with --scope-key forwards query param and renders multi-window table and JSON fields.
	statusOut, err := runSP(t, "", budgetsCmd(), "status", "seat-default", "--scope-key", "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Partition: per_principal (scope principal:alice)", "Override:  group seat-tier (precedence 10)", "monthly", "42.000000", "Counts:    model and agent calls"} {
		if !strings.Contains(statusOut, want) {
			t.Fatalf("status output missing %q:\n%s", want, statusOut)
		}
	}
	if last := calls[len(calls)-1]; !strings.Contains(last.query, "scope_key=principal%3Aalice") {
		t.Fatalf("expected scope_key query in status request, got query=%q path=%q", last.query, last.path)
	}

	output = "json"
	statusJSONOut, err := runSP(t, "", budgetsCmd(), "status", "seat-default", "--scope-key", "principal:alice")
	output = "table"
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"windows"`, `"monthly"`, `"partition": "per_principal"`, `"scope_key": "principal:alice"`, `"override_group": "seat-tier"`, `"precedence": 10`, `"include_agent_calls": true`} {
		if !strings.Contains(statusJSONOut, want) {
			t.Fatalf("status -o json missing %s:\n%s", want, statusJSONOut)
		}
	}

	// 4. create with --window rolling --hours 5 --partition --override-group --precedence --include-agent-calls --provider --model.
	calls = nil
	_, err = runSP(t, "", budgetsCmd(), "create", "roll-seat",
		"--unit", "cost", "--currency", "USD", "--amount", "10.00",
		"--window", "rolling", "--hours", "5",
		"--partition", "per_principal", "--override-group", "seat-tier", "--precedence", "10",
		"--include-agent-calls", "--project", "team", "--provider", "openai", "--model", "gpt-4o")
	if err != nil {
		t.Fatalf("create rolling failed: %v", err)
	}
	var createBody string
	for _, c := range calls {
		if c.method == "PUT" {
			createBody = c.body
		}
	}
	for _, want := range []string{`"kind":"rolling"`, `"hours":5`, `"partition":"per_principal"`, `"override_group":"seat-tier"`, `"precedence":10`, `"include_agent_calls":true`, `"providers":["openai"]`, `"models":["gpt-4o"]`} {
		if !strings.Contains(createBody, want) {
			t.Fatalf("create PUT body missing %s: %s", want, createBody)
		}
	}

	// 5. update --amount on 2-window budget fails cleanly instead of sending broken {limit, windows};
	// update --amount on 1-window windows[] budget updates windows[0].limit.amount without setting top-level limit.
	calls = nil
	if _, err = runSP(t, "", budgetsCmd(), "update", "seat-default", "--amount", "20.00"); err == nil || !strings.Contains(err.Error(), "-f") {
		t.Fatalf("expected multi-window --amount error instructing -f, got %v", err)
	}
	for _, c := range calls {
		if c.method == "PUT" {
			t.Fatalf("multi-window update --amount should not have sent PUT: %s", c.body)
		}
	}
	calls = nil
	_, err = runSP(t, "", budgetsCmd(), "update", "seat-single", "--amount", "20.00", "--add", "provider=anthropic", "--add", "model=claude-sonnet-4")
	if err != nil {
		t.Fatalf("single-window windows[] update failed: %v", err)
	}
	var singlePut string
	for _, c := range calls {
		if c.method == "PUT" {
			singlePut = c.body
		}
	}
	if strings.Contains(singlePut, `"limit":{"unit"`) && !strings.Contains(singlePut, `"windows":[{"id":"5h","limit":{"unit":"cost","currency":"USD","amount":"20.00"}`) {
		t.Fatalf("unexpected single-window windows[] PUT body: %s", singlePut)
	}
	if !strings.Contains(singlePut, `"providers":["anthropic"]`) || !strings.Contains(singlePut, `"models":["claude-sonnet-4"]`) {
		t.Fatalf("update --add provider/model missing from PUT: %s", singlePut)
	}

	// 6. preview --provider --model forwards fields and renders multi-window summary.
	calls = nil
	previewOut, err := runSP(t, "", budgetsCmd(), "preview", "--group", "eng", "--plane", "a2aplex", "--provider", "google-gemini-enterprise", "--model", "gemini-2.5-pro")
	if err != nil {
		t.Fatalf("preview failed: %v", err)
	}
	if !strings.Contains(previewOut, "5h:10.00 USD") || !strings.Contains(previewOut, "5h:rolling 5h") {
		t.Fatalf("preview output missing multi-window summary:\n%s", previewOut)
	}
	var postBody string
	for _, c := range calls {
		if c.method == "POST" {
			postBody = c.body
		}
	}
	if !strings.Contains(postBody, `"provider":"google-gemini-enterprise"`) || !strings.Contains(postBody, `"model":"gemini-2.5-pro"`) {
		t.Fatalf("preview POST missing provider/model: %s", postBody)
	}
}

func TestBudgetsCreateAndUpdateAnchorSurfaceAndModelPrefix(t *testing.T) {
	anchor1 := "2026-03-10T06:00:00Z"
	anchor2 := "2026-04-01T00:00:00Z"
	anchoredSpec := `{"tenant_id":"t","kind":"budget","id":"vertex-1p","revision":2,"spec":{"id":"vertex-1p","display_name":"Vertex 1P","partition":"per_principal","override_group":"dev-tiers","counter_scope":"override_group","precedence":20,"limit":{"unit":"cost","currency":"USD","amount":"50.00"},"window":{"kind":"tumbling","hours":336,"anchor":"` + anchor1 + `"},"members":{"principals":["alice"],"surfaces":["vertex-shared","vertex-backup"],"model_prefixes":["gemini-","gemini-2.5-"]}}}`
	calendarSpec := `{"tenant_id":"t","kind":"budget","id":"cal-b","revision":1,"spec":{"id":"cal-b","limit":{"unit":"requests","amount":"100"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"}}}`
	rollingSpec := `{"tenant_id":"t","kind":"budget","id":"roll-b","revision":1,"spec":{"id":"roll-b","limit":{"unit":"requests","amount":"100"},"window":{"kind":"rolling","hours":5}}}`
	multiSpec := `{"tenant_id":"t","kind":"budget","id":"multi-b","revision":1,"spec":{"id":"multi-b","windows":[{"id":"w1","limit":{"unit":"requests","amount":"10"},"window":{"kind":"tumbling","hours":6}},{"id":"w2","limit":{"unit":"requests","amount":"50"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"}}]}}`

	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/iam/whoami":        `{"identity":{"provider":"https://idp.example","pool_id":"people"}}`,
		"GET /api/v1/budgets/":          "[" + anchoredSpec + "]",
		"GET /api/v1/budgets/vertex-1p": anchoredSpec,
		"PUT /api/v1/budgets/vertex-1p": anchoredSpec,
		"PUT /api/v1/budgets/new-1p":    `{"tenant_id":"t","kind":"budget","id":"new-1p","revision":1,"spec":{"id":"new-1p"}}`,
		"GET /api/v1/budgets/cal-b":     calendarSpec,
		"PUT /api/v1/budgets/cal-b":     calendarSpec,
		"GET /api/v1/budgets/roll-b":    rollingSpec,
		"GET /api/v1/budgets/multi-b":   multiSpec,
	})

	lastPutBody := func() map[string]any {
		t.Helper()
		for i := len(calls) - 1; i >= 0; i-- {
			if calls[i].method == "PUT" {
				var m map[string]any
				if err := json.Unmarshal([]byte(calls[i].body), &m); err != nil {
					t.Fatalf("unmarshal PUT body: %v\n%s", err, calls[i].body)
				}
				return m
			}
		}
		t.Fatalf("no PUT call recorded: %+v", calls)
		return nil
	}

	// 1. create with --window 336h --anchor, repeatable --surface, and case-sensitive --model-prefix.
	out, err := runSP(t, "", budgetsCmd(), "create", "new-1p",
		"--unit", "cost", "--currency", "USD", "--amount", "50.00",
		"--window", "336h", "--anchor", anchor1,
		"--user", "alice",
		"--surface", "vertex-shared", "--surface", "vertex-backup",
		"--model-prefix", "gemini-", "--model-prefix", "Gemini-2.5-")
	if err != nil {
		t.Fatalf("create with anchor/surface/model-prefix failed: %v", err)
	}
	if !strings.Contains(out, "every 336h (anchor "+anchor1+")") {
		t.Fatalf("create output missing anchor summary:\n%s", out)
	}
	body := lastPutBody()
	win := body["window"].(map[string]any)
	if win["kind"] != "tumbling" || win["hours"] != float64(336) || win["anchor"] != anchor1 {
		t.Fatalf("unexpected create window: %+v", win)
	}
	mem := body["members"].(map[string]any)
	if got := mem["surfaces"].([]any); len(got) != 2 || got[0] != "vertex-shared" || got[1] != "vertex-backup" {
		t.Fatalf("unexpected create surfaces: %+v", got)
	}
	if got := mem["model_prefixes"].([]any); len(got) != 2 || got[0] != "gemini-" || got[1] != "Gemini-2.5-" {
		t.Fatalf("unexpected create model_prefixes: %+v", got)
	}

	// 2. create with --window tumbling --hours 24 --anchor also works.
	calls = nil
	if _, err := runSP(t, "", budgetsCmd(), "create", "new-1p", "--unit", "requests", "--amount", "10", "--window", "tumbling", "--hours", "24", "--anchor", anchor1); err != nil {
		t.Fatalf("create tumbling --hours failed: %v", err)
	}
	win = lastPutBody()["window"].(map[string]any)
	if win["kind"] != "tumbling" || win["hours"] != float64(24) || win["anchor"] != anchor1 {
		t.Fatalf("unexpected tumbling --hours window: %+v", win)
	}

	// 3. create rejects --anchor on non-tumbling windows and invalid timestamps before any HTTP request.
	for name, args := range map[string][]string{
		"calendar_day":   {"create", "new-1p", "--unit", "requests", "--amount", "5", "--window", "day", "--anchor", anchor1},
		"calendar_month": {"create", "new-1p", "--unit", "requests", "--amount", "5", "--window", "month", "--anchor", anchor1},
		"rolling":        {"create", "new-1p", "--unit", "requests", "--amount", "5", "--window", "rolling", "--hours", "5", "--anchor", anchor1},
		"rolling_prefix": {"create", "new-1p", "--unit", "requests", "--amount", "5", "--window", "rolling-5h", "--anchor", anchor1},
		"non_utc_offset": {"create", "new-1p", "--unit", "requests", "--amount", "5", "--window", "6h", "--anchor", "2026-03-10T06:00:00+02:00"},
		"lowercase_z":    {"create", "new-1p", "--unit", "requests", "--amount", "5", "--window", "6h", "--anchor", "2026-03-10T06:00:00z"},
		"empty_anchor":   {"create", "new-1p", "--unit", "requests", "--amount", "5", "--window", "6h", "--anchor", ""},
		"bad_timestamp":  {"create", "new-1p", "--unit", "requests", "--amount", "5", "--window", "6h", "--anchor", "not-a-time"},
	} {
		calls = nil
		if _, err := runSP(t, "", budgetsCmd(), args...); err == nil {
			t.Errorf("%s: expected error, got nil", name)
		}
		if len(calls) != 0 {
			t.Errorf("%s: invalid input should not make HTTP requests, got %+v", name, calls)
		}
	}

	// 4. list & get render surfaces, model prefixes, anchor, and counter_scope cleanly.
	listOut, err := runSP(t, "", budgetsCmd(), "list")
	if err != nil || !strings.Contains(listOut, "every 336h (anchor "+anchor1+")") || !strings.Contains(listOut, " 1 ") {
		t.Fatalf("list output missing anchor/member count: err=%v\n%s", err, listOut)
	}
	getOut, err := runSP(t, "", budgetsCmd(), "get", "vertex-1p")
	if err != nil {
		t.Fatalf("get failed: %v", err)
	}
	for _, want := range []string{
		"every 336h (anchor " + anchor1 + ")",
		"Counter scope: override_group",
		"Filter:   surface vertex-shared",
		"Filter:   surface vertex-backup",
		"Filter:   model prefix gemini-",
		"Filter:   model prefix gemini-2.5-",
	} {
		if !strings.Contains(getOut, want) {
			t.Fatalf("get output missing %q:\n%s", want, getOut)
		}
	}

	// 5. update --amount preserves existing Anchor, Surfaces, and ModelPrefixes.
	calls = nil
	if _, err := runSP(t, "", budgetsCmd(), "update", "vertex-1p", "--amount", "75.00"); err != nil {
		t.Fatalf("update --amount failed: %v", err)
	}
	body = lastPutBody()
	win = body["window"].(map[string]any)
	mem = body["members"].(map[string]any)
	if win["anchor"] != anchor1 || len(mem["surfaces"].([]any)) != 2 || len(mem["model_prefixes"].([]any)) != 2 {
		t.Fatalf("update --amount did not preserve anchor/surfaces/model_prefixes: %+v", body)
	}

	// 6. update --window 12h preserves existing Anchor; --anchor replaces it; --clear-anchor removes it.
	calls = nil
	if _, err := runSP(t, "", budgetsCmd(), "update", "vertex-1p", "--window", "12h"); err != nil {
		t.Fatalf("update --window 12h failed: %v", err)
	}
	win = lastPutBody()["window"].(map[string]any)
	if win["hours"] != float64(12) || win["anchor"] != anchor1 {
		t.Fatalf("update --window 12h lost anchor: %+v", win)
	}

	calls = nil
	if _, err := runSP(t, "", budgetsCmd(), "update", "vertex-1p", "--anchor", anchor2); err != nil {
		t.Fatalf("update --anchor failed: %v", err)
	}
	win = lastPutBody()["window"].(map[string]any)
	if win["hours"] != float64(336) || win["anchor"] != anchor2 {
		t.Fatalf("update --anchor did not update anchor cleanly: %+v", win)
	}

	calls = nil
	if _, err := runSP(t, "", budgetsCmd(), "update", "vertex-1p", "--clear-anchor"); err != nil {
		t.Fatalf("update --clear-anchor failed: %v", err)
	}
	win = lastPutBody()["window"].(map[string]any)
	if _, hasAnchor := win["anchor"]; hasAnchor || win["kind"] != "tumbling" || win["hours"] != float64(336) {
		t.Fatalf("update --clear-anchor did not remove anchor: %+v", win)
	}

	// 7. update switching anchored tumbling -> calendar month clears anchor cleanly without error;
	// switching calendar -> tumbling with --anchor works cleanly too.
	calls = nil
	if _, err := runSP(t, "", budgetsCmd(), "update", "vertex-1p", "--window", "month"); err != nil {
		t.Fatalf("update --window month from anchored tumbling failed: %v", err)
	}
	win = lastPutBody()["window"].(map[string]any)
	if win["kind"] != "calendar" || win["unit"] != "month" || win["anchor"] != nil {
		t.Fatalf("unexpected calendar window after switching from tumbling: %+v", win)
	}

	calls = nil
	if _, err := runSP(t, "", budgetsCmd(), "update", "cal-b", "--window", "24h", "--anchor", anchor2); err != nil {
		t.Fatalf("update calendar -> anchored tumbling failed: %v", err)
	}
	win = lastPutBody()["window"].(map[string]any)
	if win["kind"] != "tumbling" || win["hours"] != float64(24) || win["anchor"] != anchor2 {
		t.Fatalf("unexpected window after switching calendar -> anchored tumbling: %+v", win)
	}

	// 8. update rejects invalid anchor combinations cleanly without PUT.
	for name, args := range map[string][]string{
		"anchor_and_clear":      {"update", "vertex-1p", "--anchor", anchor1, "--clear-anchor"},
		"anchor_on_calendar":    {"update", "cal-b", "--anchor", anchor1},
		"anchor_on_rolling":     {"update", "roll-b", "--anchor", anchor1},
		"anchor_with_month":     {"update", "vertex-1p", "--window", "month", "--anchor", anchor1},
		"anchor_on_multi":       {"update", "multi-b", "--anchor", anchor1},
		"clear_anchor_on_multi": {"update", "multi-b", "--clear-anchor"},
		"mix_surface_flags":     {"update", "vertex-1p", "--surface", "s1", "--add", "surface=s2"},
		"mix_prefix_flags":      {"update", "vertex-1p", "--model-prefix", "p1", "--remove", "model-prefix=p2"},
	} {
		calls = nil
		if _, err := runSP(t, "", budgetsCmd(), args...); err == nil {
			t.Errorf("%s: expected error, got nil", name)
		}
		for _, c := range calls {
			if c.method == "PUT" {
				t.Errorf("%s: invalid update sent PUT: %s", name, c.body)
			}
		}
	}

	// 9. update --add/--remove surface and model-prefix, plus direct --surface/--model-prefix replace & clear.
	calls = nil
	if _, err := runSP(t, "", budgetsCmd(), "update", "vertex-1p",
		"--add", "surface=vertex-eu", "--remove", "surface=vertex-backup",
		"--add", "model-prefix=claude-", "--remove", "model-prefix=gemini-2.5-"); err != nil {
		t.Fatalf("update --add/--remove surface/model-prefix failed: %v", err)
	}
	mem = lastPutBody()["members"].(map[string]any)
	if got := mem["surfaces"].([]any); len(got) != 2 || got[0] != "vertex-shared" || got[1] != "vertex-eu" {
		t.Fatalf("unexpected surfaces after --add/--remove: %+v", got)
	}
	if got := mem["model_prefixes"].([]any); len(got) != 2 || got[0] != "gemini-" || got[1] != "claude-" {
		t.Fatalf("unexpected model_prefixes after --add/--remove: %+v", got)
	}

	calls = nil
	if _, err := runSP(t, "", budgetsCmd(), "update", "vertex-1p", "--surface", "only-surf", "--model-prefix", "Opus-"); err != nil {
		t.Fatalf("update direct --surface/--model-prefix failed: %v", err)
	}
	mem = lastPutBody()["members"].(map[string]any)
	if got := mem["surfaces"].([]any); len(got) != 1 || got[0] != "only-surf" {
		t.Fatalf("unexpected surfaces after --surface replace: %+v", got)
	}
	if got := mem["model_prefixes"].([]any); len(got) != 1 || got[0] != "Opus-" {
		t.Fatalf("unexpected model_prefixes after --model-prefix replace: %+v", got)
	}

	calls = nil
	if _, err := runSP(t, "", budgetsCmd(), "update", "vertex-1p", "--surface", "", "--model-prefix", ""); err != nil {
		t.Fatalf("update clear --surface/--model-prefix failed: %v", err)
	}
	mem = lastPutBody()["members"].(map[string]any)
	if _, ok := mem["surfaces"]; ok {
		t.Fatalf("expected surfaces cleared, got %+v", mem)
	}
	if _, ok := mem["model_prefixes"]; ok {
		t.Fatalf("expected model_prefixes cleared, got %+v", mem)
	}
}

func TestBudgetsPreviewSurfaceResolvedWindowsOverrideTiersAndConflicts(t *testing.T) {
	previewJSON := `{
		"hypothetical": true,
		"plane": "llmplex",
		"surface": "vertex-shared",
		"draws": [
			{
				"id": "tier-pro",
				"display_name": "Pro Dev Tier",
				"parent": "org-parent",
				"direct": true,
				"reasons": ["principal:alice", "surface:vertex-shared", "model_prefix:gemini-2.5-"],
				"unit": "cost",
				"currency": "USD",
				"limit": "10.00",
				"window": {"kind": "rolling", "hours": 5},
				"windows": [
					{"id": "w5h", "limit": {"unit": "cost", "currency": "USD", "amount": "10.00"}, "window": {"kind": "rolling", "hours": 5}},
					{"id": "w14d", "limit": {"unit": "cost", "currency": "USD", "amount": "50.00"}, "window": {"kind": "tumbling", "hours": 336, "anchor": "2026-12-10T06:00:00Z"}}
				],
				"window_start": "2026-12-20T05:30:00Z",
				"window_end": "2026-12-20T10:30:00Z",
				"resolved_windows": [
					{"window_id": "w5h", "window_start": "2026-12-20T05:30:00Z", "window_end": "2026-12-20T10:30:00Z", "unit": "cost", "currency": "USD", "limit": "10.00"},
					{"window_id": "w14d", "window_start": "2026-12-10T06:00:00Z", "window_end": "2026-12-24T06:00:00Z", "unit": "cost", "currency": "USD", "limit": "50.00"}
				],
				"partition": "per_principal",
				"override_group": "dev-tiers",
				"counter_scope": "budget",
				"precedence": 50
			},
			{
				"id": "org-parent",
				"direct": false,
				"via_child": "tier-pro",
				"unit": "requests",
				"limit": "500",
				"window": {"kind": "calendar", "unit": "month", "time_zone": "UTC"},
				"window_start": "2026-12-01T00:00:00Z",
				"window_end": "2027-01-01T00:00:00Z"
			}
		],
		"skipped": [],
		"superseded": [
			{
				"id": "tier-base",
				"display_name": "Base Dev Tier",
				"override_group": "dev-tiers",
				"precedence": 10,
				"winner_id": "tier-pro",
				"winner_precedence": 50,
				"reasons": ["group:eng", "surface:vertex-shared", "model_prefix:gemini-"]
			}
		],
		"override_groups": [
			{
				"override_group": "dev-tiers",
				"winner_id": "tier-pro",
				"winner_precedence": 50,
				"superseded": [
					{
						"id": "tier-base",
						"display_name": "Base Dev Tier",
						"override_group": "dev-tiers",
						"precedence": 10,
						"winner_id": "tier-pro",
						"winner_precedence": 50,
						"reasons": ["group:eng", "surface:vertex-shared", "model_prefix:gemini-"]
					}
				]
			},
			{
				"override_group": "conflict-grp",
				"conflict": {
					"override_group": "conflict-grp",
					"precedence": 40,
					"budget_ids": ["tie-a", "tie-b"],
					"message": "ambiguous override_group \"conflict-grp\": equal precedence 40 between budgets tie-a, tie-b"
				}
			}
		],
		"conflicts": [
			{
				"override_group": "conflict-grp",
				"precedence": 40,
				"budget_ids": ["tie-a", "tie-b"],
				"message": "ambiguous override_group \"conflict-grp\": equal precedence 40 between budgets tie-a, tie-b"
			}
		],
		"notes": ["a real request would be refused with 409 QUOTA_BUDGET_AMBIGUOUS: ambiguous override_group \"conflict-grp\": equal precedence 40 between budgets tie-a, tie-b"]
	}`

	var calls []spCall
	spServer(t, &calls, map[string]string{
		"POST /api/v1/budgets/preview": previewJSON,
		"GET /api/v1/iam/whoami":       `{"identity":{"provider":"https://idp.example","pool_id":"people"}}`,
	})

	out, err := runSP(t, "", budgetsCmd(), "preview",
		"--user", "alice", "--group", "eng",
		"--surface", "vertex-shared", "--model", "gemini-2.5-pro")
	if err != nil {
		t.Fatalf("preview failed: %v", err)
	}

	var reqBody map[string]any
	for _, c := range calls {
		if c.method == "POST" {
			if err := json.Unmarshal([]byte(c.body), &reqBody); err != nil {
				t.Fatalf("unmarshal POST body: %v", err)
			}
		}
	}
	if reqBody["surface"] != "vertex-shared" || reqBody["model"] != "gemini-2.5-pro" {
		t.Fatalf("preview request missing surface/model: %+v", reqBody)
	}

	for _, want := range []string{
		"Preview for plane llmplex, surface vertex-shared",
		"WARNING: Override group conflicts",
		"conflict-grp (precedence 40, budgets [tie-a, tie-b])",
		"Resolved windows (window_start -> window_end / next reset)",
		"2026-12-20T05:30:00Z -> 2026-12-20T10:30:00Z",
		"2026-12-10T06:00:00Z -> 2026-12-24T06:00:00Z",
		"2026-12-01T00:00:00Z -> 2027-01-01T00:00:00Z",
		"Override groups",
		"winner",
		"superseded",
		"tier-base",
		"tier-pro (precedence 50)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("preview output missing %q:\n%s", want, out)
		}
	}

	// -o json preserves all fields losslessly.
	output = "json"
	jsonOut, err := runSP(t, "", budgetsCmd(), "preview", "--user", "alice", "--surface", "vertex-shared", "--model", "gemini-2.5-pro")
	output = "table"
	if err != nil {
		t.Fatalf("preview -o json failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(jsonOut), &parsed); err != nil {
		t.Fatalf("preview -o json invalid JSON: %v\n%s", err, jsonOut)
	}
	if parsed["surface"] != "vertex-shared" {
		t.Fatalf("preview -o json missing surface: %s", jsonOut)
	}
	if len(parsed["conflicts"].([]any)) != 1 || len(parsed["superseded"].([]any)) != 1 || len(parsed["override_groups"].([]any)) != 2 {
		t.Fatalf("preview -o json dropped override diagnostics: %s", jsonOut)
	}
	draws := parsed["draws"].([]any)
	firstDraw := draws[0].(map[string]any)
	if firstDraw["window_start"] != "2026-12-20T05:30:00Z" || len(firstDraw["resolved_windows"].([]any)) != 2 || firstDraw["counter_scope"] != "budget" {
		t.Fatalf("preview -o json dropped resolved window fields: %s", jsonOut)
	}

	// Empty draws with conflicts + superseded without override_groups fallback still renders cleanly.
	var fallbackCalls []spCall
	spServer(t, &fallbackCalls, map[string]string{
		"POST /api/v1/budgets/preview": `{
			"hypothetical": true,
			"plane": "llmplex",
			"draws": [],
			"skipped": [],
			"superseded": [{"id":"low","override_group":"tiers","precedence":10,"winner_id":"high","winner_precedence":50,"reasons":["surface:s1"]}],
			"conflicts": [{"override_group":"tie-g","precedence":20,"budget_ids":["a","b"],"message":"tie conflict"}],
			"notes": []
		}`,
	})
	fallbackOut, err := runSP(t, "", budgetsCmd(), "preview", "--surface", "s1")
	if err != nil {
		t.Fatalf("fallback preview failed: %v", err)
	}
	for _, want := range []string{"WARNING: Override group conflicts", "tie-g (precedence 20, budgets [a, b]): tie conflict", "This request would draw from no budget.", "high (precedence 50)", "superseded"} {
		if !strings.Contains(fallbackOut, want) {
			t.Fatalf("fallback preview missing %q:\n%s", want, fallbackOut)
		}
	}
}

// A budget saved by a newer release stops every call of the tenant. Finding,
// printing, replacing or deleting it must not depend on reading all of it.
func TestBudgetOfANewerRelease(t *testing.T) {
	const spec = `{"id":"seat","parent":"eng","limit":{"unit":"cost","currency":"USD","amount":"25.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"members":{"principals":["alice"]}}`
	const newer = `{"id":"seat","parent":"eng","limit":{"unit":"cost","currency":"USD","amount":"25.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"members":{"principals":["alice"],"regions":["eu"]}}`
	const parent = `{"tenant_id":"t","kind":"budget","id":"eng","revision":2,"spec":{"id":"eng","limit":{"unit":"cost","currency":"USD","amount":"100.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"members":{"groups":[{"source":"source-x","id":"eng"}]}}}`
	record := func(revision, spec string) string {
		return `{"tenant_id":"t","kind":"budget","id":"seat","revision":` + revision + `,"spec":` + spec + `}`
	}
	file := filepath.Join(t.TempDir(), "seat.json")
	if err := os.WriteFile(file, []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(stored, format string, args ...string) (stdout, stderr string, calls []spCall, err error) {
		t.Helper()
		spServer(t, &calls, map[string]string{
			"GET /api/v1/budgets/":        "[" + record("7", stored) + "," + parent + "]",
			"GET /api/v1/budgets/seat":    record("7", stored),
			"PUT /api/v1/budgets/seat":    record("8", spec),
			"DELETE /api/v1/budgets/seat": "204",
		})
		output = format
		var out, notes strings.Builder
		cmd := budgetsCmd()
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetOut(&out)
		cmd.SetErr(&notes)
		cmd.SetArgs(args)
		err = cmd.Execute()
		return out.String(), notes.String(), calls, err
	}
	const unknown = `budget contains an unmodeled field at "spec.members.regions"`
	const seen = "  limit: {\"unit\":\"cost\",\"currency\":\"USD\",\"amount\":\"25.00\"}\n" +
		"  window: {\"kind\":\"calendar\",\"unit\":\"month\",\"time_zone\":\"UTC\"}\n" +
		"  parent: \"eng\"\n" +
		"  members: {\"principals\":[\"alice\"],\"regions\":[\"eu\"]}\n"
	for _, tc := range []struct {
		args  []string
		shows bool // what it replaces
	}{
		{[]string{"delete", "seat", "--yes"}, false},
		{[]string{"update", "seat", "-f", file}, true},
		{[]string{"create", "seat", "-f", file, "--update"}, true},
	} {
		for _, stored := range []string{newer, spec} {
			_, notes, calls, err := run(stored, "table", tc.args...)
			if err != nil {
				t.Fatalf("%v: %v", tc.args, err)
			}
			if last := calls[len(calls)-1]; last.method == "GET" || strings.Trim(last.ifMatch, `"`) != "7" {
				t.Errorf("%v ended with %+v", tc.args, last)
			}
			if shown := strings.Contains(notes, "cannot read budget seat in full: "+unknown+"\nRevision 7 has:\n"+seen); shown != (tc.shows && stored == newer) {
				t.Errorf("%v shows what it replaces: %v\n%s", tc.args, shown, notes)
			}
		}
	}

	sorted := func(doc string) string {
		t.Helper()
		value, err := decodeSingleDoc([]byte(doc))
		if err != nil {
			t.Fatal(err, doc)
		}
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const listed = "Note: this release cannot read budget seat in full: " + unknown + ". Print it with: aiplex budgets get seat -o yaml\n"
	for _, format := range []string{"json", "yaml"} {
		out, notes, _, err := run(newer, format, "get", "seat")
		if err != nil || !strings.HasSuffix(notes, "cannot read it in full: "+unknown+"\n") {
			t.Errorf("get -o %s: %v\n%s", format, err, notes)
		}
		if sorted(out) != sorted(record("7", newer)) {
			t.Errorf("get -o %s printed\n%s", format, out)
		}
		out, notes, _, err = run(newer, format, "list")
		if err != nil || notes != listed {
			t.Errorf("list -o %s: %v\n%s", format, err, notes)
		}
		if sorted(out) != sorted("["+record("7", newer)+","+parent+"]") {
			t.Errorf("list -o %s printed\n%s", format, out)
		}
	}
	out, notes, _, err := run(newer, "table", "list")
	if err != nil || notes != listed {
		t.Errorf("list: %v\n%s", err, notes)
	}
	var cells [][]string
	for line := range strings.Lines(out) {
		cells = append(cells, strings.Fields(line))
	}
	if len(cells) != 3 || !slices.Equal(cells[1], []string{"seat", "unknown", "unknown", "unknown", "unknown", "unknown", "7"}) ||
		!slices.Equal(cells[2], []string{"eng", "-", "-", "100.00", "USD", "month", "(UTC)", "1", "2"}) {
		t.Errorf("list printed\n%s", out)
	}
	_, _, _, err = run(newer, "table", "get", "seat")
	if ce, ok := err.(*cliError); !ok || ce.code != exitUsage || !strings.HasSuffix(ce.msg, unknown) || !strings.Contains(strings.Join(ce.hints, "\n"), "budgets get seat -o yaml") {
		t.Errorf("get: %T %v", err, err)
	}
	// Changing one field would drop the one this release does not know.
	if _, _, calls, err := run(newer, "table", "update", "seat", "--amount", "5.00"); err == nil || !strings.Contains(err.Error(), "spec.members.regions") || len(calls) != 1 {
		t.Errorf("%v after %+v", err, calls)
	}
}

func TestBudgetsGetShowsTopUpAndRefusalSettings(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{"GET /api/v1/budgets/seat": `{"tenant_id":"t","kind":"budget","id":"seat","revision":7,"spec":{"id":"seat","limit":{"unit":"cost","currency":"USD","amount":"25.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"members":{"principals":["alice"]},"self_service_topup":false,"refusal_message":"Ask the platform team"}}`})
	out, err := runSP(t, "", budgetsCmd(), "get", "seat")
	if err != nil || !strings.Contains(out, "self_service_topup: false") || !strings.Contains(out, "Refusal message: Ask the platform team") {
		t.Fatalf("%v\n%s", err, out)
	}
}
