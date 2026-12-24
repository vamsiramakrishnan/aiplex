package mcpserve

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const secret = "tok-SECRET-0123456789"

func stubServer(t *testing.T) *Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/iam/whoami", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			http.Error(w, `{"code":"unauthenticated","message":"bad token `+secret+`"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"identity":{"principal_id":"principal-abc","email":"dev@localhost"},"roles":["admin"],"scopes":[]}`))
	})
	mux.HandleFunc("/api/v1/overview/access-points/local/connect", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_point_id":"local","client":"generic","base_urls":{"openai":"http://x/v1"},"models":[{"name":"mock-gpt","protocols":["openai-chat-completions"]}],"endpoints":[]}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	c := aiplex.NewClient(ts.URL)
	c.SetToken(secret)
	return &Server{Client: c, Version: "test", Secrets: []string{secret}}
}

// roundTrip keeps a real duplex session open until each response arrives.
// Pipelining a finite reader and closing it before responses finish is not a
// client session: EOF cancels outstanding work in the SDK.
func roundTrip(t *testing.T, s *Server, lines ...string) []map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	in, send := io.Pipe()
	receive, out := io.Pipe()
	defer receive.Close()
	done := make(chan error, 1)
	go func() {
		done <- s.Serve(ctx, in, out)
		out.Close()
	}()
	defer send.Close()
	decoder := json.NewDecoder(receive)
	legacy := false
	var res []map[string]any
	for _, line := range lines {
		var request map[string]any
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			t.Fatal(err)
		}
		if request["method"] == "initialize" {
			legacy = true
		}
		if !legacy && request["method"] != "ping" {
			params, ok := request["params"].(map[string]any)
			if !ok {
				params = map[string]any{}
				request["params"] = params
			}
			if _, exists := params["_meta"]; !exists {
				params["_meta"] = map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28", "io.modelcontextprotocol/clientCapabilities": map[string]any{}}
			}
		}
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := send.Write(append(raw, '\n')); err != nil {
			t.Fatal(err)
		}
		if _, hasID := request["id"]; !hasID {
			continue
		}
		var result map[string]any
		if err := decoder.Decode(&result); err != nil {
			t.Fatal(err)
		}
		res = append(res, result)
	}
	send.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return res
}

func TestLegacyHandshakeListAndCall(t *testing.T) {
	s := stubServer(t)
	res := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`,
	)
	if len(res) != 3 { // the notification gets no response
		t.Fatalf("want 3 responses, got %d: %v", len(res), res)
	}
	init := res[0]["result"].(map[string]any)
	if init["protocolVersion"] != "2025-06-18" {
		t.Errorf("version negotiation: %v", init["protocolVersion"])
	}
	if _, ok := init["capabilities"].(map[string]any)["tools"]; !ok {
		t.Error("tools capability missing")
	}
	listed := res[1]["result"].(map[string]any)["tools"].([]any)
	names := map[string]bool{}
	for _, raw := range listed {
		tl := raw.(map[string]any)
		names[tl["name"].(string)] = true
		ann := tl["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || ann["destructiveHint"] != false {
			t.Errorf("%v must be annotated read-only", tl["name"])
		}
		if tl["inputSchema"].(map[string]any)["type"] != "object" {
			t.Errorf("%v: inputSchema must be an object schema", tl["name"])
		}
	}
	for _, want := range []string{"whoami", "list_access_points", "get_connect_config", "list_models", "usage_summary", "usage_records"} {
		if !names[want] {
			t.Errorf("tool %s not listed", want)
		}
	}
	call := res[2]["result"].(map[string]any)
	if call["isError"] == true {
		t.Fatalf("whoami failed: %v", call)
	}
	text := call["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "principal-abc") || strings.Contains(text, secret) {
		t.Errorf("unexpected whoami text: %s", text)
	}
}

func TestModernStatelessRequests(t *testing.T) {
	s := stubServer(t)
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	res := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":"d","method":"server/discover","params":{`+meta+`}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_models","arguments":{"access_point":"local"},`+meta+`}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"1900-01-01"}}}`,
	)
	d := res[0]["result"].(map[string]any)
	if d["resultType"] != "complete" || d["supportedVersions"].([]any)[0] != "2026-07-28" {
		t.Errorf("discover: %v", d)
	}
	c := res[1]["result"].(map[string]any)
	if c["resultType"] != "complete" || c["isError"] == true {
		t.Errorf("list_models: %v", c)
	}
	if !strings.Contains(c["content"].([]any)[0].(map[string]any)["text"].(string), "mock-gpt") {
		t.Error("model missing from result")
	}
	e := res[2]["error"].(map[string]any)
	if e["code"].(float64) != -32022 {
		t.Errorf("unsupported version error: %v", e)
	}
}

func TestToolErrorCarriesAPIMessageWithoutToken(t *testing.T) {
	s := stubServer(t)
	s.Client.SetToken("a-different-token-value")
	res := roundTrip(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"whoami"}}`)
	r := res[0]["result"].(map[string]any)
	if r["isError"] != true {
		t.Fatalf("want a tool error: %v", r)
	}
	text := r["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "bad token") || strings.Contains(text, secret) || !strings.Contains(text, "[redacted]") {
		t.Errorf("error text should carry the API message with the secret removed: %s", text)
	}
}

func TestBadCalls(t *testing.T) {
	s := stubServer(t)
	res := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"nope"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"delete_everything"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"usage_records","arguments":{"limit":5000}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_connect_config","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"ping"}`,
	)
	if res[0]["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Error("method not found expected")
	}
	if res[1]["error"].(map[string]any)["code"].(float64) != -32602 {
		t.Error("unknown tool is a protocol error")
	}
	if res[2]["result"].(map[string]any)["isError"] != true {
		t.Error("an oversized page must be refused as a tool error")
	}
	if res[3]["result"].(map[string]any)["isError"] != true {
		t.Error("missing access_point must be a tool error")
	}
	if _, ok := res[4]["result"]; !ok {
		t.Error("ping must answer")
	}
}

