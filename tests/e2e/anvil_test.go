//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// A single Anvil bundle exports unprefixed names. Its Python and TypeScript
// gateway clients send <connector>__<tool> to the aggregate access point.
// Mirror the wire contracts in Anvil 91770d95 (sdk/gateway.ts and
// mcp-runtime/src/serve.ts) with a loopback upstream and the real API and CLI.
func TestAnvilThroughAccessPoint(t *testing.T) {
	bundle := &anvilBundle{t: t}
	upstream := httptest.NewServer(bundle)
	defer upstream.Close()
	e := start(t, func(o *devstack.Options) {
		o.Quota = true
		o.Env = append(o.Env, "AIPLEX_QUOTA_FILE="+writeFile(t, "payments.json", anvilQuota))
		o.ExtraOrigins = append(o.ExtraOrigins, upstream.URL)
		o.Env = append(o.Env, "AIPLEX_TOOL_SECRET_ANVIL=fixture-upstream")
	})
	manifest := writeFile(t, "manifest.json", `{"schemaVersion":1,"methods":[
		{"operationId":"payments.payments.get","mcpTool":"payments_get_payment","effect":"read","confirmationRequired":false,"humanApproval":false,"idempotencyKeyRequired":false},
		{"operationId":"payments.refunds.create","mcpTool":"payments_create_refund","effect":"mutation","confirmationRequired":true,"humanApproval":false,"idempotencyKeyRequired":true}]}`)
	e.mustCLI("mcp", "anvil", "payments", "--manifest", manifest, "--endpoint", upstream.URL+"/mcp",
		"--tools", "payments_get_payment", "--secret-ref", "anvil", "--apply")
	e.mustCLI("access-points", "create", "finance", "--tool", "payments", "--allow-users", "developer")
	e.mustCLI("budgets", "create", "one", "--unit", "requests", "--amount", "1", "--window", "day", "--group", devstack.DevGroup)

	const path = "/ap/finance/mcp"
	discovery := &mcpClient{e: e, path: path}
	discovery.initialize("2025-06-18")
	discoverySession := discovery.session
	args := map[string]any{"payment_id": "pay_123", "anvil_dry_run": true}
	if denied := discovery.call("payments__payments_get_payment", args); denied.Error == nil || !strings.Contains(denied.Raw, "read_only_unknown") || bundle.requests.Load() != 0 {
		t.Fatalf("read-only tools need a gateway-observed hint: %s", denied.Raw)
	}
	check := e.mustCLI("mcp", "anvil", "payments", "--check", "finance", "--tools", "payments_get_payment").Out
	if !strings.Contains(check, "ANVIL_GATEWAY_CONNECTOR=payments") || !strings.Contains(check, path) {
		t.Fatalf("missing SDK settings: %s", check)
	}
	if names := discovery.tools(); !has(names, "payments__payments_get_payment") || has(names, "payments__payments_create_refund") {
		t.Fatalf("unexpected tool catalog: %v", names)
	}
	if denied := discovery.call("payments__payments_create_refund", map[string]any{}); denied.Error == nil || bundle.requests.Load() != 8 {
		t.Fatalf("unlisted tool must be refused before opening a session: %s", denied.Raw)
	}

	// The SDK starts a new client for each call and does no discovery.
	client := &mcpClient{e: e, path: path}
	client.initialize("2025-06-18")
	clientSession := client.session
	result := client.call("payments__payments_get_payment", args)
	if text := callText(t, result); text != "GET /payments/pay_123" || string(result.ID) != "2" {
		t.Fatalf("unexpected result: %s", result.Raw)
	}
	var decoded struct {
		Structured struct {
			Plan struct{ Method string } `json:"anvil_dry_run"`
		} `json:"structuredContent"`
	}
	if err := json.Unmarshal(result.Result, &decoded); err != nil || decoded.Structured.Plan.Method != "GET" {
		t.Fatalf("missing Anvil dry-run plan: %s", result.Raw)
	}
	if client.session != clientSession || discovery.session != discoverySession {
		t.Fatal("an upstream session escaped to the client")
	}
	records := e.mustCLI("usage", "records", "--budget", "one", "-o", "json").Out
	var page struct{ Records []usageledger.Record }
	if err := json.Unmarshal([]byte(records), &page); err != nil || len(page.Records) != 1 {
		t.Fatalf("expected exactly one metered exchange: %s", records)
	}
	rec := page.Records[0]
	if rec.Source != "managed" || rec.Status != "ok" || rec.Operation != "tools/call" || rec.ToolName != "payments_get_payment" ||
		rec.AccessPointID != "finance" || rec.PrincipalDisplay != "developer@localhost" {
		t.Fatalf("wrong attribution: %s", records)
	}
	for _, private := range []string{"pay_123", "fixture-upstream", "anvil-session-"} {
		notContains(t, records, private, "usage ledger")
	}
	if denied := client.call("payments__payments_get_payment", args); denied.Error == nil || denied.Error.Code != -32003 {
		t.Fatalf("expected quota refusal: %s", denied.Raw)
	}
	if n := bundle.requests.Load(); n != 12 {
		t.Fatalf("expected exactly three sessions including cleanup, got %d HTTP requests", n)
	}
}

