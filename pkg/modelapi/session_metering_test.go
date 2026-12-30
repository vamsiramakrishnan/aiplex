package modelapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// tokenSessionRun is one token-metered replay: every admitted exchange
// (response or allowance window) is its own lease.
type tokenSessionRun struct {
	leases  []*collectingLease
	bodies  [][]byte
	replies [][]byte
	admits  int
}

func (r tokenSessionRun) settledSum() (map[string]int64, int, int) {
	var acc usageledger.Accumulator
	settled, open := 0, 0
	for _, lease := range r.leases {
		lease.mu.Lock()
		terminal := false
		for _, result := range lease.results {
			terminal = terminal || (result.Terminal && result.Err == nil)
		}
		if terminal {
			settled++
			for _, o := range lease.observations {
				if o.Terminal {
					acc.Observe(o.Counters, false)
				}
			}
		} else {
			open++
		}
		lease.mu.Unlock()
	}
	return acc.Snapshot(), settled, open
}

// runTokenSession replays a WebSocket fixture against a token-metered
// surface. The fake upstream waits for an admitted client event before each
// response.created, as a real provider only creates admitted responses.
func runTokenSession(t *testing.T, route fixtureRoute, data []byte, allowance int64) tokenSessionRun {
	t.Helper()
	interrupted := strings.Contains(route.file, "interrupted")
	kind := route.call.ws
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if kind == "live" || kind == "realtime" {
			if _, _, err = conn.ReadMessage(); err != nil { // setup / session.update
				return
			}
		}
		scanner := bufio.NewScanner(bytes.NewReader(data))
		scanner.Buffer(make([]byte, 1<<20), 1<<20)
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}
			if bytes.Contains(line, []byte(`"type":"response.created"`)) {
				if _, _, err = conn.ReadMessage(); err != nil {
					return
				}
			}
			if conn.WriteMessage(websocket.TextMessage, line) != nil {
				return
			}
		}
		if interrupted {
			_ = conn.UnderlyingConn().Close()
			return
		}
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	s := route.call.surface(upstream.URL)
	s.WebSocket = &WebSocketSessions{Metering: SessionMeteringToken, TokenAllowance: allowance}
	opts := options(t, upstream.URL, newOwnership())
	if s.Provider != nil {
		opts.TokenSource = nil
		opts.Credential = NoCredential()
	}
	var mu sync.Mutex
	run := tokenSessionRun{}
	opts.Execution = ExecutionPreparerFunc(func(_ context.Context, request ExecutionRequest) (execution.Lease, error) {
		mu.Lock()
		defer mu.Unlock()
		lease := &collectingLease{}
		run.leases = append(run.leases, lease)
		run.bodies = append(run.bodies, request.Body)
		return lease, nil
	})
	opts.Admit = func(context.Context, contracts.RequestContext, Operation, Metadata) error {
		mu.Lock()
		defer mu.Unlock()
		run.admits++
		return nil
	}
	g, err := NewGateway(s, opts)
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		g.ServeHTTP(w, r)
	}))
	defer gateway.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(gateway.URL, "http")+route.call.path, nil)
	if err != nil {
		t.Fatal(err)
	}
	responses := bytes.Count(data, []byte(`"type":"response.created"`))
	create := []byte(`{"type":"response.create","response":{"max_output_tokens":64}}`)
	switch kind {
	case "live":
		_ = conn.WriteMessage(websocket.TextMessage, []byte(route.call.body))
	case "realtime":
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.update","session":{"type":"realtime","audio":{"input":{"turn_detection":null}}}}`))
	case "responses":
		create = []byte(`{"type":"response.create","model":"fixture-model-b","input":"hi","max_output_tokens":64,"store":false}`)
	}
	if responses > 0 {
		_ = conn.WriteMessage(websocket.TextMessage, create)
		responses--
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		_, payload, err := conn.ReadMessage()
		if err != nil {
			break
		}
		var event struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(payload, &event)
		if event.Type == "error" {
			run.replies = append(run.replies, payload)
		}
		if responses > 0 && (event.Type == "response.done" || event.Type == "response.completed" || event.Type == "response.failed" || event.Type == "response.incomplete") {
			_ = conn.WriteMessage(websocket.TextMessage, create)
			responses--
		}
	}
	conn.Close()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not finish")
	}
	return run
}

