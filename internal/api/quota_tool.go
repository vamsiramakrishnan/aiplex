package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/capability"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolauth"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type quotaToolConfiguration struct {
	Connection     ToolConnection        `json:"connection"`
	Revision       uint64                `json:"revision"`
	Identity       connections.Identity  `json:"identity"`
	Network        endpointpolicy.Config `json:"network"`
	NetworkProfile *resources.Record     `json:"network_profile,omitempty"`
	OAuthGrantID   string                `json:"oauth_grant_id,omitempty"`
}

func (h *ConnectedHandler) toolConfiguration(ctx context.Context, tenant string, record resources.Record, connection ToolConnection) (quotaToolConfiguration, error) {
	if h.Runtime == nil || h.Runtime.Policy == nil || connection.Execution == nil || connection.ID != record.ID || connection.ID == "" || record.TenantID != tenant || record.Kind != "tool-connection" {
		return quotaToolConfiguration{}, fmt.Errorf("tool execution configuration is unavailable")
	}
	config := *connection.Execution
	if config.ID != connection.ID || config.Endpoint != connection.ResourceURL {
		return quotaToolConfiguration{}, fmt.Errorf("execution identity or endpoint does not bind the saved connection")
	}
	if err := config.Validate(); err != nil {
		return quotaToolConfiguration{}, err
	}
	if err := h.Runtime.Policy.ValidateURL(config.Endpoint); err != nil {
		return quotaToolConfiguration{}, err
	}
	result := quotaToolConfiguration{Connection: connection, Revision: record.Revision, Network: h.Runtime.Config.Network}
	if config.CredentialMode == toolexec.DelegatedOAuth {
		key, err := h.toolSessionKey(ctx, tenant, record, connection)
		if err != nil || h.ToolSessions == nil {
			return quotaToolConfiguration{}, fmt.Errorf("delegated tool authorization unavailable")
		}
		session, err := h.ToolSessions.Info(ctx, key)
		if err != nil {
			return quotaToolConfiguration{}, err
		}
		for _, required := range connection.Client.Scopes {
			found := false
			for _, granted := range session.Scopes {
				if granted == required {
					found = true
				}
			}
			if !found {
				return quotaToolConfiguration{}, fmt.Errorf("delegated tool grant has insufficient scopes")
			}
		}
		result.OAuthGrantID = session.GrantID
	} else if config.CredentialMode == toolexec.ConnectionAuth {
		if err := h.connectionAuthConfiguration(tenant, connection, &result); err != nil {
			return quotaToolConfiguration{}, err
		}
	} else {
		if err := h.Runtime.CheckDestination(tenant, config.IdentityRef, config.Endpoint); err != nil {
			return quotaToolConfiguration{}, err
		}
		identity, err := h.Runtime.Identity(tenant, config.IdentityRef)
		if err != nil {
			return quotaToolConfiguration{}, err
		}
		result.Identity = identity
	}
	if connection.NetworkProfileRef != "" {
		profile, err := h.Store.Get(ctx, tenant, "network-profile", connection.NetworkProfileRef)
		if err != nil {
			return quotaToolConfiguration{}, err
		}
		if profile.TenantID != tenant || profile.Kind != "network-profile" || profile.ID != connection.NetworkProfileRef {
			return quotaToolConfiguration{}, fmt.Errorf("network profile namespace mismatch")
		}
		result.NetworkProfile = &profile
	}
	return result, nil
}

