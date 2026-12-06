package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
)

// AccessPointAgent exposes one saved native cloud agent connection under a
// client-facing name on /ap/{id}/agents/{agent}/invoke.
type AccessPointAgent struct {
	Name          string `json:"name"`
	ConnectionRef string `json:"connection_ref"`
}

func agentConnectionOperations(c cloudagents.Connection) []string {
	switch c.Provider {
	case cloudagents.GoogleRuntime:
		return []string{"query", "stream-query"}
	case cloudagents.GeminiEnterprise:
		return []string{"assist", "stream-assist", "search", "answer", "converse"}
	case cloudagents.BedrockAgent, cloudagents.AgentCoreRuntime:
		return []string{"invoke"}
	case cloudagents.FoundryAgent:
		if c.AgentID != "" {
			return []string{"agent-responses"}
		}
		return []string{"responses"}
	case cloudagents.CopilotStudio:
		return []string{"start-conversation", "send-activity", "get-activities"}
	}
	return nil
}

func (h *ConnectedHandler) accessPointAgentConnection(ctx context.Context, tenant, ref string) (cloudagents.Connection, error) {
	var connection cloudagents.Connection
	record, err := h.Store.Get(ctx, tenant, "agent-connection", ref)
	if err != nil && !errors.Is(err, resources.ErrNotFound) {
		return connection, referenceUnavailable(err)
	}
	if err != nil {
		return connection, fmt.Errorf("agent connection %q does not resolve in this tenant", ref)
	}
	if json.Unmarshal(record.Spec, &connection) != nil || connection.ID != ref || connection.ValidateWith(h.allowLoopback()) != nil {
		return connection, fmt.Errorf("agent connection %q is invalid", ref)
	}
	return connection, nil
}

func (h *ConnectedHandler) validateAccessPointAgents(ctx context.Context, tenant string, entries []AccessPointAgent) error {
	if len(entries) > 64 {
		return withField("agents", fmt.Errorf("agents is bounded to 64 connections"))
	}
	seenNames := map[string]bool{}
	seenRefs := map[string]bool{}
	for i, a := range entries {
		at := func(field string) string { return fmt.Sprintf("agents/%d/%s", i, field) }
		if !accessPointIDPattern.MatchString(a.Name) {
			return withField(at("name"), fmt.Errorf("agents entries need a unique name matching [A-Za-z0-9._-]{1,128}"))
		}
		if seenNames[a.Name] {
			return withField(at("name"), fmt.Errorf("agent name %q is listed twice", a.Name))
		}
		seenNames[a.Name] = true
		if !accessPointIDPattern.MatchString(a.ConnectionRef) {
			return withField(at("connection_ref"), fmt.Errorf("agents entries need a connection_ref matching [A-Za-z0-9._-]{1,128}"))
		}
		if seenRefs[a.ConnectionRef] {
			return withField(at("connection_ref"), fmt.Errorf("agent connection %q is listed twice", a.ConnectionRef))
		}
		seenRefs[a.ConnectionRef] = true
		if _, err := h.accessPointAgentConnection(ctx, tenant, a.ConnectionRef); err != nil {
			return withField(at("connection_ref"), err)
		}
	}
	return nil
}

