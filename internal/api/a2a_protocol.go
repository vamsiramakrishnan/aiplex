package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// A2AGatewayDeps defines narrow dependency callbacks for A2AGatewayHandler so
// A2A protocol endpoints stay strictly separated from ConnectedHandler.
type A2AGatewayDeps struct {
	Store       resources.Store
	Tasks       a2aprotocol.TaskOwnershipStore
	Runtime     *connections.Runtime
	Ledger      *usageledger.Recorder
	Alerts      alerts.EventSink
	PublicURL   string
	Development bool
	HTTPClient  *http.Client

	MaxStreamBytes    int64
	MaxStreamEvents   int
	MaxStreamDuration time.Duration
	TaskTTL           time.Duration
	Now               func() time.Time
	AllowLoopback     func() bool
	IsDraining        func() bool

	AdmitAccessPoint func(w http.ResponseWriter, r *http.Request) (tenant string, ap AccessPoint, call *accessPointCall, ok bool)
	TrustedContext   func(r *http.Request, resource string) (contracts.RequestContext, error)
	SharingCaller    func(r *http.Request, tenant string) (sharing.Caller, error)
	ToolPolicyCaller func(ctx context.Context, tenant string) (toolpolicy.Caller, error)

	RequireExecutionAdmission     func(w http.ResponseWriter, r *http.Request, tenant string) (*http.Request, func(), bool)
	Authorize                     func(r *http.Request, required string) error
	AuthorizeCurrent              func(ctx context.Context, r *http.Request, required string) error
	CompiledAccessPolicies        func(ctx context.Context, tenant string) ([]*accesspolicy.CompiledPolicy, error)
	EvaluateConnectionTrust       func(ctx context.Context, tenant, connID, connDigest string) (trust.Summary, error)
	AuthorizeAgentConnectionShare func(ctx context.Context, caller sharing.Caller, tenant, connID, connDigest string) (bool, error)
	CheckAgentTrustAndRules       func(ctx context.Context, caller sharing.Caller, agentName, connLabel, version, digest string, sum trust.Summary, rawArgs []byte, ap *AccessPoint) (bool, string, string, string)
	EvaluateDirectAgentPolicy     func(ctx context.Context, r *http.Request, tenant, connID, agentName, op, provider string, sum trust.Summary, rawArgs []byte, usage *usageCapture) error

	ListSharedAgents       func(ctx context.Context, tenant string, caller sharing.Caller, ap *AccessPoint, agentRules *toolpolicy.Set) ([]SharedAgentView, error)
	ResolveAgentConnection func(ctx context.Context, tenant, ref string) (cloudagents.Connection, error)
	AgentConnectionRecord  func(ctx context.Context, tenant, connID string) (resources.Record, error)
	ExecuteSharedAgent     func(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, agentID string, rawBody []byte, ap *AccessPoint, call *accessPointCall)

	BeginUsage        func(w http.ResponseWriter, r *http.Request, tenant, plane, resourceID string) (http.ResponseWriter, *http.Request, *usageCapture)
	ExecutionPreparer func(w http.ResponseWriter, r *http.Request, record resources.Record, c cloudagents.Connection) cloudagents.ExecutionPreparer
	Token             func(ctx context.Context, tenant, identityRef string) (string, error)
}

// A2AGatewayHandler serves A2A protocol AgentCard discovery and JSON-RPC 2.0
// agent invocation on /ap/{apid}/.well-known/agent.json and /ap/{apid}/a2a/{agent}.
type A2AGatewayHandler struct {
	deps A2AGatewayDeps
}

// NewA2AGatewayHandlerWithDeps constructs an A2AGatewayHandler directly from
// explicit narrow dependencies (primarily for modular wiring and unit tests).
func NewA2AGatewayHandlerWithDeps(deps A2AGatewayDeps) *A2AGatewayHandler {
	return &A2AGatewayHandler{deps: deps}
}

// NewA2AGatewayHandler constructs a standalone A2AGatewayHandler adapting
// ConnectedHandler's admission, policy, trust, ledger, and execution primitives
// via narrow callbacks without expanding ConnectedHandler's method surface.
func NewA2AGatewayHandler(connected *ConnectedHandler, tasks a2aprotocol.TaskOwnershipStore) *A2AGatewayHandler {
	if connected == nil {
		return &A2AGatewayHandler{
			deps: A2AGatewayDeps{
				Tasks: tasks,
			},
		}
	}
	deps := A2AGatewayDeps{
		Store:             connected.Store,
		Tasks:             tasks,
		Runtime:           connected.Runtime,
		Ledger:            connected.Ledger,
		Alerts:            connected.Alerts,
		PublicURL:         connected.PublicURL,
		Development:       connected.Development,
		MaxStreamBytes:    a2aprotocol.DefaultMaxStreamBytes,
		MaxStreamEvents:   a2aprotocol.DefaultMaxStreamEvents,
		MaxStreamDuration: a2aprotocol.DefaultMaxStreamDuration,
		TaskTTL:           a2aprotocol.DefaultTaskTTL,
		Now:               connected.now,
		AllowLoopback:     connected.allowLoopback,
		IsDraining: func() bool {
			return connected.Drain != nil && connected.Drain.Draining()
		},
		AdmitAccessPoint: func(w http.ResponseWriter, r *http.Request) (string, AccessPoint, *accessPointCall, bool) {
			return connected.accessPointGate(w, r, Error)
		},
		TrustedContext:            connected.trusted,
		SharingCaller:             connected.sharingCaller,
		ToolPolicyCaller:          connected.toolPolicyCaller,
		RequireExecutionAdmission: connected.requireExecutionAdmission,
		Authorize:                 connected.authorize,
		AuthorizeCurrent:          connected.authorizeCurrent,
		CompiledAccessPolicies:    connected.compiledAccessPolicies,
		EvaluateConnectionTrust:   connected.evaluateConnectionTrust,
		CheckAgentTrustAndRules:   connected.checkAgentTrustAndLocalRules,
		EvaluateDirectAgentPolicy: connected.evaluateDirectAgentAccessPolicy,
		ResolveAgentConnection:    connected.accessPointAgentConnection,
		BeginUsage:                connected.beginUsage,
		ExecutionPreparer:         connected.AgentExecutionPreparer,
		ExecuteSharedAgent: func(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, agentID string, rawBody []byte, ap *AccessPoint, call *accessPointCall) {
			connected.executeSharedAgentInvocation(w, r, tenant, caller, agentID, rawBody, ap, call, false)
		},
		ListSharedAgents: func(ctx context.Context, tenant string, caller sharing.Caller, ap *AccessPoint, agentRules *toolpolicy.Set) ([]SharedAgentView, error) {
			return connected.listVisibleAgentViews(ctx, tenant, caller, agentplex.ListFilter{}, "", "", ap, agentRules)
		},
		AuthorizeAgentConnectionShare: func(ctx context.Context, caller sharing.Caller, tenant, connID, connDigest string) (bool, error) {
			return connected.authorizeAgentConnectionShareCaller(ctx, caller, tenant, connID, connDigest, sharing.VerbInvoke)
		},
		AgentConnectionRecord: func(ctx context.Context, tenant, connID string) (resources.Record, error) {
			if connected.Store == nil {
				return resources.Record{}, resources.ErrNotFound
			}
			return connected.Store.Get(ctx, tenant, agentplex.KindAgentConnection, connID)
		},
		Token: func(ctx context.Context, tenant, identityRef string) (string, error) {
			if connected.Runtime == nil {
				return "", errors.New("token resolver unavailable")
			}
			return connected.Runtime.Token(ctx, tenant, identityRef)
		},
	}
	return &A2AGatewayHandler{deps: deps}
}