func TestParseSince(t *testing.T) {
	for _, v := range []string{"", "24h", "7d", "2026-01-01T00:00:00Z"} {
		if _, err := parseSince(v, time.Now()); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	if _, err := parseSince("yesterday", time.Now()); err == nil {
		t.Error("garbage must be rejected")
	}
}

func TestUsageFilterParityAndConnectClients(t *testing.T) {
	var recordsQuery, summaryQuery, connectClient string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/iam/whoami", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"identity":{"principal_id":"principal-abc","email":"dev@localhost"},"roles":["admin"],"scopes":[]}`))
	})
	mux.HandleFunc("/api/v1/usage/records", func(w http.ResponseWriter, r *http.Request) {
		recordsQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"records":[]}`))
	})
	mux.HandleFunc("/api/v1/usage/summary", func(w http.ResponseWriter, r *http.Request) {
		summaryQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"groups":[]}`))
	})
	mux.HandleFunc("/api/v1/overview/access-points/local/connect", func(w http.ResponseWriter, r *http.Request) {
		connectClient = r.URL.Query().Get("client")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_point_id":"local","client":"` + connectClient + `","base_urls":{},"models":[],"endpoints":[],"snippets":[{"title":"Branchyard: branchyard.toml","language":"toml","content":"[secrets]\naiplex = \"AIPLEX_TOKEN\"\n"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := aiplex.NewClient(ts.URL)
	c.SetToken(secret)
	s := &Server{Client: c, Version: "test", Secrets: []string{secret}}

	res := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"usage_records","arguments":{"tags":{"by_branch":"worker-1"},"trace_id":"0123456789abcdef0123456789abcdef","request_id":"req-1","client_request_id":"creq-1","budget_id":"b-1","plane":"llmplex","tool_name":"echo"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"usage_summary","arguments":{"group_by":["tag:by_branch","budget","plane"],"tags":{"by_branch":"worker-1"},"budget_id":"b-1","plane":"llmplex"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_connect_config","arguments":{"access_point":"local","client":"branchyard"}}}`,
	)
	for i, r := range res {
		if r["result"].(map[string]any)["isError"] == true {
			t.Fatalf("call %d failed: %v", i+1, r)
		}
	}
	for _, want := range []string{"tag.by_branch=worker-1", "trace_id=0123456789abcdef0123456789abcdef", "request_id=req-1", "client_request_id=creq-1", "budget_id=b-1", "plane=llmplex", "tool_name=echo"} {
		if !strings.Contains(recordsQuery, want) {
			t.Errorf("usage_records query %q missing %q", recordsQuery, want)
		}
	}
	for _, want := range []string{"tag.by_branch=worker-1", "budget_id=b-1", "plane=llmplex", "group_by=tag%3Aby_branch%2Cbudget%2Cplane"} {
		if !strings.Contains(summaryQuery, want) {
			t.Errorf("usage_summary query %q missing %q", summaryQuery, want)
		}
	}
	if connectClient != "branchyard" {
		t.Errorf("connectClient = %q, want branchyard", connectClient)
	}
	// Exact-ID lookup with no since must NOT inject a 7d since filter.
	if strings.Contains(recordsQuery, "since=") {
		t.Errorf("exact request_id/trace_id lookup should omit default since, got %q", recordsQuery)
	}
}

func TestNewReadOnlyToolsFallbacksHintsAndSecretScrubbing(t *testing.T) {
	var recordsQuery, summaryQuery string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/iam/whoami", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"identity":{"principal_id":"principal-member","email":"member@example.com","provider":"https://idp.test/` + secret + `"},"roles":[],"scopes":[]}`))
	})
	mux.HandleFunc("/api/v1/overview/access-points", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"FORBIDDEN","message":"operator role required"}`))
	})
	mux.HandleFunc("/api/v1/access-points/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"records":[{"id":"local","display_name":"Local","endpoints":[{"kind":"models","url":"http://127.0.0.1:8080/ap/local/v1/models"}]}],"scanned":1}`))
	})
	mux.HandleFunc("/api/v1/budgets/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"FORBIDDEN","message":"operator role required"}`))
	})
	mux.HandleFunc("/api/v1/budgets/team-usd/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"team-usd","unit":"cost","currency":"USD","limit":"10.000000","spent":"2.500000","reserved":"0.000000","remaining":"7.500000"}`))
	})
	mux.HandleFunc("/api/v1/budgets/exhausted/status", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"code":"QUOTA_BUDGET_EXHAUSTED","message":"budget exhausted"}`))
	})
	mux.HandleFunc("/api/v1/usage/records/ul_123", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ul_123","tenant_id":"t","plane":"llmplex","status":"denied","error_class":"quota_budget_exhausted","budget_ids":["team-usd"]}`))
	})
	mux.HandleFunc("/api/v1/usage/config", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_keys_allowed":["by_branch","by_dag","by_turn"],"feedback":true,"feedback_comments":false}`))
	})
	mux.HandleFunc("/api/v1/usage/records", func(w http.ResponseWriter, r *http.Request) {
		recordsQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"records":[]}`))
	})
	mux.HandleFunc("/api/v1/usage/summary", func(w http.ResponseWriter, r *http.Request) {
		summaryQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"groups":[]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()
	c := aiplex.NewClient(ts.URL, aiplex.WithToken(secret))
	s := &Server{Client: c, Version: "test", Secrets: []string{secret}}

	res := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_access_points","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"budget_status","arguments":{"budget_id":"team-usd"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_budgets","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"get_usage_record","arguments":{"record_id":"ul_123"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"get_usage_config","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"budget_status","arguments":{"budget_id":"exhausted"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"usage_summary","arguments":{"model_id":"mock-claude","access_point_id":"local","status":"ok","source":"managed","error_class":"none","harness":"claude-code","merge_sources":true,"feedback":true,"until":"2099-01-01T00:00:00Z"}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"usage_records","arguments":{"source":"managed","harness":"codex","cost_basis":"settled","usage_bound":"none","batch":false,"hook_decision":"allow","until":"2099-01-01T00:00:00Z"}}}`,
	)

	// 1. Verify all 10 read-only tools are listed with required annotations and schema enums.
	listed := res[0]["result"].(map[string]any)["tools"].([]any)
	byName := map[string]map[string]any{}
	for _, raw := range listed {
		tl := raw.(map[string]any)
		byName[tl["name"].(string)] = tl
		ann := tl["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || ann["destructiveHint"] != false || ann["idempotentHint"] != true || ann["openWorldHint"] != false {
			t.Fatalf("tool %v has unexpected annotations: %+v", tl["name"], ann)
		}
	}
	for _, want := range []string{"budget_status", "list_budgets", "get_usage_record", "get_usage_config"} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("missing new tool %q in tools/list", want)
		}
	}
	recProps := byName["usage_records"]["inputSchema"].(map[string]any)["properties"].(map[string]any)
	for _, enumProp := range []string{"plane", "status", "source", "cost_basis", "usage_bound"} {
		if _, ok := recProps[enumProp].(map[string]any)["enum"]; !ok {
			t.Errorf("usage_records.%s missing enum in JSON Schema", enumProp)
		}
	}
	connProps := byName["get_connect_config"]["inputSchema"].(map[string]any)["properties"].(map[string]any)
	if _, ok := connProps["client"].(map[string]any)["enum"]; !ok {
		t.Error("get_connect_config.client missing enum in JSON Schema")
	}

	// 2. list_access_points fell back cleanly on 403 to caller-scoped view.
	apRes := res[1]["result"].(map[string]any)
	if apRes["isError"] == true || !strings.Contains(apRes["content"].([]any)[0].(map[string]any)["text"].(string), `"caller_scoped": true`) {
		t.Fatalf("list_access_points fallback failed: %+v", apRes)
	}

	// 3. budget_status succeeded for member.
	bRes := res[2]["result"].(map[string]any)
	if bRes["isError"] == true || !strings.Contains(bRes["content"].([]any)[0].(map[string]any)["text"].(string), "7.500000") {
		t.Fatalf("budget_status failed: %+v", bRes)
	}

	// 4. list_budgets on 403 returns actionable hint pointing to budget_status.
	lbRes := res[3]["result"].(map[string]any)
	if lbRes["isError"] != true || !strings.Contains(lbRes["content"].([]any)[0].(map[string]any)["text"].(string), "budget_status") {
		t.Fatalf("list_budgets 403 should guide member to budget_status: %+v", lbRes)
	}

	// 5. get_usage_record and 6. get_usage_config succeeded.
	if res[4]["result"].(map[string]any)["isError"] == true || !strings.Contains(res[4]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string), "quota_budget_exhausted") {
		t.Fatalf("get_usage_record failed: %+v", res[4])
	}
	if res[5]["result"].(map[string]any)["isError"] == true || !strings.Contains(res[5]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string), "by_dag") {
		t.Fatalf("get_usage_config failed: %+v", res[5])
	}

	// 7. Secrets scrubbed from BOTH content[].text AND structuredContent.
	whoRes := res[6]["result"].(map[string]any)
	whoBytes, _ := json.Marshal(whoRes)
	if strings.Contains(string(whoBytes), secret) || !strings.Contains(string(whoBytes), "[redacted]") {
		t.Fatalf("secret leaked in whoami response (check structuredContent scrubbing): %s", whoBytes)
	}

	// 8. 429 QUOTA_BUDGET_EXHAUSTED carries actionable hint.
	exText := res[7]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(exText, "Hint:") || !strings.Contains(exText, "budget_status") {
		t.Fatalf("429 QUOTA_BUDGET_EXHAUSTED missing hint: %s", exText)
	}

	// 9-10. Expanded filters forwarded cleanly on usage_summary & usage_records.
	for _, want := range []string{"model_id=mock-claude", "access_point_id=local", "status=ok", "source=managed", "error_class=none", "harness=claude-code", "merge_sources=true", "feedback=true", "until=2099-01-01"} {
		if !strings.Contains(summaryQuery, want) {
			t.Errorf("usage_summary query %q missing %q", summaryQuery, want)
		}
	}
	for _, want := range []string{"source=managed", "harness=codex", "cost_basis=settled", "usage_bound=none", "batch=false", "hook_decision=allow", "until=2099-01-01"} {
		if !strings.Contains(recordsQuery, want) {
			t.Errorf("usage_records query %q missing %q", recordsQuery, want)
		}
	}
}

