package toolexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

const (
	samplingEvent = "data: {\"jsonrpc\":\"2.0\",\"id\":\"s1\",\"method\":\"sampling/createMessage\",\"params\":{\"maxTokens\":5}}\n\n"
	progressEvent = "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"progress\":1}}\n\n"
	terminalEvent = "event: message\nid: final\ndata: " + toolResult + "\n\n"
)

func TestRelayAnswersAndRemovesServerRequest(t *testing.T) {
	var got []serverRequest
	output, err := relayServerRequests(strings.NewReader(samplingEvent+progressEvent+terminalEvent), 1<<20,
		func(request serverRequest) error {
			got = append(got, request)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Method != "sampling/createMessage" || string(got[0].ID) != `"s1"` || string(got[0].Params) != `{"maxTokens":5}` {
		t.Fatal("server request not handed over once", got)
	}
	text := string(output)
	if strings.Contains(text, "sampling/createMessage") || !strings.Contains(text, "notifications/progress") || !strings.Contains(text, terminalEvent) {
		t.Fatal("unexpected relayed stream", text)
	}
	if err := validateStreamResponse(output, json.RawMessage("7")); err != nil {
		t.Fatal(err)
	}
}

func TestRelayAnswersBeforeStreamEnds(t *testing.T) {
	reader, writer := io.Pipe()
	answered := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := relayServerRequests(reader, 1<<20, func(serverRequest) error {
			close(answered)
			return nil
		})
		_ = reader.CloseWithError(err)
		done <- err
	}()
	go func() {
		if _, err := io.WriteString(writer, samplingEvent); err != nil {
			return
		}
		select {
		case <-answered:
			_, _ = io.WriteString(writer, terminalEvent)
			_ = writer.Close()
		case <-time.After(5 * time.Second):
			_ = writer.CloseWithError(errors.New("request was not answered while the stream was open"))
		}
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRelayRefuses(t *testing.T) {
	request := func(id int) string {
		return fmt.Sprintf("data: {\"jsonrpc\":\"2.0\",\"id\":%d,\"method\":\"ping\"}\n\n", id)
	}
	var nine strings.Builder
	for id := range 9 {
		nine.WriteString(request(id))
	}
	for name, test := range map[string]struct {
		body  string
		limit int64
	}{
		"duplicate id":           {body: request(1) + request(1) + terminalEvent},
		"nine requests":          {body: nine.String() + terminalEvent},
		"over limit":             {body: samplingEvent + terminalEvent, limit: 64},
		"truncated":              {body: samplingEvent + "data: " + toolResult + "\n"},
		"request after terminal": {body: terminalEvent + samplingEvent},
		"unsupported field":      {body: "custom: x\n" + terminalEvent},
		"extra request key":      {body: "data: {\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\",\"result\":{}}\n\n" + terminalEvent},
		"old version":            {body: "data: {\"jsonrpc\":\"1.0\",\"id\":1,\"method\":\"ping\"}\n\n" + terminalEvent},
		"null id":                {body: "data: {\"jsonrpc\":\"2.0\",\"id\":null,\"method\":\"ping\"}\n\n" + terminalEvent},
		"foreign event type":     {body: "event: other\n" + samplingEvent + terminalEvent},
	} {
		t.Run(name, func(t *testing.T) {
			if test.limit == 0 {
				test.limit = 1 << 20
			}
			if _, err := relayServerRequests(strings.NewReader(test.body), test.limit, func(serverRequest) error { return nil }); err == nil {
				t.Fatal("stream accepted")
			}
		})
	}
}

func TestRelayStopsWhenAnswerFails(t *testing.T) {
	failed := errors.New("reply refused")
	_, err := relayServerRequests(strings.NewReader(samplingEvent+terminalEvent), 1<<20,
		func(serverRequest) error { return failed })
	if !errors.Is(err, failed) {
		t.Fatal(err)
	}
}

func TestRelayDoesNotRepeatEventID(t *testing.T) {
	body := "id: " + strings.Repeat("a", 1000) + "\n" + strings.Repeat(progressEvent, 50) + terminalEvent
	output, err := relayServerRequests(strings.NewReader(body), 1<<20, func(serverRequest) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(output) > len(body)+64 {
		t.Fatal("relayed stream grew", len(body), len(output))
	}
}

func TestStreamServerRequestIsTyped(t *testing.T) {
	err := validateStreamResponse([]byte(samplingEvent+terminalEvent), json.RawMessage("7"))
	if !errors.Is(err, errServerRequest) {
		t.Fatal(err)
	}
}

func TestSamplingCapabilityOnlyForToolCalls(t *testing.T) {
	var mu sync.Mutex
	var declared []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var message struct {
			ID     json.RawMessage
			Method string
			Params struct{ Capabilities json.RawMessage }
		}
		if r.Method == http.MethodDelete {
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
			t.Error(err)
		}
		w.Header().Set("MCP-Session-Id", "session-private")
		w.Header().Set("Content-Type", "application/json")
		switch message.Method {
		case "initialize":
			mu.Lock()
			declared = append(declared, string(message.Params.Capabilities))
			mu.Unlock()
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, message.ID, initializeResult)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search"}]}}`)
		default:
			_, _ = io.WriteString(w, toolResult)
		}
	}))
	defer srv.Close()
	sampling := func(context.Context, json.RawMessage) (json.RawMessage, *SamplingError) {
		return json.RawMessage(`{}`), nil
	}
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	for _, test := range []struct {
		name     string
		sampling func(context.Context, json.RawMessage) (json.RawMessage, *SamplingError)
		bodies   []string
		want     []string
	}{
		{name: "configured", sampling: sampling, bodies: []string{toolBody, list}, want: []string{`{"sampling":{}}`, `{}`}},
		{name: "not configured", bodies: []string{toolBody}, want: []string{`{}`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			declared = nil
			opts := toolOptions(srv, &recordingLease{})
			opts.Sampling = test.sampling
			opts.List = &ListOptions{
				Authorize: func(context.Context, contracts.RequestContext, Connection) error { return nil },
				Visible:   func(context.Context, contracts.RequestContext, ListedTool) bool { return true },
			}
			g := isolatedGateway(t, srv, opts)
			for _, body := range test.bodies {
				w := httptest.NewRecorder()
				g.ServeHTTP(w, toolRequest(body))
				if w.Code != http.StatusOK {
					t.Fatal(w.Code, w.Body)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if fmt.Sprint(declared) != fmt.Sprint(test.want) {
				t.Fatal("declared capabilities", declared, "want", test.want)
			}
		})
	}
}

func TestSamplingNeedsIsolatedSession(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	for _, mode := range []string{StatelessJSON, StatelessStreamableHTTP} {
		t.Run(mode, func(t *testing.T) {
			connection := toolConnection(srv)
			connection.Mode = mode
			opts := toolOptions(srv, &recordingLease{})
			if _, err := NewGateway(connection, opts); err != nil {
				t.Fatal("connection refused without sampling", err)
			}
			opts.Sampling = func(context.Context, json.RawMessage) (json.RawMessage, *SamplingError) { return nil, nil }
			if _, err := NewGateway(connection, opts); err == nil {
				t.Fatal("sampling accepted on a stateless connection")
			}
		})
	}
}

// samplingServer is an isolated-session tool server whose tools/call sends one
// request on its stream and ends the stream only after it receives the reply.
type samplingServer struct {
	request     string // the server request's event
	replyStatus int
	noWait      bool // end the stream without waiting for a reply

	mu           sync.Mutex
	reply        []byte
	replySession string
	replies      int
	received     chan struct{}
}

func (s *samplingServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	s.received = make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			return
		}
		body, _ := io.ReadAll(r.Body)
		var message struct {
			ID     json.RawMessage
			Method string
		}
		if err := json.Unmarshal(body, &message); err != nil {
			t.Error(err)
		}
		switch message.Method {
		case "initialize":
			w.Header().Set("MCP-Session-Id", "session-private")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, message.ID, initializeResult)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			s.call(t, w, r)
		case "":
			s.mu.Lock()
			s.reply, s.replySession = body, r.Header.Get("MCP-Session-Id")
			s.replies++
			s.mu.Unlock()
			w.WriteHeader(s.replyStatus)
			s.received <- struct{}{}
		default:
			t.Error("unexpected method", message.Method)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (s *samplingServer) call(t *testing.T, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, s.request)
	w.(http.Flusher).Flush()
	if !s.noWait {
		select {
		case <-s.received:
		case <-r.Context().Done():
			return
		case <-time.After(5 * time.Second):
			t.Error("no reply to the server request")
			return
		}
	}
	_, _ = io.WriteString(w, terminalEvent)
}

type samplingRun struct {
	server  samplingServer
	lease   recordingLease
	params  []string
	results []execution.Result
}

func (run *samplingRun) call(t *testing.T, configured bool) *httptest.ResponseRecorder {
	t.Helper()
	if run.server.request == "" {
		run.server.request = samplingEvent
	}
	if run.server.replyStatus == 0 {
		run.server.replyStatus = http.StatusAccepted
	}
	srv := run.server.start(t)
	opts := toolOptions(srv, &run.lease)
	opts.ObserveResult = func(_ context.Context, result execution.Result) { run.results = append(run.results, result) }
	if configured {
		opts.Sampling = func(_ context.Context, params json.RawMessage) (json.RawMessage, *SamplingError) {
			run.params = append(run.params, string(params))
			return json.RawMessage(`{"role":"assistant"}`), nil
		}
	}
	w := httptest.NewRecorder()
	isolatedGateway(t, srv, opts).ServeHTTP(w, toolRequest(toolBody))
	return w
}

func (run *samplingRun) wantReply(t *testing.T, want string) {
	t.Helper()
	run.server.mu.Lock()
	defer run.server.mu.Unlock()
	if run.server.replies != 1 || run.server.replySession != "session-private" || string(run.server.reply) != want {
		t.Fatal("reply", run.server.replies, run.server.replySession, string(run.server.reply))
	}
}

func (run *samplingRun) wantSuccess(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "native result") {
		t.Fatal(w.Code, w.Body)
	}
	if len(run.lease.results) != 1 || !run.lease.results[0].Terminal {
		t.Fatalf("lease results %+v", run.lease.results)
	}
}

