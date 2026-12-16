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

func TestBridgeAbortedStreamWithDoneWithholdsTranslation(t *testing.T) {
	// A valid final event can be followed by a transport error. Net/http
	// returns the complete sentinel bytes, then io.ErrUnexpectedEOF.
	const stream = "data: " + `{"choices":[{"delta":{"content":"hello"},"finish_reason":null}]}` + "\n\n" +
		"data: " + `{"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: " + `{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}` + "\n\n" +
		"data: [DONE]\n\n"
	for _, path := range []string{"direct", "routed"} {
		t.Run(path, func(t *testing.T) {
			var calls atomic.Int32
			f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					w.Header().Set("Content-Length", strconv.Itoa(len(stream)+1))
					_, _ = io.WriteString(w, stream)
				})
			})
			r := bridgeMessagesRequest(f, path)
			w := httptest.NewRecorder()
			f.router.ServeHTTP(w, r)
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "hello") || calls.Load() != 1 || len(f.b.Requests()) != 0 {
				t.Fatalf("expected one committed attempt, got status=%d a=%d b=%d body=%s", w.Code, calls.Load(), len(f.b.Requests()), w.Body)
			}
			if strings.Contains(w.Body.String(), "event: message_stop") || strings.Contains(w.Body.String(), "event: message_delta") {
				t.Errorf("transport failure produced a translated completion: %s", w.Body)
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
