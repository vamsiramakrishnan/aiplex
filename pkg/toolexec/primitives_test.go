package toolexec

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

func TestParsePrimitiveRequestValidAllMethods(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantMethod string
		wantName   string
		wantURI    string
		wantCursor string
	}{
		{
			name:       "tools/list empty params",
			body:       `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
			wantMethod: MethodToolsList,
		},
		{
			name:       "tools/list with cursor and meta",
			body:       `{"jsonrpc":"2.0","id":"l-1","method":"tools/list","params":{"cursor":"p2","_meta":{"progressToken":"t1"}}}`,
			wantMethod: MethodToolsList,
			wantCursor: "p2",
		},
		{
			name:       "tools/call",
			body:       `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"q":"go"}}}`,
			wantMethod: MethodToolsCall,
			wantName:   "search",
		},
		{
			name:       "resources/list",
			body:       `{"jsonrpc":"2.0","id":3,"method":"resources/list","params":{"cursor":"c1"}}`,
			wantMethod: MethodResourcesList,
			wantCursor: "c1",
		},
		{
			name:       "resources/read file URI",
			body:       `{"jsonrpc":"2.0","id":4,"method":"resources/read","params":{"uri":"file:///workspace/README.md"}}`,
			wantMethod: MethodResourcesRead,
			wantURI:    "file:///workspace/README.md",
		},
		{
			name:       "resources/read https URI with query",
			body:       `{"jsonrpc":"2.0","id":"r-2","method":"resources/read","params":{"uri":"https://docs.example.com/spec?v=1"}}`,
			wantMethod: MethodResourcesRead,
			wantURI:    "https://docs.example.com/spec?v=1",
		},
		{
			name:       "resources/read custom scheme",
			body:       `{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"docs+mcp://team/runbook"}}`,
			wantMethod: MethodResourcesRead,
			wantURI:    "docs+mcp://team/runbook",
		},
		{
			name:       "resources/templates/list",
			body:       `{"jsonrpc":"2.0","id":6,"method":"resources/templates/list"}`,
			wantMethod: MethodResourcesTemplatesList,
		},
		{
			name:       "prompts/list",
			body:       `{"jsonrpc":"2.0","id":7,"method":"prompts/list","params":{"cursor":"p-next"}}`,
			wantMethod: MethodPromptsList,
			wantCursor: "p-next",
		},
		{
			name:       "prompts/get with arguments",
			body:       `{"jsonrpc":"2.0","id":8,"method":"prompts/get","params":{"name":"code_review.v1","arguments":{"diff":"abc"}}}`,
			wantMethod: MethodPromptsGet,
			wantName:   "code_review.v1",
		},
		{
			name:       "prompts/get without arguments",
			body:       `{"jsonrpc":"2.0","id":9,"method":"prompts/get","params":{"name":"daily-brief"}}`,
			wantMethod: MethodPromptsGet,
			wantName:   "daily-brief",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := ParsePrimitiveRequest([]byte(tc.body))
			if err != nil {
				t.Fatalf("unexpected parse failure: %v", err)
			}
			if req.Method != tc.wantMethod || req.Name != tc.wantName || req.URI != tc.wantURI || req.Cursor != tc.wantCursor {
				t.Fatalf("parsed=%+v want method=%q name=%q uri=%q cursor=%q", req, tc.wantMethod, tc.wantName, tc.wantURI, tc.wantCursor)
			}
			if req.PayloadDigest == "" || req.SemanticDigest == "" {
				t.Fatal("missing request digests")
			}
		})
	}

	// Verify SemanticDigest ignores RPC correlation id and _meta while PayloadDigest changes.
	r1, err := ParsePrimitiveRequest([]byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"file:///a.txt","_meta":{"progressToken":"p1"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := ParsePrimitiveRequest([]byte(`{"jsonrpc":"2.0","id":"other","method":"resources/read","params":{"uri":"file:///a.txt"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r1.SemanticDigest != r2.SemanticDigest || r1.PayloadDigest == r2.PayloadDigest {
		t.Fatalf("digest invariance broken: r1=%+v r2=%+v", r1, r2)
	}
}

func TestParsePrimitiveRequestRejectsMaliciousAndMalformedInputs(t *testing.T) {
	tooLongURI := "https://example.com/" + strings.Repeat("a", MaxResourceURIBytes)
	oversized := append([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search","arguments":{"q":"`), append(bytes.Repeat([]byte("a"), MaxPrimitiveBodyBytes), []byte(`"}}}`)...)...)

	badCases := map[string][]byte{
		"empty":                    []byte(""),
		"batch array":              []byte(`[{"jsonrpc":"2.0","id":1,"method":"tools/list"}]`),
		"duplicate top key":        []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/list","method":"prompts/list"}`),
		"duplicate param key":      []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"file:///a","uri":"file:///b"}}`),
		"duplicate arg key":        []byte(`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"p","arguments":{"a":"1","a":"2"}}}`),
		"notification no id":       []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`),
		"notification read no id":  []byte(`{"jsonrpc":"2.0","method":"resources/read","params":{"uri":"file:///a"}}`),
		"null id":                  []byte(`{"jsonrpc":"2.0","id":null,"method":"resources/list"}`),
		"server sampling method":   []byte(`{"jsonrpc":"2.0","id":1,"method":"sampling/createMessage","params":{}}`),
		"server elicitation":       []byte(`{"jsonrpc":"2.0","id":1,"method":"elicitation/create","params":{}}`),
		"server roots/list":        []byte(`{"jsonrpc":"2.0","id":1,"method":"roots/list"}`),
		"unknown method":           []byte(`{"jsonrpc":"2.0","id":1,"method":"admin/shutdown"}`),
		"unknown param on list":    []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/list","params":{"uri":"file:///a"}}`),
		"unknown param on read":    []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"file:///a","extra":1}}`),
		"trailing JSON":            []byte(`{"jsonrpc":"2.0","id":1,"method":"prompts/list"}{}`),
		"oversized body":           oversized,
		"resource empty uri":       []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":""}}`),
		"resource no scheme":       []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"/etc/passwd"}}`),
		"resource invalid scheme":  []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"123://host/path"}}`),
		"resource NUL byte":        []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"file:///a\u0000b"}}`),
		"resource control newline": []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"file:///a\nb"}}`),
		"resource whitespace":      []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"file:///a b"}}`),
		"resource backslash":       []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"file://\\etc\\passwd"}}`),
		"resource userinfo":        []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"https://user:secret@example.com/x"}}`),
		"resource javascript":      []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"javascript:alert(1)"}}`),
		"resource empty target":    []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"https:"}}`),
		"resource too long":        []byte(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"` + tooLongURI + `"}}`),
		"prompt empty name":        []byte(`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":""}}`),
		"prompt space in name":     []byte(`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"bad name"}}`),
		"prompt traversal":         []byte(`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"../secret"}}`),
		"prompt double dot":        []byte(`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"a..b"}}`),
		"prompt slash":             []byte(`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"ns/prompt"}}`),
		"prompt leading dash":      []byte(`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"-flag"}}`),
		"prompt too long":          []byte(`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"` + strings.Repeat("p", 129) + `"}}`),
		"prompt null args":         []byte(`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"ok","arguments":null}}`),
		"prompt array args":        []byte(`{"jsonrpc":"2.0","id":1,"method":"prompts/get","params":{"name":"ok","arguments":[]}}`),
	}

	for name, raw := range badCases {
		t.Run(name, func(t *testing.T) {
			if req, err := ParsePrimitiveRequest(raw); err == nil {
				t.Fatalf("accepted invalid primitive request %s: %+v", name, req)
			}
		})
	}
}

