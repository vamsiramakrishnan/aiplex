package modelapi

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"

	"github.com/gorilla/websocket"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// wireStream is a whole stream of one wire, with the two errors that can end it: the
// provider's, and AIPlex's own.
type wireStream struct {
	failureWire
	media       string   // text/event-stream if empty
	file, final string   // the fixture, and what tells the first event of the end
	shown       []byte   // the events before the end of the answer
	end         [][]byte // the events that a lease has to acknowledge first
	failure     []byte   // the provider's error event
	ours        string   // CODE stands for the code, and the message is left out
	uninspected bool     // a policy that inspects the answer refuses the request
}

func (s wireStream) whole() []byte { return append(slices.Clone(s.shown), bytes.Join(s.end, nil)...) }

// fixtureEvents splits a stream of testdata/usage-formats into its events. The end
// begins with the first event that contains final.
func fixtureEvents(t *testing.T, file, final string) (shown []byte, end [][]byte) {
	t.Helper()
	provider, name, _ := strings.Cut(file, "/")
	data := fixture(t, provider, name)
	separator := "\n\n"
	if strings.HasSuffix(file, ".jsonl") {
		separator = "\n"
	}
	for _, event := range bytes.SplitAfter(bytes.TrimRight(data, "\n"), []byte(separator)) {
		if !bytes.HasSuffix(event, []byte(separator)) {
			event = append(slices.Clone(event), separator...)
		}
		last := len(end) > 0 || bytes.Contains(event, []byte(final))
		if separator == "\n" {
			event = eventStreamFromJSONL(t, event, strings.Contains(name, "invoke"))
		}
		if last {
			end = append(end, event)
		} else {
			shown = append(shown, event...)
		}
	}
	if len(shown) == 0 || len(end) == 0 {
		t.Fatalf("%s has no event before or after %q", file, final)
	}
	return shown, end
}

const (
	googleError       = `data: {"error":{"code":502,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","domain":"aiplex","metadata":{"retryable":"false"},"reason":"CODE"}],"message":"","status":"UNAVAILABLE"}}` + "\n\n"
	interactionsError = "event: error\n" + `data: {"error":{"code":"code","message":""},"event_type":"error"}` + "\n\n"
	openAIError       = `data: {"error":{"code":"code","message":"","type":"server_error"}}` + "\n\n"
	responsesError    = "event: error\n" + `data: {"code":"code","error":{"code":"code","message":"","type":"server_error"},"message":"","param":null,"type":"error"}` + "\n\n"
	messagesError     = "event: error\n" + `data: {"error":{"code":"code","message":"","type":"api_error"},"type":"error"}` + "\n\n"
	bedrockError      = "error CODE"
)

func wireStreams(t *testing.T) []wireStream {
	t.Helper()
	overloaded := []byte("event: error\n" + `data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}` + "\n\n")
	throttled := encodeEventMessage([][2]string{{":exception-type", "throttlingException"}, {":content-type", "application/json"}, {":message-type", "exception"}}, []byte(`{"message":"Too many requests"}`))
	streams := []wireStream{
		{failureWire: wireNamed(t, "Google stream"), file: "google/vertex-generate.sse", final: "finishReason", ours: googleError,
			failure: []byte(`data: {"error":{"code":503,"message":"The model is overloaded.","status":"UNAVAILABLE"}}` + "\n\n")},
		{failureWire: failureWire{"Google Interactions", googleSurfaceFor("google", "interaction.create"), vertexBase + "/interactions", `{"model":"model-a","input":"hi","stream":true,"store":false}`},
			file: "google/vertex-interactions.sse", final: "interaction.completed", ours: interactionsError,
			failure: []byte("event: error\n" + `data: {"error":{"code":"service_unavailable","message":"try later"},"event_type":"error"}` + "\n\n")},
		{failureWire: wireNamed(t, "OpenAI Chat"), file: "openai/chat.sse", final: `"finish_reason":"stop"`, ours: openAIError,
			failure: []byte(`data: {"error":{"message":"The server had an error.","type":"server_error","param":null,"code":null}}` + "\n\n")},
		{failureWire: wireNamed(t, "OpenAI Responses"), file: "openai/responses.sse", final: "response.completed", ours: responsesError,
			failure: []byte(`data: {"type":"error","code":"ERR_SOMETHING","message":"Something went wrong","param":null,"sequence_number":1}` + "\n\n")},
		{failureWire: wireNamed(t, "Anthropic"), file: "anthropic/messages.sse", final: "message_delta", ours: messagesError, failure: overloaded},
		{failureWire: failureWire{"Anthropic on Vertex", callVertexClaudeS.surface, callVertexClaudeS.path, callVertexClaudeS.body},
			file: "google/vertex-claude-streamrawpredict.sse", final: "message_delta", ours: messagesError, failure: overloaded},
		{failureWire: wireNamed(t, "Bedrock"), media: eventStreamMedia, file: "anthropic/bedrock-converse-stream.jsonl", final: "messageStop", ours: bedrockError, failure: throttled},
		{failureWire: failureWire{"Anthropic on Bedrock", callInvokeS.surface, callInvokeS.path, callInvokeS.body},
			media: eventStreamMedia, file: "anthropic/bedrock-invoke-stream.jsonl", final: "message_stop", ours: bedrockError, failure: throttled},
		{failureWire: failureWire{"images", providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIImages, []string{"m"}, "openai.v1.images-generations"), "/v1/images/generations", `{"model":"m","prompt":"x","stream":true}`},
			file: "openai/images.sse", final: "image_generation.completed", ours: openAIError, uninspected: true,
			failure: []byte("event: error\n" + `data: {"type":"error","error":{"type":"image_generation_server_error","message":"failed"}}` + "\n\n")},
	}
	for i := range streams {
		stream := &streams[i]
		stream.media = cmp.Or(stream.media, sseMedia)
		stream.shown, stream.end = fixtureEvents(t, stream.file, stream.final)
	}
	return streams
}

// streamNamed returns the stream with the name from wireStreams.
func streamNamed(t *testing.T, name string) wireStream {
	t.Helper()
	streams := wireStreams(t)
	i := slices.IndexFunc(streams, func(stream wireStream) bool { return stream.name == name })
	if i < 0 {
		t.Fatalf("there is no stream %q", name)
	}
	return streams[i]
}

var messageText = regexp.MustCompile(`"message":"[^"]*"`)

// wantErrorEvent checks the last event of a broken stream against the form that its
// wire has for an error.
func wantErrorEvent(t *testing.T, stream wireStream, last []byte, status int, code string) {
	t.Helper()
	got, message := string(last), string(last)
	if stream.media == eventStreamMedia {
		event, err := readEventMessage(bufio.NewReader(bytes.NewReader(last)))
		if err != nil || len(event.raw) != len(last) || len(event.payload) != 0 {
			t.Fatalf("no error frame: %v %q", err, last)
		}
		got, message = event.headers[":message-type"]+" "+event.headers[":error-code"], event.headers[":error-message"]
	} else {
		got = messageText.ReplaceAllString(got, `"message":""`)
	}
	want := strings.NewReplacer("CODE", code, `"code":"code"`, `"code":"`+strings.ToLower(code)+`"`).Replace(stream.ours)
	if status == http.StatusGatewayTimeout {
		want = strings.NewReplacer(`"code":502`, `"code":504`, `"UNAVAILABLE"`, `"DEADLINE_EXCEEDED"`).Replace(want)
	}
	if got != want {
		t.Errorf("the stream ends with %q, want %q", got, want)
	}
	if !strings.Contains(message, "a retry can run and be billed twice") {
		t.Errorf("the error does not warn of a repeat: %q", message)
	}
}

// serveOver runs the gateway in a real server, because only there can a caller see
// a broken transfer.
func serveOver(t *testing.T, handler http.Handler, http2 bool) *httptest.Server {
	t.Helper()
	front := httptest.NewUnstartedServer(handler)
	front.EnableHTTP2 = http2
	front.StartTLS()
	t.Cleanup(front.Close)
	return front
}