func TestBudgetStatusScopeKeyAndEnterpriseFields(t *testing.T) {
	var seenQuery string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/budgets/seat-default/status", func(w http.ResponseWriter, r *http.Request) {
		seenQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"seat-default","unit":"cost","currency":"USD","limit":"0.050000","spent":"0.038000","reserved":"0.000000","remaining":"0.012000","window":{"start":"2026-12-01T21:10:00Z","end":"2026-12-02T02:10:00Z"},"windows":[{"id":"5h","limit":"0.050000","spent":"0.038000","reserved":"0.000000","remaining":"0.012000","window":{"start":"2026-12-01T21:10:00Z","end":"2026-12-02T02:10:00Z"}},{"id":"daily","limit":"1.000000","spent":"0.038000","reserved":"0.000000","remaining":"0.962000","window":{"start":"2026-12-02T00:00:00Z","end":"2026-12-03T00:00:00Z"}}],"partition":"per_principal","scope_key":"principal:alice","include_agent_calls":true,"override_group":"seat-tier","precedence":10}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	s := &Server{Client: aiplex.NewClient(ts.URL), Version: "test"}
	res := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"budget_status","arguments":{"budget_id":"seat-default","scope_key":"principal:alice"}}}`,
	)

	listed := res[1]["result"].(map[string]any)["tools"].([]any)
	var hasScopeKey bool
	for _, raw := range listed {
		tl := raw.(map[string]any)
		if tl["name"] == "budget_status" {
			props := tl["inputSchema"].(map[string]any)["properties"].(map[string]any)
			_, hasScopeKey = props["scope_key"]
		}
	}
	if !hasScopeKey {
		t.Fatal("budget_status inputSchema missing scope_key")
	}
	if seenQuery != "scope_key=principal%3Aalice" {
		t.Fatalf("expected scope_key query forwarded, got %q", seenQuery)
	}
	roundTrip(t, s, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"budget_status","arguments":{"budget_id":"seat-default","include_top_spenders":true}}}`)
	if seenQuery != "include_top_spenders=true" {
		t.Fatalf("expected include_top_spenders forwarded, got %q", seenQuery)
	}
	text := res[2]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	for _, want := range []string{`"windows"`, `"daily"`, `"partition": "per_principal"`, `"scope_key": "principal:alice"`, `"override_group": "seat-tier"`, `"precedence": 10`, `"include_agent_calls": true`} {
		if !strings.Contains(text, want) {
			t.Fatalf("budget_status response missing %s:\n%s", want, text)
		}
	}
}

// A budget with a field that this release does not know can stop every call of
// the tenant, so an operator has to see it.
func TestListBudgetsReturnsThemAsStored(t *testing.T) {
	const stored = `{"tenant_id":"t","kind":"budget","id":"seat","revision":7,"spec":{"id":"seat","later_field":["eu"]}}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[" + stored + "]"))
	}))
	defer ts.Close()

	s := &Server{Client: aiplex.NewClient(ts.URL), Version: "test"}
	res := roundTrip(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_budgets","arguments":{}}}`)
	var want any
	if err := json.Unmarshal([]byte(`{"budgets":[`+stored+`]}`), &want); err != nil {
		t.Fatal(err)
	}
	if result := res[0]["result"].(map[string]any); result["isError"] == true || !reflect.DeepEqual(result["structuredContent"], want) {
		t.Errorf("list_budgets: %+v", result)
	}
}

func TestSharedSkillsAndAgentsTrustTools(t *testing.T) {
	var seenSkillListQuery, seenSkillTrustQuery, seenAgentListQuery, seenAgentTrustQuery, seenRecordsQuery, seenSummaryQuery string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/iam/whoami", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"identity":{"principal_id":"principal-abc","email":"dev@localhost"},"roles":["admin"],"scopes":[]}`))
	})
	mux.HandleFunc("/ap/local/skills", func(w http.ResponseWriter, r *http.Request) {
		seenSkillListQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_point_id":"local","servers":[],"shared_skills":[{"id":"go-review","name":"go-review","latest_version":"1.0.0","trust":{"tier":"trusted","total_managed_uses":25}}]}`))
	})
	mux.HandleFunc("/ap/local/skills/go-review/trust", func(w http.ResponseWriter, r *http.Request) {
		seenSkillTrustQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tier":"trusted","digest":"sha256:abc","total_managed_uses":25}`))
	})
	mux.HandleFunc("/ap/local/agents", func(w http.ResponseWriter, r *http.Request) {
		seenAgentListQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_point_id":"local","agents":[],"shared_agents":[{"id":"pr-reviewer","name":"pr-reviewer","latest_version":"1.0.0","trust":{"tier":"verified","attested":true}}]}`))
	})
	mux.HandleFunc("/ap/local/agents/pr-reviewer/trust", func(w http.ResponseWriter, r *http.Request) {
		seenAgentTrustQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tier":"verified","attested":true,"digest":"sha256:def","total_managed_uses":12}`))
	})
	mux.HandleFunc("/api/v1/usage/records", func(w http.ResponseWriter, r *http.Request) {
		seenRecordsQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"records":[]}`))
	})
	mux.HandleFunc("/api/v1/usage/summary", func(w http.ResponseWriter, r *http.Request) {
		seenSummaryQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"groups":[]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	s := &Server{Client: aiplex.NewClient(ts.URL, aiplex.WithToken(secret)), Version: "test", Secrets: []string{secret}}
	res := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_shared_skills","arguments":{"access_point":"local","min_trust_tier":"emerging","tags":{"lang":"go"}}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"get_skill_trust","arguments":{"skill_id":"go-review","access_point":"local","version":"1.0.0"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_shared_agents","arguments":{"access_point":"local","min_trust_tier":"trusted"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"get_agent_trust","arguments":{"agent_id":"pr-reviewer","access_point":"local","version":"1.0.0"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"usage_records","arguments":{"plane":"skillsplex","skill":"go-review","resource_digest":"sha256:abc","parent_request_id":"req-parent-1"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"usage_summary","arguments":{"plane":"skillsplex","skill":"go-review","resource_digest":"sha256:abc","group_by":["skill","resource_digest"]}}}`,
	)

	listed := res[0]["result"].(map[string]any)["tools"].([]any)
	byName := map[string]map[string]any{}
	for _, raw := range listed {
		tl := raw.(map[string]any)
		byName[tl["name"].(string)] = tl
		ann := tl["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || ann["destructiveHint"] != false {
			t.Fatalf("tool %v must be read-only: %+v", tl["name"], ann)
		}
		if tl["inputSchema"].(map[string]any)["additionalProperties"] != false {
			t.Fatalf("tool %v must set additionalProperties=false", tl["name"])
		}
	}
	for _, want := range []string{"list_shared_skills", "get_skill_trust", "list_shared_agents", "get_agent_trust"} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("missing tool %q in tools/list", want)
		}
	}
	for i := 1; i < len(res); i++ {
		if res[i]["result"].(map[string]any)["isError"] == true {
			t.Fatalf("call %d failed: %v", i, res[i])
		}
	}
	if !strings.Contains(seenSkillListQuery, "min_trust_tier=emerging") || !strings.Contains(seenSkillListQuery, "tag.lang=go") {
		t.Errorf("unexpected list_shared_skills query: %q", seenSkillListQuery)
	}
	if seenSkillTrustQuery != "version=1.0.0" {
		t.Errorf("unexpected get_skill_trust query: %q", seenSkillTrustQuery)
	}
	if !strings.Contains(seenAgentListQuery, "min_trust_tier=trusted") {
		t.Errorf("unexpected list_shared_agents query: %q", seenAgentListQuery)
	}
	if seenAgentTrustQuery != "version=1.0.0" {
		t.Errorf("unexpected get_agent_trust query: %q", seenAgentTrustQuery)
	}
	for _, want := range []string{"plane=skillsplex", "skill=go-review", "resource_digest=sha256%3Aabc", "parent_request_id=req-parent-1"} {
		if !strings.Contains(seenRecordsQuery, want) {
			t.Errorf("usage_records query %q missing %q", seenRecordsQuery, want)
		}
	}
	if strings.Contains(seenRecordsQuery, "since=") {
		t.Errorf("parent_request_id exact lookup should omit default since, got %q", seenRecordsQuery)
	}
	for _, want := range []string{"plane=skillsplex", "skill=go-review", "resource_digest=sha256%3Aabc", "group_by=skill%2Cresource_digest"} {
		if !strings.Contains(seenSummaryQuery, want) {
			t.Errorf("usage_summary query %q missing %q", seenSummaryQuery, want)
		}
	}
}