type anvilBundle struct {
	t        *testing.T
	requests atomic.Int32
}

func (b *anvilBundle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := b.requests.Add(1) - 1
	session := fmt.Sprintf("anvil-session-%d", n/4)
	reject := func(reason string) {
		b.t.Errorf("Anvil request %d: %s", n+1, reason)
		w.WriteHeader(http.StatusBadRequest)
	}
	if r.URL.RequestURI() != "/mcp" || r.Header.Get("Authorization") != "Bearer fixture-upstream" {
		reject("wrong target or credential")
		return
	}
	if n%4 != 0 && (r.Header.Get("Mcp-Session-Id") != session || r.Header.Get("Mcp-Protocol-Version") != "2025-06-18") {
		reject("expected this session and its negotiated version")
		return
	}
	if n%4 == 3 && r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusOK)
		return
	}
	var req struct {
		ID     json.RawMessage
		Method string
		Params struct {
			ProtocolVersion string
			Name            string
			Arguments       map[string]any
		}
	}
	if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil ||
		!strings.Contains(r.Header.Get("Accept"), "text/event-stream") || !strings.Contains(r.Header.Get("Accept"), "application/json") {
		reject("expected Streamable HTTP POST")
		return
	}
	var result string
	switch {
	case n%4 == 0 && req.Method == "initialize" && req.Params.ProtocolVersion == "2025-06-18" && r.Header.Get("Mcp-Session-Id") == "":
		w.Header().Set("Mcp-Session-Id", session)
		result = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"payments","version":"1"}}`
	case n%4 == 1 && req.Method == "notifications/initialized" && req.ID == nil:
		w.WriteHeader(http.StatusAccepted)
		return
	case n%4 == 2 && req.Method == "tools/list":
		result = `{"tools":[{"name":"payments_get_payment","annotations":{"readOnlyHint":true},"inputSchema":{"type":"object"}},{"name":"payments_create_refund","inputSchema":{"type":"object"}}]}`
	case n%4 == 2 && req.Method == "tools/call" && req.Params.Name == "payments_get_payment" &&
		req.Params.Arguments["payment_id"] == "pay_123" && req.Params.Arguments["anvil_dry_run"] == true:
		result = `{"content":[{"type":"text","text":"GET /payments/pay_123"}],"structuredContent":{"anvil_dry_run":{"method":"GET"}}}`
	default:
		reject("unexpected lifecycle, tool or arguments")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Mcp-Session-Id", session)
	fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":%s}\n\n", req.ID, result)
}

// The dev stack usually covers only seeded tools. Explicitly bind this one
// and the companion turn’s mock model to the same request budget. Protocol
// traffic must never inflate that count.
const anvilQuota = `{
  "version":"v1",
  "host":{
    "max_membership_age":86400000000000,
    "tenants":[{"activate":true,"policy":{
      "version":"v1","tenant_id":"development","id":"dev-budgets","revision":1,"effective_at":"2026-01-01T00:00:00Z",
      "meters":{"requests":{"id":"requests","unit":"requests"},"tool_calls":{"id":"tool_calls","unit":"calls"}},
      "concurrency":[{"id":"active","scope":{"kind":"tenant"},"match":{},"limit":1}],
      "accounts":[{"id":"dev","priority":1,"tenant_wide":true}]
    }}],
    "bindings":[{"id":"payment-read","tenant_id":"development","plane":"mcplex","resource_id":"payments",
      "operation_id":"tools/call:payments_get_payment","profile":"request-count","funding_account_id":"dev",
      "provider":"mcp","meters":{"requests":"requests","tool_calls":"tool_calls"}},
      {"id":"archive-read","tenant_id":"development","plane":"mcplex","resource_id":"archive",
      "operation_id":"tools/call:payments_get_payment","profile":"request-count","funding_account_id":"dev",
      "provider":"mcp","meters":{"requests":"requests","tool_calls":"tool_calls"}},
      {"id":"mock-chat","tenant_id":"development","plane":"llmplex","resource_id":"local-models",
      "operation_id":"compat.chat-completions","profile":"request-count","funding_account_id":"dev",
      "provider":"openai-compatible","model":"mock-gpt","meters":{"requests":"requests"}}]
  }
}`