// NativeTool is an explicit managed execution path, distinct from registration.
// It supports only operator-declared stateless JSON HTTP tools/call connections.
func (h *ConnectedHandler) NativeTool(w http.ResponseWriter, r *http.Request) {
	w, r, _ = ensureDispatchResponseWriter(w, r)
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	r, release, ok := h.requireExecutionAdmission(w, r, tenant)
	if !ok {
		return
	}
	defer release()
	call := accessPointCallFrom(r.Context())
	codeMode := call != nil && call.codeMode != nil
	if !codeMode && (len(r.Header.Values(codeModeHeader)) != 0 || len(r.Header.Values(codeRevisionHeader)) != 0) {
		Error(w, r, http.StatusBadRequest, "INVALID_PARAMS", "code mode requires an aggregate access point")
		return
	}
	id := idParam(r)
	w, r, usage := h.beginUsage(w, r, tenant, usageledger.PlaneMCP, id)
	defer usage.finish()
	record, err := h.Store.Get(r.Context(), tenant, "tool-connection", id)
	if err != nil {
		resourceError(w, r, err)
		return
	}
	var connection ToolConnection
	if json.Unmarshal(record.Spec, &connection) != nil || connection.ID != id {
		Error(w, r, 503, "TOOL_CONFIGURATION_UNAVAILABLE", "saved tool connection is invalid")
		return
	}
	configuration, err := h.toolConfiguration(r.Context(), tenant, record, connection)
	if err != nil {
		Error(w, r, 503, "TOOL_CONFIGURATION_UNAVAILABLE", "tool execution prerequisites are unavailable")
		return
	}
	if codeMode && !call.codeMode.bind(call.Revision, configuration) {
		Error(w, r, http.StatusConflict, "TOOL_CONFIGURATION_CHANGED", "code mode catalog changed; list tools again")
		return
	}
	var rawBody []byte
	var primReq toolexec.PrimitiveRequest
	var isNonCallPrimitive bool
	operation := toolexec.MethodToolsCall
	if r.Method == http.MethodPost && r.Body != nil {
		const maxToolBody = 1 << 20
		rawBody, err = io.ReadAll(io.LimitReader(r.Body, maxToolBody+1))
		if err != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "the request body could not be read")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(rawBody))
		r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(rawBody)), nil }
		if len(rawBody) <= maxToolBody {
			if parsed, pErr := toolexec.ParsePrimitiveRequest(rawBody); pErr == nil {
				operation = parsed.Method
				if isGovernedNonCallPrimitive(parsed.Method) {
					primReq = parsed
					isNonCallPrimitive = true
				}
			}
		}
	}
	config := *connection.Execution
	client := h.Runtime.Streaming
	if client == nil {
		client = h.Runtime.HTTP
	}
	// Upstream tool requests carry the exchange's trace context (HTTP
	// headers only; the JSON-RPC body is relayed unchanged, so no
	// params._meta trace context is added).
	client = telemetry.Client(client)
	requestedTool := ""
	oauthState := &delegatedOAuthState{}
	opts := toolexec.Options{HTTPClient: client, TokenSource: toolexec.TokenSourceFunc(func(ctx context.Context) (string, error) {
		token, err := h.Runtime.ToolToken(outboundTokenContextWithTenant(ctx, r, tenant), tenant, config.IdentityRef, config.Endpoint)
		_ = oauthState.record(err) // finish answers with it
		return token, err
	}), Unauthorized: func(ctx context.Context, _ toolexec.Credential) {
		h.Runtime.EvictDelegatedOAuthToken(outboundTokenContextWithTenant(ctx, r, tenant), tenant, config.IdentityRef)
	}, Context: func(req *http.Request) (contracts.RequestContext, error) { return h.trusted(req, id) }, Authorize: func(ctx context.Context, _ contracts.RequestContext, _ toolexec.Connection, request toolexec.Request) error {
		requestedTool = request.Name
		return h.authorizeCurrent(ctx, r, "mcp:tools:"+request.Name)
	}, Now: h.clock, AllowHTTPForTests: h.Development}
	opts.BeforeDispatch = func(ctx context.Context) error {
		if err := h.executionAdmission(r.WithContext(ctx), tenant); err != nil {
			return err
		}
		if codeMode {
			if err := h.recheckCodeTool(ctx, tenant, call, record, requestedTool); err != nil {
				return err
			}
		}
		// tools/list uses its own authorizer to require at least one visible
		// tool. It still needs the host lifecycle/current-authority fence above,
		// but has no requested tool name and must not invent a blank-name grant.
		if requestedTool == "" {
			return nil
		}
		if err := h.authorizeCurrent(ctx, r, "mcp:tools:"+requestedTool); err != nil {
			var failure *execution.StatusError
			if errors.As(err, &failure) {
				return err
			}
			return &execution.StatusError{Status: 403, Code: "TOOL_SCOPE_REVOKED", Message: "current tool grant required"}
		}
		return nil
	}
	if config.CredentialMode == toolexec.DelegatedOAuth {
		key, err := h.toolSessionKey(r.Context(), tenant, record, connection)
		if err != nil {
			Error(w, r, 401, "TOOL_IDENTITY_REQUIRED", "verified tool owner required")
			return
		}
		opts.TokenSource = toolexec.TokenSourceFunc(func(ctx context.Context) (string, error) {
			return h.ToolSessions.AccessToken(ctx, key, configuration.OAuthGrantID)
		})
		currentGrant := opts.BeforeDispatch
		opts.BeforeDispatch = func(ctx context.Context) error {
			if err := currentGrant(ctx); err != nil {
				return err
			}
			if err := h.ToolSessions.CheckGrant(ctx, key, configuration.OAuthGrantID); err != nil {
				return &execution.StatusError{Status: 409, Code: "TOOL_AUTHORIZATION_CHANGED", Message: "tool authorization grant changed"}
			}
			return nil
		}
	}
	if err = h.governToolExecution(r, tenant, record, connection, &opts); err != nil {
		Error(w, r, 503, "TOOL_CONFIGURATION_UNAVAILABLE", "tool execution prerequisites are unavailable")
		return
	}
	if connection.SchemaPin != nil {
		opts.SchemaPin = connection.SchemaPin.Clone()
		opts.OnSchemaDrift = func(ctx context.Context, _ toolexec.Connection, drifts []toolexec.SchemaDrift) {
			sink := h.alertSink()
			for _, d := range drifts {
				emitToolSchemaDriftAlert(sink, tenant, id, d.ToolName, d.Kind)
			}
		}
	}
	if h.MCPSessions != nil {
		opts.Sessions = h.MCPSessions
		opts.Now = h.now
		if call := accessPointCallFrom(r.Context()); call != nil && call.ID != "" {
			apID := call.ID
			opts.AccessPointID = func(*http.Request) string { return apID }
		}
	}
	if h.Quota != nil {
		opts.Prepare = h.ToolExecutionPreparer(r, record, connection)
	}
	// One retry after a transport failure for tools/list and for calls of
	// tools annotated readOnlyHint=true (observed through this gateway);
	// never for other calls, an HTTP status or a JSON-RPC error.
	opts.Retry = &toolexec.TransportRetry{Attempts: 2, Backoff: 100 * time.Millisecond, Call: func(ctx context.Context, request toolexec.Request) bool {
		readOnly, known := h.readOnlyHint(ctx, tenant, record, request.Name)
		return known && readOnly
	}}
	if mcpTaskDispatchFrom(r.Context()) != nil {
		// A task accounts for one send per admission, even after a lost reply.
		opts.Retry = nil
	}
	// Discovery is internal to one authorization. Keep its list authorizer
	// separate so it cannot relabel this call in the usage ledger.
	discovery := opts
	usage.instrumentTool(&opts)
	// outcome is what the tool server did. Nothing was sent until it is reported.
	outcome := execution.Result{NotSent: true}
	observeResult := opts.ObserveResult
	opts.ObserveResult = func(ctx context.Context, result execution.Result) {
		outcome = result
		if failure := (*execution.UpstreamError)(nil); errors.As(result.Err, &failure) {
			noteUpstreamFailure(r, h.Runtime, usage, upstreamTarget{
				tenant: tenant, plane: usageledger.PlaneMCP, resourceID: id,
				limitName: "max_duration_seconds", limit: config.EffectiveMaxDuration(toolexec.DefaultMaxDuration),
			}, transportFailure(operation, usage, failure))
		}
		if observeResult != nil {
			observeResult(ctx, result)
		}
	}
	h.installToolRules(r, tenant, record, connection, &opts, usage)
	h.installToolHooks(r, tenant, id, &opts, usage)
	if origAuthorize := opts.Authorize; origAuthorize != nil {
		opts.Authorize = func(ctx context.Context, trusted contracts.RequestContext, conn toolexec.Connection, req toolexec.Request) error {
			err := origAuthorize(ctx, trusted, conn, req)
			if needsToolDiscovery(conn, err) && h.renewToolHint(ctx, trusted, record, conn, configuration.OAuthGrantID, req.Name, discovery) {
				// Recheck caller scope, persisted readOnlyHint and all policies
				// with fresh annotations. No tool invocation has been made.
				err = origAuthorize(ctx, trusted, conn, req)
			}
			if err != nil {
				var d *toolexec.Denial
				if errors.As(err, &d) && d.Reason == "access_policy_denied" {
					reason := "access_policy_denied"
					if d.Rule != "" {
						reason = "rule:" + d.Rule
					}
					emitPolicyDenialAlert(h.alertSink(), tenant, accesspolicy.PlaneTool, id, reason)
				}
			}
			return err
		}
	}
	answer := &delegatedOAuthResponseWriter{ResponseWriter: w, state: oauthState}
	defer answer.finish(r, usage)
	w = answer
	if !isNonCallPrimitive {
		if operation == toolexec.MethodToolsCall {
			h.installSampling(r, connection, &opts)
		}
		gateway, err := toolexec.NewGateway(config, opts)
		if err != nil {
			Error(w, r, 503, "TOOL_EXECUTION_UNAVAILABLE", "managed tool execution is unavailable")
			return
		}
		gateway.ServeHTTP(w, r)
		return
	}

	usage.set(func(rec *usageledger.Record) {
		rec.Provider = "mcp"
		rec.Operation = primReq.Method
		if primReq.Name != "" {
			rec.ToolName = primReq.Name
		}
	})
	var authorizedContext contracts.RequestContext
	var primLease execution.Lease
	var prepOnce sync.Once
	var prepErr error
	opts.AuthorizePrimitive = func(ctx context.Context, trusted contracts.RequestContext, conn toolexec.Connection, req toolexec.PrimitiveRequest) error {
		if err := h.authorizeMCPPrimitiveScope(ctx, r, connection, req); err != nil {
			return err
		}
		if err := h.evaluateMCPPrimitiveAccessPolicy(ctx, r, tenant, connection, req, usage); err != nil {
			return err
		}
		authorizedContext = trusted
		return nil
	}
	origBefore := opts.BeforeDispatch
	opts.BeforeDispatch = func(ctx context.Context) error {
		if origBefore != nil {
			if err := origBefore(ctx); err != nil {
				return err
			}
		}
		if opts.Prepare != nil {
			prepOnce.Do(func() {
				var lease execution.Lease
				lease, prepErr = opts.Prepare(ctx, toolexec.Invocation{
					Context:    authorizedContext,
					Connection: config,
					Request: toolexec.Request{
						ID:   primReq.ID,
						Name: primReq.Method,
						Body: rawBody,
					},
					Headers: r.Header.Clone(),
				})
				if prepErr != nil {
					return
				}
				primLease = lease
				prepErr = primLease.BeforeDispatch(ctx)
			})
			if prepErr != nil {
				return prepErr
			}
		}
		return nil
	}
	gateway, err := toolexec.NewGateway(config, opts)
	if err != nil {
		Error(w, r, 503, "TOOL_EXECUTION_UNAVAILABLE", "managed tool execution is unavailable")
		return
	}
	started := time.Now()
	cw := &primitiveCaptureWriter{ResponseWriter: w}
	gateway.ServePrimitiveHTTP(cw, r)
	status := cw.status // 0 if the caller has gone and got no answer
	delivered := outcome.Terminal && status >= 200 && status < 300
	durationMS := max(int64(0), time.Since(started).Milliseconds())
	counters := map[string]int64{
		"requests":                               1,
		toolexec.CounterToolResponseBytes:        cw.bytes,
		toolexec.CounterToolDurationMilliseconds: durationMS,
	}
	if primLease != nil {
		if delivered {
			obsErr := primLease.Observe(r.Context(), execution.Observation{Source: "upstream", Counters: counters, Cumulative: true, Terminal: true})
			if obsErr == nil {
				_ = finishLease(r.Context(), primLease, execution.Result{StatusCode: status, ResponseComplete: true, Terminal: true})
			} else {
				_ = finishLease(r.Context(), primLease, execution.Result{StatusCode: status, Err: obsErr})
			}
		} else {
			cause := outcome.Err
			if cause == nil {
				cause = fmt.Errorf("primitive refused with status %d", status)
			}
			// AIPlex's own status is no evidence about the upstream. A complete answer of
			// the tool server says that the call is over, but not what it consumed.
			if outcome.ResponseComplete {
				cause = fmt.Errorf("%w: %w", execution.ErrEndedByUpstream, cause)
			}
			_ = finishLease(r.Context(), primLease, execution.Result{StatusCode: outcome.StatusCode, NotSent: outcome.NotSent, Err: cause})
		}
	} else if delivered {
		usage.observe(counters, true, "", true, "")
	}
}

