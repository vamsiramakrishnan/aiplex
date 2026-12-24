package api

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

const (
	// CodeServerDraining is the typed retryable error code returned when a
	// server is draining after SIGTERM and refuses new metered admissions.
	CodeServerDraining = "SERVER_DRAINING"

	drainRetryAfterHeader = "5"
	drainRefusalMessage   = "server is draining; retry request"
)

var (
	// ErrDrainTimeout is returned when in-flight metered attempts do not
	// complete within the configured drain budget.
	ErrDrainTimeout = errors.New("drain timeout exceeded")
	// ErrDrainForced is returned when a second shutdown signal forces
	// immediate close before in-flight attempts finish.
	ErrDrainForced = errors.New("forced shutdown after second signal")
)

type drainAttemptKey struct{}

// DrainGate tracks in-flight metered execution attempts and gates new
// admissions once shutdown draining begins. The server has a second one that
// counts all requests (see Track). All methods are nil-safe.
type DrainGate struct {
	mu       sync.Mutex
	draining bool
	inFlight int
	zeroCh   chan struct{}
}

// NewDrainGate constructs an active DrainGate.
func NewDrainGate() *DrainGate { return &DrainGate{} }

// Draining reports whether the server has entered the drain phase.
func (g *DrainGate) Draining() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.draining
}

// InFlight returns the number of currently open metered attempts.
func (g *DrainGate) InFlight() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inFlight
}

// StartDraining marks the gate as draining so /readyz fails closed and new
// metered admissions are refused.
func (g *DrainGate) StartDraining() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.draining = true
	if g.inFlight == 0 && g.zeroCh != nil {
		close(g.zeroCh)
		g.zeroCh = nil
	}
	g.mu.Unlock()
}

// Acquire admits one metered attempt unless draining has started. Nested
// admission checks on an already-admitted request context succeed with a no-op
// release so in-flight work finishes cleanly during the drain window.
func (g *DrainGate) Acquire(ctx context.Context) (context.Context, func(), bool) {
	if g == nil {
		return ctx, func() {}, true
	}
	if ctx.Value(drainAttemptKey{}) == g {
		return ctx, func() {}, true
	}
	g.mu.Lock()
	if g.draining {
		g.mu.Unlock()
		return ctx, nil, false
	}
	g.inFlight++
	g.mu.Unlock()

	var once sync.Once
	release := func() {
		once.Do(func() {
			g.mu.Lock()
			if g.inFlight > 0 {
				g.inFlight--
			}
			if g.draining && g.inFlight == 0 && g.zeroCh != nil {
				close(g.zeroCh)
				g.zeroCh = nil
			}
			g.mu.Unlock()
		})
	}
	return context.WithValue(ctx, drainAttemptKey{}, g), release, true
}

// Track counts every request to next until its handler has returned, and with it
// what the handler does last, such as storing its audit event.
func (g *DrainGate) Track(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, returned, ok := g.Acquire(r.Context())
		if !ok {
			writeDrainError(w, r)
			return
		}
		defer returned()
		next.ServeHTTP(w, r)
	})
}

// Wait marks the gate as draining and waits for all in-flight attempts to
// finish, up to timeout, or until force is closed. It returns the number of
// attempts still open when it unblocks and any timeout/forced-close error.
func (g *DrainGate) Wait(timeout time.Duration, force <-chan struct{}) (int, error) {
	if g == nil {
		return 0, nil
	}
	g.mu.Lock()
	g.draining = true
	if g.inFlight == 0 {
		g.mu.Unlock()
		return 0, nil
	}
	if g.zeroCh == nil {
		g.zeroCh = make(chan struct{})
	}
	done := g.zeroCh
	g.mu.Unlock()

	if force != nil {
		select {
		case <-force:
			return g.InFlight(), ErrDrainForced
		default:
		}
	}
	if timeout <= 0 {
		return g.InFlight(), ErrDrainTimeout
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return 0, nil
	case <-force:
		return g.InFlight(), ErrDrainForced
	case <-timer.C:
		return g.InFlight(), ErrDrainTimeout
	}
}

func writeDrainError(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", drainRetryAfterHeader)
	errorcode.Set(w.Header(), CodeServerDraining)
	JSON(w, http.StatusServiceUnavailable, models.APIError{
		Code:      CodeServerDraining,
		Message:   drainRefusalMessage,
		Details:   map[string]any{"retryable": true},
		RequestID: GetRequestID(r.Context()),
		TraceID:   telemetry.TraceID(r.Context()),
	})
}
