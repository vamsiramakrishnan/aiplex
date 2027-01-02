package api

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Reliability and routing for access-point models (docs/reliability-and-routing.md).
//
// A routed model (several backends, a routing block or a cache) is served by
// serveRoutedModel. Each attempt is one complete pass through the existing
// managed path for one backend (ClientGateway -> NativeModel -> gateway), so
// every attempt takes its own grants check, capacity admission, quota lease
// and credential. Between the two hook seams:
//
//   - the request hooks run once, on the first attempt that reaches them,
//     with the policies of every backend's surface; later attempts dispatch
//     the same hooked body with only the model name rewritten;
//   - an attempt's response is held back (never forwarded) while it is a
//     failure the policy may retry or fall over on; the decision is taken
//     when the gateway writes the status, before any byte reaches the caller,
//     so nothing is retried once a byte (of a stream or otherwise) was sent;
//   - the response hooks run once, on the response that is delivered.
//
// The usage ledger gets one record per exchange (the attempt that answered
// the caller) with the attempts summary; each attempt has its own CLIENT
// span under the exchange's INTERNAL "aiplex.route" span.

// ── state ─────────────────────────────────────────────────────────────────

type routeAttemptKey struct{}

func withRouteAttempt(ctx context.Context, a *routeAttempt) context.Context {
	return context.WithValue(ctx, routeAttemptKey{}, a)
}

func routeAttemptFrom(ctx context.Context) *routeAttempt {
	a, _ := ctx.Value(routeAttemptKey{}).(*routeAttempt)
	return a
}

// routeExchange is one routed exchange.
type routeExchange struct {
	h        *ConnectedHandler
	tenant   string
	ap       AccessPoint
	entry    AccessPointModel
	in       accessPointClientRequest
	policy   routing.Effective
	backends []routing.Backend
	surfaces []string
	started  time.Time
	deadline time.Time
	// stateful requests never fall over to a different backend and are
	// retried only when provably unsent.
	stateful bool
	// header is the caller's request header (cache-control and the
	// protocol headers that change output). It is the request's own map, not
	// a copy: read it, never write it.
	header    http.Header
	principal string
	span      trace.Span

	mu        sync.Mutex
	attempts  []usageledger.Attempt
	delivered []*deliveredRecord
	hooks     *routeHooks
	cache     *routeCacheState
	// shadowDone is set once the request shadow hooks have run.
	shadowDone bool
	// firstMissingGrant is the refusal explanation of the first backend the
	// caller was not granted.
	firstMissingGrant string
	upstreamAttempts  int
	sent              bool // an attempt may have reached a provider
	// breakerWait is the shortest time that a skipped backend's breaker stays
	// open, the Retry-After when no backend could be asked.
	breakerWait    time.Duration
	breakerSkipped bool
}

// noteBreakerWait keeps the shortest wait of the open breakers that were skipped.
// A probe under way waits 0: its answer can close the breaker at once.
func (x *routeExchange) noteBreakerWait(wait time.Duration) {
	x.mu.Lock()
	if !x.breakerSkipped || wait < x.breakerWait {
		x.breakerWait, x.breakerSkipped = wait, true
	}
	x.mu.Unlock()
}

// routeAttempt is one attempt of a routed exchange.
type routeAttempt struct {
	route   *routeExchange
	backend routing.Backend
	reason  string
	number  int // attempt number on this backend (1 = first)
	breaker routing.Admission
	started time.Time
	req     *http.Request
	call    *accessPointCall
	in      accessPointClientRequest

	mu           sync.Mutex
	dispatched   bool
	dispatch     modelapi.DispatchOutcome
	notGranted   bool
	errorCode    string
	bodyMismatch bool
	cacheHit     bool
	operation    modelapi.Operation
	outcome      string
	upstream     int
	retryAfter   *time.Duration
	record       *deliveredRecord
}

// deliveredRecord is an attempt's finished ledger record, held by the
// router until it knows which attempt answered the caller.
type deliveredRecord struct {
	record        usageledger.Record
	span          trace.Span
	genAIProvider string
	firstWrite    time.Time
	submit        func(usageledger.Record)
}

// routeHooks is the request-hook result shared by the attempts.
type routeHooks struct {
	canonical    bool
	canonicalOut []byte
	resolved     hooks.Resolved
	in, out      []byte
	inspect      bool
	m            modelHooks
}

