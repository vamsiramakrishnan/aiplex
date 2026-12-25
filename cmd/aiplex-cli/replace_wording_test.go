package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

// cliErrorText is an error's message and hints as a person sees them.
func cliErrorText(err error) string {
	if err == nil {
		return ""
	}
	var ce *cliError
	if errors.As(err, &ce) {
		return ce.msg + "\n" + strings.Join(ce.hints, "\n")
	}
	return err.Error()
}

// lastPut returns the last PUT the stub API received.
func lastPut(t *testing.T, calls []spCall) spCall {
	t.Helper()
	for i := len(calls) - 1; i >= 0; i-- {
		if calls[i].method == http.MethodPut {
			return calls[i]
		}
	}
	t.Fatalf("no PUT was sent: %+v", calls)
	return spCall{}
}

// create --update reads the revision and replaces the whole specification: the
// output says so, the PUT carries the revision it read, and members the
// command did not repeat are gone from the body.
func TestBudgetsCreateUpdateSaysReplacedAndSendsTheReadRevision(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/budgets/platform": budgetRecord,
		"PUT /api/v1/budgets/platform": strings.Replace(budgetRecord, `"revision":2`, `"revision":3`, 1),
		"PUT /api/v1/budgets/fresh":    `{"tenant_id":"t","kind":"budget","id":"fresh","revision":1,"spec":{"id":"fresh"}}`,
	})
	out, err := runSP(t, "", budgetsCmd(), "create", "platform", "--update", "--unit", "tokens", "--amount", "1", "--window", "day")
	if err != nil || !strings.Contains(out, "Replaced budget platform (revision 3)") || strings.Contains(out, "Updated") {
		t.Fatalf("create --update: %v\n%s", err, out)
	}
	put := lastPut(t, calls)
	if put.ifMatch != "2" {
		t.Fatalf("the replace must carry the revision it read (2): %+v", put)
	}
	if strings.Contains(put.body, "platform-eng") {
		t.Fatalf("a replace keeps no member the command did not give: %s", put.body)
	}

	calls = nil
	out, err = runSP(t, "", budgetsCmd(), "create", "fresh", "--unit", "tokens", "--amount", "1", "--window", "day")
	if err != nil || !strings.Contains(out, "Created budget fresh (revision 1)") {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if put = lastPut(t, calls); put.ifMatch != "0" {
		t.Fatalf("a new budget is created at revision 0: %+v", put)
	}

	// -o json is the saved record, unchanged.
	output = "json"
	out, err = runSP(t, "", budgetsCmd(), "create", "platform", "--update", "--unit", "tokens", "--amount", "1", "--window", "day")
	output = "table"
	var rec map[string]any
	if err != nil || json.Unmarshal([]byte(out), &rec) != nil || rec["revision"] != float64(3) || rec["id"] != "platform" {
		t.Fatalf("create --update -o json: %v\n%s", err, out)
	}

	// The conflict without --update says what --update does.
	_, err = runSP(t, "", budgetsCmd(), "create", "platform", "--unit", "tokens", "--amount", "1", "--window", "day")
	if err == nil || !strings.Contains(cliErrorText(err), "fields you omit are removed") || !strings.Contains(cliErrorText(err), "aiplex budgets update platform") {
		t.Fatalf("conflict hint: %v", cliErrorText(err))
	}
}

// update changes named fields of the budget it read and says Updated; update -f
// sends the file's whole specification and says Replaced.
func TestBudgetsUpdateSaysUpdatedForFieldsAndReplacedForAFile(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/budgets/platform": budgetRecord,
		"PUT /api/v1/budgets/platform": strings.Replace(budgetRecord, `"revision":2`, `"revision":3`, 1),
	})
	out, err := runSP(t, "", budgetsCmd(), "update", "platform", "--amount", "400.00")
	if err != nil || !strings.Contains(out, "Updated budget platform (revision 3)") {
		t.Fatalf("update --amount: %v\n%s", err, out)
	}
	put := lastPut(t, calls)
	if put.ifMatch != "2" || !strings.Contains(put.body, "platform-eng") || !strings.Contains(put.body, `"amount":"400.00"`) {
		t.Fatalf("a field update keeps the other fields at the read revision: %+v", put)
	}

	calls = nil
	file := `{"id":"platform","limit":{"unit":"tokens","amount":"5"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"}}`
	out, err = runSP(t, file, budgetsCmd(), "update", "platform", "-f", "-")
	if err != nil || !strings.Contains(out, "Replaced budget platform (revision 3)") {
		t.Fatalf("update -f: %v\n%s", err, out)
	}
	put = lastPut(t, calls)
	if put.ifMatch != "2" || strings.Contains(put.body, "platform-eng") {
		t.Fatalf("update -f replaces the whole specification at the read revision: %+v", put)
	}
}

