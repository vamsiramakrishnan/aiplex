package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// AgentCredentialRejectedCode is the error code of an agent invocation whose
// runtime refused the gateway's credential for the connection.
const AgentCredentialRejectedCode = "AGENT_CREDENTIAL_REJECTED"

func (h *ConnectedHandler) NativeModel(w http.ResponseWriter, r *http.Request) {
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
	r = withContext(r, withRequestKindFingerprints(r.Context(), h.Store, tenant))
	id := idParam(r)
	w, r, usage := h.beginUsage(w, r, tenant, usageledger.PlaneLLM, id)
	defer usage.finish()
	record, connection, liveDialer, ok := h.prepareNativeModel(w, r, tenant, id)
	if !ok {
		return
	}
	if connection.Surface.IsBusinessAICode() && accessPointCallFrom(r.Context()) == nil {
		r = h.captureManagedProcess(r)
	}
	oauthState := &delegatedOAuthState{}
	opts, ok := h.nativeModelOptions(w, r, tenant, id, record, connection, liveDialer, oauthState, usage)
	if !ok {
		return
	}
	h.dispatchNativeModel(w, r, tenant, id, connection, opts, oauthState, usage)
}

// loadNativeModel reads one saved model surface, or takes the read handed down
// by the access-point call (surfaceRead), and checks what a call needs
// from its connection before the request is looked at. Live calls and
// simulations share it. Store and decoding errors are returned as they are.
func (h *ConnectedHandler) loadNativeModel(ctx context.Context, tenant, id string) (resources.Record, ModelConnection, error) {
	record, err := h.takeModelSurface(ctx, tenant, id)
	if err != nil {
		return record, ModelConnection{}, err
	}
	connection, err := h.decodeSurface(tenant, record)
	if err != nil {
		return record, connection, err
	}
	refuse := func(code, message string) (resources.Record, ModelConnection, error) {
		return record, connection, &execution.StatusError{Status: http.StatusServiceUnavailable, Code: code, Message: message}
	}
	if h.checkNetworkRef(ctx, tenant, connection.NetworkProfileRef) != nil {
		return refuse("NETWORK_PROFILE_UNAVAILABLE", "network profile unavailable")
	}
	if err = h.checkModelDestination(tenant, connection); err != nil {
		return refuse("CREDENTIAL_DESTINATION_DENIED", err.Error())
	}
	if h.Runtime.Policy == nil {
		return refuse("NETWORK_UNAVAILABLE", "native outbound policy unavailable")
	}
	return record, connection, nil
}

func (h *ConnectedHandler) prepareNativeModel(w http.ResponseWriter, r *http.Request, tenant, id string) (resources.Record, ModelConnection, modelapi.LiveDialer, bool) {
	record, connection, e := h.loadNativeModel(r.Context(), tenant, id)
	if e != nil {
		var refusal *execution.StatusError
		if errors.As(e, &refusal) {
			Error(w, r, refusal.Status, refusal.Code, refusal.Message)
		} else {
			resourceError(w, r, e)
		}
		return resources.Record{}, ModelConnection{}, nil, false
	}
	liveDialer, e := modelapi.NewLiveDialer(h.Runtime.Policy, nil)
	if e != nil {
		Error(w, r, 503, "LIVE_UNAVAILABLE", e.Error())
		return resources.Record{}, ModelConnection{}, nil, false
	}
	return record, connection, tracingLiveDialer{liveDialer}, true
}

