package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/hooks"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Request hooks (pkg/hooks) are wired into exactly two seams:
//
//   - models: modelapi.Options.Hooks (modelHooks below). Its Request method
//     runs after authorization and capacity admission and before the quota
//     lease, credentials and upstream dispatch; its Response method runs on
//     the complete response before it reaches the caller.
//   - tools: toolexec.Options.InspectRequest / InspectResponse
//     (installToolHooks below), at the same two points of a tools/call.
//
// A later retry, fallback or cache layer belongs between these two calls:
// it must dispatch the body Request returned and hand the final response to
// Response exactly once.

// hookPolicies loads the tenant's hook policies. A stored policy that no
// longer validates is an error: an unreadable policy may be a protective one,
// so the exchange is refused rather than run without it.
func (h *ConnectedHandler) hookPolicies(ctx context.Context, tenant string) ([]hooks.Policy, error) {
	if h.Store == nil {
		return nil, errors.New("hook policy store unavailable")
	}
	policies, err := cachedKind(ctx, h, &h.hookCache, tenant, hooks.Kind, h.loadHookPolicies)
	return slices.Clone(policies), err
}

func (h *ConnectedHandler) loadHookPolicies(ctx context.Context, tenant string) ([]hooks.Policy, error) {
	records, err := h.Store.List(ctx, tenant, hooks.Kind)
	if err != nil {
		return nil, err
	}
	out := make([]hooks.Policy, 0, len(records))
	for _, record := range records {
		policy, err := hooks.DecodePolicy(record.ID, record.Spec)
		if err != nil {
			return nil, errors.New("a stored hook policy is invalid")
		}
		policy.Revision = record.Revision
		out = append(out, policy)
	}
	return out, nil
}

// hookRuntime gives hooks the outbound-policy HTTP client (the same policy
// that approves tool token endpoints) and tenant secret resolution.
func (h *ConnectedHandler) hookRuntime(tenant string) hooks.Runtime {
	rt := hooks.Runtime{}
	if h.Runtime != nil {
		rt.Client = h.Runtime.HTTP
	}
	rt.Secret = func(ctx context.Context, ref string) (string, error) {
		provider, err := h.toolCredentials()
		if err != nil {
			return "", err
		}
		return provider.ResolveSecret(ctx, tenant, ref)
	}
	rt.GoogleToken = func(ctx context.Context, ref, origin string) (string, error) {
		if err := h.validateModelArmorIdentity(tenant, ref, origin); err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		// Deliberately do not call outboundTokenContext: the scanner uses its
		// dedicated operator identity, never the incoming user's token.
		return h.Runtime.Token(ctx, tenant, ref)
	}
	return rt
}

// validateModelArmorIdentity is shared by policy saves and every inspection.
// A network allowlist is not authority to send a tenant's credential: both the
// global policy and the dedicated identity's allowed origins must approve it.
func (h *ConnectedHandler) validateModelArmorIdentity(tenant, ref, origin string) error {
	if h.Runtime == nil || h.Runtime.HTTP == nil {
		return errors.New("Model Armor credential runtime unavailable")
	}
	if err := h.Runtime.CheckDestination(tenant, ref, origin); err != nil {
		return errors.New("Model Armor identity destination is not approved")
	}
	network, err := endpointpolicy.New(h.Runtime.Config.Network)
	if err != nil || network.ValidateURL(origin) != nil {
		return errors.New("Model Armor regional origin is not approved by the outbound policy")
	}
	identity, err := h.Runtime.Identity(tenant, ref)
	if err != nil {
		return errors.New("Model Armor scanner identity unavailable")
	}
	switch identity.Type {
	case "gcp-adc", "gcp-sa-impersonation":
	case "gcp-wif-sts":
		switch identity.SubjectTokenSource {
		case "token_env", "token_file", "gcp_metadata_id_token":
		default:
			return errors.New("Model Armor requires a server workload identity; inbound caller tokens are not supported")
		}
	default:
		return errors.New("Model Armor requires a dedicated Google scanner identity")
	}
	if len(identity.Scopes) != 0 {
		for _, scope := range identity.Scopes {
			if scope == "https://www.googleapis.com/auth/cloud-platform" {
				return nil
			}
		}
		return errors.New("Model Armor identity requires the cloud-platform OAuth scope")
	}
	return nil
}

