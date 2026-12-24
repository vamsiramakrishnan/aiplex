package api

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

type abortMarkKey struct{}

// withAbortMark lets the handlers of a request tell the owner of its response writer
// that the answer broke off after it had begun, so that it must not end like a
// complete one. They do not panic with http.ErrAbortHandler themselves: the ledger
// record, the route outcome and the audit entry are written on the way out.
func withAbortMark(r *http.Request) (*http.Request, *atomic.Bool) {
	mark := new(atomic.Bool)
	return r.WithContext(context.WithValue(r.Context(), abortMarkKey{}, mark)), mark
}

// abortResponse marks the response of the request that ctx belongs to. The innermost
// mark counts: the answer to a nested call ends in the buffer of its caller, which
// has an answer of its own to give.
func abortResponse(ctx context.Context) {
	if mark, ok := ctx.Value(abortMarkKey{}).(*atomic.Bool); ok {
		mark.Store(true)
	}
}

// runChild runs a nested call into a buffer. An answer that broke off is a failed
// call and not a short result. So is one that was not given, because the caller has
// gone.
func runChild(r *http.Request, call http.HandlerFunc) *bufferedResponseWriter {
	r, broken := withAbortMark(r)
	child := newBufferedResponseWriter()
	call(child, r)
	if child.status == 0 || broken.Load() && child.status < http.StatusBadRequest {
		child.status = 0
		child.body.Reset()
		writeQuotaFailure(child, r, &execution.StatusError{
			Status: http.StatusBadGateway, Code: "UPSTREAM_RESPONSE_INCOMPLETE",
			Message: "the answer to the agent's own call broke off; the upstream may still process the request, so a retry can run and be billed twice",
			Headers: map[string]string{"X-Should-Retry": "false"},
		})
	}
	return child
}