func (h *ConnectedHandler) nativeModelOptions(
	w http.ResponseWriter,
	r *http.Request,
	tenant, id string,
	record resources.Record,
	connection ModelConnection,
	liveDialer modelapi.LiveDialer,
	oauthState *delegatedOAuthState,
	usage *usageCapture,
) (modelapi.Options, bool) {
	headers := http.Header{}
	if connection.BillingProject != "" {
		headers.Set("X-Goog-User-Project", connection.BillingProject)
	}
	opts := modelapi.Options{
		MaxBodyBytes:    min(effectiveSurfaceMaxBody(connection.Surface, h.maxModelBodyBytes()), modelapi.MaxMaxBodyBytes),
		UpstreamHeaders: headers,
		HTTPClient:      telemetry.Client(h.Runtime.Streaming),
		TokenSource: modelapi.TokenSourceFunc(func(ctx context.Context) (string, error) {
			tok, err := h.Runtime.Token(outboundTokenContextWithTenant(ctx, r, tenant), tenant, connection.IdentityRef)
			if err != nil {
				err = oauthState.record(err)
			}
			return tok, err
		}),
		OnUpstreamAuthRejected: func(ctx context.Context) {
			h.Runtime.EvictDelegatedOAuthToken(outboundTokenContextWithTenant(ctx, r, tenant), tenant, connection.IdentityRef)
		},
		OnUpstreamFailure: func(_ context.Context, failure modelapi.UpstreamFailure) {
			failure.Model, _ = connection.Surface.ModelID(failure.Model)
			noteUpstreamFailure(r, h.Runtime, usage, upstreamTarget{
				tenant: tenant, plane: usageledger.PlaneLLM, resourceID: id,
				limitName: "max_stream_seconds", limit: connection.Surface.MaxStreamDuration(0),
			}, failure)
		},
		Context: func(req *http.Request) (contracts.RequestContext, error) { return h.trusted(req, id) },
		Authorize: func(ctx context.Context, request contracts.RequestContext, s modelapi.Surface, op modelapi.Operation, m modelapi.Metadata) error {
			return h.authorizeNativeModel(r, tenant, id, s, op, m, usage)
		},
		AllowShared: func(ctx context.Context, request contracts.RequestContext, s modelapi.Surface, op modelapi.Operation) bool {
			return h.authorize(r, "llm:surface:"+id+":shared-admin") == nil
		},
		Ownership:         resourceOwnership{store: h.Store, revision: record.Revision},
		LiveDialer:        liveDialer,
		AllowHTTPForTests: h.Development,
		BeforeDispatch: func(ctx context.Context) error {
			return h.executionAdmission(r.WithContext(ctx), tenant)
		},
		Batches:      resourceBatchStore{store: h.Store},
		BatchSettler: batchSettler{quota: h.Quota, capture: usage, tenant: tenant},
		// The access point the usage ledger records, from the server-set call
		// context; never from a header or body.
		BillingAccessPoint: func(ctx context.Context) string {
			if call := accessPointCallFrom(ctx); call != nil {
				return call.ID
			}
			return ""
		},
	}
	if h.Quota != nil {
		opts.Execution = h.ModelExecutionPreparer(r, record, connection)
	}
	if connection.Surface.Provider != nil {
		if e := h.configureProviderOptions(r, tenant, id, record, connection, &opts, usage); e != nil {
			Error(w, r, 503, "CREDENTIAL_UNAVAILABLE", "provider credential is unavailable")
			return modelapi.Options{}, false
		}
	}
	usage.instrumentModel(&opts, connection)
	h.installModelHooks(r, tenant, id, &opts, usage)
	return opts, true
}

// requiredModelGrants are the scopes of a model call: its operation, its agent
// and every model that it runs on.
func requiredModelGrants(id string, s modelapi.Surface, op modelapi.Operation, m modelapi.Metadata) ([]string, error) {
	required := []string{"llm:surface:" + id + ":" + op.ID}
	if m.Agent != "" {
		required = append(required, "llm:agent:"+m.Agent)
	}
	for _, name := range m.NamedModels() {
		model, e := s.ModelID(name)
		if e != nil {
			return nil, e
		}
		required = append(required, "llm:model:"+model)
	}
	return required, nil
}

func (h *ConnectedHandler) missingModelGrants(r *http.Request, id string, s modelapi.Surface, op modelapi.Operation, m modelapi.Metadata) ([]string, error) {
	required, e := requiredModelGrants(id, s, op, m)
	if e != nil {
		return nil, e
	}
	// Every required grant is checked (not just the first) so a refusal can
	// name all that are missing.
	var missing []string
	for _, scope := range required {
		if h.authorize(r, scope) != nil {
			missing = append(missing, scope)
		}
	}
	return missing, nil
}

