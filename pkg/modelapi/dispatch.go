package modelapi

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// DispatchOutcome describes one upstream dispatch for a routing layer that
// decides whether the exchange may be retried or moved to another backend.
// It carries no body.
type DispatchOutcome struct {
	// NotSent is true when the request provably never left: the transport
	// failed before a connection to the provider was established, so no
	// request byte was written.
	NotSent bool
	// Err is the transport error; nil when a response was read.
	Err error
	// Status and Header are the provider's response status and headers.
	Status int
	Header http.Header
}

// do sends one upstream request. A transport failure before any connection
// was obtained is reported as not sent; anything later (including a failure
// while writing the request or waiting for headers) may have reached the
// provider and is not.
func (g *Gateway) do(request *http.Request) (*http.Response, bool, error) {
	traced, connected := execution.ConnectionTrace(request.Context())
	request = request.WithContext(traced)
	// #nosec G704 -- requests are built by this gateway for the operator-configured surface origin
	response, err := g.client.Do(request)
	notSent := err != nil && !connected()
	if observe := g.options.ObserveDispatch; observe != nil {
		outcome := DispatchOutcome{NotSent: notSent, Err: err}
		if err == nil {
			outcome.Status, outcome.Header = response.StatusCode, response.Header.Clone()
		}
		observe(request.Context(), outcome)
	}
	if onError := g.options.ObserveStreamReadError; onError != nil && err == nil && response.StatusCode/100 == 2 {
		media, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
		if media == "text/event-stream" || media == "application/vnd.amazon.eventstream" {
			response.Body = &observedStreamBody{ReadCloser: response.Body, onError: onError}
		}
	}
	return response, notSent, err
}

// A response head decides whether bytes may be forwarded. Only the body
// can report a later transport failure. Observe at the read boundary so
// a downstream write error cannot be mistaken for an upstream failure.
type observedStreamBody struct {
	io.ReadCloser
	onError func()
}

func (b *observedStreamBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && b.onError != nil {
		b.onError()
		b.onError = nil
	}
	return n, err
}

// transportResult is the execution result of a failed upstream round trip.
func transportResult(err error, notSent bool) execution.Result {
	return execution.Result{Err: err, NotSent: notSent}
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