// hookExchange is the per-exchange hook state shared by the request and
// response phases.
type hookExchange struct {
	h         *ConnectedHandler
	tenant    string
	usage     *usageCapture
	resolved  hooks.Resolved
	meta      hooks.Meta
	format    string
	streaming bool
	loaded    bool
}

func (h *ConnectedHandler) newHookExchange(r *http.Request, tenant string, usage *usageCapture, plane string) *hookExchange {
	x := &hookExchange{h: h, tenant: tenant, usage: usage, meta: hooks.Meta{Plane: plane}}
	if identity := GetWIFIdentity(r.Context()); identity != nil {
		x.meta.PrincipalID = identity.PrincipalID
	}
	if call := accessPointCallFrom(r.Context()); call != nil {
		x.meta.AccessPointID = call.ID
		x.meta.CallerKind = call.CallerKind
	}
	return x
}

// load resolves the policies for this exchange once.
func (x *hookExchange) load(ctx context.Context, target hooks.Target) error {
	if x.loaded {
		return nil
	}
	policies, err := x.h.hookPolicies(ctx, x.tenant)
	if err != nil {
		x.usage.hookError(hooks.CodeUnavailableConfig)
		return err
	}
	target.AccessPointID = x.meta.AccessPointID
	x.resolved = hooks.Resolve(policies, target)
	x.loaded = true
	return nil
}

// record keeps results in the ledger summary and the metrics.
func (x *hookExchange) record(ctx context.Context, out hooks.Outcome) {
	for _, result := range out.Results {
		telemetry.Metrics().RecordHook(ctx, result.Type, result.Phase, result.Decision, float64(result.DurationMS)/1000)
	}
	x.usage.hookResults(out.Results, out.Uninspected)
	if out.Refused() {
		x.usage.hookError(out.Code)
	}
}

func refusal(out hooks.Outcome) *modelapi.HookRefusal {
	return &modelapi.HookRefusal{Status: out.Status, Code: out.Code, Message: out.Message}
}

// skipResponse records the response hooks as skipped for a reason (a
// passthrough stream), so the ledger shows what was not inspected.
func (x *hookExchange) skipResponse(ctx context.Context, reason string) {
	out := hooks.Outcome{Action: hooks.Allow}
	for _, h := range x.resolved.Hooks {
		for _, phase := range h.Phases {
			if phase == hooks.PhaseResponse {
				out.Results = append(out.Results, usageledger.HookResult{ID: h.Name(), PolicyRevision: h.PolicyRevision, Type: h.Type, Phase: phase, Decision: usageledger.HookSkipped, Rules: []usageledger.HookRuleCount{{ID: reason, Count: 1}}})
			}
		}
	}
	x.record(ctx, out)
}

// shadow runs the shadow hooks of a phase and records what they would have
// done. It returns nothing and never records a refusal or an error class, so a
// shadow hook cannot change the exchange.
func (x *hookExchange) shadow(ctx context.Context, phase string, content *hooks.Content, extractErr error) {
	x.recordShadow(ctx, hooks.RunShadow(ctx, x.h.hookRuntime(x.tenant), x.resolved, x.meta, phase, content, extractErr))
}

// recordShadow keeps shadow results in the ledger summary and the metrics.
func (x *hookExchange) recordShadow(ctx context.Context, results []usageledger.HookResult) {
	for _, result := range results {
		telemetry.Metrics().RecordHook(ctx, result.Type, result.Phase, hooks.ShadowDecision(result), float64(result.DurationMS)/1000)
	}
	x.usage.hookResults(results, 0)
}

// refuseAll records a refusal decided before any hook ran (streaming,
// WebSocket sessions) against every applicable hook.
func (x *hookExchange) refuse(ctx context.Context, phase, rule, message string) *modelapi.HookRefusal {
	out := hooks.Outcome{Action: hooks.Deny, Status: http.StatusForbidden, Code: hooks.CodeDenied, Message: message}
	out.Results = []usageledger.HookResult{{ID: "policy/" + rule, Type: "policy", Phase: phase, Decision: usageledger.HookDeny, Rules: []usageledger.HookRuleCount{{ID: rule, Count: 1}}}}
	x.record(ctx, out)
	return refusal(out)
}

