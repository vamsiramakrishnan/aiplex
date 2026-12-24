package modelapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// UpstreamFailure is an upstream call that brought the caller no complete answer,
// or AIPlex no usage, as the host's operator sees it. An HTTP error that the
// provider answered with is none.
type UpstreamFailure struct {
	Kind      string // timeout, transport or incomplete (execution.UpstreamError), or one below
	Operation string
	Model     string
	AttemptID string
	Status    int // the provider's, 0 without a response head
	Elapsed   time.Duration
	Err       error
}

const (
	// FailureProviderError is an error that the provider reported inside a stream,
	// after a success status.
	FailureProviderError = "provider_error"
	// FailureUnacknowledged is an answer that arrived and that AIPlex refused: its
	// evidence contradicts itself, it exceeds a size bound, or a record that has to
	// precede it could not be written.
	FailureUnacknowledged = "unacknowledged"
	// FailureUsageMissing is a complete answer without usage. The caller has it; the
	// lease has recorded the attempt as unknown and keeps its hold.
	FailureUsageMissing = "usage_missing"
)

// report tells the host about a failed call. A caller that has gone ended the call
// itself.
func (g *Gateway) report(ctx context.Context, failure UpstreamFailure) {
	if g.options.OnUpstreamFailure != nil && ctx.Err() != context.Canceled {
		g.options.OnUpstreamFailure(ctx, failure)
	}
}

// sessionDialFailed reports a session dial that got no answer and returns the error
// to settle with. An upstream that refused the handshake has answered.
func (g *Gateway) sessionDialFailed(ctx context.Context, op Operation, model string, run *executionRun, trace *execution.DispatchTrace, response *http.Response, err error) error {
	if response != nil {
		return err
	}
	failure := trace.SendFailed(ctx, err)
	g.report(ctx, UpstreamFailure{
		Kind: failure.Kind(), Operation: op.ID, Model: model, AttemptID: run.attemptID(),
		Elapsed: failure.Elapsed, Err: failure,
	})
	return failure
}

// refuseUpstream answers a call that failed at or after the upstream. Whether its
// lease could be settled does not matter here: a failed settlement may block a
// successful answer, but it never replaces a failed one. A caller that has gone
// gets nothing, and the ledger records that it left.
func refuseUpstream(w http.ResponseWriter, r *http.Request, refusal *execution.StatusError) {
	if r.Context().Err() == context.Canceled {
		return
	}
	copySafeStatusHeaders(w.Header(), refusal.Headers)
	errorcode.Refuse(w, refusal.Status, refusal.Code, refusal.Message)
}

// afterResponse refuses an answer that the upstream gave and AIPlex cannot deliver.
func afterResponse(code, message string) *execution.StatusError {
	return &execution.StatusError{
		Status: http.StatusBadGateway, Code: code,
		Message: message + "; the upstream has answered, so a retry can run and be billed twice",
		Headers: map[string]string{"X-Should-Retry": "false"},
	}
}

var (
	errBodyTooLarge = errors.New("response observation bound exceeded")
	errNoLastEvent  = errors.New("the stream ended without the last event of its protocol")
)

// providerError is an error event of the provider. Of its content AIPlex repeats
// the short code only, because the text can quote the prompt.
type providerError struct {
	code  string
	event []byte // as the caller gets it
}

func (e *providerError) Error() string {
	if e.code == "" {
		return "upstream reported an error in its stream"
	}
	return "upstream reported the error " + e.code + " in its stream"
}