// SetAlerts sets or replaces the content-free operational alert sink.
func (h *A2AGatewayHandler) SetAlerts(sink alerts.EventSink) {
	if h != nil {
		h.deps.Alerts = sink
	}
}

// MountAP registers A2A discovery and JSON-RPC endpoints inside an /ap/{apid}
// router group.
func (h *A2AGatewayHandler) MountAP(r chi.Router) {
	if h == nil || r == nil {
		return
	}
	r.Get("/.well-known/agent.json", h.GetAgentCard)
	r.Post("/a2a/{agent}", h.HandleA2A)
}

// GetAgentCard serves GET /ap/{apid}/.well-known/agent.json, building a
// caller-filtered, policy-checked, secret-free a2aprotocol.AgentCard across
// admitted access-point agent connections and shared agents.
func (h *A2AGatewayHandler) GetAgentCard(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.deps.AdmitAccessPoint == nil || h.deps.SharingCaller == nil {
		Error(w, r, http.StatusServiceUnavailable, "A2A_UNAVAILABLE", "A2A gateway unavailable")
		return
	}
	if h.deps.IsDraining != nil && h.deps.IsDraining() {
		Error(w, r, http.StatusServiceUnavailable, "DRAINING", "server is draining")
		return
	}
	tenant, ap, call, ok := h.deps.AdmitAccessPoint(w, r)
	if !ok {
		return
	}
	if call != nil {
		r = r.WithContext(withAccessPointCall(r.Context(), call))
	}
	caller, err := h.deps.SharingCaller(r, tenant)
	if err != nil {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return
	}
	compiledPolicies, err := h.compiledPolicies(r.Context(), tenant)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "ACCESS_POLICY_UNAVAILABLE", "access policy could not be evaluated; the request was refused")
		return
	}
	agentRules, err := toolpolicy.CompileCached(ap.AgentRules)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "POLICY_UNAVAILABLE", "agent policy could not be compiled; the request was refused")
		return
	}
	var tpCaller toolpolicy.Caller
	var tpCallerErr error
	if agentRules.Len() > 0 {
		if h.deps.ToolPolicyCaller == nil {
			Error(w, r, http.StatusServiceUnavailable, "POLICY_UNAVAILABLE", "agent policy caller resolver unavailable")
			return
		}
		tpCaller, tpCallerErr = h.deps.ToolPolicyCaller(r.Context(), tenant)
		if tpCallerErr != nil {
			Error(w, r, http.StatusForbidden, "POLICY_DENIED", "caller identity insufficient for agent policy")
			return
		}
	}

	now := h.now()
	skills := make([]a2aprotocol.AgentSkill, 0, len(ap.Agents))
	seenIDs := make(map[string]struct{})

	for _, entry := range ap.Agents {
		if len(skills) >= a2aprotocol.MaxCardSkills {
			break
		}
		if entry.Name == "" || entry.ConnectionRef == "" || h.deps.ResolveAgentConnection == nil {
			continue
		}
		conn, err := h.deps.ResolveAgentConnection(r.Context(), tenant, entry.ConnectionRef)
		if err != nil || conn.ID == "" || conn.TenantID != tenant {
			continue
		}
		digest := h.connectionDigest(r.Context(), tenant, conn)
		if h.deps.AuthorizeAgentConnectionShare != nil {
			allowed, shareErr := h.deps.AuthorizeAgentConnectionShare(r.Context(), caller, tenant, conn.ID, digest)
			if shareErr != nil || !allowed {
				continue
			}
		}
		sum, trustErr := h.evalConnTrust(r.Context(), tenant, conn.ID, digest)
		if trustErr != nil || sum.Quarantined {
			continue
		}
		if ap.MinAgentTrustTier != "" && !trust.MeetTier(sum.Tier, ap.MinAgentTrustTier) {
			continue
		}
		if agentRules.Len() > 0 {
			facts := toolpolicy.Facts{
				ToolName:        entry.Name,
				ToolConnection:  conn.ID,
				Caller:          tpCaller,
				AccessPointID:   ap.ID,
				Time:            now.UTC(),
				AccessPointTags: ap.Labels,
			}
			if agentRules.Hidden(r.Context(), facts) {
				continue
			}
		}
		if len(compiledPolicies) > 0 {
			var tf accesspolicy.TrustFacts
			if ptr := accessPolicyTrustFacts(sum); ptr != nil {
				tf = *ptr
			}
			if !agentVisibleCompiledByAccessPolicy(r.Context(), compiledPolicies, tenant, caller, accesspolicy.AgentFacts{
				ID:       conn.ID,
				Name:     entry.Name,
				TenantID: tenant,
				Protocol: string(conn.Provider),
				Trust:    tf,
			}, &ap, now) {
				continue
			}
		}
		tags := a2aSafeSkillTags([]string{
			"kind:connection",
			"provider:" + string(conn.Provider),
		})
		skills = append(skills, a2aprotocol.AgentSkill{
			ID:          entry.Name,
			Name:        entry.Name,
			Description: fmt.Sprintf("Managed %s agent endpoint", conn.Provider),
			Tags:        tags,
		})
		seenIDs[entry.Name] = struct{}{}
	}

	if h.deps.ListSharedAgents != nil && len(skills) < a2aprotocol.MaxCardSkills {
		views, err := h.deps.ListSharedAgents(r.Context(), tenant, caller, &ap, agentRules)
		if err != nil {
			writeAgentPlexError(w, r, err)
			return
		}
		for _, v := range views {
			if len(skills) >= a2aprotocol.MaxCardSkills {
				break
			}
			if v.SharedAgent == nil || v.ID == "" {
				continue
			}
			if _, exists := seenIDs[v.ID]; exists {
				continue
			}
			name := strings.TrimSpace(v.Name)
			if name == "" {
				name = v.ID
			}
			tags := append([]string{"kind:shared"}, a2aSafeSkillTagMap(v.Tags)...)
			skills = append(skills, a2aprotocol.AgentSkill{
				ID:          v.ID,
				Name:        name,
				Description: v.Description,
				Tags:        a2aSafeSkillTags(tags),
			})
			seenIDs[v.ID] = struct{}{}
		}
	}

	allowLoopback := h.allowLoopback()
	publicURL := h.resolvePublicURL(r, allowLoopback)
	card, err := a2aprotocol.BuildAccessPointCardWith(publicURL, ap.ID, skills, allowLoopback)
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "A2A_CARD_INVALID", "failed to assemble valid AgentCard")
		return
	}
	JSON(w, http.StatusOK, card)
}

