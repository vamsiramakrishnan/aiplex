package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/capability"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Policy rules on tool calls. The connection's tools.rules and the access
// point's tools[].rules are two independent rule sets; a call must pass both,
// so an access point can only add restrictions. Both run after the name
// lists, the caller's mcp:tools scope and read_only, and before quota, hooks
// and the upstream credential. See pkg/toolpolicy for the evaluation order.

// rulesFor compiles the connection's rules and the access point's rules for
// this connection. A compilation failure of saved rules (they were validated
// on save, so this means the stored record is damaged) is returned so the
// caller can fail closed.
func (h *ConnectedHandler) rulesFor(r *http.Request, connection ToolConnection) (conn, ap *toolpolicy.Set, apID string, err error) {
	if connection.Tools != nil {
		if conn, err = toolpolicy.CompileCached(connection.Tools.Rules); err != nil {
			return nil, nil, "", err
		}
	}
	if call := accessPointCallFrom(r.Context()); call != nil {
		apID = call.ID
		if ap, err = toolpolicy.CompileCached(call.toolRules[connection.ID]); err != nil {
			return nil, nil, "", err
		}
	}
	return conn, ap, apID, nil
}

// accessPointLabels are the trusted labels of the access point the call
// entered through (access_point.labels in rules); empty otherwise.
func accessPointLabels(r *http.Request) map[string]string {
	if call := accessPointCallFrom(r.Context()); call != nil {
		return call.labels
	}
	return nil
}

// toolPolicyCaller derives the caller facts from the verified identity only.
func (h *ConnectedHandler) toolPolicyCaller(ctx context.Context, tenant string) (toolpolicy.Caller, error) {
	identity := GetWIFIdentity(ctx)
	if identity == nil || identity.PrincipalID == "" {
		return toolpolicy.Caller{}, errors.New("verified identity required")
	}
	caller := toolpolicy.Caller{Principal: identity.PrincipalID}
	if call := accessPointCallFrom(ctx); call != nil {
		caller.Kind, caller.Client = call.CallerKind, call.ClientID
	} else {
		resolved, err := h.resolveAccessPointCaller(ctx, tenant, identity)
		if err != nil {
			return toolpolicy.Caller{}, err
		}
		caller.Kind, caller.Client = resolved.Kind, resolved.ClientID
	}
	switch {
	case identity.ActorID != "":
		caller.Agent = identity.ActorID
	case !identity.IsWorkforce:
		caller.Agent = identity.PrincipalID
	}
	// Same rule as access point subjects and role bindings: a group view the
	// verifier recorded as missing or invalid is unknown, not empty.
	if view, known := auth.VerifiedIdentityGroups(identity, time.Now()); known {
		caller.GroupsKnown = true
		caller.GroupSource = view.Source
		caller.Groups = view.IDs
		refs := make([]accesspolicy.GroupRef, 0, len(view.IDs))
		for _, gid := range view.IDs {
			refs = append(refs, accesspolicy.GroupRef{Source: view.Source, ID: gid})
		}
		caller.GroupRefs = refs
	}
	return caller, nil
}

func policyAnnotations(listed toolexec.ListedTool) toolpolicy.Annotations {
	return toolpolicy.Annotations{ReadOnly: listed.ReadOnlyHint, Destructive: listed.DestructiveHint, Idempotent: listed.IdempotentHint, OpenWorld: listed.OpenWorldHint}
}

func policyDenial(d toolpolicy.Decision) *toolexec.Denial {
	return &toolexec.Denial{Code: toolexec.RPCForbidden, Reason: d.Class, Message: d.Message, Rule: d.RuleID}
}

