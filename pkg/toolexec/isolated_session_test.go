package toolexec

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

const initializeResult = `{"protocolVersion":"2025-06-18","capabilities":{"tools":{"listChanged":true}},"serverInfo":{"name":"payments-tools","version":"1.0.0"}}`

func isolatedGateway(t *testing.T, srv *httptest.Server, opts Options) *Gateway {
	t.Helper()
	conn := toolConnection(srv)
	conn.Mode, conn.ProtocolVersion = IsolatedSession, "2025-06-18"
	opts.Sessions = NewMemorySessionStore()
	opts.Retry = &TransportRetry{Attempts: 3, Call: func(context.Context, Request) bool { return true }}
	g, err := NewGateway(conn, opts)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func isolatedRequest(t *testing.T, r *http.Request) (string, json.RawMessage) {
	t.Helper()
	if r.URL.Path != "/mcp" || r.Header.Get("Authorization") != "Bearer operator-token" ||
		r.Header.Get("Cookie") != "" || r.Header.Get("MCP-Protocol-Version") != "2025-06-18" ||
		r.Header.Get("Accept") != "application/json, text/event-stream" {
		t.Error("request did not use the pinned endpoint, upstream credential and MCP headers")
	}
	if r.Method == http.MethodDelete {
		if r.ContentLength != 0 {
			t.Error("DELETE must have no body")
		}
		return "delete", nil
	}
	var m struct {
		ID     json.RawMessage
		Method string
		Params struct {
			ProtocolVersion string
			Capabilities    map[string]any
			ClientInfo      struct{ Name, Version string }
		}
	}
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&m) != nil {
		t.Error("invalid MCP JSON request")
	}
	if m.Method == "initialize" && (r.Header.Get("MCP-Session-Id") != "" || len(m.ID) == 0 ||
		m.Params.ProtocolVersion != "2025-06-18" || m.Params.Capabilities == nil || m.Params.ClientInfo.Name == "" || m.Params.ClientInfo.Version == "") {
		t.Error("invalid initialize parameters")
	}
	if m.Method == "notifications/initialized" && m.ID != nil {
		t.Error("notification with an RPC ID")
	}
	return m.Method, m.ID
}