// checkTokenSessionFixture verifies token-metered enforcement on a session
// fixture: every admitted exchange settles exactly or retains its hold, and
// the settled exchanges add up to the fixture's usage (for an interrupted
// Live session: the settled windows are the reported lower bound and the
// open window is retained).
func checkTokenSessionFixture(t *testing.T, route fixtureRoute, data []byte, want canonical) {
	t.Helper()
	allowance := int64(0)
	if route.call.ws == "live" {
		allowance = MinTokenAllowance // small enough to force renewals
	}
	run := runTokenSession(t, route, data, allowance)
	if len(run.leases) == 0 {
		t.Fatal("token-metered session admitted nothing")
	}
	if run.admits != 1 {
		t.Fatalf("capacity hook ran %d times; it runs once, at session admission", run.admits)
	}
	sum, settled, open := run.settledSum()
	t.Logf("token session: %d admitted, %d settled, %d retained, %d refusals; settled %v", len(run.leases), settled, open, len(run.replies), sum)
	if route.final && open != 0 {
		t.Fatalf("complete session left %d exchanges unsettled", open)
	}
	if !route.final && open == 0 {
		t.Fatal("incomplete session released every hold")
	}
	got := observedCanonical(route.native, sum)
	if settled == 0 {
		got = canonical{}
	}
	for field, value := range got {
		if want[field] == nil && value != nil && *value == 0 {
			got[field] = nil // omitted proto3 counters settle as 0
		}
	}
	if route.native == natOpenAI && route.call.ws != "live" {
		// Realtime/Responses settle per response; the canonical total is
		// the sum of the per-response totals.
		if got["total_tokens"] == nil && got["input_tokens"] != nil && got["output_tokens"] != nil {
			deriveTotal(got)
		}
	}
	if diffs := compareCanonical(want, got, route.allowUnknown); len(diffs) > 0 {
		t.Errorf("token-metered settlement mismatch: %s\n want %s\n got  %s", strings.Join(diffs, "; "), describe(want), describe(got))
	}
}

// meteredSession opens a token-metered session whose upstream side provider plays.
// leases waits until the session is over and returns what was admitted, in order.
func meteredSession(t *testing.T, call *fixtureCall, provider func(*websocket.Conn), mutate func(*Options)) (caller *websocket.Conn, leases func() []*collectingLease) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		provider(conn)
	}))
	t.Cleanup(upstream.Close)
	s := call.surface(upstream.URL)
	s.WebSocket = &WebSocketSessions{Metering: SessionMeteringToken, TokenAllowance: MinTokenAllowance}
	opts := options(t, upstream.URL, newOwnership())
	if s.Provider != nil {
		opts.TokenSource, opts.Credential = nil, NoCredential()
	}
	var admitted []*collectingLease
	opts.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
		lease := &collectingLease{}
		admitted = append(admitted, lease)
		return lease, nil
	})
	if mutate != nil {
		mutate(&opts)
	}
	g, err := NewGateway(s, opts)
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(ended)
		g.ServeHTTP(w, r)
	}))
	t.Cleanup(gateway.Close)
	caller, _, err = websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(gateway.URL, "http")+call.path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = caller.Close() })
	return caller, func() []*collectingLease { <-ended; return admitted }
}

func sendAll(t *testing.T, conn *websocket.Conn, messages ...string) {
	t.Helper()
	for _, message := range messages {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(message)); err != nil {
			t.Error(err)
		}
	}
}

func receive(t *testing.T, conn *websocket.Conn, n int) (last string) {
	t.Helper()
	for range n {
		_, message, err := conn.ReadMessage()
		if err != nil {
			t.Error(err)
			return last
		}
		last = string(message)
	}
	return last
}