func (x *routeExchange) hookedClientBody() []byte {
	if x == nil {
		return nil
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.hooks == nil || !x.hooks.canonical {
		return nil
	}
	return bytes.Clone(x.hooks.canonicalOut)
}

// letGoOfRequest forgets the content that is kept for other attempts only. The answer can
// take minutes. x.mu is held.
func (x *routeExchange) letGoOfRequest() {
	x.in.data, x.in.top = nil, requestBody{}
	if x.hooks != nil {
		x.hooks.canonicalOut, x.hooks.in, x.hooks.out = nil, nil, nil
	}
}

func (a *routeAttempt) set(fn func(*routeAttempt)) {
	a.mu.Lock()
	fn(a)
	a.mu.Unlock()
}

// instrument wires an attempt's signals into a managed gateway's options.
// It runs in NativeModel after every other option is installed.
func (a *routeAttempt) instrument(r *http.Request, opts *modelapi.Options, usage *usageCapture) {
	authorize := opts.Authorize
	opts.Authorize = func(ctx context.Context, request contracts.RequestContext, s modelapi.Surface, op modelapi.Operation, m modelapi.Metadata) error {
		a.set(func(a *routeAttempt) { a.operation = op })
		err := authorize(ctx, request, s, op, m)
		var status *execution.StatusError
		if errors.As(err, &status) && (status.Code == processDenialCode || status.Code == processUnavailableCode) {
			a.noteError(err)
			return err
		}
		if err != nil && !isServerStatusError(err) {
			a.set(func(a *routeAttempt) { a.notGranted = true })
		}
		return err
	}
	if admit := opts.Admit; admit != nil {
		opts.Admit = func(ctx context.Context, request contracts.RequestContext, op modelapi.Operation, m modelapi.Metadata) error {
			err := admit(ctx, request, op, m)
			a.noteError(err)
			return err
		}
	}
	if prepare := opts.Execution; prepare != nil {
		opts.Execution = modelapi.ExecutionPreparerFunc(func(ctx context.Context, request modelapi.ExecutionRequest) (execution.Lease, error) {
			lease, err := prepare.Prepare(ctx, request)
			a.noteError(err)
			return lease, err
		})
	}
	a.route.mu.Lock()
	opts.SentBefore = a.route.sent
	a.route.mu.Unlock()
	opts.OnSessionOpen = a.sessionOpened
	observe := opts.ObserveDispatch
	opts.ObserveDispatch = func(ctx context.Context, outcome modelapi.DispatchOutcome) {
		a.set(func(a *routeAttempt) { a.dispatched, a.dispatch, a.outcome = true, outcome, "" })
		if a.breaker.Session {
			// The caller was upgraded before the dial, so no status follows. This dial failed.
			a.classify(outcome.Status)
		}
		a.route.mu.Lock()
		a.route.upstreamAttempts++
		a.route.sent = a.route.sent || !outcome.NotSent
		if outcome.Status/100 == 2 {
			a.route.letGoOfRequest() // a success rules out another attempt
		}
		a.route.mu.Unlock()
		if observe != nil {
			observe(ctx, outcome)
		}
	}
	onFailure := opts.OnUpstreamFailure
	opts.OnUpstreamFailure = func(ctx context.Context, failure modelapi.UpstreamFailure) {
		// Without a response head, the dispatch outcome above decides. An answer that
		// AIPlex refused, or that had no usage, is no failure of the backend.
		if failure.Status != 0 && failure.Kind != modelapi.FailureUnacknowledged && failure.Kind != modelapi.FailureUsageMissing {
			a.noteDeliveryFailure(r.Context().Err() != nil)
		}
		onFailure(ctx, failure)
	}
	if a.route.entry.Cache != nil {
		opts.Cache = &routeCache{attempt: a, usage: usage}
	}
}

// sessionOpened classifies a session that the provider has opened, and tells the
// breaker. How it ends says nothing about the provider.
func (a *routeAttempt) sessionOpened() {
	a.classify(http.StatusOK)
	x := a.route
	key := routing.BreakerKey(x.tenant, x.ap.ID, x.entry.Name, a.backend)
	x.h.routeBreakers().Record(key, x.policy, a.breaker, routing.OutcomeOK, http.StatusSwitchingProtocols)
}

// noteDeliveryFailure records an answer that broke off after the provider's
// response head, preserving the first observed cause. A committed response stays
// final, so this refines its health signal for future requests only. Before the
// first byte nothing is classified yet, and AIPlex's own refusal must not hide
// that the backend failed.
func (a *routeAttempt) noteDeliveryFailure(clientGone bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dispatched && (a.outcome == routing.OutcomeOK || a.outcome == "") {
		a.upstream = a.dispatch.Status
		a.outcome = routing.OutcomeStreamAborted
		if clientGone {
			a.outcome = routing.OutcomeClientDisconnected
		}
	}
}

func (a *routeAttempt) noteError(err error) {
	var status *execution.StatusError
	if errors.As(err, &status) {
		a.set(func(a *routeAttempt) {
			if a.errorCode == "" {
				a.errorCode = status.Code
			}
		})
	}
}

// classify decides the attempt's outcome from the status the gateway wrote
// and the signals it raised on the way.
func (a *routeAttempt) classify(status int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.outcome != "" {
		return
	}
	switch {
	case a.cacheHit:
		a.outcome = routing.OutcomeCacheHit
	case a.notGranted:
		a.outcome = routing.OutcomeNotGranted
	case a.bodyMismatch:
		a.outcome = routing.OutcomeBodyMismatch
	case a.dispatched && a.dispatch.Err != nil:
		// Test the incoming context, not the gateway's own timeout.
		// A caller cancellation says nothing about backend health.
		a.outcome = routing.OutcomeTransportError
		if a.req != nil && a.req.Context().Err() != nil {
			a.outcome = routing.OutcomeClientDisconnected
		} else if a.dispatch.NotSent {
			a.outcome = routing.OutcomeConnectError
		}
	case a.dispatched:
		a.upstream = a.dispatch.Status
		if status == a.dispatch.Status {
			a.outcome = routing.UpstreamStatusClass(status)
		} else if status < 400 {
			a.outcome = routing.OutcomeOK
		} else {
			// The provider answered, then AIPlex refused to deliver it
			// (observation bound, settlement, a response hook): final.
			a.outcome = routing.OutcomeRefused
		}
		if hint, ok, _ := routing.RetryAfter(a.dispatch.Header, time.Now()); ok && status >= 400 {
			a.retryAfter = &hint
		}
	case status < 400:
		a.outcome = routing.OutcomeOK
	default:
		a.outcome = refusalOutcome(a.errorCode, status)
	}
}

// refusalOutcome is the outcome of a call AIPlex refused before the provider
// was asked. The route's policy decides from it whether the next backend is
// tried, so simulations use it too.
func refusalOutcome(code string, status int) string {
	switch {
	case strings.HasPrefix(code, "CAPACITY_"):
		return routing.OutcomeCapacity
	case strings.HasPrefix(code, "QUOTA_") && (status == http.StatusTooManyRequests || status == http.StatusForbidden) && code != "QUOTA_EXECUTION_REVOKED" && code != "QUOTA_ACCESS_POINT_CHANGED":
		return routing.OutcomeQuotaDenied
	}
	return routing.OutcomeRefused
}

func (a *routeAttempt) canRetry(outcome string) bool {
	x := a.route
	return a.number < x.policy.MaxAttempts && x.policy.Retries(outcome) &&
		(!x.stateful || outcome == routing.OutcomeConnectError)
}

// continuable reports whether the classified attempt may be followed by
// another one (a retry here or a fallback), in which case its response is
// held back rather than delivered.
func (a *routeAttempt) continuable() bool {
	x := a.route
	a.mu.Lock()
	if a.errorCode == processDenialCode || a.errorCode == processUnavailableCode {
		a.mu.Unlock()
		return false
	}
	outcome := a.outcome
	if a.operation.Stateful || a.operation.Transport == modelapi.WebSocket {
		// The operation table marks it stateful (stored responses, batches,
		// files, cached contents, long-running operations, sessions).
		x.stateful = true
	}
	a.mu.Unlock()
	if a.canRetry(outcome) {
		return true
	}
	if !x.policy.FallsOver(outcome) {
		return false
	}
	if x.stateful {
		// A stateful request may skip a backend it was never sent to, but
		// never falls over after one was asked.
		return outcome == routing.OutcomeNotGranted || outcome == routing.OutcomeBreakerOpen || outcome == routing.OutcomeBodyMismatch
	}
	return true
}

// ── the held-back response writer ─────────────────────────────────────────

// routeWriter sits between one attempt and the caller. It decides when the
// gateway writes the status: a success, or a failure that ends the exchange,
// is committed (headers copied, everything after streamed through); a
// failure that may be retried or fall over is held back in a bounded buffer
// and never reaches the caller unless it turns out to be the last answer.
type routeWriter struct {
	w         http.ResponseWriter
	attempt   *routeAttempt
	header    http.Header
	decided   bool
	committed bool
	status    int
	buf       bytes.Buffer
	overflow  bool
}

const routeHeldBodyLimit = 1 << 20

func (w *routeWriter) Header() http.Header {
	if w.committed {
		return w.w.Header()
	}
	return w.header
}

func (w *routeWriter) WriteHeader(status int) {
	if w.decided || status < 200 {
		return
	}
	w.decided, w.status = true, status
	w.attempt.classify(status)
	if status >= 400 && w.attempt.continuable() {
		return
	}
	w.commit()
}

func (w *routeWriter) commit() {
	if w.committed {
		return
	}
	w.committed = true
	out := w.w.Header()
	for k, v := range w.header {
		out[k] = append([]string(nil), v...)
	}
	w.attempt.route.decorate(out)
	w.w.WriteHeader(w.status)
}

func (w *routeWriter) Write(p []byte) (int, error) {
	if !w.decided {
		w.WriteHeader(http.StatusOK)
	}
	if w.committed {
		n, err := w.w.Write(p)
		if err == nil && n != len(p) {
			err = io.ErrShortWrite
		}
		if err != nil {
			w.attempt.noteDeliveryFailure(true)
		}
		return n, err
	}
	if w.buf.Len()+len(p) > routeHeldBodyLimit {
		w.overflow = true
		return len(p), nil
	}
	return w.buf.Write(p)
}

func (w *routeWriter) Flush() { _ = w.FlushError() }

func (w *routeWriter) FlushError() error {
	// Held errors have not committed. Never flush those to the caller.
	if !w.committed {
		return nil
	}
	err := http.NewResponseController(w.w).Flush()
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		w.attempt.noteDeliveryFailure(true)
	}
	return err
}

