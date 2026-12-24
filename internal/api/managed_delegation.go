package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const (
	maxDelegationDepth    = 4
	maxDelegationChildren = 16
	delegationTimeout     = 5 * time.Minute
)

type managedDelegationKey struct{}

// These values only travel between managed handlers in the same request context.
// Request IDs may originate at ingress. The run ID, checks and allowances never do.
type delegationRun struct {
	id, rootRequest string
	remaining       int // Siblings run sequentially; only the orchestration loop mutates this.
	period          quotaplex.Period
}

type delegationGrant struct {
	run               *delegationRun
	parent            *delegationGrant
	agentID           string
	check             func(context.Context) error
	amountUSD, drawID string
}

func delegationFrom(ctx context.Context) *delegationGrant {
	g, _ := ctx.Value(managedDelegationKey{}).(*delegationGrant)
	return g
}

func startDelegation(r *http.Request, now time.Time, requestID string) (*http.Request, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(r.Context(), delegationTimeout)
	run := &delegationRun{
		id:          "run-" + processRequestToken + "-" + formatUint(processRequestCounter.Add(1)),
		rootRequest: requestID,
		remaining:   maxDelegationChildren,
		period:      quotaplex.Period{Kind: "fixed", Start: now.UTC(), End: now.UTC().Add(delegationTimeout)},
	}
	return r.WithContext(context.WithValue(ctx, managedDelegationKey{}, &delegationGrant{run: run})), cancel
}

