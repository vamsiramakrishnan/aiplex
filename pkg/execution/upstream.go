package execution

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"
)

// Phase is how far a call to an upstream had come when it failed.
type Phase string

const (
	PhaseConnect Phase = "connect" // DNS lookup and TCP connection
	PhaseTLS     Phase = "tls"
	PhaseHeaders Phase = "headers" // connected, no response head yet
	PhaseBody    Phase = "body"
)

// ErrUsageUnresolved is what a lease returns for a complete answer without usage,
// once it has recorded the attempt as unknown. The hold stays, so the answer may be
// delivered.
var ErrUsageUnresolved = errors.New("complete response without usage evidence")

// ErrEndedByUpstream marks the error of a call that the upstream has answered completely,
// for a Result that must not claim completion because the answer is no valid one.
var ErrEndedByUpstream = errors.New("the upstream has ended the call")

// EndedByUpstream reports whether a call is over because the upstream ended it: it
// answered completely, whatever its status, or the connection to it broke. A call that its
// caller, a time limit or AIPlex itself ended may still run at the upstream. This says
// nothing about what the call consumed.
func (r Result) EndedByUpstream() bool {
	if r.ResponseComplete {
		return true
	}
	var broken *UpstreamError
	if errors.As(r.Err, &broken) {
		return !r.CallerGone && !broken.TimedOut
	}
	return errors.Is(r.Err, ErrEndedByUpstream)
}

// UpstreamError is a call to a model, tool or agent endpoint that broke in
// transport: no response head arrived, or the body did not arrive completely. An
// answer of the upstream itself is none, whatever its status.
type UpstreamError struct {
	Phase     Phase
	NotSent   bool // no connection was obtained, so no request byte was written
	TimedOut  bool
	CallLimit bool          // the limit was that of the whole call, not one of the transport's
	Status    int           // 0 before the upstream's response head
	Elapsed   time.Duration // since dispatch
	// Err is for the operator. It can name addresses; Error and Refusal do not.
	Err error
}

func (e *UpstreamError) Error() string { return e.Refusal().Message }

func (e *UpstreamError) Unwrap() error { return e.Err }

// Refusal is the one mapping of a failed upstream call to the answer of the
// caller. Code and message tell whether a repeat can run and be billed twice, and
// X-Should-Retry says the same to an SDK that would repeat by itself.
func (e *UpstreamError) Refusal() *StatusError {
	refusal := &StatusError{Status: http.StatusBadGateway, Headers: map[string]string{"X-Should-Retry": strconv.FormatBool(e.NotSent)}}
	switch {
	case e.TimedOut:
		refusal.Status, refusal.Code = http.StatusGatewayTimeout, "UPSTREAM_TIMEOUT"
	case e.Phase == PhaseBody:
		refusal.Code = "UPSTREAM_RESPONSE_INCOMPLETE"
	default:
		refusal.Code = "UPSTREAM_UNAVAILABLE"
	}
	refusal.Message = e.what()
	if e.NotSent {
		refusal.Message += "; the request was not sent"
	} else {
		refusal.Message += "; the upstream may still process the request, so a retry can run and be billed twice"
	}
	return refusal
}

func (e *UpstreamError) what() string {
	elapsed := e.Elapsed.Round(time.Millisecond).String()
	if e.Elapsed >= time.Second {
		// The configured limits are seconds: 300s, not 5m0s.
		elapsed = strconv.FormatFloat(e.Elapsed.Round(100*time.Millisecond).Seconds(), 'f', -1, 64) + "s"
	}
	switch e.Phase {
	case PhaseHeaders:
		if e.TimedOut {
			return "upstream sent no response headers within " + elapsed
		}
		return "upstream connection lost after " + elapsed + ", before the response headers"
	case PhaseBody:
		if e.TimedOut {
			return "upstream did not finish its response within " + elapsed
		}
		return "upstream response ended early after " + elapsed
	}
	switch {
	case !e.TimedOut:
		return "upstream connection could not be established"
	case e.Phase == PhaseTLS:
		return "upstream TLS handshake not finished within " + elapsed
	default:
		return "upstream connection not established within " + elapsed
	}
}