// upgrade commits the attempt for a WebSocket upgrade: a session is
// stateful and is never retried or failed over once it is being upgraded.
func (w *routeWriter) upgrade() {
	if w.decided {
		return
	}
	w.decided, w.status = true, http.StatusSwitchingProtocols
	w.committed = true
	out := w.w.Header()
	for k, v := range w.header {
		out[k] = append([]string(nil), v...)
	}
}

// Hijack lets a WebSocket upgrade reach the caller's connection.
func (w *routeWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.w.(http.Hijacker)
	if !ok || (w.decided && !w.committed) {
		return nil, nil, fmt.Errorf("response does not support hijacking")
	}
	w.upgrade()
	return hijacker.Hijack()
}

// Unwrap exposes the caller's writer for http.ResponseController.
func (w *routeWriter) Unwrap() http.ResponseWriter {
	return w.w
}

// replay delivers a held-back failure as the exchange's answer.
func (w *routeWriter) replay() {
	if w.committed {
		return
	}
	body := w.buf.Bytes()
	if w.overflow {
		// Replace the oversized payload and its representation headers.
		// Retain both provider delay formats and local recovery metadata.
		source := w.header
		w.header = make(http.Header)
		for _, name := range []string{"Retry-After", "Retry-After-Ms", "X-Should-Retry", "X-Aiplex-Attempt-ID", "X-Aiplex-Top-Up-URL", "Link"} {
			if value := source.Get(name); value != "" {
				w.header.Set(name, value)
			}
		}
		w.header.Set("Content-Type", "text/plain; charset=utf-8")
		errorcode.Set(w.header, "UPSTREAM_RESPONSE_TOO_LARGE")
		body = []byte("upstream error response exceeds the retained bound")
	}
	w.commit()
	_, _ = w.w.Write(body)
}

// decorate adds the routing response headers: the number of upstream
// attempts and the cache outcome. Backend names are never sent to callers.
func (x *routeExchange) decorate(h http.Header) {
	x.mu.Lock()
	defer x.mu.Unlock()
	h.Set("X-Aiplex-Attempts", strconv.Itoa(x.upstreamAttempts))
	if x.cache != nil && x.cache.info != nil {
		h.Set("X-Aiplex-Cache", x.cache.info.Status)
	}
}

// ── the router ────────────────────────────────────────────────────────────

func (h *ConnectedHandler) routeBreakers() *routing.Breakers {
	h.routeMu.Lock()
	defer h.routeMu.Unlock()
	if h.Breakers == nil {
		h.Breakers = routing.NewBreakers(nil)
	}
	if h.observedBreakers != h.Breakers {
		breakers := h.Breakers
		prev := breakers.OnTransition
		breakers.OnTransition = func(state string) {
			telemetry.Metrics().RecordBreakerTransition(context.Background(), state)
			if prev != nil {
				prev(state)
			}
		}
		changed := breakers.OnChange
		lines := newBreakerLog()
		var shared *sharedBreakers
		if h.AccessPoint.SharedBreakers != nil {
			shared = newSharedBreakers(h.AccessPoint.SharedBreakers, time.Now)
		}
		h.sharedBreakers = shared
		breakers.OnChange = func(key, state string) {
			lines.changed(breakers, key, state)
			shared.publish(breakers, key, state)
			if changed != nil {
				changed(key, state)
			}
		}
		h.observedBreakers = breakers
		telemetry.Metrics().ObserveBreakers(breakers.Counts)
	}
	return h.Breakers
}
func (h *ConnectedHandler) responseCache() routing.CacheStore {
	h.routeMu.Lock()
	defer h.routeMu.Unlock()
	if h.ResponseCache == nil {
		h.ResponseCache = routing.NewMemoryCache(0)
	}
	return h.ResponseCache
}

// statefulRequest reports a request whose state lives at one provider:
// WebSocket sessions, Responses requests that store or continue a response,
// and requests that reference provider-held state.
func statefulRequest(protocol string, body []byte) bool {
	return statefulBody(protocol, body, requestBody{})
}

// statefulBody is statefulRequest for a body that may already be decoded.
func statefulBody(protocol string, body []byte, decoded requestBody) bool {
	if accessPointWebSocket(protocol) {
		return true
	}
	member := (*modelapi.JSONDocument).Member
	doc := decoded.documentOf(body)
	if doc == nil || !doc.IsObject() {
		var fields map[string]json.RawMessage
		if json.Unmarshal(body, &fields) != nil {
			return false
		}
		member = func(_ *modelapi.JSONDocument, name string) (json.RawMessage, bool) {
			value, ok := fields[name]
			return value, ok
		}
	}
	for _, key := range []string{"previous_response_id", "conversation", "cachedContent", "cached_content", "container", "previous_interaction_id"} {
		if v, ok := member(doc, key); ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return true
		}
	}
	if protocol == WireOpenAIResponses {
		// Responses are stored by default (store: true): the stored
		// response then lives at the provider that produced it.
		store, ok := member(doc, "store")
		return !ok || !bytes.Equal(bytes.TrimSpace(store), []byte("false"))
	}
	return false
}

// owningBackend finds the backend whose surface owns a response or cached
// content the request continues, so a stateful follow-up goes back to it.
func (x *routeExchange) owningBackend(ctx context.Context) (int, bool) {
	var probe map[string]json.RawMessage
	if json.Unmarshal(x.in.data, &probe) != nil {
		return 0, false
	}
	var ref modelapi.Resource
	for key, kind := range map[string]string{"previous_response_id": "response", "cachedContent": "cache", "cached_content": "cache"} {
		var id string
		if raw, ok := probe[key]; ok && json.Unmarshal(raw, &id) == nil && id != "" {
			ref = modelapi.Resource{Kind: kind, ID: id}
			if kind == "cache" {
				if i := strings.LastIndex(id, "/"); i >= 0 {
					ref.ID = id[i+1:]
				}
			}
		}
	}
	if ref.ID == "" {
		return 0, false
	}
	var surfaces []resources.Record
	for _, b := range x.backends {
		if record, err := x.h.Store.Get(ctx, x.tenant, "model-surface", b.SurfaceRef); err == nil {
			surfaces = append(surfaces, record)
		}
	}
	owning := x.h.owningSurfaces(ctx, x.tenant, x.principal, ref, surfaces)
	if len(owning) == 0 {
		return 0, false
	}
	return slices.IndexFunc(x.backends, func(b routing.Backend) bool { return b.SurfaceRef == owning[0].ID }), true
}

// prices computes each backend's comparable price for lowest_cost: the
// estimated cost of InputWeight million input and OutputWeight million output
// tokens under the tenant's model prices. An unmatched price is unknown,
// never cheap.
func (x *routeExchange) prices(ctx context.Context) []routing.Price {
	out := make([]routing.Price, len(x.backends))
	prices, err := x.h.ModelPrices(ctx, x.tenant)
	if err != nil {
		return out
	}
	now := x.h.now().UTC()
	for i, b := range x.backends {
		connection, err := x.h.accessPointSurface(ctx, x.tenant, b.SurfaceRef)
		if err == nil {
			out[i] = routingPrice(prices, x.policy, connection.Surface, b, now)
		}
	}
	return out
}

