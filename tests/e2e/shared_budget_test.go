//go:build e2e

package e2e

import (
	"encoding/json"
	"strings"
	"testing"
)

// One principal's request budget is shared across independently dispatched planes.
func TestSharedRequestBudgetAcrossModelToolAndAgent(t *testing.T) {
	e, _ := budgetEnv(t)
	e.mustCLI("budgets", "create", "shared", "--unit", "requests", "--amount", "3", "--window", "day", "--group", "aiplex-local-admins")
	if r := e.chat(e.stack.Token, "mock-gpt"); r.Status != 200 {
		t.Fatalf("model: %d %s", r.Status, r.Body)
	}
	c := &mcpClient{e: e, path: "/ap/local/mcp"}
	c.initialize("2025-06-18")
	if got := callText(t, c.call("local-tools__echo", map[string]any{"text": "shared"})); got != "shared" {
		t.Fatalf("tool: %q", got)
	}
	agent := `{"operation":"query","payload":{"input":{"message":"shared"}}}`
	r := e.post("/api/v1/a2a/connections/local-agent/invoke", agent)
	if r.Status != 200 || !strings.Contains(r.Body, "mock-agent: you said shared") {
		t.Fatalf("agent: %d %s", r.Status, r.Body)
	}
	before := e.stack.Agent.Calls()
	denied := e.post("/api/v1/a2a/connections/local-agent/invoke", agent)
	if denied.Status != 429 || !strings.Contains(denied.Body, "QUOTA_BUDGET_EXHAUSTED") || e.stack.Agent.Calls() != before {
		t.Fatalf("agent denial: %d %s; calls %d -> %d", denied.Status, denied.Body, before, e.stack.Agent.Calls())
	}
	out := e.mustCLI("usage", "records", "--budget", "shared", "-o", "json")
	var doc struct {
		Records []struct {
			Plane            string `json:"plane"`
			PrincipalDisplay string `json:"principal_display"`
		} `json:"records"`
	}
	if err := json.Unmarshal([]byte(out.Out), &doc); err != nil {
		t.Fatalf("records: %v %s", err, out.Out)
	}
	planes := map[string]bool{}
	for _, rec := range doc.Records {
		if rec.PrincipalDisplay != "developer@localhost" {
			t.Fatalf("unexpected principal: %+v", rec)
		}
		planes[rec.Plane] = true
	}
	if len(doc.Records) != 3 || !planes["llmplex"] || !planes["mcplex"] || !planes["a2aplex"] {
		t.Fatalf("budget records: %s", out.Out)
	}
}

// Whatever a caller uses, the refusal holds the administrator's whole text and what
// AIPlex adds to it.
func TestRefusalMessageReachesEveryCaller(t *testing.T) {
	e, _ := budgetEnv(t)
	text := strings.Repeat("\u0915", 512) // the longest text, three bytes a character
	e.mustCLI("budgets", "create", "one-call", "--unit", "requests", "--amount", "1", "--window", "day", "--group", "aiplex-local-admins", "--refusal-message", text)
	if r := e.chat(e.stack.Token, "mock-gpt"); r.Status != 200 {
		t.Fatalf("first call: %d %s", r.Status, r.Body)
	}
	tools := &mcpClient{e: e, path: "/ap/local/mcp"}
	tools.initialize("2025-06-18")
	for call, body := range map[string]string{
		"chat":     e.chat(e.stack.Token, "mock-gpt").Body,
		"messages": e.claude(e.stack.Token).Body,
		"tool":     string(tools.call("local-tools__echo", map[string]any{"text": "hi"}).Raw),
		"agent":    e.post("/api/v1/a2a/connections/local-agent/invoke", `{"operation":"query","payload":{"input":{"message":"hi"}}}`).Body,
	} {
		if !strings.Contains(body, text) || !strings.Contains(body, "(one-call)") {
			t.Errorf("%s: the refusal does not hold both texts: %s", call, body)
		}
	}
}
