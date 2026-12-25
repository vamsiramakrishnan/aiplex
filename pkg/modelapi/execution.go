package modelapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
)

// ExecutionRequest contains an authorized, validated native request. Its body
// and metadata are private snapshots. Headers contain only caller protocol/selection and
// idempotency fields; they are requests to validate, never identity evidence.
type ExecutionRequest struct {
	Context   contracts.RequestContext
	Surface   Surface
	Operation Operation
	Metadata  Metadata
	Body      []byte
	Headers   http.Header
	Method    string
	Path      string
	RawQuery  string
}

type ExecutionPreparer interface {
	Prepare(context.Context, ExecutionRequest) (execution.Lease, error)
}
type ExecutionPreparerFunc func(context.Context, ExecutionRequest) (execution.Lease, error)

func (f ExecutionPreparerFunc) Prepare(ctx context.Context, request ExecutionRequest) (execution.Lease, error) {
	return f(ctx, request)
}

func (g *Gateway) prepareExecution(r *http.Request, trusted contracts.RequestContext, op Operation, metadata Metadata, body []byte) (execution.Lease, error) {
	if err := g.admit(r, trusted, op, metadata); err != nil {
		return nil, err
	}
	return g.lease(r, trusted, op, metadata, body)
}

// admit runs the capacity hook (Options.Admit) outside admitted sessions.
func (g *Gateway) admit(r *http.Request, trusted contracts.RequestContext, op Operation, metadata Metadata) error {
	if g.options.Admit != nil && !sessionExchange(r.Context()) {
		return g.options.Admit(r.Context(), trusted, op, metadata)
	}
	return nil
}

// lease rechecks the host's admission even when quota control is disabled,
// then prepares any quota lease for the body that will be dispatched.
func (g *Gateway) lease(r *http.Request, trusted contracts.RequestContext, op Operation, metadata Metadata, body []byte) (execution.Lease, error) {
	if err := g.recheckDispatch(r.Context()); err != nil {
		return nil, err
	}
	if g.options.Execution == nil {
		return nil, nil
	}
	headers := http.Header{}
	for _, key := range []string{"Idempotency-Key", "X-Aiplex-Funding-Account", "X-Aiplex-Operation-Id", "Anthropic-Version", "Anthropic-Beta", "Last-Event-ID"} {
		if values := r.Header.Values(key); len(values) > 0 {
			headers[http.CanonicalHeaderKey(key)] = append([]string(nil), values...)
		}
	}
	query := r.URL.Query()
	stripCredentialQueryParams(query)
	metadata.References = append([]Resource(nil), metadata.References...)
	metadata.Models = append([]string(nil), metadata.Models...)
	metadata.DataURIs = append([]string(nil), metadata.DataURIs...)
	if trusted.MembershipSnapshotRef != nil {
		ref := *trusted.MembershipSnapshotRef
		trusted.MembershipSnapshotRef = &ref
	}
	lease, err := g.options.Execution.Prepare(r.Context(), ExecutionRequest{Context: trusted, Surface: g.Surface(), Operation: op, Metadata: metadata, Body: append([]byte(nil), body...), Headers: headers, Method: r.Method, Path: r.URL.EscapedPath(), RawQuery: query.Encode()})
	if err == nil && lease == nil {
		return nil, errors.New("execution preparer returned no lease")
	}
	return lease, err
}

func (g *Gateway) recheckDispatch(ctx context.Context) error {
	if g.options.BeforeDispatch != nil {
		return g.options.BeforeDispatch(ctx)
	}
	return nil
}

func (g *Gateway) beforeDispatch(ctx context.Context, run *executionRun) error {
	if err := g.recheckDispatch(ctx); err != nil {
		return err
	}
	return run.beforeDispatch(ctx)
}

func executionContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return execution.CleanupContext(ctx, 10*time.Second)
}

func writeExecutionError(w http.ResponseWriter, err error) {
	var status *execution.StatusError
	if errors.As(err, &status) && status.Status >= 400 && status.Status <= 599 {
		copySafeStatusHeaders(w.Header(), status.Headers)
		if status.RetryAfter > 0 {
			w.Header().Set("Retry-After", retry.FormatRetryAfter(status.RetryAfter))
		}
		errorcode.Set(w.Header(), status.Code)
		http.Error(w, status.Code+": "+status.Message, status.Status)
		return
	}
	errorcode.Refuse(w, http.StatusServiceUnavailable, "EXECUTION_UNAVAILABLE", "execution control unavailable")
}

type executionRun struct {
	lease execution.Lease
	ctx   context.Context
	once  sync.Once
	run   *execution.Run
	// dispatchedModel is the exact model the request was dispatched to, for
	// protocols whose responses carry no model identifier (Bedrock Converse:
	// the versioned modelId is the URL path selector and is not echoed).
	dispatchedModel string
	// text is the size of the generated text that has arrived so far. Only the
	// goroutine that reads the response uses it.
	text int64
}

