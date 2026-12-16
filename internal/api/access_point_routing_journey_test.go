package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// A provider overload affects all callers. A caller abandoning the single
// recovery probe must leave that probe available for the next live caller.
func TestRoutedModelOverloadCancelledProbeAndRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	f := newRouteFixtureWithPrimary(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch calls.Add(1) {
			case 1:
				w.Header().Set("Retry-After-Ms", "9000")
				http.Error(w, "busy", 529)
			case 2:
				// The provider has the bytes. Drop the caller while it waits for headers.
				_, _ = io.Copy(io.Discard, r.Body)
				cancel()
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
					t.Error("upstream request outlived caller cancellation")
				}
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	var seconds atomic.Int64
	f.h.Breakers = routing.NewBreakers(func() time.Time { return time.Unix(seconds.Load(), 0) })
	bs := backends("a/m", "b/m-b")
	f.model(AccessPointModel{Name: "m", Backends: bs, Routing: &routing.Routing{
		Retry:   &routing.Retry{MaxRetryAfterMS: 1},
		Breaker: &routing.Breaker{FailureThreshold: 1, OpenMS: 1000},
	}})
	key := routing.BreakerKey("tenant", "r", "m", bs[0])
	if w := f.chat(hello); w.Code != 200 || calls.Load() != 1 || len(f.b.Requests()) != 1 {
		t.Fatalf("overload should spill to b immediately: %d, a=%d b=%d", w.Code, calls.Load(), len(f.b.Requests()))
	}
	if w := f.chat(hello); w.Code != 200 || calls.Load() != 1 || len(f.b.Requests()) != 2 {
		t.Fatalf("open primary must be skipped: %d, a=%d b=%d", w.Code, calls.Load(), len(f.b.Requests()))
	}
	seconds.Add(1)
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/ap/r/v1/chat/completions", strings.NewReader(hello))
	r.Header.Set("Content-Type", "application/json")
	f.router.ServeHTTP(httptest.NewRecorder(), r)
	if state := f.h.Breakers.State(key); state.State != routing.StateHalfOpen || state.ConsecutiveFailures != 1 {
		t.Errorf("abandoned probe changed provider health: %+v", state)
	}
	if w := f.chat(hello); w.Code != 200 || calls.Load() != 3 || len(f.b.Requests()) != 2 {
		t.Errorf("next caller must be allowed to probe a: %d, a=%d b=%d", w.Code, calls.Load(), len(f.b.Requests()))
	}
	if state := f.h.Breakers.State(key); state.State != routing.StateClosed || state.ConsecutiveFailures != 0 {
		t.Errorf("successful probe should close breaker: %+v", state)
	}
	records := f.records()
	want := []string{"a:overloaded,b:ok", "a:breaker_open,b:ok", "a:client_disconnected", "a:ok"}
	if len(records) != len(want) {
		t.Fatalf("got %d exchanges, want %d", len(records), len(want))
	}
	for i, record := range records {
		if got := outcomes(record); got != want[i] {
			t.Errorf("exchange %d: got %s, want %s", i, got, want[i])
		}
	}
	if ms := records[0].Attempts[0].RetryAfterMS; ms == nil || *ms != 9000 {
		t.Error("overload hint missing")
	}
	if records[2].NotSent {
		t.Error("caller disconnected after the provider read the request")
	}
}

