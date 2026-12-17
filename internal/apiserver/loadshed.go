package apiserver

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

// CodeServerOverloaded is the retryable error code of a request the API
// refused because its process-wide concurrency limit and queue were full.
const CodeServerOverloaded = "SERVER_OVERLOADED"

// loadShedExemptPaths are the operator probes. They never wait for a slot
// and are never counted, so readiness and scrapes keep answering while the
// API sheds: shedding must not make a replica look unready (that would move
// its load onto the others) nor hide the metrics that show it is shedding.
var loadShedExemptPaths = map[string]bool{
	"/healthz": true,
	"/readyz":  true,
	"/metrics": true,
}

// loadShedder bounds how many API requests execute at once in this process.
// A request takes one slot for as long as its handler runs, including the
// whole of a long-lived stream (SSE, WebSocket, streamed model responses).
// Requests beyond the limit wait in a bounded FIFO queue for at most timeout;
// a request that finds the queue full, or whose wait times out, gets 503 with
// Retry-After.
type loadShedder struct {
	sem        *semaphore.Weighted
	maxQueued  int64
	queued     atomic.Int64
	timeout    time.Duration
	retryAfter string
	// onQueued, when set, runs after a request joins the queue (tests).
	onQueued func()
}

func newLoadShedder(maxInFlight, maxQueued int, timeout time.Duration) *loadShedder {
	return &loadShedder{
		sem:        semaphore.NewWeighted(int64(maxInFlight)),
		maxQueued:  int64(maxQueued),
		timeout:    timeout,
		retryAfter: strconv.Itoa(max(1, int(math.Ceil(timeout.Seconds())))),
	}
}

func loadShedderFromConfig(cfg *config.Config) *loadShedder {
	return newLoadShedder(cfg.EffectiveMaxInFlight(), cfg.EffectiveMaxQueued(), cfg.EffectiveQueueTimeout())
}

func (l *loadShedder) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if loadShedExemptPaths[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		ctx := r.Context()
		// One Instruments for the whole request, so the gauge's increment and
		// decrement land on the same instrument.
		m := telemetry.Metrics()
		if !l.sem.TryAcquire(1) {
			if reason, ok := l.wait(ctx, m); !ok {
				l.refuse(w, r, reason)
				return
			}
		}
		m.AddHTTPInFlight(ctx, 1)
		defer func() {
			l.sem.Release(1)
			m.AddHTTPInFlight(ctx, -1)
		}()
		next.ServeHTTP(w, r)
	})
}

// wait queues the request for a slot. It returns ok when the request holds a
// slot, otherwise the shed reason ("" when the caller went away first).
func (l *loadShedder) wait(ctx context.Context, m *telemetry.Instruments) (reason string, ok bool) {
	if l.queued.Add(1) > l.maxQueued {
		l.queued.Add(-1)
		m.RecordHTTPShed(ctx, telemetry.ShedQueueFull)
		return telemetry.ShedQueueFull, false
	}
	m.AddHTTPQueued(ctx, 1)
	defer func() {
		l.queued.Add(-1)
		m.AddHTTPQueued(ctx, -1)
	}()
	if l.onQueued != nil {
		l.onQueued()
	}
	started := time.Now()
	waitCtx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()
	// Acquire is FIFO and never holds a slot when it returns an error.
	err := l.sem.Acquire(waitCtx, 1)
	waited := time.Since(started).Seconds()
	switch {
	case err == nil:
		m.RecordHTTPQueueWait(ctx, telemetry.QueueAdmitted, waited)
		return "", true
	case ctx.Err() != nil:
		// The caller cancelled (or disconnected) while queued.
		m.RecordHTTPQueueWait(ctx, telemetry.QueueCanceled, waited)
		return "", false
	default:
		m.RecordHTTPQueueWait(ctx, telemetry.QueueTimedOut, waited)
		m.RecordHTTPShed(ctx, telemetry.ShedQueueTimeout)
		return telemetry.ShedQueueTimeout, false
	}
}

// refuse writes the retryable 503 in the API's error format. A request whose
// caller went away (reason "") gets the same response; nobody reads it.
func (l *loadShedder) refuse(w http.ResponseWriter, r *http.Request, reason string) {
	message := "server is overloaded; retry the request"
	details := map[string]any{"retryable": true}
	if reason != "" {
		details["reason"] = reason
	} else {
		message = "request cancelled while waiting for capacity"
	}
	w.Header().Set("Retry-After", l.retryAfter)
	errorcode.Set(w.Header(), CodeServerOverloaded)
	api.JSON(w, http.StatusServiceUnavailable, models.APIError{
		Code:      CodeServerOverloaded,
		Message:   message,
		Details:   details,
		RequestID: api.GetRequestID(r.Context()),
		TraceID:   telemetry.TraceID(r.Context()),
	})
}