func isGovernedNonCallPrimitive(method string) bool {
	switch method {
	case toolexec.MethodResourcesList,
		toolexec.MethodResourcesRead,
		toolexec.MethodResourcesTemplatesList,
		toolexec.MethodPromptsList,
		toolexec.MethodPromptsGet:
		return true
	}
	return false
}

func (h *ConnectedHandler) authorizeMCPPrimitiveScope(ctx context.Context, r *http.Request, connection ToolConnection, req toolexec.PrimitiveRequest) error {
	scopes, err := h.currentScopes(ctx, r)
	if err != nil {
		var failure *execution.StatusError
		if errors.As(err, &failure) {
			return err
		}
		return &toolexec.Denial{Code: toolexec.RPCForbidden, Reason: "scope", Message: "current tool grant required"}
	}
	var directScopes []string
	switch req.Method {
	case toolexec.MethodResourcesList, toolexec.MethodResourcesTemplatesList:
		directScopes = []string{"mcp:tools:*", "mcp:resources:*", "mcp:resources:list", "mcp:resources:read"}
	case toolexec.MethodResourcesRead:
		directScopes = []string{"mcp:tools:*", "mcp:resources:*", "mcp:resources:read"}
	case toolexec.MethodPromptsList:
		directScopes = []string{"mcp:tools:*", "mcp:prompts:*", "mcp:prompts:list", "mcp:prompts:get"}
	case toolexec.MethodPromptsGet:
		directScopes = []string{"mcp:tools:*", "mcp:prompts:*", "mcp:prompts:get"}
	}
	for _, s := range directScopes {
		if scopeAllowed(scopes, s) {
			return nil
		}
	}
	if connection.Execution != nil {
		for _, name := range connection.Execution.AllowedTools {
			if connection.Tools != nil && !connection.Tools.Permits(name) {
				continue
			}
			if scopeAllowed(scopes, "mcp:tools:"+name) {
				return nil
			}
		}
	}
	return &toolexec.Denial{Code: toolexec.RPCForbidden, Reason: "scope", Message: "caller lacks grant for MCP primitive " + req.Method}
}

