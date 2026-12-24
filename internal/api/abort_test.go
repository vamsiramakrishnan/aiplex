package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	stdlog "log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/upstream"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// frontServer runs the outermost middleware in a real server, because only there can
// a caller see a broken transfer.
type frontServer struct {
	*httptest.Server
	t        *testing.T
	served   chan struct{} // one value for each request that was handled
	own, net bytes.Buffer  // what AIPlex and net/http logged
}

func newFrontServer(t *testing.T, handler http.Handler, http2 bool) *frontServer {
	t.Helper()
	f := &frontServer{t: t, served: make(chan struct{}, 1)}
	previous := log.Logger
	log.Logger = zerolog.New(&f.own)
	t.Cleanup(func() { log.Logger = previous })
	f.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { f.served <- struct{}{} }()
		Recover(RequestID(handler)).ServeHTTP(w, r)
	}))
	f.Config.ErrorLog = stdlog.New(&f.net, "", 0)
	f.EnableHTTP2 = http2
	f.StartTLS()
	t.Cleanup(f.Close)
	return f
}

// callerView is what a caller got. broken is the error of a transfer that did not
// end properly.
type callerView struct {
	status int
	header http.Header
	body   string
	broken error
}

const frontRequestID = "call-7"

func (f *frontServer) post(path, body string) callerView {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return f.send(r)
}

