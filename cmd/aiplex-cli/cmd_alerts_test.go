package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
)

const (
	alertEventsBody  = `{"events":["budget.threshold.80","budget.exhausted","policy.denial"],"formats":["generic","slack","pagerduty"]}`
	alertWebhookJSON = `{"id":"ops-slack","revision":2,"spec":{"id":"ops-slack","display_name":"Ops Slack","enabled":true,"format":"slack","url":"https://hooks.slack.com/services/T/B/X","signing_secret_ref":"slack-hmac","events":["budget.exhausted","policy.denial"],"budget_ids":["team"],"timeout_ms":5000}}`
)

func TestAlertsEventsListAndGet(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/alerts/event-types":        alertEventsBody,
		"GET /api/v1/alerts/webhooks":           `{"webhooks":[` + alertWebhookJSON + `]}`,
		"GET /api/v1/alerts/webhooks/ops-slack": alertWebhookJSON,
	})

	out, err := runSP(t, "", alertsCmd(), "events")
	if err != nil || !strings.Contains(out, "budget.exhausted") || !strings.Contains(out, "Formats: generic, slack, pagerduty") {
		t.Fatalf("alerts events: %v\n%s", err, out)
	}

	out, err = runSP(t, "", alertsCmd(), "list")
	if err != nil || !strings.Contains(out, "ops-slack") || !strings.Contains(out, "slack") || !strings.Contains(out, "budget.exhausted") {
		t.Fatalf("alerts list: %v\n%s", err, out)
	}

	output = "wide"
	wideOut, err := runSP(t, "", alertsCmd(), "list")
	if err != nil || !strings.Contains(wideOut, "slack-hmac") || !strings.Contains(wideOut, "5000ms") {
		t.Fatalf("alerts list wide: %v\n%s", err, wideOut)
	}

	output = "table"
	getOut, err := runSP(t, "", alertsCmd(), "get", "ops-slack")
	if err != nil || !strings.Contains(getOut, "Alert webhook ops-slack (revision 2)") || !strings.Contains(getOut, "slack-hmac (reference only)") {
		t.Fatalf("alerts get: %v\n%s", err, getOut)
	}
}