func (h *ConnectedHandler) authorizeNativeModel(
	r *http.Request,
	tenant, id string,
	s modelapi.Surface,
	op modelapi.Operation,
	m modelapi.Metadata,
	usage *usageCapture,
) error {
	if s.IsBusinessAICode() {
		if status := h.admitManagedProcess(r, tenant); status != nil {
			return status
		}
	}
	missing, err := h.missingModelGrants(r, id, s, op, m)
	if err != nil {
		return err
	}
	if len(missing) == 0 {
		return h.evaluateModelAccessPolicy(r, tenant, id, s, op, m, usage)
	}
	if call := accessPointCallFrom(r.Context()); call != nil {
		principal := ""
		if identity := GetWIFIdentity(r.Context()); identity != nil {
			principal = identity.PrincipalID
		}
		call.missingGrant = missingGrantMessage(principal, missing)
	}
	return &execution.StatusError{Status: http.StatusForbidden, Code: "ACTION_DENIED", Message: "missing grant(s): " + strings.Join(missing, ", ")}
}

func (h *ConnectedHandler) dispatchNativeModel(
	w http.ResponseWriter,
	r *http.Request,
	tenant, id string,
	connection ModelConnection,
	opts modelapi.Options,
	oauthState *delegatedOAuthState,
	usage *usageCapture,
) {
	defer h.installCapacityGate(r, tenant, id, connection, &opts, usage)()
	plan, translating := r.Context().Value(bridgeResponseKey{}).(bridgeResponsePlan)
	interrupted := false
	opts.AbortResponse = func() {
		interrupted = true
		usage.markAborted()
		abortResponse(r.Context())
	}
	if attempt := routeAttemptFrom(r.Context()); attempt != nil {
		// One attempt of a routed access-point model (access_point_routing.go).
		attempt.instrument(r, &opts, usage)
	} else if watch := upstreamWatchFrom(r.Context()); watch != nil {
		// A model with one backend and its circuit breaker (access_point_breaker.go).
		watch.instrument(&opts)
	}
	gateway, e := modelapi.NewGateway(connection.Surface, opts)
	if e != nil {
		Error(w, r, 503, "SURFACE_UNAVAILABLE", e.Error())
		return
	}
	// Translate inside the usage writer on both direct and routed requests.
	// Native evidence determines cost. Delivery includes the last translated
	// frame, which can still fail after the provider completed its work.
	if translating {
		translated := bridge.NewResponseWriter(w, plan.name, plan.model, plan.stream)
		w = translated
		defer func() {
			// Finish can synthesize a client stop. Never infer a clean EOF
			// from a partial read, even after a provider's terminal marker.
			if interrupted || r.Context().Err() != nil {
				return
			}
			if err := translated.Finish(); err != nil {
				log.Warn().Err(err).Str("request_id", GetRequestID(r.Context())).Msg("bridge response finish failed")
				if plan.stream {
					opts.AbortResponse()
				}
			}
		}()
	}
	prefix := "/api/v1/llm/native/" + id
	wrappedW := &delegatedOAuthResponseWriter{ResponseWriter: w, state: oauthState}
	http.StripPrefix(prefix, gateway).ServeHTTP(wrappedW, r)
	wrappedW.finish(r, usage)
}

type agentInvocationSetup struct {
	id         string
	record     resources.Record
	conn       cloudagents.Connection
	connDigest string
	trusted    contracts.RequestContext
	rawInv     []byte
	inv        cloudagents.Invocation
	trust      trust.Summary
}

func (h *ConnectedHandler) InvokeAgent(w http.ResponseWriter, r *http.Request) {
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
	r, setup, ok := h.loadAgentInvocationSetup(w, r, tenant, idParam(r))
	if !ok {
		return
	}
	if !h.authorizeAgentInvocationSetup(w, r, tenant, &setup) {
		return
	}
	w, r, usage := h.beginUsage(w, r, tenant, usageledger.PlaneA2A, setup.id)
	defer usage.finish()
	usage.set(func(rec *usageledger.Record) {
		rec.ResourceDigest = setup.connDigest
	})
	usage.agent(setup.conn.Provider, setup.inv.Operation)
	r, invoker, ok := h.buildAgentInvoker(w, r, tenant, setup, usage)
	if !ok {
		return
	}
	h.dispatchAgentInvocation(w, r, invoker, setup, usage)
}

