package modelapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/providerlimits"
)

type wsScript struct {
	readFirst bool
	messages  []string
	// waitClient makes the upstream relay client frames until the client
	// closes, recording them.
	waitClient bool
	mu         sync.Mutex
	received   []string
	headers    http.Header
	query      string
}

func (s *wsScript) server(t *testing.T) *httptest.Server {
	return s.serverWithKind(t, websocket.TextMessage)
}

func (s *wsScript) serverWithKind(t *testing.T, kind int) *httptest.Server {
	t.Helper()
	upgrader := websocket.Upgrader{}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.headers, s.query = r.Header.Clone(), r.URL.RawQuery
		s.mu.Unlock()
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if s.readFirst {
			if _, _, err = conn.ReadMessage(); err != nil {
				return
			}
		}
		for _, m := range s.messages {
			if conn.WriteMessage(kind, []byte(m)) != nil {
				return
			}
		}
		if s.waitClient {
			for {
				_, payload, err := conn.ReadMessage()
				if err != nil {
					return
				}
				s.mu.Lock()
				s.received = append(s.received, string(payload))
				s.mu.Unlock()
			}
		}
		// The gateway answers the close and closes its side; reading until
		// then needs no deadline.
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
}

func dialGateway(t *testing.T, g *Gateway, path string, header http.Header) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	gateway := httptest.NewServer(g)
	t.Cleanup(gateway.Close)
	return websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(gateway.URL, "http")+path, header)
}

// drain reads until the gateway closes the connection. It has no deadline:
// every caller expects a close, and a missing one fails at the test binary's
// -timeout with every goroutine's stack rather than at a guessed bound.
func drain(conn *websocket.Conn) error {
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return err
		}
	}
}

var observedMu sync.Mutex

// realtimeGateway records observations and limits. ended is closed after the
// session-end observation (terminal or bounded) has been recorded.
func realtimeGateway(t *testing.T, origin string, observed *[]UsageObservation, limits *[]providerlimits.Limits) (*Gateway, <-chan struct{}) {
	t.Helper()
	ended := make(chan struct{})
	var once sync.Once
	s := callRealtime.surface(origin)
	opts := options(t, origin, newOwnership())
	opts.TokenSource = nil
	opts.Credential = headerCredential("Authorization", "Bearer ")
	opts.Observe = func(_ context.Context, _ Owner, value UsageObservation) {
		observedMu.Lock()
		defer observedMu.Unlock()
		*observed = append(*observed, value)
		if value.Terminal || value.Bound != "" {
			once.Do(func() { close(ended) })
		}
	}
	opts.ObserveLimits = func(_ context.Context, _ Owner, value providerlimits.Limits) {
		observedMu.Lock()
		defer observedMu.Unlock()
		*limits = append(*limits, value)
	}
	g, err := NewGateway(s, opts)
	if err != nil {
		t.Fatal(err)
	}
	return g, ended
}