func TestAccessPoliciesMCPTools(t *testing.T) {
	var seenRecordsQuery, seenSummaryQuery, seenExplainBody string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/iam/whoami", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"identity":{"principal_id":"principal-abc","email":"dev@localhost"},"roles":["admin"],"scopes":[]}`))
	})
	mux.HandleFunc("/api/v1/policies/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"interns-no-opus","revision":2,"spec":{"id":"interns-no-opus","scope":{"kind":"tenant"},"planes":["model"],"mode":"enforce","default_effect":"allow","rules":[{"id":"deny-opus","planes":["model"],"effect":"deny","subjects":{"groups":[{"source":"idp:pool","id":"interns"}]},"targets":{"models":["claude-opus-*"]}}]}}]`))
	})
	mux.HandleFunc("/api/v1/policies/explain", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		seenExplainBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"allowed":false,"decision":"deny","class":"explicit_deny","reason":"deny_rule_matched","policy_id":"interns-no-opus","rule_id":"deny-opus","message":"opus disabled","evaluated":1}`))
	})
	mux.HandleFunc("/api/v1/usage/records", func(w http.ResponseWriter, r *http.Request) {
		seenRecordsQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"records":[]}`))
	})
	mux.HandleFunc("/api/v1/usage/summary", func(w http.ResponseWriter, r *http.Request) {
		seenSummaryQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"groups":[]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	s := &Server{Client: aiplex.NewClient(ts.URL, aiplex.WithToken("secret-tok")), Version: "test", Secrets: []string{"secret-tok"}}
	res := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_access_policies","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"explain_access_policy","arguments":{"plane":"model","access_point":"ide","model":"claude-opus-4-6","provider":"anthropic","groups":["interns"],"group_source":"idp:pool"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"usage_records","arguments":{"policy_id":"interns-no-opus","policy_rule":"deny-opus"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"usage_summary","arguments":{"policy_id":"interns-no-opus","policy_rule":"deny-opus","group_by":["policy_id","policy_rule"]}}}`,
	)

	listed := res[0]["result"].(map[string]any)["tools"].([]any)
	byName := map[string]map[string]any{}
	for _, raw := range listed {
		tl := raw.(map[string]any)
		byName[tl["name"].(string)] = tl
		ann := tl["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || ann["destructiveHint"] != false {
			t.Fatalf("tool %v must be read-only: %+v", tl["name"], ann)
		}
		if tl["inputSchema"].(map[string]any)["additionalProperties"] != false {
			t.Fatalf("tool %v must set additionalProperties=false", tl["name"])
		}
	}
	for _, want := range []string{"list_access_policies", "explain_access_policy"} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("missing tool %q in tools/list", want)
		}
	}
	for i := 1; i < len(res); i++ {
		if res[i]["result"].(map[string]any)["isError"] == true {
			t.Fatalf("call %d failed: %v", i, res[i])
		}
	}
	listText := res[1]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(listText, `"interns-no-opus"`) {
		t.Errorf("list_access_policies text missing policy ID:\n%s", listText)
	}
	explainText := res[2]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(explainText, `"deny-opus"`) || !strings.Contains(seenExplainBody, `"claude-opus-4-6"`) || !strings.Contains(seenExplainBody, `"idp:pool"`) {
		t.Errorf("explain_access_policy mismatch: explainText=%s seenBody=%s", explainText, seenExplainBody)
	}
	for _, want := range []string{"policy_id=interns-no-opus", "policy_rule=deny-opus"} {
		if !strings.Contains(seenRecordsQuery, want) {
			t.Errorf("usage_records query %q missing %q", seenRecordsQuery, want)
		}
		if !strings.Contains(seenSummaryQuery, want) {
			t.Errorf("usage_summary query %q missing %q", seenSummaryQuery, want)
		}
	}
	if !strings.Contains(seenSummaryQuery, "group_by=policy_id%2Cpolicy_rule") {
		t.Errorf("usage_summary query %q missing group_by=policy_id,policy_rule", seenSummaryQuery)
	}
}

func TestMarketplaceAndEgressCalloutMCPTools(t *testing.T) {
	var seenRecordsQuery, seenSummaryQuery, seenSearchQuery, seenAnalyticsQuery, seenAnalyticsBareQuery string
	analyticsCalls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/iam/whoami", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"identity":{"principal_id":"principal-abc","email":"dev@localhost"},"roles":["admin"],"scopes":[]}`))
	})
	mux.HandleFunc("/api/v1/usage/records", func(w http.ResponseWriter, r *http.Request) {
		seenRecordsQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"records":[]}`))
	})
	mux.HandleFunc("/api/v1/usage/summary", func(w http.ResponseWriter, r *http.Request) {
		seenSummaryQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"groups":[]}`))
	})
	mux.HandleFunc("/api/v1/marketplace", func(w http.ResponseWriter, r *http.Request) {
		seenSearchQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"entries":[{"id":"go-review","plane":"skill","resource_kind":"skill","name":"Go Review","owner":{"principal_id":"alice"},"visibility":"tenant","trust_tier":"trusted","trust_score":0.95,"sample_count":25},{"id":"new-tool","plane":"tool","resource_kind":"tool-connection","name":"New Tool","owner":{},"visibility":"shared","trust_tier":"unverified"},{"id":"zero-samples","plane":"agent","resource_kind":"shared-agent","name":"Zero Samples","owner":{"principal_id":"bob"},"visibility":"private","trust_tier":"verified","sample_count":0}],"total":3,"limit":10,"offset":0}`))
	})
	mux.HandleFunc("/api/v1/marketplace/analytics", func(w http.ResponseWriter, r *http.Request) {
		analyticsCalls++
		if analyticsCalls == 1 {
			seenAnalyticsQuery = r.URL.RawQuery
		} else {
			seenAnalyticsBareQuery = r.URL.RawQuery
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"rows":[{"plane":"skill","resource_kind":"skill","resource_id":"code-review","version":"v1","invocations":20,"ok_count":16,"error_count":2,"denied_count":2,"reported_count":5,"success_rate":0.8,"unique_principals":4,"unique_groups":2,"latency_p50_ms":0,"latency_p95_ms":120,"currency":"USD","known_cost_minor":"1900","unknown_cost_count":1},{"plane":"skill","resource_kind":"skill","resource_id":"ghost-skill","invocations":0,"ok_count":0,"error_count":0,"denied_count":0,"reported_count":1,"unique_principals":0,"unique_groups":0,"unknown_cost_count":0}],"deltas":[{"asset_id":"code-review","plane":"skill","from_version":"v1","from_digest":"sha256:a","to_version":"v2","to_digest":"sha256:b","notes":"leaked ` + secret + `"}],"truncated":false}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	s := &Server{Client: aiplex.NewClient(ts.URL, aiplex.WithToken(secret)), Version: "test", Secrets: []string{secret}}
	res := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"usage_records","arguments":{"source":"egress_callout"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"usage_summary","arguments":{"source":"egress_callout","group_by":["model"]}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search_marketplace","arguments":{"plane":"skill","query":"review","tag":"lang:go","min_trust_tier":"emerging","visibility":"tenant","limit":10}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"marketplace_analytics","arguments":{"plane":"skill","resource_id":"code-review","since":"2026-12-01T00:00:00Z","until":"2026-12-02T00:00:00Z","include_reported":true,"limit":20}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"marketplace_analytics","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search_marketplace","arguments":{"unknown_arg":true}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"search_marketplace","arguments":{"min_trust_tier":"quarantined"}}}`,
	)

	listed := res[0]["result"].(map[string]any)["tools"].([]any)
	byName := map[string]map[string]any{}
	for _, raw := range listed {
		tl := raw.(map[string]any)
		byName[tl["name"].(string)] = tl
		ann := tl["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || ann["destructiveHint"] != false || ann["idempotentHint"] != true || ann["openWorldHint"] != false {
			t.Fatalf("tool %v must be read-only: %+v", tl["name"], ann)
		}
		if tl["inputSchema"].(map[string]any)["additionalProperties"] != false {
			t.Fatalf("tool %v must set additionalProperties=false", tl["name"])
		}
	}
	for _, want := range []string{"search_marketplace", "marketplace_analytics"} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("missing tool %q in tools/list", want)
		}
	}

	// Verify egress_callout is in source enum for both usage_records and usage_summary.
	for _, toolName := range []string{"usage_records", "usage_summary"} {
		enumAny := byName[toolName]["inputSchema"].(map[string]any)["properties"].(map[string]any)["source"].(map[string]any)["enum"].([]any)
		hasEC := false
		for _, v := range enumAny {
			if v == "egress_callout" {
				hasEC = true
			}
		}
		if !hasEC {
			t.Errorf("%s source enum missing egress_callout: %v", toolName, enumAny)
		}
	}

	for i := 1; i <= 5; i++ {
		if res[i]["result"].(map[string]any)["isError"] == true {
			t.Fatalf("call %d failed unexpectedly: %v", i, res[i])
		}
	}
	if !strings.Contains(seenRecordsQuery, "source=egress_callout") {
		t.Errorf("usage_records query %q missing source=egress_callout", seenRecordsQuery)
	}
	if !strings.Contains(seenSummaryQuery, "source=egress_callout") {
		t.Errorf("usage_summary query %q missing source=egress_callout", seenSummaryQuery)
	}

	for _, want := range []string{"plane=skill", "q=review", "tag=lang%3Ago", "min_trust_tier=emerging", "visibility=tenant", "limit=10"} {
		if !strings.Contains(seenSearchQuery, want) {
			t.Errorf("search_marketplace query %q missing %q", seenSearchQuery, want)
		}
	}
	for _, want := range []string{"plane=skill", "resource_id=code-review", "since=2026-12-01T00%3A00%3A00Z", "until=2026-12-02T00%3A00%3A00Z", "include_reported=true", "limit=20"} {
		if !strings.Contains(seenAnalyticsQuery, want) {
			t.Errorf("marketplace_analytics query %q missing %q", seenAnalyticsQuery, want)
		}
	}
	if seenAnalyticsBareQuery != "" {
		t.Errorf("marketplace_analytics with empty args must omit zero fields, got %q", seenAnalyticsBareQuery)
	}

	// Unknown preservation in search_marketplace: nil trust_score/sample_count omitted; measured sample_count=0 kept.
	searchStructured := res[3]["result"].(map[string]any)["structuredContent"].(map[string]any)
	entries := searchStructured["entries"].([]any)
	newTool := entries[1].(map[string]any)
	if _, has := newTool["trust_score"]; has {
		t.Errorf("nil trust_score must be omitted, got %+v", newTool)
	}
	if _, has := newTool["sample_count"]; has {
		t.Errorf("nil sample_count must be omitted, got %+v", newTool)
	}
	zeroSamples := entries[2].(map[string]any)
	if v, has := zeroSamples["sample_count"]; !has || v != float64(0) {
		t.Errorf("measured sample_count=0 must be preserved, got %+v", zeroSamples)
	}

	// Unknown preservation and secret scrubbing in marketplace_analytics.
	anaBytes, _ := json.Marshal(res[4]["result"])
	if strings.Contains(string(anaBytes), secret) || !strings.Contains(string(anaBytes), "[redacted]") {
		t.Fatalf("marketplace_analytics response did not scrub secret: %s", anaBytes)
	}
	anaStructured := res[4]["result"].(map[string]any)["structuredContent"].(map[string]any)
	rows := anaStructured["rows"].([]any)
	crRow := rows[0].(map[string]any)
	if _, has := crRow["total_cost_minor"]; has {
		t.Errorf("partial unknown total_cost_minor must remain omitted, got %+v", crRow)
	}
	if p50, has := crRow["latency_p50_ms"]; !has || p50 != float64(0) {
		t.Errorf("measured 0ms latency_p50_ms must be preserved, got %+v", crRow)
	}
	ghostRow := rows[1].(map[string]any)
	for _, field := range []string{"success_rate", "latency_p50_ms", "latency_p95_ms", "total_cost_minor", "known_cost_minor"} {
		if _, has := ghostRow[field]; has {
			t.Errorf("ghost-skill nil %s must be omitted, got %+v", field, ghostRow)
		}
	}

	// Unknown argument & quarantined min_trust_tier rejected as tool errors.
	if res[6]["result"].(map[string]any)["isError"] != true {
		t.Errorf("search_marketplace must reject unknown field via additionalProperties=false: %v", res[6])
	}
	if res[7]["result"].(map[string]any)["isError"] != true {
		t.Errorf("search_marketplace must reject min_trust_tier=quarantined: %v", res[7])
	}
}