// Kind and Dispatch are the words of the operator's log line, and of the tool
// error's dispatch field.
func (e *UpstreamError) Kind() string {
	switch {
	case e.TimedOut:
		return "timeout"
	case e.Phase == PhaseBody:
		return "incomplete"
	}
	return "transport"
}

func (e *UpstreamError) Dispatch() string {
	switch {
	case e.NotSent:
		return "not_sent"
	case e.Status != 0:
		return "responded"
	}
	return "unknown"
}

// DispatchTrace follows one upstream call from its dispatch to the end of the
// response body. It may span several tries: the request counts as possibly sent
// once any of them obtained a connection.
type DispatchTrace struct {
	started   time.Time
	connected atomic.Bool
	phase     atomic.Value
}

// TraceDispatch starts the clock of an upstream call. The returned context carries
// a client trace, which net/http and gorilla/websocket both report to.
func TraceDispatch(ctx context.Context) (context.Context, *DispatchTrace) {
	t := &DispatchTrace{started: time.Now()}
	t.phase.Store(PhaseConnect)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { t.phase.Store(PhaseConnect) },
		// net/http finishes a dial for later use when another connection was
		// free first. Its handshake says nothing about this call any more.
		TLSHandshakeStart: func() { t.phase.CompareAndSwap(PhaseConnect, PhaseTLS) },
		GotConn: func(httptrace.GotConnInfo) {
			t.connected.Store(true)
			t.phase.Store(PhaseHeaders)
		},
	}), t
}

// NotSent reports that no try has obtained a connection.
func (t *DispatchTrace) NotSent() bool { return !t.connected.Load() }

// Elapsed is the time since the dispatch.
func (t *DispatchTrace) Elapsed() time.Duration { return time.Since(t.started) }

// SendFailed describes a call that ended without a response head.
func (t *DispatchTrace) SendFailed(ctx context.Context, err error) *UpstreamError {
	failure := t.failed(ctx, err)
	failure.Phase, failure.NotSent = t.phase.Load().(Phase), t.NotSent()
	return failure
}

func (t *DispatchTrace) failed(ctx context.Context, err error) *UpstreamError {
	var target *url.Error
	if errors.As(err, &target) {
		err = target.Err // a url.Error prints the URL
	}
	// The error does not tell the limits apart: over HTTP/1.1 the header limit of
	// the transport is context.DeadlineExceeded as well, over HTTP/2 it is not.
	callLimit := ctx.Err() == context.DeadlineExceeded
	var network net.Error
	return &UpstreamError{
		TimedOut:  callLimit || errors.As(err, &network) && network.Timeout(),
		CallLimit: callLimit,
		Elapsed:   t.Elapsed(),
		Err:       err,
	}
}

// Body returns the body of the response with its read errors as *UpstreamError.
//
// At the limit of the call net/http closes an HTTP/1.1 connection. An upstream that
// notices can end its answer as if nothing was missing, so a normal end after the limit
// is a timeout, unless a Content-Length proves the body whole. Over HTTP/2 the stream
// is reset, and what ends normally had ended before.
func (t *DispatchTrace) Body(ctx context.Context, response *http.Response) io.ReadCloser {
	return &tracedBody{
		ReadCloser: response.Body,
		complete: func() bool {
			return response.ProtoMajor != 1 || response.ContentLength >= 0 || ctx.Err() != context.DeadlineExceeded
		},
		describe: func(err error) error {
			failure := t.failed(ctx, err)
			failure.Phase, failure.Status = PhaseBody, response.StatusCode
			return failure
		},
	}
}

type tracedBody struct {
	io.ReadCloser
	complete func() bool // at a normal end
	describe func(error) error
}

func (b *tracedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == nil || err == io.EOF && b.complete() {
		return n, err
	}
	return n, b.describe(err)
}
