package modelapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/providerlimits"
)

// DispatchOutcome describes one upstream dispatch for a routing layer that
// decides whether the exchange may be retried or moved to another backend.
// It carries no body.
type DispatchOutcome struct {
	// NotSent is true when the request provably never left: the transport
	// failed before a connection to the provider was established, so no
	// request byte was written.
	NotSent bool
	// Err is the *execution.UpstreamError; nil when a response was read.
	Err error
	// Status and Header are the provider's response status and headers.
	Status int
	Header http.Header
}

// send makes the call. Without an answer of the provider, or with one that refuses
// AIPlex's credential, the caller gets an error; any other is left to answer.
func (x *exchange) send(request *http.Request, answer func()) {
	if failure := x.do(request); failure != nil {
		_ = x.run.finish(execution.Result{Err: failure, NotSent: failure.NotSent})
		told := *failure
		told.NotSent = failure.NotSent && !x.g.options.SentBefore
		refuseUpstream(x.w, x.r, told.Refusal())
		return
	}
	defer func() { _ = x.response.Body.Close() }() // peekBody replaces the body
	if provider := x.g.surface.Provider; provider != nil && x.g.options.ObserveLimits != nil {
		x.g.options.ObserveLimits(x.r.Context(), x.owner, providerlimits.Parse(provider.ID, x.response.StatusCode, x.response.Header, time.Now()))
	}
	if x.g.handleUpstreamAuth(x.w, x.r, x.run, x.response) {
		return
	}
	x.g.noteRejectionClass(x.r, x.response)
	answer()
}

// do sends the request. It reports the outcome, and a failure before the response
// head, to the host. A failure in the body is reported by the relay that meets it.
func (x *exchange) do(request *http.Request) *execution.UpstreamError {
	ctx, trace := execution.TraceDispatch(request.Context())
	x.trace = trace
	letGo := sendOnce(request)
	// #nosec G704 -- requests are built by this gateway for the operator-configured surface origin
	response, err := x.g.client.Do(request.WithContext(ctx))
	letGo()
	x.metadata.RequestBody = nil
	var failure *execution.UpstreamError
	var outcome DispatchOutcome
	if err != nil {
		failure = trace.SendFailed(ctx, err)
		outcome.NotSent, outcome.Err = failure.NotSent, failure
	} else {
		outcome.Status, outcome.Header = response.StatusCode, response.Header.Clone()
	}
	if observe := x.g.options.ObserveDispatch; observe != nil {
		observe(ctx, outcome)
	}
	if failure != nil {
		x.report(failure.Kind(), failure)
		return failure
	}
	if response.StatusCode/100 == 2 {
		_ = x.r.Body.Close() // no other attempt can follow, so nothing needs its content
	}
	response.Body = trace.Body(ctx, response)
	x.response = response
	return nil
}

// sendOnce makes a request let go of its body once it is sent. Only a connection that
// breaks before the provider answers needs the body again, so letGo must be called when
// Do has returned. The request itself stays in memory until the answer has ended.
func sendOnce(request *http.Request) (letGo func()) {
	again := request.GetBody
	if again == nil || request.Body == http.NoBody {
		return func() {} // the body is a file, or there is none
	}
	request.Body = execution.ReadOnce(request.Body)
	request.GetBody = func() (io.ReadCloser, error) {
		body, err := again()
		if err != nil {
			return nil, err
		}
		return execution.ReadOnce(body), nil
	}
	return func() { again = nil }
}

// CachedResponse is a stored provider answer served without upstream I/O.
type CachedResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// CacheStore keeps one successful, complete, non-streamed provider response
// (before response hooks). It is called only after the response was observed
// and settled and the response hooks allowed it.
type CacheStore func(status int, header http.Header, body []byte)

// ResponseCache is the exact-match response cache seam. Lookup runs after
// capacity admission, the request hooks and the quota lease, with the body
// that would be dispatched. It returns a hit to serve, or a store function
// for a miss that may be kept (nil when the exchange is not cacheable).
type ResponseCache interface {
	Lookup(ctx context.Context, x HookExchange, body []byte) (*CachedResponse, CacheStore)
}

// cacheLookup consults the cache, if any.
func (g *Gateway) cacheLookup(r *http.Request, op Operation, metadata Metadata, body []byte) (*CachedResponse, CacheStore) {
	if g.options.Cache == nil {
		return nil, nil
	}
	return g.options.Cache.Lookup(r.Context(), HookExchange{Surface: g.Surface(), Operation: op, Metadata: metadata}, body)
}

// serveCached answers from the cache. The quota lease (already admitted) is
// claimed and settled as one request with zero provider consumption, then the
// response hooks run on the stored answer as on any other response.
func (g *Gateway) serveCached(w http.ResponseWriter, r *http.Request, op Operation, metadata Metadata, run *executionRun, inspect bool, hit *CachedResponse) {
	if err := g.beforeDispatch(r.Context(), run); err != nil {
		writeExecutionError(w, err)
		return
	}
	if err := run.finish(execution.Result{StatusCode: hit.Status, ResponseComplete: true, Cached: true}); err != nil {
		writeExecutionError(w, err)
		return
	}
	data := hit.Body
	if inspect && g.options.Hooks != nil {
		mediaType, _, _ := strings.Cut(hit.Header.Get("Content-Type"), ";")
		mediaType = strings.TrimSpace(mediaType)
		out, err := g.options.Hooks.Response(r.Context(), HookExchange{Surface: g.Surface(), Operation: op, Metadata: metadata}, mediaType, data)
		if err != nil {
			writeHookRefusal(w, err)
			return
		}
		data = out
	}
	if shouldUnwrapEnvelopeResponse(r.Context(), g.surface) {
		data = UnwrapBusinessAICodeJSON(data)
	}
	for _, key := range []string{"Content-Type"} {
		if v := hit.Header.Values(key); len(v) > 0 {
			w.Header()[key] = append([]string(nil), v...)
		}
	}
	w.Header().Del("Content-Length")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(hit.Status)
	_, _ = w.Write(data)
}
