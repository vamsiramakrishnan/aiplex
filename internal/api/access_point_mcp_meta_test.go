package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

func TestAccessPointMCPPreservesAndValidatesMeta(t *testing.T) {
	var mu sync.Mutex
	var seenBodies []string

	capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		seenBodies = append(seenBodies, string(body))
		mu.Unlock()
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "tools/list" {
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"result":{"tools":[{"name":"inspect","inputSchema":{"type":"object"}}],"_meta":{"vendor/version":"2.1","io.aiplex/truncated":[{"connection":"forged","reason":"fake"}]}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":`+string(req.ID)+`,"result":{"content":[{"type":"text","text":"ok"}]}}`)
	}))
	defer capture.Close()

	installSpans(t, true)
	f := newAPFixture(t)
	attachLedger(t, f.h)
	runtime, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{f.upstream.URL, capture.URL}, AllowLoopback: true},
		Identities: []connections.Identity{
			{ID: "host", TenantID: "tenant", Type: "bearer-env", TokenEnv: "COHESION_HOST_CREDENTIAL", AllowedOrigins: []string{f.upstream.URL, capture.URL}},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.h.Runtime = runtime
	endpoint := capture.URL + "/mcp"
	f.put("tool-connection", "capture-mcp", ToolConnection{
		ID:          "capture-mcp",
		ResourceURL: endpoint,
		Execution: &toolexec.Connection{
			ID:              "capture-mcp",
			Endpoint:        endpoint,
			IdentityRef:     "host",
			AllowedTools:    []string{"inspect"},
			ProtocolVersion: "2025-06-18",
			Mode:            toolexec.StatelessJSON,
		},
	})
	f.put(AccessPointKind, "meta-ap", AccessPoint{
		ID:          "meta-ap",
		DisplayName: "Meta AP",
		CallerKinds: []string{CallerUser},
		Tools:       []AccessPointTool{{ConnectionRef: "capture-mcp"}},
	})
	f.as(apUser("alice", "platform-eng"), append(append([]string(nil), apAllScopes...), "mcp:tools:inspect")...)

	lastMeta := func(t *testing.T) map[string]any {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(seenBodies) == 0 {
			t.Fatal("upstream received no request")
		}
		var req struct {
			Params struct {
				Meta map[string]any `json:"_meta"`
			} `json:"params"`
		}
		if err := json.Unmarshal([]byte(seenBodies[len(seenBodies)-1]), &req); err != nil {
			t.Fatalf("unmarshal upstream body %s: %v", seenBodies[len(seenBodies)-1], err)
		}
		return req.Params.Meta
	}

	t.Run("aggregate tools/call forwards caller _meta and injects traceparent", func(t *testing.T) {
		w := mcpPost(f, "/ap/meta-ap/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"capture-mcp__inspect","arguments":{"msg":"hi"},"_meta":{"progressToken":"p-1","by_branch":"worker-a","sj_run":"run-7","traceparent":"00-11111111111111111111111111111111-2222222222222222-01"}}}`)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"text":"ok"`) {
			t.Fatalf("aggregate call: %d %s", w.Code, w.Body.String())
		}
		meta := lastMeta(t)
		if meta["progressToken"] != "p-1" || meta["by_branch"] != "worker-a" || meta["sj_run"] != "run-7" {
			t.Fatalf("caller _meta lost: %+v", meta)
		}
		tp, _ := meta["traceparent"].(string)
		if !strings.HasPrefix(tp, "00-") || tp == "00-11111111111111111111111111111111-2222222222222222-01" {
			t.Fatalf("expected AIPlex span traceparent, got %q", tp)
		}
	})

	t.Run("per-connection tools/call forwards caller _meta and injects traceparent", func(t *testing.T) {
		w := mcpPost(f, "/ap/meta-ap/mcp/capture-mcp", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"inspect","arguments":{"msg":"direct"},"_meta":{"progressToken":"p-2","by_branch":"worker-b"}}}`)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"text":"ok"`) {
			t.Fatalf("per-conn call: %d %s", w.Code, w.Body.String())
		}
		meta := lastMeta(t)
		if meta["progressToken"] != "p-2" || meta["by_branch"] != "worker-b" {
			t.Fatalf("caller _meta lost: %+v", meta)
		}
		if tp, _ := meta["traceparent"].(string); !strings.HasPrefix(tp, "00-") {
			t.Fatalf("expected traceparent, got %q", tp)
		}
	})

	t.Run("per-connection tools/list forwards params._meta and preserves result._meta", func(t *testing.T) {
		w := mcpPost(f, "/ap/meta-ap/mcp/capture-mcp", `{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{"_meta":{"progressToken":"list-1","by_branch":"worker-c"}}}`)
		if w.Code != 200 {
			t.Fatalf("per-conn list: %d %s", w.Code, w.Body.String())
		}
		meta := lastMeta(t)
		if meta["progressToken"] != "list-1" || meta["by_branch"] != "worker-c" {
			t.Fatalf("list params._meta lost: %+v", meta)
		}
		var resp struct {
			Result struct {
				Meta map[string]any `json:"_meta"`
			} `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Result.Meta["vendor/version"] != "2.1" {
			t.Fatalf("result._meta not preserved: %s", w.Body.String())
		}
	})

	t.Run("aggregate tools/list forwards params._meta and preserves result._meta without forged truncation", func(t *testing.T) {
		w := mcpPost(f, "/ap/meta-ap/mcp", `{"jsonrpc":"2.0","id":4,"method":"tools/list","params":{"_meta":{"progressToken":"agg-1","by_branch":"worker-d"}}}`)
		if w.Code != 200 {
			t.Fatalf("aggregate list: %d %s", w.Code, w.Body.String())
		}
		meta := lastMeta(t)
		if meta["progressToken"] != "agg-1" || meta["by_branch"] != "worker-d" {
			t.Fatalf("aggregate list params._meta lost: %+v", meta)
		}
		var resp struct {
			Result struct {
				Meta map[string]any `json:"_meta"`
			} `json:"result"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.Result.Meta["vendor/version"] != "2.1" {
			t.Fatalf("aggregate result._meta not preserved: %s", w.Body.String())
		}
		if _, forged := resp.Result.Meta[aggregateTruncationMeta]; forged {
			t.Fatalf("upstream forged %s: %+v", aggregateTruncationMeta, resp.Result.Meta)
		}
	})

	t.Run("non-object params._meta rejected with -32602 without calling upstream", func(t *testing.T) {
		mu.Lock()
		before := len(seenBodies)
		mu.Unlock()
		cases := []struct {
			path, body string
		}{
			{"/ap/meta-ap/mcp", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"capture-mcp__inspect","arguments":{},"_meta":"not-an-object"}}`},
			{"/ap/meta-ap/mcp/capture-mcp", `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"inspect","arguments":{},"_meta":["arr"]}}`},
			{"/ap/meta-ap/mcp", `{"jsonrpc":"2.0","id":7,"method":"tools/list","params":{"_meta":42}}`},
			{"/ap/meta-ap/mcp/capture-mcp", `{"jsonrpc":"2.0","id":8,"method":"tools/list","params":{"_meta":true}}`},
		}
		for _, tc := range cases {
			w := mcpPost(f, tc.path, tc.body)
			if !strings.Contains(w.Body.String(), `"code":-32602`) || !strings.Contains(w.Body.String(), "params._meta must be an object") {
				t.Fatalf("%s (%s): expected -32602, got %d %s", tc.path, tc.body, w.Code, w.Body.String())
			}
		}
		mu.Lock()
		after := len(seenBodies)
		mu.Unlock()
		if after != before {
			t.Fatalf("upstream was called %d times for invalid _meta", after-before)
		}
	})
}