// HandleA2A executes POST /ap/{apid}/a2a/{agent} using strict JSON-RPC 2.0
// validation, AP admission, policy/trust evaluation, TaskOwnershipStore
// enforcement, delegated OAuth propagation, bounded SSE streaming validation,
// and UsageLedger PlaneA2A recording.
func (h *A2AGatewayHandler) HandleA2A(w http.ResponseWriter, r *http.Request) {
	w, r, _ = ensureDispatchResponseWriter(w, r)
	if h == nil || h.deps.IsDraining != nil && h.deps.IsDraining() {
		Error(w, r, http.StatusServiceUnavailable, "DRAINING", "server is draining")
		return
	}
	if h.deps.AdmitAccessPoint == nil || h.deps.Tasks == nil || h.deps.SharingCaller == nil || h.deps.TrustedContext == nil {
		Error(w, r, http.StatusServiceUnavailable, "A2A_UNAVAILABLE", "A2A gateway dependencies unavailable")
		return
	}
	tenant, ap, call, ok := h.deps.AdmitAccessPoint(w, r)
	if !ok {
		return
	}
	if call != nil {
		r = r.WithContext(withAccessPointCall(r.Context(), call))
	}
	agentRef := strings.TrimSpace(chi.URLParam(r, "agent"))
	if agentRef == "" {
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "agent identifier is required")
		return
	}
	identity := GetWIFIdentity(r.Context())
	if identity == nil || identity.PrincipalID == "" {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return
	}
	caller, err := h.deps.SharingCaller(r, tenant)
	if err != nil {
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
		return
	}

	rawBody, err := readBoundedBody(r.Body, a2aprotocol.MaxRequestBytes)
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "A2A request exceeds maximum size")
			return
		}
		Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", "unable to read request body")
		return
	}
	rpcReq, err := a2aprotocol.ParseRequest(rawBody)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_A2A_REQUEST", err.Error())
		return
	}

	op, isStream, ok := a2aMethodToOperation(rpcReq.Method)
	if !ok {
		Error(w, r, http.StatusBadRequest, "UNSUPPORTED_A2A_METHOD", "unsupported A2A JSON-RPC method")
		return
	}

	var matchedEntry *AccessPointAgent
	for i := range ap.Agents {
		if ap.Agents[i].Name == agentRef {
			entry := ap.Agents[i]
			matchedEntry = &entry
			break
		}
	}
	if matchedEntry != nil {
		h.handleConnectionA2A(w, r, tenant, identity, caller, ap, *matchedEntry, rpcReq, op, isStream)
		return
	}
	h.handleSharedAgentA2A(w, r, tenant, identity, caller, ap, call, agentRef, rpcReq, op, isStream)
}