func primitiveAccessPolicyArgs(req toolexec.PrimitiveRequest) json.RawMessage {
	payload := map[string]any{"method": req.Method}
	if req.URI != "" {
		payload["uri"] = req.URI
	}
	if req.Name != "" {
		payload["name"] = req.Name
	}
	if req.Cursor != "" {
		payload["cursor"] = req.Cursor
	}
	if len(req.Arguments) > 0 {
		payload["arguments"] = req.Arguments
	}
	raw, _ := json.Marshal(payload)
	return raw
}

func (h *ConnectedHandler) evaluateMCPPrimitiveAccessPolicy(ctx context.Context, r *http.Request, tenant string, connection ToolConnection, req toolexec.PrimitiveRequest, usage *usageCapture) error {
	_, _, apID, rulesErr := h.rulesFor(r, connection)
	policies, apPolErr := h.compiledAccessPolicies(ctx, tenant)
	if rulesErr != nil {
		usage.policyDecision(toolpolicy.ClassError, "")
		telemetry.Metrics().RecordToolPolicy(ctx, "error")
		return &toolexec.Denial{Code: toolexec.RPCForbidden, Reason: toolpolicy.ClassError, Message: "tool policy could not be evaluated; the call was refused"}
	}
	if apPolErr != nil {
		usage.accessPolicyDecision("", "", "access_policy_unavailable")
		telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneTool, accesspolicy.ModeEnforce, "error")
		return &toolexec.Denial{Code: toolexec.RPCForbidden, Reason: "access_policy_unavailable", Message: "access policy could not be evaluated; the call was refused"}
	}
	if len(policies) == 0 {
		return nil
	}
	dec := accesspolicy.EvaluateCompiledStack(ctx, policies, accesspolicy.EvalInput{
		Plane:       accesspolicy.PlaneTool,
		Now:         time.Now().UTC(),
		Caller:      h.accessPolicyCaller(r),
		AccessPoint: accesspolicy.AccessPoint{ID: apID, Labels: accessPointLabels(r)},
		Request: accesspolicy.RequestFacts{
			TenantID: tenant,
			Method:   r.Method,
			Path:     r.URL.Path,
			TraceID:  GetRequestID(ctx),
		},
		Tool: accesspolicy.ToolFacts{
			ConnectionID: connection.ID,
			Name:         req.Method,
		},
		Args: primitiveAccessPolicyArgs(req),
	})
	if len(dec.AuditHits) > 0 {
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
			telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneTool, accesspolicy.ModeEnforce, "require_approval")
			canonURI := capability.ForTool(tenant, connection.ID).WithSubresource(req.Method).String()
			if canonURI == "" {
				canonURI = capability.ForTool(tenant, connection.ID).String()
			}
			_, ch, stepErr := h.resolveStepUpApproval(ctx, r, tenant, accesspolicy.PlaneTool, connection.ID, req.Method, canonURI, primitiveAccessPolicyArgs(req), dec, usage)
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
		if class == "access_policy_denied" {
			reason := "access_policy_denied"
			if dec.RuleID != "" {
				reason = "rule:" + dec.RuleID
			}
			emitPolicyDenialAlert(h.alertSink(), tenant, accesspolicy.PlaneTool, connection.ID, reason)
		}
		msg := dec.Message
		if dec.Class == accesspolicy.ClassEvalError {
			if dec.Reason == accesspolicy.ReasonGroupsUnknown {
				msg = "verified group membership is required to evaluate access policy"
			} else {
				msg = "access policy could not be evaluated; the call was refused"
			}
		} else if msg == "" {
			msg = "tool primitive denied by access policy"
		}
		return &toolexec.Denial{Code: toolexec.RPCForbidden, Reason: class, Message: msg, Rule: dec.RuleID}
	}
	if enforceEvaluated > 0 {
		telemetry.Metrics().RecordAccessPolicy(ctx, accesspolicy.PlaneTool, accesspolicy.ModeEnforce, "allow")
	}
	return nil
}

type primitiveCaptureWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *primitiveCaptureWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *primitiveCaptureWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *primitiveCaptureWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (h *ConnectedHandler) toolSessionKey(ctx context.Context, tenant string, record resources.Record, connection ToolConnection) (toolauth.SessionKey, error) {
	identity := GetWIFIdentity(ctx)
	if identity == nil || identity.PrincipalID == "" || connection.Issuer == "" || record.TenantID != tenant || record.ID != connection.ID || record.Revision == 0 {
		return toolauth.SessionKey{}, fmt.Errorf("verified delegated owner and exact tool issuer required")
	}
	return toolauth.SessionKey{Owner: toolauth.Owner{TenantID: tenant, PrincipalID: identity.PrincipalID, ActorID: identity.ActorID}, ConnectionID: connection.ID, ConnectionRevision: record.Revision, Resource: connection.ResourceURL, Issuer: connection.Issuer, ProfileID: connection.Client.ID}, nil
}

func (h *ConnectedHandler) ToolExecutionPreparer(r *http.Request, record resources.Record, connection ToolConnection) func(context.Context, toolexec.Invocation) (execution.Lease, error) {
	return func(ctx context.Context, in toolexec.Invocation) (execution.Lease, error) {
		if h.Quota == nil {
			return nil, &execution.StatusError{Status: 503, Code: "QUOTA_UNAVAILABLE", Message: "quota service unavailable"}
		}
		configuration, err := h.toolConfiguration(ctx, in.Context.TenantID, record, connection)
		if err != nil {
			return nil, &execution.StatusError{Status: 503, Code: "TOOL_CONFIGURATION_UNAVAILABLE", Message: "tool execution prerequisites are unavailable"}
		}
		original, err := json.Marshal(configuration)
		if err != nil {
			return nil, err
		}
		operationID := "tools/call:" + in.Request.Name
		isPrimitive := isGovernedNonCallPrimitive(in.Request.Name)
		if isPrimitive {
			operationID = in.Request.Name
		}
		endpoint, _ := url.Parse(connection.Execution.Endpoint)
		return h.Quota.Prepare(ctx, r, QuotaInvocation{Context: in.Context, Plane: "mcplex", ResourceID: connection.ID, OperationID: operationID, Target: quotaplex.Target{Provider: "mcp"}, Method: http.MethodPost, Path: endpoint.EscapedPath(), RawQuery: endpoint.RawQuery, Body: in.Request.Body, Headers: in.Headers, Configuration: configuration, ToolMaxResponseBytes: connection.Execution.MaxResponseBytes, ToolMaxDurationMilliseconds: connection.Execution.MaxDurationSeconds * 1000, Reauthorize: func(recheck context.Context) error {
			current, err := h.Store.Get(recheck, in.Context.TenantID, "tool-connection", connection.ID)
			if err != nil {
				return &execution.StatusError{Status: 409, Code: "TOOL_CONFIGURATION_CHANGED", Message: "tool configuration changed"}
			}
			var currentConnection ToolConnection
			if json.Unmarshal(current.Spec, &currentConnection) != nil {
				return &execution.StatusError{Status: 409, Code: "TOOL_CONFIGURATION_CHANGED", Message: "tool configuration changed"}
			}
			currentConfiguration, err := h.toolConfiguration(recheck, in.Context.TenantID, current, currentConnection)
			if err != nil {
				return &execution.StatusError{Status: 409, Code: "TOOL_CONFIGURATION_CHANGED", Message: "tool execution prerequisites changed"}
			}
			now, err := json.Marshal(currentConfiguration)
			if err != nil || !bytes.Equal(original, now) {
				return &execution.StatusError{Status: 409, Code: "TOOL_CONFIGURATION_CHANGED", Message: "tool configuration changed"}
			}
			if isPrimitive {
				return h.authorizeMCPPrimitiveScope(recheck, r, currentConnection, toolexec.PrimitiveRequest{Method: in.Request.Name})
			}
			return h.authorizeCurrent(recheck, r, "mcp:tools:"+in.Request.Name)
		}})
	}
}