func TestIsolatedSessionPrivatePerOperation(t *testing.T) {
	for _, sse := range []bool{true, false} {
		t.Run(fmt.Sprintf("SSE=%t", sse), func(t *testing.T) {
			var phase atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method, id := isolatedRequest(t, r)
				step := int(phase.Add(1)) - 1
				order := []string{"initialize", "notifications/initialized", "tools/list", "delete", "initialize", "notifications/initialized", "tools/call", "delete"}
				if step >= len(order) || method != order[step] {
					t.Errorf("step %d got %q", step, method)
					w.WriteHeader(400)
					return
				}
				sid := fmt.Sprintf("session-private-%d", step/4)
				if method != "initialize" && r.Header.Get("MCP-Session-Id") != sid {
					t.Errorf("wrong session at step %d", step)
				}
				w.Header().Set("MCP-Session-Id", sid)
				w.Header().Set("Set-Cookie", "secret=upstream")
				var data string
				switch method {
				case "initialize":
					data = fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, id, initializeResult)
				case "notifications/initialized":
					w.WriteHeader(202)
					return
				case "tools/list":
					data = `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search"},{"name":"hidden"}]}}`
				case "tools/call":
					data = toolResult
				case "delete":
					w.WriteHeader(503) // cleanup never changes the operation result
					return
				}
				if sse {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
				} else {
					w.Header().Set("Content-Type", "application/json")
					io.WriteString(w, data)
				}
			}))
			defer srv.Close()
			lease := &recordingLease{}
			opts := toolOptions(srv, lease)
			opts.List = &ListOptions{
				Authorize: func(context.Context, contracts.RequestContext, Connection) error { return nil },
				Visible: func(_ context.Context, _ contracts.RequestContext, tool ListedTool) bool {
					return tool.Name == "search"
				},
			}
			g := isolatedGateway(t, srv, opts)
			for n, body := range []string{`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, toolBody} {
				r := toolRequest(body)
				r.Header.Set("Authorization", "Bearer caller-token")
				r.Header.Set("Cookie", "caller=private")
				w := httptest.NewRecorder()
				g.ServeHTTP(w, r)
				if w.Code != 200 || w.Header().Get("MCP-Session-Id") != "" || w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), "session-private") {
					t.Fatalf("response: %d %v %s", w.Code, w.Header(), w.Body)
				}
				if n == 0 && (!strings.Contains(w.Body.String(), "search") || strings.Contains(w.Body.String(), "hidden") || lease.claims != 0) {
					t.Fatal("listing visibility or quota bypassed", w.Body.String())
				}
				if n == 1 && (!strings.Contains(w.Body.String(), toolResult) || len(lease.observations) != 1 ||
					lease.observations[0].Counters[CounterToolResponseBytes] != int64(w.Body.Len()) || len(lease.results) != 1 || !lease.results[0].Terminal) {
					t.Fatal("operation was not settled exactly once", lease)
				}
			}
			if phase.Load() != 8 || lease.claims != 1 {
				t.Fatal("bad lifecycle", phase.Load(), lease.claims)
			}
		})
	}
}

func TestIsolatedSessionFailsClosed(t *testing.T) {
	for _, failure := range []string{
		"missing", "multiple", "folded", "oversized", "oversizedBody", "malformed", "wrongID",
		"version", "noTools", "error", "unauthorized", "redirect", "notification", "notificationBody",
		"sessionSwap", "callSwap", "reset", "disconnect", "handshakeDisconnect",
	} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls, deletes, unauthorized atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method, id := isolatedRequest(t, r)
				w.Header().Set("Content-Type", "application/json")
				switch method {
				case "initialize":
					if failure == "handshakeDisconnect" {
						cancel()
						<-r.Context().Done()
						return
					}
					w.Header().Set("Mcp-Session-Id", "private-id")
					body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, id, initializeResult)
					switch failure {
					case "missing":
						w.Header().Del("MCP-Session-Id")
					case "multiple":
						w.Header().Add("MCP-Session-Id", "other")
					case "folded":
						w.Header().Set("MCP-Session-Id", "private-id,other")
					case "oversized":
						w.Header().Set("MCP-Session-Id", strings.Repeat("a", maxSessionFieldBytes+1))
					case "oversizedBody":
						body += strings.Repeat(" ", maxInitializeBytes)
					case "malformed":
						body = strings.Replace(body, `"result":`, `"ReSuLt":{},"result":`, 1)
					case "wrongID":
						body = strings.Replace(body, string(id), "9", 1)
					case "version":
						body = strings.Replace(body, "2025-06-18", "2025-03-26", 1)
					case "noTools":
						body = strings.Replace(body, "tools", "resources", 1)
					case "error":
						body = fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":-32000,"message":"private-id"}}`, id)
					case "unauthorized":
						w.WriteHeader(401)
					case "redirect":
						w.Header().Set("Location", "/other")
						w.WriteHeader(307)
					}
					io.WriteString(w, body)
				case "notifications/initialized":
					if failure == "sessionSwap" {
						w.Header().Set("MCP-Session-Id", "other")
					}
					if failure == "notification" {
						w.WriteHeader(200)
						return
					}
					w.WriteHeader(202)
					if failure == "notificationBody" {
						io.WriteString(w, "private-id")
					}
				case "tools/call":
					calls.Add(1)
					if failure == "disconnect" {
						cancel()
						<-r.Context().Done()
						return
					}
					if failure == "reset" {
						c, _, err := w.(http.Hijacker).Hijack()
						if err == nil {
							_ = c.Close()
						}
						return
					}
					w.Header().Set("MCP-Session-Id", "other")
					io.WriteString(w, toolResult)
				case "delete":
					if r.Header.Get("MCP-Session-Id") != "private-id" {
						t.Error("cleanup followed a swapped session ID")
					}
					deletes.Add(1)
					w.WriteHeader(204)
				}
			}))
			defer srv.Close()
			lease := &recordingLease{}
			opts := toolOptions(srv, lease)
			opts.Unauthorized = func(context.Context, Credential) { unauthorized.Add(1) }
			g := isolatedGateway(t, srv, opts)
			w := httptest.NewRecorder()
			g.ServeHTTP(w, toolRequest(toolBody).WithContext(ctx))
			gone := failure == "disconnect" || failure == "handshakeDisconnect"
			refused := w.Code == 502 && strings.Contains(w.Body.String(), `"dispatch":`)
			if gone { // nobody reads an answer
				refused = w.Body.Len() == 0
			}
			if !refused || strings.Contains(w.Body.String(), "private-id") || w.Header().Get("MCP-Session-Id") != "" || len(lease.observations) != 0 {
				t.Fatalf("failed open or exposed session: %d %s", w.Code, w.Body)
			}
			if failure == "reset" || failure == "disconnect" || failure == "callSwap" {
				if calls.Load() != 1 || lease.claims != 1 || len(lease.results) != 1 || lease.results[0].Terminal || !gone && !strings.Contains(w.Body.String(), `"automatic_retry":false`) {
					t.Fatalf("uncertain call was retried or settled: %s calls=%d %+v", w.Body, calls.Load(), lease)
				}
			} else if calls.Load() != 0 || lease.claims != 0 || lease.aborts != 1 || !gone && !strings.Contains(w.Body.String(), `"dispatch":"not_sent"`) {
				t.Fatalf("handshake charged as operation: %s calls=%d %+v", w.Body, calls.Load(), lease)
			}
			if (failure == "unauthorized") != (unauthorized.Load() == 1) {
				t.Fatal("credential invalidation", unauthorized.Load())
			}
			wantDeletes := int32(1)
			switch failure {
			case "missing", "multiple", "folded", "oversized", "unauthorized", "redirect", "handshakeDisconnect":
				wantDeletes = 0
			}
			if deletes.Load() != wantDeletes {
				t.Fatalf("cleanup attempts = %d, want %d", deletes.Load(), wantDeletes)
			}
		})
	}
}