// A provider bills what it generated, whatever ended the response. The session goes on
// after it.
func TestUnfinishedSessionResponseIsSettled(t *testing.T) {
	const (
		text  = `{"input_tokens":100,"input_tokens_details":{"cached_tokens":0},"output_tokens":50,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":150}`
		sound = `{"input_tokens":100,"output_tokens":50,"total_tokens":150,"input_token_details":{"text_tokens":60,"audio_tokens":40,"cached_tokens":0},"output_token_details":{"text_tokens":10,"audio_tokens":40}}`
	)
	responses := []string{`{"type":"response.create","model":"fixture-model-b","input":"hi","max_output_tokens":64,"store":false}`}
	realtime := []string{`{"type":"session.update","session":{"turn_detection":null}}`, `{"type":"response.create","response":{"max_output_tokens":64}}`}
	for _, test := range []struct {
		event, status, usage string
		call                 *fixtureCall
		requests             []string
		settled              bool
	}{
		{"response.incomplete", "incomplete", text, callResponsesWS, responses, true},
		{"response.failed", "failed", text, callResponsesWS, responses, true},
		{"response.failed", "failed", "null", callResponsesWS, responses, false},
		{"response.done", "cancelled", sound, callRealtime, realtime, true},
		{"response.done", "incomplete", sound, callRealtime, realtime, true},
		{"response.done", "failed", "null", callRealtime, realtime, false},
	} {
		t.Run(test.event+"/"+test.status+"/"+test.usage[:4], func(t *testing.T) {
			answer := func(id, event, status, usage string) []string {
				return []string{
					`{"type":"response.created","response":{"id":"` + id + `"}}`,
					`{"type":"` + event + `","response":{"id":"` + id + `","model":"fixture-model-b","status":"` + status + `","usage":` + usage + `}}`,
				}
			}
			complete, usage := "response.completed", text
			if test.call == callRealtime {
				complete, usage = "response.done", sound
			}
			caller, leases := meteredSession(t, test.call, func(conn *websocket.Conn) {
				receive(t, conn, len(test.requests))
				sendAll(t, conn, answer("resp_1", test.event, test.status, test.usage)...)
				receive(t, conn, 1)
				sendAll(t, conn, answer("resp_2", complete, "completed", usage)...)
				_ = drain(conn)
			}, nil)
			sendAll(t, caller, test.requests...)
			if last := receive(t, caller, 2); !strings.Contains(last, test.status) {
				t.Fatalf("got %s", last)
			}
			sendAll(t, caller, test.requests[len(test.requests)-1])
			if last := receive(t, caller, 2); !strings.Contains(last, `"completed"`) {
				t.Fatalf("got %s", last)
			}
			_ = caller.Close()
			admitted := leases()
			if len(admitted) != 2 {
				t.Fatalf("%d responses admitted", len(admitted))
			}
			for i, settled := range []bool{test.settled, true} {
				lease := admitted[i]
				reports := lease.terminalObservations()
				if lease.isSettled() != settled || len(lease.results) != 1 || (len(reports) == 1) != settled {
					t.Fatalf("response %d: settled %t, %+v, %+v", i+1, lease.isSettled(), lease.results, lease.observations)
				}
				if settled && (reports[0].Counters["input_tokens"] != 100 || reports[0].Counters["output_tokens"] != 50) {
					t.Errorf("response %d: %v", i+1, reports[0].Counters)
				}
			}
		})
	}
}

// An event that lacks its response object must not take the process down.
func TestSessionEventsWithoutAResponse(t *testing.T) {
	caller, leases := meteredSession(t, callRealtime, func(conn *websocket.Conn) {
		receive(t, conn, 2)
		sendAll(t, conn, `{"type":"response.created"}`, `{"type":"response.done"}`)
		_ = drain(conn)
	}, nil)
	sendAll(t, caller, `{"type":"session.update","session":{"turn_detection":null}}`, `{"type":"response.create","response":{"max_output_tokens":64}}`)
	receive(t, caller, 2)
	_ = caller.Close()
	if admitted := leases(); len(admitted) != 1 || admitted[0].isSettled() || len(admitted[0].results) != 1 {
		t.Fatalf("%d responses admitted", len(admitted))
	}
}

