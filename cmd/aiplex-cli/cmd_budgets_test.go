package main

import (
	"strings"
	"testing"
)

const budgetRecord = `{"tenant_id":"t","kind":"budget","id":"platform","revision":2,"spec":{"id":"platform","display_name":"Platform team","limit":{"unit":"cost","currency":"USD","amount":"250.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"members":{"groups":[{"source":"source-x","id":"platform-eng"}]}}}`

const budgetStatusJSON = `{"id":"platform","display_name":"Platform team","unit":"cost","currency":"USD","limit":"250.000000","spent":"12.500000","reserved":"1.000000","remaining":"236.500000","window":{"start":"2026-11-01T00:00:00Z","end":"2026-12-01T00:00:00Z"},"unknown_cost_requests":3,"on_unknown_cost":"allow_and_flag","threshold_events":[{"percent":50,"at":"2026-11-05T10:00:00Z","consumed":"125.000000"}],"children":[{"id":"chat","limit":"10","spent":"1","reserved":"0","remaining":"9","unit":"cost"}]}`

func TestBudgetsListGetStatusAndDelete(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/budgets":                 "[" + budgetRecord + "]",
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
	if err != nil || !strings.Contains(out, "Unknown cost: 3 request(s) (on_unknown_cost allow_and_flag)") || !strings.Contains(out, "THRESHOLD") || !strings.Contains(out, "Child budgets") {
		t.Fatalf("status: %v\n%s", err, out)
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
		"GET /api/v1/budgets":                     "[" + multiWindowSpec + "]",
		"GET /api/v1/budgets/seat-default":        multiWindowSpec,
		"PUT /api/v1/budgets/seat-default":        multiWindowSpec,
		"GET /api/v1/budgets/seat-single":         singleWindowSpec,
		"PUT /api/v1/budgets/seat-single":         singleWindowSpec,
		"PUT /api/v1/budgets/roll-seat":           `{"tenant_id":"t","kind":"budget","id":"roll-seat","revision":1,"spec":{"id":"roll-seat"}}`,
		"GET /api/v1/budgets/seat-default/status": multiWindowStatus,
		"POST /api/v1/budgets/preview":            previewResp,
		"GET /api/v1/iam/whoami":                  `{"identity":{"provider":"https://idp.example","pool_id":"people"}}`,
	})

	// 1. list: renders multi-window limits/windows cleanly and counts providers+models in MEMBERS (1 group + 1 provider + 1 model = 3).
	listOut, err := runSP(t, "", budgetsCmd(), "list")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(listOut, " ()") || !strings.Contains(listOut, "5h:10.00 USD") || !strings.Contains(listOut, "5h:rolling 5h") || !strings.Contains(listOut, " 3 ") {
		t.Fatalf("unexpected multi-window list output:\n%s", listOut)
	}

	// 2. get: renders per-window lines, partition, override, counts, provider/model members.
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
		"--include-agent-calls", "--provider", "openai", "--model", "gpt-4o")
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