// ── models ────────────────────────────────────────────────────────────────

// modelHooks implements modelapi.ContentHooks for one exchange.
type modelHooks struct {
	*hookExchange
	surfaceID string
	// route is set for an attempt of a routed access-point model: the
	// request hooks then run once per exchange, with the policies of every
	// backend's surface (access_point_routing.go).
	route *routeExchange
	// incremental is set when the response stream of the current attempt
	// can be inspected while it is forwarded.
	incremental bool
	// shadowFormat is the wire format of the current attempt for shadow
	// hooks, which also run when no enforcing hook applies.
	shadowFormat string
	// shadowRequestDone is set once the request shadow hooks of an exchange
	// that is not routed have run.
	shadowRequestDone bool
	// shadowResponseDone is set once the answer has been shown to the
	// response shadow hooks, or recorded as not read by them.
	shadowResponseDone bool
}

func (h *ConnectedHandler) installModelHooks(r *http.Request, tenant, surfaceID string, opts *modelapi.Options, usage *usageCapture) {
	m := &modelHooks{hookExchange: h.newHookExchange(r, tenant, usage, hooks.PlaneModels), surfaceID: surfaceID}
	if attempt := routeAttemptFrom(r.Context()); attempt != nil {
		m.route = attempt.route
	}
	opts.Hooks = m
}

// target is the policy target of the exchange.
func (m *modelHooks) target() hooks.Target {
	t := hooks.Target{Plane: hooks.PlaneModels, ModelSurface: m.surfaceID}
	if m.route != nil {
		t.ModelSurfaces = m.route.surfaces
	}
	return t
}

// modelHookFormat maps a native operation to the hook wire format, or ""
// when no extractor covers it (the exchange is then uninspectable).
func modelHookFormat(s modelapi.Surface, op modelapi.Operation, body []byte) string {
	id := op.ID
	if s.Provider != nil {
		switch modelapi.UsageFormat(s.Provider.ID, id) {
		case modelapi.FormatOpenAIChat:
			return hooks.FormatOpenAIChat
		case modelapi.FormatOpenAIResponses:
			return hooks.FormatOpenAIResponses
		case modelapi.FormatAnthropicMessages, modelapi.FormatAnthropicCountTokens:
			return hooks.FormatAnthropicMessages
		case modelapi.FormatBedrockConverse:
			return hooks.FormatBedrockConverse
		case modelapi.FormatBedrockInvoke:
			if anthropicShapedBody(body) {
				return hooks.FormatAnthropicMessages
			}
		case modelapi.FormatGeminiDeveloper:
			if strings.HasSuffix(id, "generateContent") || strings.HasSuffix(id, "GenerateContent") || strings.HasSuffix(id, "countTokens") {
				return hooks.FormatGemini
			}
		case modelapi.FormatOpenAIEmbeddings, modelapi.FormatOpenAIModerations:
			return hooks.FormatOpenAIEmbeddings
		}
		return ""
	}
	switch {
	case strings.HasPrefix(id, "models.") || strings.HasPrefix(id, "endpoints."):
		method := id[strings.Index(id, ".")+1:]
		switch method {
		case "generateContent", "streamGenerateContent", "countTokens", "computeTokens":
			return hooks.FormatGemini
		case "rawPredict", "streamRawPredict":
			if s.Publisher == "anthropic" && anthropicShapedBody(body) {
				return hooks.FormatAnthropicMessages
			}
		}
	case id == modelapi.BusinessAICodeGenerateOperation || id == modelapi.BusinessAICodeStreamGenerateOperation:
		return hooks.FormatGemini
	case id == "openai.chat-completions":
		return hooks.FormatOpenAIChat
	case strings.HasPrefix(id, "response."):
		return hooks.FormatOpenAIResponses
	case id == "anthropic.messages":
		return hooks.FormatAnthropicMessages
	}
	return ""
}