func (r *executionRun) lifecycle() *execution.Run {
	if r == nil {
		return nil
	}
	r.once.Do(func() { r.run = execution.NewRun(r.ctx, r.lease) })
	return r.run
}

// modelIdentity fills an observation's model version from the dispatched
// model when the native response reports none.
func (r *executionRun) modelIdentity(value *UsageObservation) {
	if r != nil && value != nil && value.ModelVersion == "" && r.dispatchedModel != "" && !requestCountRun(r) {
		value.ModelVersion = r.dispatchedModel
	}
}

// attemptID is the durable attempt of the lease, if it has one that fits a header.
func (r *executionRun) attemptID() string {
	if r == nil {
		return ""
	}
	receipt, ok := r.lease.(execution.AttemptReceipt)
	if !ok {
		return ""
	}
	id := receipt.AttemptID()
	if len(id) > 1024 || strings.ContainsAny(id, "\r\n") {
		return ""
	}
	return id
}

func (r *executionRun) beforeDispatch(ctx context.Context) error {
	return r.lifecycle().BeforeDispatch(ctx)
}
func (r *executionRun) resource(value Resource) error {
	return r.lifecycle().Resource(execution.Resource{Kind: value.Kind, ID: value.ID})
}
func (r *executionRun) observe(value UsageObservation) error {
	return r.lifecycle().Observe(execution.Observation{Source: value.Source, EventID: value.EventID, ResourceID: value.ResourceID, ModelVersion: value.ModelVersion, Counters: value.Counters, Cumulative: value.Cumulative, Terminal: value.Terminal, Bound: value.Bound, Dimensions: value.Dimensions})
}

// received counts the generated text of a stream event, so that a call that ends
// without a usage report can still be estimated.
func (r *executionRun) received(event nativePayload) {
	if r != nil && !requestCountRun(r) && event.decodeRoot() == nil {
		r.text += event.generatedText()
	}
}

// receivedAnswer is received for an answer that arrived as a whole. Gemini sends its
// events as a list to a caller that does not ask for SSE.
func (r *executionRun) receivedAnswer(data []byte) {
	var events []json.RawMessage
	if json.Unmarshal(data, &events) != nil {
		events = []json.RawMessage{data}
	}
	for _, event := range events {
		r.received(nativePayload{data: event})
	}
}
func (r *executionRun) finish(result execution.Result) error {
	if r == nil {
		return nil
	}
	result.OutputTextBytes = r.text
	return r.lifecycle().Finish(result)
}
func (r *executionRun) close() { r.interrupt(false) }

// interrupt ends an exchange that has no complete answer. After a WebSocket upgrade
// only the relay can tell whether the caller has left.
func (r *executionRun) interrupt(callerGone bool) {
	if r != nil {
		_ = r.lifecycle().Close(execution.Result{Err: errors.New("execution response incomplete"), OutputTextBytes: r.text, CallerGone: callerGone})
	}
}

func writeAuthorizeError(w http.ResponseWriter, err error) {
	var status *execution.StatusError
	if errors.As(err, &status) && status != nil {
		copySafeStatusHeaders(w.Header(), status.Headers)
		httpStatus := status.Status
		if httpStatus == 0 {
			httpStatus = http.StatusForbidden
		}
		code := status.Code
		if code == "" {
			code = "ACTION_DENIED"
		}
		msg := status.Message
		if msg == "" {
			msg = "operation denied"
		}
		errorcode.Refuse(w, httpStatus, code, msg)
		return
	}
	errorcode.Refuse(w, http.StatusForbidden, "ACTION_DENIED", "operation denied")
}

func copySafeStatusHeaders(dst http.Header, src map[string]string) {
	if len(src) == 0 {
		return
	}
	keys := make([]string, 0, len(src))
	for k := range src {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := src[k]
		if v == "" || len(v) > 8192 || strings.ContainsAny(v, "\r\n\x00") || !validHTTPHeaderToken(k) {
			continue
		}
		canon := http.CanonicalHeaderKey(k)
		if blockedStatusHeader(canon) {
			continue
		}
		dst.Set(canon, v)
	}
}

func validHTTPHeaderToken(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		default:
			return false
		}
	}
	return true
}

func blockedStatusHeader(canon string) bool {
	switch canon {
	case "Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
		"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
		"Content-Type", "Content-Length", "Content-Encoding", "Content-Location",
		"Location", "Host", "Authorization", "Cookie", "Set-Cookie",
		"X-Content-Type-Options", "X-Frame-Options", "Strict-Transport-Security",
		"Content-Security-Policy", "Referrer-Policy", "Permissions-Policy",
		"Cross-Origin-Opener-Policy", "Cross-Origin-Embedder-Policy",
		"Cross-Origin-Resource-Policy", "Access-Control-Allow-Origin",
		"Access-Control-Allow-Credentials", "Access-Control-Allow-Headers",
		"Access-Control-Allow-Methods", "Access-Control-Expose-Headers",
		"X-Aiplex-Error-Code", "X-Aiplex-Attempt-Id":
		return true
	}
	return false
}
