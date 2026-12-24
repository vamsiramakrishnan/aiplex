package modelapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// UpstreamFailure is an upstream call that brought the caller no complete answer,
// as the host's operator sees it. An error that the provider answered with is none.
type UpstreamFailure struct {
	Kind      string // timeout, transport or incomplete
	Operation string
	Model     string
	AttemptID string
	Status    int // the provider's, 0 without a response head
	Elapsed   time.Duration
	Err       error
}

// upstreamFailed reports a failed call. It runs before the lease is settled, so
// that the host sees the cause first. A caller that has gone ended the call itself.
func (g *Gateway) upstreamFailed(ctx context.Context, op Operation, model string, run *executionRun, failure *execution.UpstreamError) {
	if g.options.OnUpstreamFailure == nil || ctx.Err() == context.Canceled {
		return
	}
	g.options.OnUpstreamFailure(ctx, UpstreamFailure{
		Kind: failure.Kind(), Operation: op.ID, Model: model, AttemptID: run.attemptID(),
		Status: failure.Status, Elapsed: failure.Elapsed, Err: failure,
	})
}

// sessionDialFailed reports a session dial that got no answer and returns the error
// to settle with. An upstream that refused the handshake has answered.
func (g *Gateway) sessionDialFailed(ctx context.Context, op Operation, model string, run *executionRun, trace *execution.DispatchTrace, response *http.Response, err error) error {
	if response != nil {
		return err
	}
	failure := trace.SendFailed(ctx, err)
	g.upstreamFailed(ctx, op, model, run, failure)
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

var errBodyTooLarge = errors.New("response observation bound exceeded")

// readBody reads an answer that is examined or settled before any of it is
// delivered. For one that is cut or too large it settles the call, refuses it and
// returns false.
func (g *Gateway) readBody(w http.ResponseWriter, r *http.Request, run *executionRun, response *http.Response) ([]byte, bool) {
	data, err := io.ReadAll(io.LimitReader(response.Body, g.options.MaxBodyBytes+1))
	return data, g.readWhole(w, r, run, response.StatusCode, int64(len(data)), err)
}

func (g *Gateway) readWhole(w http.ResponseWriter, r *http.Request, run *executionRun, status int, size int64, err error) bool {
	if err == nil && size > g.options.MaxBodyBytes {
		err = errBodyTooLarge
	}
	if err == nil {
		return true
	}
	_ = run.finish(execution.Result{StatusCode: status, Err: err})
	refusal := afterResponse("UPSTREAM_RESPONSE_TOO_LARGE", "upstream response exceeds observation bound")
	if failure := (*execution.UpstreamError)(nil); errors.As(err, &failure) {
		refusal = failure.Refusal()
	}
	refuseUpstream(w, r, refusal)
	return false
}