// routingPriceProvider is the provider a price must name (or leave empty) to
// apply to the surface's models.
func routingPriceProvider(surface modelapi.Surface) string {
	switch {
	case surface.IsBusinessAICode():
		return modelapi.ProviderBusinessAICode
	case surface.Provider != nil:
		return surface.Provider.ID
	}
	return surface.Publisher
}

// routingPrice uses the same comparison basis for the router and simulator.
// All candidates of one decision use the same instant for effective prices.
func routingPrice(prices []usageledger.Price, policy routing.Effective, surface modelapi.Surface, b routing.Backend, now time.Time) routing.Price {
	modelID, err := surface.ModelID(b.NativeModel)
	if err != nil {
		return routing.Price{}
	}
	provider := routingPriceProvider(surface)
	in, out := int64(policy.InputWeight)*1_000_000, int64(policy.OutputWeight)*1_000_000
	cost := usageledger.Estimate(prices, usageledger.Record{
		Plane: usageledger.PlaneLLM, Provider: provider, ModelID: modelID, ResourceID: b.SurfaceRef,
		StartedAt: now, FinishedAt: now, Requests: 1, Usage: &usageledger.Usage{InputTokens: &in, OutputTokens: &out},
	})
	amount, ok := cost.AmountInt()
	if cost.Basis != usageledger.BasisEstimated || !ok {
		return routing.Price{}
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(cost.Scale)), nil)
	return routing.Price{Known: true, Currency: cost.Currency, Amount: new(big.Rat).SetFrac(amount, scale)}
}

// retryKey derives the quota idempotency key of a retry on the same backend
// from the caller's key, so a retry is a new quota attempt while a client's
// replay of the whole exchange still maps onto the same attempts. The
// caller's key is never sent to a provider.
func retryKey(key string, backend routing.Backend, number int) string {
	sum := sha256.Sum256([]byte(key + "\x00" + backend.SurfaceRef + "\x00" + backend.NativeModel + "\x00" + strconv.Itoa(number)))
	return "aiplex-retry-" + hex.EncodeToString(sum[:20])
}

func (x *routeExchange) remaining() time.Duration { return time.Until(x.deadline) }

func (x *routeExchange) addAttempt(a usageledger.Attempt) {
	x.mu.Lock()
	if len(x.attempts) < usageledger.MaxAttempts {
		x.attempts = append(x.attempts, a)
	}
	x.mu.Unlock()
	telemetry.Metrics().RecordRoutingAttempt(context.Background(), a.Outcome)
}

// serveRoutedModel serves one exchange of a routed access-point model.
func (h *ConnectedHandler) serveRoutedModel(w http.ResponseWriter, r *http.Request, tenant string, ap AccessPoint, call *accessPointCall, entry AccessPointModel, in accessPointClientRequest) {
	fail := modelErrorWriter(in.protocol)
	x := h.newRouteExchange(r, tenant, ap, entry, in)
	ctx, span := telemetry.Tracer().Start(r.Context(), "aiplex.route "+entry.Name, trace.WithSpanKind(trace.SpanKindInternal))
	defer span.End()
	x.span = span
	r = r.WithContext(ctx)
	if h.BAICProcess != nil {
		hasBAIC, err := x.hasBAIC(r.Context())
		var status *execution.StatusError
		if err != nil {
			status = &execution.StatusError{Status: http.StatusServiceUnavailable, Code: processUnavailableCode, Message: "cannot verify route backends for process admission"}
		} else if hasBAIC {
			status = h.admitManagedProcess(r, tenant)
		}
		if status != nil {
			fail(w, r, status.Status, status.Code, status.Message)
			h.routeLedgerWithoutAttempt(w, r, x, status.Status)
			return
		}
	}
	breakers := h.routeBreakers()
	order := x.prepareBackendOrder(ctx)
	if !h.checkRoutedWireSupported(w, r, x, fail) {
		return
	}
	var final, held *routeAttempt
	var heldWriter *routeWriter
	var lastDispatch, fallbackReason string
backends:
	for _, choice := range order {
		backend := x.backends[choice.Index]
		// A breaker opening or another skip during a same-backend retry
		// cannot grant fallback that the last dispatch did not allow.
		if lastDispatch != "" && (x.stateful || !x.policy.FallsOver(lastDispatch)) {
			break
		}
		if fallbackReason != "" {
			telemetry.Metrics().RecordRoutingFallback(ctx, fallbackReason)
		}
		key := routing.BreakerKey(tenant, ap.ID, entry.Name, backend)
		for number := 1; number <= x.policy.MaxAttempts; number++ {
			if x.remaining() <= 0 || ctx.Err() != nil {
				x.addAttempt(usageledger.Attempt{SurfaceRef: backend.SurfaceRef, NativeModel: backend.NativeModel, Outcome: routing.OutcomeDeadline, Reason: choice.Reason})
				break backends
			}
			admission := h.allowBackend(ctx, breakers, key, x.policy)
			admission.Session = accessPointWebSocket(x.in.protocol)
			if !admission.Allowed {
				x.noteBreakerWait(admission.RetryAfter)
				x.addAttempt(usageledger.Attempt{SurfaceRef: backend.SurfaceRef, NativeModel: backend.NativeModel, Outcome: routing.OutcomeBreakerOpen, BreakerState: admission.State, Reason: choice.Reason})
				fallbackReason = routing.OutcomeBreakerOpen
				continue backends
			}
			attempt, rw, failure := h.runRouteAttempt(w, r, x, call, backend, choice.Reason, number, admission)
			if failure != nil {
				breakers.Release(key, admission)
				x.addAttempt(usageledger.Attempt{SurfaceRef: backend.SurfaceRef, NativeModel: backend.NativeModel, Outcome: routing.OutcomeBackendMissing, BreakerState: admission.State, Reason: choice.Reason})
				if held == nil && final == nil && len(order) == 1 {
					fail(w, r, failure.status, failure.code, failure.message)
					h.routeLedgerWithoutAttempt(w, r, x, failure.status)
					return
				}
				fallbackReason = routing.OutcomeBackendMissing
				continue backends
			}
			outcome, hint := x.recordAttemptOutcome(r, call, breakers, key, attempt, &lastDispatch)
			if rw.committed {
				final = attempt
				break backends
			}
			if held == nil || (outcome != routing.OutcomeNotGranted && outcome != routing.OutcomeBodyMismatch) {
				held, heldWriter = attempt, rw
			}
			if attempt.canRetry(outcome) {
				if waitRouteRetry(ctx, x, outcome, number, hint) {
					continue
				}
				if ctx.Err() != nil {
					break backends
				}
			}
			if x.policy.FallsOver(outcome) {
				fallbackReason = outcome
				continue backends
			}
			break backends
		}
	}
	h.finishRouteExchange(w, r, x, call, final, held, heldWriter)
}