func (h *A2AGatewayHandler) handleConnectionA2A(
	w http.ResponseWriter,
	r *http.Request,
	tenant string,
	identity *models.WIFIdentity,
	caller sharing.Caller,
	ap AccessPoint,
	entry AccessPointAgent,
	rpcReq a2aprotocol.Request,
	op string,
	isStream bool,
) {
	if h.deps.ResolveAgentConnection == nil {
		Error(w, r, http.StatusNotFound, "AGENT_NOT_FOUND", "agent not found")
		return
	}
	conn, err := h.deps.ResolveAgentConnection(r.Context(), tenant, entry.ConnectionRef)
	if err != nil {
		Error(w, r, http.StatusNotFound, "AGENT_NOT_FOUND", "agent not found")
		return
	}
	if conn.ID == "" || conn.TenantID != tenant {
		Error(w, r, http.StatusNotFound, "AGENT_NOT_FOUND", "agent not found")
		return
	}
	if conn.Provider != cloudagents.ProviderA2A {
		Error(w, r, http.StatusBadRequest, "INVALID_AGENT_PROVIDER", "A2A endpoint requires an a2a agent connection")
		return
	}

	var usage *usageCapture
	if h.deps.BeginUsage != nil {
		w, r, usage = h.deps.BeginUsage(w, r, tenant, usageledger.PlaneA2A, conn.ID)
		defer usage.finish()
		usage.agent(cloudagents.ProviderA2A, op)
		usage.set(func(rec *usageledger.Record) {
			rec.Plane = usageledger.PlaneA2A
			rec.Provider = string(cloudagents.ProviderA2A)
			rec.ModelID = entry.Name
			rec.ResourceID = conn.ID
		})
	}

	trustedCtx, err := h.deps.TrustedContext(r, conn.ID)
	if err != nil {
		usage.noteClass("identity_error")
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", err.Error())
		return
	}

	if h.deps.RequireExecutionAdmission != nil {
		var release func()
		var okAdm bool
		r, release, okAdm = h.deps.RequireExecutionAdmission(w, r, tenant)
		if !okAdm {
			usage.noteClass("execution_admission_denied")
			h.emitPolicyAlert(r.Context(), tenant, alerts.EventPolicyDenial, "agent-connection", conn.ID, "execution_admission_denied")
			return
		}
		if release != nil {
			defer release()
		}
	}

	reqScope := "a2a:agent:" + conn.ID + ":" + op
	if h.deps.Authorize != nil {
		if authErr := h.deps.Authorize(r, reqScope); authErr != nil {
			usage.noteClass("scope_denied")
			h.emitPolicyAlert(r.Context(), tenant, alerts.EventPolicyDenial, "agent-connection", conn.ID, "scope_denied")
			Error(w, r, http.StatusForbidden, "FORBIDDEN", authErr.Error())
			return
		}
	}

	digest := h.connectionDigest(r.Context(), tenant, conn)
	if h.deps.AuthorizeAgentConnectionShare != nil {
		allowed, shareErr := h.deps.AuthorizeAgentConnectionShare(r.Context(), caller, tenant, conn.ID, digest)
		if shareErr != nil {
			usage.noteClass("share_policy_unavailable")
			Error(w, r, http.StatusServiceUnavailable, "SHARE_POLICY_UNAVAILABLE", "share policy evaluation failed")
			return
		}
		if !allowed {
			usage.noteClass("share_denied")
			h.emitPolicyAlert(r.Context(), tenant, alerts.EventPolicyDenial, "agent-connection", conn.ID, "share_denied")
			Error(w, r, http.StatusForbidden, "SHARE_ACCESS_DENIED", "caller is not permitted to execute this agent")
			return
		}
	}

	sum, err := h.evalConnTrust(r.Context(), tenant, conn.ID, digest)
	if err != nil {
		usage.noteClass("trust_unavailable")
		Error(w, r, http.StatusServiceUnavailable, "TRUST_UNAVAILABLE", "trust evaluation failed")
		return
	}
	r = r.WithContext(withStepUpScope(r.Context()))
	if h.deps.CheckAgentTrustAndRules != nil {
		allowed, ruleID, errClass, msg := h.deps.CheckAgentTrustAndRules(
			r.Context(),
			caller,
			entry.Name,
			conn.ID,
			"",
			digest,
			sum,
			rpcReq.Body,
			&ap,
		)
		if !allowed {
			usage.policyDecision(errClass, ruleID)
			status, code := trustOrAccessPolicyHTTPError(errClass)
			evType := alerts.EventPolicyDenial
			if strings.Contains(errClass, "quarantine") {
				evType = alerts.EventTrustQuarantined
			}
			h.emitPolicyAlert(r.Context(), tenant, evType, "agent-connection", conn.ID, errClass)
			Error(w, r, status, code, msg)
			return
		}
	} else {
		if sum.Quarantined {
			usage.noteClass("trust_quarantined")
			h.emitPolicyAlert(r.Context(), tenant, alerts.EventTrustQuarantined, "agent-connection", conn.ID, "trust_quarantined")
			Error(w, r, http.StatusForbidden, "TRUST_POLICY_DENIED", "agent connection is quarantined by trust policy")
			return
		}
		if ap.MinAgentTrustTier != "" && !trust.MeetTier(sum.Tier, ap.MinAgentTrustTier) {
			usage.noteClass("trust_tier_denied")
			h.emitPolicyAlert(r.Context(), tenant, alerts.EventPolicyDenial, "agent-connection", conn.ID, "trust_tier_denied")
			Error(w, r, http.StatusForbidden, "TRUST_POLICY_DENIED", "agent trust tier is below access-point threshold")
			return
		}
	}

	if h.deps.EvaluateDirectAgentPolicy != nil {
		if polErr := h.deps.EvaluateDirectAgentPolicy(r.Context(), r, tenant, conn.ID, entry.Name, op, string(conn.Provider), sum, rpcReq.Body, usage); polErr != nil {
			h.writeAgentPolicyOrExecutionError(w, r, tenant, "agent-connection", conn.ID, polErr, usage)
			return
		}
	}

	// Enforce TaskOwnershipStore AFTER caller admission/policy (prevents task-ID oracle leaks)
	// and BEFORE credential minting or upstream invocation.
	if !h.enforceTaskOwnership(w, r, tenant, identity.PrincipalID, identity.ActorID, ap.ID, conn.ID, rpcReq, usage) {
		return
	}

	rec := resources.Record{TenantID: tenant, Kind: agentplex.KindAgentConnection, ID: conn.ID}
	if h.deps.AgentConnectionRecord != nil {
		if got, recErr := h.deps.AgentConnectionRecord(r.Context(), tenant, conn.ID); recErr == nil {
			rec = got
		}
	}

	authorizer := cloudagents.AuthorizeFunc(func(actx context.Context, action cloudagents.Action) error {
		if h.deps.AuthorizeCurrent != nil {
			if err := h.deps.AuthorizeCurrent(actx, r, "a2a:agent:"+conn.ID+":"+action.Operation); err != nil {
				return err
			}
		}
		if h.deps.EvaluateDirectAgentPolicy != nil {
			if err := h.deps.EvaluateDirectAgentPolicy(actx, r, tenant, conn.ID, entry.Name, action.Operation, string(conn.Provider), sum, rpcReq.Body, usage); err != nil {
				return err
			}
		}
		return nil
	})

	creds := cloudagents.BearerCredentials{
		Token: func(cctx context.Context) (string, error) {
			if h.deps.Token == nil {
				return "", errors.New("token resolver unavailable")
			}
			dctx := connections.WithDelegatedPrincipal(
				outboundTokenContextWithTenant(cctx, r, tenant),
				tenant,
				identity.PrincipalID,
			)
			return h.deps.Token(dctx, tenant, conn.IdentityRef)
		},
	}

	options := []cloudagents.Option{
		cloudagents.AllowLoopbackHTTP(h.allowLoopback()),
	}
	if h.deps.ExecutionPreparer != nil && usage != nil {
		options = append(options, cloudagents.WithExecutionPreparer(usage.agentPreparer(h.deps.ExecutionPreparer(w, r, rec, conn))))
	} else if h.deps.ExecutionPreparer != nil {
		options = append(options, cloudagents.WithExecutionPreparer(h.deps.ExecutionPreparer(w, r, rec, conn)))
	}

	httpClient := h.httpClient(isStream)
	invoker, err := cloudagents.NewInvoker(conn, authorizer, httpClient, creds, options...)
	if err != nil {
		usage.noteError(err)
		Error(w, r, http.StatusServiceUnavailable, "AGENT_UNAVAILABLE", err.Error())
		return
	}

	accept := "application/json"
	if isStream {
		accept = "text/event-stream"
	}
	dispatchCtx, cancel := context.WithTimeout(
		connections.WithDelegatedPrincipal(outboundTokenContextWithTenant(r.Context(), r, tenant), tenant, identity.PrincipalID),
		h.dispatchTimeout(isStream),
	)
	defer cancel()

	resp, err := invoker.Invoke(dispatchCtx, trustedCtx, cloudagents.Invocation{
		Operation:   op,
		SessionID:   rpcReq.TaskID,
		Payload:     json.RawMessage(rpcReq.Body),
		ContentType: "application/json",
		Accept:      accept,
	})
	if err != nil {
		h.writeAgentPolicyOrExecutionError(w, r, tenant, "agent-connection", conn.ID, err, usage)
		return
	}
	defer resp.Body.Close()
	if upstreamID := resp.Header.Get("X-Request-Id"); upstreamID != "" {
		w.Header().Set(UpstreamRequestIDHeader, upstreamID)
	}

	bodyReader := usage.agentBody(resp.Body)
	if resp.StatusCode >= 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(bodyReader, 64<<10))
		usage.noteClass(fmt.Sprintf("upstream_http_%d", resp.StatusCode))
		status := http.StatusBadGateway
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			status = resp.StatusCode
		}
		Error(w, r, status, "UPSTREAM_A2A_ERROR", fmt.Sprintf("upstream A2A agent returned HTTP %d", resp.StatusCode))
		return
	}

	if isStream {
		maxBytes := h.maxStreamBytes()
		maxEvents := h.maxStreamEvents()
		maxDur := h.maxStreamDuration()
		var buf boundedCaptureBuffer
		buf.limit = maxBytes

		streamErr := a2aprotocol.ValidateTaskStreamContext(dispatchCtx, io.TeeReader(bodyReader, &buf), a2aprotocol.StreamOptions{
			MaxBytes:    maxBytes,
			MaxEvents:   maxEvents,
			MaxDuration: maxDur,
			RequestID:   rpcReq.ID,
			Now:         h.now,
		})
		if streamErr != nil {
			usage.noteError(streamErr)
			if errors.Is(streamErr, a2aprotocol.ErrStreamDurationExceeded) {
				usage.noteClass("a2a_stream_timeout")
				Error(w, r, http.StatusGatewayTimeout, "A2A_STREAM_TIMEOUT", streamErr.Error())
				return
			}
			usage.noteClass("a2a_stream_invalid")
			Error(w, r, http.StatusBadGateway, "A2A_STREAM_INVALID", streamErr.Error())
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(buf.buf.Bytes())
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		return
	}

	respBytes, readErr := readBoundedBody(bodyReader, a2aprotocol.MaxRequestBytes)
	if readErr != nil {
		if errors.Is(readErr, errBodyTooLarge) {
			usage.noteClass("a2a_response_too_large")
			Error(w, r, http.StatusBadGateway, "A2A_RESPONSE_TOO_LARGE", "upstream A2A response exceeds maximum size")
			return
		}
		usage.noteError(readErr)
		Error(w, r, http.StatusBadGateway, "A2A_UPSTREAM_READ_ERROR", "failed reading upstream A2A response")
		return
	}
	if !json.Valid(respBytes) {
		usage.noteClass("a2a_invalid_json")
		Error(w, r, http.StatusBadGateway, "A2A_INVALID_RESPONSE", "upstream A2A response is not valid JSON")
		return
	}
	if rpcReq.TaskID == "" && rpcReq.Method == a2aprotocol.MethodTasksSend {
		if assigned := extractJSONRPCTaskID(respBytes); assigned != "" {
			now := h.now()
			_ = h.deps.Tasks.Bind(r.Context(), a2aprotocol.TaskOwner{
				TaskID:        assigned,
				TenantID:      tenant,
				PrincipalID:   identity.PrincipalID,
				ActorID:       identity.ActorID,
				AccessPointID: ap.ID,
				ConnectionID:  conn.ID,
				CreatedAt:     now,
				ExpiresAt:     now.Add(h.taskTTL()),
			})
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(respBytes)
}

func (h *A2AGatewayHandler) handleSharedAgentA2A(
	w http.ResponseWriter,
	r *http.Request,
	tenant string,
	identity *models.WIFIdentity,
	caller sharing.Caller,
	ap AccessPoint,
	call *accessPointCall,
	agentID string,
	rpcReq a2aprotocol.Request,
	op string,
	isStream bool,
) {
	if h.deps.ListSharedAgents == nil || h.deps.ExecuteSharedAgent == nil {
		Error(w, r, http.StatusNotFound, "AGENT_NOT_FOUND", "agent not found")
		return
	}
	agentRules, err := toolpolicy.CompileCached(ap.AgentRules)
	if err != nil {
		Error(w, r, http.StatusServiceUnavailable, "POLICY_UNAVAILABLE", "agent policy could not be compiled; the request was refused")
		return
	}
	views, err := h.deps.ListSharedAgents(r.Context(), tenant, caller, &ap, agentRules)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	var found *SharedAgentView
	for i := range views {
		if views[i].SharedAgent != nil && views[i].ID == agentID {
			v := views[i]
			found = &v
			break
		}
	}
	if found == nil {
		Error(w, r, http.StatusNotFound, "AGENT_NOT_FOUND", "agent not found")
		return
	}

	if rpcReq.Method == a2aprotocol.MethodTasksGet || rpcReq.Method == a2aprotocol.MethodTasksCancel {
		var usage *usageCapture
		if h.deps.BeginUsage != nil {
			w, r, usage = h.deps.BeginUsage(w, r, tenant, usageledger.PlaneA2A, agentID)
			defer usage.finish()
			usage.agent(cloudagents.ProviderA2A, op)
			usage.set(func(rec *usageledger.Record) {
				rec.Plane = usageledger.PlaneA2A
				rec.Provider = string(cloudagents.ProviderA2A)
				rec.ModelID = agentID
				rec.ResourceID = agentID
			})
		}
		if !h.enforceTaskOwnership(w, r, tenant, identity.PrincipalID, identity.ActorID, ap.ID, agentID, rpcReq, usage) {
			return
		}
		state := "completed"
		if rpcReq.Method == a2aprotocol.MethodTasksCancel {
			state = "canceled"
		}
		respObj := map[string]any{
			"jsonrpc": "2.0",
			"id":      json.RawMessage(rpcReq.ID),
			"result": map[string]any{
				"id": rpcReq.TaskID,
				"status": map[string]any{
					"state": state,
				},
			},
		}
		JSON(w, http.StatusOK, respObj)
		return
	}

	// For tasks/send or tasks/sendSubscribe: bind TaskID first if client supplied one.
	if rpcReq.TaskID != "" {
		now := h.now()
		if err := h.deps.Tasks.Bind(r.Context(), a2aprotocol.TaskOwner{
			TaskID:        rpcReq.TaskID,
			TenantID:      tenant,
			PrincipalID:   identity.PrincipalID,
			ActorID:       identity.ActorID,
			AccessPointID: ap.ID,
			ConnectionID:  agentID,
			CreatedAt:     now,
			ExpiresAt:     now.Add(h.taskTTL()),
		}); err != nil {
			var usage *usageCapture
			if h.deps.BeginUsage != nil {
				w, r, usage = h.deps.BeginUsage(w, r, tenant, usageledger.PlaneA2A, agentID)
				defer usage.finish()
				usage.agent(cloudagents.ProviderA2A, op)
				usage.set(func(rec *usageledger.Record) {
					rec.Plane = usageledger.PlaneA2A
					rec.Provider = string(cloudagents.ProviderA2A)
					rec.ModelID = agentID
					rec.ResourceID = agentID
				})
			}
			h.writeTaskOwnershipError(w, r, tenant, agentID, err, usage)
			return
		}
	}

	sharedPayload := a2aParamsToSharedAgentPayload(rpcReq.Params)
	bufW := newA2ABufferedResponseWriter(a2aprotocol.MaxRequestBytes)
	innerReq := r.Clone(r.Context())
	innerReq.Body = io.NopCloser(bytes.NewReader(sharedPayload))
	innerReq.ContentLength = int64(len(sharedPayload))

	h.deps.ExecuteSharedAgent(bufW, innerReq, tenant, caller, agentID, sharedPayload, &ap, call)
	if bufW.status == 0 {
		bufW.status = http.StatusOK
	}
	if bufW.status >= 400 {
		copyCapturedHeaders(w.Header(), bufW.header)
		w.WriteHeader(bufW.status)
		_, _ = w.Write(bufW.body.Bytes())
		return
	}

	taskID := rpcReq.TaskID
	if taskID == "" {
		taskID = newRandomTaskID()
		now := h.now()
		_ = h.deps.Tasks.Bind(r.Context(), a2aprotocol.TaskOwner{
			TaskID:        taskID,
			TenantID:      tenant,
			PrincipalID:   identity.PrincipalID,
			ActorID:       identity.ActorID,
			AccessPointID: ap.ID,
			ConnectionID:  agentID,
			CreatedAt:     now,
			ExpiresAt:     now.Add(h.taskTTL()),
		})
	}

	var decoded any
	if err := json.Unmarshal(bufW.body.Bytes(), &decoded); err != nil {
		decoded = map[string]any{"raw": bufW.body.String()}
	}
	resultObj := map[string]any{
		"id": taskID,
		"status": map[string]any{
			"state": "completed",
		},
		"final":  true,
		"output": decoded,
	}
	envelope := map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(rpcReq.ID),
		"result":  resultObj,
	}
	if !isStream {
		JSON(w, http.StatusOK, envelope)
		return
	}

	frameJSON, err := json.Marshal(envelope)
	if err != nil {
		Error(w, r, http.StatusInternalServerError, "A2A_ENCODE_ERROR", "failed to encode A2A response")
		return
	}
	ssePayload := append([]byte("data: "), frameJSON...)
	ssePayload = append(ssePayload, '\n', '\n')
	if streamErr := a2aprotocol.ValidateTaskStreamContext(r.Context(), bytes.NewReader(ssePayload), a2aprotocol.StreamOptions{
		MaxBytes:    h.maxStreamBytes(),
		MaxEvents:   h.maxStreamEvents(),
		MaxDuration: h.maxStreamDuration(),
		RequestID:   rpcReq.ID,
		Now:         h.now,
	}); streamErr != nil {
		Error(w, r, http.StatusBadGateway, "A2A_STREAM_INVALID", streamErr.Error())
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(ssePayload)
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
}

func (h *A2AGatewayHandler) enforceTaskOwnership(
	w http.ResponseWriter,
	r *http.Request,
	tenant, principalID, actorID, apID, targetID string,
	rpcReq a2aprotocol.Request,
	usage *usageCapture,
) bool {
	now := h.now()
	switch rpcReq.Method {
	case a2aprotocol.MethodTasksSend, a2aprotocol.MethodTasksSendSubscribe:
		if rpcReq.TaskID == "" {
			return true
		}
		if err := h.TasksBind(r.Context(), a2aprotocol.TaskOwner{
			TaskID:        rpcReq.TaskID,
			TenantID:      tenant,
			PrincipalID:   principalID,
			ActorID:       actorID,
			AccessPointID: apID,
			ConnectionID:  targetID,
			CreatedAt:     now,
			ExpiresAt:     now.Add(h.taskTTL()),
		}); err != nil {
			h.writeTaskOwnershipError(w, r, tenant, targetID, err, usage)
			return false
		}
		return true
	case a2aprotocol.MethodTasksGet, a2aprotocol.MethodTasksCancel:
		if _, err := h.deps.Tasks.VerifyOwner(r.Context(), tenant, principalID, actorID, targetID, rpcReq.TaskID); err != nil {
			h.writeTaskOwnershipError(w, r, tenant, targetID, err, usage)
			return false
		}
		return true
	default:
		Error(w, r, http.StatusBadRequest, "UNSUPPORTED_A2A_METHOD", "unsupported A2A JSON-RPC method")
		return false
	}
}

func (h *A2AGatewayHandler) TasksBind(ctx context.Context, owner a2aprotocol.TaskOwner) error {
	return h.deps.Tasks.Bind(ctx, owner)
}

func (h *A2AGatewayHandler) writeTaskOwnershipError(w http.ResponseWriter, r *http.Request, tenant, targetID string, err error, usage *usageCapture) {
	switch {
	case errors.Is(err, a2aprotocol.ErrTaskForbidden):
		usage.noteClass("task_forbidden")
		h.emitPolicyAlert(r.Context(), tenant, alerts.EventPolicyDenial, "a2a-task", targetID, "task_forbidden")
		Error(w, r, http.StatusForbidden, "TASK_FORBIDDEN", "task belongs to another caller")
	case errors.Is(err, a2aprotocol.ErrTaskNotFound):
		usage.noteClass("task_not_found")
		Error(w, r, http.StatusNotFound, "TASK_NOT_FOUND", "task not found")
	case errors.Is(err, a2aprotocol.ErrTaskExpired):
		usage.noteClass("task_expired")
		Error(w, r, http.StatusGone, "TASK_EXPIRED", "task ownership expired")
	case errors.Is(err, a2aprotocol.ErrTaskStoreFull):
		usage.noteClass("task_store_full")
		Error(w, r, http.StatusServiceUnavailable, "TASK_STORE_FULL", "task ownership capacity reached")
	default:
		usage.noteClass("invalid_task")
		Error(w, r, http.StatusBadRequest, "INVALID_TASK", err.Error())
	}
}

func (h *A2AGatewayHandler) writeAgentPolicyOrExecutionError(
	w http.ResponseWriter,
	r *http.Request,
	tenant, resKind, resID string,
	err error,
	usage *usageCapture,
) {
	usage.noteError(err)
	if writeDelegatedOAuthRequired(w, r, err) {
		usage.uncosted()
		usage.noteClass("delegated_oauth_required")
		return
	}
	var statusErr *execution.StatusError
	if errors.As(err, &statusErr) {
		if statusErr.Status == http.StatusForbidden && statusErr.Code != "APPROVAL_REQUIRED" && statusErr.Code != "ACCESS_POLICY_DENIED" {
			h.emitPolicyAlert(r.Context(), tenant, alerts.EventPolicyDenial, resKind, resID, statusErr.Code)
		}
		writeQuotaFailure(w, r, err)
		return
	}
	if errors.Is(err, sharing.ErrForbidden) || strings.Contains(strings.ToLower(err.Error()), "denied") || strings.Contains(strings.ToLower(err.Error()), "forbidden") {
		usage.noteClass("access_denied")
		h.emitPolicyAlert(r.Context(), tenant, alerts.EventPolicyDenial, resKind, resID, "access_denied")
		Error(w, r, http.StatusForbidden, "FORBIDDEN", err.Error())
		return
	}
	Error(w, r, http.StatusBadGateway, "AGENT_INVOKE_FAILED", err.Error())
}

func (h *A2AGatewayHandler) compiledPolicies(ctx context.Context, tenant string) ([]*accesspolicy.CompiledPolicy, error) {
	if h.deps.CompiledAccessPolicies == nil {
		return nil, nil
	}
	return h.deps.CompiledAccessPolicies(ctx, tenant)
}

func (h *A2AGatewayHandler) evalConnTrust(ctx context.Context, tenant, connID, digest string) (trust.Summary, error) {
	if h.deps.EvaluateConnectionTrust == nil {
		return trust.Summary{Tier: trust.TierUnverified}, nil
	}
	return h.deps.EvaluateConnectionTrust(ctx, tenant, connID, digest)
}

func (h *A2AGatewayHandler) connectionDigest(ctx context.Context, tenant string, conn cloudagents.Connection) string {
	if h.deps.AgentConnectionRecord != nil {
		if rec, err := h.deps.AgentConnectionRecord(ctx, tenant, conn.ID); err == nil && len(rec.Spec) > 0 {
			return agentConnectionDigest(rec.Spec)
		}
	}
	raw, _ := json.Marshal(conn)
	return agentConnectionDigest(raw)
}

func (h *A2AGatewayHandler) emitPolicyAlert(ctx context.Context, tenant, evType, kind, id, reason string) {
	if h.deps.Alerts == nil || tenant == "" || evType == "" {
		return
	}
	_ = h.deps.Alerts.Enqueue(alerts.Event{
		ID:           alerts.NewEventID(),
		Type:         evType,
		Timestamp:    h.now().UTC(),
		TenantID:     tenant,
		Severity:     "warning",
		Title:        fmt.Sprintf("A2A %s", evType),
		Summary:      fmt.Sprintf("A2A request rejected (%s)", reason),
		ResourceKind: kind,
		ResourceID:   id,
		Reason:       reason,
	})
}

func (h *A2AGatewayHandler) now() time.Time {
	if h.deps.Now != nil {
		return h.deps.Now()
	}
	return time.Now()
}

func (h *A2AGatewayHandler) allowLoopback() bool {
	if h.deps.AllowLoopback != nil {
		return h.deps.AllowLoopback()
	}
	return h.deps.Development
}

func (h *A2AGatewayHandler) resolvePublicURL(r *http.Request, allowLoopback bool) string {
	if u := strings.TrimRight(strings.TrimSpace(h.deps.PublicURL), "/"); u != "" {
		return u
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return "https://aiplex.local"
	}
	if allowLoopback && isLoopbackHostPort(host) && r.TLS == nil {
		return "http://" + host
	}
	return "https://" + host
}

func (h *A2AGatewayHandler) httpClient(streaming bool) *http.Client {
	if h.deps.HTTPClient != nil {
		return h.deps.HTTPClient
	}
	if h.deps.Runtime != nil {
		if streaming && h.deps.Runtime.Streaming != nil {
			return telemetry.Client(h.deps.Runtime.Streaming)
		}
		if h.deps.Runtime.HTTP != nil {
			return telemetry.Client(h.deps.Runtime.HTTP)
		}
	}
	return &http.Client{Timeout: 30 * time.Minute}
}

func (h *A2AGatewayHandler) maxStreamBytes() int64 {
	if h.deps.MaxStreamBytes > 0 {
		return h.deps.MaxStreamBytes
	}
	return a2aprotocol.DefaultMaxStreamBytes
}

func (h *A2AGatewayHandler) maxStreamEvents() int {
	if h.deps.MaxStreamEvents > 0 {
		return h.deps.MaxStreamEvents
	}
	return a2aprotocol.DefaultMaxStreamEvents
}

func (h *A2AGatewayHandler) maxStreamDuration() time.Duration {
	if h.deps.MaxStreamDuration > 0 {
		return h.deps.MaxStreamDuration
	}
	return a2aprotocol.DefaultMaxStreamDuration
}

func (h *A2AGatewayHandler) taskTTL() time.Duration {
	if h.deps.TaskTTL > 0 {
		return h.deps.TaskTTL
	}
	return a2aprotocol.DefaultTaskTTL
}

func (h *A2AGatewayHandler) dispatchTimeout(streaming bool) time.Duration {
	if streaming && h.deps.MaxStreamDuration > 0 {
		return h.deps.MaxStreamDuration + 5*time.Second
	}
	return 30 * time.Minute
}

func a2aMethodToOperation(method string) (op string, streaming bool, ok bool) {
	switch method {
	case a2aprotocol.MethodTasksSend:
		return cloudagents.A2AOperationSend, false, true
	case a2aprotocol.MethodTasksSendSubscribe:
		return cloudagents.A2AOperationSendSubscribe, true, true
	case a2aprotocol.MethodTasksGet:
		return cloudagents.A2AOperationGet, false, true
	case a2aprotocol.MethodTasksCancel:
		return cloudagents.A2AOperationCancel, false, true
	default:
		return "", false, false
	}
}

func a2aSafeSkillTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(tags), 8))
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t == "" || len(t) > a2aprotocol.MaxSkillTagBytes {
			continue
		}
		out = append(out, t)
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func a2aSafeSkillTagMap(tags map[string]string) []string {
	if len(tags) == 0 {
		return nil
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+":"+tags[k])
	}
	return out
}