// A caller must be able to tell a broken stream from a finished one, whether it reads
// the events, the transfer or both.
func TestBrokenStreamEndsWithEventAndAbort(t *testing.T) {
	aborted := func(http.ResponseWriter, wireStream) { panic(http.ErrAbortHandler) }
	nothing := func(http.ResponseWriter, wireStream) {}
	for _, ending := range []struct {
		name   string
		send   func(http.ResponseWriter, wireStream)
		limit  bool // the time limit of the call runs out
		kind   string
		status int
		code   string // empty if the provider's own words end the stream
	}{
		{name: "complete", send: func(w http.ResponseWriter, s wireStream) { _, _ = w.Write(bytes.Join(s.end, nil)) }},
		{name: "provider error", send: func(w http.ResponseWriter, s wireStream) { _, _ = w.Write(s.failure) }, kind: "provider_error"},
		{name: "early end", send: nothing, kind: "incomplete", status: 502, code: "UPSTREAM_RESPONSE_INCOMPLETE"},
		{name: "dropped connection", send: aborted, kind: "incomplete", status: 502, code: "UPSTREAM_RESPONSE_INCOMPLETE"},
		{name: "cut last frame", send: func(w http.ResponseWriter, s wireStream) {
			whole := bytes.Join(s.end, nil)
			_, _ = w.Write(whole[:len(whole)-3])
		}, kind: "incomplete", status: 502, code: "UPSTREAM_RESPONSE_INCOMPLETE"},
		{name: "time limit", limit: true, kind: "timeout", status: 504, code: "UPSTREAM_TIMEOUT"},
	} {
		for _, stream := range wireStreams(t) {
			for _, http2 := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/HTTP2 %t", ending.name, stream.name, http2), func(t *testing.T) {
					read, limit := make(chan struct{}), make(chan func(), 1)
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						_, _ = io.Copy(io.Discard, r.Body)
						w.Header().Set("Content-Type", stream.media)
						_, _ = w.Write(stream.shown)
						w.(http.Flusher).Flush()
						if ending.limit {
							<-r.Context().Done()
							return
						}
						select {
						case <-read:
							ending.send(w, stream)
						case <-r.Context().Done():
						}
					}))
					defer upstream.Close()
					lease := &modelLease{}
					g, failures := failureGateway(t, stream.surface(upstream.URL), lease, nil)
					front := serveOver(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						ctx, pass := wait.Deadline(r.Context())
						limit <- pass
						g.ServeHTTP(w, r.WithContext(ctx))
					}), http2)

					response, err := front.Client().Post(front.URL+stream.path, "application/json", strings.NewReader(stream.body))
					if err != nil {
						t.Fatal(err)
					}
					defer response.Body.Close()
					if response.StatusCode != 200 || response.Header.Get("Content-Type") != stream.media || response.ProtoMajor == 2 != http2 {
						t.Fatalf("answered with %s %d %v", response.Proto, response.StatusCode, response.Header)
					}
					if stream.media == sseMedia && (response.Header.Get("X-Accel-Buffering") != "no" || response.Header.Get("Cache-Control") == "") {
						t.Errorf("a proxy may buffer the events: %v", response.Header)
					}
					// Only the end of the answer waits for the lease.
					shown := make([]byte, len(stream.shown))
					if _, err = io.ReadFull(response.Body, shown); err != nil || !bytes.Equal(shown, stream.shown) {
						t.Fatalf("read %q, %v", shown, err)
					}
					close(read)
					if ending.limit {
						(<-limit)()
					}
					last, err := io.ReadAll(response.Body)
					if ending.kind == "" {
						if err != nil || !bytes.Equal(last, bytes.Join(stream.end, nil)) || len(*failures) != 0 || !lease.isSettled() {
							t.Fatalf("a whole stream ended with %q, %v; reported %+v, settled as %+v", last, err, *failures, lease.results)
						}
						return
					}
					if err == nil {
						t.Error("the transfer ended like that of a whole answer")
					}
					if ending.code == "" {
						if !bytes.Equal(last, stream.failure) {
							t.Errorf("the stream ends with %q, want the provider's %q", last, stream.failure)
						}
					} else {
						wantErrorEvent(t, stream, last, ending.status, ending.code)
					}
					if len(*failures) != 1 || (*failures)[0].Kind != ending.kind || (*failures)[0].Status != 200 || (*failures)[0].AttemptID != "attempt-1" || (*failures)[0].Err == nil {
						t.Errorf("reported %+v", *failures)
					}
					// Nothing follows the provider's own error, so the answer is complete with it.
					if len(lease.results) != 1 || lease.results[0].Err == nil || lease.results[0].Terminal || lease.results[0].ResponseComplete != (ending.kind == "provider_error") {
						t.Errorf("settled as %+v", lease.results)
					}
					// Only the time limit ends a call that the provider may still work on.
					if lease.results[0].EndedByUpstream() == ending.limit {
						t.Errorf("the lease does not learn who ended the call: %+v", lease.results)
					}
				})
			}
		}
	}
}

// eventEnds returns where each event of a stream ends.
func eventEnds(t *testing.T, media string, stream []byte) (ends []int) {
	t.Helper()
	frames := bufio.NewReader(bytes.NewReader(stream))
	for end := 0; end < len(stream); ends = append(ends, end) {
		if media == sseMedia {
			end += bytes.Index(stream[end:], []byte("\n\n")) + 2
			continue
		}
		event, err := readEventMessage(frames)
		if err != nil {
			t.Fatal(err)
		}
		end += len(event.raw)
	}
	return ends
}

// Wherever a stream breaks, its caller gets only whole events of the provider and is
// told that the answer is not complete. The books say the same.
func TestStreamCutAnywhere(t *testing.T) {
	for _, stream := range wireStreams(t) {
		whole, start := stream.whole(), 0
		ends := eventEnds(t, stream.media, whole)
		for _, end := range ends {
			for _, cut := range []int{start, start + 1, (start + end) / 2, end - 1} {
				for _, dropped := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%d of %d/dropped %t", stream.name, cut, len(whole), dropped), func(t *testing.T) {
						upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							_, _ = io.Copy(io.Discard, r.Body)
							w.Header().Set("Content-Type", stream.media)
							_, _ = w.Write(whole[:cut])
							w.(http.Flusher).Flush()
							if dropped {
								panic(http.ErrAbortHandler)
							}
						}))
						defer upstream.Close()
						lease := &modelLease{}
						g, _ := failureGateway(t, stream.surface(upstream.URL), lease, nil)
						front := serveOver(t, g, false)
						response, err := front.Client().Post(front.URL+stream.path, "application/json", strings.NewReader(stream.body))
						if err != nil {
							t.Fatal(err)
						}
						defer response.Body.Close()
						got, err := io.ReadAll(response.Body)
						told := response.StatusCode != 200 || err != nil
						if !told && cut < len(stream.shown)+len(stream.end[0]) {
							t.Errorf("nobody can see that the answer broke off: %q", got)
						}
						if len(lease.results) != 1 || lease.results[0].ResponseComplete == told {
							t.Errorf("the caller was told: %t; the call was settled as %+v", told, lease.results)
						}
						if response.StatusCode != 200 {
							return
						}
						given := 0
						for _, end := range ends {
							if end <= cut && bytes.HasPrefix(got, whole[:end]) {
								given = end
							}
						}
						if rest := got[given:]; told {
							wantErrorEvent(t, stream, rest, 502, "UPSTREAM_RESPONSE_INCOMPLETE")
						} else if len(rest) != 0 {
							t.Errorf("the provider did not send %q", rest)
						}
					})
				}
			}
			start = end
		}
	}
}

// Until its first byte is out, a broken stream is refused with a status. For a stream
// that is inspected first, that is all of it.
func TestBrokenStreamBeforeFirstByteHasStatus(t *testing.T) {
	for _, stream := range wireStreams(t) {
		for _, test := range []struct {
			name              string
			sent              []byte
			dropped           bool
			leased, inspected bool
			bound             int // of the body, if it matters
			settled           bool
			kind, code        string
		}{
			{name: "provider error", sent: stream.failure, leased: true, kind: "provider_error", code: "UPSTREAM_STREAM_ERROR"},
			{name: "early end", leased: true, kind: "incomplete", code: "UPSTREAM_RESPONSE_INCOMPLETE"},
			{name: "dropped connection", dropped: true, leased: true, kind: "incomplete", code: "UPSTREAM_RESPONSE_INCOMPLETE"},
			{name: "dropped connection, no lease", dropped: true, kind: "incomplete", code: "UPSTREAM_RESPONSE_INCOMPLETE"},
			{name: "inspected provider error", sent: slices.Concat(stream.shown, stream.failure), leased: true, inspected: true, kind: "provider_error", code: "UPSTREAM_STREAM_ERROR"},
			{name: "inspected early end", sent: stream.shown, leased: true, inspected: true, kind: "incomplete", code: "UPSTREAM_RESPONSE_INCOMPLETE"},
			{name: "inspected dropped connection, no lease", sent: stream.shown, dropped: true, inspected: true, kind: "incomplete", code: "UPSTREAM_RESPONSE_INCOMPLETE"},
			{name: "inspected over the bound", sent: stream.whole(), bound: len(stream.shown) - 1, leased: true, inspected: true, kind: "unacknowledged", code: "UPSTREAM_RESPONSE_TOO_LARGE"},
			{name: "inspected over the bound at its end", sent: stream.whole(), bound: len(stream.whole()) - 1, leased: true, inspected: true, settled: true, kind: "unacknowledged", code: "UPSTREAM_RESPONSE_TOO_LARGE"},
			{name: "inspected over the bound, no lease", sent: stream.whole(), bound: len(stream.whole()) - 1, inspected: true, kind: "unacknowledged", code: "UPSTREAM_RESPONSE_TOO_LARGE"},
		} {
			if test.inspected && stream.uninspected {
				continue
			}
			t.Run(stream.name+"/"+test.name, func(t *testing.T) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					w.Header().Set("Content-Type", stream.media)
					_, _ = w.Write(test.sent)
					w.(http.Flusher).Flush()
					if test.dropped {
						panic(http.ErrAbortHandler)
					}
				}))
				defer upstream.Close()
				var lease *modelLease
				if test.leased {
					lease = &modelLease{}
				}
				g, failures := failureGateway(t, stream.surface(upstream.URL), lease, func(o *Options) {
					o.AbortResponse = func() { t.Error("a refusal with a status broke the connection") }
					if test.inspected {
						o.Hooks = wholeResponseHooks{}
					}
					if test.bound > 0 {
						o.MaxBodyBytes = int64(test.bound)
					}
				})
				w := providerServe(g, "POST", stream.path, stream.body, nil)
				wantRefusal(t, w, 502, test.code, "false")
				if len(*failures) != 1 || (*failures)[0].Kind != test.kind || (*failures)[0].Status != 200 {
					t.Errorf("reported %+v", *failures)
				}
				if lease != nil && (len(lease.results) != 1 || (lease.results[0].Err == nil) != test.settled || lease.results[0].Terminal != test.settled) {
					t.Errorf("settled as %+v", lease.results)
				}
			})
		}
	}
}

func TestInspectedStreamIsDeliveredWhole(t *testing.T) {
	for _, stream := range wireStreams(t) {
		if stream.uninspected {
			continue
		}
		t.Run(stream.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", stream.media)
				_, _ = w.Write(stream.whole())
			}))
			defer upstream.Close()
			lease := &modelLease{}
			g, failures := failureGateway(t, stream.surface(upstream.URL), lease, func(o *Options) { o.Hooks = wholeResponseHooks{} })
			w := providerServe(g, "POST", stream.path, stream.body, nil)
			if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), stream.whole()) || w.Header().Get("Content-Type") != stream.media || !lease.isSettled() || len(*failures) != 0 {
				t.Fatalf("got %d %v %q, settled as %+v, reported %+v", w.Code, w.Header(), w.Body, lease.results, *failures)
			}
			if stream.media == sseMedia && w.Header().Get("X-Accel-Buffering") != "no" {
				t.Errorf("a proxy may buffer the events: %v", w.Header())
			}
		})
	}
}