func (h *ConnectedHandler) newRouteExchange(r *http.Request, tenant string, ap AccessPoint, entry AccessPointModel, in accessPointClientRequest) *routeExchange {
	x := &routeExchange{h: h, tenant: tenant, ap: ap, entry: entry, in: in, policy: entry.Routing.Effective(), backends: entry.allBackends(), started: time.Now(), header: r.Header}
	if identity := GetWIFIdentity(r.Context()); identity != nil {
		x.principal = identity.PrincipalID
	}
	for _, b := range x.backends {
		x.surfaces = append(x.surfaces, b.SurfaceRef)
	}
	x.deadline = x.started.Add(x.policy.Deadline)
	if d, ok := r.Context().Deadline(); ok && d.Before(x.deadline) {
		x.deadline = d
	}
	x.stateful = statefulBody(in.protocol, in.data, in.top)
	if entry.Cache != nil {
		x.cache = &routeCacheState{config: entry.Cache}
	}
	return x
}

func (x *routeExchange) prepareBackendOrder(ctx context.Context) []routing.Choice {
	var orderRandom func(int) int
	var prices []routing.Price
	if x.policy.Strategy == routing.StrategyLowestCost {
		prices = x.prices(ctx)
	} else {
		orderRandom = func(n int) int { return rand.IntN(n) }
	}
	var order, excluded []routing.Choice
	if x.policy.AffinityMode == routing.AffinityPrefixHash {
		affinityHash := routing.PrefixHash(x.in.data, x.policy.AffinityMaxPrefixBytes)
		order, excluded = routing.OrderWithAffinity(x.policy, x.backends, prices, orderRandom, affinityHash)
	} else {
		order, excluded = routing.Order(x.policy, x.backends, prices, orderRandom)
	}
	if x.stateful {
		if owner, ok := x.owningBackend(ctx); ok {
			// Ownership narrows eligible choices. It cannot reinstate a
			// backend that require_price excluded or substitute another.
			if slices.ContainsFunc(order, func(c routing.Choice) bool { return c.Index == owner }) {
				order = []routing.Choice{{Index: owner, Reason: "state_owner"}}
			} else {
				order = nil
			}
		}
	}
	for _, c := range excluded {
		b := x.backends[c.Index]
		x.addAttempt(usageledger.Attempt{SurfaceRef: b.SurfaceRef, NativeModel: b.NativeModel, Outcome: routing.OutcomeBackendMissing, Reason: c.Reason})
	}
	return order
}

func (h *ConnectedHandler) checkRoutedWireSupported(w http.ResponseWriter, r *http.Request, x *routeExchange, fail accessPointErrorWriter) bool {
	if len(x.entry.Backends) <= 1 {
		return true
	}
	commonWires := h.routedModelServedWires(r.Context(), x.tenant, x.entry)
	if len(commonWires) == 0 || slices.Contains(commonWires, x.in.protocol) {
		return true
	}
	paths := make([]string, 0, len(commonWires))
	for _, p := range commonWires {
		paths = append(paths, p+" ("+accessPointWirePath(p)+")")
	}
	fail(w, r, http.StatusBadRequest, "PROTOCOL_MISMATCH", fmt.Sprintf("model %q serves %s, not %s", x.entry.Name, strings.Join(paths, ", "), x.in.protocol))
	h.routeLedgerWithoutAttempt(w, r, x, http.StatusBadRequest)
	return false
}

func (h *ConnectedHandler) runRouteAttempt(
	w http.ResponseWriter,
	r *http.Request,
	x *routeExchange,
	call *accessPointCall,
	backend routing.Backend,
	reason string,
	number int,
	admission routing.Admission,
) (*routeAttempt, *routeWriter, *backendFailure) {
	attemptIn := x.in
	if hooked := x.hookedClientBody(); hooked != nil {
		attemptIn.data = hooked
	}
	attemptIn.bridge = effectiveBackendBridge(x.entry, backend)
	attempt := &routeAttempt{
		route:   x,
		backend: backend,
		reason:  reason,
		number:  number,
		breaker: admission,
		started: time.Now(),
		call:    call,
		in:      attemptIn,
	}
	attempt.in.data, attempt.in.top = nil, requestBody{} // the attempt stays in memory when its answer is held back
	ar := r.WithContext(withRouteAttempt(r.Context(), attempt))
	if number > 1 {
		if idempotency := r.Header.Get("Idempotency-Key"); idempotency != "" {
			ar.Header = r.Header.Clone()
			ar.Header.Set("Idempotency-Key", retryKey(idempotency, backend, number))
		}
	}
	attempt.req = ar
	inner, failure := h.accessPointBackendRequest(ar, x.tenant, call, backend, attemptIn)
	if failure != nil {
		return attempt, nil, failure
	}
	call.missingGrant = ""
	// A delivered AIPlex refusal is re-rendered in the caller's
	// protocol, exactly as for a single-backend model.
	native := &nativeErrorWriter{ResponseWriter: w, protocol: x.in.protocol, call: call}
	rw := &routeWriter{w: native, attempt: attempt, header: http.Header{}}
	h.ClientGateway(rw, inner)
	if !rw.decided {
		// Only a caller that has gone gets no answer. There is nothing to try again.
		attempt.classify(http.StatusOK)
		rw.committed = true
	}
	// A session that AIPlex refused after its upgrade is not classified yet.
	attempt.classify(http.StatusServiceUnavailable)
	if rw.committed {
		native.finish()
	}
	return attempt, rw, nil
}

func (x *routeExchange) recordAttemptOutcome(r *http.Request, call *accessPointCall, breakers *routing.Breakers, key string, attempt *routeAttempt, lastDispatch *string) (string, *time.Duration) {
	// Cancellation between frames can stop the reader before its next Read.
	if r.Context().Err() != nil {
		attempt.noteDeliveryFailure(true)
	}
	attempt.mu.Lock()
	outcome, upstream, hint, dispatched := attempt.outcome, attempt.upstream, attempt.retryAfter, attempt.dispatched
	attempt.mu.Unlock()
	if dispatched {
		*lastDispatch = outcome
	}
	switch {
	case outcome == routing.OutcomeNotGranted:
		x.captureMissingGrant(r, call, attempt.backend)
		breakers.Release(key, attempt.breaker)
	case outcome == routing.OutcomeBodyMismatch, outcome == routing.OutcomeOK && !dispatched:
		// Nothing was sent, or sessionOpened has told the breaker.
		breakers.Release(key, attempt.breaker)
	default:
		breakers.Record(key, x.policy, attempt.breaker, outcome, upstream)
	}
	summary := usageledger.Attempt{
		SurfaceRef:     attempt.backend.SurfaceRef,
		NativeModel:    attempt.backend.NativeModel,
		Outcome:        outcome,
		UpstreamStatus: upstream,
		DurationMS:     max(int64(0), time.Since(attempt.started).Milliseconds()),
		BreakerState:   attempt.breaker.State,
		Reason:         attempt.reason,
	}
	if hint != nil {
		ms := hint.Milliseconds()
		summary.RetryAfterMS = &ms
	}
	x.addAttempt(summary)
	return outcome, hint
}

func (x *routeExchange) captureMissingGrant(r *http.Request, call *accessPointCall, backend routing.Backend) {
	identity := GetWIFIdentity(r.Context())
	access := GetWIFAccess(r.Context())
	isOperator := identity != nil && identity.ActorID == "" &&
		(access == nil || access.Identity.ActorID == "") &&
		HasRole(access, models.RoleAdmin, models.RoleDeployer)
	if isOperator || (len(x.backends) > 0 && backend == x.backends[0]) {
		x.mu.Lock()
		if x.firstMissingGrant == "" {
			x.firstMissingGrant = call.missingGrant
		}
		x.mu.Unlock()
	}
}