// anthropicShapedBody recognises a Messages body inside a model-specific
// wrapper (Bedrock InvokeModel, Vertex rawPredict).
func anthropicShapedBody(body []byte) bool {
	var probe struct {
		Version  *string         `json:"anthropic_version"`
		Messages json.RawMessage `json:"messages"`
	}
	return json.Unmarshal(body, &probe) == nil && probe.Version != nil && len(probe.Messages) > 0
}

func streamingRequest(op modelapi.Operation, body []byte) bool {
	if op.Transport == modelapi.EventStream || strings.Contains(strings.ToLower(op.ID), "stream") {
		return true
	}
	var probe struct {
		Stream *bool `json:"stream"`
	}
	return json.Unmarshal(body, &probe) == nil && probe.Stream != nil && *probe.Stream
}

func (m *modelHooks) Request(ctx context.Context, x modelapi.HookExchange, body []byte) (out []byte, inspect bool, err error) {
	if m.route != nil && len(body) > 0 && x.Operation.Transport != modelapi.WebSocket && x.Metadata.Transport != modelapi.WebSocket {
		out, inspect, err = m.routedRequest(ctx, x, body, func() ([]byte, bool, error) { return m.request(ctx, x, body) })
	} else {
		out, inspect, err = m.request(ctx, x, body)
	}
	m.shadowRequest(ctx, x, body)
	return out, inspect, err
}

// shadowResponse runs the response shadow hooks, once, on the answer as the
// provider sent it. An answer that is not whole (a relayed or incrementally
// inspected stream, a raw body) is recorded as not read. It returns nothing:
// a shadow hook never changes the answer or how it is delivered.
func (m *modelHooks) shadowResponse(ctx context.Context, mediaType string, body []byte, whole bool) {
	if !m.wantsShadowResponse() {
		return
	}
	m.shadowResponseDone = true
	if !whole {
		m.recordShadow(ctx, hooks.ShadowSkipped(m.resolved, hooks.PhaseResponse, "shadow_not_read"))
		return
	}
	content, err := hooks.ExtractResponse(m.shadowFormat, mediaType, body)
	if err != nil {
		content = nil
	}
	m.shadow(ctx, hooks.PhaseResponse, content, err)
}

func (m *modelHooks) wantsShadowResponse() bool {
	return !m.shadowResponseDone && m.loaded && m.resolved.ShadowHasPhase(hooks.PhaseResponse)
}

// WantsResponse and ObserveResponse show the response shadow hooks an answer
// that no enforcing hook inspects (modelapi.ResponseObserver).
func (m *modelHooks) WantsResponse(context.Context, modelapi.HookExchange) bool {
	return m.wantsShadowResponse()
}

func (m *modelHooks) ObserveResponse(ctx context.Context, _ modelapi.HookExchange, mediaType string, body []byte, whole bool) {
	m.shadowResponse(ctx, mediaType, body, whole)
}

// shadowRequest runs the request shadow hooks on the body as it arrived, once
// per exchange, whether or not enforcement refused the request. A routed
// exchange uses the body of the first attempt that loaded the policies.
func (m *modelHooks) shadowRequest(ctx context.Context, x modelapi.HookExchange, body []byte) {
	if !m.loaded || len(m.resolved.Shadow) == 0 || x.Metadata.Transport == modelapi.WebSocket || x.Operation.Transport == modelapi.WebSocket {
		return
	}
	m.meta.Operation, m.meta.Provider, m.meta.Model = x.Operation.ID, x.Surface.ProviderID(), x.Metadata.Model
	// Set before the body check: an operation without a body still has an
	// answer for the response shadow hooks.
	m.shadowFormat = modelHookFormat(x.Surface, x.Operation, body)
	if len(body) == 0 || !m.claimShadowRequest() {
		return
	}
	var content *hooks.Content
	err := hooks.ErrUninspectable
	if m.shadowFormat != "" {
		content, err = hooks.ExtractRequest(m.shadowFormat, body)
	}
	m.shadow(ctx, hooks.PhaseRequest, content, err)
}