func (g *delegationGrant) recheck(ctx context.Context) error {
	if g == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return quotaStatus(408, "DELEGATION_EXPIRED", "the managed delegation is canceled or its deadline elapsed")
	}
	for grant := g; grant != nil; grant = grant.parent {
		if grant.check != nil {
			if err := grant.check(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

// The provider leaf draws from every enclosing subtree ceiling. Internal agent
// wrappers and local skill lookups make no provider call. Opaque remote agents
// are refused when a cost ceiling applies because their private work is unbounded.
func (g *delegationGrant) costDraws(in QuotaInvocation, meters map[string]quotaplex.Meter) ([]quotaplex.BudgetDraw, error) {
	if g == nil || in.Plane == usageledger.PlaneSkills || (in.Plane == usageledger.PlaneA2A && in.Target.Provider == "aiplex-agent") {
		return nil, nil
	}
	var draws []quotaplex.BudgetDraw
	for grant := g; grant != nil; grant = grant.parent {
		if grant.amountUSD == "" {
			continue
		}
		if in.Plane != usageledger.PlaneLLM {
			return nil, quotaStatus(403, "DELEGATION_COST_UNKNOWN", "the provider cannot bound all descendant charges")
		}
		scale, found, err := moneyScale(meters, "USD")
		if err != nil || !found {
			return nil, quotaStatus(403, "DELEGATION_COST_UNKNOWN", "a USD meter is required for this delegation")
		}
		limit, err := budgets.ParseAmount(grant.amountUSD, scale)
		if err != nil {
			return nil, quotaStatus(403, "DELEGATION_COST_UNKNOWN", "the ceiling cannot be represented by the USD meter")
		}
		draws = append(draws, quotaplex.BudgetDraw{ID: grant.drawID, Unit: quotaplex.DrawCost, Currency: "USD", Scale: scale, Limit: limit, Period: g.run.period, OnUnknownCost: quotaplex.UnknownCostDeny})
	}
	return draws, nil
}

func delegatedAccessError(err error) error {
	if errors.Is(err, agentplex.ErrForbidden) || errors.Is(err, agentplex.ErrNotFound) || errors.Is(err, agentplex.ErrVersionNotFound) {
		return quotaStatus(403, "DELEGATION_DENIED", "the pinned agent is unavailable to this delegation")
	}
	return quotaStatus(503, "DELEGATION_UNAVAILABLE", "the pinned agent's authority could not be verified")
}

// Every provider dispatch rechecks the callers' access to the pinned chain,
// the parent's publication revision and the access point's current admission.
// The execution identity always remains the originally verified actor.
func (h *ConnectedHandler) grantDelegateChild(r *http.Request, tenant string, caller sharing.Caller, shared *agentplex.SharedAgent, ver *agentplex.SharedAgentVersion, pin agentplex.AgentPin, ap *AccessPoint, parentBody, childBody []byte) (*delegationGrant, error) {
	ctx := r.Context()
	prior := delegationFrom(ctx)
	depth := 0
	for g := prior; g != nil; g = g.parent {
		if g.agentID != "" {
			depth++
		}
		if g.agentID == pin.AgentID || pin.AgentID == shared.ID {
			return nil, quotaStatus(403, "DELEGATION_CYCLE", "the managed path repeats an agent")
		}
	}
	if depth >= maxDelegationDepth || prior.run.remaining == 0 {
		return nil, quotaStatus(403, "DELEGATION_LIMIT", "the root reached its child count or depth limit")
	}
	svc := h.agentPlexService()
	lookup := h.agentTierLookup(tenant)
	check := func(ctx context.Context) error {
		reqWithCtx := r.WithContext(ctx)
		ag, v, err := svc.ResolveForInvoke(ctx, caller, shared.ID, ver.Version, lookup)
		if err != nil {
			return delegatedAccessError(err)
		}
		if ag.Revision != shared.Revision || v.Digest != ver.Digest {
			return quotaStatus(409, "DELEGATION_CHANGED", "the parent agent changed after admission")
		}
		summary, err := h.evaluateAgentTrust(ctx, tenant, ag, v.Digest)
		if err != nil {
			return delegatedAccessError(err)
		}
		if err = h.checkDelegatedAgentAdmission(ctx, reqWithCtx, tenant, caller, ag, v.Version, v.Digest, summary, parentBody, ap, "parent trust or access point policy refused the delegation"); err != nil {
			return err
		}
		owner := resolveSharedAgentOwnerCaller(tenant, ag.Owner, v, caller)
		if _, _, err = svc.ResolveForInvoke(ctx, owner, pin.AgentID, pin.Digest, lookup); err != nil {
			return delegatedAccessError(err)
		}
		child, childVer, err := svc.ResolveForInvoke(ctx, caller, pin.AgentID, pin.Digest, lookup)
		if err != nil {
			return delegatedAccessError(err)
		}
		if childVer.Digest != pin.Digest {
			return quotaStatus(403, "DELEGATION_DENIED", "the pinned child digest changed")
		}
		summary, err = h.evaluateAgentTrust(ctx, tenant, child, childVer.Digest)
		if err != nil {
			return delegatedAccessError(err)
		}
		if err = h.checkDelegatedAgentAdmission(ctx, reqWithCtx, tenant, caller, child, childVer.Version, pin.Digest, summary, childBody, ap, "child trust or access point policy refused dispatch"); err != nil {
			return err
		}
		return nil
	}
	grant := &delegationGrant{run: prior.run, parent: prior, agentID: shared.ID, check: check}
	if err := ctx.Err(); err != nil {
		return nil, quotaStatus(408, "DELEGATION_EXPIRED", "the managed delegation is canceled or its deadline elapsed")
	}
	if err := check(ctx); err != nil {
		return nil, err
	}
	prior.run.remaining--
	return grant, nil
}

func (h *ConnectedHandler) checkDelegatedAgentAdmission(
	ctx context.Context,
	r *http.Request,
	tenant string,
	caller sharing.Caller,
	ag *agentplex.SharedAgent,
	version, digest string,
	summary trust.Summary,
	body []byte,
	ap *AccessPoint,
	denyMsg string,
) error {
	if ok, _, _, _ := h.checkAgentTrustAndLocalRules(ctx, caller, ag.ID, "agentplex", version, digest, summary, body, ap); !ok {
		return quotaStatus(403, "DELEGATION_DENIED", denyMsg)
	}
	if _, _, polErr := h.evaluateAgentAccessPolicyWithStepUp(ctx, r, tenant, caller, sharedAgentAccessPolicyFacts(ag, summary), "invoke", body, ap, nil); polErr != nil {
		return polErr
	}
	return nil
}

func (h *ConnectedHandler) invokeDelegateChildren(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, shared *agentplex.SharedAgent, ver *agentplex.SharedAgentVersion, ap *AccessPoint, call *accessPointCall, parentID, parentAttemptID, input string, parentBody []byte) ([]agentplex.ChildInvocation, string, string, error) {
	root := delegationFrom(r.Context()).run
	inputBody, err := json.Marshal(map[string]string{"input": input})
	if err != nil {
		return nil, "", root.rootRequest, err
	}
	var completed []agentplex.ChildInvocation
	var output strings.Builder
	for _, pin := range ver.Spec.Delegation.Children {
		grant, err := h.grantDelegateChild(r, tenant, caller, shared, ver, pin, ap, parentBody, inputBody)
		if err != nil {
			writeExecutionAdmissionError(w, r, err)
			return completed, "", root.rootRequest, err
		}
		if ceiling := ver.Spec.Delegation.MaxCostUSD; ceiling != "" {
			if parentAttemptID == "" {
				err = quotaStatus(503, "QUOTA_UNAVAILABLE", "the delegation ceiling requires a durable parent quota attempt")
				writeExecutionAdmissionError(w, r, err)
				return completed, "", root.rootRequest, err
			}
			grant.amountUSD, grant.drawID = ceiling, "delegation/"+parentAttemptID
		}
		ctx, childID := newChildRequestContext(r.Context(), parentID)
		ctx = context.WithValue(ctx, managedDelegationKey{}, grant)
		child := delegateRequest(r.WithContext(ctx), call, "/api/v1/a2a/shared/"+pin.AgentID+"/invoke", pin.AgentID, inputBody)
		child.URL.RawQuery = url.Values{"digest": {pin.Digest}}.Encode()
		namespaceChildIdempotencyHeader(child.Header, "child-agent:"+pin.AgentID)
		childBuf := newBufferedResponseWriter()
		if err = h.executionAdmission(child, tenant); err != nil {
			writeExecutionAdmissionError(childBuf, child, err)
		} else {
			h.executeSharedAgentInvocation(childBuf, child, tenant, caller, pin.AgentID, inputBody, ap, call, false)
		}
		if childBuf.statusCode() >= 400 {
			// Keep the refusal code; the caller needs the ROOT receipt to inspect
			// previously completed siblings before considering another invocation.
			copyBufferedHeaders(w.Header(), childBuf.Header())
			w.WriteHeader(childBuf.statusCode())
			_, _ = w.Write(childBuf.body.Bytes())
			return completed, "", root.rootRequest, fmt.Errorf("managed child refused (%d)", childBuf.statusCode())
		}
		var reply SharedAgentInvokeResponse
		if err = json.Unmarshal(childBuf.body.Bytes(), &reply); err != nil || reply.Digest != pin.Digest || reply.RequestID != childID {
			err = quotaStatus(502, "DELEGATION_RESULT_UNAVAILABLE", "the completed child's result could not be verified")
			writeExecutionAdmissionError(w, r, err)
			return completed, "", root.rootRequest, err
		}
		completed = append(completed, agentplex.ChildInvocation{AgentPin: pin, RequestID: childID})
		if int64(output.Len()+len(reply.Output)+1) > h.maxAgentBodyBytes() {
			err = quotaStatus(502, "DELEGATION_RESULT_TOO_LARGE", "the managed child output exceeded the aggregate limit")
			writeExecutionAdmissionError(w, r, err)
			return completed, "", root.rootRequest, err
		}
		if output.Len() > 0 {
			output.WriteByte('\n')
		}
		output.WriteString(reply.Output)
	}
	return completed, output.String(), root.rootRequest, nil
}

func writeDelegationFailure(w http.ResponseWriter, r *http.Request, status int, headers http.Header, body []byte, completed []agentplex.ChildInvocation) {
	code, message, ok := aiplexError(headers.Get("Content-Type"), body)
	if fromHeader := headers.Get(errorcode.Header); fromHeader != "" {
		code = fromHeader
		// Model handlers render local refusals in the client wire format.
		// Provider response header allowlists exclude the local refusal marker.
		if !ok && (nonRetryableQuotaExhaustion(status, code) || upstreamCode(code)) {
			var native struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(body, &native) == nil && len(native.Error.Message) <= 512 {
				message, ok = native.Error.Message, true
			}
		}
	}
	if code == "" {
		code = "DELEGATION_FAILED"
	}
	if !ok || message == "" {
		message = "A managed child did not return a verified result."
	}
	run := delegationFrom(r.Context()).run
	details := map[string]any{"delegation_run_id": run.id, "root_request_id": run.rootRequest, "completed_children": completed}
	mergeChildErrorDetails(details, headers, body)
	for _, hdr := range []string{"WWW-Authenticate", elevationHeaderID, "Retry-After"} {
		if v := headers.Get(hdr); v != "" {
			w.Header().Set(hdr, v)
		}
	}
	if retry := headers.Get("X-Should-Retry"); retry != "" {
		if len(completed) > 0 {
			retry = "false" // a repeat runs the completed children again
		}
		w.Header().Set("X-Should-Retry", retry)
	}
	errorcode.Set(w.Header(), code)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set(AccessPointRequestIDHeader, run.rootRequest)
	JSON(w, status, models.APIError{Code: code, Message: message, Details: details, RequestID: run.rootRequest, TraceID: telemetry.TraceID(r.Context())})
}

func mergeChildErrorDetails(details map[string]any, headers http.Header, body []byte) {
	if len(body) > 0 {
		var childErr models.APIError
		if json.Unmarshal(body, &childErr) == nil {
			for k, v := range childErr.Details {
				if _, exists := details[k]; !exists {
					details[k] = v
				}
			}
		}
	}
	if elevID := headers.Get(elevationHeaderID); elevID != "" {
		if _, exists := details["elevation_id"]; !exists {
			details["elevation_id"] = elevID
		}
	}
}
