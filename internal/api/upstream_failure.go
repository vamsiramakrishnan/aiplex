package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/rs/zerolog"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// agentCallLimit bounds an agent invocation and an A2A call without streaming.
const agentCallLimit = 30 * time.Minute

// upstreamTarget is what a call went to, as the usage ledger names it, and the
// setting that limits the whole call.
type upstreamTarget struct {
	tenant, plane, resourceID string
	limitName                 string
	limit                     time.Duration
}

// noteUpstreamFailure records that an upstream call brought the caller no complete
// answer, or AIPlex no usage: the class for the usage ledger, and one line for the
// operator. The caller of AIPlex learns neither the cause nor the address. A caller
// that has gone ended the call itself.
func noteUpstreamFailure(r *http.Request, runtime *connections.Runtime, usage *usageCapture, target upstreamTarget, failure modelapi.UpstreamFailure) {
	if execution.CallerGone(r.Context()) {
		return
	}
	line := zerolog.Ctx(r.Context()).Warn().
		Str("tenant", target.tenant).
		Str("plane", target.plane).
		Str("resource_id", target.resourceID).
		Str("operation", failure.Operation).
		Str("kind", failure.Kind).
		Int64("elapsed_ms", failure.Elapsed.Milliseconds())
	if ap := accessPointCallFrom(r.Context()); ap != nil {
		line = line.Str("access_point", ap.ID)
	}
	if failure.Model != "" {
		line = line.Str("model", failure.Model)
	}
	if failure.AttemptID != "" {
		line = line.Str("attempt_id", failure.AttemptID)
	}
	if failure.Status != 0 {
		line = line.Int("provider_status", failure.Status)
	}
	cause, message := failure.Err, "upstream call failed"
	switch failure.Kind {
	case modelapi.FailureProviderError:
		usage.noteClass("upstream_error")
	case modelapi.FailureUsageMissing:
		usage.noteClass(modelapi.FailureUsageMissing)
		usage.markIncomplete()
		message = "upstream usage missing"
	}
	var transport *execution.UpstreamError
	if errors.As(failure.Err, &transport) {
		cause = transport.Err
		line = line.Str("phase", string(transport.Phase)).
			Str("dispatch", transport.Dispatch())
		if transport.TimedOut {
			usage.noteClass("timeout")
			if name, limit := target.reached(r, runtime, transport); name != "" {
				line = line.Str("limit", name).Int64("limit_ms", limit.Milliseconds())
			}
		} else if transport.Status == 0 {
			usage.noteClass("upstream_error") // the status 101 of a session does not say so
		}
	}
	line.Str("error", endpointpolicy.Cause(cause)).Msg(message)
}

// reached names the time limit that ended the call. It is empty when that was none
// of ours: the operating system gives up on a dead connection too, and a caller
// such as a task has a deadline of its own.
func (t upstreamTarget) reached(r *http.Request, runtime *connections.Runtime, failure *execution.UpstreamError) (string, time.Duration) {
	if failure.CallLimit {
		if r.Context().Err() != nil {
			return "", 0
		}
		return t.limitName, t.limit
	}
	var limits endpointpolicy.Limits
	if runtime != nil {
		limits = runtime.Policy.Limits()
	}
	var name string
	var limit time.Duration
	switch failure.Phase {
	case execution.PhaseConnect:
		name, limit = "connect_timeout", limits.Connect
	case execution.PhaseTLS:
		name, limit = "tls_handshake_timeout", limits.TLSHandshake
	case execution.PhaseHeaders:
		name, limit = "response_header_timeout", limits.ResponseHeader
	}
	if limit == 0 || failure.Elapsed < limit {
		return "", 0
	}
	return name, limit
}

// noteAgentFailure is noteUpstreamFailure for an agent connection.
func noteAgentFailure(r *http.Request, runtime *connections.Runtime, usage *usageCapture, tenant, connectionID, operation string, limit time.Duration, failure *execution.UpstreamError) {
	usage.set(func(*usageledger.Record) { usage.agentFailed = true })
	noteUpstreamFailure(r, runtime, usage, upstreamTarget{
		tenant: tenant, plane: usageledger.PlaneA2A, resourceID: connectionID,
		limitName: "agent_call_limit", limit: limit,
	}, transportFailure(operation, usage, failure))
}

// transportFailure describes the failed call of a tool or an agent as the model
// gateway describes its own.
func transportFailure(operation string, usage *usageCapture, failure *execution.UpstreamError) modelapi.UpstreamFailure {
	return modelapi.UpstreamFailure{
		Kind: failure.Kind(), Operation: operation, AttemptID: usage.quotaAttempt(),
		Status: failure.Status, Elapsed: failure.Elapsed, Err: failure,
	}
}

// writeAgentFailure answers a failed agent call. A time limit has the same code on
// every plane; for anything else the route keeps its own. Nobody reads the answer
// of a caller that has gone.
func writeAgentFailure(w http.ResponseWriter, r *http.Request, failure *execution.UpstreamError, code string) {
	if execution.CallerGone(r.Context()) {
		return
	}
	refusal := failure.Refusal()
	if !failure.TimedOut {
		refusal.Code = code
	}
	writeQuotaFailure(w, r, refusal)
}

// agentErrorClass is the class of an error that the agent itself answered. A server
// error is a failure of the agent, whatever its number.
func agentErrorClass(status int) string {
	if status >= http.StatusInternalServerError {
		return "upstream_error"
	}
	return errorClass(status)
}