func TestSamplingAnsweredInsideToolCall(t *testing.T) {
	run := &samplingRun{}
	w := run.call(t, true)
	run.wantSuccess(t, w)
	run.wantReply(t, `{"jsonrpc":"2.0","id":"s1","result":{"role":"assistant"}}`)
	if strings.Contains(w.Body.String(), "sampling/createMessage") || fmt.Sprint(run.params) != `[{"maxTokens":5}]` {
		t.Fatal(w.Body, run.params)
	}
}

func TestElicitationRefusedDuringSampling(t *testing.T) {
	run := &samplingRun{server: samplingServer{request: "data: {\"jsonrpc\":\"2.0\",\"id\":4,\"method\":\"elicitation/create\",\"params\":{}}\n\n"}}
	run.wantSuccess(t, run.call(t, true))
	run.wantReply(t, `{"jsonrpc":"2.0","id":4,"error":{"code":-32601,"message":"method not supported"}}`)
	if len(run.params) != 0 {
		t.Fatal("sampling called for elicitation")
	}
}

func TestPingAnsweredDuringSampling(t *testing.T) {
	run := &samplingRun{server: samplingServer{request: "data: {\"jsonrpc\":\"2.0\",\"id\":4,\"method\":\"ping\"}\n\n"}}
	run.wantSuccess(t, run.call(t, true))
	run.wantReply(t, `{"jsonrpc":"2.0","id":4,"result":{}}`)
}

