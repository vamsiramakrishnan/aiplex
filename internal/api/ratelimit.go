package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/golang-lru/v2/simplelru"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"golang.org/x/time/rate"

	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

// The per-caller rate limit keeps one caller's flood from the other callers of
// a replica. A caller may send its limit within a window of one minute that
// opens with its first request, so up to twice the limit can pass around the
// end of a window. Exact limits belong to QuotaPlex.
const (
	rateLimitWindow = time.Minute
	// rateLimitCallers bounds the callers a replica tracks. Beyond it, the
	// caller seen least recently starts a new window.
	rateLimitCallers = 100_000
	// sharedCountTimeout is the longest a request waits for its shared count:
	// one primary-key write, or a new database connection first.
	sharedCountTimeout = 250 * time.Millisecond
	// sharedCountPause is how long a replica counts alone after a failure. A
	// count that times out costs a pooled connection, so one request tries
	// again after each pause instead of all of them at once.
	sharedCountPause = 5 * time.Second
)

// SharedRequestCounter counts a caller's requests for all replicas.
//
// CountRequest adds one request to the caller's current window, or opens one
// at now, and returns the requests in that window and when it opened. A window
// is current while now is less than one window length away from its opening,
// in either direction. callerKey is 64 hexadecimal characters.
type SharedRequestCounter interface {
	CountRequest(ctx context.Context, callerKey string, now time.Time, window time.Duration) (requests int64, opened time.Time, err error)
}

// RateLimitConfig configures the per-caller rate limit.
type RateLimitConfig struct {
	// GatewayRPM limits /ap/*, /api/v1/egress/evaluate and /otlp/* requests per
	// caller (see CallerKey).
	GatewayRPM int
	// AdminRPM limits every other route, so /api/v1/* and /auth/*, separately
	// from gateway traffic. When <= 0, falls back to GatewayRPM.
	AdminRPM int
	// ExemptProbes leaves out probes, callbacks with their own shared secret,
	// egress settlements and public answers from memory.
	ExemptProbes bool
	// Shared makes the limits hold across replicas for verified callers. Nil
	// leaves every replica to count for itself.
	Shared SharedRequestCounter
}

// EgressSettlePath reports the end of a call that /api/v1/egress/evaluate
// admitted. The egress processor sends it once, so a refusal loses the usage.
const EgressSettlePath = "/api/v1/egress/settle"

func rateLimitRouteClass(path string) (class string, exempt bool) {
	switch {
	case path == "/healthz", path == "/readyz", strings.HasPrefix(path, "/internal/"), independentCredentialPath(path):
		// Probes, and calls that another component makes for every user.
		return "", true
	case path == EgressSettlePath, publicFromMemory(path):
		return "", true
	case path == "/.well-known/aiplex-auth":
		// The one public answer that reads the store. In a class of its own it
		// outlasts a flood of other requests from the address of a load balancer.
		return "discovery", false
	case strings.HasPrefix(path, "/ap/"), strings.HasPrefix(path, "/api/v1/egress/"), strings.HasPrefix(path, "/otlp/"):
		return "gateway", false
	}
	return "admin", false
}

// publicFromMemory names the routes that need no identity and no store: the login
// redirect, and the documents that OAuth and MCP clients read before they sign in.
// Refusing them costs as much as answering, and keeps everybody who shares the
// address of a flood from signing in.
func publicFromMemory(path string) bool {
	if rest, ok := strings.CutPrefix(path, "/ap/"); ok {
		_, rest, _ = strings.Cut(rest, "/")
		return strings.HasPrefix(rest, ".well-known/oauth-protected-resource")
	}
	return path == "/auth/login" || path == "/join" || strings.HasPrefix(path, "/join/") || strings.HasPrefix(path, "/.well-known/oauth-protected-resource/") || strings.HasPrefix(path, "/mcp/client-metadata/")
}

// RateLimit gives each caller the same limit in both route classes, counted by
// this replica alone.
func RateLimit(requestsPerMinute int) func(http.Handler) http.Handler {
	return RateLimitWithConfig(RateLimitConfig{
		GatewayRPM: requestsPerMinute,
		AdminRPM:   requestsPerMinute,
	})
}

// RateLimitWithConfig refuses the requests a caller sends beyond its limit for
// a route class with 429 RATE_LIMITED, in the wire shape of the route.
func RateLimitWithConfig(cfg RateLimitConfig) func(http.Handler) http.Handler {
	if cfg.GatewayRPM <= 0 && cfg.AdminRPM <= 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	return newCallerRateLimit(cfg, time.Now).middleware
}

type callerRateLimit struct {
	cfg RateLimitConfig
	now func() time.Time

	mu      sync.Mutex
	windows *simplelru.LRU[string, rateWindow]

	paused atomic.Pointer[sharedPause] // set while the shared counter fails
	warn   rate.Sometimes
}

// sharedPause says until when, and why, this replica counts alone.
type sharedPause struct {
	until  time.Time
	reason string
}