// readingHooks keep what the response hooks are given.
type readingHooks struct {
	wholeResponseHooks
	given *string
}

func (h readingHooks) Response(_ context.Context, _ HookExchange, _ string, body []byte) ([]byte, error) {
	*h.given = string(body)
	return body, nil
}

// Some surfaces of Google wrap an answer in an envelope, which a caller on Google's
// public wire does not get. The hooks read the answer before that, as it was sent.
func TestHooksReadTheEnvelope(t *testing.T) {
	const answer = `{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"candidatesTokenCount":2,"promptTokenCount":3,"totalTokenCount":5}}`
	const wrapped = `{"response":` + answer + `}`
	for _, call := range []struct{ name, method, media, sent, want string }{
		{"JSON", "generateContent", "application/json", wrapped, answer},
		{"stream", "streamGenerateContent?alt=sse", sseMedia, "data: " + wrapped + "\n\n", "data: " + answer + "\n\n"},
	} {
		t.Run(call.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", call.media)
				_, _ = io.WriteString(w, call.sent)
			}))
			defer upstream.Close()
			given := ""
			g, _ := failureGateway(t, Surface{
				ID: "native", Protocol: ProtocolCloudCodePA, Origin: upstream.URL, APIVersion: "v1internal", Project: "project",
				Models: []string{"model-a"}, Operations: CloudCodePAOperations(), CloudCodePA: &CloudCodePAConfig{ClientUserAgent: "client/1.0"},
			}, &modelLease{}, func(o *Options) { o.Hooks = readingHooks{given: &given} })
			r := httptest.NewRequest("POST", "/v1internal:"+call.method, strings.NewReader(`{"model":"model-a","request":{"contents":[]}}`))
			w := httptest.NewRecorder()
			g.ServeHTTP(w, r.WithContext(WithUnwrapCloudCodePAResponse(r.Context())))
			if w.Code != 200 || given != call.sent || w.Body.String() != call.want {
				t.Fatalf("hooks read %q, caller got %d %q", given, w.Code, w.Body)
			}
		})
	}
}

// leavingWriter belongs to a caller that leaves at the first byte. Without noticed the
// server does not know it yet, and only the write fails.
type leavingWriter struct {
	*httptest.ResponseRecorder
	noticed func()
}

var errCallerLeft = errors.New("broken pipe")

func (w leavingWriter) Write(data []byte) (int, error) {
	if w.noticed == nil {
		return 0, errCallerLeft
	}
	w.noticed()
	return w.ResponseRecorder.Write(data)
}

// A caller that leaves before its answer has ended gets nothing more, and the upstream
// did not fail. The transfer breaks all the same as long as it can still be read: the
// server also cancels the call of a caller that closed only its sending side. One that has
// every byte got a whole answer.
func TestCallerLeavesDuringTheStream(t *testing.T) {
	audio := wireStream{failureWire: wireNamed(t, "speech"), media: "audio/mpeg", shown: []byte("ID3 sound")}
	result := []byte(`{"custom_id":"a","result":{"type":"canceled"}}` + "\n")
	results := wireStream{media: "application/x-jsonl", shown: bytes.Repeat(result, 2), end: [][]byte{result}, failureWire: failureWire{
		"batch results", providerSurfaceFor(Provider{ID: ProviderAnthropic, AnthropicVersion: "2023-06-01"}, ProtocolAnthropicBatches, []string{"m"}, "anthropic.message-batches-results"),
		"/v1/messages/batches/msgbatch_1/results", "",
	}}
	for _, stream := range append(wireStreams(t), audio, results) {
		for _, leased := range []bool{false, true} {
			for _, leaving := range []struct {
				name           string
				noticed, ended bool
			}{{name: "write fails"}, {name: "in the middle", noticed: true}, {name: "at the end", noticed: true, ended: true}} {
				t.Run(fmt.Sprintf("%s/lease %t/%s", stream.name, leased, leaving.name), func(t *testing.T) {
					ctx, leave := context.WithCancel(t.Context())
					defer leave()
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", stream.media)
						if leaving.ended {
							_, _ = w.Write(stream.whole())
							return
						}
						_, _ = w.Write(stream.shown)
						w.(http.Flusher).Flush()
						<-r.Context().Done()
					}))
					defer upstream.Close()
					var lease *modelLease
					if leased {
						lease = &modelLease{}
					}
					broken := false
					g, failures := failureGateway(t, stream.surface(upstream.URL), lease, func(o *Options) {
						o.AbortResponse = func() { broken = true }
						if err := o.Ownership.Bind(ctx, Owner{"tenant", "alice", "native"}, Resource{providerBatchResource, "msgbatch_1"}); err != nil {
							t.Fatal(err)
						}
					})
					method := "POST"
					if stream.body == "" {
						method = "GET"
					}
					r := httptest.NewRequestWithContext(ctx, method, stream.path, strings.NewReader(stream.body))
					r.Header.Set("Content-Type", "application/json")
					w, cause := leavingWriter{ResponseRecorder: httptest.NewRecorder()}, errCallerLeft
					if leaving.noticed {
						w.noticed, cause = leave, context.Canceled
					}
					g.ServeHTTP(w, r)
					whole := leaving.ended && stream.name == audio.name // a sound has no usage to wait for
					if whole {
						cause = nil
					}
					if (w.Body.Len() != 0) != leaving.noticed || !bytes.HasPrefix(stream.whole(), w.Body.Bytes()) || broken != (leaving.noticed && !whole) || len(*failures) != 0 {
						t.Fatalf("wrote %q, broken off: %t, reported %+v", w.Body, broken, *failures)
					}
					if leased && (len(lease.results) != 1 || !errors.Is(lease.results[0].Err, cause)) {
						t.Fatalf("settled as %+v", lease.results)
					}
				})
			}
		}
	}
}

// Audio, files and batch results have no form for an error, so only the broken
// transfer tells that they are not whole.
func TestRawBodyCutAborts(t *testing.T) {
	const results = `{"custom_id":"a","result":{"type":"canceled"}}` + "\n"
	speech := wireNamed(t, "speech")
	for _, raw := range []struct {
		name, method, path, body, media string
		surface                         func(string) Surface
		sent                            string // before the connection breaks
		delivered                       string
		leases                          []bool
	}{
		{"audio", "POST", speech.path, speech.body, "audio/mpeg", speech.surface, "ID3 sound", "ID3 sound", []bool{false, true}},
		{"file", "GET", "/v1/files/file-1/content", "", "application/octet-stream",
			providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIBatches, []string{"m"}, "openai.v1.files-content"), "some bytes", "some bytes", []bool{false, true}},
		// The last whole line waits for the end, and the cut one is no result.
		{"batch results", "GET", "/v1/messages/batches/msgbatch_1/results", "", "application/x-jsonl",
			providerSurfaceFor(Provider{ID: ProviderAnthropic, AnthropicVersion: "2023-06-01"}, ProtocolAnthropicBatches, []string{"m"}, "anthropic.message-batches-results"),
			results + results + results[:9], results, []bool{false, true}},
		// Under a lease a prediction is read as a whole first.
		{"custom prediction", "POST", fmt.Sprintf(vertexModel, "acme", "rawPredict"), `{"x":1}`, "text/csv", googleSurfaceFor("acme", "models.rawPredict"), "1,2\n3,", "1,2\n3,", []bool{false}},
	} {
		for _, leased := range raw.leases {
			for _, http2 := range []bool{false, true} {
				for _, ending := range []struct {
					name       string
					empty, cut bool
				}{{name: "complete"}, {name: "empty", empty: true}, {name: "cut", cut: true}, {name: "cut before the first byte", empty: true, cut: true}} {
					t.Run(fmt.Sprintf("%s/lease %t/HTTP2 %t/%s", raw.name, leased, http2, ending.name), func(t *testing.T) {
						sent := raw.sent
						if ending.empty {
							sent = ""
						}
						upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
							w.Header().Set("Content-Type", raw.media)
							_, _ = io.WriteString(w, sent)
							w.(http.Flusher).Flush()
							if ending.cut {
								panic(http.ErrAbortHandler)
							}
						}))
						defer upstream.Close()
						var lease *modelLease
						if leased {
							lease = &modelLease{}
						}
						g, failures := failureGateway(t, raw.surface(upstream.URL), lease, func(o *Options) {
							for _, resource := range []Resource{{openAIBatchFileResource, "file-1"}, {providerBatchResource, "msgbatch_1"}} {
								if err := o.Ownership.Bind(context.Background(), Owner{"tenant", "alice", "native"}, resource); err != nil {
									t.Fatal(err)
								}
							}
						})
						front := serveOver(t, g, http2)
						request, err := http.NewRequestWithContext(t.Context(), raw.method, front.URL+raw.path, strings.NewReader(raw.body))
						if err != nil {
							t.Fatal(err)
						}
						request.Header.Set("Content-Type", "application/json")
						response, err := front.Client().Do(request)
						if err != nil {
							t.Fatal(err)
						}
						defer response.Body.Close()
						body, err := io.ReadAll(response.Body)
						switch {
						case !ending.cut:
							if response.StatusCode != 200 || response.Header.Get("Content-Type") != raw.media || string(body) != sent || err != nil {
								t.Fatalf("got %d %v %q, %v", response.StatusCode, response.Header, body, err)
							}
							if leased && (len(lease.results) != 1 || !lease.results[0].ResponseComplete || lease.results[0].Err != nil) {
								t.Fatalf("settled as %+v", lease.results)
							}
							return
						case !ending.empty:
							if response.StatusCode != 200 || string(body) != raw.delivered || err == nil {
								t.Errorf("got %d %q, %v", response.StatusCode, body, err)
							}
						default:
							if response.StatusCode != 502 || response.Header.Get(errorcode.Header) != "UPSTREAM_RESPONSE_INCOMPLETE" || err != nil {
								t.Errorf("got %d %v %q, %v", response.StatusCode, response.Header, body, err)
							}
						}
						if len(*failures) != 1 || (*failures)[0].Kind != "incomplete" {
							t.Errorf("reported %+v", *failures)
						}
						if leased && (len(lease.results) != 1 || lease.results[0].ResponseComplete || lease.results[0].Err == nil) {
							t.Errorf("settled as %+v", lease.results)
						}
					})
				}
			}
		}
	}
}