func waitRouteRetry(ctx context.Context, x *routeExchange, outcome string, number int, hint *time.Duration) bool {
	var hinted time.Duration
	if hint != nil {
		hinted = *hint
	}
	wait, ok := routing.Wait(routing.Backoff(number, x.policy.BaseBackoff, x.policy.MaxBackoff, rand.Float64), hinted, hint != nil, x.policy.MaxRetryAfter, x.remaining())
	if !ok {
		return false
	}
	telemetry.Metrics().RecordRoutingRetry(ctx, outcome)
	timer := time.NewTimer(wait)
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		timer.Stop()
		return false
	}
}

func (h *ConnectedHandler) finishRouteExchange(w http.ResponseWriter, r *http.Request, x *routeExchange, call *accessPointCall, final, held *routeAttempt, heldWriter *routeWriter) {
	if final == nil {
		if heldWriter == nil {
			// No backend could be asked (all circuit breakers open, the
			// deadline passed or no backend resolved).
			h.routeUnavailable(w, r, x)
			return
		}
		// The exchange ends with the last answer that was held back:
		// the last upstream error, in the provider's own shape.
		call.missingGrant = ""
		if held.outcome == routing.OutcomeNotGranted || held.outcome == routing.OutcomeBodyMismatch {
			x.mu.Lock()
			call.missingGrant = x.firstMissingGrant
			x.mu.Unlock()
		}
		writer := &nativeErrorWriter{ResponseWriter: w, protocol: x.in.protocol, call: call}
		heldWriter.w = writer
		heldWriter.replay()
		writer.finish()
		final = held
	}
	x.finalize(final)
}

// routeUnavailable answers when no backend could be tried, and records it.
func (h *ConnectedHandler) routeUnavailable(w http.ResponseWriter, r *http.Request, x *routeExchange) {
	h.routeLedgerWithoutAttempt(w, r, x, http.StatusServiceUnavailable)
	x.decorate(w.Header())
	x.mu.Lock()
	wait := x.breakerWait
	x.mu.Unlock()
	w.Header().Set("Retry-After", retryAfterSeconds(wait))
	refuseNative(w, x.in.protocol, http.StatusServiceUnavailable, "NO_BACKEND_AVAILABLE", fmt.Sprintf("model %q has no backend available right now; retry later", x.entry.Name))
}

// routeLedgerWithoutAttempt records an exchange that never reached a
// managed handler.
func (h *ConnectedHandler) routeLedgerWithoutAttempt(w http.ResponseWriter, r *http.Request, x *routeExchange, status int) {
	_, _, usage := h.beginUsage(&discardWriter{header: http.Header{}, status: status}, r, x.tenant, usageledger.PlaneLLM, x.backends[0].SurfaceRef)
	if usage == nil {
		x.span.SetStatus(codes.Error, "")
		return
	}
	usage.writer.WriteHeader(status)
	usage.set(func(rec *usageledger.Record) { rec.Provider = "" })
	attempt := &routeAttempt{route: x, backend: x.backends[0], outcome: routing.OutcomeBackendMissing}
	usage.route = attempt
	usage.finish()
	x.finalize(attempt)
}

// discardWriter records a status for a ledger capture that writes nothing.
type discardWriter struct {
	header http.Header
	status int
}