// Tool usage metering (profile tool-usage). A tool binding may map, besides
// requests and tool_calls, the response size (tool_response_bytes, a meter of
// unit "bytes") and the duration (tool_duration_milliseconds, unit
// "milliseconds") of a managed tool call. Admission reserves the connection's
// own bounds (execution.max_response_bytes, execution.max_duration_seconds);
// a mapped meter without its bound is refused before the tool server is
// contacted. Settlement uses the gateway's observation of a complete response
// (pkg/toolexec usage.go); every other ending keeps the whole hold unknown,
// except a call provably not sent (zero) or refused before processing (one
// request, nothing else). A binding with profile request-count is unchanged.
const quotaProfileToolUsage = toolexec.MeteringProfileToolUsage

var quotaToolUsageMeterUnits = map[string]string{
	"requests":                               "requests",
	"tool_calls":                             "calls",
	toolexec.CounterToolResponseBytes:        "bytes",
	toolexec.CounterToolDurationMilliseconds: "milliseconds",
}

// validateToolUsageBinding checks a tool-usage binding at host start: a
// managed tools/call operation (never a deployment action) that maps a request
// meter and at least one of the response-size and duration meters, each to a
// meter of its unit.
func validateToolUsageBinding(binding QuotaBinding, policy quotaplex.Policy) error {
	if binding.Plane != "mcplex" || binding.Provider != "mcp" || !strings.HasPrefix(binding.OperationID, "tools/call:") || binding.Model != "" {
		return fmt.Errorf("tool-usage quota profile applies only to managed MCP tools/call operations")
	}
	if binding.Meters["requests"] == "" || (binding.Meters[toolexec.CounterToolResponseBytes] == "" && binding.Meters[toolexec.CounterToolDurationMilliseconds] == "") {
		return fmt.Errorf("tool-usage quota binding requires a request meter and a response-size or duration meter")
	}
	seen := map[string]bool{}
	for native, meterID := range binding.Meters {
		unit := quotaToolUsageMeterUnits[native]
		meter, known := policy.Meters[meterID]
		if unit == "" || !known || meter.Unit != unit || seen[meterID] {
			return fmt.Errorf("tool-usage quota binding maps %s to an incompatible or overlapping meter (it needs a meter of unit %q)", native, unit)
		}
		seen[meterID] = true
	}
	return nil
}