// limitedBody is an answer that runs into the time limit of its call after its data. By then
// net/http has closed the connection, and its reader gets the error of the limit, or a
// normal end from an upstream that noticed.
type limitedBody struct {
	io.Reader
	limit func() // returns once the limit of the call has passed
	end   error
}

func (limitedBody) Close() error { return nil }

func (b limitedBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		b.limit()
		err = b.end
	}
	return n, err
}

// A stream that the time limit cuts must not end like a complete one. One that has sent its
// last event is complete, even if the upstream keeps the connection open after it.
func TestTimeLimitEndsStream(t *testing.T) {
	for _, stream := range wireStreams(t) {
		for _, leased := range []bool{false, true} {
			for _, end := range []error{io.EOF, context.DeadlineExceeded} {
				for _, whole := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/lease %t/%v/whole %t", stream.name, leased, end, whole), func(t *testing.T) {
						sent := stream.shown
						if whole {
							sent = stream.whole()
						}
						ctx, pass := wait.Deadline(t.Context())
						var lease *modelLease
						if leased {
							lease = &modelLease{}
						}
						aborts := 0
						g, failures := failureGateway(t, stream.surface("http://127.0.0.1"), lease, func(o *Options) {
							o.AbortResponse = func() { aborts++ }
							o.Observe = func(context.Context, Owner, UsageObservation) {}
							o.HTTPClient = &http.Client{Transport: modelRoundTrip(func(r *http.Request) (*http.Response, error) {
								limit := func() { pass(); <-r.Context().Done() }
								return &http.Response{
									StatusCode: 200, ProtoMajor: 1, ContentLength: -1, Header: http.Header{"Content-Type": {stream.media}},
									Body: limitedBody{bytes.NewReader(sent), limit, end},
								}, nil
							})}
						})
						r := httptest.NewRequestWithContext(ctx, "POST", stream.path, strings.NewReader(stream.body))
						r.Header.Set("Content-Type", "application/json")
						w := httptest.NewRecorder()
						g.ServeHTTP(w, r)
						last, shown := bytes.CutPrefix(w.Body.Bytes(), sent)
						if w.Code != 200 || !shown {
							t.Fatalf("got %d %q", w.Code, w.Body)
						}
						if whole {
							if len(last) != 0 || aborts != 0 || len(*failures) != 0 || leased && !lease.isSettled() {
								t.Errorf("a whole stream ended with %q, %d aborts, reported %+v", last, aborts, *failures)
							}
							return
						}
						wantErrorEvent(t, stream, last, 504, "UPSTREAM_TIMEOUT")
						if aborts != 1 || len(*failures) != 1 || (*failures)[0].Kind != "timeout" {
							t.Errorf("%d aborts, reported %+v", aborts, *failures)
						}
						if leased && (len(lease.results) != 1 || lease.results[0].ResponseComplete || lease.results[0].Err == nil) {
							t.Errorf("settled as %+v", lease.results)
						}
					})
				}
			}
		}
	}
}

// A body that has been delivered to its last byte is whole, whatever becomes of its
// settlement: breaking the transfer would only make the caller pay again.
func TestDeliveredRawBodySurvivesItsSettlement(t *testing.T) {
	speech := wireNamed(t, "speech")
	for _, sound := range []string{"ID3 sound", ""} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "audio/mpeg")
			_, _ = io.WriteString(w, sound)
		}))
		defer upstream.Close()
		lease := &modelLease{errorFinish: &execution.StatusError{Status: 503, Code: "QUOTA_UNKNOWN_UNACKNOWLEDGED", Message: "not recorded"}}
		g, _ := failureGateway(t, speech.surface(upstream.URL), nil, func(o *Options) {
			o.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) { return lease, nil })
			o.AbortResponse = func() { t.Error("broke a transfer that was complete") }
		})
		w := providerServe(g, "POST", speech.path, speech.body, nil)
		if sound == "" {
			wantRefusal(t, w, 503, "QUOTA_UNKNOWN_UNACKNOWLEDGED", "false")
		} else if w.Code != 200 || w.Body.String() != sound {
			t.Fatalf("got %d %q", w.Code, w.Body)
		}
	}
}

// Without a lease nobody waits for the last event, and a server that nobody meters may
// never send one. The relay hands on what it gets, and ends as it ended.
func TestAdvisoryCleanEndStaysClean(t *testing.T) {
	for _, stream := range wireStreams(t) {
		// An event that cannot be read can still name a resource of its caller.
		creates := stream.name == "Google Interactions" || stream.name == "OpenAI Responses"
		for _, test := range []struct {
			name string
			sent []byte
			skip bool
		}{
			{"complete", stream.whole(), false},
			{"early end", stream.shown, false},
			{"cut last frame", stream.whole()[:len(stream.whole())-3], creates || stream.media != sseMedia},
			{"data after the end", append(stream.whole(), stream.shown...), false},
			{"malformed event", append(slices.Clone(stream.shown), "data: {\n\n"...), creates || stream.media != sseMedia},
			{"empty", nil, false},
		} {
			if test.skip {
				continue
			}
			for _, observed := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/observed %t", stream.name, test.name, observed), func(t *testing.T) {
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", stream.media)
						_, _ = w.Write(test.sent)
					}))
					defer upstream.Close()
					final, missing := 0, 0
					g, failures := failureGateway(t, stream.surface(upstream.URL), nil, func(o *Options) {
						o.AbortResponse = func() { t.Error("broke a transfer that ended normally") }
						if observed {
							o.Observe = func(_ context.Context, _ Owner, usage UsageObservation) {
								if usage.Terminal {
									final++
								}
							}
							o.NoteError = func(context.Context, string) { missing++ }
						}
					})
					w := providerServe(g, "POST", stream.path, stream.body, nil)
					if w.Code != 200 || w.Header().Get("Content-Type") != stream.media || !bytes.Equal(w.Body.Bytes(), test.sent) || len(*failures) != 0 {
						t.Fatalf("got %d %v %q, reported %+v", w.Code, w.Header(), w.Body, *failures)
					}
					// Only a stream that ended as its protocol says has final usage. For an
					// unfinished one nobody says that its usage is missing. More data after
					// the last event of Responses is not noticed.
					ended := test.name == "complete" || test.name == "data after the end" && stream.name == "OpenAI Responses"
					if observed && (final == 1) != ended || missing != 0 {
						t.Errorf("%d reports of final usage, %d of missing usage", final, missing)
					}
				})
			}
		}
	}
}

// What the gateway itself sees go wrong ends the stream of an unmetered caller as well.
func TestAdvisoryStreamEndsExplicitly(t *testing.T) {
	const bound = 4096
	long := bytes.Repeat([]byte("x"), 2*bound)
	for _, stream := range wireStreams(t) {
		for _, test := range []struct {
			name       string
			sent       []byte
			dropped    bool
			kind, code string
		}{
			{"dropped connection", nil, true, "incomplete", "UPSTREAM_RESPONSE_INCOMPLETE"},
			{"dropped in a frame", stream.end[0][:len(stream.end[0])-3], true, "incomplete", "UPSTREAM_RESPONSE_INCOMPLETE"},
			{"frame bound", append([]byte("data: "), long...), false, "unacknowledged", "UPSTREAM_RESPONSE_TOO_LARGE"},
			{"cut message", stream.end[0][:len(stream.end[0])-3], false, "incomplete", "UPSTREAM_RESPONSE_INCOMPLETE"},
			{"provider error", stream.failure, false, "provider_error", ""},
			{"provider error and dropped", stream.failure, true, "provider_error", "UPSTREAM_RESPONSE_INCOMPLETE"},
		} {
			binary := stream.media == eventStreamMedia
			if test.name == "frame bound" && binary || test.name == "cut message" && !binary {
				continue // a cut SSE frame is relayed, a cut binary message is not
			}
			t.Run(stream.name+"/"+test.name, func(t *testing.T) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", stream.media)
					_, _ = w.Write(append(slices.Clone(stream.shown), test.sent...))
					w.(http.Flusher).Flush()
					if test.dropped {
						panic(http.ErrAbortHandler)
					}
				}))
				defer upstream.Close()
				s := stream.surface(upstream.URL)
				s.Limits = &SurfaceLimits{MaxSSEFrameBytes: bound}
				aborts := 0
				g, failures := failureGateway(t, s, nil, func(o *Options) { o.AbortResponse = func() { aborts++ } })
				w := providerServe(g, "POST", stream.path, stream.body, nil)
				last, shown := bytes.CutPrefix(w.Body.Bytes(), stream.shown)
				if w.Code != 200 || !shown {
					t.Fatalf("got %d %q", w.Code, w.Body)
				}
				if test.kind == "provider_error" {
					var said bool
					if last, said = bytes.CutPrefix(last, stream.failure); !said {
						t.Fatalf("the provider's error is missing: %q", last)
					}
				}
				if test.code == "" {
					if len(last) != 0 || aborts != 0 {
						t.Errorf("ended with %q, %d aborts", last, aborts)
					}
				} else {
					wantErrorEvent(t, stream, last, 502, test.code)
					if aborts != 1 {
						t.Errorf("%d aborts", aborts)
					}
				}
				if len(*failures) != 1 || (*failures)[0].Kind != test.kind {
					t.Errorf("reported %+v", *failures)
				}
			})
		}
	}
}