// StreamErrorCode finds the code of an error event, "" if it has none. The protocols
// put it in different fields, and Google's code is a number that says less than its
// reason or its status.
func StreamErrorCode(data []byte) string {
	var event struct {
		Code  any `json:"code"`
		Error struct {
			Code    any `json:"code"`
			Details []struct {
				Reason any `json:"reason"`
			} `json:"details"`
			Status any `json:"status"`
			Type   any `json:"type"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &event)
	codes := []any{event.Error.Code}
	for _, detail := range event.Error.Details {
		codes = append(codes, detail.Reason)
	}
	return shortCode(append(codes, event.Error.Status, event.Error.Type, event.Code)...)
}

var shortCodePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// shortCode returns the first value that looks like a code and not like text.
func shortCode(values ...any) string {
	for _, value := range values {
		if code, _ := value.(string); shortCodePattern.MatchString(code) {
			return code
		}
	}
	return ""
}

// fault is what the caller of an answer that broke off learns about it.
type fault struct {
	refusal *execution.StatusError
	control bool   // refused by the quota control, whose refusals read "CODE: message"
	event   []byte // the provider's own error event, relayed in place of ours
}

// faultOf maps an error that ended an answer, and reports it. A refusal of the
// lease is no failure of the upstream; the host has seen it.
func (x *exchange) faultOf(err error) *fault {
	var broken *execution.UpstreamError
	if errors.As(err, &broken) {
		x.report(broken.Kind(), broken)
	}
	var refused *execution.StatusError
	if errors.As(err, &refused) {
		return &fault{refusal: refused, control: true}
	}
	if broken != nil {
		return &fault{refusal: broken.Refusal()}
	}
	var reported *providerError
	if errors.As(err, &reported) {
		x.report(FailureProviderError, err)
		return &fault{refusal: afterResponse("UPSTREAM_STREAM_ERROR", reported.Error()), event: reported.event}
	}
	x.report(FailureUnacknowledged, err)
	if errors.Is(err, errSSEFrameBound) || errors.Is(err, errBodyTooLarge) {
		return &fault{refusal: afterResponse("UPSTREAM_RESPONSE_TOO_LARGE", "upstream response exceeds observation bound")}
	}
	return &fault{refusal: afterResponse("UPSTREAM_RESPONSE_UNACKNOWLEDGED", "upstream response could not be acknowledged")}
}

// report tells the host why the call failed, once: what follows from a failure is
// not another one.
func (x *exchange) report(kind string, err error) {
	if x.reported {
		return
	}
	x.reported = true
	failure := UpstreamFailure{
		Kind: kind, Operation: x.op.ID, Model: x.metadata.Model, AttemptID: x.run.attemptID(),
		Elapsed: x.trace.Elapsed(), Err: err,
	}
	if x.response != nil {
		failure.Status = x.response.StatusCode
	}
	x.g.report(x.r.Context(), failure)
}

// noteProviderError reports an error event of a stream without a lease, which is
// relayed as it came.
func (x *exchange) noteProviderError(err error) {
	if errors.As(err, new(*providerError)) {
		x.report(FailureProviderError, err)
	}
}

// endedEarly describes a transport that ended normally where the answer had not.
func (x *exchange) endedEarly(err error) error {
	return &execution.UpstreamError{Phase: execution.PhaseBody, Status: x.response.StatusCode, Elapsed: x.trace.Elapsed(), Err: err}
}

// fail settles an answer that its caller does not get, or not completely. The
// failure is reported first, so that the host sees the cause before the settlement.
func (x *exchange) fail(protocol execution.ProtocolState, err error) *fault {
	broken := x.faultOf(err)
	_ = x.run.finish(execution.Result{
		StatusCode: x.response.StatusCode, Err: err,
		ResponseComplete: protocol == execution.ProtocolComplete,
		Evidence:         execution.ResultEvidence{Protocol: protocol},
	})
	return broken
}

// undelivered settles an answer that cannot be written any further. A caller that
// has stopped reading is no failure of the upstream, and there is nobody to tell.
// The other reason is a full buffer under a stream that is inspected first.
func (x *exchange) undelivered(err error) *fault {
	if errors.Is(err, errBodyTooLarge) {
		return x.fail(execution.ProtocolIncomplete, err)
	}
	_ = x.run.finish(execution.Result{
		StatusCode: x.response.StatusCode, Err: err,
		Evidence: execution.ResultEvidence{Protocol: execution.ProtocolIncomplete},
	})
	return nil
}

// undeliverable is fail for an answer that needs a record which could not be made.
func (x *exchange) undeliverable(err error, code, message string) *fault {
	x.report(FailureUnacknowledged, err)
	_ = x.run.finish(execution.Result{StatusCode: x.response.StatusCode, Err: err})
	return &fault{refusal: afterResponse(code, message)}
}

// settleComplete settles an answer that arrived completely, and must before its end
// is delivered. One without usage may be delivered once the lease has recorded the
// attempt as unknown: the hold is the most that the request could cost, and it
// stays. The caller would otherwise repeat a call that was answered, and pay again.
func (x *exchange) settleComplete(terminal bool) *fault {
	err := x.run.finish(execution.Result{StatusCode: x.response.StatusCode, ResponseComplete: true, Terminal: terminal})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, execution.ErrUsageUnresolved):
		x.usageUnknown = true
		x.report(FailureUsageMissing, err)
		return nil
	}
	return x.faultOf(err)
}

// settleStream is settleComplete for a stream that has ended as its protocol says.
// Without usage its record has a gap that the status does not show, whether or not
// there is a lease that misses it.
func (x *exchange) settleStream(terminal bool) *fault {
	broken := x.settleComplete(terminal)
	if broken == nil && !terminal && !x.usageUnknown {
		x.g.noteClass(x.r, FailureUsageMissing)
	}
	return broken
}

// endBroken gives the caller of a broken answer what is left to give: an HTTP error
// before the first byte, and after it the error event of the protocol and a
// connection that breaks. An event alone is not enough, since a client that does
// not know it would take the end of the body for the end of the answer.
func (x *exchange) endBroken(broken *fault) {
	if broken == nil || x.gone() {
		return
	}
	if !x.started {
		if broken.control {
			writeExecutionError(x.w, broken.refusal)
		} else {
			refuseUpstream(x.w, x.r, broken.refusal)
		}
		return
	}
	event := broken.event
	if event == nil {
		event = x.errorEvent(broken.refusal)
	}
	if len(event) > 0 {
		_, _ = x.Write(event)
	}
	if x.g.options.AbortResponse != nil {
		x.g.options.AbortResponse()
		return
	}
	// Outside an http.Server nobody recovers this panic, as in httputil.ReverseProxy.
	if x.r.Context().Value(http.ServerContextKey) != nil {
		panic(http.ErrAbortHandler)
	}
}

// errorEvent renders a refusal as the last event of the stream that the caller is
// reading. Other bodies, such as audio and files, have no form for an error.
func (x *exchange) errorEvent(refusal *execution.StatusError) []byte {
	switch x.mediaType() {
	case eventStreamMedia:
		return encodeEventMessage([][2]string{
			{":error-code", refusal.Code}, {":error-message", refusal.Message}, {":message-type", "error"},
		}, nil)
	case "text/event-stream":
		return StreamErrorEvent(x.g.streamWire(x.op), refusal.Status, refusal.Code, refusal.Message)
	}
	return nil
}

// StreamWire is the shape of the events in a text/event-stream body.
type StreamWire string

const (
	StreamGoogle       StreamWire = "google"
	StreamInteractions StreamWire = "interactions"
	StreamOpenAI       StreamWire = "openai"
	StreamResponses    StreamWire = "responses"
	StreamMessages     StreamWire = "messages"
)

func (g *Gateway) streamWire(op Operation) StreamWire {
	switch {
	case g.anthropicWire(op):
		return StreamMessages
	case ResponsesOperation(op.ID), op.ID == "response.get", strings.HasSuffix(op.ID, ".responses-retrieve"):
		return StreamResponses
	case strings.HasPrefix(op.ID, "interaction."), op.ID == "gemini.interactions.create":
		return StreamInteractions
	case chatCompletionsOperation(op), g.surface.Provider != nil && g.surface.Provider.ID != ProviderGeminiDeveloper:
		return StreamOpenAI
	}
	return StreamGoogle
}

// StreamErrorEvent renders an error as the last event of a stream. The shapes are
// those that the providers send (testdata/usage-formats). code is AIPlex's own, or on
// a bridged stream the provider's.
func StreamErrorEvent(wire StreamWire, status int, code, message string) []byte {
	const named = "event: error\ndata: "
	event := "data: "
	var body map[string]any
	switch wire {
	case StreamMessages:
		event = named
		body = map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "code": strings.ToLower(code), "message": message}}
	case StreamResponses:
		event = named
		body = map[string]any{
			"type": "error", "code": strings.ToLower(code), "message": message, "param": nil,
			"error": map[string]any{"type": "server_error", "code": strings.ToLower(code), "message": message},
		}
	case StreamInteractions:
		event = named
		body = map[string]any{"event_type": "error", "error": map[string]any{"code": strings.ToLower(code), "message": message}}
	case StreamOpenAI:
		body = map[string]any{"error": map[string]any{"type": "server_error", "code": strings.ToLower(code), "message": message}}
	case StreamGoogle:
		rpc := "UNAVAILABLE"
		if status == http.StatusGatewayTimeout {
			rpc = "DEADLINE_EXCEEDED"
		}
		body = map[string]any{"error": map[string]any{
			"code": status, "message": message, "status": rpc,
			"details": []any{map[string]any{
				"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": strings.ToUpper(code), "domain": "aiplex",
				"metadata": map[string]string{"retryable": "false"},
			}},
		}}
	}
	data, _ := json.Marshal(body)
	return append(append([]byte(event), data...), '\n', '\n')
}
