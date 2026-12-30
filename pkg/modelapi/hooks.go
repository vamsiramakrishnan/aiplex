package modelapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// ContentHooks is the request-hook seam of the native gateway. It is called
// at exactly two points of one exchange:
//
//   - Request, once, after authorization and capacity admission and before
//     any quota lease, credential acquisition or upstream I/O. It returns the
//     body to dispatch (the caller's bytes unchanged unless a hook
//     transformed them) and whether the response must be inspected.
//   - Response, once, on the complete successful response (a buffered
//     stream included) before any byte of it reaches the caller.
//
// A *HookRefusal error refuses the exchange with its status and code. Any
// other error refuses it with 503 (fail closed).
type ContentHooks interface {
	Request(ctx context.Context, x HookExchange, body []byte) (out []byte, inspectResponse bool, err error)
	Response(ctx context.Context, x HookExchange, mediaType string, body []byte) ([]byte, error)
}

// StreamHooks is optional for hooks that can inspect an event stream while it
// is delivered. StreamInspector is asked once for a successful
// text/event-stream answer that must be inspected. A nil inspector keeps the
// buffered path: Response is called with the whole stream.
type StreamHooks interface {
	StreamInspector(ctx context.Context, x HookExchange, mediaType string) StreamInspector
}

// StreamInspector reads one stream in the order it arrives. Push takes the next
// bytes and returns those that may reach the caller; it must not keep the slice
// it is given, which is valid only during the call. Close is called after a
// stream that ended as it should and returns what is still held. Abort is called
// instead for a stream that broke off or whose caller left. Neither is called
// after a refusal. A non-nil error refuses the exchange: a *HookRefusal with its
// status and code, any other with 503 (fail closed).
type StreamInspector interface {
	Push(ctx context.Context, p []byte) ([]byte, error)
	Close(ctx context.Context) ([]byte, error)
	Abort(ctx context.Context)
}

// ErrorResponseHooks is optional for policies requiring complete inspection.
// Native provider error bodies are outside model response extractors. Returning
// true requests a static response in their place, preserving status/retry and
// execution accounting. It must not classify uninspected errors as PII-free.
type ErrorResponseHooks interface {
	WithholdErrorResponse(context.Context, HookExchange) bool
}

// ResponseObserver is optional for hooks that look at successful answers which
// nobody inspects. It cannot change or refuse an answer: it returns nothing and
// is given its own copy of the body. It runs on the goroutine of the request, so
// the answer waits for it. An answer read as a whole is given with whole true.
// A relayed one (a stream or a raw body) is announced with a nil body and whole
// false, before the relay starts. WantsResponse is asked first.
type ResponseObserver interface {
	WantsResponse(ctx context.Context, x HookExchange) bool
	ObserveResponse(ctx context.Context, x HookExchange, mediaType string, body []byte, whole bool)
}

// HookExchange describes the exchange to the hooks without content.
type HookExchange struct {
	Surface   Surface
	Operation Operation
	Metadata  Metadata
}

// HookRefusal is a hook decision to refuse the exchange. Message is safe to
// show the caller; it never contains request or response content.
type HookRefusal struct {
	Status  int
	Code    string
	Message string
}

func (e *HookRefusal) Error() string { return e.Code + ": " + e.Message }

// observe shows a successful answer that is not inspected to hooks that ask for
// it. data is read only if whole.
func (x *exchange) observe(data []byte, whole bool) {
	observer, ok := x.g.options.Hooks.(ResponseObserver)
	if !ok {
		return
	}
	exchanged := HookExchange{Surface: x.g.Surface(), Operation: x.op, Metadata: x.metadata}
	if !observer.WantsResponse(x.r.Context(), exchanged) {
		return
	}
	var body []byte
	if whole {
		body = bytes.Clone(data)
	}
	observer.ObserveResponse(x.r.Context(), exchanged, x.mediaType(), body, whole)
}

// writeHookRefusal answers in AIPlex's JSON error shape ({"code","message"}),
// which an access point re-renders in the caller's own protocol.
func writeHookRefusal(w http.ResponseWriter, err error) {
	refusal := refusalOf(err)
	body, _ := json.Marshal(map[string]string{"code": refusal.Code, "message": refusal.Message})
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	errorcode.Set(w.Header(), refusal.Code)
	w.WriteHeader(refusal.Status)
	_, _ = w.Write(body)
}

// refusalOf is the refusal that an error of the hooks stands for. Anything that
// is not a well formed *HookRefusal is an unavailable check.
func refusalOf(err error) *HookRefusal {
	var typed *HookRefusal
	if errors.As(err, &typed) && typed.Status >= 400 && typed.Status <= 599 {
		return typed
	}
	return &HookRefusal{Status: http.StatusServiceUnavailable, Code: "HOOK_UNAVAILABLE", Message: "a content policy check is unavailable; the request was refused"}
}

// writeDispatchError writes a refusal from prepareDispatch.
func writeDispatchError(w http.ResponseWriter, err error) {
	var refusal *HookRefusal
	if errors.As(err, &refusal) {
		writeHookRefusal(w, err)
		return
	}
	writeExecutionError(w, err)
}