// claimShadowRequest reports whether this call is the one that runs the
// request shadow hooks of the exchange.
func (m *modelHooks) claimShadowRequest() bool {
	done := &m.shadowRequestDone
	if m.route != nil {
		m.route.mu.Lock()
		defer m.route.mu.Unlock()
		done = &m.route.shadowDone
	}
	if *done {
		return false
	}
	*done = true
	return true
}

func (m *modelHooks) planResponseInspection(ctx context.Context) (bool, error) {
	m.incremental = false // decided again for every routed attempt
	if !m.resolved.HasPhase(hooks.PhaseResponse) {
		return false, nil
	}
	switch {
	case m.streaming && m.resolved.Streaming == hooks.StreamingPassthrough:
		m.skipResponse(ctx, "streaming_passthrough")
		return false, nil
	case m.streaming && m.resolved.Streaming == hooks.StreamingIncremental:
		// The hooks of every matched policy must allow it, not only the
		// hooks of the policies that asked for it.
		if !hooks.IncrementalCapable(m.resolved, m.format) {
			return false, m.refuse(ctx, hooks.PhaseResponse, "streaming_unsupported", hooks.MessageStreaming)
		}
		m.incremental = true
		return true, nil
	case m.streaming && m.resolved.Streaming == hooks.StreamingBuffer && hooks.StreamBufferable(m.format):
		return true, nil
	case m.streaming && m.resolved.Streaming == hooks.StreamingBuffer:
		return false, m.refuse(ctx, hooks.PhaseResponse, "streaming_unsupported", hooks.MessageStreaming)
	case m.streaming:
		return false, m.refuse(ctx, hooks.PhaseResponse, "streaming", hooks.MessageStreaming)
	case hooks.Inspectable(m.format):
		return true, nil
	default:
		// No response extractor: decide now, before any upstream cost.
		out := hooks.Run(ctx, m.h.hookRuntime(m.tenant), m.resolved, m.meta, hooks.PhaseResponse, nil, hooks.ErrUninspectable)
		m.record(ctx, out)
		if out.Refused() {
			return false, refusal(out)
		}
		return false, nil
	}
}

func (m *modelHooks) request(ctx context.Context, x modelapi.HookExchange, body []byte) ([]byte, bool, error) {
	if err := m.load(ctx, m.target()); err != nil {
		return nil, false, &modelapi.HookRefusal{Status: http.StatusServiceUnavailable, Code: hooks.CodeUnavailableConfig, Message: "hook policies are unavailable; the request was refused"}
	}
	if len(m.resolved.Hooks) == 0 {
		return body, false, nil
	}
	m.meta.Operation, m.meta.Provider, m.meta.Model = x.Operation.ID, x.Surface.ProviderID(), x.Metadata.Model
	if x.Metadata.Transport == modelapi.WebSocket || x.Operation.Transport == modelapi.WebSocket {
		return nil, false, m.refuse(ctx, hooks.PhaseRequest, "websocket_session", hooks.MessageSession)
	}
	m.format = modelHookFormat(x.Surface, x.Operation, body)
	m.streaming = streamingRequest(x.Operation, body)
	inspectResponse, err := m.planResponseInspection(ctx)
	if err != nil {
		return nil, false, err
	}
	if !m.resolved.HasPhase(hooks.PhaseRequest) || (len(body) == 0 && !m.resolved.HasHook(hooks.TypeModelArmor, hooks.PhaseRequest)) {
		return body, inspectResponse, nil
	}
	var content *hooks.Content
	if m.format != "" {
		content, err = hooks.ExtractRequest(m.format, body)
	} else {
		err = hooks.ErrUninspectable
	}
	out := hooks.Run(ctx, m.h.hookRuntime(m.tenant), m.resolved, m.meta, hooks.PhaseRequest, content, err)
	m.record(ctx, out)
	if out.Refused() {
		return nil, false, refusal(out)
	}
	if out.Action == hooks.Transform {
		return out.Body, inspectResponse, nil
	}
	return body, inspectResponse, nil
}