func newCallerRateLimit(cfg RateLimitConfig, now func() time.Time) *callerRateLimit {
	windows, _ := simplelru.NewLRU[string, rateWindow](rateLimitCallers, nil) // fails only for a size below one
	return &callerRateLimit{cfg: cfg, now: now, windows: windows, warn: rate.Sometimes{Interval: time.Minute}}
}

func (l *callerRateLimit) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		class, exempt := rateLimitRouteClass(r.URL.Path)
		limit := l.cfg.GatewayRPM
		if class != "gateway" && l.cfg.AdminRPM > 0 {
			limit = l.cfg.AdminRPM
		}
		if (l.cfg.ExemptProbes && exempt) || limit <= 0 {
			next.ServeHTTP(w, r)
			return
		}
		now := l.now()
		window := l.count(r, class, int64(limit), now)
		if window.requests <= int64(limit) {
			next.ServeHTTP(w, r)
			return
		}
		if window.requests == int64(limit)+1 {
			// Only the request that crosses the limit is logged, not each one
			// after it: this names the caller that floods or needs a higher limit.
			zerolog.Ctx(r.Context()).Info().Str("principal_id", extractOwner(r)).Str("rate_limit_class", class).
				Int("limit", limit).Msg("caller reached its rate limit")
		}
		seconds := retry.FormatRetryAfter(min(rateLimitWindow, window.opened.Add(rateLimitWindow).Sub(now)))
		message := "rate limit exceeded; retry after " + seconds + " seconds"
		w.Header().Set("Retry-After", seconds)
		if WriteNativeAccessPointError(w, r.URL.Path, http.StatusTooManyRequests, "RATE_LIMITED",
			message, map[string]string{"reason": "rate_limited"}) {
			return
		}
		Error(w, r, http.StatusTooManyRequests, "RATE_LIMITED", message)
	})
}

// count adds the request to the caller's window and returns the window that
// decides it. The replica counts every request itself, so a caller over the
// limit is refused without asking the shared counter again, and the limit
// still holds here when that counter fails.
func (l *callerRateLimit) count(r *http.Request, class string, limit int64, now time.Time) rateWindow {
	key, verified := rateLimitKey(r, class)
	own := l.add(key, now)
	// Requests without a verified identity never write to the database.
	if l.cfg.Shared == nil || !verified || own.requests > limit {
		return own
	}
	paused := l.paused.Load()
	if paused != nil {
		next := &sharedPause{until: now.Add(sharedCountPause), reason: paused.reason}
		if now.Before(paused.until) || !l.paused.CompareAndSwap(paused, next) {
			telemetry.Metrics().RecordRateLimitFallback(r.Context(), paused.reason)
			return own
		}
	}
	// Without the client's cancellation: hanging up must neither cost a pooled
	// connection nor pass for a failing database.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), sharedCountTimeout)
	defer cancel()
	requests, opened, err := l.cfg.Shared.CountRequest(ctx, key, now, rateLimitWindow)
	if err != nil {
		reason := telemetry.RateLimitStoreError
		if ctx.Err() != nil {
			reason = telemetry.RateLimitTimeout
		}
		l.paused.Store(&sharedPause{until: now.Add(sharedCountPause), reason: reason})
		telemetry.Metrics().RecordRateLimitFallback(r.Context(), reason)
		l.warn.Do(func() {
			log.Warn().Err(err).Str("reason", reason).
				Msg("shared caller rate limit unavailable: this replica applies the limit on its own")
		})
		return own
	}
	if paused != nil {
		l.paused.Store(nil)
	}
	shared := rateWindow{opened: opened, requests: requests}
	l.raise(key, shared)
	return shared
}

// rateWindow is one caller's requests since its window opened.
type rateWindow struct {
	opened   time.Time
	requests int64
}

func (l *callerRateLimit) add(key string, now time.Time) rateWindow {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.windows.Get(key)
	if age := now.Sub(w.opened); !ok || age <= -rateLimitWindow || age >= rateLimitWindow {
		w = rateWindow{opened: now}
	}
	w.requests++
	l.windows.Add(key, w)
	return w
}

// raise takes over the shared window when it holds more requests than this
// replica knows of. It never lowers the replica's count, so replicas whose
// clocks disagree by more than a window cannot loosen the limit, and it drops an
// answer that arrives after its window made way for the next one.
func (l *callerRateLimit) raise(key string, shared rateWindow) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w, ok := l.windows.Get(key)
	if !ok || shared.requests > w.requests && w.opened.Before(shared.opened.Add(rateLimitWindow)) {
		l.windows.Add(key, shared)
	}
}

// rateLimitKey names a caller's counter for one route class. verified says that
// the caller has a verified identity. The digest has a fixed length, is text to
// every database, and keeps ids and addresses out of the table. A class holds no
// NUL and a principal id never looks like an address, so two callers never share
// an input. A principal id needs no tenant beside it: it is itself derived from
// the issuer, identity pool and subject of the token.
func rateLimitKey(r *http.Request, class string) (key string, verified bool) {
	sum := sha256.Sum256([]byte(class + "\x00" + CallerKey(r)))
	return hex.EncodeToString(sum[:]), GetWIFIdentity(r.Context()) != nil
}