// The code of the provider's error reaches the log and the callers of a bridge. Text in
// its place could quote the prompt.
func TestStreamErrorCode(t *testing.T) {
	for _, test := range []struct{ event, code string }{
		{`{"error":{"code":503,"status":"UNAVAILABLE","details":[{"reason":"MODEL_OVERLOADED"}]}}`, "MODEL_OVERLOADED"},
		{`{"error":{"code":503,"status":"UNAVAILABLE"}}`, "UNAVAILABLE"},
		{`{"error":{"code":"context_length_exceeded","type":"invalid_request_error"}}`, "context_length_exceeded"},
		{`{"type":"error","error":{"type":"overloaded_error"}}`, "overloaded_error"},
		{`{"type":"error","code":"ERR_SOMETHING"}`, "ERR_SOMETHING"},
		{`{"error":{"code":"cannot answer \"my prompt\"","type":"server_error"}}`, "server_error"},
		{`{"error":{"code":"cannot answer \"my prompt\""}}`, ""},
		{`{"error":{"code":"` + strings.Repeat("a", 65) + `"}}`, ""},
		{`{"error":"cannot answer \"my prompt\""}`, ""},
		{`cannot answer "my prompt"`, ""},
	} {
		if code := StreamErrorCode([]byte(test.event)); code != test.code {
			t.Errorf("%s has the code %q, want %q", test.event, code, test.code)
		}
	}
}

// boundNothing is a resource store that is down.
type boundNothing struct{ *memoryOwnership }

func (boundNothing) Bind(context.Context, Owner, Resource) error { return errors.New("store down") }

func (boundNothing) BindFile(context.Context, Owner, Resource, []string) error {
	return errors.New("store down")
}

// A stream that names a resource its caller does not own yet must stop, and say so.
func TestOwnershipFailureEndsStreamExplicitly(t *testing.T) {
	const heartbeat = ": waiting\n\n"
	for _, stream := range []wireStream{streamNamed(t, "Google Interactions"), streamNamed(t, "OpenAI Responses")} {
		for _, first := range []string{"", heartbeat} {
			for _, leased := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/after %q/lease %t", stream.name, first, leased), func(t *testing.T) {
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", stream.media)
						_, _ = io.WriteString(w, first+string(stream.whole()))
					}))
					defer upstream.Close()
					var lease *modelLease
					code := "OWNERSHIP_UNAVAILABLE"
					if leased {
						lease, code = &modelLease{}, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"
					}
					aborts := 0
					g, failures := failureGateway(t, stream.surface(upstream.URL), lease, func(o *Options) {
						o.Ownership = boundNothing{newOwnership()}
						o.AbortResponse = func() { aborts++ }
					})
					w := providerServe(g, "POST", stream.path, stream.body, nil)
					if first == "" {
						wantRefusal(t, w, 502, code, "false")
					} else {
						last, _ := bytes.CutPrefix(w.Body.Bytes(), []byte(first))
						wantErrorEvent(t, stream, last, 502, code)
					}
					if want := len(first) / len(heartbeat); aborts != want {
						t.Errorf("%d aborts, want %d", aborts, want)
					}
					if len(*failures) != 1 || (*failures)[0].Kind != "unacknowledged" {
						t.Errorf("reported %+v", *failures)
					}
				})
			}
		}
	}
}

// savedNothing is a batch store that is down.
type savedNothing struct{ BatchStore }

func (savedNothing) SaveBatch(context.Context, BatchRecord, uint64) (uint64, error) {
	return 0, errors.New("store down")
}

// An answer that names a resource needs a record of who owns it, and one about a batch
// a record of its state. Without the record the caller gets a refusal and not the
// answer, although the provider has done the work.
func TestAnswerIsWithheldWithoutItsRecord(t *testing.T) {
	owner := Owner{"tenant", "alice", "native"}
	unowned := func(o *Options) { o.Ownership = boundNothing{o.Ownership.(*memoryOwnership)} }
	unsaved := func(o *Options) { o.Batches = savedNothing{o.Batches} }
	batches := func(id string) func(string) Surface {
		return providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIBatches, []string{"m"}, id)
	}
	upload, uploadType := multipartBody(t, map[string]string{"purpose": "batch"}, "input.jsonl", []byte(`{"body":{"model":"m"}}`+"\n"))
	for _, test := range []struct {
		name, method, path, body, contentType string
		surface                               func(string) Surface
		answer                                string
		down                                  func(*Options)
		code                                  string
	}{
		{"response", "POST", "/v1/responses", `{"model":"m","input":"hi"}`, "application/json", wireNamed(t, "OpenAI Responses").surface,
			`{"id":"new-1","object":"response","status":"completed"}`, unowned, "OWNERSHIP_UNAVAILABLE"},
		{"file", "POST", "/v1/files", string(upload), uploadType, batches("openai.v1.files-create"),
			`{"id":"new-1","object":"file"}`, unowned, "OWNERSHIP_UNAVAILABLE"},
		{"operation", "POST", "/v1beta/models/model-a:predictLongRunning", `{"instances":[{"prompt":"x"}]}`, "application/json", geminiDASurface("gemini.models.predictLongRunning"),
			`{"name":"models/model-a/operations/new-1"}`, unowned, "OWNERSHIP_UNAVAILABLE"},
		{"batch", "POST", "/v1/batches", `{"input_file_id":"file-1","endpoint":"/v1/chat/completions","completion_window":"24h"}`, "application/json", batches("openai.v1.batches-create"),
			`{"id":"new-1","object":"batch","status":"validating"}`, unsaved, "BATCH_UNAVAILABLE"},
		{"state of a batch", "GET", "/v1/batches/batch_1", "", "", batches("openai.v1.batches-get"),
			`{"id":"batch_1","object":"batch","status":"in_progress","metadata":{"note":"new-1"}}`, unsaved, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"state of another batch", "GET", "/v1/batches/batch_1", "", "", batches("openai.v1.batches-get"),
			`{"id":"new-1","object":"batch","status":"in_progress"}`, nil, "UPSTREAM_RESPONSE_INVALID"},
	} {
		for _, leased := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/lease %t", test.name, leased), func(t *testing.T) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, test.answer)
				}))
				defer upstream.Close()
				var lease *modelLease
				code := test.code
				if leased {
					lease = &modelLease{}
					if test.name == "response" {
						code = "UPSTREAM_RESPONSE_UNACKNOWLEDGED" // the lease reads it first
					}
				}
				g, failures := failureGateway(t, test.surface(upstream.URL), lease, func(o *Options) {
					o.Batches, o.BatchSettler = NewMemoryBatchStore(), &fakeBatchSettler{}
					o.AllowShared = func(context.Context, contracts.RequestContext, Surface, Operation) bool { return true }
					for _, resource := range []Resource{{openAIBatchFileResource, "file-1"}, {providerBatchResource, "batch_1"}} {
						if err := o.Ownership.(BatchFiles).BindFile(context.Background(), owner, resource, []string{"m"}); err != nil {
							t.Fatal(err)
						}
					}
					if _, err := o.Batches.SaveBatch(context.Background(), BatchRecord{Owner: owner, Provider: ProviderOpenAI, BatchID: "batch_1", Expected: -1}, 0); err != nil {
						t.Fatal(err)
					}
					if test.down != nil {
						test.down(o)
					}
				})
				w := providerServe(g, test.method, test.path, test.body, map[string]string{"Content-Type": test.contentType})
				wantRefusal(t, w, 502, code, "false")
				if strings.Contains(w.Body.String(), "new-1") {
					t.Errorf("the refusal shows the answer: %q", w.Body)
				}
				if len(*failures) != 1 || (*failures)[0].Kind != "unacknowledged" {
					t.Errorf("reported %+v", *failures)
				}
				if leased && (len(lease.results) != 1 || lease.results[0].Err == nil) {
					t.Errorf("settled as %+v", lease.results)
				}
			})
		}
	}
}

// storedAnswers counts what a response cache is given.
type storedAnswers struct{ count int }

func (s *storedAnswers) Lookup(context.Context, HookExchange, []byte) (*CachedResponse, CacheStore) {
	return nil, func(int, http.Header, []byte) { s.count++ }
}