func (m *modelHooks) Response(ctx context.Context, x modelapi.HookExchange, mediaType string, body []byte) ([]byte, error) {
	m.shadowResponse(ctx, mediaType, body, true)
	content, err := hooks.ExtractResponse(m.format, mediaType, body)
	if err != nil {
		content = nil
	}
	out := hooks.Run(ctx, m.h.hookRuntime(m.tenant), m.resolved, m.meta, hooks.PhaseResponse, content, err)
	m.record(ctx, out)
	if out.Refused() {
		return nil, refusal(out)
	}
	if out.Action == hooks.Transform {
		return out.Body, nil
	}
	return body, nil
}

// StreamInspector inspects an SSE answer while it is forwarded. It is nil
// unless the request was planned for that; modelapi then reads the whole
// answer and calls Response.
func (m *modelHooks) StreamInspector(ctx context.Context, _ modelapi.HookExchange, mediaType string) modelapi.StreamInspector {
	if !m.incremental || mediaType != "text/event-stream" {
		return nil
	}
	m.shadowResponse(ctx, mediaType, nil, false)
	return &modelStreamInspector{m: m, inner: hooks.NewIncremental(m.h.hookRuntime(m.tenant), m.resolved, m.meta, m.format)}
}

// modelStreamInspector records the outcome of an incremental inspection in the
// ledger, once per stream.
type modelStreamInspector struct {
	m     *modelHooks
	inner *hooks.Incremental
	done  bool
}

func (s *modelStreamInspector) record(ctx context.Context, out hooks.Outcome) {
	if !s.done {
		s.done = true
		s.m.record(ctx, out)
	}
}

func (s *modelStreamInspector) Push(ctx context.Context, chunk []byte) ([]byte, error) {
	release, refused := s.inner.Push(ctx, chunk)
	if refused != nil {
		s.record(ctx, *refused)
		return nil, refusal(*refused)
	}
	return release, nil
}

func (s *modelStreamInspector) Close(ctx context.Context) ([]byte, error) {
	release, out := s.inner.Close(ctx)
	s.record(ctx, out)
	if out.Refused() {
		return nil, refusal(out)
	}
	return release, nil
}

// Abort records that a stream which broke off was not inspected to its end.
func (s *modelStreamInspector) Abort(ctx context.Context) {
	if !s.done {
		s.done = true
		s.m.skipResponse(ctx, "stream_incomplete")
	}
}

// WithholdErrorResponse opts strict Model Armor response policies into safe
// replacement of provider error bodies. The ledger explicitly records that
// inspection did not run; withholding never manufactures a clean SDP verdict.
func (m *modelHooks) WithholdErrorResponse(ctx context.Context, _ modelapi.HookExchange) bool {
	if !m.resolved.HasHook(hooks.TypeModelArmor, hooks.PhaseResponse) {
		return false
	}
	out := hooks.Outcome{Action: hooks.Allow, Uninspected: 1}
	for _, hook := range m.resolved.Hooks {
		if hook.Type != hooks.TypeModelArmor {
			continue
		}
		for _, phase := range hook.Phases {
			if phase == hooks.PhaseResponse {
				out.Results = append(out.Results, usageledger.HookResult{ID: hook.Name(), PolicyRevision: hook.PolicyRevision, Type: hook.Type, Phase: phase, Decision: usageledger.HookSkipped, Rules: []usageledger.HookRuleCount{{ID: "provider_error_withheld", Count: 1}}})
			}
		}
	}
	m.record(ctx, out)
	return true
}

// ── tools ─────────────────────────────────────────────────────────────────

func toolDenial(out hooks.Outcome) *toolexec.Denial {
	return &toolexec.Denial{Status: out.Status, Code: toolexec.RPCForbidden, Reason: strings.ToLower(out.Code), Message: out.Message}
}

