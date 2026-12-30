package modelapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// exchange is one upstream call, from its dispatch until its answer is delivered.
// Only the goroutine of the request uses it.
type exchange struct {
	g        *Gateway
	w        http.ResponseWriter
	r        *http.Request
	owner    Owner
	op       Operation
	metadata Metadata
	run      *executionRun // nil without a lease
	trace    *execution.DispatchTrace
	response *http.Response
	// started is true once the caller has the response head.
	started bool
	// reported is true once the host knows of a failure of this call.
	reported bool
	// usageUnknown marks a complete answer whose usage the lease does not know.
	usageUnknown bool
}

// gone reports a caller that has left. Nobody reads an answer or a refusal then.
func (x *exchange) gone() bool { return execution.CallerGone(x.r.Context()) }

func (x *exchange) success() bool { return x.response.StatusCode/100 == 2 }

func (x *exchange) mediaType() string {
	media, _, _ := mime.ParseMediaType(x.response.Header.Get("Content-Type"))
	return media
}

func (x *exchange) isJSON() bool {
	media := x.mediaType()
	return media == "application/json" || strings.HasSuffix(media, "+json")
}

// streams reports an answer that is relayed event by event.
func (x *exchange) streams() bool {
	media := x.mediaType()
	return media == "text/event-stream" || media == eventStreamMedia && x.op.Transport == EventStream
}

// examined reports an answer that must be read before the caller may see it: it can
// name a resource that has to be bound to its owner, or report usage.
func (x *exchange) examined() bool {
	return x.op.Action == Create || x.isJSON()
}

// start sends the response head. A relay does so with its first byte, not before:
// until then a call that breaks can be answered with a status.
func (x *exchange) start() {
	if x.started {
		return
	}
	x.started = true
	header := x.w.Header()
	if x.g.surface.Provider != nil {
		x.g.copyProviderResponseHeaders(header, x.response.Header, x.response.StatusCode)
	} else {
		copyResponseHeaders(header, x.response.Header)
	}
	if x.mediaType() == "text/event-stream" {
		if header.Get("Cache-Control") == "" {
			header.Set("Cache-Control", "no-cache, no-transform")
		}
		header.Set("X-Accel-Buffering", "no")
	}
	x.w.WriteHeader(x.response.StatusCode)
}

// Write sends bytes of the answer as soon as they are there.
func (x *exchange) Write(p []byte) (int, error) {
	x.start()
	return flushWriter{x.w}.Write(p)
}

// deliver writes an answer that was read as a whole.
func (x *exchange) deliver(data []byte) {
	x.start()
	_, _ = x.w.Write(data)
}

// refuseRedirect refuses to follow the upstream elsewhere.
func (x *exchange) refuseRedirect() bool {
	if x.response.StatusCode < 300 || x.response.StatusCode > 399 {
		return false
	}
	x.endBroken(x.refuseAnswer(errors.New("upstream redirect refused"), afterResponse("UPSTREAM_REDIRECT_REFUSED", "upstream redirects are not supported")))
	return true
}

// answer gives the caller what the provider answered.
func (x *exchange) answer(inspect bool, store CacheStore) {
	if x.refuseRedirect() || x.withholdError() {
		return
	}
	if !x.success() {
		x.deliver(x.acknowledgeError())
		return
	}
	if inspect {
		x.serveInspected(store)
		return
	}
	if x.streams() {
		x.observe(nil, false)
		x.endBroken(x.relayEvents())
		return
	}
	if x.run == nil && !x.examined() {
		x.observe(nil, false)
		x.endBroken(x.relayRaw())
		return
	}
	data, broken := x.acknowledge()
	if broken != nil {
		x.endBroken(broken)
		return
	}
	x.observe(data, true)
	if x.isJSON() {
		x.keep(store, data)
		if shouldUnwrapEnvelopeResponse(x.r.Context(), x.g.surface) {
			data = UnwrapBusinessAICodeJSON(data)
		}
	}
	x.deliver(data)
}

