package mcpserve

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
	mux.HandleFunc("/api/v1/access-points", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"local","display_name":"Local","endpoints":[{"kind":"models","url":"http://127.0.0.1:8080/ap/local/v1/models"}]}]`))
	})
	mux.HandleFunc("/api/v1/budgets", func(w http.ResponseWriter, r *http.Request) {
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
	text := res[2]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	for _, want := range []string{`"windows"`, `"daily"`, `"partition": "per_principal"`, `"scope_key": "principal:alice"`, `"override_group": "seat-tier"`, `"precedence": 10`, `"include_agent_calls": true`} {
		if !strings.Contains(text, want) {
			t.Fatalf("budget_status response missing %s:\n%s", want, text)
		}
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