// withholdError keeps an uninspected error of the provider, and the headers that
// could echo its content, from the caller. Refused credentials and redirects are
// handled before.
func (x *exchange) withholdError() bool {
	if x.response.StatusCode < 400 {
		return false
	}
	hooks, ok := x.g.options.Hooks.(ErrorResponseHooks)
	if !ok || !hooks.WithholdErrorResponse(x.r.Context(), HookExchange{Surface: x.g.Surface(), Operation: x.op, Metadata: x.metadata}) {
		return false
	}
	x.acknowledgeError()
	if values := x.response.Header.Values("Retry-After"); len(values) == 1 {
		value := strings.TrimSpace(values[0])
		if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
			x.w.Header().Set("Retry-After", strconv.FormatUint(seconds, 10))
		} else if date, err := http.ParseTime(value); err == nil {
			x.w.Header().Set("Retry-After", date.UTC().Format(http.TimeFormat))
		}
	}
	writeHookRefusal(x.w, &HookRefusal{Status: x.response.StatusCode, Code: "UPSTREAM_ERROR_WITHHELD", Message: "the upstream provider returned an error; its uninspected response body was withheld by the content policy"})
	return true
}

// prepareDispatch is the request side of an exchange: capacity admission,
// then the request hooks, then the quota lease (on the body that will be
// sent). A hook refusal therefore never reserves quota.
func (g *Gateway) prepareDispatch(r *http.Request, trusted contracts.RequestContext, op Operation, metadata Metadata, body []byte) ([]byte, bool, execution.Lease, error) {
	if err := g.admit(r, trusted, op, metadata); err != nil {
		return body, false, nil, err
	}
	inspect := false
	if g.options.Hooks != nil {
		out, wantResponse, err := g.options.Hooks.Request(r.Context(), HookExchange{Surface: g.Surface(), Operation: op, Metadata: metadata}, body)
		if err != nil {
			return body, false, nil, err
		}
		body, inspect = out, wantResponse
	}
	lease, err := g.lease(r, trusted, op, metadata, body)
	return body, inspect, lease, err
}

// sessionHooks refuses a WebSocket session when hooks apply to it: client
// messages are not inspected one by one, so a session on a hooked surface
// is refused at connect, before the upgrade.
func (g *Gateway) sessionHooks(w http.ResponseWriter, r *http.Request, op Operation, metadata Metadata) bool {
	if g.options.Hooks == nil {
		return true
	}
	if _, _, err := g.options.Hooks.Request(r.Context(), HookExchange{Surface: g.Surface(), Operation: op, Metadata: metadata}, nil); err != nil {
		writeHookRefusal(w, err)
		return false
	}
	return true
}

// bufferWriter collects a response that must be inspected before delivery.
type bufferWriter struct {
	header http.Header
	buf    bytes.Buffer
	limit  int64
}

func (b *bufferWriter) Header() http.Header { return b.header }
func (b *bufferWriter) WriteHeader(int)     {}
func (b *bufferWriter) Flush()              {}
func (b *bufferWriter) Write(p []byte) (int, error) {
	if int64(b.buf.Len()+len(p)) > b.limit {
		return 0, errBodyTooLarge
	}
	return b.buf.Write(p)
}

// serveInspected is the response side of an exchange whose response hooks
// apply: the successful response is read completely (a stream through the
// same observers as an unbuffered one, so metering is unchanged), handed
// to the response hooks, and only then written. A stream that broke is refused
// with a status, because none of it has reached the caller. Hooks that can
// inspect a stream as it arrives take serveIncremental instead.
func (x *exchange) serveInspected(store CacheStore) {
	if inspector := x.streamInspector(); inspector != nil {
		x.serveIncremental(inspector)
		return
	}
	var data []byte
	var broken *fault
	if x.streams() {
		data, broken = x.bufferEvents()
	} else {
		data, broken = x.acknowledge()
	}
	if broken != nil {
		x.endBroken(broken)
		return
	}
	out, err := x.g.options.Hooks.Response(x.r.Context(), HookExchange{Surface: x.g.Surface(), Operation: x.op, Metadata: x.metadata}, x.mediaType(), data)
	if err != nil {
		writeHookRefusal(x.w, err)
		return
	}
	if x.isJSON() {
		// The provider's answer is kept as it came (the response hooks run
		// again on every hit); a denied answer is never kept.
		x.keep(store, data)
	}
	if shouldUnwrapEnvelopeResponse(x.r.Context(), x.g.surface) {
		switch {
		case x.streams():
			out = unwrapBusinessAICodeSSEStream(out)
		case x.isJSON():
			out = UnwrapBusinessAICodeJSON(out)
		}
	}
	x.deliver(out)
}

// bufferEvents relays the events of a stream into memory. The hooks read them in
// the provider's form, so an envelope is taken off after them.
func (x *exchange) bufferEvents() ([]byte, *fault) {
	w, r := x.w, x.r
	buffer := &bufferWriter{header: http.Header{}, limit: x.g.options.MaxBodyBytes}
	x.w, x.r = buffer, r.WithContext(withoutUnwrapEnvelopeResponse(r.Context()))
	broken := x.relayEvents()
	x.w, x.r, x.started = w, r, false
	return buffer.buf.Bytes(), broken
}