func TestRealtimeRelayCredentialsModelPinLimitsAndTranscription(t *testing.T) {
	script := &wsScript{messages: []string{
		`{"type":"session.created","session":{"type":"realtime","model":"fixture-model-c"}}`,
		`{"type":"rate_limits.updated","rate_limits":[{"name":"requests","limit":100,"remaining":99,"reset_seconds":1.5},{"name":"tokens","limit":5000,"remaining":4000,"reset_seconds":60}]}`,
		`{"type":"conversation.item.input_audio_transcription.completed","usage":{"type":"duration","seconds":2.0005}}`,
	}, waitClient: true}
	up := script.server(t)
	defer up.Close()
	var observed []UsageObservation
	var limits []providerlimits.Limits
	g, ended := realtimeGateway(t, up.URL, &observed, &limits)
	if _, response, err := dialGateway(t, g, "/v1/realtime?model=other-model", nil); err == nil || response.StatusCode != http.StatusForbidden {
		t.Fatal("unlisted Realtime model admitted", err)
	}
	if _, response, err := dialGateway(t, g, "/v1/realtime?model=fixture-model-c&call_id=x", nil); err == nil || response.StatusCode != http.StatusBadRequest {
		t.Fatal("unscoped SIP sideband call admitted", err)
	}
	conn, _, err := dialGateway(t, g, "/v1/realtime?model=fixture-model-c", http.Header{"Authorization": {"Bearer caller-token"}})
	if err != nil {
		t.Fatal(err)
	}
	for range script.messages {
		if _, _, err = conn.ReadMessage(); err != nil {
			t.Fatal(err)
		}
	}
	_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"session.update","session":{"type":"realtime","model":"other-model"}}`))
	var closeErr *websocket.CloseError
	if err = drain(conn); !websocketCloseCode(err, &closeErr) || closeErr.Code != websocket.ClosePolicyViolation {
		t.Fatal("model switch not refused", err)
	}
	// Wait for the relay's session-end observation before reading shared state.
	<-ended
	observedMu.Lock()
	defer observedMu.Unlock()
	script.mu.Lock()
	defer script.mu.Unlock()
	if len(script.received) != 0 {
		t.Fatal("denied client event reached upstream", script.received)
	}
	if script.headers.Get("Authorization") != "Bearer "+providerSecret || script.query != "model=fixture-model-c" {
		t.Fatal("upstream credential or query", script.headers, script.query)
	}
	inBand := false
	for _, l := range limits {
		if l.Requests != nil && l.Requests.Remaining != nil && *l.Requests.Remaining == 99 && l.Tokens != nil && *l.Tokens.Limit == 5000 && l.Requests.ResetAt != nil {
			inBand = true
		}
	}
	if !inBand {
		t.Fatal("rate_limits.updated not observed", limits)
	}
	transcription := false
	for _, o := range observed {
		if o.Counters["transcription_audio_milliseconds"] == 2001 {
			transcription = true
		}
		if _, merged := o.Counters["input_tokens"]; merged && o.Counters["transcription_audio_milliseconds"] > 0 {
			t.Fatal("transcription merged into session tokens", o)
		}
	}
	if !transcription || observed[len(observed)-1].Terminal {
		t.Fatal("transcription seconds not observed separately / policy-closed session settled", observed)
	}
}

func websocketCloseCode(err error, target **websocket.CloseError) bool {
	ce, ok := err.(*websocket.CloseError)
	if ok {
		*target = ce
	}
	return ok
}

func TestResponsesWebSocketAuthorizesEachResponseCreate(t *testing.T) {
	script := &wsScript{messages: []string{`{"type":"response.created","response":{"id":"resp_owned","status":"in_progress","usage":null}}`, `{"type":"response.completed","response":{"id":"resp_owned","status":"completed","usage":{"input_tokens":5,"input_tokens_details":{"cached_tokens":0},"output_tokens":2,"total_tokens":7}}}`}, waitClient: true}
	up := script.server(t)
	defer up.Close()
	ownership := newOwnership()
	s := callResponsesWS.surface(up.URL)
	opts := options(t, up.URL, ownership)
	opts.TokenSource, opts.Credential = nil, NoCredential()
	g, err := NewGateway(s, opts)
	if err != nil {
		t.Fatal(err)
	}
	_ = ownership.Bind(context.Background(), Owner{"tenant", "mallory", "native"}, Resource{"response", "resp_foreign"})
	for _, event := range []string{
		`{"type":"response.create","model":"not-allowed","input":"x"}`,
		`{"type":"response.create","model":"fixture-model-b","input":"x","previous_response_id":"resp_foreign"}`,
		`{"type":"response.create","model":"fixture-model-b","input":"x","conversation":"conv_1"}`,
		`{"type":"response.create","Model":"fixture-model-b","model":"fixture-model-b"}`,
		`{"type":"response.create","model":"fixture-model-b","input":[{"type":"item_reference","id":"item_foreign"}]}`,
		`{"type":"response.create","model":"fixture-model-b","input":[{"item_reference":{"id":"item_foreign"}}]}`,
		`{"type":"response.create","model":"fixture-model-b","Input":[{"type":"item_reference","id":"item_foreign"}]}`,
	} {
		conn, _, err := dialGateway(t, g, "/v1/responses", nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.WriteMessage(websocket.TextMessage, []byte(event))
		var closeErr *websocket.CloseError
		if err = drain(conn); !websocketCloseCode(err, &closeErr) || closeErr.Code != websocket.ClosePolicyViolation {
			t.Fatal("unauthorized response.create relayed", event, err)
		}
	}
	script.mu.Lock()
	received := len(script.received)
	script.mu.Unlock()
	if received != 0 {
		t.Fatal("denied response.create reached upstream", script.received)
	}
	if ownership.Check(context.Background(), Owner{"tenant", "alice", "native"}, Resource{"response", "resp_owned"}) != nil {
		t.Fatal("created response not bound to the caller")
	}
}

// The provider can deliver Live JSON as either text or binary. Both must
// preserve the wire message, bind the handle and charge the same two windows.
func TestGeminiLiveFrameAccounting(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind int
	}{{"text", websocket.TextMessage}, {"binary", websocket.BinaryMessage}} {
		t.Run(tc.name, func(t *testing.T) {
			script := &wsScript{readFirst: true, messages: []string{
				`{"setupComplete":{}}`,
				`{"sessionResumptionUpdate":{"newHandle":"voice"}}`,
				`{"usageMetadata":{"promptTokenCount":500,"responseTokenCount":20,"totalTokenCount":520}}`,
				`{"serverContent":{"turnComplete":true},"usageMetadata":{"promptTokenCount":506,"responseTokenCount":23,"totalTokenCount":529}}`,
			}}
			up := script.serverWithKind(t, tc.kind)
			defer up.Close()
			ownership := newOwnership()
			opts := options(t, up.URL, ownership)
			var windows []*collectingLease
			opts.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
				lease := &collectingLease{profile: "live-allowance"}
				windows = append(windows, lease)
				return lease, nil
			})
			finished := make(chan UsageObservation, 1)
			opts.Observe = func(_ context.Context, _ Owner, value UsageObservation) {
				if value.Terminal || value.Bound != "" {
					finished <- value
				}
			}
			s := surface(t, up.URL, "live.connect")
			s.WebSocket = &WebSocketSessions{Metering: SessionMeteringToken, TokenAllowance: MinTokenAllowance}
			g, err := NewGateway(s, opts)
			if err != nil {
				t.Fatal(err)
			}
			conn, _, err := dialGateway(t, g, callLive.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err = conn.WriteMessage(websocket.TextMessage, []byte(callLive.body)); err != nil {
				t.Fatal(err)
			}
			for i, want := range script.messages {
				kind, got, err := conn.ReadMessage()
				if err != nil || kind != tc.kind || string(got) != want {
					t.Fatalf("message %d changed: kind=%d payload=%s err=%v", i, kind, got, err)
				}
			}
			if err = drain(conn); !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
				t.Fatalf("unexpected close: %v", err)
			}
			if final := <-finished; !final.Terminal || final.Counters["total_tokens"] != 529 {
				t.Errorf("session usage: %+v", final)
			}
			if err := ownership.Check(context.Background(), Owner{"tenant", "alice", "native"}, Resource{"live-session", "voice"}); err != nil {
				t.Errorf("resumption handle was not bound: %v", err)
			}
			if len(windows) != 2 {
				t.Fatalf("got %d allowance windows, want 2", len(windows))
			}
			for i, want := range []int64{520, 9} {
				totals := windows[i].terminalObservations()
				if !windows[i].isSettled() || len(totals) != 1 || totals[0].Counters["total_tokens"] != want {
					t.Errorf("window %d should settle %d tokens, got %+v", i, want, totals)
				}
			}
		})
	}
}

func TestRealtimeBinaryMessagesRemainOpaque(t *testing.T) {
	const message = `{"type":"rate_limits.updated","rate_limits":[{"name":"requests","limit":100,"remaining":99,"reset_seconds":1.5}]}`
	up := (&wsScript{messages: []string{message}}).serverWithKind(t, websocket.BinaryMessage)
	defer up.Close()
	var observed []UsageObservation
	var limits []providerlimits.Limits
	g, _ := realtimeGateway(t, up.URL, &observed, &limits)
	conn, _, err := dialGateway(t, g, "/v1/realtime?model=fixture-model-c", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	kind, got, err := conn.ReadMessage()
	if err != nil || kind != websocket.BinaryMessage || string(got) != message {
		t.Fatalf("binary message changed: kind=%d payload=%s err=%v", kind, got, err)
	}
	observedMu.Lock()
	defer observedMu.Unlock()
	for _, l := range limits {
		if l.Requests != nil {
			t.Fatalf("interpreted binary payload as a Realtime event: %+v", l)
		}
	}
}

// Live: a resumed session's usage is ambiguous; activity after the last
// snapshot leaves it a lower bound; a regressing snapshot is ambiguous.
func TestLiveSessionUsageLabels(t *testing.T) {
	usage := func(prompt, response int) string {
		return `{"usageMetadata":{"promptTokenCount":` + itoa(prompt) + `,"responseTokenCount":` + itoa(response) + `,"totalTokenCount":` + itoa(prompt+response) + `}}`
	}
	for _, test := range []struct {
		name, setup string
		messages    []string
		want        string
	}{
		{"final", `{"setup":{"model":"model-a"}}`, []string{`{"serverContent":{"turnComplete":true}}`, usage(10, 5)}, ""},
		{"output after snapshot", `{"setup":{"model":"model-a"}}`, []string{usage(10, 5), `{"serverContent":{"modelTurn":{"parts":[]}}}`}, "lower_bound"},
		{"regression", `{"setup":{"model":"model-a"}}`, []string{usage(10, 5), usage(4, 2)}, "ambiguous"},
		{"resumed", `{"setup":{"model":"model-a","sessionResumption":{"handle":"h1"}}}`, []string{usage(10, 5)}, "ambiguous"},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := &wsScript{readFirst: true, messages: test.messages}
			up := script.server(t)
			defer up.Close()
			ownership := newOwnership()
			_ = ownership.Bind(context.Background(), Owner{"tenant", "alice", "native"}, Resource{"live-session", "h1"})
			opts := options(t, up.URL, ownership)
			ended := make(chan UsageObservation, 1)
			opts.Observe = func(_ context.Context, _ Owner, value UsageObservation) {
				if value.Terminal || value.Bound != "" {
					select {
					case ended <- value:
					default:
						t.Errorf("second session-end observation %+v", value)
					}
				}
			}
			g, err := NewGateway(surface(t, up.URL, "live.connect"), opts)
			if err != nil {
				t.Fatal(err)
			}
			conn, _, err := dialGateway(t, g, "/ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent", nil)
			if err != nil {
				t.Fatal(err)
			}
			_ = conn.WriteMessage(websocket.TextMessage, []byte(test.setup))
			_ = drain(conn)
			last := <-ended
			if last.Bound != test.want || last.Terminal != (test.want == "") {
				t.Fatalf("want bound %q, got %+v", test.want, last)
			}
		})
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestWebSocketAdaptersBoundCompletedResponseMaps(t *testing.T) {
	total := maxTrackedResponseIDs + 50
	gw := &Gateway{surface: Surface{ID: "s"}}

	// 1. realtimeAdapter bounds done map while preserving active pending responses and exact totals.
	rt := &realtimeAdapter{gateway: gw, pending: map[string]bool{}, now: time.Now}
	if _, err := rt.serverMessage(context.Background(), []byte(`{"type":"response.created","response":{"id":"resp_active"}}`)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < total; i++ {
		id := "resp_" + itoa(i)
		if _, err := rt.serverMessage(context.Background(), []byte(`{"type":"response.created","response":{"id":"`+id+`"}}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := rt.serverMessage(context.Background(), []byte(`{"type":"response.done","response":{"id":"`+id+`","usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`)); err != nil {
			t.Fatal(err)
		}
	}
	if rt.done.len() > maxTrackedResponseIDs {
		t.Fatalf("realtimeAdapter.done grew unboundedly: len=%d cap=%d", rt.done.len(), maxTrackedResponseIDs)
	}
	if !rt.pending["resp_active"] || len(rt.pending) != 1 {
		t.Fatalf("realtimeAdapter lost active pending response during eviction: %+v", rt.pending)
	}
	if rt.totals["total_tokens"] != int64(total*3) {
		t.Fatalf("realtimeAdapter totals=%v, want total_tokens=%d", rt.totals, total*3)
	}
	// Duplicate of most recent ID is still deduplicated.
	lastID := "resp_" + itoa(total-1)
	if _, err := rt.serverMessage(context.Background(), []byte(`{"type":"response.done","response":{"id":"`+lastID+`","usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`)); err != nil {
		t.Fatal(err)
	}
	if rt.totals["total_tokens"] != int64(total*3) {
		t.Fatalf("realtimeAdapter double-counted recent duplicate %s", lastID)
	}
	// Pending map overflow returns a clear error rather than growing unboundedly.
	for i := 0; i < maxPendingResponseIDs-1; i++ {
		if _, err := rt.serverMessage(context.Background(), []byte(`{"type":"response.created","response":{"id":"pend_`+itoa(i)+`"}}`)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rt.serverMessage(context.Background(), []byte(`{"type":"response.created","response":{"id":"pend_overflow"}}`)); err == nil {
		t.Fatal("realtimeAdapter accepted unbounded pending responses")
	}

	// 2. responsesSocketAdapter bounds done map while preserving active pending responses.
	ownership := newOwnership()
	rsGw := &Gateway{surface: Surface{ID: "s", Provider: &Provider{ID: ProviderOpenAI}}, options: Options{Ownership: ownership}}
	rs := &responsesSocketAdapter{gateway: rsGw, owner: Owner{"tenant", "alice", "native"}, pending: map[string]bool{}}
	if _, err := rs.serverMessage(context.Background(), []byte(`{"type":"response.created","response":{"id":"resp_active"}}`)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < total; i++ {
		id := "resp_" + itoa(i)
		if _, err := rs.serverMessage(context.Background(), []byte(`{"type":"response.created","response":{"id":"`+id+`"}}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := rs.serverMessage(context.Background(), []byte(`{"type":"response.completed","response":{"id":"`+id+`","usage":{"input_tokens":2,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":3}}}`)); err != nil {
			t.Fatal(err)
		}
	}
	if rs.done.len() > maxTrackedResponseIDs {
		t.Fatalf("responsesSocketAdapter.done grew unboundedly: len=%d cap=%d", rs.done.len(), maxTrackedResponseIDs)
	}
	if !rs.pending["resp_active"] || len(rs.pending) != 1 {
		t.Fatalf("responsesSocketAdapter lost active pending response during eviction: %+v", rs.pending)
	}
	if rs.totals["total_tokens"] != int64(total*3) {
		t.Fatalf("responsesSocketAdapter totals=%v, want total_tokens=%d", rs.totals, total*3)
	}

	// 3. liveVoiceAdapter bounds responses map across long sessions.
	lv := newLiveVoiceAdapter(gw, "fixture-model-live")
	for i := 0; i < total; i++ {
		id := "resp_" + itoa(i)
		if _, err := lv.serverMessage(context.Background(), []byte(`{"type":"response.event","event":{"type":"response.completed","response":{"id":"`+id+`","usage":{"input_tokens":4,"output_tokens":1,"total_tokens":5}}}}`)); err != nil {
			t.Fatal(err)
		}
	}
	if lv.responses.len() > maxTrackedResponseIDs {
		t.Fatalf("liveVoiceAdapter.responses grew unboundedly: len=%d cap=%d", lv.responses.len(), maxTrackedResponseIDs)
	}
	if lv.totals["total_tokens"] != int64(total*5) {
		t.Fatalf("liveVoiceAdapter totals=%v, want total_tokens=%d", lv.totals, total*5)
	}
	if _, err := lv.serverMessage(context.Background(), []byte(`{"type":"response.event","event":{"type":"response.completed","response":{"id":"`+lastID+`","usage":{"input_tokens":4,"output_tokens":1,"total_tokens":5}}}}`)); err != nil {
		t.Fatal(err)
	}
	if lv.totals["total_tokens"] != int64(total*5) {
		t.Fatalf("liveVoiceAdapter double-counted recent duplicate %s", lastID)
	}
}

func TestWebSocketCloseReasonIsValidUTF8(t *testing.T) {
	// The leading byte puts the 120-byte cut inside a three-byte character.
	refusal := &execution.StatusError{Status: http.StatusTooManyRequests, Code: "QUOTA_BUDGET_EXHAUSTED", Message: "x" + strings.Repeat("\u0915", 60)}
	_, reason := authorizeWSClose(refusal, "denied")
	if !utf8.ValidString(reason) || len(reason) == 0 || len(reason) > 123 || !strings.HasPrefix(refusal.Message, reason) {
		t.Fatalf("a close frame carries at most 123 bytes of valid UTF-8 (RFC 6455, 5.5.1 and 7.1.6): %d bytes %q", len(reason), reason)
	}
}