// toolUsageBounds is the exposure of one tool-usage call: one request, one
// call, and the connection's configured bounds for the mapped meters.
func toolUsageBounds(binding QuotaBinding, in QuotaInvocation) (map[string]int64, error) {
	if in.DeploymentAction || in.Plane != "mcplex" {
		return nil, quotaStatus(503, "QUOTA_PROFILE_UNSUPPORTED", "tool-usage metering applies only to managed tool calls")
	}
	counts := map[string]int64{"requests": 1, "tool_calls": 1}
	if _, mapped := binding.Meters[toolexec.CounterToolResponseBytes]; mapped {
		if in.ToolMaxResponseBytes <= 0 {
			return nil, quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "the tool connection does not configure execution.max_response_bytes, which a response-size meter reserves")
		}
		counts[toolexec.CounterToolResponseBytes] = in.ToolMaxResponseBytes
	}
	if _, mapped := binding.Meters[toolexec.CounterToolDurationMilliseconds]; mapped {
		if in.ToolMaxDurationMilliseconds <= 0 {
			return nil, quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "the tool connection does not configure execution.max_duration_seconds, which a duration meter reserves")
		}
		counts[toolexec.CounterToolDurationMilliseconds] = in.ToolMaxDurationMilliseconds
	}
	return counts, nil
}

// checkToolUsageConnection refuses saving a tool connection that a loaded
// tool-usage binding meters by size or duration without the bound it
// reserves. Bindings come from the operator's quota file, loaded at API
// start; a later file change is caught at admission instead.
func (h *QuotaHost) checkToolUsageConnection(tenant string, connection ToolConnection) error {
	if h == nil {
		return nil
	}
	for _, binding := range h.bindings {
		if binding.TenantID != tenant || binding.Profile != quotaProfileToolUsage || binding.ResourceID != connection.ID {
			continue
		}
		if connection.Execution == nil {
			return fmt.Errorf("tool-usage quota binding %q meters this connection, which needs a managed execution block", binding.ID)
		}
		if binding.Meters[toolexec.CounterToolResponseBytes] != "" && connection.Execution.MaxResponseBytes <= 0 {
			return fmt.Errorf("tool-usage quota binding %q meters response bytes: set execution.max_response_bytes", binding.ID)
		}
		if binding.Meters[toolexec.CounterToolDurationMilliseconds] != "" && connection.Execution.MaxDurationSeconds <= 0 {
			return fmt.Errorf("tool-usage quota binding %q meters duration: set execution.max_duration_seconds", binding.ID)
		}
	}
	return nil
}
