package api

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// The provider already sent its usage and [DONE]. Only the bridge's final
// translated event fails, before request cancellation can signal the disconnect.
type lostMessageStop struct {
	*httptest.ResponseRecorder
	failures int
}

func (w *lostMessageStop) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("event: message_stop")) {
		w.failures++
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(p)
}

func TestBridgeTerminalDeliveryFailurePreservesUsage(t *testing.T) {
	for _, path := range []string{"direct", "routed"} {
		t.Run(path, func(t *testing.T) {
			f := newRouteFixture(t)
			r := bridgeMessagesRequest(f, path)
			w := &lostMessageStop{ResponseRecorder: httptest.NewRecorder()}
			f.router.ServeHTTP(w, r)
			if w.Code != http.StatusOK || w.failures != 1 || !strings.Contains(w.Body.String(), "event: message_delta") || len(f.a.Requests()) != 1 || len(f.b.Requests()) != 0 {
				t.Fatalf("wanted one failure at translated message_stop without replay, status=%d failures=%d a=%d b=%d body=%s", w.Code, w.failures, len(f.a.Requests()), len(f.b.Requests()), w.Body)
			}
			records := f.records()
			if len(records) != 1 {
				t.Fatalf("got %d records, want one", len(records))
			}
			record := records[0]
			if record.ProviderStatus != http.StatusOK || record.UsageBound != "" || record.Usage == nil || record.Usage.OutputTokens == nil || *record.Usage.OutputTokens <= 0 {
				t.Errorf("lost final provider evidence: status=%d bound=%q usage=%+v", record.ProviderStatus, record.UsageBound, record.Usage)
			}
			if record.Status != usageledger.StatusUnknown || record.ErrorClass != "client_disconnected" {
				t.Errorf("failed terminal delivery recorded as status=%q class=%q attempts=%q", record.Status, record.ErrorClass, outcomes(record))
			}
			if path == "routed" && outcomes(record) != "a:client_disconnected" {
				t.Errorf("attempts=%q", outcomes(record))
			}
		})
	}
}

func bridgeMessagesRequest(f *routeFixture, path string) *http.Request {
	m := AccessPointModel{Name: "m", Bridge: bridge.AnthropicToOpenAIChat}
	if path == "routed" {
		m.Backends = backends("a/m", "b/m-b")
	} else {
		m.SurfaceRef, m.NativeModel = "a", "m"
	}
	f.model(m)
	r := httptest.NewRequest(http.MethodPost, "/ap/r/v1/messages", strings.NewReader(`{"model":"m","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hello"}]}`))
	r.Header.Set("Content-Type", "application/json")
	return r
}