func TestAccessPointsCreateUpdateAndApplySayReplaced(t *testing.T) {
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/access-points/ide": spAPRecord,
		"PUT /api/v1/access-points/ide": spAPRecord,
	})
	out, err := runSP(t, "", accessPointsCmd(), "create", "ide", "--model", "m=s", "--update")
	if err != nil || !strings.Contains(out, "Replaced access point ide (revision 3)") || strings.Contains(out, "Updated") {
		t.Fatalf("create --update: %v\n%s", err, out)
	}
	put := lastPut(t, calls)
	if put.ifMatch != "3" || strings.Contains(put.body, "gold") || strings.Contains(put.body, "github") {
		t.Fatalf("create --update replaces the whole specification at the read revision: %+v", put)
	}

	_, err = runSP(t, "", accessPointsCmd(), "create", "ide", "--model", "m=s")
	if err == nil || !strings.Contains(cliErrorText(err), "fields you omit are removed") {
		t.Fatalf("conflict hint: %v", cliErrorText(err))
	}

	output = "json"
	out, err = runSP(t, "", accessPointsCmd(), "create", "ide", "--model", "m=s", "--update")
	output = "table"
	var rec map[string]any
	if err != nil || json.Unmarshal([]byte(out), &rec) != nil || rec["revision"] != float64(3) {
		t.Fatalf("create --update -o json: %v\n%s", err, out)
	}
}

func TestLLMSurfacesAddUpdateSaysReplaced(t *testing.T) {
	desc, ok := modelapi.ProviderByID("openai-compatible")
	if !ok {
		t.Fatal("openai-compatible descriptor missing")
	}
	descJSON, err := json.Marshal(desc)
	if err != nil {
		t.Fatal(err)
	}
	const record = `{"tenant_id":"t","kind":"model-surface","id":"local","revision":%d,"spec":{"surface":{"id":"local","protocol":"openai-chat","origin":"http://127.0.0.1:11434","models":["llama3.2"],"operations":[]},"auth":{"type":"none"}}}`
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/llm/operations":       string(descJSON),
		"GET /api/v1/llm/surfaces/local":   strings.Replace(record, "%d", "4", 1),
		"PUT /api/v1/llm/surfaces/local":   strings.Replace(record, "%d", "5", 1),
		"PUT /api/v1/llm/surfaces/new-one": strings.NewReplacer("%d", "1", `"id":"local"`, `"id":"new-one"`).Replace(record),
	})
	args := []string{"--provider", "openai-compatible", "--origin", "http://127.0.0.1:11434", "--models", "llama3.2"}
	out, err := runSP(t, "", llmxSurfacesCreateCmd(), append([]string{"local", "--update"}, args...)...)
	if err != nil || !strings.Contains(out, "Replaced model surface local (revision 5)") || strings.Contains(out, "Updated") {
		t.Fatalf("add --update: %v\n%s", err, out)
	}
	if put := lastPut(t, calls); strings.Trim(put.ifMatch, `"`) != "4" {
		t.Fatalf("add --update must carry the revision it read (4): %+v", put)
	}

	calls = nil
	out, err = runSP(t, "", llmxSurfacesCreateCmd(), append([]string{"new-one"}, args...)...)
	if err != nil || !strings.Contains(out, "Created model surface new-one (revision 1)") {
		t.Fatalf("add: %v\n%s", err, out)
	}
}

// The --update and --replace help says the whole specification is replaced and
// omitted fields are removed.
func TestReplaceFlagsSayTheWholeSpecificationIsReplaced(t *testing.T) {
	for _, tc := range []struct {
		path []string
		flag string
	}{
		{[]string{"budgets", "create"}, "update"},
		{[]string{"access-points", "create"}, "update"},
		{[]string{"llm", "surfaces", "create"}, "update"},
		{[]string{"mcp", "connections", "create"}, "update"},
		{[]string{"agents", "identity", "bind"}, "replace"},
	} {
		cmd, _, err := newTestRootCmd(t).Find(tc.path)
		if err != nil {
			t.Fatal(err)
		}
		f := cmd.Flags().Lookup(tc.flag)
		if f == nil {
			t.Fatalf("%v has no --%s", tc.path, tc.flag)
		}
		if !strings.Contains(f.Usage, "whole") || !strings.Contains(f.Usage, "current revision") || !strings.Contains(f.Usage, "removed") {
			t.Errorf("%v --%s: %q", tc.path, tc.flag, f.Usage)
		}
	}
}

func TestMCPConnectionsAddUpdateSaysReplaced(t *testing.T) {
	const rec = `{"tenant_id":"t","kind":"tool-connection","id":"docs","revision":%d,"spec":{"id":"docs","resource_url":"https://mcp.example.com/mcp"}}`
	var calls []spCall
	spServer(t, &calls, map[string]string{
		"GET /api/v1/mcp/connections/docs": strings.Replace(rec, "%d", "2", 1),
		"PUT /api/v1/mcp/connections/docs": strings.Replace(rec, "%d", "3", 1),
	})
	out, err := runSP(t, "", mcpCmd(), "connections", "add", "docs", "--url", "https://mcp.example.com/mcp", "--tools", "search", "--no-test", "--update")
	if err != nil || !strings.Contains(out, "Replaced tool connection docs (revision 3)") || strings.Contains(out, "Updated") {
		t.Fatalf("mcp connections add --update: %v\n%s", err, out)
	}
	if put := lastPut(t, calls); put.ifMatch != "2" {
		t.Fatalf("replace must carry read revision 2: %+v", put)
	}
	_, err = runSP(t, "", mcpCmd(), "connections", "add", "docs", "--url", "https://mcp.example.com/mcp", "--tools", "search", "--no-test")
	if err == nil || !strings.Contains(cliErrorText(err), "fields you omit are removed") {
		t.Fatalf("conflict hint: %v", cliErrorText(err))
	}
}