// An answer that is only missing its usage reaches the caller, once the lease has
// recorded that it does not know the usage. A lease that refuses the answer keeps its
// end back.
func TestCompleteAnswerWithoutUsage(t *testing.T) {
	chat := wireNamed(t, "OpenAI Chat")
	chat.name, chat.body = "OpenAI Chat, no stream", `{"model":"m","messages":[]}`
	transcription, transcriptionType := fixtureForm(map[string]string{"model": "m"})
	audio := providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIAudio, []string{"m"}, "openai.v1.audio-transcriptions")
	const generated = `{"candidates":[{"index":0,"finishReason":"STOP","content":{"parts":[{"text":"hello"}]}}]}`
	blocked := wireNamed(t, "Google stream")
	blocked.name = "blocked prompt"
	answers := []struct {
		failureWire
		contentType   string
		media, answer string
	}{
		{wireNamed(t, "Google"), "", "application/json", generated},
		{wireNamed(t, "Google stream"), "", sseMedia, "data: " + generated + "\n\n"},
		{blocked, "", sseMedia, `data: {"promptFeedback":{"blockReason":"SAFETY"}}` + "\n\n"},
		{chat, "", "application/json", `{"id":"c","choices":[{"index":0,"finish_reason":"stop","message":{"content":"hello"}}]}`},
		{wireNamed(t, "OpenAI Chat"), "", sseMedia, string(fixture(t, "openai", "chat.nousage.sse"))},
		{wireNamed(t, "OpenAI Responses"), "", sseMedia, string(fixture(t, "openai", "responses.failed.sse"))},
		{wireNamed(t, "Anthropic"), "", sseMedia, string(fixture(t, "anthropic", "messages-usage-absent.sse"))},
		{wireNamed(t, "Bedrock"), "", eventStreamMedia, string(eventStreamFromJSONL(t, fixture(t, "anthropic", "bedrock-converse-stream-interrupted.jsonl"), false))},
		{failureWire{"transcription", audio, "/v1/audio/transcriptions", transcription}, transcriptionType, "application/json", `{"text":"hello"}`},
		{failureWire{"transcription stream", audio, "/v1/audio/transcriptions", transcription}, transcriptionType, sseMedia, `data: {"type":"transcript.text.done","text":"hello"}` + "\n\n"},
	}
	unresolved := fmt.Errorf("%w: %w", execution.ErrUsageUnresolved, quotaplex.ErrTerminalEvidenceRequired)
	for _, lease := range []struct {
		name  string
		lease *modelLease
		code  string // of the refusal
		kinds []string
	}{
		{"recorded as unknown", &modelLease{errorFinish: unresolved}, "", []string{"usage_missing"}},
		{"counts requests", &modelLease{}, "", nil},
		{"no lease", nil, "", nil},
		{"unknown state not recorded", &modelLease{errorFinish: &execution.StatusError{Status: 503, Code: "QUOTA_UNKNOWN_UNACKNOWLEDGED", Message: "not recorded"}}, "QUOTA_UNKNOWN_UNACKNOWLEDGED", nil},
		{"model version refused", &modelLease{errorFinish: quotaplex.ErrTerminalEvidenceRequired}, "UPSTREAM_RESPONSE_UNACKNOWLEDGED", []string{"unacknowledged"}},
	} {
		for _, answer := range answers {
			t.Run(lease.name+"/"+answer.name, func(t *testing.T) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", answer.media)
					_, _ = io.WriteString(w, answer.answer)
				}))
				defer upstream.Close()
				var kinds, classes []string
				cache := &storedAnswers{}
				g, _ := failureGateway(t, answer.surface(upstream.URL), nil, func(o *Options) {
					o.Cache = cache
					o.AbortResponse = func() {}
					o.OnUpstreamFailure = func(_ context.Context, failure UpstreamFailure) { kinds = append(kinds, failure.Kind) }
					o.NoteError = func(_ context.Context, class string) { classes = append(classes, class) }
					o.Observe = func(context.Context, Owner, UsageObservation) {}
					if lease.lease != nil {
						*lease.lease = modelLease{errorFinish: lease.lease.errorFinish}
						o.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) { return lease.lease, nil })
					}
				})
				w := providerServe(g, "POST", answer.path, answer.body, map[string]string{"Content-Type": cmp.Or(answer.contentType, "application/json")})
				if lease.code == "" {
					if w.Code != 200 || w.Body.String() != answer.answer {
						t.Fatalf("got %d %q", w.Code, w.Body)
					}
				} else if strings.Contains(w.Body.String(), answer.answer) || !strings.Contains(strings.ToUpper(w.Header().Get(errorcode.Header)+w.Body.String()), lease.code) {
					t.Fatalf("got %d %v %q", w.Code, w.Header(), w.Body)
				}
				if !slices.Equal(kinds, lease.kinds) {
					t.Errorf("reported %v, want %v", kinds, lease.kinds)
				}
				// Nothing is held for the usage, but the record of a stream has a gap.
				gap := []string(nil)
				if answer.media != "application/json" && (lease.name == "counts requests" || lease.name == "no lease") {
					gap = []string{"usage_missing"}
				}
				if !slices.Equal(classes, gap) {
					t.Errorf("classed as %v, want %v", classes, gap)
				}
				if lease.lease != nil {
					results := lease.lease.results
					if len(results) != 1 || !results[0].ResponseComplete || results[0].Terminal || results[0].Err != nil {
						t.Errorf("settled as %+v", results)
					}
				}
				// A hit would repeat the gap.
				if whole := answer.name == "Google" || answer.name == chat.name; (cache.count != 0) != (whole && lease.code == "" && lease.name != "recorded as unknown") {
					t.Errorf("stored %d answers", cache.count)
				}
			})
		}
	}
}

// A usage report that lacks a figure is as good as none: the caller gets the answer,
// and the lease gets what the report has as a lower bound. Figures that contradict each
// other still refuse the answer.
func TestIncompleteUsageReport(t *testing.T) {
	chat := wireNamed(t, "OpenAI Chat")
	chat.name, chat.body = "OpenAI Chat, no stream", `{"model":"m","messages":[]}`
	const (
		generated = `{"candidates":[{"index":0,"finishReason":"STOP","content":{"parts":[{"text":"hello"}]}}],"usageMetadata":%s}`
		completed = `{"id":"c","choices":[{"index":0,"finish_reason":"stop","message":{"content":"hello"}}],"usage":%s}`
		finished  = `data: {"id":"c","choices":[{"index":0,"finish_reason":"stop","delta":{"content":"hello"}}]}` + "\n\n" + `data: {"id":"c","choices":[],"usage":%s}` + "\n\ndata: [DONE]\n\n"
		stopped   = `{"messageStop":{"stopReason":"end_turn"}}` + "\n" + `{"metadata":{"usage":%s}}`
	)
	for _, test := range []struct {
		failureWire
		media, answer         string // with the usage left out
		partial, contradicted string
		reported              map[string]int64
	}{
		{wireNamed(t, "Google"), "application/json", generated,
			`{"promptTokenCount":3,"totalTokenCount":6}`, `{"promptTokenCount":7,"candidatesTokenCount":3,"totalTokenCount":9}`,
			map[string]int64{"input_tokens": 3, "total_tokens": 6}},
		{wireNamed(t, "Google stream"), sseMedia, "data: " + generated + "\n\n",
			`{"promptTokenCount":3,"totalTokenCount":6}`, `{"promptTokenCount":7,"candidatesTokenCount":3,"totalTokenCount":9}`,
			map[string]int64{"input_tokens": 3, "total_tokens": 6}},
		{chat, "application/json", completed,
			`{"prompt_tokens":7,"completion_tokens":3}`, `{"prompt_tokens":7,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":8}}`,
			map[string]int64{"input_tokens": 7, "output_tokens": 3}},
		{wireNamed(t, "OpenAI Chat"), sseMedia, finished,
			`{"prompt_tokens":7,"completion_tokens":3}`, `{"prompt_tokens":7,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":8}}`,
			map[string]int64{"input_tokens": 7, "output_tokens": 3}},
		{wireNamed(t, "Bedrock"), eventStreamMedia, stopped,
			`{"inputTokens":7}`, `{"inputTokens":7,"outputTokens":3,"cacheWriteInputTokens":2,"cacheDetails":[{"ttl":"5m","inputTokens":1}]}`,
			map[string]int64{"input_tokens": 7, "uncached_input_tokens": 7}},
	} {
		for _, usage := range []string{test.partial, test.contradicted} {
			t.Run(test.name+"/"+usage, func(t *testing.T) {
				answer := []byte(fmt.Sprintf(test.answer, usage))
				if test.media == eventStreamMedia {
					answer = eventStreamFromJSONL(t, answer, false)
				}
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", test.media)
					_, _ = w.Write(answer)
				}))
				defer upstream.Close()
				lease := &modelLease{}
				var kinds []string
				g, _ := failureGateway(t, test.surface(upstream.URL), nil, func(o *Options) {
					o.AbortResponse = func() {}
					o.OnUpstreamFailure = func(_ context.Context, failure UpstreamFailure) { kinds = append(kinds, failure.Kind) }
					o.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) { return finalUsageLease{lease}, nil })
				})
				w := providerServe(g, "POST", test.path, test.body, nil)
				if usage == test.contradicted {
					if w.Body.String() == string(answer) || !slices.Equal(kinds, []string{"unacknowledged"}) || lease.results[0].Err == nil {
						t.Fatalf("got %d %q, reported %v, settled as %+v", w.Code, w.Body, kinds, lease.results)
					}
					return
				}
				if w.Code != 200 || w.Body.String() != string(answer) || !slices.Equal(kinds, []string{"usage_missing"}) {
					t.Fatalf("got %d %q, reported %v", w.Code, w.Body, kinds)
				}
				last := lease.observations[len(lease.observations)-1]
				if last.Terminal || !last.Cumulative || !maps.Equal(last.Counters, test.reported) {
					t.Fatalf("observed %+v", last)
				}
				if len(lease.results) != 1 || !lease.results[0].ResponseComplete || lease.results[0].Terminal || lease.results[0].Err != nil {
					t.Fatalf("settled as %+v", lease.results)
				}
			})
		}
	}
}

// finalUsageLease settles only by a final report, as the lease of a token profile does.
type finalUsageLease struct{ *modelLease }

func (l finalUsageLease) Finish(ctx context.Context, result execution.Result) error {
	_ = l.modelLease.Finish(ctx, result)
	if len(l.terminalObservations()) > 0 {
		return nil
	}
	return fmt.Errorf("%w: %w", execution.ErrUsageUnresolved, quotaplex.ErrTerminalEvidenceRequired)
}

// The provider sends no finish reason for a prompt that it blocks.
func TestBlockedPromptIsTerminal(t *testing.T) {
	const usage = `"usageMetadata":{"promptTokenCount":9,"totalTokenCount":9}`
	for _, test := range []struct {
		name, answer string
		complete     bool
	}{
		{"blocked", `{"promptFeedback":{"blockReason":"SAFETY"},` + usage + `}`, true},
		{"blocked in an envelope", `{"response":{"promptFeedback":{"blockReason":"SAFETY"},` + usage + `}}`, true},
		{"feedback without a block", `{"promptFeedback":{"safetyRatings":[]},` + usage + `}`, false},
		{"unspecified reason", `{"promptFeedback":{"blockReason":"BLOCK_REASON_UNSPECIFIED"},` + usage + `}`, false},
		{"unfinished candidate", `{"promptFeedback":{"blockReason":"SAFETY"},"candidates":[{"content":{}}],` + usage + `}`, false},
	} {
		for _, wire := range []failureWire{wireNamed(t, "Google"), wireNamed(t, "Google stream")} {
			t.Run(wire.name+"/"+test.name, func(t *testing.T) {
				media, answer := "application/json", test.answer
				if strings.Contains(wire.path, "alt=sse") {
					media, answer = sseMedia, "data: "+test.answer+"\n\n"
				}
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", media)
					_, _ = io.WriteString(w, answer)
				}))
				defer upstream.Close()
				lease := &modelLease{}
				g, failures := failureGateway(t, wire.surface(upstream.URL), lease, func(o *Options) { o.AbortResponse = func() {} })
				w := providerServe(g, "POST", wire.path, wire.body, nil)
				if lease.isSettled() != test.complete {
					t.Fatalf("settled as %+v", lease.results)
				}
				if test.complete {
					final := lease.terminalObservations()
					if w.Body.String() != answer || len(*failures) != 0 || len(final) != 1 || final[0].Counters["input_tokens"] != 9 || final[0].Counters["output_tokens"] != 0 {
						t.Fatalf("got %d %q, reported %+v, observed %+v", w.Code, w.Body, *failures, final)
					}
				} else if media == sseMedia && !strings.Contains(w.Body.String(), "UPSTREAM_RESPONSE_INCOMPLETE") {
					t.Fatalf("got %d %q", w.Code, w.Body)
				}
			})
		}
	}
}