func (h *ConnectedHandler) loadAgentInvocationSetup(w http.ResponseWriter, r *http.Request, tenant, id string) (*http.Request, agentInvocationSetup, bool) {
	record, e := h.Store.Get(r.Context(), tenant, "agent-connection", id)
	if e != nil {
		resourceError(w, r, e)
		return r, agentInvocationSetup{}, false
	}
	var c cloudagents.Connection
	if e = json.Unmarshal(record.Spec, &c); e != nil {
		resourceError(w, r, e)
		return r, agentInvocationSetup{}, false
	}
	connDigest := agentConnectionDigest(record.Spec)
	r, _ = ensureRequestID(r)
	trusted, e := h.trusted(r, id)
	if e != nil {
		Error(w, r, 401, "IDENTITY_REQUIRED", e.Error())
		return r, agentInvocationSetup{}, false
	}
	maxAgent := h.maxAgentBodyBytes()
	rawInv, e := io.ReadAll(io.LimitReader(r.Body, maxAgent+1))
	if e != nil || int64(len(rawInv)) > maxAgent {
		Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "agent invocation body exceeds limit")
		return r, agentInvocationSetup{}, false
	}
	if e = validateCanonicalAgentInvocationJSON(rawInv); e != nil {
		Error(w, r, 400, "INVALID_INVOCATION", e.Error())
		return r, agentInvocationSetup{}, false
	}
	var in cloudagents.Invocation
	if e = json.NewDecoder(bytes.NewReader(rawInv)).Decode(&in); e != nil {
		Error(w, r, 400, "INVALID_INVOCATION", "invalid native invocation")
		return r, agentInvocationSetup{}, false
	}
	if strings.TrimSpace(in.Operation) == "" || in.Operation != strings.TrimSpace(in.Operation) {
		// An empty operation would be checked as "a2a:agent:{id}:", which
		// wildcard grants match.
		Error(w, r, 400, "INVALID_INVOCATION", "operation required")
		return r, agentInvocationSetup{}, false
	}
	return r, agentInvocationSetup{
		id:         id,
		record:     record,
		conn:       c,
		connDigest: connDigest,
		trusted:    trusted,
		rawInv:     rawInv,
		inv:        in,
	}, true
}

func (h *ConnectedHandler) authorizeAgentInvocationSetup(w http.ResponseWriter, r *http.Request, tenant string, setup *agentInvocationSetup) bool {
	if e := h.authorize(r, "a2a:agent:"+setup.id+":"+setup.inv.Operation); e != nil {
		if !h.authorizeAgentConnectionShareRequest(r.Context(), r, tenant, setup.id, setup.connDigest) {
			Error(w, r, 403, "ACTION_DENIED", e.Error())
			return false
		}
	}
	sum, tErr := h.evaluateConnectionTrust(r.Context(), tenant, setup.id, setup.connDigest)
	if tErr != nil {
		writeAgentPlexError(w, r, tErr)
		return false
	}
	if sum.Quarantined || sum.Tier == trust.TierQuarantined {
		reason := sum.QuarantineReason
		if reason == "" {
			reason = "quarantined"
		}
		Error(w, r, http.StatusForbidden, "TRUST_POLICY_DENIED", fmt.Sprintf("agent %q (%s) is quarantined: %s", setup.id, setup.connDigest, reason))
		return false
	}
	setup.trust = sum
	return true
}