// keep stores an answer for the response cache, if there is one. An answer whose
// usage is unknown is not kept: a hit would repeat the gap.
func (x *exchange) keep(store CacheStore, data []byte) {
	if store != nil && !x.usageUnknown {
		store(x.response.StatusCode, x.response.Header, data)
	}
}

// relayEvents forwards the events of a stream as they arrive.
func (x *exchange) relayEvents() *fault {
	switch {
	case x.mediaType() == eventStreamMedia:
		return x.copyEventStream()
	case x.run != nil:
		return x.copyControlledSSE()
	}
	return x.copySSE()
}

// eventSource returns the next event of a stream as the provider sent it, and io.EOF
// after the last one. The bytes are valid until the next call. retained is the size of
// the events that the relay holds back, for the bound on its memory.
type eventSource func(ctx context.Context, retained int) ([]byte, error)

// events is the source of an SSE body. An answer that has ended stays complete if the
// provider then keeps the connection open until the time limit of the call.
func (x *exchange) events(progress *sseProgress) eventSource {
	reader := newSSEFrameReader(x.response.Body, x.g.maxSSEFrameBytes())
	return func(ctx context.Context, retained int) ([]byte, error) {
		event, err := reader.Next(ctx, retained)
		if progress.ended() && reachedLimit(err) {
			err = io.EOF
		}
		return event, err
	}
}

// reachedLimit reports an answer that AIPlex's own time limit cut off.
func reachedLimit(err error) bool {
	var failure *execution.UpstreamError
	return errors.As(err, &failure) && failure.CallLimit
}

// leasedStream reads the evidence of an event stream under a lease.
type leasedStream interface {
	// handleFrame reads one event. An error of it ends the stream. The event is
	// withheld, with all that follow, if it belongs to the end of the answer.
	handleFrame(raw []byte) (withhold bool, err error)
	// complete reports that the provider has sent everything that it reports about
	// usage, the last event of its protocol included.
	complete() bool
	// handleEOF settles the answer when the transport has ended normally.
	handleEOF() *fault
	// fail settles an answer that ended in any other way. The lease gets the usage of
	// withheld events first, as the least that the call has cost.
	fail(execution.ProtocolState, error) *fault
}

// relayLeased forwards ordinary events as soon as they are validated. The end of the
// answer is withheld until the provider has closed its protocol and the lease has
// acknowledged it. Whatever goes wrong before that is a fault, so a stream that broke
// never ends like a complete one.
func (x *exchange) relayLeased(next eventSource, stream leasedStream) *fault {
	unwrap := shouldUnwrapEnvelopeResponse(x.r.Context(), x.g.surface)
	var tail bytes.Buffer
	for {
		frame, err := next(x.r.Context(), tail.Len())
		// The reader's own ends, not a failure of the transport that wraps one. What a
		// finished answer cost does not depend on a caller that waits for its end.
		if err == io.EOF || err == context.Canceled && stream.complete() {
			break
		}
		if err == io.ErrUnexpectedEOF {
			err = x.endedEarly(err)
		}
		withhold := false
		if err == nil {
			withhold, err = stream.handleFrame(frame)
		}
		if errors.As(err, new(*providerError)) {
			return stream.fail(execution.ProtocolComplete, err) // nothing follows the provider's own error
		}
		if err != nil {
			return stream.fail(execution.ProtocolIncomplete, err)
		}
		if unwrap {
			frame = unwrapBusinessAICodeSSEEvent(frame)
		}
		if withhold {
			_, _ = tail.Write(frame)
		} else if _, err := x.Write(frame); err != nil {
			return x.undelivered(err)
		}
	}
	if broken := stream.handleEOF(); broken != nil {
		return broken
	}
	if _, err := x.Write(tail.Bytes()); err != nil {
		return x.undelivered(err)
	}
	return nil
}