// installToolHooks wires the hook chain into a managed tools/call.
func (h *ConnectedHandler) installToolHooks(r *http.Request, tenant, connectionID string, opts *toolexec.Options, usage *usageCapture) {
	x := h.newHookExchange(r, tenant, usage, hooks.PlaneTools)
	x.meta.Provider, x.meta.Operation, x.format = "mcp", "tools/call", hooks.FormatMCPToolCall
	inspectResponse := false
	opts.InspectRequest = func(ctx context.Context, request toolexec.Request) ([]byte, error) {
		if err := x.load(ctx, hooks.Target{Plane: hooks.PlaneTools, ToolConnection: connectionID}); err != nil {
			return nil, &toolexec.Denial{Status: http.StatusServiceUnavailable, Code: toolexec.RPCForbidden, Reason: "hook_policy_unavailable", Message: "hook policies are unavailable; the call was refused"}
		}
		if len(x.resolved.Shadow) > 0 {
			// Before enforcement, on the arguments as received.
			x.meta.Tool = request.Name
			content, err := hooks.ExtractRequest(hooks.FormatMCPToolCall, request.Body)
			x.shadow(ctx, hooks.PhaseRequest, content, err)
		}
		if len(x.resolved.Hooks) == 0 {
			return request.Body, nil
		}
		x.meta.Tool = request.Name
		inspectResponse = x.resolved.HasPhase(hooks.PhaseResponse)
		if !x.resolved.HasPhase(hooks.PhaseRequest) {
			return request.Body, nil
		}
		content, err := hooks.ExtractRequest(hooks.FormatMCPToolCall, request.Body)
		out := hooks.Run(ctx, h.hookRuntime(tenant), x.resolved, x.meta, hooks.PhaseRequest, content, err)
		x.record(ctx, out)
		if out.Refused() {
			return nil, toolDenial(out)
		}
		if out.Action == hooks.Transform {
			return out.Body, nil
		}
		return request.Body, nil
	}
	opts.InspectResponse = func(ctx context.Context, request toolexec.Request, mediaType string, body []byte) ([]byte, error) {
		if x.loaded && x.resolved.ShadowHasPhase(hooks.PhaseResponse) {
			// On the result as the tool sent it, whether or not it is inspected.
			content, err := hooks.ExtractResponse(hooks.FormatMCPToolCall, mediaType, body)
			if err != nil {
				content = nil
			}
			x.shadow(ctx, hooks.PhaseResponse, content, err)
		}
		if !inspectResponse {
			return body, nil
		}
		content, err := hooks.ExtractResponse(hooks.FormatMCPToolCall, mediaType, body)
		if err != nil {
			content = nil
		}
		out := hooks.Run(ctx, h.hookRuntime(tenant), x.resolved, x.meta, hooks.PhaseResponse, content, err)
		x.record(ctx, out)
		if out.Refused() {
			return nil, toolDenial(out)
		}
		if out.Action == hooks.Transform {
			return out.Body, nil
		}
		return body, nil
	}
}

// ── usage capture ─────────────────────────────────────────────────────────

// hookResults adds hook results to the exchange's ledger summary.
func (c *usageCapture) hookResults(results []usageledger.HookResult, uninspected int) {
	if c == nil || (len(results) == 0 && uninspected == 0) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hooks == nil {
		c.hooks = &usageledger.HookSummary{Results: []usageledger.HookResult{}}
	}
	c.hooks.UninspectedParts += uninspected
	for _, r := range results {
		c.hooks.Add(r)
	}
}

// hookError records the stable error class of a hook refusal.
func (c *usageCapture) hookError(code string) {
	if c == nil || code == "" {
		return
	}
	c.mu.Lock()
	c.errorCode = strings.ToLower(code)
	c.mu.Unlock()
}

// hookSpanAttributes adds hook attributes to the exchange span: decision,
// run count, the denying rule identifier and fail-open use. No content.
func hookSpanAttributes(record usageledger.Record) []attribute.KeyValue {
	s := record.Hooks
	if s == nil {
		return nil
	}
	attrs := []attribute.KeyValue{
		attribute.String(telemetry.AttrHooksDecision, s.Decision),
		attribute.Int(telemetry.AttrHooksCount, len(s.Results)+s.OmittedResults),
	}
	for _, r := range s.Results {
		if r.Decision == usageledger.HookDeny && len(r.Rules) > 0 {
			attrs = append(attrs, attribute.String(telemetry.AttrHooksDeniedRule, r.Rules[0].ID))
			break
		}
	}
	if s.FailOpenUsed {
		attrs = append(attrs, attribute.Bool(telemetry.AttrHooksFailOpen, true))
	}
	return attrs
}
