package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// The circuit breaker of an access-point model with one backend
// (docs/reliability-and-routing.md#circuit-breakers).
//
// A routed model skips a backend whose breaker is open and asks the next one. A
// model with one backend has no other: while its breaker is open, its calls are
// refused with 503 NO_BACKEND_AVAILABLE and the time the breaker stays open as
// Retry-After. The refusal comes before the grants check, the quota lease and the
// capacity gate, so a refused call holds no reservation and no concurrency place,
// and nothing is sent. It is recorded like the other refusals of the access point:
// one ledger record, not priced, not sent.
//
// The breakers are those of the routed models (routing.Breakers, per process) and
// have the same key, so a model that gains a second backend keeps its state. Only
// the policy differs: AccessPointOptions.UpstreamBreaker sets it, the open interval
// doubles while probes fail, and 429 and 408 do not count, because without a
// second backend they say nothing that the caller does not get from the provider.

// UpstreamBreakerOptions configure the breaker of the models with one backend.
type UpstreamBreakerOptions struct {
	// Failures is how many consecutive failures of the provider open the
	// breaker. 0 turns it off.
	Failures int
	// Cooldown is how long it stays open before one probe is let through, and
	// MaxCooldown how long at most while probes keep failing.
	Cooldown, MaxCooldown time.Duration
}

func (o UpstreamBreakerOptions) policy() routing.Effective {
	return routing.Effective{
		Breaker:                  o.Failures > 0 && o.Cooldown > 0,
		BreakerFailures:          o.Failures,
		BreakerOpen:              o.Cooldown,
		BreakerMaxOpen:           o.MaxCooldown,
		BreakerIgnoresRateLimits: true,
	}
}

// serveOneBackend serves a call of a model with one backend through its breaker.
// inner is the call to the backend, protocol that of the caller's error shape.
func (h *ConnectedHandler) serveOneBackend(w http.ResponseWriter, r, inner *http.Request, tenant string, ap AccessPoint, call *accessPointCall, entry AccessPointModel, protocol string, fail accessPointErrorWriter) {
	policy := h.AccessPoint.UpstreamBreaker.policy()
	if entry.routed() {
		// A session of a routed model, which goes to its first backend.
		policy = entry.Routing.Effective()
	}
	if policy.Breaker {
		breakers := h.routeBreakers()
		backend := entry.primary()
		key := routing.BreakerKey(tenant, ap.ID, entry.Name, backend)
		admission := h.allowBackend(r.Context(), breakers, key, policy)
		if !admission.Allowed {
			h.refuseOpenBreaker(w, r, tenant, call, entry, backend, admission, fail)
			return
		}
		watch := &upstreamWatch{}
		switch {
		case opensSession(protocol, r.Method):
			admission.Session = true
			watch.onOpen = func() {
				breakers.Record(key, policy, admission, routing.OutcomeOK, http.StatusSwitchingProtocols)
			}
		case admission.Probe:
			watch.onHead = func(status int) { admission = breakers.AcceptProbe(key, policy, admission, status) }
		}
		inner = inner.WithContext(context.WithValue(inner.Context(), upstreamWatchKey{}, watch))
		// Deferred, so that an answer that breaks off and aborts the response
		// still counts.
		defer func() {
			if outcome, status := watch.outcome(r.Context()); outcome == "" {
				breakers.Release(key, admission)
			} else {
				breakers.Record(key, policy, admission, outcome, status)
			}
		}()
	}
	writer := &nativeErrorWriter{ResponseWriter: w, protocol: protocol, call: call}
	defer writer.finish()
	h.ClientGateway(writer, inner)
}

// allowBackend asks the breaker whether an attempt may go to the backend, after
// telling it what other replicas found. When the shared store cannot say, the
// local breaker alone decides.
func (h *ConnectedHandler) allowBackend(ctx context.Context, breakers *routing.Breakers, key string, policy routing.Effective) routing.Admission {
	h.routeMu.Lock()
	shared := h.sharedBreakers
	h.routeMu.Unlock()
	if shared != nil && policy.Breaker {
		if until := shared.openUntil(ctx, key); !until.IsZero() {
			breakers.Adopt(key, policy, until)
		}
	}
	return breakers.Allow(key, policy)
}

// refuseOpenBreaker answers a call that the breaker of its only backend refuses,
// and records it.
func (h *ConnectedHandler) refuseOpenBreaker(w http.ResponseWriter, r *http.Request, tenant string, call *accessPointCall, entry AccessPointModel, backend routing.Backend, admission routing.Admission, fail accessPointErrorWriter) {
	telemetry.Metrics().RecordBreakerRefusal(r.Context(), admission.State)
	w, r, capture := h.beginUsage(w, r, tenant, usageledger.PlaneLLM, backend.SurfaceRef)
	defer capture.finish()
	capture.set(func(rec *usageledger.Record) {
		if call != nil {
			rec.AccessPointID, rec.CallerKind = call.ID, call.CallerKind
		}
	})
	capture.uncosted()
	capture.markNotSent()
	capture.noteClass("breaker_open")
	w.Header().Set("Retry-After", retryAfterSeconds(admission.RetryAfter))
	fail(w, r, http.StatusServiceUnavailable, "NO_BACKEND_AVAILABLE", fmt.Sprintf("model %q has no backend available right now: its provider failed repeatedly and AIPlex has stopped sending it calls for a while; the request was not sent, retry later", entry.Name))
}

// retryAfterSeconds is a wait in whole seconds, rounded up, at least 1: a probe
// under way decides within its own call.
func retryAfterSeconds(wait time.Duration) string {
	return strconv.FormatInt(max(1, int64(math.Ceil(wait.Seconds()))), 10)
}