// AccessPointGenAITelemetry handles POST /ap/{id}/{version}:* from Google
// GenAI and Antigravity clients pointed at an access point. When
// {version}:sendTelemetry (except v1main) matches a Business AI Code surface
// installing businessaicode.sendGlobalTelemetry, it forwards to that surface;
// management/control and generation verbs are refused with 404; background
// telemetry/metric calls validate bounded JSON and answer 200 {}.
func (h *ConnectedHandler) AccessPointGenAITelemetry(w http.ResponseWriter, r *http.Request) {
	fail := modelErrorWriter(WireGenAI)
	tenant, ap, call, ok := h.accessPointGate(w, r, fail)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	if !h.moduleEnabled("llmplex") {
		fail(w, r, http.StatusNotFound, "MODULE_DISABLED", "model endpoints are disabled")
		return
	}
	if r.URL.RawPath != "" && r.URL.RawPath != r.URL.Path {
		fail(w, r, http.StatusBadRequest, "INVALID_PATH", "invalid request path")
		return
	}
	method := chi.URLParam(r, "v1betaMethod")
	ver, verb, hasColon := strings.Cut(method, ":")
	if !hasColon || verb == "" || !validBAICVersion(ver) {
		fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "unsupported GenAI operation")
		return
	}
	if verb == "sendTelemetry" {
		if ver == "v1main" {
			fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "unsupported GenAI operation")
			return
		}
		candidates := h.findBusinessAICodeOperationSurfaces(r.Context(), tenant, ap, http.MethodPost, "global", true, "sendTelemetry")
		if len(candidates) == 0 {
			fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "unsupported GenAI operation")
			return
		}
		maxBody := h.maxControlBodyBytes()
		data, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || int64(len(data)) > maxBody {
			fail(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "request body exceeds 1 MiB")
			return
		}
		var forwardBody []byte
		if len(data) > 0 {
			forwardBody = data
		}
		h.serveBusinessAICodeControlCandidates(w, r, ap, call, candidates, forwardBody, fail)
		return
	}
	if !h.isTelemetryAckVerb(ap, verb) {
		fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "unsupported GenAI operation")
		return
	}
	maxTelemetry := h.maxTelemetryBodyBytes(ap)
	data, err := io.ReadAll(io.LimitReader(r.Body, maxTelemetry+1))
	if err != nil || int64(len(data)) > maxTelemetry {
		fail(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "telemetry body exceeds configured limit")
		return
	}
	if len(data) > 0 {
		if err := modelapi.ValidateJSON(data); err != nil {
			fail(w, r, http.StatusBadRequest, "INVALID_REQUEST", "telemetry body must be valid JSON")
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, map[string]any{})
}

func (h *ConnectedHandler) isTelemetryAckVerb(ap AccessPoint, verb string) bool {
	if !telemetryVerbPattern.MatchString(verb) || isReservedNonAckVerb(verb) {
		return false
	}
	verbs := ap.TelemetryAckVerbs
	if len(verbs) == 0 && h != nil {
		verbs = h.AccessPoint.TelemetryAckVerbs
	}
	if len(verbs) == 0 {
		verbs = DefaultTelemetryAckVerbs
	}
	for _, allowed := range verbs {
		if !telemetryVerbPattern.MatchString(allowed) || isReservedNonAckVerb(allowed) {
			continue
		}
		if allowed == verb {
			return true
		}
	}
	return false
}

func (h *ConnectedHandler) maxTelemetryBodyBytes(ap AccessPoint) int64 {
	var limit int64
	switch {
	case ap.MaxTelemetryBodyBytes > 0:
		limit = ap.MaxTelemetryBodyBytes
	case h != nil && h.AccessPoint.MaxTelemetryBodyBytes > 0:
		limit = h.AccessPoint.MaxTelemetryBodyBytes
	default:
		limit = DefaultMaxTelemetryBodyBytes
	}
	if limit > MaxAllowedTelemetryBodyBytes {
		return MaxAllowedTelemetryBodyBytes
	}
	return limit
}