func (d *discardWriter) Header() http.Header         { return d.header }
func (d *discardWriter) WriteHeader(int)             {}
func (d *discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// deliver is called by an attempt's usage capture instead of submitting.
func (a *routeAttempt) deliver(d *deliveredRecord) {
	a.mu.Lock()
	a.record = d
	a.mu.Unlock()
	a.route.mu.Lock()
	a.route.delivered = append(a.route.delivered, d)
	a.route.mu.Unlock()
}

// finalize submits one ledger record for the exchange (the record of the
// attempt that answered the caller, with the routing summary) and ends the
// spans of the other attempts.
func (x *routeExchange) finalize(final *routeAttempt) {
	x.mu.Lock()
	delivered := append([]*deliveredRecord(nil), x.delivered...)
	attempts := append([]usageledger.Attempt(nil), x.attempts...)
	cache, sent := x.cache, x.sent
	x.mu.Unlock()
	final.mu.Lock()
	chosen := final.record
	final.mu.Unlock()
	var hooks *usageledger.HookSummary
	for _, d := range delivered {
		if d.record.Hooks != nil {
			if hooks == nil {
				hooks = &usageledger.HookSummary{Results: []usageledger.HookResult{}}
			}
			hooks.Merge(d.record.Hooks)
		}
		if d != chosen {
			endAttemptSpan(d.span, d.record)
		}
	}
	x.span.SetAttributes(attribute.String(telemetry.AttrRoutingStrategy, x.policy.Strategy), attribute.Int(telemetry.AttrRoutingAttempts, len(attempts)))
	if final.backend.SurfaceRef != "" && final.outcome != routing.OutcomeBackendMissing {
		x.span.SetAttributes(attribute.String(telemetry.AttrRoutingBackend, final.backend.SurfaceRef))
	}
	if cache != nil && cache.info != nil {
		x.span.SetAttributes(attribute.String(telemetry.AttrCacheStatus, cache.info.Status))
	}
	if chosen == nil {
		return
	}
	record := chosen.record
	record.NotSent = record.NotSent && !sent
	record.Attempts = attempts
	record.RoutingStrategy = x.policy.Strategy
	if final.outcome != routing.OutcomeBackendMissing {
		record.Backend = &usageledger.BackendRef{SurfaceRef: final.backend.SurfaceRef, NativeModel: final.backend.NativeModel}
	}
	if cache != nil && cache.info != nil {
		info := *cache.info
		record.Cache = &info
	}
	if hooks != nil {
		withheld := record.Hooks.Withheld()
		hooks.ResponseWithheld = &withheld
		record.Hooks = hooks
	}
	// The record covers the whole exchange: every attempt and wait. Its
	// span is the exchange's "aiplex.route" span, the parent of every
	// attempt's CLIENT span.
	record.StartedAt = x.started.UTC()
	// A held response can be replayed after a wait and skipped retries.
	// Its original attempt ended before the caller saw the response.
	record.FinishedAt = time.Now().UTC()
	if record.FinishedAt.Before(record.StartedAt) {
		record.FinishedAt = record.StartedAt
	}
	record.LatencyMS = record.FinishedAt.Sub(record.StartedAt).Milliseconds()
	record.TraceID, record.SpanID = x.span.SpanContext().TraceID().String(), x.span.SpanContext().SpanID().String()
	if record.Status != usageledger.StatusOK {
		x.span.SetStatus(codes.Error, "")
	}
	chosen.submit(record)
}

// endAttemptSpan ends the CLIENT span of an attempt that did not answer the
// caller. Its metrics are the routing metrics; it adds no exchange metrics.
func endAttemptSpan(span trace.Span, record usageledger.Record) {
	if span == nil {
		return
	}
	span.SetName("attempt " + record.Operation)
	span.SetAttributes(attribute.String(telemetry.AttrRoutingBackend, record.ResourceID), attribute.Int("http.response.status_code", record.HTTPStatus))
	if record.Status != usageledger.StatusOK {
		span.SetStatus(codes.Error, "")
	}
	span.End(trace.WithTimestamp(record.FinishedAt))
}

// attemptSpanAttributes adds an attempt's routing attributes to its CLIENT
// span (called by the usage capture as the span ends).
func (a *routeAttempt) spanAttributes() []attribute.KeyValue {
	a.mu.Lock()
	defer a.mu.Unlock()
	attrs := []attribute.KeyValue{
		attribute.String(telemetry.AttrRoutingBackend, a.backend.SurfaceRef),
		attribute.String(telemetry.AttrRoutingBreakerState, a.breaker.State),
		attribute.Int(telemetry.AttrRoutingAttempt, a.number),
	}
	if a.outcome != "" {
		attrs = append(attrs, attribute.String(telemetry.AttrRoutingOutcome, a.outcome))
	}
	if a.retryAfter != nil {
		attrs = append(attrs, attribute.Int64(telemetry.AttrRoutingRetryAfterMS, a.retryAfter.Milliseconds()))
	}
	return attrs
}

// ── request hooks across attempts ─────────────────────────────────────────

// errRouteBodyMismatch refuses an attempt whose request differs from the
// first attempt's in more than the model name, so the hooked body cannot be
// reused without running the hooks again.
var errRouteBodyMismatch = &modelapi.HookRefusal{Status: http.StatusServiceUnavailable, Code: "ROUTE_BODY_MISMATCH", Message: "this backend needs a different request body; it was skipped"}

// withoutModel blanks the top-level model or Business AI Code experience (and
// entitlement.userTier) of a JSON body, when present.
func withoutModel(body []byte) ([]byte, string, string, bool) {
	if model, err := bodyModel(body); err == nil {
		if out, err := rewriteBodyModel(body, ""); err == nil {
			return out, model, "", false
		}
	}
	if exp, err := bodyBusinessAICodeExperience(body); err == nil {
		if out, err := rewriteBusinessAICodeExperience(body, "_"); err == nil {
			tier := ""
			if t, tErr := bodyBusinessAICodeUserTier(out); tErr == nil {
				if out2, rErr := rewriteBusinessAICodeUserTier(out, "_"); rErr == nil {
					out = out2
					tier = t
				}
			}
			return out, exp, tier, true
		}
	}
	return body, "", "", false
}

// clientWireHookFormat maps the caller's access-point wire request to its
// canonical hook extraction format, or "" when no canonical extractor covers it.
func clientWireHookFormat(in accessPointClientRequest) string {
	switch in.protocol {
	case WireGenAI:
		switch in.method {
		case "generateContent", "streamGenerateContent", "countTokens", "computeTokens":
			return hooks.FormatGemini
		}
	case WireBusinessAICode:
		switch in.method {
		case "generateContent", "streamGenerateContent":
			return hooks.FormatGemini
		}
	case WireOpenAIChat:
		return hooks.FormatOpenAIChat
	case WireOpenAIResponses:
		return hooks.FormatOpenAIResponses
	case WireAnthropic:
		return hooks.FormatAnthropicMessages
	case WireOpenAIEmbeddings, WireOpenAIModerations:
		return hooks.FormatOpenAIEmbeddings
	case WireBedrockConverse:
		return hooks.FormatBedrockConverse
	case WireBedrockInvoke:
		if anthropicShapedBody(in.data) {
			return hooks.FormatAnthropicMessages
		}
	}
	return ""
}

func (a *routeAttempt) retranslateBackendBody(surface modelapi.Surface, currentBackendBody, canonicalOut []byte) ([]byte, error) {
	if a == nil || a.route == nil || a.route.h == nil || a.req == nil {
		return nil, errors.New("route attempt unavailable")
	}
	cloned := a.req.Clone(a.req.Context())
	copiedURL := *a.req.URL
	cloned.URL = &copiedURL
	cloned.Header = a.req.Header.Clone()
	updatedIn := a.in
	updatedIn.data = canonicalOut
	inner, failure := a.route.h.accessPointBackendRequest(cloned, a.route.tenant, a.call, a.backend, updatedIn)
	if failure != nil {
		return nil, fmt.Errorf("%s: %s", failure.code, failure.message)
	}
	local := strings.TrimPrefix(inner.URL.Path, "/api/v1/llm/gateway/"+a.backend.SurfaceRef)
	limit := effectiveSurfaceMaxBody(surface, a.route.h.maxModelBodyBytes())
	_, translated, err := clientNativePathWithLimit(surface, inner, local, limit)
	if err != nil {
		return nil, err
	}
	retranslated := translated
	if retranslated == nil {
		retranslated, err = io.ReadAll(io.LimitReader(inner.Body, limit+1))
		if err != nil || int64(len(retranslated)) > limit {
			return nil, errors.New("retranslated body exceeds limit")
		}
	}
	if err := modelapi.ValidateJSON(retranslated); err != nil {
		return nil, err
	}
	return preserveBackendMutations(surface, a.in.protocol, currentBackendBody, retranslated)
}

func preserveBackendMutations(surface modelapi.Surface, clientWire string, currentBackendBody, retranslated []byte) ([]byte, error) {
	out, err := preserveStreamIncludeUsage(currentBackendBody, retranslated)
	if err != nil {
		return nil, err
	}
	if surface.IsBusinessAICode() && clientWire == WireBusinessAICode {
		return normalizeBusinessAICodeTransformedBody(out, currentBackendBody)
	}
	return out, nil
}

func normalizeBusinessAICodeTransformedBody(body, currentBackendBody []byte) ([]byte, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		return nil, errors.New("JSON object required")
	}
	needRewrite := false
	if _, err := bodyBusinessAICodeUserTier(body); err != nil {
		if tier, tErr := bodyBusinessAICodeUserTier(currentBackendBody); tErr == nil {
			rawEnt, hasEnt := doc["entitlement"]
			if hasEnt && !bytes.Equal(bytes.TrimSpace(rawEnt), []byte("null")) {
				return nil, err
			}
			encodedTier, mErr := json.Marshal(map[string]string{"userTier": tier})
			if mErr != nil {
				return nil, mErr
			}
			doc["entitlement"] = encodedTier
			needRewrite = true
		}
	}
	for _, pair := range [][2]string{
		{"systemInstruction", "system_instruction"},
		{"toolConfig", "tool_config"},
		{"generationConfig", "generation_config"},
	} {
		camel, snake := pair[0], pair[1]
		_, hasC := doc[camel]
		sRaw, hasS := doc[snake]
		if hasC && hasS {
			return nil, fmt.Errorf("conflicting %s and %s", camel, snake)
		}
		if hasS {
			doc[camel] = sRaw
			delete(doc, snake)
			needRewrite = true
		}
	}
	if !needRewrite {
		return body, nil
	}
	normalized, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return normalized, modelapi.ValidateJSON(normalized)
}

func preserveStreamIncludeUsage(currentBackendBody, retranslated []byte) ([]byte, error) {
	if !hasStreamIncludeUsage(currentBackendBody) || hasStreamIncludeUsage(retranslated) {
		return retranslated, nil
	}
	return injectStreamIncludeUsage(retranslated)
}