// relayOpen forwards an event stream without a lease as it comes, an unfinished last
// event included. How the provider ends it is left to the provider: a server that
// nobody meters may never send the last event of its protocol. ended reports a
// stream that ended after a whole event.
func (x *exchange) relayOpen(next eventSource, observe func(raw []byte) *fault) (ended bool, broken *fault) {
	unwrap := shouldUnwrapEnvelopeResponse(x.r.Context(), x.g.surface)
	for {
		frame, err := next(x.r.Context(), 0)
		if err == io.EOF {
			x.start() // the body may be empty
			return true, nil
		}
		cut := err == io.ErrUnexpectedEOF
		if err != nil && !cut {
			return false, x.fail(execution.ProtocolIncomplete, err)
		}
		if broken := observe(frame); broken != nil {
			return false, broken
		}
		if unwrap {
			frame = unwrapBusinessAICodeSSEEvent(frame)
		}
		if _, err := x.Write(frame); err != nil {
			return false, x.undelivered(err)
		}
		if cut {
			return false, nil
		}
	}
}

// relayRaw forwards a body that AIPlex does not read: audio, files, text and custom
// predictions. It can only tell a cut from a normal end.
func (x *exchange) relayRaw() *fault {
	_, err := io.Copy(x, x.response.Body)
	switch {
	case err == nil:
	case x.gone():
		return x.fail(execution.ProtocolIncomplete, context.Canceled)
	case errors.As(err, new(*execution.UpstreamError)):
		return x.fail(execution.ProtocolIncomplete, err)
	default:
		return x.undelivered(err)
	}
	// The caller has every byte by now: a settlement that fails can only withhold an
	// answer that had none.
	if broken := x.settleComplete(false); broken != nil && !x.started {
		return broken
	}
	x.start()
	return nil
}

// release settles an answer that was read as a whole, and delivers it.
func (x *exchange) release(data []byte, terminal bool) *fault {
	if broken := x.settleComplete(terminal); broken != nil {
		return broken
	}
	x.deliver(data)
	return nil
}

// readBody reads an answer as a whole, up to the observation bound.
func (x *exchange) readBody() ([]byte, *fault) {
	data, err := io.ReadAll(io.LimitReader(x.response.Body, x.g.options.MaxBodyBytes+1))
	if err == nil && int64(len(data)) > x.g.options.MaxBodyBytes {
		err = errBodyTooLarge
	}
	if err != nil {
		return nil, x.fail(execution.ProtocolIncomplete, err)
	}
	return data, nil
}

// acknowledge reads an answer as a whole and settles it before any of it is
// delivered.
func (x *exchange) acknowledge() ([]byte, *fault) {
	data, broken := x.readBody()
	if broken != nil {
		return nil, broken
	}
	terminal := false
	if x.examined() {
		var err error
		if x.run == nil {
			if err = x.g.observeJSON(x.r.Context(), x.owner, x.op, data, true); err != nil {
				return nil, x.refuseAnswer(err, afterResponse("OWNERSHIP_UNAVAILABLE", "resource ownership could not be persisted"))
			}
		} else if terminal, err = x.g.observeControlledJSON(x.owner, x.op, data, x.run); !terminal {
			x.run.receivedAnswer(data) // an estimate needs the size of the text
			if err != nil {
				return nil, x.fail(execution.ProtocolComplete, err)
			}
		}
	}
	return data, x.settleComplete(terminal)
}

// acknowledgeError is acknowledge for an error of the provider. Its status says all that
// matters, even if the text breaks off or is too long, and it reaches the caller and the
// router however the settlement ends.
func (x *exchange) acknowledgeError() []byte {
	data, _ := io.ReadAll(io.LimitReader(x.response.Body, x.g.options.MaxBodyBytes))
	_ = x.run.finish(execution.Result{StatusCode: x.response.StatusCode, ResponseComplete: true, Rejected: x.g.rejectedBeforeProcessing(x.response.StatusCode)})
	return data
}