// installToolRules wires rule evaluation into the call path and tools/list.
// Rules are evaluated inside Authorize, after the checks governToolExecution
// installed. A call whose rules cannot be loaded, whose caller cannot be
// established or whose arguments cannot be evaluated is refused.
func (h *ConnectedHandler) installToolRules(r *http.Request, tenant string, record resources.Record, connection ToolConnection, opts *toolexec.Options, usage *usageCapture) {
	connRules, apRules, apID, rulesErr := h.rulesFor(r, connection)
	policies, apPolErr := h.compiledAccessPolicies(r.Context(), tenant)
	if rulesErr == nil && apPolErr == nil && connRules.Len()+apRules.Len() == 0 && len(policies) == 0 {
		return
	}
	unavailable := func() error {
		if rulesErr != nil {
			usage.policyDecision(toolpolicy.ClassError, "")
			telemetry.Metrics().RecordToolPolicy(r.Context(), "error")
			return &toolexec.Denial{Code: toolexec.RPCForbidden, Reason: toolpolicy.ClassError, Message: "tool policy could not be evaluated; the call was refused"}
		}
		usage.accessPolicyDecision("", "", "access_policy_unavailable")
		telemetry.Metrics().RecordAccessPolicy(r.Context(), accesspolicy.PlaneTool, accesspolicy.ModeEnforce, "error")
		return &toolexec.Denial{Code: toolexec.RPCForbidden, Reason: "access_policy_unavailable", Message: "access policy could not be evaluated; the call was refused"}
	}
	reqMethod, reqPath, reqTraceID := r.Method, r.URL.Path, GetRequestID(r.Context())
	apLabels := accessPointLabels(r)
	inner := opts.Authorize
	if rulesErr != nil || apPolErr != nil {
		// Saved rules or access policies cannot be loaded/compiled: fail closed on calls and listings.
		opts.Authorize = func(context.Context, contracts.RequestContext, toolexec.Connection, toolexec.Request) error {
			return unavailable()
		}
		if opts.List != nil {
			list := *opts.List
			list.Visible = func(context.Context, contracts.RequestContext, toolexec.ListedTool) bool { return false }
			opts.List = &list
		}
		return
	}
	opts.Authorize = func(ctx context.Context, trusted contracts.RequestContext, c toolexec.Connection, request toolexec.Request) error {
		// An expired isolated call must pass policy before even a discovery
		// request. Keep the denial pending until fresh facts are available.
		pending := inner(ctx, trusted, c, request)
		if pending != nil && !needsToolDiscovery(c, pending) {
			return pending
		}
		var caller toolpolicy.Caller
		if connRules.Len()+apRules.Len() > 0 {
			var err error
			caller, err = h.toolPolicyCaller(r.Context(), tenant)
			if err != nil {
				usage.policyDecision(toolpolicy.ClassError, "")
				telemetry.Metrics().RecordToolPolicy(r.Context(), "error")
				return &toolexec.Denial{Code: toolexec.RPCForbidden, Reason: toolpolicy.ClassError, Message: "tool policy could not be evaluated; the call was refused"}
			}
			facts := toolpolicy.Facts{ToolName: request.Name, ToolConnection: connection.ID, HasArgs: true, Caller: caller, AccessPointID: apID, Time: time.Now().UTC(), AccessPointTags: apLabels}
			args, err := toolpolicy.ParseArgs(request.Arguments)
			if err != nil {
				usage.policyDecision(toolpolicy.ClassError, "")
				telemetry.Metrics().RecordToolPolicy(r.Context(), "error")
				return &toolexec.Denial{Code: toolexec.RPCForbidden, Reason: toolpolicy.ClassError, Message: "tool policy could not be evaluated; the call was refused"}
			}
			facts.Args = args
			facts.Annotations = h.policyAnnotationsFor(ctx, tenant, record, request.Name)
			for _, set := range []*toolpolicy.Set{connRules, apRules} {
				d := set.Evaluate(ctx, facts)
				if pending == nil || !d.Allowed {
					telemetry.Metrics().RecordToolPolicy(ctx, decisionLabel(d))
				}
				if !d.Allowed {
					usage.policyDecision(d.Class, d.RuleID)
					return policyDenial(d)
				}
			}
		}
		if len(policies) > 0 {
			annotations := h.policyAnnotationsFor(ctx, tenant, record, request.Name)
			dec := accesspolicy.EvaluateCompiledStack(ctx, policies, accesspolicy.EvalInput{
				Plane:       accesspolicy.PlaneTool,
				Now:         time.Now().UTC(),
				Caller:      h.accessPolicyCaller(r),
				AccessPoint: accesspolicy.AccessPoint{ID: apID, Labels: apLabels},
				Request: accesspolicy.RequestFacts{
					TenantID: tenant,
					Method:   reqMethod,
					Path:     reqPath,
					TraceID:  reqTraceID,
				},
				Tool: accesspolicy.ToolFacts{
					ConnectionID: connection.ID,
					Name:         request.Name,
					Annotations:  accessPolicyToolAnnotations(annotations),
				},
				Args: request.Arguments,
			})
			if pending == nil && len(dec.AuditHits) > 0 {
				usage.accessPolicyAudit(dec.AuditHits)
				for _, hit := range dec.AuditHits {
					outcome := "deny"
					if hit.Class == accesspolicy.ClassEvalError {
						outcome = "error"
					}
					telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneTool, accesspolicy.ModeAudit, outcome)
				}
			}
			enforceEvaluated := dec.Evaluated - len(auditMatchedCount(dec.Matched))
			if !dec.Allowed {
				if dec.Decision == accesspolicy.DecisionRequireApproval {
					if pending != nil {
						// Never spend a one-use approval on discovery.
						return errors.Unwrap(pending)
					}
					telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneTool, accesspolicy.ModeEnforce, "require_approval")
					canonURI := capability.ForTool(tenant, connection.ID).WithSubresource(request.Name).String()
					if canonURI == "" {
						canonURI = capability.ForTool(tenant, connection.ID).String()
					}
					_, ch, stepErr := h.resolveStepUpApproval(ctx, r, tenant, accesspolicy.PlaneTool, connection.ID, request.Name, canonURI, request.Arguments, dec, usage)
					if stepErr == nil {
						if enforceEvaluated > 0 {
							telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneTool, accesspolicy.ModeEnforce, "allow")
						}
						return nil
					}
					var details map[string]string
					if ch != nil {
						details = map[string]string{
							"elevation_id":  ch.ElevationID,
							"policy_id":     ch.PolicyID,
							"expires_at":    ch.ExpiresAt,
							"canonical_uri": canonURI,
						}
					}
					return &toolexec.Denial{
						Status:  stepErr.Status,
						Code:    toolexec.RPCForbidden,
						Reason:  strings.ToLower(stepErr.Code),
						Message: stepErr.Message,
						Rule:    dec.RuleID,
						Details: details,
						Headers: stepErr.Headers,
					}
				}
				outcome := "deny"
				class := "access_policy_denied"
				if dec.Class == accesspolicy.ClassEvalError {
					outcome = "error"
					class = "access_policy_unavailable"
				}
				telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneTool, accesspolicy.ModeEnforce, outcome)
				usage.accessPolicyDecision(dec.PolicyID, dec.RuleID, class)
				msg := dec.Message
				if dec.Class == accesspolicy.ClassEvalError {
					if dec.Reason == accesspolicy.ReasonGroupsUnknown {
						msg = "verified group membership is required to evaluate access policy"
					} else {
						msg = "access policy could not be evaluated; the call was refused"
					}
				} else if msg == "" {
					msg = "tool call denied by access policy"
				}
				return &toolexec.Denial{Code: toolexec.RPCForbidden, Reason: class, Message: msg, Rule: dec.RuleID}
			}
			if pending == nil && enforceEvaluated > 0 {
				telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneTool, accesspolicy.ModeEnforce, "allow")
			}
		}
		return pending
	}
	if opts.List == nil {
		return
	}
	list := *opts.List
	visible := list.Visible
	var caller toolpolicy.Caller
	var callerErr error
	var apCaller accesspolicy.Caller
	authorize := list.Authorize
	list.Authorize = func(ctx context.Context, trusted contracts.RequestContext, c toolexec.Connection) error {
		if err := authorize(ctx, trusted, c); err != nil {
			return err
		}
		caller, callerErr = h.toolPolicyCaller(r.Context(), tenant)
		apCaller = h.accessPolicyCaller(r)
		return nil
	}
	list.Visible = func(ctx context.Context, trusted contracts.RequestContext, tool toolexec.ListedTool) bool {
		if !visible(ctx, trusted, tool) {
			return false
		}
		if callerErr != nil {
			return false
		}
		ann := policyAnnotations(tool)
		facts := toolpolicy.Facts{ToolName: tool.Name, ToolConnection: connection.ID, Annotations: ann, Caller: caller, AccessPointID: apID, Time: time.Now().UTC(), AccessPointTags: apLabels}
		if connRules.Hidden(ctx, facts) || apRules.Hidden(ctx, facts) {
			return false
		}
		if len(policies) > 0 {
			if !accesspolicy.VisibleCompiled(ctx, policies, accesspolicy.EvalInput{
				Plane:       accesspolicy.PlaneTool,
				Now:         time.Now().UTC(),
				Caller:      apCaller,
				AccessPoint: accesspolicy.AccessPoint{ID: apID, Labels: apLabels},
				Request: accesspolicy.RequestFacts{
					TenantID: tenant,
					Method:   reqMethod,
					Path:     reqPath,
					TraceID:  reqTraceID,
				},
				Tool: accesspolicy.ToolFacts{
					ConnectionID: connection.ID,
					Name:         tool.Name,
					Annotations:  accessPolicyToolAnnotations(ann),
				},
			}) {
				return false
			}
		}
		return true
	}
	opts.List = &list
}