func (h *ConnectedHandler) buildAgentInvoker(w http.ResponseWriter, r *http.Request, tenant string, setup agentInvocationSetup, usage *usageCapture) (*http.Request, *cloudagents.Invoker, bool) {
	c := setup.conn
	if e := h.checkAgentGovernanceRef(r.Context(), tenant, c); e != nil {
		Error(w, r, 503, "GOVERNANCE_BINDING_UNAVAILABLE", "native governance binding is unavailable or targets another runtime")
		return r, nil, false
	}
	if e := h.checkNetworkRef(r.Context(), tenant, c.NetworkProfileRef); e != nil {
		Error(w, r, 503, "NETWORK_PROFILE_UNAVAILABLE", "network profile unavailable")
		return r, nil, false
	}
	if e := h.Runtime.CheckDestination(tenant, c.IdentityRef, c.Endpoint); e != nil {
		Error(w, r, 503, "CREDENTIAL_DESTINATION_DENIED", e.Error())
		return r, nil, false
	}
	if h.Runtime.Policy == nil {
		Error(w, r, 503, "NETWORK_UNAVAILABLE", "native outbound policy unavailable")
		return r, nil, false
	}
	identity, e := h.Runtime.Identity(tenant, c.IdentityRef)
	if e != nil {
		Error(w, r, 503, "IDENTITY_UNAVAILABLE", e.Error())
		return r, nil, false
	}
	credential := h.agentCredential(r, tenant, c, identity.Type)
	options := []cloudagents.Option{cloudagents.WithSessionStore(cloudSessions{h.Store}), cloudagents.AllowLoopbackHTTP(h.allowLoopback())}
	if h.Quota != nil {
		options = append(options, cloudagents.WithExecutionPreparer(usage.agentPreparer(h.AgentExecutionPreparer(w, r, setup.record, c))))
	}
	r = r.WithContext(withStepUpScope(r.Context()))
	invoker, e := cloudagents.NewInvoker(c, cloudagents.AuthorizeFunc(func(ctx context.Context, a cloudagents.Action) error {
		err := h.authorizeAgentInvocation(ctx, r, tenant, setup, a, usage)
		if err == nil {
			err = h.checkAgentTask(ctx, a, c.Endpoint)
		}
		if err != nil {
			usage.markNotSent()
		}
		return err
	}), telemetry.Client(h.Runtime.Streaming), credential, options...)
	if e != nil {
		Error(w, r, 503, "AGENT_UNAVAILABLE", e.Error())
		return r, nil, false
	}
	return r, invoker, true
}

func (h *ConnectedHandler) agentCredential(r *http.Request, tenant string, c cloudagents.Connection, identityType string) cloudagents.Authenticator {
	if identityType == "aws-default" || identityType == "aws-sts-web-identity" {
		service := "bedrock"
		if c.Provider == cloudagents.AgentCoreRuntime {
			service = "bedrock-agentcore"
		}
		return lazyAWSAgentCredentials{handler: h, request: r, tenant: tenant, connection: c, identityType: identityType, service: service}
	}
	return cloudagents.BearerCredentials{Token: func(ctx context.Context) (string, error) {
		return h.Runtime.Token(outboundTokenContextWithTenant(ctx, r, tenant), tenant, c.IdentityRef)
	}}
}

func (h *ConnectedHandler) authorizeAgentInvocation(ctx context.Context, r *http.Request, tenant string, setup agentInvocationSetup, a cloudagents.Action, usage *usageCapture) error {
	if err := h.executionAdmission(r.WithContext(ctx), tenant); err != nil {
		return err
	}
	if call := accessPointCallFrom(r.Context()); call != nil {
		if err := call.recheckCall(ctx); err != nil {
			return err
		}
	}
	if err := h.authorizeCurrent(ctx, r, "a2a:agent:"+setup.id+":"+a.Operation); err != nil {
		if isExecutionAuthorityError(err) {
			return err
		}
		if !h.authorizeAgentConnectionShareRequest(ctx, r, tenant, setup.id, setup.connDigest) {
			return quotaStatus(403, "ACTION_DENIED", "current native agent action grant required")
		}
	}
	if err := h.evaluateDirectAgentAccessPolicy(ctx, r, tenant, setup.id, agentPolicyNameFrom(r.Context()), a.Operation, string(setup.conn.Provider), setup.trust, setup.rawInv, usage); err != nil {
		return err
	}
	return nil
}