// AccessPointResponsesWebSocket serves GET /ap/{id}/v1/responses for OpenAI
// Responses WebSocket mode (used by Codex and OpenAI agent loops). When no
// ?model= query parameter is supplied, the unique Responses WebSocket surface
// on the access point is chosen via AccessPointResource; when ?model=<name> is
// supplied to disambiguate surfaces, the model selects the surface and the
// query parameter is stripped before delegating because OpenAI Responses
// WebSocket selects the model inside each response.create event.
func (h *ConnectedHandler) AccessPointResponsesWebSocket(w http.ResponseWriter, r *http.Request) {
	if !r.URL.Query().Has("model") {
		h.AccessPointResource(WireOpenAIResponses)(w, r)
		return
	}
	fail := modelErrorWriter(WireOpenAIResponses)
	tenant, ap, call, ok := h.accessPointGate(w, r, fail)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	if !h.moduleEnabled("llmplex") {
		fail(w, r, http.StatusNotFound, "MODULE_DISABLED", "model endpoints are disabled")
		return
	}
	ctx, release, ok := h.Drain.Acquire(r.Context())
	if !ok {
		w.Header().Set("Retry-After", drainRetryAfterHeader)
		fail(w, r, http.StatusServiceUnavailable, CodeServerDraining, drainRefusalMessage)
		return
	}
	defer release()
	r = r.WithContext(ctx)
	query := r.URL.Query()
	if len(query) != 1 || len(query["model"]) != 1 || query.Get("model") == "" {
		fail(w, r, http.StatusBadRequest, "INVALID_REQUEST", "Responses WebSocket surface selection accepts at most one ?model= query parameter")
		return
	}
	name := query.Get("model")
	var entry *AccessPointModel
	for i := range ap.Models {
		if ap.Models[i].Name == name {
			entry = &ap.Models[i]
		}
	}
	if entry == nil {
		unknownModel(h, w, r, tenant, call, name, fail)
		return
	}
	if ap.QoS != nil && h.Quota == nil {
		fail(w, r, http.StatusServiceUnavailable, "QUOTA_UNAVAILABLE", "access point QoS requires quota enforcement, which is not configured")
		return
	}
	backend := entry.primary()
	if entry.Name != backend.NativeModel {
		fail(w, r, http.StatusServiceUnavailable, "MODEL_ALIAS_UNSUPPORTED", "Responses WebSocket frames carry the model verbatim; expose the native model name on this access point")
		return
	}
	connection, err := h.accessPointSurface(r.Context(), tenant, backend.SurfaceRef)
	if err != nil {
		fail(w, r, http.StatusServiceUnavailable, "SURFACE_UNAVAILABLE", "model surface is unavailable")
		return
	}
	if _, _, ok := connection.Surface.OperationFor(http.MethodGet, "/v1/responses"); !ok {
		fail(w, r, http.StatusNotFound, "UNSUPPORTED_OPERATION", "model surface does not install GET /v1/responses WebSocket mode")
		return
	}
	inner := delegateRequest(r, call, "/api/v1/llm/gateway/"+backend.SurfaceRef+"/v1/responses", backend.SurfaceRef, nil)
	inner.URL.RawQuery = ""
	writer := &nativeErrorWriter{ResponseWriter: w, protocol: WireOpenAIResponses, call: call}
	defer writer.finish()
	h.ClientGateway(writer, inner)
}

// AccessPointListAgents lists the native cloud agents and shared agents
// exposed by an access point that pass caller authorization and trust policy.
func (h *ConnectedHandler) AccessPointListAgents(w http.ResponseWriter, r *http.Request) {
	tenant, ap, call, ok := h.accessPointGate(w, r, func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		Error(w, r, status, code, message)
	})
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	if !h.moduleEnabled("a2aplex") {
		Error(w, r, http.StatusNotFound, "MODULE_DISABLED", "agent endpoints are disabled")
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	agentRules, err := toolpolicy.CompileCached(ap.AgentRules)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "ACCESS_POINT_UNAVAILABLE", "access point agent policy rules are invalid")
		return
	}
	filter, createdByKind, minTrustTier, err := parseAgentListFilter(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_FILTER", err.Error())
		return
	}

	pCaller := policyCallerFromSharing(caller)
	now := h.now()
	agents := []map[string]any{}
	for _, entry := range ap.Agents {
		connRec, gErr := h.Store.Get(r.Context(), tenant, "agent-connection", entry.ConnectionRef)
		if gErr != nil {
			continue
		}
		conn, cErr := h.accessPointAgentConnection(r.Context(), tenant, entry.ConnectionRef)
		if cErr != nil {
			continue
		}
		connDigest := agentConnectionDigest(connRec.Spec)
		allowedOps := []string{}
		if h.authorize(r, "a2a:agent:"+entry.ConnectionRef+":invoke") == nil {
			allowedOps = agentConnectionOperations(conn)
		} else {
			for _, op := range agentConnectionOperations(conn) {
				if h.authorize(r, "a2a:agent:"+entry.ConnectionRef+":"+op) == nil {
					allowedOps = append(allowedOps, op)
				}
			}
		}
		if len(allowedOps) == 0 {
			if sharedOK, sErr := h.authorizeAgentConnectionShareCaller(r.Context(), caller, tenant, entry.ConnectionRef, connDigest, sharing.VerbInvoke); sErr == nil && sharedOK {
				allowedOps = agentConnectionOperations(conn)
			}
		}
		if len(allowedOps) == 0 {
			continue
		}
		sum, tErr := h.evaluateConnectionTrust(r.Context(), tenant, entry.ConnectionRef, connDigest)
		if tErr != nil || sum.Quarantined || sum.Tier == trust.TierQuarantined {
			continue
		}
		if minTrustTier != "" && !trust.MeetTier(sum.Tier, minTrustTier) {
			continue
		}
		if ap.MinAgentTrustTier != "" && !trust.MeetTier(sum.Tier, ap.MinAgentTrustTier) {
			continue
		}
		if agentRules.Len() > 0 {
			tf := sum.ToolPolicyFacts()
			facts := toolpolicy.Facts{
				ToolName:        entry.Name,
				ToolConnection:  entry.ConnectionRef,
				Caller:          pCaller,
				AccessPointID:   ap.ID,
				AccessPointTags: ap.Labels,
				Time:            now,
				Trust:           &tf,
			}
			if agentRules.Hidden(r.Context(), facts) {
				continue
			}
		}
		agents = append(agents, map[string]any{
			"id":         entry.Name,
			"name":       entry.Name,
			"provider":   conn.Provider,
			"operations": allowedOps,
			"trust":      sum,
		})
	}

	sharedAgents, err := h.listVisibleAgentViews(r.Context(), tenant, caller, filter, createdByKind, minTrustTier, &ap, agentRules)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, map[string]any{
		"access_point_id": ap.ID,
		"agents":          agents,
		"shared_agents":   sharedAgents,
	})
}