func decisionLabel(d toolpolicy.Decision) string {
	switch {
	case d.Allowed:
		return "allow"
	case d.Class == toolpolicy.ClassError:
		return "error"
	}
	return "deny"
}

// policyAnnotationsFor returns the gateway-observed annotations of a tool.
// Missing, stale or other-revision observations are unknown (absent in the
// expression), exactly as for read_only.
func (h *ConnectedHandler) policyAnnotationsFor(ctx context.Context, tenant string, record resources.Record, name string) toolpolicy.Annotations {
	saved, err := h.Store.Get(ctx, tenant, toolAnnotationsKind, record.ID)
	if err != nil {
		return toolpolicy.Annotations{}
	}
	var annotations toolAnnotations
	if json.Unmarshal(saved.Spec, &annotations) != nil || annotations.ConnectionID != record.ID || annotations.Revision != record.Revision || !annotations.fresh(name, h.annotationNow()) {
		return toolpolicy.Annotations{}
	}
	pick := func(m map[string]bool) *bool {
		if v, ok := m[name]; ok {
			return &v
		}
		return nil
	}
	return toolpolicy.Annotations{ReadOnly: pick(annotations.ReadOnly), Destructive: pick(annotations.Destructive), Idempotent: pick(annotations.Idempotent), OpenWorld: pick(annotations.OpenWorld)}
}

// toolPolicySpanAttributes marks an exchange a policy rule refused: the class
// and the deciding rule identifier, never arguments.
func toolPolicySpanAttributes(record usageledger.Record) []attribute.KeyValue {
	if record.ErrorClass != toolpolicy.ClassDenied && record.ErrorClass != toolpolicy.ClassError {
		return nil
	}
	attrs := []attribute.KeyValue{attribute.String(telemetry.AttrToolPolicyDecision, record.ErrorClass)}
	if record.ToolPolicyRule != "" {
		attrs = append(attrs, attribute.String(telemetry.AttrToolPolicyRule, record.ToolPolicyRule))
	}
	return attrs
}

// policyDecision records a refusal by policy: the error class and the deciding
// rule identifier, never arguments or caller facts.
func (c *usageCapture) policyDecision(class, rule string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.errorCode = class
	c.record.ToolPolicyRule = rule
	c.mu.Unlock()
}