// checkAgentTask refuses a call for an A2A task of another caller, whom the agent at
// endpoint would serve like the owner. A caller who sends to a task that nobody has gets it
// when the call goes to the agent, so a call that is refused before that takes no task.
func (h *ConnectedHandler) checkAgentTask(ctx context.Context, a cloudagents.Action, endpoint string) error {
	if a.TaskID == "" {
		return nil
	}
	tasks := a2aprotocol.NewResourceTaskStore(h.Store, a2aprotocol.WithTaskClock(h.now))
	caller := a2aprotocol.TaskOwner{
		TaskID: a.TaskID, TenantID: a.Context.TenantID, PrincipalID: a.Context.PrincipalID, ActorID: a.Context.ActorID,
		ConnectionID: a.ConnectionID, Endpoint: endpoint,
	}
	sends := a.Operation == cloudagents.A2AOperationSend || a.Operation == cloudagents.A2AOperationSendSubscribe
	var err error
	if sends && a.Dispatch {
		err = tasks.Bind(ctx, caller)
	} else {
		err = tasks.VerifyOwner(ctx, caller)
	}
	switch {
	case err == nil, sends && errors.Is(err, a2aprotocol.ErrTaskNotFound):
		return nil
	case errors.Is(err, a2aprotocol.ErrTaskForbidden):
		emitPolicyDenialAlert(h.alertSink(), caller.TenantID, "a2a-task", a.ConnectionID, "task_forbidden")
		return quotaStatus(http.StatusForbidden, "TASK_FORBIDDEN", "task "+a.TaskID+" at this agent belongs to another caller; use a new task ID")
	case errors.Is(err, a2aprotocol.ErrTaskNotFound):
		return quotaStatus(http.StatusNotFound, "TASK_NOT_FOUND", "AIPlex does not know who started task "+a.TaskID+" at this agent; if it is yours, send to it once more")
	}
	log.Error().Err(err).Str("tenant", caller.TenantID).Str("connection", a.ConnectionID).Msg("the owner of an A2A task could not be read or stored")
	return quotaStatus(http.StatusServiceUnavailable, "TASK_STORE_UNAVAILABLE", "the owner of task "+a.TaskID+" could not be read or stored; try again later")
}

// checkAgentContext is checkAgentTask for the ID of an A2A context (conversation).
// An agent continues a context for whoever sends its ID, so it has one owner too.
func (h *ConnectedHandler) checkAgentContext(ctx context.Context, a cloudagents.Action, contextID, endpoint string) error {
	if contextID == "" {
		return nil
	}
	contexts := a2aprotocol.NewResourceTaskStore(h.Store, a2aprotocol.WithTaskClock(h.now), a2aprotocol.WithContextOwners())
	caller := a2aprotocol.TaskOwner{
		TaskID: contextID, TenantID: a.Context.TenantID, PrincipalID: a.Context.PrincipalID, ActorID: a.Context.ActorID,
		ConnectionID: a.ConnectionID, Endpoint: endpoint,
	}
	sends := a.Operation == cloudagents.A2AOperationSend || a.Operation == cloudagents.A2AOperationSendSubscribe
	var err error
	if sends && a.Dispatch {
		err = contexts.Bind(ctx, caller)
	} else {
		err = contexts.VerifyOwner(ctx, caller)
	}
	switch {
	case err == nil, sends && errors.Is(err, a2aprotocol.ErrTaskNotFound):
		return nil
	case errors.Is(err, a2aprotocol.ErrTaskForbidden):
		emitPolicyDenialAlert(h.alertSink(), caller.TenantID, "a2a-context", a.ConnectionID, "context_forbidden")
		return quotaStatus(http.StatusForbidden, "CONTEXT_FORBIDDEN", "context "+contextID+" at this agent belongs to another caller; start a new conversation")
	case errors.Is(err, a2aprotocol.ErrTaskNotFound):
		return quotaStatus(http.StatusNotFound, "CONTEXT_NOT_FOUND", "AIPlex does not know who started context "+contextID+" at this agent; if it is yours, send to it once more")
	}
	log.Error().Err(err).Str("tenant", caller.TenantID).Str("connection", a.ConnectionID).Msg("the owner of an A2A context could not be read or stored")
	return quotaStatus(http.StatusServiceUnavailable, "CONTEXT_STORE_UNAVAILABLE", "the owner of context "+contextID+" could not be read or stored; try again later")
}

func (h *ConnectedHandler) dispatchAgentInvocation(w http.ResponseWriter, r *http.Request, invoker *cloudagents.Invoker, setup agentInvocationSetup, usage *usageCapture) {
	invokeCtx, cancel := context.WithTimeout(r.Context(), agentCallLimit)
	defer cancel()
	began := false
	response, e := invoker.Invoke(invokeCtx, setup.trusted, setup.inv)
	if e == nil {
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode == http.StatusUnauthorized {
			tenant := setup.record.TenantID
			h.Runtime.EvictDelegatedOAuthToken(outboundTokenContextWithTenant(r.Context(), r, tenant), tenant, setup.conn.IdentityRef)
		}
		began, e = writeAgentInvokeResponse(w, r, setup.id, usage, response)
	}
	if e == nil {
		return
	}
	var failure *execution.UpstreamError
	if errors.As(e, &failure) {
		noteAgentFailure(r, h.Runtime, usage, setup.trusted.TenantID, setup.id, setup.inv.Operation, agentCallLimit, failure)
	}
	switch {
	case began:
		// A native agent body has no form for an error.
		abortResponse(r.Context())
	case failure != nil:
		writeAgentFailure(w, r, failure, "INVOCATION_FAILED")
	default:
		if response != nil { // a repeat would run the agent a second time
			w.Header().Set("X-Should-Retry", "false")
		}
		writeAgentInvokeError(w, r, setup.id, usage, e)
	}
}