func TestRoutedModelCommittedStreamFailureProtectsNextCaller(t *testing.T) {
	f := newRouteFixture(t)
	f.model(AccessPointModel{Name: "m", Backends: backends("a/m-fault-dropafter", "b/m-b"),
		Routing: &routing.Routing{Retry: &routing.Retry{}, Breaker: &routing.Breaker{FailureThreshold: 1}}})
	const stream = `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	w := f.chat(stream)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "partial") || len(f.b.Requests()) != 0 || len(f.a.Requests()) != 1 {
		t.Fatalf("committed stream was replayed: %d a=%d b=%d", w.Code, len(f.a.Requests()), len(f.b.Requests()))
	}
	if w := f.chat(hello); w.Code != 200 || len(f.b.Requests()) != 1 || len(f.a.Requests()) != 1 {
		t.Errorf("broken stream was counted as healthy: %d a=%d b=%d", w.Code, len(f.a.Requests()), len(f.b.Requests()))
	}
	records := f.records()
	if len(records) != 2 {
		t.Fatalf("got %d exchanges, want 2", len(records))
	}
	if records[0].Status != usageledger.StatusUnknown || outcomes(records[0]) != "a:stream_aborted" || outcomes(records[1]) != "a:breaker_open,b:ok" {
		t.Fatalf("first exchange %s %s, second %s", records[0].Status, outcomes(records[0]), outcomes(records[1]))
	}
}

type disconnectedRouteWriter struct{ *httptest.ResponseRecorder }

func (disconnectedRouteWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestRoutedModelDownstreamDisconnectIsNeutralWithoutLedger(t *testing.T) {
	// A failed downstream write may precede cancellation of the request
	// context. The routing signal must be independent of usage capture.
	f := newRouteFixture(t)
	f.h.Ledger = nil
	bs := backends("a/m", "b/m-b")
	f.model(AccessPointModel{Name: "m", Backends: bs,
		Routing: &routing.Routing{Retry: &routing.Retry{}, Breaker: &routing.Breaker{FailureThreshold: 1}}})
	r := httptest.NewRequest(http.MethodPost, "/ap/r/v1/chat/completions", strings.NewReader(`{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Content-Type", "application/json")
	f.router.ServeHTTP(disconnectedRouteWriter{httptest.NewRecorder()}, r)
	state := f.h.Breakers.State(routing.BreakerKey("tenant", "r", "m", bs[0]))
	if state.State != routing.StateClosed || len(state.Recent) != 1 || state.Recent[0].Outcome != routing.OutcomeClientDisconnected {
		t.Fatalf("downstream failure changed provider health: %+v", state)
	}
	if w := f.chat(hello); w.Code != 200 || len(f.a.Requests()) != 2 || len(f.b.Requests()) != 0 {
		t.Fatalf("expected exactly one primary dispatch per caller: %d a=%d b=%d", w.Code, len(f.a.Requests()), len(f.b.Requests()))
	}
}

func TestRoutedModelOversizedOverloadPreservesRetryHint(t *testing.T) {
	f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After-Ms", "8500")
			http.Error(w, strings.Repeat("x", routeHeldBodyLimit+1), http.StatusTooManyRequests)
		})
	})
	f.model(AccessPointModel{Name: "m", Backends: backends("a/m"), Routing: &routing.Routing{Retry: &routing.Retry{MaxRetryAfterMS: 100}}})
	w := f.chat(hello)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After-Ms") != "8500" || w.Header().Get("X-Aiplex-Attempts") != "1" || w.Body.Len() > 1024 {
		t.Fatalf("expected bounded error preserving provider delay: %d, %d bytes, headers %v", w.Code, w.Body.Len(), w.Header())
	}
}

// This writer exposes FlushError without the legacy http.Flusher method.
// A wrapper that probes only http.Flusher silently hides the disconnect.
type failingRouteStream struct {
	http.ResponseWriter
	short           bool
	writes, flushes int
}

func (w *failingRouteStream) Write(p []byte) (int, error) {
	w.writes++
	if w.short && len(p) > 0 {
		return len(p) - 1, nil
	}
	return w.ResponseWriter.Write(p)
}

func (w *failingRouteStream) FlushError() error {
	w.flushes++
	return io.ErrClosedPipe
}

func TestRoutedModelFailedDeliveryStopsAtFirstFrame(t *testing.T) {
	for _, tc := range []struct {
		name    string
		short   bool
		flushes int
	}{
		{"flush_error", false, 1},
		{"short_write", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRouteFixture(t)
			bs := backends("a/m", "b/m-b")
			f.model(AccessPointModel{Name: "m", Backends: bs, Routing: &routing.Routing{
				Retry: &routing.Retry{}, Breaker: &routing.Breaker{FailureThreshold: 1},
			}})
			r := httptest.NewRequest(http.MethodPost, "/ap/r/v1/chat/completions", strings.NewReader(`{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
			r.Header.Set("Content-Type", "application/json")
			w := &failingRouteStream{ResponseWriter: httptest.NewRecorder(), short: tc.short}
			telemetry.Middleware(nil)(AuditLog(f.router)).ServeHTTP(w, r)
			if w.writes != 1 || w.flushes != tc.flushes || len(f.a.Requests()) != 1 || len(f.b.Requests()) != 0 {
				t.Errorf("expected one frame and no replay: writes=%d flushes=%d a=%d b=%d", w.writes, w.flushes, len(f.a.Requests()), len(f.b.Requests()))
			}
			records := f.records()
			if len(records) != 1 {
				t.Fatalf("got %d records, want 1", len(records))
			}
			record := records[0]
			if record.Status != usageledger.StatusUnknown || record.ErrorClass != "client_disconnected" || outcomes(record) != "a:client_disconnected" {
				t.Errorf("delivery outcome: %s %s %s", record.Status, record.ErrorClass, outcomes(record))
			}
			if state := f.h.Breakers.State(routing.BreakerKey("tenant", "r", "m", bs[0])); state.State != routing.StateClosed || state.ConsecutiveFailures != 0 {
				t.Errorf("failed delivery changed provider health: %+v", state)
			}
		})
	}
}