func TestOversizedSamplingRequestRefused(t *testing.T) {
	params := `{"pad":"` + strings.Repeat("a", maxServerRequestBytes) + `"}`
	run := &samplingRun{server: samplingServer{request: "data: {\"jsonrpc\":\"2.0\",\"id\":\"s1\",\"method\":\"sampling/createMessage\",\"params\":" + params + "}\n\n"}}
	run.wantSuccess(t, run.call(t, true))
	run.wantReply(t, `{"jsonrpc":"2.0","id":"s1","error":{"code":-32600,"message":"request too large"}}`)
	if len(run.params) != 0 {
		t.Fatal("sampling called for an oversized request")
	}
}

func TestSamplingReplyRejectedByServerFailsCall(t *testing.T) {
	run := &samplingRun{server: samplingServer{replyStatus: http.StatusInternalServerError}}
	w := run.call(t, true)
	if w.Code != http.StatusBadGateway {
		t.Fatal(w.Code, w.Body)
	}
	for _, result := range run.lease.results {
		if result.Terminal || result.EndedByUpstream() {
			t.Fatalf("lease result %+v", result)
		}
	}
	if len(run.results) != 1 || run.results[0].EndedByUpstream() {
		t.Fatalf("observed %+v", run.results)
	}
}

func TestServerRequestWithoutSamplingHasClearCode(t *testing.T) {
	run := &samplingRun{server: samplingServer{noWait: true}}
	w := run.call(t, false)
	if w.Code != http.StatusBadGateway || w.Header().Get(errorcode.Header) != "UPSTREAM_SERVER_REQUEST_UNSUPPORTED" {
		t.Fatal(w.Code, w.Header(), w.Body)
	}
	if run.server.replies != 0 || len(run.results) != 1 || !run.results[0].ResponseComplete {
		t.Fatal(run.server.replies, run.results)
	}
}