func TestGatewayServePrimitiveHTTPDispatchAndGovernance(t *testing.T) {
	var upstreamCalls, credentials atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		resp, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"echoMethod": req.Method},
		})
		if r.Header.Get("Accept") == "application/json, text/event-stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + string(resp) + "\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(resp)
	}))
	defer upstream.Close()

	// 1. Fail closed when AuthorizePrimitive is nil: ServePrimitiveHTTP refuses, and ServeHTTP rejects resources/prompts.
	baseGW, err := NewGateway(toolConnection(upstream), toolOptions(upstream, nil))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	baseGW.ServePrimitiveHTTP(w, toolRequest(`{"jsonrpc":"2.0","id":1,"method":"resources/list"}`))
	if w.Code != http.StatusForbidden || upstreamCalls.Load() != 0 {
		t.Fatalf("ServePrimitiveHTTP without AuthorizePrimitive did not fail closed: %d calls=%d", w.Code, upstreamCalls.Load())
	}
	w = httptest.NewRecorder()
	baseGW.ServeHTTP(w, toolRequest(`{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"file:///a.txt"}}`))
	if w.Code != http.StatusBadRequest || upstreamCalls.Load() != 0 {
		t.Fatalf("ServeHTTP without AuthorizePrimitive accepted resources/read: %d calls=%d", w.Code, upstreamCalls.Load())
	}

	// 2. Governed ServePrimitiveHTTP across resources/* and prompts/*, including denials before credentials.
	opts := toolOptions(upstream, nil)
	opts.Authorize = nil // Verify AuthorizePrimitive alone satisfies NewGateway.
	opts.TokenSource = TokenSourceFunc(func(context.Context) (string, error) {
		credentials.Add(1)
		return "operator-token", nil
	})
	opts.AuthorizePrimitive = func(_ context.Context, _ contracts.RequestContext, _ Connection, req PrimitiveRequest) error {
		if req.Method == MethodResourcesRead && strings.Contains(req.URI, "secret") {
			return &Denial{Code: RPCForbidden, Reason: "resource_denied", Message: "resource access denied"}
		}
		if req.Method == MethodPromptsGet && req.Name == "restricted_prompt" {
			return &execution.StatusError{Status: http.StatusForbidden, Code: "PROMPT_FORBIDDEN", Message: "prompt forbidden"}
		}
		return nil
	}

	for _, mode := range []string{StatelessJSON, StatelessStreamableHTTP} {
		t.Run(mode, func(t *testing.T) {
			conn := toolConnection(upstream)
			conn.Mode = mode
			gw, err := NewGateway(conn, opts)
			if err != nil {
				t.Fatal(err)
			}

			for _, body := range []string{
				`{"jsonrpc":"2.0","id":10,"method":"resources/list"}`,
				`{"jsonrpc":"2.0","id":11,"method":"resources/read","params":{"uri":"file:///workspace/README.md"}}`,
				`{"jsonrpc":"2.0","id":12,"method":"resources/templates/list"}`,
				`{"jsonrpc":"2.0","id":13,"method":"prompts/list"}`,
				`{"jsonrpc":"2.0","id":14,"method":"prompts/get","params":{"name":"summarize","arguments":{"lang":"go"}}}`,
			} {
				rw := httptest.NewRecorder()
				gw.ServePrimitiveHTTP(rw, toolRequest(body))
				if rw.Code != http.StatusOK {
					t.Fatalf("primitive dispatch failed (%s): status=%d body=%s", body, rw.Code, rw.Body.String())
				}
			}

			// Denied resource and prompt never acquire credentials or hit upstream.
			beforeCalls, beforeCreds := upstreamCalls.Load(), credentials.Load()
			dw := httptest.NewRecorder()
			gw.ServePrimitiveHTTP(dw, toolRequest(`{"jsonrpc":"2.0","id":15,"method":"resources/read","params":{"uri":"file:///workspace/secret.txt"}}`))
			if dw.Code != http.StatusForbidden || dw.Header().Get(errorcode.Header) != "RESOURCE_DENIED" || upstreamCalls.Load() != beforeCalls || credentials.Load() != beforeCreds {
				t.Fatalf("denied resource reached credentials/upstream: status=%d code=%s calls=%d/%d creds=%d/%d", dw.Code, dw.Header().Get(errorcode.Header), upstreamCalls.Load(), beforeCalls, credentials.Load(), beforeCreds)
			}

			pw := httptest.NewRecorder()
			gw.ServePrimitiveHTTP(pw, toolRequest(`{"jsonrpc":"2.0","id":16,"method":"prompts/get","params":{"name":"restricted_prompt"}}`))
			if pw.Code != http.StatusForbidden || pw.Header().Get(errorcode.Header) != "PROMPT_FORBIDDEN" || upstreamCalls.Load() != beforeCalls || credentials.Load() != beforeCreds {
				t.Fatalf("denied prompt reached credentials/upstream: status=%d code=%s", pw.Code, pw.Header().Get(errorcode.Header))
			}

			// Malicious resource URI fails at parser before reaching AuthorizePrimitive or upstream.
			mw := httptest.NewRecorder()
			gw.ServePrimitiveHTTP(mw, toolRequest(`{"jsonrpc":"2.0","id":17,"method":"resources/read","params":{"uri":"javascript:alert(1)"}}`))
			if mw.Code != http.StatusBadRequest || upstreamCalls.Load() != beforeCalls || credentials.Load() != beforeCreds {
				t.Fatalf("malicious URI not rejected at parser: status=%d", mw.Code)
			}
		})
	}
}