// AccessPointInvokeAgent invokes a native cloud agent exposed by an access
// point or a visible SharedAgent in AgentPlex, enforcing sharing, trust tiers,
// CEL agent_rules, QoS and QuotaPlex budget admission.
func (h *ConnectedHandler) AccessPointInvokeAgent(w http.ResponseWriter, r *http.Request) {
	fail := func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		Error(w, r, status, code, message)
	}
	tenant, ap, call, ok := h.accessPointGate(w, r, fail)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	if !h.moduleEnabled("a2aplex") {
		Error(w, r, http.StatusNotFound, "MODULE_DISABLED", "agent endpoints are disabled")
		return
	}
	ctx, release, ok := h.Drain.Acquire(r.Context())
	if !ok {
		writeDrainError(w, r)
		return
	}
	defer release()
	r = r.WithContext(ctx)
	if ap.QoS != nil && h.Quota == nil {
		Error(w, r, http.StatusServiceUnavailable, "QUOTA_UNAVAILABLE", "access point QoS requires quota enforcement, which is not configured")
		return
	}
	maxBody := h.maxAgentBodyBytes()
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || int64(len(data)) > maxBody {
		Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "request body exceeds 8 MiB")
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	name := chi.URLParam(r, "agent")
	var entry *AccessPointAgent
	for i := range ap.Agents {
		if ap.Agents[i].Name == name {
			entry = &ap.Agents[i]
			break
		}
	}
	if entry != nil {
		connRec, gErr := h.Store.Get(r.Context(), tenant, "agent-connection", entry.ConnectionRef)
		if gErr == nil {
			var conn cloudagents.Connection
			_ = json.Unmarshal(connRec.Spec, &conn)
			connDigest := agentConnectionDigest(connRec.Spec)
			if vErr := validateCanonicalAgentInvocationJSON(data); vErr != nil {
				if !h.canInspectAgentConnection(r, tenant, entry.ConnectionRef, connDigest, conn) {
					Error(w, r, http.StatusForbidden, "ACTION_DENIED", "action grant required")
					return
				}
				Error(w, r, http.StatusBadRequest, "INVALID_INVOCATION", vErr.Error())
				return
			}
			sum, tErr := h.evaluateConnectionTrust(r.Context(), tenant, entry.ConnectionRef, connDigest)
			if tErr != nil {
				writeAgentPlexError(w, r, tErr)
				return
			}
			allowed, _, _, denyMsg := h.checkAgentTrustAndRules(
				r.Context(),
				caller,
				entry.Name,
				entry.ConnectionRef,
				"",
				connDigest,
				sum,
				data,
				&ap,
			)
			if !allowed {
				if !h.canInspectAgentConnection(r, tenant, entry.ConnectionRef, connDigest, conn) {
					Error(w, r, http.StatusForbidden, "ACTION_DENIED", "action grant required")
					return
				}
				Error(w, r, http.StatusForbidden, "TRUST_POLICY_DENIED", denyMsg)
				return
			}
			inner := delegateRequest(r, call, "/api/v1/a2a/connections/"+entry.ConnectionRef+"/invoke", entry.ConnectionRef, data)
			h.InvokeAgent(w, inner)
			h.flushLedger()
			_, _ = h.evaluateConnectionTrust(r.Context(), tenant, entry.ConnectionRef, connDigest)
			return
		}
	}

	h.executeSharedAgentInvocation(w, r, tenant, caller, name, data, &ap, call, true)
}