// A session that breaks off passes on what is known about its open exchange: the usage
// the provider has reported, the text that arrived, and whether the caller left. Only
// the session can tell the last: net/http knows nothing of a connection after the
// upgrade.
func TestInterruptedSessionTellsWhatIsKnown(t *testing.T) {
	sessions := []struct {
		name, request string
		call          *fixtureCall
		answer        []string
		text, used    int64
	}{
		{"response", `{"type":"response.create","model":"fixture-model-b","input":"hi","max_output_tokens":64,"store":false}`, callResponsesWS, []string{
			`{"type":"response.created","response":{"id":"resp_1"}}`,
			`{"type":"response.output_text.delta","delta":"hello "}`,
			`{"type":"response.output_text.delta","delta":"world"}`,
		}, 11, 0},
		{"Live window", callLive.body, callLive, []string{
			`{"setupComplete":{}}`,
			`{"usageMetadata":{"totalTokenCount":600}}`, // settles the first window
			`{"usageMetadata":{"totalTokenCount":700}}`,
			`{"serverContent":{}}`,
		}, 0, 100},
	}
	for _, session := range sessions {
		for _, end := range []string{"caller", "provider", "time limit"} {
			t.Run(session.name+"/"+end, func(t *testing.T) {
				t.Parallel()
				received := make(chan struct{})
				caller, leases := meteredSession(t, session.call, func(conn *websocket.Conn) {
					receive(t, conn, 1)
					sendAll(t, conn, session.answer...)
					<-received
					if end != "provider" {
						_ = drain(conn)
					}
				}, func(opts *Options) {
					if end == "time limit" {
						opts.MaxStreamDuration = time.Second
					}
				})
				sendAll(t, caller, session.request)
				receive(t, caller, len(session.answer))
				close(received)
				if end == "caller" {
					_ = caller.Close()
				}
				admitted := leases()
				open := admitted[len(admitted)-1]
				if open.isSettled() || len(open.results) != 1 {
					t.Fatalf("%+v", open.results)
				}
				if result := open.results[0]; result.CallerGone != (end == "caller") || result.OutputTextBytes != session.text {
					t.Errorf("caller gone %t, %d bytes of text", result.CallerGone, result.OutputTextBytes)
				}
				used := int64(0)
				for _, value := range open.observations {
					used = value.Counters["total_tokens"]
					if value.Terminal || !value.Cumulative {
						t.Errorf("%+v", value)
					}
				}
				if used != session.used {
					t.Errorf("reported usage of the open exchange: %d", used)
				}
			})
		}
	}
}

func TestTokenSessionRefusesUnadmittedResponses(t *testing.T) {
	route := fixtureRoute{provider: "openai", file: "realtime.ws.jsonl", call: callRealtime, native: natOpenAI, final: true}
	data := []byte(`{"type":"response.created","response":{"id":"resp_auto"}}` + "\n")
	// The client never sends session.update: the gateway refuses its
	// response.create with a native error and admits nothing.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.WriteMessage(websocket.TextMessage, data[:len(data)-1])
		_, _, _ = conn.ReadMessage()
	}))
	defer upstream.Close()
	s := route.call.surface(upstream.URL)
	s.WebSocket = &WebSocketSessions{Metering: SessionMeteringToken}
	opts := options(t, upstream.URL, newOwnership())
	opts.TokenSource, opts.Credential = nil, NoCredential()
	admitted := 0
	opts.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
		admitted++
		return &collectingLease{}, nil
	})
	g, err := NewGateway(s, opts)
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(g)
	defer gateway.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(gateway.URL, "http")+route.call.path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var closeErr *websocket.CloseError
	for {
		if _, _, err = conn.ReadMessage(); err != nil {
			break
		}
	}
	if !errors.As(err, &closeErr) || closeErr.Code != websocket.ClosePolicyViolation || admitted != 0 {
		t.Fatalf("unadmitted response not refused: %v admitted=%d", err, admitted)
	}
}