func a2aParamsToSharedAgentPayload(rawParams json.RawMessage) []byte {
	var parsed map[string]any
	if len(bytes.TrimSpace(rawParams)) > 0 {
		if err := json.Unmarshal(rawParams, &parsed); err == nil && parsed != nil {
			if _, hasInput := parsed["input"]; hasInput {
				out, _ := json.Marshal(parsed)
				return out
			}
			var partsText []string
			if msg, ok := parsed["message"].(map[string]any); ok {
				if parts, ok := msg["parts"].([]any); ok {
					for _, p := range parts {
						if pm, ok := p.(map[string]any); ok {
							if txt, ok := pm["text"].(string); ok && txt != "" {
								partsText = append(partsText, txt)
							}
						}
					}
				}
			}
			input := map[string]any{}
			if len(partsText) > 0 {
				input["input"] = strings.Join(partsText, "\n")
			} else if msg, ok := parsed["message"]; ok {
				input["input"] = msg
			} else {
				input["input"] = parsed
			}
			out, _ := json.Marshal(input)
			return out
		}
	}
	return []byte(`{"input":{}}`)
}

func extractJSONRPCTaskID(raw []byte) string {
	var env struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &env) == nil {
		return strings.TrimSpace(env.Result.ID)
	}
	return ""
}