func writeAgentInvokeError(w http.ResponseWriter, r *http.Request, id string, usage *usageCapture, e error) {
	usage.noteError(e)
	if class := writeDelegatedOAuthError(w, r, e); class != "" {
		usage.uncosted()
		usage.noteClass(class)
		return
	}
	var failure *execution.StatusError
	if errors.As(e, &failure) {
		writeQuotaFailure(w, r, e)
		return
	}
	Error(w, r, 502, "INVOCATION_FAILED", "agent connection "+id+": upstream agent invocation failed")
}

// writeAgentInvokeResponse relays the answer of an agent as it arrives. began tells
// whether the caller has a part of it when it breaks off.
func writeAgentInvokeResponse(w http.ResponseWriter, r *http.Request, id string, usage *usageCapture, response *http.Response) (began bool, err error) {
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		// The caller never supplies the credential the agent runtime sees: the
		// gateway presents the connection's own. So the runtime's 401 or 403
		// means that credential was refused, not the caller's. Answer 502 with a
		// code that says so, as the model path does, and relay none of the
		// runtime's body. The ledger notes the class upstream_auth.
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1<<20))
		usage.noteClass("upstream_auth")
		Error(w, r, http.StatusBadGateway, AgentCredentialRejectedCode, "agent connection "+id+": the agent runtime refused the gateway's credential for it, so the request was not processed. This is not a problem with the credential you sent; ask the operator to check the connection's identity profile.")
		return true, nil
	}
	if upstreamID := response.Header.Get("X-Request-Id"); upstreamID != "" {
		w.Header().Set(UpstreamRequestIDHeader, upstreamID)
	}
	if response.StatusCode >= http.StatusBadRequest {
		// The end of the body settles the lease. If that fails too, it is not the reason
		// for this answer.
		usage.noteClass(agentErrorClass(response.StatusCode))
	}
	return copyNativeStream(w, usage.agentBody(response.Body), func() {
		for _, name := range []string{"Content-Type", "Cache-Control", "Retry-After"} {
			if v := response.Header.Get(name); v != "" {
				w.Header().Set(name, v)
			}
		}
		w.WriteHeader(response.StatusCode)
	})
}

// resourceOwnership remembers which caller made a resource at the provider of a
// surface. The key is the surface, the kind and the provider's ID, so a surface
// that an operator saves again takes nothing from its callers. An ID stays with
// its first owner: a provider may let a client choose it.
//
// Version 2.2.0 had the revision of the surface in the key as well. For one
// release that record is written too, for the replicas of 2.2.0 beside this one,
// and what they and earlier versions wrote is found under the last revisions.
type resourceOwnership struct {
	store    resources.Store
	revision uint64 // of the surface
}

const (
	resourceOwnerKind = "model-resource-owner"
	// earlierRevisions bounds what an ID that nobody made costs: one read each.
	earlierRevisions = 20
)