func TestAlertsApplyCreatesReplacesAndPinsRevision(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/alerts/webhooks/ops-slack": alertWebhookJSON,
		"PUT /api/v1/alerts/webhooks/ops-slack": strings.Replace(alertWebhookJSON, `"revision":2`, `"revision":3`, 1),
		"PUT /api/v1/alerts/webhooks/fresh":     `{"id":"fresh","revision":1,"spec":{"id":"fresh","display_name":"Fresh","enabled":true,"format":"generic","url":"https://alerts.example.com/hook","events":["policy.denial"],"timeout_ms":5000}}`,
	})

	// Create new webhook via alias "put" when absent -> If-Match: 0 and "Created".
	freshSpec := `{"id":"fresh","enabled":true,"format":"generic","url":"https://alerts.example.com/hook","events":["policy.denial"]}`
	out, err := runSP(t, freshSpec, alertsCmd(), "put", "-f", "-")
	if err != nil || !strings.Contains(out, "Created alert webhook fresh (revision 1)") {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if put := lastPut(t, calls); put.ifMatch != "0" {
		t.Fatalf("create must send If-Match 0: %+v", put)
	}

	// Replace existing webhook from bare spec -> reads revision 2, sends If-Match: 2, prints "Replaced".
	calls = nil
	replaceSpec := `id: ops-slack
enabled: true
format: slack
url: https://hooks.slack.com/services/T/B/X
events: [budget.exhausted]
`
	out, err = runSP(t, replaceSpec, alertsCmd(), "apply", "-f", "-")
	if err != nil || !strings.Contains(out, "Replaced alert webhook ops-slack (revision 3)") {
		t.Fatalf("replace: %v\n%s", err, out)
	}
	if put := lastPut(t, calls); put.ifMatch != "2" {
		t.Fatalf("replace must send read revision 2: %+v", put)
	}

	// Record envelope from `get -o yaml` pins revision without issuing a GET first.
	calls = nil
	out, err = runSP(t, alertWebhookJSON, alertsCmd(), "apply", "-f", "-")
	if err != nil || !strings.Contains(out, "Expected revision 2, from the file (pinned)") {
		t.Fatalf("record round-trip: %v\n%s", err, out)
	}
	if len(calls) != 1 || calls[0].method != "PUT" || calls[0].ifMatch != "2" {
		t.Fatalf("pinned record must skip GET and PUT with If-Match 2: %+v", calls)
	}

	// Explicit --expected-revision that disagrees with file revision fails locally (exit 2).
	calls = nil
	cmd := alertsCmd()
	if _, err := runSP(t, alertWebhookJSON, cmd, "apply", "-f", "-", "--expected-revision", "9"); codeOf(cmd, err) != exitUsage {
		t.Fatalf("conflicting expected-revision must exit 2: %v", err)
	}
	// Unknown field fails locally before network.
	cmd = alertsCmd()
	if _, err := runSP(t, `{"id":"fresh","unknown_field":true,"url":"https://alerts.example.com/hook","events":["policy.denial"]}`, cmd, "apply", "-f", "-"); codeOf(cmd, err) != exitUsage {
		t.Fatalf("unknown field must exit 2: %v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("invalid inputs reached API: %+v", calls)
	}
}

func TestAlertsDeleteAndTestDelivery(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/alerts/webhooks/ops-slack":       alertWebhookJSON,
		"DELETE /api/v1/alerts/webhooks/ops-slack":    `{}`,
		"POST /api/v1/alerts/webhooks/ops-slack/test": `{"webhook_id":"ops-slack","event_id":"evt-1","status_code":200,"delivered":true,"duration_ms":42}`,
		"POST /api/v1/alerts/webhooks/broken/test":    `{"webhook_id":"broken","event_id":"evt-2","status_code":502,"delivered":false,"duration_ms":100,"error":"bad gateway"}`,
	})

	out, err := runSP(t, "", alertsCmd(), "delete", "ops-slack", "--yes")
	if err != nil || !strings.Contains(out, "Deleted alert webhook ops-slack") {
		t.Fatalf("delete: %v\n%s", err, out)
	}
	if last := calls[len(calls)-1]; last.method != "DELETE" || last.ifMatch != "2" {
		t.Fatalf("delete must send read revision 2: %+v", calls)
	}

	out, err = runSP(t, "", alertsCmd(), "test", "ops-slack")
	if err != nil || !strings.Contains(out, "Delivered:  true") || !strings.Contains(out, "42ms") {
		t.Fatalf("test delivered: %v\n%s", err, out)
	}

	output = "json"
	jout, err := runSP(t, "", alertsCmd(), "test", "ops-slack")
	if err != nil {
		t.Fatal(err)
	}
	var res map[string]any
	if json.Unmarshal([]byte(jout), &res) != nil || res["delivered"] != true {
		t.Fatalf("test json invalid: %s", jout)
	}

	output = "table"
	cmd := alertsCmd()
	out, err = runSP(t, "", cmd, "test", "broken")
	if err == nil || codeOf(cmd, err) != exitError || !strings.Contains(out, "bad gateway") {
		t.Fatalf("failed delivery must exit 1: err=%v out=%s", err, out)
	}
}

func TestAlertsEventsShowsWhatEachAlertMeans(t *testing.T) {
	var calls []spCall
	raw, err := json.Marshal(alerts.EventCatalog())
	if err != nil {
		t.Fatal(err)
	}
	spServer(t, &calls, map[string]string{"GET /api/v1/alerts/event-types": string(raw)})
	out, err := runSP(t, "", alertsCmd(), "events")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range alerts.EventCatalog().EventTypes {
		if !strings.Contains(out, e.Type) || !strings.Contains(out, e.Description) {
			t.Errorf("%s or its meaning is missing:\n%s", e.Type, out)
		}
	}
}

func TestAlertsApplySwitchesTheWebhookOnUnlessTheFileSaysOtherwise(t *testing.T) {
	const file = `{"id":"ops","format":"generic","url":"https://alerts.example.com/hook","events":["policy.denial"]%s}`
	for _, tc := range []struct{ field, sent, said string }{
		{``, `"enabled":true`, "Enabled: true"},
		{`,"enabled":false`, `"enabled":false`, "Enabled: false (it receives no alerts)"},
	} {
		var calls []spCall
		spServer(t, &calls, map[string]string{"PUT /api/v1/alerts/webhooks/ops": `{"id":"ops","revision":1,"spec":{"id":"ops",` + tc.sent + `}}`})
		out, err := runSP(t, strings.Replace(file, "%s", tc.field, 1), alertsCmd(), "apply", "-f", "-", "--expected-revision", "0")
		if err != nil {
			t.Fatal(err)
		}
		if sent := string(lastPut(t, calls).body); !strings.Contains(sent, tc.sent) || !strings.Contains(out, tc.said) {
			t.Errorf("file %q: sent %s, printed\n%s", tc.field, sent, out)
		}
	}
}