func TestIsolatedSessionRejectsClientSessionAndUnsupportedMethods(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("unexpected upstream traffic") }))
	defer srv.Close()
	opts := toolOptions(srv, &recordingLease{})
	opts.TokenSource = TokenSourceFunc(func(context.Context) (string, error) {
		t.Fatal("credentials resolved before validating caller")
		return "", nil
	})
	opts.AuthorizePrimitive = func(context.Context, contracts.RequestContext, Connection, PrimitiveRequest) error { return nil }
	g := isolatedGateway(t, srv, opts)
	for _, h := range []string{"MCP-Session-Id", "Last-Event-ID"} {
		r := toolRequest(toolBody)
		r.Header.Add(h, "")
		r.Header.Add(h, "foreign")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatalf("accepted caller %s", h)
		}
	}
	w := httptest.NewRecorder()
	g.ServePrimitiveHTTP(w, toolRequest(`{"jsonrpc":"2.0","id":1,"method":"resources/list"}`))
	if w.Code != 400 {
		t.Fatal("accepted non-tool primitive")
	}
	c := g.Connection()
	c.ProtocolVersion = "2025-03-26"
	if c.Validate() == nil {
		t.Fatal("accepted unsupported protocol")
	}
}

func TestIsolatedSessionRechecksRevocationAfterInitialize(t *testing.T) {
	var phase atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, id := isolatedRequest(t, r)
		if method != "initialize" {
			t.Error("sent after revocation", method)
		}
		phase.Add(1)
		w.Header().Set("Mcp-Session-Id", "private")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, id, initializeResult)
	}))
	defer srv.Close()
	lease := &recordingLease{}
	opts := toolOptions(srv, lease)
	opts.BeforeDispatch = func(context.Context) error {
		if phase.Load() != 0 {
			return &execution.StatusError{Status: 403, Code: "TENANT_SUSPENDED", Message: "suspended"}
		}
		return nil
	}
	g := isolatedGateway(t, srv, opts)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, toolRequest(toolBody))
	if w.Code != 403 || phase.Load() != 1 || lease.claims != 0 || lease.aborts != 1 || !strings.Contains(w.Body.String(), "TENANT_SUSPENDED") {
		t.Fatalf("revocation ignored: %s %+v", w.Body, lease)
	}
}

func FuzzIsolatedInitialize(f *testing.F) {
	seed := `{"jsonrpc":"2.0","id":"probe","result":` + initializeResult + `}`
	f.Add(seed)
	f.Add(strings.Replace(seed, "2025-06-18", "2024-11-05", 1))
	f.Add(strings.Replace(seed, `"tools"`, `"Tools"`, 1))
	f.Add(`{"jsonrpc":"2.0","id":"probe","error":{"code":-1,"message":"failure"}}`)
	f.Fuzz(func(t *testing.T, body string) {
		if len(body) > maxInitializeBytes || strings.ContainsAny(body, "\r\n") {
			t.Skip()
		}
		jsonHeader := http.Header{"Content-Type": {"application/json"}}
		sseHeader := http.Header{"Content-Type": {"text/event-stream"}}
		want := json.RawMessage(`"probe"`)
		plain := validInitializeResponse(jsonHeader, []byte(body), want)
		stream := validInitializeResponse(sseHeader, []byte("event: message\ndata: "+body+"\n\n"), want)
		if plain != stream {
			t.Fatal("JSON and SSE disagreed on a single-message handshake")
		}
		if plain && validInitializeResponse(jsonHeader, []byte(body), json.RawMessage(`"foreign"`)) {
			t.Fatal("handshake matched two different requests")
		}
	})
}