func ownershipID(surfaceID string, r modelapi.Resource) string {
	b, _ := json.Marshal([]string{surfaceID, r.Kind, r.ID})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func earlierOwnershipID(surfaceID string, revision uint64, r modelapi.Resource) string {
	return ownershipID(surfaceID+"@"+strconv.FormatUint(revision, 10), r)
}

// ownedResource is the stored record. Models are those that the lines of a
// batch input file name; a file that 2.2.0 bound has none.
type ownedResource struct {
	modelapi.Owner
	Models []string `json:"models,omitempty"`
}

func (s resourceOwnership) Bind(ctx context.Context, o modelapi.Owner, r modelapi.Resource) error {
	return s.BindFile(ctx, o, r, nil)
}

func (s resourceOwnership) Check(ctx context.Context, o modelapi.Owner, r modelapi.Resource) error {
	_, e := s.FileModels(ctx, o, r)
	return e
}

func (s resourceOwnership) BindFile(ctx context.Context, o modelapi.Owner, r modelapi.Resource, models []string) error {
	spec, _ := json.Marshal(ownedResource{o, models})
	record := func(id string) resources.BatchOp {
		return resources.BatchOp{Record: resources.Record{TenantID: o.TenantID, Kind: resourceOwnerKind, ID: id, Spec: spec}}
	}
	_, e := resources.ApplyChunkedBatch(ctx, s.store, o.TenantID, resourceOwnerKind, []resources.BatchOp{
		record(ownershipID(o.SurfaceID, r)), record(earlierOwnershipID(o.SurfaceID, s.revision, r)),
	})
	if !errors.Is(e, resources.ErrConflict) {
		return e
	}
	bound, e := s.FileModels(ctx, o, r)
	if e == nil && !slices.Equal(bound, models) {
		return fmt.Errorf("the file is already bound with other models")
	}
	return e
}

func (s resourceOwnership) FileModels(ctx context.Context, o modelapi.Owner, r modelapi.Resource) ([]string, error) {
	owned, e := s.present(ctx, o, r)
	if errors.Is(e, resources.ErrNotFound) {
		owned, e = s.earlier(ctx, o, r)
	}
	return owned.Models, e
}

func (s resourceOwnership) present(ctx context.Context, o modelapi.Owner, r modelapi.Resource) (ownedResource, error) {
	return s.read(ctx, o, ownershipID(o.SurfaceID, r))
}

// earlier searches the records that have a revision in their key.
func (s resourceOwnership) earlier(ctx context.Context, o modelapi.Owner, r modelapi.Resource) (owned ownedResource, e error) {
	e = resources.ErrNotFound
	for n := s.revision; errors.Is(e, resources.ErrNotFound) && n > 0 && s.revision-n < earlierRevisions; n-- {
		owned, e = s.read(ctx, o, earlierOwnershipID(o.SurfaceID, n, r))
	}
	return owned, e
}

// read returns a record of the caller, and an error for one of somebody else.
func (s resourceOwnership) read(ctx context.Context, o modelapi.Owner, id string) (ownedResource, error) {
	rec, e := s.store.Get(ctx, o.TenantID, resourceOwnerKind, id)
	if e != nil {
		return ownedResource{}, e
	}
	var owned ownedResource
	if e = json.Unmarshal(rec.Spec, &owned); e != nil {
		return ownedResource{}, e
	}
	if owned.Owner != o {
		return ownedResource{}, fmt.Errorf("resource owner mismatch")
	}
	return owned, nil
}

// owningSurfaces returns those of the surfaces through which the caller made a
// resource. It asks every surface for a present record first: the search for an
// earlier one takes many reads for each surface that does not own the resource.
func (h *ConnectedHandler) owningSurfaces(ctx context.Context, tenant, principal string, r modelapi.Resource, surfaces []resources.Record) []resources.Record {
	for _, find := range []func(resourceOwnership, context.Context, modelapi.Owner, modelapi.Resource) (ownedResource, error){resourceOwnership.present, resourceOwnership.earlier} {
		var owning []resources.Record
		for _, surface := range surfaces {
			owner := modelapi.Owner{TenantID: tenant, PrincipalID: principal, SurfaceID: surface.ID}
			if _, e := find(resourceOwnership{h.Store, surface.Revision}, ctx, owner, r); e == nil {
				owning = append(owning, surface)
			}
		}
		if len(owning) > 0 {
			return owning
		}
	}
	return nil
}

// copyNativeStream sends the head with the first byte: until then a call that breaks
// can be answered with a status. It returns the error of the reader only. A caller
// that has stopped reading is no failure of the upstream.
func copyNativeStream(w http.ResponseWriter, reader io.Reader, writeHead func()) (began bool, err error) {
	buf := make([]byte, 32<<10)
	for {
		n, e := reader.Read(buf)
		if !began && (n > 0 || e == io.EOF) {
			began = true
			writeHead()
		}
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				return began, nil
			}
			if flush, ok := w.(http.Flusher); ok {
				flush.Flush()
			}
		}
		if e == io.EOF {
			return began, nil
		}
		if e != nil {
			return began, e
		}
	}
}