func TestParseSinceRejectsOverflowingDays(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	for _, raw := range []string{"106752d", "213504d", "9999999999d"} {
		if _, err := parseSince(raw, now); err == nil {
			t.Errorf("parseSince(%q) succeeded, want overflow rejection error", raw)
		}
	}
}

func TestListAccessPointsPaginationAndWhoamiDescription(t *testing.T) {
	var seenOverviewQueries, seenCallerQueries []string
	forbidOverview := false
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/overview/access-points", func(w http.ResponseWriter, r *http.Request) {
		if forbidOverview {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"FORBIDDEN","message":"operator role required"}`))
			return
		}
		seenOverviewQueries = append(seenOverviewQueries, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("cursor") == "op-page-2" {
			_, _ = w.Write([]byte(`{"access_points":[{"id":"ap-b","caller_kinds":["user"],"counts":{"models":1,"tools":0,"skills":0},"quota_coverage":{"state":"none","detail":""}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_points":[{"id":"ap-a","caller_kinds":["user"],"counts":{"models":1,"tools":0,"skills":0},"quota_coverage":{"state":"none","detail":""}}],"next_cursor":"op-page-2"}`))
	})
	mux.HandleFunc("/api/v1/access-points/", func(w http.ResponseWriter, r *http.Request) {
		seenCallerQueries = append(seenCallerQueries, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("cursor") == "caller-page-2" {
			_, _ = w.Write([]byte(`{"records":[{"id":"ap-2","endpoints":[{"kind":"mcp","url":"https://gw.example/ap/ap-2/mcp"}]}],"scanned":2}`))
			return
		}
		_, _ = w.Write([]byte(`{"records":[{"id":"ap-1","endpoints":[{"kind":"mcp","url":"https://gw.example/ap/ap-1/mcp"}]}],"next_cursor":"caller-page-2","scanned":1}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	s := &Server{Client: aiplex.NewClient(ts.URL, aiplex.WithToken(secret)), Version: "test", Secrets: []string{secret}}
	res := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_access_points","arguments":{"limit":1}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_access_points","arguments":{"limit":1,"cursor":"op-page-2"}}}`,
	)
	listed := res[0]["result"].(map[string]any)["tools"].([]any)
	byName := map[string]map[string]any{}
	for _, raw := range listed {
		tl := raw.(map[string]any)
		byName[tl["name"].(string)] = tl
	}
	whoDesc := strings.ToLower(byName["whoami"]["description"].(string))
	for _, want := range []string{"tenant", "delegated actor", "oauth client"} {
		if !strings.Contains(whoDesc, want) {
			t.Errorf("whoami description missing %q: %q", want, whoDesc)
		}
	}
	apProps := byName["list_access_points"]["inputSchema"].(map[string]any)["properties"].(map[string]any)
	if _, ok := apProps["cursor"]; !ok {
		t.Fatal("list_access_points schema missing cursor property")
	}
	page1 := res[1]["result"].(map[string]any)["structuredContent"].(map[string]any)
	if page1["next_cursor"] != "op-page-2" {
		t.Fatalf("operator page 1 missing next_cursor: %+v", page1)
	}
	page2 := res[2]["result"].(map[string]any)["structuredContent"].(map[string]any)
	if _, hasNext := page2["next_cursor"]; hasNext {
		t.Fatalf("operator page 2 should not have next_cursor: %+v", page2)
	}
	if len(seenOverviewQueries) != 2 || !strings.Contains(seenOverviewQueries[1], "cursor=op-page-2") {
		t.Fatalf("overview queries = %v", seenOverviewQueries)
	}

	// Non-operator caller-scoped pagination.
	forbidOverview = true
	resCaller := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_access_points","arguments":{"limit":1}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_access_points","arguments":{"limit":1,"cursor":"caller-page-2"}}}`,
	)
	cPage1 := resCaller[0]["result"].(map[string]any)["structuredContent"].(map[string]any)
	if cPage1["caller_scoped"] != true || cPage1["next_cursor"] != "caller-page-2" {
		t.Fatalf("caller page 1 unexpected: %+v", cPage1)
	}
	cPage2 := resCaller[1]["result"].(map[string]any)["structuredContent"].(map[string]any)
	if cPage2["caller_scoped"] != true || cPage2["access_points"].([]any)[0].(map[string]any)["id"] != "ap-2" {
		t.Fatalf("caller page 2 unexpected: %+v", cPage2)
	}
	if len(seenCallerQueries) != 2 || !strings.Contains(seenCallerQueries[1], "cursor=caller-page-2") {
		t.Fatalf("caller queries = %v", seenCallerQueries)
	}
}

func TestExpandedReadOnlyPlaneToolsAndResources(t *testing.T) {
	var auditQuery, runsQuery, delegationsQuery, denialsQuery, toolsQuery, surfacesQuery, marketQuery string
	forbidTenants := false
	failAudit := false

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/iam/whoami", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"identity":{"principal_id":"ops-1","actor_id":"agent-1","client_id":"cli-1"},"tenant_id":"acme","roles":["admin"],"scopes":[]}`))
	})
	mux.HandleFunc("/api/v1/audit", func(w http.ResponseWriter, r *http.Request) {
		auditQuery = r.URL.RawQuery
		if failAudit {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"AUDIT_UNAVAILABLE","message":"audit store offline"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"events":[{"id":"aud-1","tenant_id":"acme","action":"put","resource_kind":"access-point","resource_id":"ide","path":"/api/v1/access-points/` + secret + `","status_code":200}],"next_cursor":"aud-cur-2"}`))
	})
	mux.HandleFunc("/api/v1/alerts/webhooks", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"webhooks":[{"id":"wh-ops","revision":3,"spec":{"id":"wh-ops","url":"https://hooks.example/aiplex","events":["budget.exhausted"],"signing_secret_ref":"hook-hmac-key"}}]}`))
	})
	mux.HandleFunc("/api/v1/runs", func(w http.ResponseWriter, r *http.Request) {
		runsQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"runs":[{"run_id":"run-42","tenant_id":"acme","agent_id":"coder","status":"terminal","has_unknown_effects":true}],"scanned":10,"truncated":true,"next_cursor":"run-cur-2"}`))
	})
	mux.HandleFunc("/api/v1/runs/run-42", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"run_id":"run-42","tenant_id":"acme","agent_id":"coder","status":"terminal","has_unknown_effects":true}`))
	})
	mux.HandleFunc("/api/v1/tenants", func(w http.ResponseWriter, r *http.Request) {
		if forbidTenants {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"FORBIDDEN","message":"deployment admin required"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tenants":[{"id":"acme","revision":2,"registered":true,"is_home":true,"spec":{"id":"acme","display_name":"Acme"},"counts":{"access_points":2}}],"tenancy_mode":"multi","home_tenant":"acme"}`))
	})
	mux.HandleFunc("/api/v1/tenant", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tenant":{"id":"acme","revision":2,"registered":true,"is_home":true,"spec":{"id":"acme"},"counts":{"access_points":2}},"tenancy_mode":"multi","home_tenant":"acme"}`))
	})
	mux.HandleFunc("/api/v1/mcp/connections/", func(w http.ResponseWriter, r *http.Request) {
		toolsQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"records":[{"tenant_id":"acme","kind":"tool-connection","id":"github","revision":4,"spec":{"id":"github","resource_url":"https://mcp.github.example"}}],"next_cursor":"tc-2","scanned":1}`))
	})
	mux.HandleFunc("/api/v1/a2a/delegations", func(w http.ResponseWriter, r *http.Request) {
		delegationsQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"delegations":[{"id":"del-1","caller_agent_id":"planner","target_agent_id":"coder","status":"completed"}],"next_cursor":"del-2"}`))
	})
	mux.HandleFunc("/api/v1/llm/surfaces/", func(w http.ResponseWriter, r *http.Request) {
		surfacesQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"records":[{"tenant_id":"acme","kind":"model-surface","id":"anthropic-prod","revision":2,"spec":{"id":"anthropic-prod","provider":"anthropic"}}],"next_cursor":"ms-2","scanned":1}`))
	})
	mux.HandleFunc("/api/v1/dashboard/denials", func(w http.ResponseWriter, r *http.Request) {
		denialsQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"denials":[{"id":"den-1","agent_id":"coder","action":"tools/call","reason":"policy deny"}],"next_cursor":"den-2"}`))
	})
	mux.HandleFunc("/api/v1/marketplace", func(w http.ResponseWriter, r *http.Request) {
		marketQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"entries":[{"id":"anthropic-prod","plane":"model","resource_kind":"model-surface","name":"Anthropic Prod","owner":{},"visibility":"tenant","trust_tier":"trusted"}],"total":1,"limit":10,"offset":0}`))
	})
	mux.HandleFunc("/api/v1/overview/access-points", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_points":[{"id":"ide","caller_kinds":["user"],"counts":{"models":1,"tools":0,"skills":1},"quota_coverage":{"state":"none","detail":""}}]}`))
	})
	mux.HandleFunc("/api/v1/audit/checkpoint", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tenant_id":"acme","key_id":"aud-k1","algorithm":"Ed25519","chain_seq":2,"head_hash":"sha256:abc","event_count":2,"signature":"sig"}`))
	})
	mux.HandleFunc("/api/v1/approvals", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"approvals":[{"id":"elev_1","tenant_id":"acme","plane":"tool","status":"pending","principal_id":"alice"}]}`))
	})
	mux.HandleFunc("/api/v1/memory/namespaces", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"namespaces":[{"id":"team-notes","visibility":"tenant","max_entries":100,"max_value_bytes":4096,"max_ttl_seconds":3600,"revision":1}]}`))
	})
	mux.HandleFunc("/api/v1/attestations", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"attestations":[{"id":"att_1","tenant_id":"acme","run_id":"run-42","workspace":{},"sandbox":{"runtime":"bwrap","isolation_level":"kernel","network_policy":"deny_all"},"signature_status":"unverified"}]}`))
	})
	var myUsageQuery, topUpQuery string
	mux.HandleFunc("/api/v1/me/budgets", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"principal_id":"alice@example.com","as_of":"2026-12-11T00:00:00Z","budgets":[{"id":"eng-seat","tier_category":"standard","unit":"cost","currency":"USD","counters":"0/1","limit":"100.00","spent":"25.00","held":"0.00","remaining":"75.00","can_request_top_up":true}],"summary":[]}`))
	})
	mux.HandleFunc("/api/v1/me/usage", func(w http.ResponseWriter, r *http.Request) {
		myUsageQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"principal_id":"alice@example.com","bucket":"day","by_model":[],"by_billing_tier":[],"by_workflow_loop":[],"by_window":[],"totals":{"key":{},"records":1,"requests":1,"errors":0,"denied":0,"unknown_status":0,"distinct_principals":1,"distinct_workforce_users":1,"distinct_actors":0,"tokens":{},"tokens_unknown":{},"unknown_usage_records":0,"cost":[],"unknown_cost_records":0},"completeness":{"complete":true,"known_write_failures":0},"records_scanned":1,"truncated":false}`))
	})
	mux.HandleFunc("/api/v1/top-up-requests", func(w http.ResponseWriter, r *http.Request) {
		topUpQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"top_up_requests":[{"id":"tur_1","tenant_id":"acme","budget_id":"eng-seat","scope_key":"principal:alice","principal_id":"alice@example.com","unit":"cost","requested_amount":"20.00","justification":"release","status":"pending","created_at":"2026-12-11T00:00:00Z","updated_at":"2026-12-11T00:00:00Z","expires_at":"2026-12-12T00:00:00Z"}]}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	s := &Server{Client: aiplex.NewClient(ts.URL, aiplex.WithToken(secret)), Version: "test", Secrets: []string{secret}}
	res := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"list_audit_events","arguments":{"resource_kind":"access-point","status_code":200,"limit":10,"cursor":"aud-cur-1"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"list_alert_webhooks","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"list_runs","arguments":{"agent_id":"coder","has_unknown_effects":true,"limit":10,"cursor":"run-cur-1"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"get_run","arguments":{"run_id":"run-42"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"list_tenants","arguments":{"query":"ac"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"list_tool_connections","arguments":{"limit":5,"cursor":"tc-1"}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"list_delegations","arguments":{"agent_id":"planner","limit":10,"cursor":"del-1"}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"list_model_surfaces","arguments":{"limit":5,"cursor":"ms-1"}}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"list_policy_denials","arguments":{"limit":10,"cursor":"den-1"}}}`,
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"search_marketplace","arguments":{"plane":"model","limit":10}}}`,
		`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"get_audit_checkpoint","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"list_approvals","arguments":{"status":"pending","limit":10}}}`,
		`{"jsonrpc":"2.0","id":16,"method":"tools/call","params":{"name":"list_memory_namespaces","arguments":{"visibility":"tenant"}}}`,
		`{"jsonrpc":"2.0","id":17,"method":"tools/call","params":{"name":"list_workspace_attestations","arguments":{"run_id":"run-42","limit":10}}}`,
		`{"jsonrpc":"2.0","id":18,"method":"resources/read","params":{"uri":"aiplex://access-points"}}`,
		`{"jsonrpc":"2.0","id":19,"method":"tools/call","params":{"name":"my_budgets","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":20,"method":"tools/call","params":{"name":"my_usage","arguments":{"bucket":"day","billing_tier":"standard","workflow_loop":"coding","merge_sources":false}}}`,
		`{"jsonrpc":"2.0","id":21,"method":"tools/call","params":{"name":"list_top_up_requests","arguments":{"status":"pending","budget_id":"eng-seat","limit":5}}}`,
	)

	// 1. Capabilities advertise both tools and resources.
	caps := res[0]["result"].(map[string]any)["capabilities"].(map[string]any)
	if _, ok := caps["tools"]; !ok {
		t.Fatal("initialize missing tools capability")
	}
	if _, ok := caps["resources"]; !ok {
		t.Fatal("initialize missing resources capability")
	}

	// 2. All 34 tools listed with read-only annotations and additionalProperties=false.
	listedTools := res[1]["result"].(map[string]any)["tools"].([]any)
	byName := map[string]map[string]any{}
	for _, raw := range listedTools {
		tl := raw.(map[string]any)
		byName[tl["name"].(string)] = tl
		ann := tl["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || ann["destructiveHint"] != false || ann["idempotentHint"] != true || ann["openWorldHint"] != false {
			t.Fatalf("tool %v has unexpected annotations: %+v", tl["name"], ann)
		}
		if tl["inputSchema"].(map[string]any)["additionalProperties"] != false {
			t.Fatalf("tool %v must set additionalProperties=false", tl["name"])
		}
	}
	if len(byName) != 34 {
		t.Fatalf("expected 34 read-only tools, got %d", len(byName))
	}
	newToolNames := []string{
		"list_audit_events", "list_alert_webhooks", "list_runs", "get_run",
		"list_tenants", "list_tool_connections", "list_delegations",
		"list_model_surfaces", "list_policy_denials",
		"get_audit_checkpoint", "list_approvals", "list_memory_namespaces", "list_workspace_attestations",
		"my_budgets", "my_usage", "list_top_up_requests",
	}
	for _, want := range newToolNames {
		if _, ok := byName[want]; !ok {
			t.Fatalf("missing new tool %q in tools/list", want)
		}
	}
	// list_runs must never expose caller-controlled tenant_id override.
	runProps := byName["list_runs"]["inputSchema"].(map[string]any)["properties"].(map[string]any)
	if _, hasTenant := runProps["tenant_id"]; hasTenant {
		t.Fatal("list_runs must not accept caller-controlled tenant_id")
	}

	// 3. Resources list contains the 3 canonical resources.
	listedRes := res[2]["result"].(map[string]any)["resources"].([]any)
	if len(listedRes) != 3 {
		t.Fatalf("expected 3 resources, got %d: %+v", len(listedRes), listedRes)
	}

	// 4. Every tool call succeeded and scrubbed secrets.
	for i := 3; i <= 16; i++ {
		callRes := res[i]["result"].(map[string]any)
		if callRes["isError"] == true {
			t.Fatalf("tool call index %d failed: %+v", i, callRes)
		}
	}
	for _, i := range []int{18, 19, 20} {
		callRes := res[i]["result"].(map[string]any)
		if callRes["isError"] == true {
			t.Fatalf("enterprise tool call index %d failed: %+v", i, callRes)
		}
	}
	if !strings.Contains(myUsageQuery, "bucket=day") || !strings.Contains(myUsageQuery, "billing_tier=standard") || !strings.Contains(myUsageQuery, "workflow_loop=coding") || !strings.Contains(myUsageQuery, "merge_sources=false") {
		t.Errorf("unexpected myUsageQuery: %q", myUsageQuery)
	}
	if !strings.Contains(topUpQuery, "status=pending") || !strings.Contains(topUpQuery, "budget_id=eng-seat") || !strings.Contains(topUpQuery, "limit=5") {
		t.Errorf("unexpected topUpQuery: %q", topUpQuery)
	}
	auditBytes, _ := json.Marshal(res[3]["result"])
	if strings.Contains(string(auditBytes), secret) || !strings.Contains(string(auditBytes), "[redacted]") {
		t.Fatalf("list_audit_events leaked secret: %s", auditBytes)
	}
	if !strings.Contains(auditQuery, "resource_kind=access-point") || !strings.Contains(auditQuery, "cursor=aud-cur-1") || !strings.Contains(auditQuery, "status_code=200") {
		t.Errorf("unexpected auditQuery: %q", auditQuery)
	}
	if !strings.Contains(runsQuery, "agent_id=coder") || !strings.Contains(runsQuery, "has_unknown_effects=true") || !strings.Contains(runsQuery, "cursor=run-cur-1") {
		t.Errorf("unexpected runsQuery: %q", runsQuery)
	}
	if !strings.Contains(toolsQuery, "limit=5") || !strings.Contains(toolsQuery, "cursor=tc-1") {
		t.Errorf("unexpected toolsQuery: %q", toolsQuery)
	}
	if !strings.Contains(delegationsQuery, "agent_id=planner") || !strings.Contains(delegationsQuery, "cursor=del-1") {
		t.Errorf("unexpected delegationsQuery: %q", delegationsQuery)
	}
	if !strings.Contains(surfacesQuery, "limit=5") || !strings.Contains(surfacesQuery, "cursor=ms-1") {
		t.Errorf("unexpected surfacesQuery: %q", surfacesQuery)
	}
	if !strings.Contains(denialsQuery, "limit=10") || !strings.Contains(denialsQuery, "cursor=den-1") {
		t.Errorf("unexpected denialsQuery: %q", denialsQuery)
	}
	if !strings.Contains(marketQuery, "plane=model") {
		t.Errorf("unexpected marketQuery: %q", marketQuery)
	}

	// 5. Resource read returned access points JSON.
	readRes := res[17]["result"].(map[string]any)
	contents := readRes["contents"].([]any)
	if len(contents) != 1 || !strings.Contains(contents[0].(map[string]any)["text"].(string), `"ide"`) {
		t.Fatalf("unexpected resources/read result: %+v", readRes)
	}

	// 6. Fail-closed checks: list_tenants falls back to CurrentTenant on 403 without query, refuses with query, and list_audit_events fails closed on 503.
	forbidTenants = true
	failAudit = true
	resFail := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tenants","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_tenants","arguments":{"query":"other"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_audit_events","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_run","arguments":{}}}`,
	)
	tenantFallback := resFail[0]["result"].(map[string]any)["structuredContent"].(map[string]any)
	if tenantFallback["caller_scoped"] != true {
		t.Fatalf("list_tenants non-admin fallback expected caller_scoped=true: %+v", tenantFallback)
	}
	if resFail[1]["result"].(map[string]any)["isError"] != true {
		t.Fatalf("list_tenants with query on 403 must fail closed: %+v", resFail[1])
	}
	if resFail[2]["result"].(map[string]any)["isError"] != true {
		t.Fatalf("list_audit_events on 503 must fail closed: %+v", resFail[2])
	}
	if resFail[3]["result"].(map[string]any)["isError"] != true {
		t.Fatalf("get_run without run_id must return tool error: %+v", resFail[3])
	}
}

func TestExplainAccessPolicy_MemoryPlaneAndFacts(t *testing.T) {
	var seenReq aiplex.AccessPolicyExplainRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/policies/explain" {
			if err := json.NewDecoder(r.Body).Decode(&seenReq); err != nil {
				t.Fatalf("decode explain request: %v", err)
			}
			_, _ = w.Write([]byte(`{"allowed":false,"decision":"deny","class":"explicit_deny","reason":"denied_by_policy","policy_id":"mem-pol","rule_id":"deny-secrets-ns"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	s := &Server{Client: aiplex.NewClient(srv.URL), Version: "test"}
	res := roundTrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"explain_access_policy","arguments":{"plane":"memory","memory_namespace":"ns-secrets","memory_key":"api_key","memory_action":"memory.put","principal":"alice","access_point":"ide"}}}`,
	)
	listed := res[0]["result"].(map[string]any)["tools"].([]any)
	var explainSchema map[string]any
	for _, raw := range listed {
		tl := raw.(map[string]any)
		if tl["name"] == "explain_access_policy" {
			explainSchema = tl["inputSchema"].(map[string]any)
			break
		}
	}
	if explainSchema == nil {
		t.Fatal("missing explain_access_policy tool")
	}
	props := explainSchema["properties"].(map[string]any)
	planeEnum := props["plane"].(map[string]any)["enum"].([]any)
	hasMemory := false
	for _, v := range planeEnum {
		if v == "memory" {
			hasMemory = true
		}
	}
	if !hasMemory {
		t.Fatalf("explain_access_policy plane enum missing memory: %v", planeEnum)
	}
	for _, key := range []string{"memory_namespace", "memory_key", "memory_action"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("explain_access_policy schema missing %q", key)
		}
	}
	if res[1]["result"].(map[string]any)["isError"] == true {
		t.Fatalf("explain_access_policy call failed: %+v", res[1])
	}
	if seenReq.Input.Plane != "memory" ||
		seenReq.Input.Memory.Namespace != "ns-secrets" ||
		seenReq.Input.Memory.Key != "api_key" ||
		seenReq.Input.Memory.Operation != "memory.put" {
		t.Fatalf("unexpected memory facts forwarded to ExplainPolicy: %+v", seenReq.Input)
	}
}
