package modelapi

import (
	"context"
	"net/http"
)

// streamInspector is the inspector of an answer that the hooks can check while
// it is delivered, or nil if it has to be read as a whole first. An answer in an
// envelope is read as a whole: the envelope is taken off after the hooks.
func (x *exchange) streamInspector() StreamInspector {
	if x.mediaType() != "text/event-stream" || shouldUnwrapEnvelopeResponse(x.r.Context(), x.g.surface) {
		return nil
	}
	hooks, ok := x.g.options.Hooks.(StreamHooks)
	if !ok {
		return nil
	}
	return hooks.StreamInspector(x.r.Context(), HookExchange{Surface: x.g.Surface(), Operation: x.op, Metadata: x.metadata}, x.mediaType())
}

// inspectedSink stands in for the caller while a stream is relayed. It passes on
// what the inspector releases. The relay and its observers see every byte as for
// any other stream, so metering does not change.
type inspectedSink struct {
	header    http.Header
	inspector StreamInspector
	// caller writes to the caller. It sends the response head with the first
	// released bytes.
	caller *exchange
	wire   StreamWire
	// held counts the bytes that the inspector has not released, up to limit.
	held, limit int64
	// refusal is set once the inspector has refused. Nothing is released after it.
	refusal *HookRefusal
	// lost is set once a write to the caller has failed.
	lost bool
}

func (s *inspectedSink) Header() http.Header { return s.header }
func (s *inspectedSink) WriteHeader(int)     {}
func (s *inspectedSink) Flush()              {}

func (s *inspectedSink) Write(p []byte) (int, error) {
	if s.refusal != nil {
		return len(p), nil // the upstream is still read, so that its usage settles
	}
	out, err := s.inspector.Push(s.caller.r.Context(), p)
	if err != nil {
		s.refusal = refusalOf(err)
		if s.caller.started {
			_, _ = s.caller.Write(StreamErrorEvent(s.wire, s.refusal.Status, s.refusal.Code, s.refusal.Message))
		}
		return len(p), nil
	}
	if s.held += int64(len(p) - len(out)); s.held > s.limit {
		return 0, errBodyTooLarge
	}
	if len(out) == 0 {
		return len(p), nil // no response head before the first released byte
	}
	if _, err := s.caller.Write(out); err != nil {
		s.lost = true
		return 0, err
	}
	return len(p), nil
}

// serveIncremental relays a stream through an inspector. Before the first
// released byte a refusal or a broken stream is answered with a status. After it
// the caller gets the error event of the protocol and a connection that breaks.
// Nothing is kept for the response cache.
func (x *exchange) serveIncremental(inspector StreamInspector) {
	caller := *x
	sink := &inspectedSink{
		header: http.Header{}, inspector: inspector, caller: &caller,
		wire: x.g.streamWire(x.op), limit: x.g.options.MaxBodyBytes,
	}
	w := x.w
	x.w = sink
	broken := x.relayEvents()
	x.w, x.started = w, caller.started
	switch {
	case sink.refusal != nil && !x.started:
		writeHookRefusal(x.w, sink.refusal)
	case sink.refusal != nil:
		x.abort() // the sink has written the error event
	case broken != nil || sink.lost:
		inspector.Abort(x.r.Context())
		x.endBroken(broken)
	default:
		x.closeInspected(x.r.Context(), inspector)
	}
}

// closeInspected delivers what the inspector still holds of a stream that ended,
// if its last check allows it.
func (x *exchange) closeInspected(ctx context.Context, inspector StreamInspector) {
	rest, err := inspector.Close(ctx)
	switch {
	case err == nil:
		x.deliver(rest)
	case !x.started:
		writeHookRefusal(x.w, err)
	default:
		refusal := refusalOf(err)
		_, _ = x.Write(StreamErrorEvent(x.g.streamWire(x.op), refusal.Status, refusal.Code, refusal.Message))
		x.abort()
	}
}