// cutAfterDone answers with a complete stream, and then with a transport that breaks:
// net/http returns the last event and after it io.ErrUnexpectedEOF.
func cutAfterDone(mediaType string) http.HandlerFunc {
	const stream = "data: " + `{"choices":[{"delta":{"content":"hello"},"finish_reason":null}]}` + "\n\n" +
		"data: " + `{"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: " + `{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}` + "\n\n" +
		"data: [DONE]\n\n"
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", mediaType)
		w.Header().Set("Content-Length", strconv.Itoa(len(stream)+1))
		_, _ = io.WriteString(w, stream)
	}
}

func TestBridgeAbortedStreamWithDoneWithholdsTranslation(t *testing.T) {
	for _, path := range []string{"direct", "routed"} {
		t.Run(path, func(t *testing.T) {
			var calls atomic.Int32
			f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					cutAfterDone("text/event-stream")(w, r)
				})
			})
			got := newFrontServer(t, f.router, false).send(bridgeMessagesRequest(f, path))
			if got.status != http.StatusOK || !strings.Contains(got.body, "hello") || calls.Load() != 1 || len(f.b.Requests()) != 0 {
				t.Fatalf("expected one committed attempt, got status=%d a=%d b=%d body=%s", got.status, calls.Load(), len(f.b.Requests()), got.body)
			}
			if strings.Contains(got.body, "event: message_stop") || strings.Contains(got.body, "event: message_delta") {
				t.Errorf("transport failure produced a translated completion: %s", got.body)
			}
			if _, ending, _ := strings.Cut(got.body, "event: error\n"); got.broken == nil || !strings.Contains(ending, `"upstream_response_incomplete"`) {
				t.Errorf("the caller cannot tell that the stream broke: %v\n%s", got.broken, got.body)
			}
			records := f.records()
			if len(records) != 1 {
				t.Fatalf("got %d records, want one", len(records))
			}
			record := records[0]
			if record.Status != usageledger.StatusUnknown || record.ErrorClass != "stream_aborted" || record.UsageBound != usageledger.UsageLowerBound || record.Usage == nil || record.Usage.OutputTokens == nil || *record.Usage.OutputTokens != 1 {
				t.Errorf("expected incomplete stream with partial usage, status=%q class=%q bound=%q usage=%+v", record.Status, record.ErrorClass, record.UsageBound, record.Usage)
			}
			if path == "routed" && outcomes(record) != "a:stream_aborted" {
				t.Errorf("attempts=%q", outcomes(record))
			}
		})
	}
}

// A server can send events without calling them an event stream. The bridge translates
// them all the same, but AIPlex has no event to append when the body breaks off.
func TestBridgeAbortedStreamOfAnotherType(t *testing.T) {
	f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler { return cutAfterDone("text/plain") })
	got := newFrontServer(t, f.router, false).send(bridgeMessagesRequest(f, "routed"))
	if got.status != http.StatusOK || !strings.Contains(got.body, "hello") || strings.Contains(got.body, "event: message_stop") || got.broken == nil {
		t.Fatalf("%d, broken off: %v\n%s", got.status, got.broken, got.body)
	}
	if record := onlyRecord(t, f.records()); record.ErrorClass != "stream_aborted" || outcomes(record) != "a:stream_aborted" {
		t.Errorf("class=%q attempts=%q", record.ErrorClass, outcomes(record))
	}
}

// The provider's last event has no translation. Its answer is complete and is paid
// for, but the caller's is not.
func TestBridgeEventWithoutTranslation(t *testing.T) {
	const stream = "data: " + `{"id":"1","model":"m","choices":[{"index":0,"delta":{"content":"hello"}}]}` + "\n\n" +
		"data: " + `{"id":"1","model":"m","choices":[{"index":0,"delta":{"content":["a part"]},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"prompt_tokens_details":{"cached_tokens":1},"completion_tokens":2,"total_tokens":5}}` + "\n\n" +
		"data: [DONE]\n\n"
	for name, test := range map[string]struct {
		quota bool
		bound string
	}{
		"quota":    {true, ""}, // settled before the last event is delivered
		"no quota": {false, usageledger.UsageLowerBound},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, stream)
				})
			})
			if test.quota {
				f.withTokenQuota(quotaplex.NewMemoryStore())
			}
			got := newFrontServer(t, f.router, false).send(bridgeMessagesRequest(f, "routed"))
			before, ending, failed := strings.Cut(got.body, "event: error\n")
			if got.status != http.StatusOK || !strings.Contains(before, "hello") || !failed || !strings.Contains(ending, `"bridge_error"`) || strings.Contains(got.body, "event: message_stop") || got.broken == nil {
				t.Fatalf("%d, broken off: %v\n%s", got.status, got.broken, got.body)
			}
			record := onlyRecord(t, f.records())
			if record.Status != usageledger.StatusUnknown || record.ErrorClass != "stream_aborted" || record.UsageBound != test.bound || record.Usage == nil || record.Usage.OutputTokens == nil || *record.Usage.OutputTokens != 2 {
				t.Errorf("status=%q class=%q bound=%q usage=%+v", record.Status, record.ErrorClass, record.UsageBound, record.Usage)
			}
			if outcomes(record) != "a:ok" {
				t.Errorf("attempts=%q", outcomes(record))
			}
		})
	}
}