func TestWebSocketSessionSettingsValidation(t *testing.T) {
	for _, bad := range []WebSocketSessions{{Metering: "per-turn"}, {MaxSessionSeconds: 10}, {MaxSessionSeconds: 90000}, {Metering: SessionMeteringToken, TokenAllowance: 10}, {TokenAllowance: 4096}} {
		if bad.validate() == nil {
			t.Fatalf("invalid session settings accepted: %+v", bad)
		}
	}
	good := &WebSocketSessions{Metering: SessionMeteringToken, MaxSessionSeconds: 600}
	if good.validate() != nil || good.maxSession(time.Hour) != 10*time.Minute || (Surface{WebSocket: good}).SessionAllowance() != DefaultTokenAllowance {
		t.Fatal("valid session settings misread")
	}
	if (Surface{}).SessionAllowance() != 0 {
		t.Fatal("session-metered surface reports an allowance")
	}
}

func TestRealtimeTokenCountersRequireConsistentBreakdown(t *testing.T) {
	ok := `{"total_tokens":253,"input_tokens":132,"output_tokens":121,"input_token_details":{"text_tokens":119,"audio_tokens":13,"image_tokens":0,"cached_tokens":64,"cached_tokens_details":{"text_tokens":64,"audio_tokens":0,"image_tokens":0}},"output_token_details":{"text_tokens":30,"audio_tokens":91}}`
	counters, err := realtimeTokenCounters(json.RawMessage(ok))
	if err != nil || counters["uncached_text_input_tokens"] != 55 || counters["cached_text_input_tokens"] != 64 || counters["audio_output_tokens"] != 91 {
		t.Fatal(counters, err)
	}
	for _, bad := range []string{
		`{"input_tokens":132,"output_tokens":121}`,
		strings.Replace(ok, `"audio_tokens":13`, `"audio_tokens":14`, 1),
		strings.Replace(ok, `"cached_tokens":64`, `"cached_tokens":65`, 1),
		strings.Replace(ok, `"total_tokens":253`, `"total_tokens":254`, 1),
	} {
		if _, err := realtimeTokenCounters(json.RawMessage(bad)); err == nil {
			t.Fatal("inconsistent Realtime usage accepted", bad)
		}
	}
}