// opensSession reports the routes that upgrade to a WebSocket, among them GET
// /v1/responses, which has the wire of POST /v1/responses. A provider can refuse the
// handshake with a 200, so the response head of a session proves nothing. The
// Upgrade header does not decide, because the caller sets it.
func opensSession(protocol, method string) bool {
	return accessPointWebSocket(protocol) || (protocol == WireOpenAIResponses && method == http.MethodGet)
}

type upstreamWatchKey struct{}

// upstreamWatch collects what the gateway saw of the provider, for the breaker:
// the last dispatch and whether the answer broke off after its head.
type upstreamWatch struct {
	mu         sync.Mutex
	installed  bool
	dispatched bool
	dispatch   modelapi.DispatchOutcome
	broke      bool
	// onHead, when set, receives the status of a response head before the answer
	// goes to the caller.
	onHead func(status int)
	// onOpen, when set, runs when the provider has opened a WebSocket session.
	onOpen func()
}

func upstreamWatchFrom(ctx context.Context) *upstreamWatch {
	watch, _ := ctx.Value(upstreamWatchKey{}).(*upstreamWatch)
	return watch
}

// instrument wires the watch into a managed gateway's options, once: a gateway
// that the call reaches on the way is none of the provider's.
func (u *upstreamWatch) instrument(opts *modelapi.Options) {
	u.mu.Lock()
	installed := u.installed
	u.installed = true
	u.mu.Unlock()
	if installed {
		return
	}
	opts.OnSessionOpen = u.onOpen
	observe := opts.ObserveDispatch
	opts.ObserveDispatch = func(ctx context.Context, outcome modelapi.DispatchOutcome) {
		u.mu.Lock()
		u.dispatched, u.dispatch, u.broke = true, outcome, false
		u.mu.Unlock()
		if u.onHead != nil && outcome.Err == nil && !execution.CallerGone(ctx) {
			u.onHead(outcome.Status)
		}
		if observe != nil {
			observe(ctx, outcome)
		}
	}
	onFailure := opts.OnUpstreamFailure
	opts.OnUpstreamFailure = func(ctx context.Context, failure modelapi.UpstreamFailure) {
		// As for a routed attempt: an answer that AIPlex refused, or that had no
		// usage, is no failure of the provider. Without a response head the
		// dispatch above decides.
		if failure.Status != 0 && failure.Kind != modelapi.FailureUnacknowledged && failure.Kind != modelapi.FailureUsageMissing {
			u.mu.Lock()
			u.broke = true
			u.mu.Unlock()
		}
		if onFailure != nil {
			onFailure(ctx, failure)
		}
	}
}

// outcome classifies the call as a routed attempt would be, with the provider's
// status: "" when nothing was sent to it, or when it opened a session.
func (u *upstreamWatch) outcome(ctx context.Context) (string, int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	switch {
	case !u.dispatched:
		return "", 0
	case execution.CallerGone(ctx):
		// The caller ended the call; that says nothing about the provider.
		return routing.OutcomeClientDisconnected, u.dispatch.Status
	case u.dispatch.Err != nil && u.dispatch.NotSent:
		return routing.OutcomeConnectError, 0
	case u.dispatch.Err != nil:
		return routing.OutcomeTransportError, 0
	}
	class := routing.UpstreamStatusClass(u.dispatch.Status)
	if class == routing.OutcomeOK && u.broke {
		class = routing.OutcomeStreamAborted
	}
	return class, u.dispatch.Status
}

// breakerLogInterval is how often at most one breaker is logged.
const breakerLogInterval = time.Minute

// breakerLog writes a line when a breaker opens or closes, at most one of each per
// breaker and interval. The lines that it leaves out are counted in the next.
type breakerLog struct {
	mu   sync.Mutex
	last map[string]time.Time
	left map[string]int
	now  func() time.Time
}

func newBreakerLog() *breakerLog {
	return &breakerLog{last: map[string]time.Time{}, left: map[string]int{}, now: time.Now}
}

// allow reports whether a line for key may be written now, and how many were
// left out before it.
func (l *breakerLog) allow(key string) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if last, ok := l.last[key]; ok && now.Sub(last) < breakerLogInterval {
		l.left[key]++
		return false, 0
	}
	if len(l.last) >= 4096 {
		// Bounded; forgetting allows one line too many, never one too few.
		clear(l.last)
		clear(l.left)
	}
	left := l.left[key]
	delete(l.left, key)
	l.last[key] = now
	return true, left
}

// changed logs a breaker that opened or closed. The key names the tenant,
// access point, model, surface and native model; the line leaves the native
// model out.
func (l *breakerLog) changed(breakers *routing.Breakers, key, state string) {
	if state != routing.StateOpen && state != routing.StateClosed {
		return
	}
	ok, left := l.allow(key + "\x00" + state)
	if !ok {
		return
	}
	parts := strings.Split(key, "\x00")
	if len(parts) != 5 {
		return
	}
	event := log.Info()
	message := "upstream circuit breaker closed: calls go to the backend again"
	if state == routing.StateOpen {
		event = log.Warn()
		message = "upstream circuit breaker opened: calls to the backend are refused until a probe succeeds"
		if current := breakers.State(key); current.RetryAt != nil {
			event = event.Time("half_open_at", *current.RetryAt).Int("consecutive_failures", current.ConsecutiveFailures)
		}
	}
	event.Str("tenant", parts[0]).Str("access_point", parts[1]).Str("model", parts[2]).Str("surface", parts[3]).
		Int("lines_left_out", left).Msg(message)
}