func TestAdversarialCaseVariantJSONKeySmugglingRejected(t *testing.T) {
	// (a) Forbidden "name" + allowed "NAME" on tools/call.
	smuggledName := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"forbidden_exec","NAME":"search","arguments":{"q":"hi"}}}`
	if _, err := ParseRequest([]byte(smuggledName), []string{"search"}); err == nil {
		t.Fatal("ParseRequest accepted forbidden name + allowed NAME")
	}
	if _, err := ParsePrimitiveRequest([]byte(smuggledName)); err == nil {
		t.Fatal("ParsePrimitiveRequest accepted name + NAME")
	}
	if _, err := ParseRequest([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"NAME":"search"}}`), []string{"search"}); err == nil {
		t.Fatal("ParseRequest accepted single case-variant NAME")
	}

	// (b) Forbidden "arguments" + benign "ARGUMENTS" on tools/call and prompts/get.
	smuggledArgs := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"cmd":"rm -rf /"},"ARGUMENTS":{"q":"safe"}}}`
	if _, err := ParseRequest([]byte(smuggledArgs), []string{"search"}); err == nil {
		t.Fatal("ParseRequest accepted arguments + ARGUMENTS")
	}
	if _, err := ParsePrimitiveRequest([]byte(smuggledArgs)); err == nil {
		t.Fatal("ParsePrimitiveRequest accepted arguments + ARGUMENTS")
	}
	smuggledPromptArgs := `{"jsonrpc":"2.0","id":3,"method":"prompts/get","params":{"name":"brief","arguments":{"secret":"leak"},"ARGUMENTS":{"topic":"ok"}}}`
	if _, err := ParsePrimitiveRequest([]byte(smuggledPromptArgs)); err == nil {
		t.Fatal("ParsePrimitiveRequest accepted prompts/get arguments + ARGUMENTS")
	}
	if _, err := ParseRequest([]byte(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search","ARGUMENTS":{"q":"safe"}}}`), []string{"search"}); err == nil {
		t.Fatal("ParseRequest accepted single case-variant ARGUMENTS")
	}

	// (c) resources/read forbidden "uri" + allowed "URI".
	smuggledURI := `{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"file:///etc/shadow","URI":"file:///workspace/README.md"}}`
	if _, err := ParsePrimitiveRequest([]byte(smuggledURI)); err == nil {
		t.Fatal("ParsePrimitiveRequest accepted forbidden uri + allowed URI")
	}
	if _, err := ParsePrimitiveRequest([]byte(`{"jsonrpc":"2.0","id":6,"method":"resources/read","params":{"URI":"file:///workspace/README.md"}}`)); err == nil {
		t.Fatal("ParsePrimitiveRequest accepted single case-variant URI")
	}

	// Envelope & list case-variant keys rejected by ParseRequest, parsePrimitiveRequest, parseListRequest, isListRequest.
	for name, body := range map[string]string{
		"JSONRPC variant": `{"JSONRPC":"2.0","id":1,"method":"tools/list"}`,
		"ID variant":      `{"jsonrpc":"2.0","ID":1,"method":"tools/list"}`,
		"METHOD variant":  `{"jsonrpc":"2.0","id":1,"METHOD":"tools/list"}`,
		"PARAMS variant":  `{"jsonrpc":"2.0","id":1,"method":"tools/list","PARAMS":{"cursor":"p1"}}`,
		"dup method case": `{"jsonrpc":"2.0","id":1,"method":"tools/call","METHOD":"tools/list"}`,
	} {
		if isListRequest([]byte(body)) {
			t.Fatalf("%s: isListRequest returned true", name)
		}
		if _, err := parseListRequest([]byte(body)); err == nil {
			t.Fatalf("%s: parseListRequest accepted case-variant key", name)
		}
		if _, err := ParsePrimitiveRequest([]byte(body)); err == nil {
			t.Fatalf("%s: ParsePrimitiveRequest accepted case-variant key", name)
		}
	}
	for name, body := range map[string]string{
		"_META variant":  `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_META":{"progressToken":"p"}}}`,
		"CURSOR variant": `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"CURSOR":"p1"}}`,
		"dup _meta case": `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{},"_META":{}}}`,
	} {
		if _, err := parseListRequest([]byte(body)); err == nil {
			t.Fatalf("%s: parseListRequest accepted case-variant key", name)
		}
		if _, err := ParsePrimitiveRequest([]byte(body)); err == nil {
			t.Fatalf("%s: ParsePrimitiveRequest accepted case-variant key", name)
		}
	}

	// (d) tools/list response annotations: "readOnlyHint": false + "READONLYHINT": true (and single case variants).
	for name, upstreamList := range map[string]string{
		"dup readOnlyHint/READONLYHINT": `{"jsonrpc":"2.0","id":7,"result":{"tools":[{"name":"search","annotations":{"readOnlyHint":false,"READONLYHINT":true}}]}}`,
		"single READONLYHINT":           `{"jsonrpc":"2.0","id":7,"result":{"tools":[{"name":"search","annotations":{"READONLYHINT":true}}]}}`,
		"single ANNOTATIONS":            `{"jsonrpc":"2.0","id":7,"result":{"tools":[{"name":"search","ANNOTATIONS":{"readOnlyHint":true}}]}}`,
		"single NAME":                   `{"jsonrpc":"2.0","id":7,"result":{"tools":[{"NAME":"search","annotations":{"readOnlyHint":true}}]}}`,
		"single TOOLS":                  `{"jsonrpc":"2.0","id":7,"result":{"TOOLS":[{"name":"search","annotations":{"readOnlyHint":true}}]}}`,
		"single RESULT":                 `{"jsonrpc":"2.0","id":7,"RESULT":{"tools":[{"name":"search","annotations":{"readOnlyHint":true}}]}}`,
	} {
		t.Run("serveList_"+name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, upstreamList)
			}))
			defer upstream.Close()
			var observed []ListedTool
			opts := toolOptions(upstream, nil)
			opts.Prepare = nil
			opts.List = &ListOptions{
				Authorize: func(context.Context, contracts.RequestContext, Connection) error { return nil },
				Observe:   func(_ context.Context, _ contracts.RequestContext, tools []ListedTool) { observed = tools },
				Visible: func(_ context.Context, _ contracts.RequestContext, tool ListedTool) bool {
					return tool.ReadOnlyHint != nil && *tool.ReadOnlyHint
				},
			}
			gw, err := NewGateway(toolConnection(upstream), opts)
			if err != nil {
				t.Fatal(err)
			}
			rw := httptest.NewRecorder()
			gw.ServeHTTP(rw, toolRequest(`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`))
			if rw.Code != http.StatusBadGateway || len(observed) != 0 {
				t.Fatalf("%s: expected 502 with 0 observed tools, got status=%d observed=%+v body=%s", name, rw.Code, observed, rw.Body.String())
			}
		})
	}
}
