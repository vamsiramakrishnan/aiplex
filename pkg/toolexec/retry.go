package toolexec

import (
	"context"
	"net/http"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
)

// TransportRetry retries an upstream tool request whose transport failed
// (no HTTP response was read: a refused or reset connection, a timeout
// waiting for headers). An HTTP status, a JSON-RPC error or an invalid
// response is never retried. It applies to tools/list, which only reads,
// and to a tools/call only when Call says the tool may be repeated.
type TransportRetry struct {
	// Attempts is the total number of tries (at most 3). 0 or 1 is off.
	Attempts int
	// Backoff is the wait before each retry.
	Backoff time.Duration
	// Call reports whether a tools/call may be sent again after a transport
	// failure. The host answers true only for tools whose gateway-observed
	// MCP annotation readOnlyHint is true; nil never retries a call.
	Call func(context.Context, Request) bool
}

func (t *TransportRetry) attempts() int {
	if t == nil || t.Attempts < 2 {
		return 1
	}
	if t.Attempts > 3 {
		return 3
	}
	return t.Attempts
}

// sendFailure is a request that got no response, over all of its tries.
type sendFailure struct {
	notSent bool // no try obtained a connection
	// err is the *execution.UpstreamError, or what stopped a try before it was
	// sent: errCredential or an error of BeforeDispatch.
	err error
}

func (f *sendFailure) dispatch() string {
	if f.notSent {
		return "not_sent"
	}
	return "unknown"
}

func (g *Gateway) sendWithSession(ctx context.Context, method string, body []byte, retryTransport bool, sessionID string) (Credential, *http.Response, *sendFailure) {
	policy := retry.Policy{MaxAttempts: 1}
	if retryTransport && g.options.Retry != nil {
		// A fixed wait: Base and Max equal, no jitter.
		wait := g.options.Retry.Backoff
		policy = retry.Policy{MaxAttempts: g.options.Retry.attempts(), Backoff: retry.Backoff{Base: wait, Max: wait, Jitter: retry.NoJitter}}
	}
	recheck := g.options.BeforeDispatch != nil
	ctx, trace := execution.TraceDispatch(ctx)
	var credential Credential
	var response *http.Response
	err := retry.Do(ctx, policy, func(ctx context.Context, _ int) error {
		if recheck {
			if err := g.options.BeforeDispatch(ctx); err != nil {
				return retry.Permanent(err)
			}
		}
		cred, upstream, err := g.upstreamRequestWithSession(ctx, method, body, sessionID)
		if err != nil {
			return retry.Permanent(errCredential{err})
		}
		if recheck {
			if err := g.options.BeforeDispatch(ctx); err != nil {
				return retry.Permanent(err)
			}
		}
		// Only a transport failure (no response read) reaches here as an
		// error; an HTTP status is returned to the caller, never retried.
		resp, err := g.client.Do(upstream)
		if err != nil {
			return trace.SendFailed(ctx, err)
		}
		credential, response = cred, resp
		return nil
	})
	if err != nil {
		return nil, nil, &sendFailure{notSent: trace.NotSent(), err: err}
	}
	response.Body = trace.Body(ctx, response)
	return credential, response, nil
}

// errCredential marks a credential failure (never retried).
type errCredential struct{ error }