func hasStreamIncludeUsage(body []byte) bool {
	var doc struct {
		StreamOptions *struct {
			IncludeUsage *bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	return json.Unmarshal(body, &doc) == nil && doc.StreamOptions != nil && doc.StreamOptions.IncludeUsage != nil && *doc.StreamOptions.IncludeUsage
}

func injectStreamIncludeUsage(body []byte) ([]byte, error) {
	d := json.NewDecoder(bytes.NewReader(body))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("JSON object required")
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil, err
		}
		var raw json.RawMessage
		if err = d.Decode(&raw); err != nil {
			return nil, err
		}
		if key != "stream_options" {
			continue
		}
		end := int(d.InputOffset())
		start := end - len(raw)
		var members map[string]json.RawMessage
		if json.Unmarshal(raw, &members) != nil || start < 0 || body[start] != '{' {
			return nil, errors.New("stream_options must be an object")
		}
		insert := `"include_usage":true`
		if len(members) > 0 {
			insert += ","
		}
		out := append(append(append([]byte(nil), body[:start+1]...), insert...), body[start+1:]...)
		return out, modelapi.ValidateJSON(out)
	}
	return injectTopLevelJSONField(body, "stream_options", map[string]bool{"include_usage": true})
}

func injectTopLevelJSONField(body []byte, name string, val any) ([]byte, error) {
	d := json.NewDecoder(bytes.NewReader(body))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, errors.New("JSON object required")
	}
	hasMembers := d.More()
	open := bytes.IndexByte(body, '{')
	if open < 0 {
		return nil, errors.New("JSON object required")
	}
	encodedKey, err := json.Marshal(name)
	if err != nil {
		return nil, err
	}
	encodedVal, err := json.Marshal(val)
	if err != nil {
		return nil, err
	}
	insert := string(encodedKey) + ":" + string(encodedVal)
	if hasMembers {
		insert += ","
	}
	out := append(append(append([]byte(nil), body[:open+1]...), insert...), body[open+1:]...)
	return out, modelapi.ValidateJSON(out)
}

// routedRequest runs the request hooks of a routed exchange once: the first
// attempt runs them (with the union of every backend's surface policies) and
// retains the canonical client-wire body; later attempts reuse it without
// cross-wire body_mismatch while recomputing their own response-hook plan.
func (m *modelHooks) routedRequest(ctx context.Context, x modelapi.HookExchange, body []byte, run func() ([]byte, bool, error)) ([]byte, bool, error) {
	rx := m.route
	rx.mu.Lock()
	prior := rx.hooks
	rx.mu.Unlock()
	if prior == nil {
		return m.routedFirstAttempt(ctx, x, body, run)
	}
	return m.routedRetryAttempt(ctx, x, body, prior)
}

func (m *modelHooks) routedFirstAttempt(ctx context.Context, x modelapi.HookExchange, body []byte, run func() ([]byte, bool, error)) ([]byte, bool, error) {
	rx := m.route
	if err := m.load(ctx, m.target()); err != nil {
		return nil, false, &modelapi.HookRefusal{Status: http.StatusServiceUnavailable, Code: hooks.CodeUnavailableConfig, Message: "hook policies are unavailable; the request was refused"}
	}
	if len(m.resolved.Hooks) == 0 {
		return body, false, nil
	}
	m.meta.Operation, m.meta.Provider, m.meta.Model = x.Operation.ID, x.Surface.ProviderID(), x.Metadata.Model
	m.format = modelHookFormat(x.Surface, x.Operation, body)
	m.streaming = streamingRequest(x.Operation, body)
	clientFormat := clientWireHookFormat(rx.in)
	if clientFormat == "" || len(rx.in.data) == 0 {
		out, inspect, err := run()
		if err == nil && len(m.resolved.Hooks) > 0 {
			rx.mu.Lock()
			if rx.hooks == nil {
				rx.hooks = &routeHooks{in: append([]byte(nil), body...), out: append([]byte(nil), out...), inspect: inspect, m: *m}
			}
			rx.mu.Unlock()
		}
		return out, inspect, err
	}
	inspectResponse, err := m.planResponseInspection(ctx)
	if err != nil {
		return nil, false, err
	}
	canonicalOut := rx.in.data
	backendBody := body
	if m.resolved.HasPhase(hooks.PhaseRequest) {
		content, extractErr := hooks.ExtractRequest(clientFormat, rx.in.data)
		out := hooks.Run(ctx, m.h.hookRuntime(m.tenant), m.resolved, m.meta, hooks.PhaseRequest, content, extractErr)
		m.record(ctx, out)
		if out.Refused() {
			return nil, false, refusal(out)
		}
		if out.Action == hooks.Transform {
			canonicalOut = out.Body
			attempt := routeAttemptFrom(ctx)
			retranslated, reErr := attempt.retranslateBackendBody(x.Surface, body, canonicalOut)
			if reErr != nil {
				if attempt != nil {
					attempt.set(func(a *routeAttempt) { a.bodyMismatch = true })
				}
				return nil, false, errRouteBodyMismatch
			}
			backendBody = retranslated
		}
	}
	rx.mu.Lock()
	if rx.hooks == nil {
		rx.hooks = &routeHooks{
			canonical:    true,
			canonicalOut: bytes.Clone(canonicalOut),
			resolved:     m.resolved,
		}
	}
	rx.mu.Unlock()
	return backendBody, inspectResponse, nil
}

func (m *modelHooks) routedRetryAttempt(ctx context.Context, x modelapi.HookExchange, body []byte, prior *routeHooks) ([]byte, bool, error) {
	if prior.canonical {
		m.resolved = prior.resolved
		m.loaded = true
		m.meta.Operation, m.meta.Provider, m.meta.Model = x.Operation.ID, x.Surface.ProviderID(), x.Metadata.Model
		m.format = modelHookFormat(x.Surface, x.Operation, body)
		m.streaming = streamingRequest(x.Operation, body)
		inspectResponse, err := m.planResponseInspection(ctx)
		if err != nil {
			return nil, false, err
		}
		return body, inspectResponse, nil
	}
	m.resolved = prior.m.resolved
	m.loaded = true
	current, model, tier, aicode := withoutModel(body)
	first, _, firstTier, firstAICode := withoutModel(prior.in)
	if aicode != firstAICode || (tier != "") != (firstTier != "") || !bytes.Equal(current, first) {
		if a := routeAttemptFrom(ctx); a != nil {
			a.set(func(a *routeAttempt) { a.bodyMismatch = true })
		}
		return nil, false, errRouteBodyMismatch
	}
	out := prior.out
	if model != "" {
		var (
			rewritten []byte
			err       error
		)
		if aicode {
			rewritten, err = rewriteBusinessAICodeExperience(out, model)
			if err == nil && tier != "" {
				rewritten, err = rewriteBusinessAICodeUserTier(rewritten, tier)
			}
		} else {
			rewritten, err = rewriteBodyModel(out, model)
		}
		if err != nil {
			if a := routeAttemptFrom(ctx); a != nil {
				a.set(func(a *routeAttempt) { a.bodyMismatch = true })
			}
			return nil, false, errRouteBodyMismatch
		}
		out = rewritten
	}
	m.meta.Operation, m.meta.Provider, m.meta.Model = x.Operation.ID, x.Surface.ProviderID(), x.Metadata.Model
	m.format = modelHookFormat(x.Surface, x.Operation, out)
	m.streaming = streamingRequest(x.Operation, out)
	inspectResponse, err := m.planResponseInspection(ctx)
	if err != nil {
		return nil, false, err
	}
	return append([]byte(nil), out...), inspectResponse, nil
}
