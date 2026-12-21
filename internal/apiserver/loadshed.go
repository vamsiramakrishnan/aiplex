package apiserver

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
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

type shedPool struct {
	lane      string
	sem       *semaphore.Weighted
	maxQueued int64
	queued    atomic.Int64
}

// loadShedder bounds how many API requests execute at once in this process.
// A request takes one slot for as long as its handler runs, including the
// whole of a long-lived stream (SSE, WebSocket, streamed model responses).
// When admin is configured, control-plane and connector routes (/api/v1/*
// excluding /api/v1/egress/*, plus /auth/*) execute in a dedicated priority
// lane so emergency blocks and diagnostics remain responsive even when /ap/*
// inference streams saturate the gateway pool.
type loadShedder struct {
	sem        *semaphore.Weighted
	maxQueued  int64
	queued     atomic.Int64
	admin      *shedPool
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

func newLoadShedderWithAdminLane(maxInFlight, maxQueued, adminMaxInFlight, adminMaxQueued int, timeout time.Duration) *loadShedder {
	l := newLoadShedder(maxInFlight, maxQueued, timeout)
	if adminMaxInFlight > 0 && adminMaxQueued > 0 {
		l.admin = &shedPool{
			lane:      telemetry.LaneAdmin,
			sem:       semaphore.NewWeighted(int64(adminMaxInFlight)),
			maxQueued: int64(adminMaxQueued),
		}
	}
	return l
}

func loadShedderFromConfig(cfg *config.Config) *loadShedder {
	return newLoadShedderWithAdminLane(
		cfg.EffectiveMaxInFlight(),
		cfg.EffectiveMaxQueued(),
		cfg.EffectiveAdminMaxInFlight(),
		cfg.EffectiveAdminMaxQueued(),
		cfg.EffectiveQueueTimeout(),
	)
}

func isAdminPriorityPath(path string) bool {
	if strings.HasPrefix(path, "/api/v1/egress/") {
		return false
	}
	return strings.HasPrefix(path, "/api/v1/") || strings.HasPrefix(path, "/auth/")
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
		lane := telemetry.LaneGateway
		sem := l.sem
		maxQueued := l.maxQueued
		queued := &l.queued
		if l.admin != nil && isAdminPriorityPath(r.URL.Path) {
			lane = l.admin.lane
			sem = l.admin.sem
			maxQueued = l.admin.maxQueued
			queued = &l.admin.queued
		}
		if !sem.TryAcquire(1) {
			if reason, ok := l.waitOn(ctx, m, sem, maxQueued, queued); !ok {
				l.refuse(w, r, reason)
				return
			}
		}
		m.AddHTTPInFlight(ctx, 1)
		m.AddHTTPLaneInFlight(ctx, lane, 1)
		defer func() {
			sem.Release(1)
			m.AddHTTPInFlight(ctx, -1)
			m.AddHTTPLaneInFlight(ctx, lane, -1)
		}()
		next.ServeHTTP(w, r)
	})
}

// waitOn queues the request for a slot on the selected pool. It returns ok
// when the request holds a slot, otherwise the shed reason ("" when the caller
// went away first).
func (l *loadShedder) waitOn(ctx context.Context, m *telemetry.Instruments, sem *semaphore.Weighted, maxQueued int64, queued *atomic.Int64) (reason string, ok bool) {
	if queued.Add(1) > maxQueued {
		queued.Add(-1)
		m.RecordHTTPShed(ctx, telemetry.ShedQueueFull)
		return telemetry.ShedQueueFull, false
	}
	m.AddHTTPQueued(ctx, 1)
	defer func() {
		queued.Add(-1)
		m.AddHTTPQueued(ctx, -1)
	}()
	if l.onQueued != nil {
		l.onQueued()
	}
	started := time.Now()
	waitCtx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()
	// Acquire is FIFO and never holds a slot when it returns an error.
	err := sem.Acquire(waitCtx, 1)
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

// refuse writes the retryable 503. Access-point model paths receive a
// protocol-native 503 (for example Google RPC UNAVAILABLE with ErrorInfo);
// control-plane paths receive the standard AIPlex APIError envelope.
func (l *loadShedder) refuse(w http.ResponseWriter, r *http.Request, reason string) {
	message := "server is overloaded; retry the request"
	details := map[string]any{"retryable": true}
	nativeDetails := map[string]string{}
	if reason != "" {
		details["reason"] = reason
		nativeDetails["reason"] = reason
	} else {
		message = "request cancelled while waiting for capacity"
	}
	w.Header().Set("Retry-After", l.retryAfter)
	w.Header().Set("Cache-Control", "no-store")
	if api.WriteNativeAccessPointError(w, r.URL.Path, http.StatusServiceUnavailable, CodeServerOverloaded, message, nativeDetails) {
		return
	}
	errorcode.Set(w.Header(), CodeServerOverloaded)
	api.JSON(w, http.StatusServiceUnavailable, models.APIError{
		Code:      CodeServerOverloaded,
		Message:   message,
		Details:   details,
		RequestID: api.GetRequestID(r.Context()),
		TraceID:   telemetry.TraceID(r.Context()),
	})
}