// Nobody documents the last event of a custom model's stream, so its transport must do.
func TestCustomPredictionStreamEndsWithItsTransport(t *testing.T) {
	path := fmt.Sprintf(vertexModel, "acme", "streamRawPredict")
	for _, test := range []struct {
		name, sent string
		dropped    bool
	}{
		{"clean end", "data: {\"token\":1}\n\n", false},
		{"sentinel", "data: {\"token\":1}\n\ndata: [DONE]\n\n", false},
		{"dropped", "data: {\"token\":1}\n\n", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", sseMedia)
				_, _ = io.WriteString(w, test.sent)
				w.(http.Flusher).Flush()
				if test.dropped {
					panic(http.ErrAbortHandler)
				}
			}))
			defer upstream.Close()
			lease, aborts := &modelLease{}, 0
			g, _ := failureGateway(t, googleSurfaceFor("acme", "models.streamRawPredict")(upstream.URL), nil, func(o *Options) {
				o.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) { return lease, nil })
				o.AbortResponse = func() { aborts++ }
			})
			w := providerServe(g, "POST", path, `{"x":1}`, nil)
			whole := w.Body.String() == test.sent && aborts == 0 && len(lease.results) == 1 && lease.results[0].ResponseComplete
			if whole == test.dropped {
				t.Fatalf("got %d %q, %d aborts, settled as %+v", w.Code, w.Body, aborts, lease.results)
			}
		})
	}
}

// A lease can refuse what an answer says about its model or its usage. The caller gets
// the refusal in the words of the lease, and the upstream did not fail.
func TestLeaseRefusesEvidence(t *testing.T) {
	const code = "QUOTA_QUARANTINE_UNACKNOWLEDGED"
	refusal := &execution.StatusError{Status: 503, Code: code, Message: "model-version quarantine could not be persisted"}
	batches := func(id string) func(string) Surface {
		return providerSurfaceFor(Provider{ID: ProviderAnthropic, AnthropicVersion: "2023-06-01"}, ProtocolAnthropicBatches, []string{anthropicBatchModel}, id)
	}
	images := streamNamed(t, "images").failureWire
	images.name, images.body = "images, no stream", `{"model":"m","prompt":"x"}`
	calls := append(wireStreams(t),
		wireStream{failureWire: wireNamed(t, "Google"), media: "application/json", end: [][]byte{[]byte(controlledResponse)}},
		wireStream{failureWire: images, media: "application/json", end: [][]byte{fixture(t, "openai", "images.json")}},
		wireStream{failureWire: failureWire{"batch", batches("anthropic.message-batches-create"), "/v1/messages/batches", string(anthropicBatchBody(1))}, media: "application/json",
			end: [][]byte{[]byte(`{"id":"msgbatch_1","type":"message_batch","processing_status":"in_progress"}`)}},
		wireStream{failureWire: failureWire{"list of batches", batches("anthropic.message-batches-list"), "/v1/messages/batches", ""}, media: "application/json",
			end: [][]byte{[]byte(`{"data":[],"has_more":false}`)}})
	for _, call := range calls {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/refused %t", call.name, refused), func(t *testing.T) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", call.media)
					_, _ = w.Write(call.whole())
				}))
				defer upstream.Close()
				lease := &modelLease{}
				if refused {
					lease.errorObserve = refusal
				}
				g, failures := failureGateway(t, call.surface(upstream.URL), nil, func(o *Options) {
					// Not the harness's own lease: calls about batches report no usage, and that is accepted.
					o.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) { return lease, nil })
					o.Batches, o.BatchSettler = NewMemoryBatchStore(), &fakeBatchSettler{}
					o.AllowShared = func(context.Context, contracts.RequestContext, Surface, Operation) bool { return true }
					o.AbortResponse = func() {}
				})
				method := "POST"
				if call.body == "" {
					method = "GET"
				}
				w := providerServe(g, method, call.path, call.body, nil)
				if len(*failures) != 0 || len(lease.results) != 1 || errors.Is(lease.results[0].Err, refusal) != refused {
					t.Errorf("reported %+v, settled as %+v", *failures, lease.results)
				}
				if !refused {
					if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), call.whole()) {
						t.Fatalf("got %d %q", w.Code, w.Body)
					}
					return
				}
				said := w.Header().Get(errorcode.Header)
				if w.Code == 200 {
					said = strings.ToUpper(w.Body.String()) // the usage came last, after the first events
				} else if w.Code != 503 || w.Header().Get("X-Should-Retry") != "false" {
					t.Errorf("refused with %d, X-Should-Retry %q", w.Code, w.Header().Get("X-Should-Retry"))
				}
				if !strings.Contains(said, code) || bytes.Contains(w.Body.Bytes(), bytes.TrimSpace(call.end[len(call.end)-1])) {
					t.Errorf("got %d %v %q", w.Code, w.Header(), w.Body)
				}
			})
		}
	}
}

// outputRefusingLease refuses the first report that names generated tokens.
type outputRefusingLease struct{ *modelLease }

func (l outputRefusingLease) Observe(ctx context.Context, observation execution.Observation) error {
	_ = l.modelLease.Observe(ctx, observation)
	if _, ok := observation.Counters["output_tokens"]; ok {
		return &execution.StatusError{Status: 502, Code: "QUOTA_USAGE_INVALID", Message: "upstream cumulative usage is invalid"}
	}
	return nil
}

// A usage report with a gap cannot settle an answer. A lease that refuses the report
// still refuses the answer, instead of recording its usage as unknown.
func TestRefusedUsageOfAnUnsettledAnswer(t *testing.T) {
	stream := wireNamed(t, "Anthropic")
	const start = "event: message_start\n" + `data: {"type":"message_start","message":{"id":"msg_1","model":"m"}}` + "\n\n"
	const end = "event: message_delta\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":5,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":7}}` + "\n\n" +
		"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", sseMedia)
		_, _ = io.WriteString(w, start+end)
	}))
	defer upstream.Close()
	for _, refused := range []bool{false, true} {
		lease, aborts := &modelLease{}, 0
		g, _ := failureGateway(t, stream.surface(upstream.URL), nil, func(o *Options) {
			o.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) {
				if refused {
					return outputRefusingLease{lease}, nil
				}
				return lease, nil
			})
			o.AbortResponse = func() { aborts++ }
		})
		w := providerServe(g, "POST", stream.path, stream.body, nil)
		last, shown := strings.CutPrefix(w.Body.String(), start)
		if w.Code != 200 || !shown || len(lease.terminalObservations()) != 0 || len(lease.results) != 1 || (lease.results[0].Err != nil) != refused {
			t.Fatalf("got %d %q, observed %+v, settled as %+v", w.Code, w.Body, lease.observations, lease.results)
		}
		if !refused && (last != end || aborts != 0) || refused && (!strings.Contains(last, `"quota_usage_invalid"`) || strings.Contains(last, "message_stop") || aborts != 1) {
			t.Errorf("refused %t: ended with %q, %d aborts", refused, last, aborts)
		}
	}
}

// A stored response is read again without usage. Its stream still has an end, and an
// error in it has the form of its protocol.
func TestRetrievedResponseStreamUnderLease(t *testing.T) {
	stream := streamNamed(t, "OpenAI Responses")
	for _, retrieval := range []struct {
		name, path string
		surface    func(string) Surface
	}{
		{"OpenAI", "/v1/responses/", providerSurfaceFor(Provider{ID: ProviderOpenAI}, ProtocolOpenAIResponses, []string{"m"}, "openai.v1.responses-retrieve")},
		{"Google", vertexBase + "/endpoints/openapi/responses/", googleSurfaceFor("google", "response.get")},
	} {
		for _, whole := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/whole %t", retrieval.name, whole), func(t *testing.T) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", sseMedia)
					_, _ = w.Write(stream.shown)
					if whole {
						_, _ = w.Write(bytes.Join(stream.end, nil))
					}
				}))
				defer upstream.Close()
				lease, aborts := &modelLease{}, 0
				g, failures := failureGateway(t, retrieval.surface(upstream.URL), nil, func(o *Options) {
					if err := o.Ownership.Bind(context.Background(), Owner{"tenant", "alice", "native"}, Resource{"response", "resp_fix0002"}); err != nil {
						t.Fatal(err)
					}
					o.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) { return lease, nil })
					o.AbortResponse = func() { aborts++ }
				})
				w := providerServe(g, "GET", retrieval.path+"resp_fix0002?stream=true", "", nil)
				last, shown := bytes.CutPrefix(w.Body.Bytes(), stream.shown)
				if w.Code != 200 || !shown || len(lease.results) != 1 || lease.results[0].ResponseComplete != whole || (lease.results[0].Err == nil) != whole {
					t.Fatalf("got %d %q, settled as %+v", w.Code, w.Body, lease.results)
				}
				if whole {
					if !bytes.Equal(last, bytes.Join(stream.end, nil)) || aborts != 0 || len(*failures) != 0 {
						t.Errorf("ended with %q, %d aborts, reported %+v", last, aborts, *failures)
					}
					return
				}
				wantErrorEvent(t, stream, last, 502, "UPSTREAM_RESPONSE_INCOMPLETE")
				if aborts != 1 || len(*failures) != 1 || (*failures)[0].Kind != "incomplete" {
					t.Errorf("%d aborts, reported %+v", aborts, *failures)
				}
			})
		}
	}
}