// send makes one call and waits until its handler has returned.
func (f *frontServer) send(in *http.Request) callerView {
	f.t.Helper()
	r, err := http.NewRequest(in.Method, f.URL+in.URL.RequestURI(), in.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	r.Header = in.Header.Clone()
	r.Header.Set("X-Request-Id", frontRequestID)
	response, err := f.Client().Do(r)
	<-f.served
	if err != nil {
		return callerView{broken: err}
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	return callerView{response.StatusCode, response.Header, string(data), err}
}

// panics returns the lines about recovered panics.
func (f *frontServer) panics() []map[string]any {
	f.t.Helper()
	var lines []map[string]any
	for scanner := bufio.NewScanner(&f.own); scanner.Scan(); {
		var line map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			f.t.Fatal(err)
		}
		if line["message"] == "recovered from panic" {
			lines = append(lines, line)
		}
	}
	return lines
}

// A response that has begun can no longer become an error, so it must not end like a
// complete one.
func TestRecoverAbortsStartedResponse(t *testing.T) {
	const event = "data: 1\n\n"
	stream := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Request-Id", "of-the-provider")
		_, _ = io.WriteString(w, event)
		upstream.Flush(w)
	}
	for _, test := range []struct {
		name   string
		serve  http.HandlerFunc
		status int // 0 without a response head
		body   string
		broken bool
		logged bool
	}{
		{"panic before the first byte", func(http.ResponseWriter, *http.Request) { panic("boom") }, 500, `"INTERNAL"`, false, true},
		{"panic after an event", func(w http.ResponseWriter, _ *http.Request) { stream(w); panic("boom") }, 200, event, true, true},
		{"panic in a JSON body", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"half":`)
			panic("boom")
		}, 0, "", true, true},
		{"answer that a handler gave up", func(w http.ResponseWriter, r *http.Request) { stream(w); abortResponse(r.Context()) }, 200, event, true, false},
		{"ErrAbortHandler before the first byte", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, 0, "", true, false},
		{"ErrAbortHandler after an event", func(w http.ResponseWriter, _ *http.Request) { stream(w); panic(http.ErrAbortHandler) }, 200, event, true, false},
		{"complete answer", func(w http.ResponseWriter, _ *http.Request) { stream(w) }, 200, event, false, false},
	} {
		for _, http2 := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/HTTP2 %t", test.name, http2), func(t *testing.T) {
				front := newFrontServer(t, test.serve, http2)
				got := front.post("/ap/r/v1/chat/completions", "{}")
				front.Close()
				if got.status != test.status || (got.broken != nil) != test.broken {
					t.Fatalf("%d, broken off: %v\n%s", got.status, got.broken, got.body)
				}
				if whole := got.body == test.body; !whole && (test.status != 500 || !strings.Contains(got.body, test.body)) {
					t.Fatalf("body %s", got.body)
				}
				lines := front.panics()
				if (len(lines) == 1) != test.logged || len(lines) > 1 {
					t.Fatalf("%d lines about a panic", len(lines))
				}
				if test.logged {
					if stack, _ := lines[0]["stack"].(string); lines[0]["request_id"] != frontRequestID || lines[0]["panic"] != "boom" || !strings.Contains(stack, "abort_test.go") {
						t.Fatalf("logged %v", lines[0])
					}
				}
				if front.net.Len() != 0 {
					t.Fatalf("net/http logged %s", front.net.String())
				}
			})
		}
	}

	t.Run("panic on a route without dispatch", func(t *testing.T) {
		front := newFrontServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }), false)
		got := front.post("/api/v1/budgets", "{}")
		front.Close()
		if lines := front.panics(); got.status != 500 || len(lines) != 1 || lines[0]["request_id"] != frontRequestID {
			t.Fatalf("%d, logged %v", got.status, lines)
		}
	})

	t.Run("panic after a WebSocket upgrade", func(t *testing.T) {
		front := newFrontServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			session, err := new(websocket.Upgrader).Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer session.Close()
			_ = session.WriteMessage(websocket.TextMessage, []byte("hello"))
			panic("boom")
		}), false)
		dialer := websocket.Dialer{TLSClientConfig: front.Client().Transport.(*http.Transport).TLSClientConfig}
		session, _, err := dialer.Dial("wss"+strings.TrimPrefix(front.URL, "https"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		if _, message, err := session.ReadMessage(); err != nil || string(message) != "hello" {
			t.Fatalf("%q %v", message, err)
		}
		if _, message, err := session.ReadMessage(); err == nil {
			t.Fatalf("the session went on with %q", message)
		}
		<-front.served
		if lines := front.panics(); len(lines) != 1 || lines[0]["panic"] != "boom" {
			t.Fatalf("logged %v", lines)
		}
		if front.net.Len() != 0 {
			t.Fatalf("net/http logged %s", front.net.String())
		}
	})

	t.Run("outside a server", func(t *testing.T) {
		w := httptest.NewRecorder()
		Recover(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			stream(w)
			abortResponse(r.Context())
		})).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", nil))
		if w.Code != 200 || w.Body.String() != event {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	})
}

// halfAnswer sends the beginning of an answer and loses the connection.
func halfAnswer(media string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", media)
		_, _ = io.WriteString(w, `{"output":"half`)
		upstream.Flush(w)
		upstream.DropConnection(w)
	}
}

// Everything that records a request has done so when its connection breaks.
func TestAbortKeepsLedgerAndBreaker(t *testing.T) {
	t.Run("routed model call", func(t *testing.T) {
		f := newRouteFixture(t)
		f.model(AccessPointModel{Name: "m", Backends: backends("a/m-fault-dropafter"), Routing: &routing.Routing{Breaker: &routing.Breaker{FailureThreshold: 1, OpenMS: 60_000}}})
		got := newFrontServer(t, f.router, false).post("/ap/r/v1/chat/completions", `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		if got.status != 200 || got.broken == nil || !strings.Contains(got.body, "partial") || !strings.Contains(got.body, "upstream_response_incomplete") {
			t.Fatalf("%d, broken off: %v\n%s", got.status, got.broken, got.body)
		}
		record := onlyRecord(t, f.records())
		if record.Status != usageledger.StatusUnknown || record.ErrorClass != "stream_aborted" || outcomes(record) != "a:stream_aborted" {
			t.Fatalf("ledger: %s %q, attempts %s", record.Status, record.ErrorClass, outcomes(record))
		}
		if breaker := f.h.Breakers.State(routing.BreakerKey("tenant", "r", "m", backends("a/m-fault-dropafter")[0])); breaker.State != routing.StateOpen {
			t.Fatalf("breaker %+v", breaker)
		}
	})

	t.Run("agent call", func(t *testing.T) {
		env := newSharingTrustEnv(t)
		seedNativeAgentConnection(t, env, "helper")
		env.mockAgent.Config.Handler = halfAnswer("application/json")
		env.asUser("alice", nil, nil, "a2a:agent:helper:query")
		entries := audit.NewMemoryStore(10)
		writer := auditWriterFixture(t, entries)
		gatewayRoute := func(*http.Request) (RouteRule, bool) { return RouteRule{Gateway: true}, true }
		front := newFrontServer(t, AuditLogWithStore(writer, env.h.Tenant, gatewayRoute)(env.router), false)
		got := front.post("/api/v1/a2a/connections/helper/invoke", `{"operation":"query","payload":{"class_method":"query","input":{}}}`)
		if got.status != 200 || got.broken == nil || got.body != `{"output":"half` {
			t.Fatalf("%d, broken off: %v\n%s", got.status, got.broken, got.body)
		}
		env.h.Ledger.Flush()
		page, err := env.ledger.List(t.Context(), "tenant-a", usageledger.Query{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if record := onlyRecord(t, page.Records); record.Status != usageledger.StatusUnknown || record.ErrorClass != "stream_aborted" {
			t.Fatalf("ledger: %s %q", record.Status, record.ErrorClass)
		}
		writer.Close(t.Context()) // stores what it has been given
		logged, err := entries.List(t.Context(), "tenant-a", audit.Filter{})
		if err != nil || len(logged.Events) != 1 || logged.Events[0].StatusCode != 200 {
			t.Fatalf("audit %+v %v", logged, err)
		}
	})
}

// A nested answer that broke off is a failed call for the agent that made it, whose
// own answer is complete.
func TestSharedAgentRefusesCutChildAnswer(t *testing.T) {
	for _, test := range []struct{ name, spec, media, input string }{
		{"delegate", `"delegate_connection_id": "helper"`, "application/json", `{"operation":"query","payload":{"class_method":"query","input":{}}}`},
		// An answer of another type is relayed before AIPlex has seen its end.
		{"model", `"model": "mock-gpt"`, "text/plain", `{"input":"hi"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := newSharingTrustEnv(t)
			seedNativeAgentConnection(t, env, "helper")
			env.mockAgent.Config.Handler = halfAnswer(test.media)
			surface, err := env.store.Get(t.Context(), "tenant-a", "model-surface", "openai-surf")
			if err != nil {
				t.Fatal(err)
			}
			var connection ModelConnection
			if err := json.Unmarshal(surface.Spec, &connection); err != nil {
				t.Fatal(err)
			}
			connection.Surface.Origin = env.mockAgent.URL
			surface.Spec, _ = json.Marshal(connection)
			if _, err := env.store.Put(t.Context(), surface, surface.Revision); err != nil {
				t.Fatal(err)
			}
			env.putAccessPoint(AccessPoint{
				ID: "team-ap", CallerKinds: []string{CallerUser},
				Models: []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
				Agents: []AccessPointAgent{{Name: "helper", ConnectionRef: "helper"}},
			})
			env.asUser("alice", nil, []string{"eng"}, "a2a:agent:helper:*", "llm:surface:*", "llm:model:*")
			if w := env.do(http.MethodPost, "/ap/team-ap/agents/shared", `{"id":"outer","name":"Outer","visibility":"tenant",`+test.spec+`}`); w.Code != http.StatusCreated {
				t.Fatalf("%d %s", w.Code, w.Body)
			}

			got := newFrontServer(t, env.router, false).post("/ap/team-ap/agents/outer/invoke", test.input)
			if got.status != 502 || got.broken != nil || got.header.Get("X-Aiplex-Error-Code") != "UPSTREAM_RESPONSE_INCOMPLETE" || got.header.Get("X-Should-Retry") != "false" || strings.Contains(got.body, "half") {
				t.Fatalf("%d, broken off: %v, %v\n%s", got.status, got.broken, got.header, got.body)
			}
		})
	}
}