func TestResponsesWebSocketMultiTurnNonCumulativeUsage(t *testing.T) {
	turn := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			turn++
			if turn == 1 {
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`))
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_1","model":"fixture-model-b","status":"completed","usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":0},"output_tokens":50,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":150}}}`))
			} else {
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_2","status":"in_progress"}}`))
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_2","model":"fixture-model-b","status":"completed","usage":{"input_tokens":40,"input_tokens_details":{"cached_tokens":0},"output_tokens":10,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":50}}}`))
			}
		}
	}))
	defer upstream.Close()

	s := callResponsesWS.surface(upstream.URL)
	s.WebSocket = &WebSocketSessions{Metering: SessionMeteringToken}
	opts := options(t, upstream.URL, newOwnership())
	opts.TokenSource, opts.Credential = nil, NoCredential()
	var leases []*collectingLease
	var mu sync.Mutex
	opts.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
		mu.Lock()
		defer mu.Unlock()
		l := &collectingLease{}
		leases = append(leases, l)
		return l, nil
	})
	g, err := NewGateway(s, opts)
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		g.ServeHTTP(w, r)
	}))
	defer gw.Close()

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(gw.URL, "http")+callResponsesWS.path, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for _, f := range []string{
		`{"type":"response.create","model":"fixture-model-b","input":"t1","max_output_tokens":64,"store":false}`,
		`{"type":"response.create","model":"fixture-model-b","input":"t2","max_output_tokens":64,"store":false}`,
	} {
		if err := conn.WriteMessage(websocket.TextMessage, []byte(f)); err != nil {
			t.Fatal(err)
		}
		for {
			_, payload, err := conn.ReadMessage()
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(payload), `"response.completed"`) {
				break
			}
		}
	}
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	conn.Close()
	<-finished

	if len(leases) != 2 {
		t.Fatalf("expected 2 per-turn leases, got %d", len(leases))
	}
	var acc usageledger.Accumulator
	for i, l := range leases {
		obs := l.terminalObservations()
		if len(obs) != 1 {
			t.Fatalf("turn %d: expected 1 terminal observation, got %+v", i+1, obs)
		}
		if !obs[0].Cumulative {
			t.Fatalf("turn %d: per-lease terminal observation must be cumulative within its lease, got %+v", i+1, obs[0])
		}
		acc.Observe(obs[0].Counters, false)
	}
	got := acc.Snapshot()
	if got["input_tokens"] != 140 || got["output_tokens"] != 60 || got["total_tokens"] != 200 {
		t.Fatalf("multi-turn ledger accumulator did not sum turns: got=%+v", got)
	}
}

func TestWebSocketClientFrameCaseVariantSmugglingRejected(t *testing.T) {
	// 1. realtimeAdapter.clientMessage rejects case-variant duplicates and non-exact spellings.
	rt := &realtimeAdapter{model: "fixture-model-c", pending: map[string]bool{}}
	for name, payload := range map[string]string{
		"type+TYPE":                 `{"type":"input_audio_buffer.append","TYPE":"session.update","session":{"model":"other"}}`,
		"single TYPE":               `{"TYPE":"session.update","session":{"model":"other"}}`,
		"model+MODEL":               `{"type":"session.update","session":{"model":"fixture-model-c","MODEL":"other"}}`,
		"session+SESSION":           `{"type":"session.update","session":{"model":"fixture-model-c"},"SESSION":{"model":"other"}}`,
		"turn_detection+uppercase":  `{"type":"session.update","session":{"turn_detection":null,"TURN_DETECTION":{"create_response":true}}}`,
		"audio+AUDIO":               `{"type":"session.update","session":{"audio":{"input":{"turn_detection":null}},"AUDIO":{"input":{"turn_detection":{"create_response":true}}}}}`,
		"input+INPUT":               `{"type":"session.update","session":{"audio":{"input":{"turn_detection":null},"INPUT":{"turn_detection":{"create_response":true}}}}}`,
		"create_response+uppercase": `{"type":"session.update","session":{"turn_detection":{"create_response":false,"CREATE_RESPONSE":true}}}`,
		"stream_id+STREAM_ID":       `{"type":"response.create","stream_id":null,"STREAM_ID":"lane-2"}`,
	} {
		if err := rt.clientMessage(context.Background(), []byte(payload), websocket.TextMessage); err == nil {
			t.Fatalf("realtimeAdapter.clientMessage accepted %s", name)
		}
	}

	// 2. liveVoiceAdapter.clientMessage rejects case-variant smuggling.
	lv := newLiveVoiceAdapter(&Gateway{surface: Surface{ID: "s"}}, "fixture-model-live")
	for name, payload := range map[string]string{
		"type+TYPE":       `{"type":"input_audio_buffer.append","TYPE":"session.start","session":{"model":"other"}}`,
		"single TYPE":     `{"TYPE":"session.start","session":{"model":"other"}}`,
		"model+MODEL":     `{"type":"session.start","session":{"model":"fixture-model-live","MODEL":"other"}}`,
		"session+SESSION": `{"type":"session.start","session":{"model":"fixture-model-live"},"SESSION":{"model":"other"}}`,
	} {
		if err := lv.clientMessage(context.Background(), []byte(payload), websocket.TextMessage); err == nil {
			t.Fatalf("liveVoiceAdapter.clientMessage accepted %s", name)
		}
	}

	// 3. responsesSocketAdapter.clientMessage rejects TYPE:response.create and stream_id+STREAM_ID.
	rs := &responsesSocketAdapter{gateway: &Gateway{surface: Surface{Models: []string{"fixture-model-b"}}}, pending: map[string]bool{}}
	for name, payload := range map[string]string{
		"single TYPE response.create": `{"TYPE":"response.create","model":"evil"}`,
		"type+TYPE":                   `{"type":"ping","TYPE":"response.create","model":"evil"}`,
		"stream_id+STREAM_ID":         `{"type":"response.create","model":"fixture-model-b","stream_id":null,"STREAM_ID":"lane-2"}`,
	} {
		if err := rs.clientMessage(context.Background(), []byte(payload), websocket.TextMessage); err == nil {
			t.Fatalf("responsesSocketAdapter.clientMessage accepted %s", name)
		}
	}

	// 4. realtimeAutoResponses rejects CREATE_RESPONSE, TURN_DETECTION, AUDIO, INPUT, SESSION.
	for name, payload := range map[string]string{
		"create_response+CREATE_RESPONSE": `{"type":"session.update","session":{"turn_detection":{"create_response":false,"CREATE_RESPONSE":true}}}`,
		"single CREATE_RESPONSE":          `{"type":"session.update","session":{"turn_detection":{"CREATE_RESPONSE":false}}}`,
		"nested CREATE_RESPONSE":          `{"type":"session.update","session":{"audio":{"input":{"turn_detection":{"CREATE_RESPONSE":false}}}}}`,
		"single TURN_DETECTION":           `{"type":"session.update","session":{"TURN_DETECTION":null}}`,
		"single AUDIO":                    `{"type":"session.update","session":{"AUDIO":{"input":{"turn_detection":null}}}}`,
		"single INPUT":                    `{"type":"session.update","session":{"audio":{"INPUT":{"turn_detection":null}}}}`,
		"single SESSION":                  `{"type":"session.update","SESSION":{"turn_detection":null}}`,
	} {
		if mentioned, enabled, err := realtimeAutoResponses([]byte(payload)); err == nil && (mentioned || !enabled) {
			t.Fatalf("realtimeAutoResponses accepted %s (mentioned=%v enabled=%v)", name, mentioned, enabled)
		}
	}

	// 5. responseGate.client rejects type+TYPE, create_response+CREATE_RESPONSE, stream_id+STREAM_ID without admitting.
	admitted := 0
	g := &Gateway{
		surface: Surface{Models: []string{"fixture-model-b"}},
		options: Options{
			Execution: ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
				admitted++
				return &collectingLease{}, nil
			}),
		},
	}
	rgRT := &responseGate{gateway: g, realtime: true, model: "fixture-model-b", armed: true}
	for name, payload := range map[string]string{
		"type+TYPE":                       `{"type":"input_audio_buffer.append","TYPE":"response.create"}`,
		"create_response+CREATE_RESPONSE": `{"type":"session.update","session":{"turn_detection":{"create_response":false,"CREATE_RESPONSE":true}}}`,
	} {
		reply, forward, err := rgRT.client(context.Background(), []byte(payload), websocket.TextMessage)
		if err == nil && (forward || len(reply) == 0) {
			t.Fatalf("responseGate(realtime).client accepted %s", name)
		}
	}
	rgResp := &responseGate{gateway: g, realtime: false, model: "fixture-model-b"}
	for name, payload := range map[string]string{
		"type+TYPE":           `{"type":"ping","TYPE":"response.create","model":"fixture-model-b"}`,
		"stream_id+STREAM_ID": `{"type":"response.create","model":"fixture-model-b","stream_id":null,"STREAM_ID":"lane-2"}`,
		"single STREAM_ID":    `{"type":"response.create","model":"fixture-model-b","STREAM_ID":"lane-2"}`,
	} {
		reply, forward, err := rgResp.client(context.Background(), []byte(payload), websocket.TextMessage)
		if err == nil && (forward || len(reply) == 0) {
			t.Fatalf("responseGate(responses).client accepted %s", name)
		}
	}
	if admitted != 0 {
		t.Fatalf("smuggled client frames triggered %d admissions", admitted)
	}
}

// liveWindows plays answer on a token-metered Live session, closes it cleanly from
// the caller and returns the windows that were admitted.
func liveWindows(t *testing.T, answer ...string) []*collectingLease {
	t.Helper()
	answer = append([]string{`{"setupComplete":{}}`}, answer...)
	received := make(chan struct{})
	caller, leases := meteredSession(t, callLive, func(conn *websocket.Conn) {
		receive(t, conn, 1)
		sendAll(t, conn, answer...)
		<-received
		_ = drain(conn)
	}, nil)
	sendAll(t, caller, callLive.body)
	receive(t, caller, len(answer))
	close(received)
	_ = caller.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	_ = drain(caller)
	return leases()
}

// A usage message without a known counter says nothing. Unknown is not zero, so it
// must not settle a window at 0.
func TestLiveUsageWithoutCountersSettlesNothing(t *testing.T) {
	const hundred = `{"usageMetadata":{"totalTokenCount":100}}`
	for _, test := range []struct {
		name         string
		usage        []string
		settled      bool
		observations int
		total        int64 // total_tokens of the only observation
	}{
		{"empty", []string{`{"usageMetadata":{}}`}, false, 0, 0},
		{"null", []string{`{"usageMetadata":null}`}, false, 0, 0},
		{"unrecognised member", []string{`{"usageMetadata":{"somethingElse":1}}`}, false, 0, 0},
		{"empty after a snapshot", []string{hundred, `{"usageMetadata":{}}`}, false, 1, 100},
		{"null counter", []string{`{"usageMetadata":{"totalTokenCount":null}}`}, false, 0, 0},
		{"control", []string{hundred}, true, 1, 100},
	} {
		t.Run(test.name, func(t *testing.T) {
			admitted := liveWindows(t, test.usage...)
			if len(admitted) != 1 {
				t.Fatalf("admitted %d windows", len(admitted))
			}
			lease := admitted[0]
			settled := lease.isSettled()
			lease.mu.Lock()
			defer lease.mu.Unlock()
			if settled != test.settled || len(lease.observations) != test.observations {
				t.Fatalf("settled %t, observations %+v", settled, lease.observations)
			}
			for _, value := range lease.observations {
				if value.Terminal != test.settled || value.Counters["total_tokens"] != test.total {
					t.Errorf("terminal %t, counters %v", value.Terminal, value.Counters)
				}
			}
		})
	}
}

// A counter that a later snapshot omits was still reported. It keeps its value, so
// no window goes below 0 and nothing reported is lost.
func TestLiveOmittedCounterDoesNotShrinkTheWindow(t *testing.T) {
	for _, test := range []struct {
		name  string
		usage []string
		want  [][2]int64 // input_tokens and total_tokens settled by each window
	}{
		{"after a renewal", []string{
			`{"usageMetadata":{"promptTokenCount":600,"totalTokenCount":600}}`,
			`{"usageMetadata":{"totalTokenCount":700}}`,
		}, [][2]int64{{600, 600}, {0, 100}}},
		{"within a window", []string{
			`{"usageMetadata":{"promptTokenCount":100,"totalTokenCount":100}}`,
			`{"usageMetadata":{"totalTokenCount":200}}`,
		}, [][2]int64{{100, 200}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			admitted := liveWindows(t, test.usage...)
			if len(admitted) != len(test.want) {
				t.Fatalf("admitted %d windows, want %d", len(admitted), len(test.want))
			}
			for i, lease := range admitted {
				if !lease.isSettled() {
					t.Fatalf("window %d is not settled", i)
				}
				terminal := lease.terminalObservations()
				if len(terminal) != 1 {
					t.Fatalf("window %d: %+v", i, terminal)
				}
				got := [2]int64{terminal[0].Counters["input_tokens"], terminal[0].Counters["total_tokens"]}
				if got != test.want[i] {
					t.Errorf("window %d settled input and total %v, want %v", i, got, test.want[i])
				}
				lease.mu.Lock()
				for _, value := range lease.observations {
					for name, n := range value.Counters {
						if n < 0 {
							t.Errorf("window %d: %s is %d", i, name, n)
						}
					}
				}
				lease.mu.Unlock()
			}
		})
	}
}