// The usage that arrived before a stream broke is the least that the call has cost. The
// lease gets it, though not as final.
func TestBrokenEndKeepsItsUsage(t *testing.T) {
	// In the other streams the event with the usage is the last one.
	for _, stream := range []wireStream{streamNamed(t, "OpenAI Chat"), streamNamed(t, "Anthropic"), streamNamed(t, "Anthropic on Vertex"), streamNamed(t, "Anthropic on Bedrock")} {
		for _, broken := range []struct {
			name string
			last []byte
		}{{"early end", nil}, {"provider error", stream.failure}} {
			t.Run(stream.name+"/"+broken.name, func(t *testing.T) {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", stream.media)
					_, _ = w.Write(slices.Concat(stream.shown, bytes.Join(stream.end[:len(stream.end)-1], nil), broken.last))
				}))
				defer upstream.Close()
				lease := &modelLease{}
				g, failures := failureGateway(t, stream.surface(upstream.URL), lease, func(o *Options) { o.AbortResponse = func() {} })
				providerServe(g, "POST", stream.path, stream.body, nil)
				if len(*failures) != 1 || len(lease.results) != 1 || len(lease.terminalObservations()) != 0 {
					t.Fatalf("reported %+v, observed %+v, settled as %+v", *failures, lease.observations, lease.results)
				}
				if last := lease.observations[len(lease.observations)-1]; last.Counters["output_tokens"] == 0 {
					t.Errorf("the lease last heard of %v", last.Counters)
				}
			})
		}
	}
}

// The provider has sent its last event, but its transport has not ended yet. A caller that
// leaves now changes nothing about what the answer cost. A connection that breaks may have
// lost something, so there the reported usage is the least that the call has cost.
func TestUsageOfAFinishedAnswerIsKept(t *testing.T) {
	for _, stream := range wireStreams(t) {
		for _, leased := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/lease %t", stream.name, leased), func(t *testing.T) {
				var usage map[string]int64 // after a normal end
				for _, ending := range []string{"normal end", "caller leaves", "caller left before the last event", "connection breaks"} {
					ctx, leave := context.WithCancel(t.Context())
					w := lastEventWriter{ResponseRecorder: httptest.NewRecorder()}
					end := iotest.ErrReader(io.EOF)
					switch ending {
					case "caller leaves":
						end = readerFunc(func([]byte) (int, error) { leave(); return 0, ctx.Err() })
					case "caller left before the last event":
						w.refused, w.noticed = stream.end[len(stream.end)-1], leave
					case "connection breaks":
						end = iotest.ErrReader(io.ErrUnexpectedEOF)
					}
					var lease *modelLease
					if leased {
						lease = &modelLease{}
					}
					var ledger []UsageObservation
					aborts := 0
					g, failures := failureGateway(t, stream.surface("https://models.example"), lease, func(o *Options) {
						o.Observe = func(_ context.Context, _ Owner, usage UsageObservation) { ledger = append(ledger, usage) }
						o.AbortResponse = func() { aborts++ }
						o.HTTPClient = &http.Client{Transport: modelRoundTrip(func(*http.Request) (*http.Response, error) {
							body := io.NopCloser(io.MultiReader(bytes.NewReader(stream.whole()), end))
							return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {stream.media}}, Body: body}, nil
						})}
					})
					r := httptest.NewRequestWithContext(ctx, "POST", stream.path, strings.NewReader(stream.body))
					r.Header.Set("Content-Type", "application/json")
					g.ServeHTTP(w, r)
					leave()

					if len(ledger) == 0 {
						t.Fatalf("%s: the ledger heard of no usage", ending)
					}
					last, final, broken := ledger[len(ledger)-1], true, 0
					switch ending {
					case "normal end":
						usage = last.Counters
					case "connection breaks":
						final, broken = false, 1
					}
					// Only a final report is brought into the counters of the quota profile.
					if last.Terminal != final || final && !maps.Equal(last.Counters, usage) || last.Counters["output_tokens"] == 0 || last.Counters["output_tokens"] != usage["output_tokens"] {
						t.Errorf("%s: the ledger heard last of %+v, want %v", ending, last, usage)
					}
					if len(*failures) != broken || aborts != broken {
						t.Errorf("%s: reported %+v, broke the transfer %d times", ending, *failures, aborts)
					}
					if !leased {
						continue
					}
					if told := lease.observations[len(lease.observations)-1]; told.Terminal != final || !maps.Equal(told.Counters, last.Counters) {
						t.Errorf("%s: the lease heard last of %+v, the ledger of %+v", ending, told, last)
					}
					if len(lease.results) != 1 || lease.results[0].Terminal != final || (lease.results[0].Err == nil) != final {
						t.Errorf("%s: settled as %+v", ending, lease.results)
					}
					if !final && bytes.Contains(w.Body.Bytes(), stream.end[0]) {
						t.Errorf("%s: delivered the end of the answer: %q", ending, w.Body)
					}
				}
			})
		}
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// lastEventWriter belongs to a caller that is gone when the refused event is written. The
// server cancels a request before it reports a failed write.
type lastEventWriter struct {
	*httptest.ResponseRecorder
	refused []byte
	noticed func()
}

func (w lastEventWriter) Write(data []byte) (int, error) {
	if w.noticed != nil && bytes.Contains(data, w.refused) {
		w.noticed()
		return 0, errCallerLeft
	}
	return w.ResponseRecorder.Write(data)
}

// Bedrock names no model in its answers. The lease still learns which one gave an
// answer without usage: a profile that needs the version would refuse it otherwise.
func TestAnswerWithoutUsageNamesItsModel(t *testing.T) {
	converse := wireNamed(t, "Bedrock")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", eventStreamMedia)
		_, _ = w.Write(eventStreamFromJSONL(t, fixture(t, "anthropic", "bedrock-converse-stream-interrupted.jsonl"), false))
	}))
	defer upstream.Close()
	lease := &modelLease{}
	g, _ := failureGateway(t, converse.surface(upstream.URL), lease, nil)
	providerServe(g, "POST", converse.path, converse.body, nil)
	if len(lease.observations) != 1 || lease.observations[0].ModelVersion != "m.x-v1:0" || lease.observations[0].Terminal || len(lease.observations[0].Counters) != 0 {
		t.Fatalf("observed %+v", lease.observations)
	}
}

// deafDialer opens connections that take no more writes once deaf is set. Their reader
// still waits, as if the network had failed in one direction.
type deafDialer struct {
	net.Dialer
	deaf atomic.Bool
}

type deafConn struct {
	net.Conn
	dialer *deafDialer
}

func (d *deafDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := d.Dialer.DialContext(ctx, network, address)
	return deafConn{conn, d}, err
}

func (c deafConn) Write(p []byte) (int, error) {
	if c.dialer.deaf.Load() {
		return 0, net.ErrClosed
	}
	return c.Conn.Write(p)
}

// An ordinary close code would make a client take a broken session for a finished one.
// The provider in turn learns nothing but that its client has left.
func TestDroppedSessionCloseCode(t *testing.T) {
	const incomplete = "UPSTREAM_RESPONSE_INCOMPLETE"
	for _, session := range []struct {
		name, path, setup, message, more string
		surface                          func(string) Surface
	}{
		{"Live", daLivePath, `{"setup":{"model":"models/model-a"}}`, `{"setupComplete":{}}`, `{"realtimeInput":{"text":"hi"}}`, geminiDASurface(geminiLiveOperation)},
		{"Realtime", "/v1/realtime?model=fixture-model-c", `{"type":"input_audio_buffer.commit"}`, `{"type":"session.created","session":{"type":"realtime","model":"fixture-model-c"}}`, `{"type":"input_audio_buffer.commit"}`, callRealtime.surface},
	} {
		for _, ending := range []struct {
			name       string
			byProvider bool
			code       int
			reason     string
		}{
			{"provider closes", true, websocket.CloseGoingAway, "done"},
			{"provider dropped", true, websocket.CloseInternalServerErr, incomplete},
			{"provider takes no more", true, websocket.CloseInternalServerErr, incomplete},
			{"client dropped", false, websocket.CloseGoingAway, ""},
		} {
			t.Run(session.name+"/"+ending.name, func(t *testing.T) {
				provider := make(chan error, 1) // how the session ended for it
				upgrader := websocket.Upgrader{}
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					conn, err := upgrader.Upgrade(w, r, nil)
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
					if _, _, err = conn.ReadMessage(); err != nil {
						return
					}
					_ = conn.WriteMessage(websocket.TextMessage, []byte(session.message))
					switch ending.name {
					case "provider dropped":
						return
					case "provider closes":
						closeWebSocket(conn, ending.code, ending.reason)
					}
					provider <- drain(conn)
				}))
				defer upstream.Close()
				opts := options(t, upstream.URL, newOwnership())
				opts.TokenSource, opts.Credential = nil, headerCredential("Authorization", "Bearer ")
				network := &deafDialer{}
				var err error
				if opts.LiveDialer, err = NewLiveDialer(network, nil); err != nil {
					t.Fatal(err)
				}
				g, err := NewGateway(session.surface(upstream.URL), opts)
				if err != nil {
					t.Fatal(err)
				}
				conn, _, err := dialGateway(t, g, session.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if err = conn.WriteMessage(websocket.TextMessage, []byte(session.setup)); err != nil {
					t.Fatal(err)
				}
				if _, _, err = conn.ReadMessage(); err != nil {
					t.Fatal(err)
				}
				if ending.name == "provider takes no more" {
					network.deaf.Store(true)
					if err = conn.WriteMessage(websocket.TextMessage, []byte(session.more)); err != nil {
						t.Fatal(err)
					}
				}
				if ending.byProvider {
					err = drain(conn)
				} else {
					_ = conn.UnderlyingConn().Close()
					err = <-provider
				}
				var end *websocket.CloseError
				if !websocketCloseCode(err, &end) || end.Code != ending.code || end.Text != ending.reason {
					t.Fatalf("session ended with %v, want %d %s", err, ending.code, ending.reason)
				}
			})
		}
	}
}