func readBoundedBody(r io.Reader, maxBytes int64) ([]byte, error) {
	if r == nil {
		return nil, errors.New("empty body")
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errBodyTooLarge
	}
	return data, nil
}

func isLoopbackHostPort(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func newRandomTaskID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("task-%d", time.Now().UnixNano())
	}
	return "task-" + hex.EncodeToString(b[:])
}

type boundedCaptureBuffer struct {
	buf   bytes.Buffer
	limit int64
}

func (b *boundedCaptureBuffer) Write(p []byte) (int, error) {
	if b.limit > 0 && int64(b.buf.Len())+int64(len(p)) > b.limit {
		// Let ValidateTaskStreamContext handle exact MaxBytes error without growing unbounded.
		rem := b.limit - int64(b.buf.Len())
		if rem > 0 {
			_, _ = b.buf.Write(p[:rem])
		}
		return len(p), nil
	}
	return b.buf.Write(p)
}

type a2aBufferedResponseWriter struct {
	header http.Header
	body   bytes.Buffer
	status int
	limit  int64
}

func newA2ABufferedResponseWriter(limit int64) *a2aBufferedResponseWriter {
	return &a2aBufferedResponseWriter{
		header: make(http.Header),
		limit:  limit,
	}
}

func (b *a2aBufferedResponseWriter) Header() http.Header { return b.header }

func (b *a2aBufferedResponseWriter) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *a2aBufferedResponseWriter) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	if b.limit > 0 && int64(b.body.Len())+int64(len(p)) > b.limit {
		return 0, errBodyTooLarge
	}
	return b.body.Write(p)
}

func copyCapturedHeaders(dst, src http.Header) {
	for k, vals := range src {
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}
