package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type bufferedResponseWriter struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func newBufferedResponseWriter() *bufferedResponseWriter {
	return &bufferedResponseWriter{header: make(http.Header)}
}

func (b *bufferedResponseWriter) Header() http.Header {
	return b.header
}

func (b *bufferedResponseWriter) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *bufferedResponseWriter) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

func (b *bufferedResponseWriter) statusCode() int {
	if b.status == 0 {
		return http.StatusOK
	}
	return b.status
}

func copyBufferedHeaders(dst, src http.Header) {
	for k, vals := range src {
		dst.Del(k)
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

// SharedAgentView augments agentplex.SharedAgent with its latest spec (when loaded) and trust summary.
type SharedAgentView struct {
	*agentplex.SharedAgent
	Version string               `json:"version,omitempty"`
	Digest  string               `json:"digest,omitempty"`
	Spec    *agentplex.AgentSpec `json:"spec,omitempty"`
	Trust   trust.Summary        `json:"trust"`
}

func newSharedAgentView(ag *agentplex.SharedAgent, spec *agentplex.AgentSpec, sum trust.Summary) SharedAgentView {
	var ver, dig string
	if ag != nil {
		ver = ag.LatestVersion
		dig = ag.LatestDigest
	}
	return SharedAgentView{SharedAgent: ag, Version: ver, Digest: dig, Spec: spec, Trust: sum}
}

// SharedAgentPublishResponse returns updated agent metadata, the published version, and its trust summary.
type SharedAgentPublishResponse struct {
	*agentplex.SharedAgent
	Version          string                        `json:"version,omitempty"`
	Digest           string                        `json:"digest,omitempty"`
	PublishedVersion *agentplex.SharedAgentVersion `json:"published_version"`
	Trust            trust.Summary                 `json:"trust"`
}

// SharedAgentInvokeResponse is the wire payload of a managed SharedAgent invocation.
type SharedAgentInvokeResponse struct {
	RootRequestID        string                      `json:"root_request_id,omitempty"`
	DelegationRunID      string                      `json:"delegation_run_id,omitempty"`
	Children             []agentplex.ChildInvocation `json:"children,omitempty"`
	AgentID              string                      `json:"agent_id"`
	Version              string                      `json:"version"`
	Digest               string                      `json:"digest"`
	RequestID            string                      `json:"request_id"`
	Model                string                      `json:"model,omitempty"`
	DelegateConnectionID string                      `json:"delegate_connection_id,omitempty"`
	SkillDigests         map[string]string           `json:"skill_digests,omitempty"`
	Output               string                      `json:"output"`
	Response             json.RawMessage             `json:"response,omitempty"`
	Trust                trust.Summary               `json:"trust"`
}

func (h *ConnectedHandler) agentTierLookup(tenant string) agentplex.TierLookup {
	return func(ctx context.Context, agentID, digest string) (string, error) {
		ts := h.trustService()
		if ts == nil {
			return trust.TierUnverified, nil
		}
		var owner sharing.Owner
		var prov sharing.Provenance
		if h.Store != nil {
			if rec, err := h.Store.Get(ctx, tenant, agentplex.KindSharedAgent, agentID); err == nil {
				var ag struct {
					Owner      sharing.Owner      `json:"owner"`
					Provenance sharing.Provenance `json:"provenance"`
				}
				_ = json.Unmarshal(rec.Spec, &ag)
				owner = ag.Owner
				prov = ag.Provenance
			}
		}
		sum, err := evaluateTrustWithQuarantineAlert(ctx, h.Store, h.alertSink(), ts, trust.Target{
			TenantID:     tenant,
			Plane:        usageledger.PlaneA2A,
			ResourceID:   agentID,
			TargetDigest: digest,
			Owner:        owner,
			Provenance:   prov,
		})
		if err != nil {
			return "", err
		}
		return sum.Tier, nil
	}
}

func (h *ConnectedHandler) evaluateAgentTrust(ctx context.Context, tenant string, ag *agentplex.SharedAgent, digest string) (trust.Summary, error) {
	if digest == "" && ag != nil {
		digest = ag.LatestDigest
	}
	ts := h.trustService()
	if ts == nil {
		return trust.Summary{Tier: trust.TierUnverified, Digest: digest}, nil
	}
	var owner sharing.Owner
	var prov sharing.Provenance
	var agentID string
	if ag != nil {
		owner = ag.Owner
		prov = ag.Provenance
		agentID = ag.ID
	}
	return evaluateTrustWithQuarantineAlert(ctx, h.Store, h.alertSink(), ts, trust.Target{
		TenantID:     tenant,
		Plane:        usageledger.PlaneA2A,
		ResourceID:   agentID,
		TargetDigest: digest,
		Owner:        owner,
		Provenance:   prov,
	})
}

func (h *ConnectedHandler) evaluateConnectionTrust(ctx context.Context, tenant, connID, connDigest string) (trust.Summary, error) {
	var owner sharing.Owner
	if acl, _, err := h.loadAgentConnectionACL(ctx, tenant, connID); err == nil && acl != nil {
		owner = acl.Owner
	}
	ts := h.trustService()
	if ts == nil {
		return trust.Summary{Tier: trust.TierUnverified, Digest: connDigest}, nil
	}
	return evaluateTrustWithQuarantineAlert(ctx, h.Store, h.alertSink(), ts, trust.Target{
		TenantID:     tenant,
		Plane:        usageledger.PlaneA2A,
		ResourceID:   connID,
		TargetDigest: connDigest,
		Owner:        owner,
	})
}

func writeAgentPlexError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, sharing.ErrUnauthorized):
		Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
	case errors.Is(err, sharing.ErrForbidden), errors.Is(err, agentplex.ErrForbidden):
		if strings.HasSuffix(err.Error(), ": quarantined") || strings.Contains(err.Error(), "is quarantined") {
			Error(w, r, http.StatusForbidden, "TRUST_POLICY_DENIED", err.Error())
			return
		}
		Error(w, r, http.StatusForbidden, "SHARE_ACCESS_DENIED", err.Error())
	case errors.Is(err, agentplex.ErrVersionNotFound):
		Error(w, r, http.StatusNotFound, "AGENT_VERSION_NOT_FOUND", err.Error())
	case errors.Is(err, agentplex.ErrNotFound), errors.Is(err, resources.ErrNotFound), errors.Is(err, trust.ErrNotFound):
		Error(w, r, http.StatusNotFound, "AGENT_NOT_FOUND", "agent not found")
	case errors.Is(err, agentplex.ErrAlreadyExists):
		Error(w, r, http.StatusConflict, "ALREADY_EXISTS", err.Error())
	case errors.Is(err, agentplex.ErrVersionImmutable):
		Error(w, r, http.StatusConflict, "VERSION_IMMUTABLE", err.Error())
	case errors.Is(err, agentplex.ErrConflict), errors.Is(err, resources.ErrConflict):
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", err.Error())
	case errors.Is(err, agentplex.ErrCycle):
		Error(w, r, http.StatusBadRequest, "SUBAGENT_CYCLE", err.Error())
	case errors.Is(err, agentplex.ErrInvalid),
		errors.Is(err, sharing.ErrInvalidOwner),
		errors.Is(err, sharing.ErrInvalidGrant),
		errors.Is(err, sharing.ErrInvalidVisibility),
		errors.Is(err, trust.ErrInvalid):
		Error(w, r, http.StatusBadRequest, "INVALID_AGENT", err.Error())
	default:
		Error(w, r, http.StatusInternalServerError, "INTERNAL", "shared agent operation failed")
	}
}

// UpdateAgentConnectionShares serves PUT /api/v1/a2a/connections/{id}/shares (RouteOperator).
func (h *ConnectedHandler) UpdateAgentConnectionShares(w http.ResponseWriter, r *http.Request) {
	if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin, models.RoleDeployer) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "operator role required to configure agent connection sharing")
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	if caller.CallerKind == sharing.CallerAgent {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "agent callers cannot configure agent connection sharing")
		return
	}
	connID := idParam(r)
	connRec, err := h.Store.Get(r.Context(), tenant, "agent-connection", connID)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	var req updateSharesRequest
	if err := decodeControlJSON(r, h.maxControlBodyBytes(), &req); err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeAgentPlexError(w, r, err)
		return
	}
	expectedRev, explicitCAS, revErr := resolveCASRevision(r, req.Revision, req.ExpectedRevision)
	if revErr != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", revErr.Error())
		return
	}
	existingACL, existingRev, loadErr := h.loadAgentConnectionACL(r.Context(), tenant, connID)
	if loadErr != nil && !errors.Is(loadErr, resources.ErrNotFound) {
		writeAgentPlexError(w, r, loadErr)
		return
	}
	if explicitCAS && expectedRev != existingRev {
		Error(w, r, http.StatusConflict, "REVISION_CONFLICT", "agent connection sharing revision changed")
		return
	}
	if !explicitCAS {
		expectedRev = existingRev
	}
	originalOwner := sharing.Owner{PrincipalID: caller.PrincipalID}
	if existingACL != nil {
		originalOwner = existingACL.Owner
	}
	owner := originalOwner
	if req.Owner != nil {
		if existingACL != nil && !caller.IsAdmin && caller.PrincipalID != existingACL.Owner.PrincipalID {
			writeAgentPlexError(w, r, fmt.Errorf("%w: only the current human owner or an admin may transfer ownership", agentplex.ErrForbidden))
			return
		}
		validatedOwner, oErr := sharing.ValidateOwnerForCaller(caller, *req.Owner)
		if oErr != nil {
			writeAgentPlexError(w, r, oErr)
			return
		}
		owner = validatedOwner
	}
	now := h.now()
	grants := make([]sharing.Grant, len(req.Grants))
	for i, g := range req.Grants {
		cp := g.Clone()
		if cp.ID == "" {
			cp.ID = sharing.NewGrantID()
		}
		if cp.GrantedBy == "" {
			cp.GrantedBy = caller.PrincipalID
		}
		if cp.GrantedAt.IsZero() {
			cp.GrantedAt = now
		}
		grants[i] = cp
	}
	grants = sharing.QualifyGrantsForCaller(caller, grants)
	if err := sharing.ValidateGrantsForCaller(caller, originalOwner, grants); err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	vis, err := sharing.NormalizeVisibility(req.Visibility, len(grants) > 0)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	acl := AgentConnectionACL{
		ConnectionID: connID,
		TenantID:     tenant,
		Owner:        owner,
		Visibility:   vis,
		Grants:       grants,
	}
	raw, err := json.Marshal(acl)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	saved, err := h.Store.Put(r.Context(), resources.Record{
		TenantID: tenant,
		Kind:     KindAgentConnectionACL,
		ID:       connID,
		Spec:     raw,
	}, expectedRev)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	connDigest := agentConnectionDigest(connRec.Spec)
	sum, err := h.evaluateConnectionTrust(r.Context(), tenant, connID, connDigest)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	w.Header().Set("ETag", fmt.Sprintf("%q", strconv.FormatUint(saved.Revision, 10)))
	JSON(w, http.StatusOK, map[string]any{
		"connection_id": acl.ConnectionID,
		"tenant_id":     acl.TenantID,
		"owner":         acl.Owner,
		"visibility":    acl.Visibility,
		"grants":        acl.Grants,
		"revision":      saved.Revision,
		"trust":         sum,
	})
}

func (h *ConnectedHandler) canInspectAgentConnection(r *http.Request, tenant, connID, connDigest string, conn cloudagents.Connection) bool {
	if privilegedOrDevelopment(r, h.Development, models.RoleAdmin, models.RoleDeployer) {
		return true
	}
	if h.authorize(r, "a2a:agent:"+connID+":invoke") == nil {
		return true
	}
	for _, op := range agentConnectionOperations(conn) {
		if h.authorize(r, "a2a:agent:"+connID+":"+op) == nil {
			return true
		}
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		return false
	}
	if ok, err := h.authorizeAgentConnectionShareCaller(r.Context(), caller, tenant, connID, connDigest, sharing.VerbRead); err == nil && ok {
		return true
	}
	if ok, err := h.authorizeAgentConnectionShareCaller(r.Context(), caller, tenant, connID, connDigest, sharing.VerbInvoke); err == nil && ok {
		return true
	}
	return false
}

// GetAgentConnectionTrust serves GET /api/v1/a2a/connections/{id}/trust (RouteAuthenticated).
func (h *ConnectedHandler) GetAgentConnectionTrust(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	connID := idParam(r)
	connRec, err := h.Store.Get(r.Context(), tenant, "agent-connection", connID)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	var conn cloudagents.Connection
	if err := json.Unmarshal(connRec.Spec, &conn); err != nil {
		Error(w, r, http.StatusServiceUnavailable, "AGENT_UNAVAILABLE", "agent connection is invalid")
		return
	}
	connDigest := agentConnectionDigest(connRec.Spec)
	if !h.canInspectAgentConnection(r, tenant, connID, connDigest, conn) {
		Error(w, r, http.StatusForbidden, "SHARE_ACCESS_DENIED", "caller is not authorized to inspect this agent connection")
		return
	}
	sum, err := h.evaluateConnectionTrust(r.Context(), tenant, connID, connDigest)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, sum)
}

func parseAgentListFilter(r *http.Request) (agentplex.ListFilter, string, string, error) {
	skFilter, createdByKind, minTrustTier, err := parseSkillListFilter(r)
	if err != nil {
		return agentplex.ListFilter{}, "", "", err
	}
	return agentplex.ListFilter{
		OwnerPrincipalID: skFilter.OwnerPrincipalID,
		OwnerGroup:       skFilter.OwnerGroup,
		Visibility:       skFilter.Visibility,
		Tags:             skFilter.Tags,
		Query:            skFilter.Query,
	}, createdByKind, minTrustTier, nil
}

func (h *ConnectedHandler) listVisibleAgentViews(
	ctx context.Context,
	tenant string,
	caller sharing.Caller,
	filter agentplex.ListFilter,
	createdByKind string,
	minTrustTier string,
	ap *AccessPoint,
	agentRules *toolpolicy.Set,
) ([]SharedAgentView, error) {
	svc := h.agentPlexService()
	if svc == nil {
		return []SharedAgentView{}, nil
	}
	tierFn := h.agentTierLookup(tenant)
	items, err := svc.ListVisible(ctx, caller, filter, tierFn)
	if err != nil {
		return nil, err
	}
	compiledPolicies, pErr := h.compiledAccessPolicies(ctx, tenant)
	if pErr != nil {
		return nil, pErr
	}
	out := make([]SharedAgentView, 0, len(items))
	pCaller := policyCallerFromSharing(caller)
	now := h.now()
	for _, ag := range items {
		if createdByKind != "" && ag.Provenance.CreatedByCallerKind != createdByKind {
			continue
		}
		var readable []agentplex.VersionSummary
		var chosen *agentplex.VersionSummary
		var chosenSum trust.Summary
		for _, vs := range ag.Versions {
			sum, err := h.evaluateAgentTrust(ctx, tenant, ag, vs.Digest)
			if err != nil {
				return nil, err
			}
			if !svc.CanReadVersion(caller, ag, vs.Version, vs.Digest, sum.Tier) {
				continue
			}
			readable = append(readable, vs)
			if minTrustTier != "" && !trust.MeetTier(sum.Tier, minTrustTier) {
				continue
			}
			if ap != nil {
				if sum.Quarantined || sum.Tier == trust.TierQuarantined {
					continue
				}
				if ap.MinAgentTrustTier != "" && !trust.MeetTier(sum.Tier, ap.MinAgentTrustTier) {
					continue
				}
				if agentRules.Len() > 0 {
					tf := sum.ToolPolicyFacts()
					facts := toolpolicy.Facts{
						ToolName:        ag.ID,
						ToolConnection:  "agentplex",
						Caller:          pCaller,
						AccessPointID:   ap.ID,
						AccessPointTags: ap.Labels,
						Time:            now,
						Trust:           &tf,
					}
					if agentRules.Hidden(ctx, facts) {
						continue
					}
				}
			}
			if !agentVisibleCompiledByAccessPolicy(ctx, compiledPolicies, tenant, caller, accesspolicy.AgentFacts{
				ID:         ag.ID,
				Name:       ag.Name,
				Owner:      ag.Owner.PrincipalID,
				TenantID:   tenant,
				Visibility: string(ag.Visibility),
				Protocol:   "agentplex",
				Trust:      *accessPolicyTrustFacts(sum),
			}, ap, now) {
				continue
			}
			vsCopy := vs
			chosen = &vsCopy
			chosenSum = sum
		}
		if chosen == nil || len(readable) == 0 {
			continue
		}
		viewAg := ag.Clone()
		viewAg.Versions = readable
		viewAg.LatestVersion = chosen.Version
		viewAg.LatestDigest = chosen.Digest
		out = append(out, newSharedAgentView(viewAg, nil, chosenSum))
	}
	return out, nil
}

// ListSharedAgents serves GET /api/v1/a2a/shared.
func (h *ConnectedHandler) ListSharedAgents(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	filter, createdByKind, minTrustTier, err := parseAgentListFilter(r)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_FILTER", err.Error())
		return
	}
	views, err := h.listVisibleAgentViews(r.Context(), tenant, caller, filter, createdByKind, minTrustTier, nil, nil)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"shared_agents": views})
}

type createSharedAgentEnvelope struct {
	ID                   string                `json:"id,omitempty"`
	Version              string                `json:"version,omitempty"`
	Notes                string                `json:"notes,omitempty"`
	Owner                sharing.Owner         `json:"owner,omitempty"`
	Visibility           sharing.Visibility    `json:"visibility,omitempty"`
	Grants               []sharing.Grant       `json:"grants,omitempty"`
	Spec                 json.RawMessage       `json:"spec,omitempty"`
	Name                 string                `json:"name,omitempty"`
	Description          string                `json:"description,omitempty"`
	Instructions         string                `json:"instructions,omitempty"`
	Model                string                `json:"model,omitempty"`
	AccessPointID        string                `json:"access_point_id,omitempty"`
	DelegateConnectionID string                `json:"delegate_connection_id,omitempty"`
	Delegation           *agentplex.Delegation `json:"delegation,omitempty"`
	SkillRefs            []agentplex.SkillPin  `json:"skill_refs,omitempty"`
	ToolRefs             []string              `json:"tool_refs,omitempty"`
	SubagentRefs         []string              `json:"subagent_refs,omitempty"`
	MaxTokens            int                   `json:"max_tokens,omitempty"`
	Temperature          *float64              `json:"temperature,omitempty"`
	InputSchema          map[string]any        `json:"input_schema,omitempty"`
	OutputSchema         map[string]any        `json:"output_schema,omitempty"`
	Tags                 map[string]string     `json:"tags,omitempty"`
	Revision             *uint64               `json:"revision,omitempty"`
	ExpectedRevision     *uint64               `json:"expected_revision,omitempty"`
}

func extractAgentSpecFromEnvelope(env createSharedAgentEnvelope) (agentplex.AgentSpec, error) {
	if len(bytes.TrimSpace(env.Spec)) > 0 && string(bytes.TrimSpace(env.Spec)) != "null" {
		spec, err := agentplex.DecodeAgentSpec(env.Spec)
		if err != nil {
			return agentplex.AgentSpec{}, err
		}
		if strings.TrimSpace(spec.Name) == "" && strings.TrimSpace(env.Name) != "" {
			spec.Name = strings.TrimSpace(env.Name)
		}
		if strings.TrimSpace(spec.Description) == "" && strings.TrimSpace(env.Description) != "" {
			spec.Description = strings.TrimSpace(env.Description)
		}
		if strings.TrimSpace(spec.AccessPointID) == "" && strings.TrimSpace(env.AccessPointID) != "" {
			spec.AccessPointID = strings.TrimSpace(env.AccessPointID)
		}
		if len(spec.Tags) == 0 && len(env.Tags) > 0 {
			spec.Tags = env.Tags
		}
		return spec, nil
	}
	return agentplex.AgentSpec{
		Name:                 env.Name,
		Description:          env.Description,
		Instructions:         env.Instructions,
		Model:                env.Model,
		AccessPointID:        env.AccessPointID,
		DelegateConnectionID: env.DelegateConnectionID,
		Delegation:           env.Delegation,
		SkillRefs:            env.SkillRefs,
		ToolRefs:             env.ToolRefs,
		SubagentRefs:         env.SubagentRefs,
		MaxTokens:            env.MaxTokens,
		Temperature:          env.Temperature,
		InputSchema:          env.InputSchema,
		OutputSchema:         env.OutputSchema,
		Tags:                 env.Tags,
	}, nil
}

func (h *ConnectedHandler) createSharedAgentForCaller(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, defaultAccessPointID string) {
	svc := h.agentPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "agent registry unavailable")
		return
	}
	var env createSharedAgentEnvelope
	if err := decodeControlJSON(r, h.maxControlBodyBytes(), &env); err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeAgentPlexError(w, r, fmt.Errorf("%w: %v", agentplex.ErrInvalid, err))
		return
	}
	spec, err := extractAgentSpecFromEnvelope(env)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	id := strings.TrimSpace(env.ID)
	if id == "" && agentplex.ValidSlug(strings.TrimSpace(spec.Name)) {
		id = strings.TrimSpace(spec.Name)
	}
	if id == "shared" || id == "connections" || id == "invocations" {
		Error(w, r, http.StatusBadRequest, "INVALID_AGENT", fmt.Sprintf("agent id %q is reserved", id))
		return
	}
	if spec.AccessPointID == "" && defaultAccessPointID != "" && spec.DelegateConnectionID == "" {
		spec.AccessPointID = defaultAccessPointID
	}
	ag, ver, err := svc.Create(r.Context(), caller, agentplex.CreateInput{
		ID:         id,
		Version:    env.Version,
		Notes:      env.Notes,
		Spec:       spec,
		Owner:      env.Owner,
		Visibility: env.Visibility,
		Grants:     env.Grants,
	}, h.agentTierLookup(tenant))
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	sum, err := h.evaluateAgentTrust(r.Context(), tenant, ag, ver.Digest)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	specCopy := ver.Spec.Clone()
	w.Header().Set("ETag", fmt.Sprintf("%q", strconv.FormatUint(ag.Revision, 10)))
	JSON(w, http.StatusCreated, newSharedAgentView(ag, &specCopy, sum))
}

// CreateSharedAgent serves POST /api/v1/a2a/shared.
func (h *ConnectedHandler) CreateSharedAgent(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	h.createSharedAgentForCaller(w, r, tenant, caller, "")
}

func (h *ConnectedHandler) loadSharedAgentSpecByVersion(ctx context.Context, tenant, agentID, version, digest string) *agentplex.AgentSpec {
	if h == nil || h.Store == nil || agentID == "" || version == "" {
		return nil
	}
	var (
		rec resources.Record
		err error
	)
	if digest != "" {
		rec, err = h.Store.Get(ctx, tenant, agentplex.KindSharedAgentVersion, agentID+"@"+version+"@"+digest)
		if errors.Is(err, resources.ErrNotFound) {
			rec, err = h.Store.Get(ctx, tenant, agentplex.KindSharedAgentVersion, agentID+"@"+version)
		}
	} else {
		rec, err = h.Store.Get(ctx, tenant, agentplex.KindSharedAgentVersion, agentID+"@"+version)
	}
	if err != nil {
		return nil
	}
	var ver agentplex.SharedAgentVersion
	if err := json.Unmarshal(rec.Spec, &ver); err != nil {
		return nil
	}
	if digest != "" && ver.Digest != digest {
		return nil
	}
	cp := ver.Spec.Clone()
	return &cp
}

func (h *ConnectedHandler) loadLatestSharedAgentSpec(ctx context.Context, tenant string, ag *agentplex.SharedAgent) *agentplex.AgentSpec {
	if ag == nil {
		return nil
	}
	return h.loadSharedAgentSpecByVersion(ctx, tenant, ag.ID, ag.LatestVersion, ag.LatestDigest)
}

func (h *ConnectedHandler) getSharedAgentForCaller(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, id string) {
	svc := h.agentPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "agent registry unavailable")
		return
	}
	tierFn := h.agentTierLookup(tenant)
	ag, err := svc.Get(r.Context(), caller, id, tierFn)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	viewAg := ag.Clone()
	var readable []agentplex.VersionSummary
	var topSum trust.Summary
	for _, vs := range ag.Versions {
		sum, tErr := h.evaluateAgentTrust(r.Context(), tenant, ag, vs.Digest)
		if tErr != nil {
			writeAgentPlexError(w, r, tErr)
			return
		}
		if svc.CanReadVersion(caller, ag, vs.Version, vs.Digest, sum.Tier) {
			readable = append(readable, vs)
			topSum = sum
		}
	}
	if len(readable) == 0 {
		writeAgentPlexError(w, r, agentplex.ErrForbidden)
		return
	}
	top := readable[len(readable)-1]
	viewAg.Versions = readable
	viewAg.LatestVersion = top.Version
	viewAg.LatestDigest = top.Digest
	spec := h.loadSharedAgentSpecByVersion(r.Context(), tenant, ag.ID, top.Version, top.Digest)
	if spec != nil {
		if spec.Name != "" {
			viewAg.Name = spec.Name
		}
		viewAg.Description = spec.Description
	}
	w.Header().Set("ETag", fmt.Sprintf("%q", strconv.FormatUint(ag.Revision, 10)))
	JSON(w, http.StatusOK, newSharedAgentView(viewAg, spec, topSum))
}

// GetSharedAgent serves GET /api/v1/a2a/shared/{id}.
func (h *ConnectedHandler) GetSharedAgent(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	h.getSharedAgentForCaller(w, r, tenant, caller, idParam(r))
}

func (h *ConnectedHandler) publishSharedAgentVersionForCaller(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, id, defaultAccessPointID string) {
	svc := h.agentPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "agent registry unavailable")
		return
	}
	var env createSharedAgentEnvelope
	if err := decodeControlJSON(r, h.maxControlBodyBytes(), &env); err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeAgentPlexError(w, r, fmt.Errorf("%w: %v", agentplex.ErrInvalid, err))
		return
	}
	if bodyID := strings.TrimSpace(env.ID); bodyID != "" && bodyID != id {
		Error(w, r, http.StatusBadRequest, "INVALID_AGENT", fmt.Sprintf("agent id %q in body does not match path %q", bodyID, id))
		return
	}
	spec, err := extractAgentSpecFromEnvelope(env)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	if spec.AccessPointID == "" && defaultAccessPointID != "" && spec.DelegateConnectionID == "" {
		spec.AccessPointID = defaultAccessPointID
	}
	expectedRev, _, revErr := resolveCASRevision(r, env.Revision, env.ExpectedRevision)
	if revErr != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", revErr.Error())
		return
	}
	existedBefore := false
	if existing, gErr := svc.Get(r.Context(), caller, id, h.agentTierLookup(tenant)); gErr == nil && env.Version != "" {
		for _, vs := range existing.Versions {
			if vs.Version == env.Version {
				existedBefore = true
				break
			}
		}
	}
	ag, ver, err := svc.PublishVersion(r.Context(), caller, id, agentplex.PublishVersionInput{
		Version:          env.Version,
		Notes:            env.Notes,
		Spec:             spec,
		ExpectedRevision: expectedRev,
	}, h.agentTierLookup(tenant))
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	sum, err := h.evaluateAgentTrust(r.Context(), tenant, ag, ver.Digest)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	status := http.StatusCreated
	if existedBefore {
		status = http.StatusOK
	}
	w.Header().Set("ETag", fmt.Sprintf("%q", strconv.FormatUint(ag.Revision, 10)))
	JSON(w, status, SharedAgentPublishResponse{
		SharedAgent:      ag,
		Version:          ver.Version,
		Digest:           ver.Digest,
		PublishedVersion: ver,
		Trust:            sum,
	})
}

// PublishSharedAgentVersion serves POST /api/v1/a2a/shared/{id}/versions.
func (h *ConnectedHandler) PublishSharedAgentVersion(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	h.publishSharedAgentVersionForCaller(w, r, tenant, caller, idParam(r), "")
}

func (h *ConnectedHandler) updateSharedAgentSharesForCaller(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, id string) {
	svc := h.agentPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "agent registry unavailable")
		return
	}
	var req updateSharesRequest
	if err := decodeControlJSON(r, h.maxControlBodyBytes(), &req); err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeAgentPlexError(w, r, fmt.Errorf("%w: %v", agentplex.ErrInvalid, err))
		return
	}
	expectedRev, explicitCAS, revErr := resolveCASRevision(r, req.Revision, req.ExpectedRevision)
	if revErr != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_REVISION", revErr.Error())
		return
	}
	if !explicitCAS {
		rec, err := h.Store.Get(r.Context(), tenant, agentplex.KindSharedAgent, id)
		if err != nil {
			writeAgentPlexError(w, r, err)
			return
		}
		expectedRev = rec.Revision
	}
	ag, err := svc.UpdateSharing(r.Context(), caller, id, expectedRev, req.Visibility, req.Grants, req.Owner, h.agentTierLookup(tenant))
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	sum, err := h.evaluateAgentTrust(r.Context(), tenant, ag, ag.LatestDigest)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	spec := h.loadLatestSharedAgentSpec(r.Context(), tenant, ag)
	w.Header().Set("ETag", fmt.Sprintf("%q", strconv.FormatUint(ag.Revision, 10)))
	JSON(w, http.StatusOK, newSharedAgentView(ag, spec, sum))
}

// UpdateSharedAgentShares serves PUT /api/v1/a2a/shared/{id}/shares.
func (h *ConnectedHandler) UpdateSharedAgentShares(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	h.updateSharedAgentSharesForCaller(w, r, tenant, caller, idParam(r))
}

func resolveAgentForkVersions(src *agentplex.SharedAgent, req forkResourceRequest) (sourceVer, initialVer string) {
	sourceVer = strings.TrimSpace(req.SourceVersion)
	initialVer = strings.TrimSpace(req.InitialVersion)
	ver := strings.TrimSpace(req.Version)
	if ver == "" {
		return sourceVer, initialVer
	}
	if sourceVer != "" {
		if initialVer == "" {
			initialVer = ver
		}
		return sourceVer, initialVer
	}
	if strings.HasPrefix(ver, "sha256:") || ver == "latest" {
		return ver, initialVer
	}
	if src != nil {
		for _, vs := range src.Versions {
			if vs.Version == ver {
				if initialVer == "" {
					initialVer = ver
				}
				return ver, initialVer
			}
		}
	}
	if initialVer == "" {
		initialVer = ver
	}
	return sourceVer, initialVer
}

func (h *ConnectedHandler) forkSharedAgentForCaller(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, sourceID string) {
	svc := h.agentPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "agent registry unavailable")
		return
	}
	var req forkResourceRequest
	if err := decodeControlJSON(r, h.maxControlBodyBytes(), &req); err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeAgentPlexError(w, r, fmt.Errorf("%w: %v", agentplex.ErrInvalid, err))
		return
	}
	newID := strings.TrimSpace(req.NewID)
	if newID == "shared" || newID == "connections" || newID == "invocations" {
		Error(w, r, http.StatusBadRequest, "INVALID_AGENT", fmt.Sprintf("agent id %q is reserved", newID))
		return
	}
	src, _ := svc.Get(r.Context(), caller, sourceID, h.agentTierLookup(tenant))
	srcVer, initVer := resolveAgentForkVersions(src, req)
	ag, ver, err := svc.Fork(r.Context(), caller, sourceID, agentplex.ForkInput{
		NewID:          newID,
		NewName:        req.NewName,
		Description:    req.Description,
		SourceVersion:  srcVer,
		InitialVersion: initVer,
		Owner:          req.Owner,
		Visibility:     req.Visibility,
		Grants:         req.Grants,
	}, h.agentTierLookup(tenant))
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	sum, err := h.evaluateAgentTrust(r.Context(), tenant, ag, ver.Digest)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	specCopy := ver.Spec.Clone()
	w.Header().Set("ETag", fmt.Sprintf("%q", strconv.FormatUint(ag.Revision, 10)))
	JSON(w, http.StatusCreated, newSharedAgentView(ag, &specCopy, sum))
}

// ForkSharedAgent serves POST /api/v1/a2a/shared/{id}/fork.
func (h *ConnectedHandler) ForkSharedAgent(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	h.forkSharedAgentForCaller(w, r, tenant, caller, idParam(r))
}

func resolveAgentTargetDigest(ag *agentplex.SharedAgent, versionParam, digestParam string) (string, error) {
	versionParam = strings.TrimSpace(versionParam)
	digestParam = strings.TrimSpace(digestParam)
	if digestParam != "" {
		if !sharing.ValidDigest(digestParam) {
			return "", fmt.Errorf("%w: invalid sha256 digest", agentplex.ErrInvalid)
		}
		if versionParam != "" {
			for _, vs := range ag.Versions {
				if vs.Version == versionParam {
					if vs.Digest != digestParam {
						return "", fmt.Errorf("%w: version %q does not match digest %s", agentplex.ErrInvalid, versionParam, digestParam)
					}
					return digestParam, nil
				}
			}
			return "", agentplex.ErrVersionNotFound
		}
		for _, vs := range ag.Versions {
			if vs.Digest == digestParam {
				return digestParam, nil
			}
		}
		return "", agentplex.ErrVersionNotFound
	}
	if versionParam == "" || versionParam == "latest" {
		return ag.LatestDigest, nil
	}
	if strings.HasPrefix(versionParam, "sha256:") {
		return resolveAgentTargetDigest(ag, "", versionParam)
	}
	for _, vs := range ag.Versions {
		if vs.Version == versionParam {
			return vs.Digest, nil
		}
	}
	return "", agentplex.ErrVersionNotFound
}

func (h *ConnectedHandler) getSharedAgentTrustForCaller(w http.ResponseWriter, r *http.Request, tenant string, caller sharing.Caller, id string) {
	svc := h.agentPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "agent registry unavailable")
		return
	}
	ag, err := svc.Get(r.Context(), caller, id, h.agentTierLookup(tenant))
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	verQuery := strings.TrimSpace(r.URL.Query().Get("version"))
	digQuery := strings.TrimSpace(r.URL.Query().Get("digest"))
	if (verQuery == "" || verQuery == "latest") && digQuery == "" {
		var chosenSum trust.Summary
		found := false
		for _, vs := range ag.Versions {
			sum, tErr := h.evaluateAgentTrust(r.Context(), tenant, ag, vs.Digest)
			if tErr != nil {
				writeAgentPlexError(w, r, tErr)
				return
			}
			if svc.CanReadVersion(caller, ag, vs.Version, vs.Digest, sum.Tier) {
				chosenSum = sum
				found = true
			}
		}
		if !found {
			writeAgentPlexError(w, r, agentplex.ErrForbidden)
			return
		}
		JSON(w, http.StatusOK, chosenSum)
		return
	}
	if digQuery != "" && !sharing.ValidDigest(digQuery) {
		writeAgentPlexError(w, r, fmt.Errorf("%w: invalid sha256 digest", agentplex.ErrInvalid))
		return
	}
	if strings.HasPrefix(verQuery, "sha256:") {
		if !sharing.ValidDigest(verQuery) {
			writeAgentPlexError(w, r, fmt.Errorf("%w: invalid sha256 digest", agentplex.ErrInvalid))
			return
		}
		if digQuery != "" && digQuery != verQuery {
			writeAgentPlexError(w, r, fmt.Errorf("%w: version %q does not match digest %s", agentplex.ErrInvalid, verQuery, digQuery))
			return
		}
		digQuery = verQuery
		verQuery = ""
	}
	if verQuery != "" {
		for _, vs := range ag.Versions {
			if vs.Version == verQuery {
				sum, tErr := h.evaluateAgentTrust(r.Context(), tenant, ag, vs.Digest)
				if tErr != nil {
					writeAgentPlexError(w, r, tErr)
					return
				}
				if !svc.CanReadVersion(caller, ag, vs.Version, vs.Digest, sum.Tier) {
					writeAgentPlexError(w, r, agentplex.ErrForbidden)
					return
				}
				if digQuery != "" && vs.Digest != digQuery {
					writeAgentPlexError(w, r, fmt.Errorf("%w: version %q does not match digest %s", agentplex.ErrInvalid, verQuery, digQuery))
					return
				}
				JSON(w, http.StatusOK, sum)
				return
			}
		}
		writeAgentPlexError(w, r, agentplex.ErrVersionNotFound)
		return
	}
	sum, err := h.evaluateAgentTrust(r.Context(), tenant, ag, digQuery)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	matchedAny := false
	for _, vs := range ag.Versions {
		if vs.Digest == digQuery {
			matchedAny = true
			if svc.CanReadVersion(caller, ag, vs.Version, vs.Digest, sum.Tier) {
				JSON(w, http.StatusOK, sum)
				return
			}
		}
	}
	if matchedAny {
		writeAgentPlexError(w, r, agentplex.ErrForbidden)
		return
	}
	writeAgentPlexError(w, r, agentplex.ErrVersionNotFound)
}

// GetSharedAgentTrust serves GET /api/v1/a2a/shared/{id}/trust.
func (h *ConnectedHandler) GetSharedAgentTrust(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	h.getSharedAgentTrustForCaller(w, r, tenant, caller, idParam(r))
}

func (h *ConnectedHandler) loadAgentRecordForGovernance(ctx context.Context, tenant, id string) (*agentplex.SharedAgent, error) {
	if h == nil || h.Store == nil {
		return nil, agentplex.ErrNotFound
	}
	rec, err := h.Store.Get(ctx, tenant, agentplex.KindSharedAgent, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, agentplex.ErrNotFound
		}
		return nil, err
	}
	var ag agentplex.SharedAgent
	if err := json.Unmarshal(rec.Spec, &ag); err != nil || ag.TenantID != tenant || ag.ID != id {
		return nil, agentplex.ErrInvalid
	}
	ag.Revision = rec.Revision
	return &ag, nil
}

// AttestSharedAgent serves POST /api/v1/a2a/shared/{id}/attest (RouteAdmin).
func (h *ConnectedHandler) AttestSharedAgent(w http.ResponseWriter, r *http.Request) {
	if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "administrator role required to attest shared agent versions")
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	if caller.CallerKind == sharing.CallerAgent {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "agent callers cannot attest shared agent versions")
		return
	}
	caller.IsAdmin = true
	req, err := decodeOptionalGovernanceJSON(r, h.maxControlBodyBytes())
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeAgentPlexError(w, r, err)
		return
	}
	ag, err := h.loadAgentRecordForGovernance(r.Context(), tenant, idParam(r))
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	verParam := req.Version
	if verParam == "" {
		verParam = r.URL.Query().Get("version")
	}
	digParam := req.Digest
	if digParam == "" {
		digParam = r.URL.Query().Get("digest")
	}
	targetDigest, err := resolveAgentTargetDigest(ag, verParam, digParam)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	ts := h.trustService()
	if ts == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "trust service unavailable")
		return
	}
	att, err := ts.Attest(r.Context(), caller, usageledger.PlaneA2A, ag.ID, targetDigest, req.Notes)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	sum, err := h.evaluateAgentTrust(r.Context(), tenant, ag, targetDigest)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"attestation": att, "trust": sum})
}

// RevokeSharedAgentAttestation serves DELETE /api/v1/a2a/shared/{id}/attest (RouteAdmin).
func (h *ConnectedHandler) RevokeSharedAgentAttestation(w http.ResponseWriter, r *http.Request) {
	if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "administrator role required to revoke shared agent attestations")
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	if caller.CallerKind == sharing.CallerAgent {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "agent callers cannot revoke shared agent attestations")
		return
	}
	caller.IsAdmin = true
	req, err := decodeOptionalGovernanceJSON(r, h.maxControlBodyBytes())
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeAgentPlexError(w, r, err)
		return
	}
	ag, err := h.loadAgentRecordForGovernance(r.Context(), tenant, idParam(r))
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	verParam := req.Version
	if verParam == "" {
		verParam = r.URL.Query().Get("version")
	}
	digParam := req.Digest
	if digParam == "" {
		digParam = r.URL.Query().Get("digest")
	}
	targetDigest, err := resolveAgentTargetDigest(ag, verParam, digParam)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	ts := h.trustService()
	if ts == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "trust service unavailable")
		return
	}
	if err := ts.RevokeAttestation(r.Context(), caller, usageledger.PlaneA2A, ag.ID, targetDigest); err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	sum, err := h.evaluateAgentTrust(r.Context(), tenant, ag, targetDigest)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"revoked": true, "digest": targetDigest, "trust": sum})
}

// QuarantineSharedAgent serves POST /api/v1/a2a/shared/{id}/quarantine (RouteOperator).
func (h *ConnectedHandler) QuarantineSharedAgent(w http.ResponseWriter, r *http.Request) {
	if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin, models.RoleDeployer) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "operator role required to quarantine shared agents")
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	if caller.CallerKind == sharing.CallerAgent {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "agent callers cannot quarantine shared agents")
		return
	}
	opCaller := caller
	opCaller.IsAdmin = true
	req, err := decodeOptionalGovernanceJSON(r, h.maxControlBodyBytes())
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeAgentPlexError(w, r, err)
		return
	}
	ag, err := h.loadAgentRecordForGovernance(r.Context(), tenant, idParam(r))
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	var targetDigest string
	if !req.AllVersions && r.URL.Query().Get("all_versions") != "true" {
		verParam := req.Version
		if verParam == "" {
			verParam = r.URL.Query().Get("version")
		}
		digParam := req.Digest
		if digParam == "" {
			digParam = r.URL.Query().Get("digest")
		}
		targetDigest, err = resolveAgentTargetDigest(ag, verParam, digParam)
		if err != nil {
			writeAgentPlexError(w, r, err)
			return
		}
	}
	ts := h.trustService()
	if ts == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "trust service unavailable")
		return
	}
	reason := req.Reason
	if reason == "" {
		reason = req.Notes
	}
	wasQuarantined := isTrustRecordQuarantined(r.Context(), h.Store, tenant, usageledger.PlaneA2A, ag.ID, targetDigest)
	q, err := ts.Quarantine(r.Context(), opCaller, usageledger.PlaneA2A, ag.ID, targetDigest, reason)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	if q.Active && !wasQuarantined {
		emitTrustQuarantinedAlert(h.alertSink(), tenant, usageledger.PlaneA2A, ag.ID, q.Digest, q.Reason)
	}
	evalDigest := targetDigest
	if evalDigest == "" {
		evalDigest = ag.LatestDigest
	}
	sum, err := h.evaluateAgentTrust(r.Context(), tenant, ag, evalDigest)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"quarantine": q, "trust": sum})
}

// ClearSharedAgentQuarantine serves DELETE /api/v1/a2a/shared/{id}/quarantine (RouteOperator).
func (h *ConnectedHandler) ClearSharedAgentQuarantine(w http.ResponseWriter, r *http.Request) {
	if !privilegedOrDevelopment(r, h.Development, models.RoleAdmin, models.RoleDeployer) {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "operator role required to clear shared agent quarantine")
		return
	}
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	if caller.CallerKind == sharing.CallerAgent {
		Error(w, r, http.StatusForbidden, "FORBIDDEN", "agent callers cannot clear shared agent quarantine")
		return
	}
	opCaller := caller
	opCaller.IsAdmin = true
	req, err := decodeOptionalGovernanceJSON(r, h.maxControlBodyBytes())
	if err != nil {
		if errors.Is(err, errBodyTooLarge) {
			Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
			return
		}
		writeAgentPlexError(w, r, err)
		return
	}
	ag, err := h.loadAgentRecordForGovernance(r.Context(), tenant, idParam(r))
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	var targetDigest string
	if !req.AllVersions && r.URL.Query().Get("all_versions") != "true" {
		verParam := req.Version
		if verParam == "" {
			verParam = r.URL.Query().Get("version")
		}
		digParam := req.Digest
		if digParam == "" {
			digParam = r.URL.Query().Get("digest")
		}
		targetDigest, err = resolveAgentTargetDigest(ag, verParam, digParam)
		if err != nil {
			writeAgentPlexError(w, r, err)
			return
		}
	}
	ts := h.trustService()
	if ts == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "trust service unavailable")
		return
	}
	reason := req.Reason
	if reason == "" {
		reason = req.Notes
	}
	q, err := ts.ClearQuarantine(r.Context(), opCaller, usageledger.PlaneA2A, ag.ID, targetDigest, reason)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	evalDigest := targetDigest
	if evalDigest == "" {
		evalDigest = ag.LatestDigest
	}
	sum, err := h.evaluateAgentTrust(r.Context(), tenant, ag, evalDigest)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, map[string]any{"quarantine": q, "trust": sum})
}

func sharedAgentAccessPolicyFacts(shared *agentplex.SharedAgent, sum trust.Summary) accesspolicy.AgentFacts {
	name := shared.Name
	if name == "" {
		name = shared.ID
	}
	return accesspolicy.AgentFacts{
		ID:         shared.ID,
		Name:       name,
		Owner:      shared.Owner.PrincipalID,
		TenantID:   shared.TenantID,
		Visibility: string(shared.Visibility),
		Protocol:   "agentplex",
		Trust:      *accessPolicyTrustFacts(sum),
	}
}

func (h *ConnectedHandler) checkAgentTrustAndLocalRules(
	ctx context.Context,
	caller sharing.Caller,
	agentName string,
	connLabel string,
	version string,
	digest string,
	sum trust.Summary,
	rawArgs []byte,
	ap *AccessPoint,
) (allowed bool, ruleID, errClass, message string) {
	if sum.Quarantined || sum.Tier == trust.TierQuarantined {
		reason := sum.QuarantineReason
		if reason == "" {
			reason = "quarantined"
		}
		return false, "quarantine", toolpolicy.ClassDenied, fmt.Sprintf("agent %q (%s) is quarantined: %s", agentName, digest, reason)
	}
	if ap != nil && ap.MinAgentTrustTier != "" && !trust.MeetTier(sum.Tier, ap.MinAgentTrustTier) {
		return false, "min_agent_trust_tier", toolpolicy.ClassDenied, fmt.Sprintf(
			"agent %q has earned trust tier %q (%d deduplicated uses, %d non-owner principals); access point requires at least %q",
			agentName, sum.Tier, sum.DeduplicatedUses, sum.DistinctNonOwnerPrincipals, ap.MinAgentTrustTier,
		)
	}
	if ap != nil && len(ap.AgentRules) > 0 {
		set, err := toolpolicy.CompileCached(ap.AgentRules)
		if err != nil {
			return false, "", toolpolicy.ClassError, "access point agent policy rules could not be evaluated; the request was refused"
		}
		var args map[string]any
		if len(bytes.TrimSpace(rawArgs)) == 0 {
			args = map[string]any{}
		} else {
			if err = validateCanonicalAgentInvocationJSON(rawArgs); err != nil {
				telemetry.Metrics().RecordToolPolicy(ctx, "error")
				return false, "", toolpolicy.ClassError, "access point agent policy rules rejected non-canonical or ambiguous invocation fields"
			}
			args, err = toolpolicy.ParseArgs(rawArgs)
			if err != nil {
				telemetry.Metrics().RecordToolPolicy(ctx, "error")
				return false, "", toolpolicy.ClassError, "access point agent policy rules could not inspect the invocation body; the request was refused"
			}
		}
		tf := sum.ToolPolicyFacts()
		facts := toolpolicy.Facts{
			ToolName:        agentName,
			ToolConnection:  connLabel,
			HasArgs:         true,
			Args:            args,
			Caller:          policyCallerFromSharing(caller),
			AccessPointID:   ap.ID,
			AccessPointTags: ap.Labels,
			Time:            h.now(),
			Trust:           &tf,
		}
		dec := set.Evaluate(ctx, facts)
		telemetry.Metrics().RecordToolPolicy(ctx, decisionLabel(dec))
		if !dec.Allowed {
			msg := dec.Message
			if msg == "" {
				msg = fmt.Sprintf("agent %q (version %q, tier %q, %d deduplicated uses) denied by access point agent policy", agentName, version, sum.Tier, sum.DeduplicatedUses)
			}
			return false, dec.RuleID, dec.Class, msg
		}
	}
	return true, "", "", ""
}

func (h *ConnectedHandler) checkAgentTrustAndRules(
	ctx context.Context,
	caller sharing.Caller,
	agentName string,
	connLabel string,
	version string,
	digest string,
	sum trust.Summary,
	rawArgs []byte,
	ap *AccessPoint,
) (allowed bool, ruleID, errClass, message string) {
	if ok, ruleID, errClass, msg := h.checkAgentTrustAndLocalRules(ctx, caller, agentName, connLabel, version, digest, sum, rawArgs, ap); !ok {
		return false, ruleID, errClass, msg
	}
	agentID := agentName
	proto := ""
	if connLabel == "agentplex" {
		proto = "agentplex"
	} else if connLabel != "" {
		agentID = connLabel
	}
	if ok, ruleID, errClass, msg := h.evaluateAgentAccessPolicy(ctx, caller.TenantID, caller, accesspolicy.AgentFacts{
		ID:       agentID,
		Name:     agentName,
		TenantID: caller.TenantID,
		Protocol: proto,
		Trust:    *accessPolicyTrustFacts(sum),
	}, rawArgs, ap); !ok {
		return false, ruleID, errClass, msg
	}
	return true, "", "", ""
}

var canonicalInvocationFieldList = []string{
	"operation",
	"session_id",
	"payload",
	"content_type",
	"accept",
	"qualifier",
	"watermark",
	"input",
	"prompt",
	"messages",
	"access_point_id",
	"version",
	"digest",
}

const maxAgentInvocationJSONDepth = 64

// validateCanonicalAgentInvocationJSON ensures raw (when non-empty) is a single
// JSON object with no trailing data, no duplicate object keys at any nesting
// depth, and strictly canonical lowercase spellings for all top-level agent
// invocation fields matched case-insensitively by encoding/json.
func validateCanonicalAgentInvocationJSON(raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invocation body must be valid JSON")
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return fmt.Errorf("invocation body must be a JSON object")
	}
	if err := validateCanonicalJSONObject(dec, true, 1); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("invocation body must contain a single JSON object")
	}
	return nil
}

func validateCanonicalJSONObject(dec *json.Decoder, topLevel bool, depth int) error {
	if depth > maxAgentInvocationJSONDepth {
		return fmt.Errorf("invocation JSON exceeds maximum nesting depth")
	}
	seenExact := make(map[string]bool)
	var seenCanonical map[string]bool
	if topLevel {
		seenCanonical = make(map[string]bool, len(canonicalInvocationFieldList))
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("invocation body must be valid JSON")
		}
		key, ok := keyTok.(string)
		if !ok {
			return fmt.Errorf("invalid JSON object key")
		}
		if seenExact[key] {
			return fmt.Errorf("duplicate JSON key %q is not allowed", key)
		}
		seenExact[key] = true
		if topLevel {
			for _, canon := range canonicalInvocationFieldList {
				if strings.EqualFold(key, canon) {
					if key != canon {
						return fmt.Errorf("non-canonical invocation field %q; use %q", key, canon)
					}
					if seenCanonical[canon] {
						return fmt.Errorf("duplicate invocation field %q is not allowed", canon)
					}
					seenCanonical[canon] = true
					break
				}
			}
		}
		if err := validateCanonicalJSONValue(dec, depth); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invocation body must be valid JSON")
	}
	if d, ok := endTok.(json.Delim); !ok || d != '}' {
		return fmt.Errorf("invocation body must be valid JSON")
	}
	return nil
}

func validateCanonicalJSONValue(dec *json.Decoder, depth int) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("invocation body must be valid JSON")
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		return validateCanonicalJSONObject(dec, false, depth+1)
	case '[':
		if depth+1 > maxAgentInvocationJSONDepth {
			return fmt.Errorf("invocation JSON exceeds maximum nesting depth")
		}
		for dec.More() {
			if err := validateCanonicalJSONValue(dec, depth+1); err != nil {
				return err
			}
		}
		endTok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("invocation body must be valid JSON")
		}
		if d, ok := endTok.(json.Delim); !ok || d != ']' {
			return fmt.Errorf("invocation body must be valid JSON")
		}
		return nil
	default:
		return fmt.Errorf("invocation body must be valid JSON")
	}
}

type sharedAgentInvokePayload struct {
	Input         string           `json:"input,omitempty"`
	Prompt        string           `json:"prompt,omitempty"`
	Messages      []map[string]any `json:"messages,omitempty"`
	Operation     string           `json:"operation,omitempty"`
	Payload       json.RawMessage  `json:"payload,omitempty"`
	SessionID     string           `json:"session_id,omitempty"`
	AccessPointID string           `json:"access_point_id,omitempty"`
	Version       string           `json:"version,omitempty"`
	Digest        string           `json:"digest,omitempty"`
}

func extractSkillMarkdown(sk *skillsplex.Skill, ver *skillsplex.SkillVersion) string {
	for _, f := range ver.Files {
		if f.Path == "SKILL.md" {
			return fmt.Sprintf("<skill id=%q version=%q digest=%q>\n%s\n</skill>", sk.ID, ver.Version, ver.Digest, strings.TrimSpace(f.Content))
		}
	}
	return ""
}

func composeSystemPrompt(base string, skillSections []string) string {
	var parts []string
	if strings.TrimSpace(base) != "" {
		parts = append(parts, strings.TrimSpace(base))
	}
	parts = append(parts, skillSections...)
	return strings.Join(parts, "\n\n")
}

func extractUserMessages(in sharedAgentInvokePayload) ([]map[string]any, error) {
	if len(in.Messages) > 0 {
		out := make([]map[string]any, 0, len(in.Messages))
		for _, m := range in.Messages {
			var role string
			seenRoleKey := false
			cp := make(map[string]any, len(m)+1)
			for k, v := range m {
				if strings.EqualFold(k, "role") {
					if k != "role" || seenRoleKey {
						return nil, fmt.Errorf("message role field must use canonical lowercase key \"role\"")
					}
					s, ok := v.(string)
					if !ok {
						return nil, fmt.Errorf("message role must be a string")
					}
					role = strings.TrimSpace(s)
					seenRoleKey = true
					continue
				}
				if strings.EqualFold(k, "type") {
					if k != "type" {
						return nil, fmt.Errorf("message type field must use canonical lowercase key \"type\"")
					}
					s, ok := v.(string)
					if !ok || (strings.TrimSpace(s) != "" && strings.TrimSpace(s) != "message") {
						return nil, fmt.Errorf("unsupported message item type; only \"message\" is permitted")
					}
					if strings.TrimSpace(s) == "message" {
						cp["type"] = "message"
					}
					continue
				}
				cp[k] = v
			}
			if role == "" {
				role = "user"
			}
			switch {
			case strings.EqualFold(role, "user"):
				cp["role"] = "user"
			case strings.EqualFold(role, "assistant"):
				cp["role"] = "assistant"
			default:
				return nil, fmt.Errorf("unsupported message role %q; only \"user\" and \"assistant\" are permitted", role)
			}
			out = append(out, cp)
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	text := strings.TrimSpace(in.Input)
	if text == "" {
		text = strings.TrimSpace(in.Prompt)
	}
	if text == "" && len(bytes.TrimSpace(in.Payload)) > 0 && string(bytes.TrimSpace(in.Payload)) != "null" {
		var s string
		if json.Unmarshal(in.Payload, &s) == nil && strings.TrimSpace(s) != "" {
			text = strings.TrimSpace(s)
		} else {
			text = string(bytes.TrimSpace(in.Payload))
		}
	}
	if text == "" {
		return nil, fmt.Errorf("shared agent invocation requires non-empty input or messages")
	}
	return []map[string]any{{"role": "user", "content": text}}, nil
}

func extractModelOutputText(protocol string, raw []byte) string {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return strings.TrimSpace(string(raw))
	}
	switch protocol {
	case WireAnthropic:
		if content, ok := doc["content"].([]any); ok {
			var parts []string
			for _, item := range content {
				if m, ok := item.(map[string]any); ok {
					if t, ok := m["text"].(string); ok && t != "" {
						parts = append(parts, t)
					}
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n")
			}
		}
	case WireGenAI:
		if cands, ok := doc["candidates"].([]any); ok && len(cands) > 0 {
			if c0, ok := cands[0].(map[string]any); ok {
				if content, ok := c0["content"].(map[string]any); ok {
					if parts, ok := content["parts"].([]any); ok {
						var texts []string
						for _, p := range parts {
							if pm, ok := p.(map[string]any); ok {
								if t, ok := pm["text"].(string); ok && t != "" {
									texts = append(texts, t)
								}
							}
						}
						if len(texts) > 0 {
							return strings.Join(texts, "\n")
						}
					}
				}
			}
		}
	case WireOpenAIResponses:
		if ot, ok := doc["output_text"].(string); ok && ot != "" {
			return ot
		}
		if outArr, ok := doc["output"].([]any); ok {
			var texts []string
			for _, item := range outArr {
				if im, ok := item.(map[string]any); ok {
					if content, ok := im["content"].([]any); ok {
						for _, c := range content {
							if cm, ok := c.(map[string]any); ok {
								if t, ok := cm["text"].(string); ok && t != "" {
									texts = append(texts, t)
								}
							}
						}
					}
				}
			}
			if len(texts) > 0 {
				return strings.Join(texts, "\n")
			}
		}
	default:
		if choices, ok := doc["choices"].([]any); ok && len(choices) > 0 {
			if c0, ok := choices[0].(map[string]any); ok {
				if msg, ok := c0["message"].(map[string]any); ok {
					if content, ok := msg["content"].(string); ok {
						return content
					}
				}
			}
		}
	}
	if out, ok := doc["output"].(string); ok && out != "" {
		return out
	}
	if txt, ok := doc["text"].(string); ok && txt != "" {
		return txt
	}
	return ""
}

func (h *ConnectedHandler) resolveModelExecutionAccessPoint(
	r *http.Request,
	tenant string,
	ap *AccessPoint,
	call *accessPointCall,
	requestedAPID string,
	modelName string,
) (AccessPoint, *accessPointCall, int, string, string, bool) {
	if ap != nil && call != nil {
		return *ap, call, 0, "", "", true
	}
	identity := GetWIFIdentity(r.Context())
	targetID := strings.TrimSpace(requestedAPID)
	if targetID == "" && h.Store != nil {
		// Look for a unique access point in tenant that exposes modelName and admits caller.
		if recs, err := h.Store.List(r.Context(), tenant, AccessPointKind); err == nil {
			for _, rec := range recs {
				candAP, vErr := h.validateAccessPoint(r.Context(), tenant, rec.ID, rec.Spec)
				if vErr != nil {
					continue
				}
				hasModel := false
				for _, m := range candAP.Models {
					if m.Name == modelName {
						hasModel = true
						break
					}
				}
				if !hasModel {
					continue
				}
				if identity != nil && identity.PrincipalID != "" {
					if resolved, cErr := h.resolveAccessPointCaller(r.Context(), tenant, identity); cErr == nil && candAP.admits(identity, resolved) {
						targetID = candAP.ID
						break
					}
				} else if h.Development {
					targetID = candAP.ID
					break
				}
			}
		}
	}
	if targetID == "" {
		return AccessPoint{}, nil, http.StatusBadRequest, "ACCESS_POINT_REQUIRED", "invoke through /ap/{apid}/agents/{agent}/invoke or configure spec.access_point_id", false
	}
	rec, loadedAP, err := h.loadAccessPointRecord(r.Context(), tenant, targetID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return AccessPoint{}, nil, http.StatusNotFound, "ACCESS_POINT_NOT_FOUND", fmt.Sprintf("access point %q not found", targetID), false
		}
		return AccessPoint{}, nil, http.StatusServiceUnavailable, "ACCESS_POINT_UNAVAILABLE", "access point configuration is unavailable", false
	}
	var resolvedCaller accessPointCaller
	if identity != nil && identity.PrincipalID != "" {
		resolvedCaller, err = h.resolveAccessPointCaller(r.Context(), tenant, identity)
		if err != nil {
			return AccessPoint{}, nil, http.StatusServiceUnavailable, "CALLER_UNAVAILABLE", "caller resolution is unavailable", false
		}
		if !loadedAP.admits(identity, resolvedCaller) {
			return AccessPoint{}, nil, http.StatusForbidden, "CALLER_NOT_ALLOWED", "caller is not admitted by access point " + targetID, false
		}
	} else if h.Development {
		resolvedCaller = accessPointCaller{Kind: CallerUser}
	} else {
		return AccessPoint{}, nil, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required", false
	}
	validatedAP, err := h.validateAccessPoint(r.Context(), tenant, targetID, rec.Spec)
	if err != nil {
		return AccessPoint{}, nil, http.StatusServiceUnavailable, "ACCESS_POINT_UNAVAILABLE", "access point references are unavailable", false
	}
	builtCall := &accessPointCall{
		ID:         targetID,
		CallerKind: resolvedCaller.Kind,
		ClientID:   resolvedCaller.ClientID,
		Revision:   rec.Revision,
		QoS:        validatedAP.QoS != nil,
		Project:    validatedAP.Project,
		labels:     validatedAP.Labels,
		Tags:       h.Tags.requestTagsForIdentity(r, tenant, validatedAP.Labels, identity),
	}
	if validatedAP.QoS != nil {
		builtCall.Weight = validatedAP.QoS.Weight
	}
	return validatedAP, builtCall, 0, "", "", true
}

func (h *ConnectedHandler) buildInProcessModelRequest(
	baseReq *http.Request,
	childCtx context.Context,
	tenant string,
	targetAP AccessPoint,
	spec agentplex.AgentSpec,
	systemPrompt string,
	userMessages []map[string]any,
) (wireProtocol string, req *http.Request, status int, code, msg string, ok bool) {
	var entry *AccessPointModel
	for i := range targetAP.Models {
		if targetAP.Models[i].Name == spec.Model {
			entry = &targetAP.Models[i]
			break
		}
	}
	if entry == nil {
		return "", nil, http.StatusNotFound, "MODEL_NOT_FOUND", fmt.Sprintf("model %q is not available through access point %q", spec.Model, targetAP.ID), false
	}
	conn, err := h.accessPointSurface(childCtx, tenant, entry.primary().SurfaceRef)
	if err != nil {
		return "", nil, http.StatusServiceUnavailable, "SURFACE_UNAVAILABLE", "model surface is unavailable", false
	}

	var localPath string
	var payload map[string]any

	switch conn.Surface.Protocol {
	case clientplex.Messages:
		wireProtocol = WireAnthropic
		localPath = "/v1/messages"
		maxTok := spec.MaxTokens
		if maxTok <= 0 {
			maxTok = 1024
		}
		payload = map[string]any{
			"model":      spec.Model,
			"max_tokens": maxTok,
			"messages":   userMessages,
		}
		if systemPrompt != "" {
			payload["system"] = systemPrompt
		}
		if spec.Temperature != nil {
			payload["temperature"] = *spec.Temperature
		}
	case clientplex.GenAI, modelapi.ProtocolBusinessAICode:
		wireProtocol = WireGenAI
		localPath = "/v1beta/models/" + spec.Model + ":generateContent"
		contents := make([]map[string]any, 0, len(userMessages))
		for _, m := range userMessages {
			role, _ := m["role"].(string)
			if role == "assistant" {
				role = "model"
			} else {
				role = "user"
			}
			text, _ := m["content"].(string)
			contents = append(contents, map[string]any{
				"role":  role,
				"parts": []map[string]any{{"text": text}},
			})
		}
		payload = map[string]any{"contents": contents}
		if systemPrompt != "" {
			payload["systemInstruction"] = map[string]any{
				"parts": []map[string]any{{"text": systemPrompt}},
			}
		}
		genCfg := map[string]any{}
		if spec.MaxTokens > 0 {
			genCfg["maxOutputTokens"] = spec.MaxTokens
		}
		if spec.Temperature != nil {
			genCfg["temperature"] = *spec.Temperature
		}
		if len(genCfg) > 0 {
			payload["generationConfig"] = genCfg
		}
	case clientplex.Responses:
		wireProtocol = WireOpenAIResponses
		localPath = "/v1/responses"
		payload = map[string]any{
			"model": spec.Model,
			"input": userMessages,
		}
		if systemPrompt != "" {
			payload["instructions"] = systemPrompt
		}
		if spec.MaxTokens > 0 {
			payload["max_output_tokens"] = spec.MaxTokens
		}
		if spec.Temperature != nil {
			payload["temperature"] = *spec.Temperature
		}
	default:
		wireProtocol = WireOpenAIChat
		localPath = "/v1/chat/completions"
		msgs := make([]map[string]any, 0, len(userMessages)+1)
		if systemPrompt != "" {
			msgs = append(msgs, map[string]any{"role": "system", "content": systemPrompt})
		}
		msgs = append(msgs, userMessages...)
		payload = map[string]any{
			"model":    spec.Model,
			"messages": msgs,
		}
		if spec.MaxTokens > 0 {
			payload["max_tokens"] = spec.MaxTokens
		}
		if spec.Temperature != nil {
			payload["temperature"] = *spec.Temperature
		}
	}

	rawBody, err := json.Marshal(payload)
	if err != nil {
		return "", nil, http.StatusInternalServerError, "INTERNAL", "failed to encode model request", false
	}

	route := chi.NewRouteContext()
	route.URLParams.Add("apid", targetAP.ID)
	if wireProtocol == WireGenAI {
		route.URLParams.Add("target", spec.Model+":generateContent")
	}
	ctxWithRoute := context.WithValue(childCtx, chi.RouteCtxKey, route)
	cloned := baseReq.Clone(ctxWithRoute)
	copiedURL := *baseReq.URL
	cloned.URL = &copiedURL
	cloned.Method = http.MethodPost
	cloned.URL.Path = "/ap/" + targetAP.ID + localPath
	cloned.URL.RawPath = ""
	cloned.URL.RawQuery = ""
	cloned.RequestURI = ""
	cloned.Body = readCloser(rawBody)
	cloned.ContentLength = int64(len(rawBody))
	cloned.Header = baseReq.Header.Clone()
	cloned.Header.Set("Content-Type", "application/json")
	cloned.Header.Del("Content-Length")
	if wireProtocol == WireAnthropic && cloned.Header.Get("anthropic-version") == "" {
		cloned.Header.Set("anthropic-version", "2023-06-01")
	}
	return wireProtocol, cloned, 0, "", "", true
}

func (h *ConnectedHandler) executeSharedAgentInvocation(
	w http.ResponseWriter,
	r *http.Request,
	tenant string,
	caller sharing.Caller,
	agentID string,
	rawBody []byte,
	ap *AccessPoint,
	call *accessPointCall,
	notFoundAsAccessPoint bool,
) {
	svc := h.agentPlexService()
	if svc == nil {
		Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "agent registry unavailable")
		return
	}

	if err := validateCanonicalAgentInvocationJSON(rawBody); err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_INVOCATION", err.Error())
		return
	}
	var inPayload sharedAgentInvokePayload
	var nativeInv cloudagents.Invocation
	if len(bytes.TrimSpace(rawBody)) > 0 {
		if err := json.NewDecoder(bytes.NewReader(rawBody)).Decode(&inPayload); err != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_INVOCATION", "invocation body must be valid JSON")
			return
		}
		if err := json.NewDecoder(bytes.NewReader(rawBody)).Decode(&nativeInv); err != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_INVOCATION", "invocation body must be valid JSON")
			return
		}
	}

	versionParam := strings.TrimSpace(r.URL.Query().Get("version"))
	if versionParam == "" {
		versionParam = strings.TrimSpace(inPayload.Version)
	}
	digestParam := strings.TrimSpace(r.URL.Query().Get("digest"))
	if digestParam == "" {
		digestParam = strings.TrimSpace(inPayload.Digest)
	}
	if digestParam != "" && !sharing.ValidDigest(digestParam) {
		Error(w, r, http.StatusBadRequest, "INVALID_AGENT", "invalid sha256 digest parameter")
		return
	}
	selector := versionParam
	if selector == "" && digestParam != "" {
		selector = digestParam
	}

	shared, ver, err := svc.ResolveForInvoke(r.Context(), caller, agentID, selector, h.agentTierLookup(tenant))
	if err != nil {
		if notFoundAsAccessPoint && errors.Is(err, agentplex.ErrNotFound) {
			Error(w, r, http.StatusNotFound, "AGENT_NOT_FOUND", "agent not exposed by this access point")
			return
		}
		writeAgentPlexError(w, r, err)
		return
	}
	if digestParam != "" && ver.Digest != digestParam {
		Error(w, r, http.StatusForbidden, "DIGEST_MISMATCH", fmt.Sprintf("agent %q version %q has digest %s, expected %s", shared.ID, ver.Version, ver.Digest, digestParam))
		return
	}

	// Validate user messages and resolve execution AccessPoint BEFORE any trust/CEL checks or ledger writes (F-04, F-07).
	var userMsgs []map[string]any
	if ver.Spec.DelegateConnectionID == "" && ver.Spec.Delegation == nil {
		var uErr error
		userMsgs, uErr = extractUserMessages(inPayload)
		if uErr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_INVOCATION", uErr.Error())
			return
		}
	}

	reqAPID := strings.TrimSpace(r.URL.Query().Get("access_point"))
	if reqAPID == "" {
		reqAPID = strings.TrimSpace(inPayload.AccessPointID)
	}
	if reqAPID == "" {
		reqAPID = ver.Spec.AccessPointID
	}

	effectiveAP := ap
	effectiveCall := call
	if ver.Spec.DelegateConnectionID == "" && ver.Spec.Delegation == nil {
		resolvedAP, resolvedCall, errStatus, errCode, errMsg, okAP := h.resolveModelExecutionAccessPoint(r, tenant, ap, call, reqAPID, ver.Spec.Model)
		if !okAP {
			Error(w, r, errStatus, errCode, errMsg)
			return
		}
		effectiveAP = &resolvedAP
		effectiveCall = resolvedCall
	} else if effectiveAP == nil && reqAPID != "" {
		resolvedAP, resolvedCall, errStatus, errCode, errMsg, okAP := h.resolveExplicitAccessPoint(r, tenant, reqAPID)
		if !okAP {
			Error(w, r, errStatus, errCode, errMsg)
			return
		}
		effectiveAP = &resolvedAP
		effectiveCall = resolvedCall
	}
	if effectiveCall != nil {
		r = r.WithContext(withAccessPointCall(r.Context(), effectiveCall))
	}
	r = r.WithContext(withStepUpScope(r.Context()))

	if ver.Spec.Delegation != nil {
		if effectiveCall == nil || effectiveCall.admission == nil {
			Error(w, r, http.StatusForbidden, "ACCESS_POINT_REQUIRED", "invoke managed delegation through an admitted access point")
			return
		}
		if ver.Spec.Delegation.MaxCostUSD != "" && h.Quota == nil {
			Error(w, r, http.StatusServiceUnavailable, "QUOTA_UNAVAILABLE", "delegation has a cost ceiling and requires QuotaPlex")
			return
		}
		// Managed delegation forwards a single text input. Disallow fields it cannot faithfully forward.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(rawBody, &fields); err != nil || strings.TrimSpace(inPayload.Input) == "" {
			Error(w, r, 400, "INVALID_INVOCATION", "managed delegation requires input text")
			return
		}
		for name := range fields {
			switch name {
			case "input", "version", "digest":
			default:
				Error(w, r, 400, "INVALID_INVOCATION", "managed delegation accepts only input, version and digest")
				return
			}
		}
	}
	preTrust, err := h.evaluateAgentTrust(r.Context(), tenant, shared, ver.Digest)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}

	r, parentReqID := ensureRequestID(r)
	if ver.Spec.Delegation != nil && delegationFrom(r.Context()) == nil {
		var cancel context.CancelFunc
		r, cancel = startDelegation(r, h.now(), parentReqID)
		defer cancel()
	}
	delegateForwardBody := rawBody
	var delegateOp string
	var delegateConn cloudagents.Connection
	if ver.Spec.DelegateConnectionID != "" {
		connID := ver.Spec.DelegateConnectionID
		if effectiveAP != nil {
			exposed := false
			for _, entry := range effectiveAP.Agents {
				if entry.ConnectionRef == connID {
					exposed = true
					break
				}
			}
			if !exposed {
				Error(w, r, http.StatusForbidden, "ACTION_DENIED", fmt.Sprintf("delegate connection %q is not exposed by access point %q", connID, effectiveAP.ID))
				return
			}
		}
		conn, gErr := h.accessPointAgentConnection(r.Context(), tenant, connID)
		if gErr != nil {
			writeAgentPlexError(w, r, gErr)
			return
		}
		delegateConn = conn
		if inPayload.Operation != strings.TrimSpace(inPayload.Operation) {
			Error(w, r, http.StatusBadRequest, "INVALID_INVOCATION", "operation must not contain leading or trailing whitespace")
			return
		}
		op := inPayload.Operation
		if op == "" {
			ops := agentConnectionOperations(conn)
			op = "invoke"
			if len(ops) > 0 {
				op = ops[0]
			}
		}
		delegateOp = op
		payloadBytes := inPayload.Payload
		if len(bytes.TrimSpace(payloadBytes)) == 0 {
			var pErr error
			payloadBytes, pErr = json.Marshal(map[string]any{"input": inPayload.Input})
			if pErr != nil {
				Error(w, r, http.StatusBadRequest, "INVALID_AGENT_PAYLOAD", "invalid delegate invocation input")
				return
			}
		}
		nativeInv.Operation = op
		nativeInv.SessionID = inPayload.SessionID
		nativeInv.Payload = payloadBytes
		synthesized, mErr := json.Marshal(nativeInv)
		if mErr != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_AGENT_PAYLOAD", "invalid delegate invocation payload")
			return
		}
		delegateForwardBody = synthesized
	}

	allowed, _, errClass, denyMsg := h.checkAgentTrustAndLocalRules(
		r.Context(),
		caller,
		shared.ID,
		"agentplex",
		ver.Version,
		ver.Digest,
		preTrust,
		delegateForwardBody,
		effectiveAP,
	)
	if !allowed {
		status, code := trustOrAccessPolicyHTTPError(errClass)
		Error(w, r, status, code, denyMsg)
		return
	}
	if ver.Spec.DelegateConnectionID != "" && !bytes.Equal(rawBody, delegateForwardBody) {
		rawAllowed, _, rawErrClass, rawDenyMsg := h.checkAgentTrustAndLocalRules(
			r.Context(),
			caller,
			shared.ID,
			"agentplex",
			ver.Version,
			ver.Digest,
			preTrust,
			rawBody,
			effectiveAP,
		)
		if !rawAllowed {
			status, code := trustOrAccessPolicyHTTPError(rawErrClass)
			Error(w, r, status, code, rawDenyMsg)
			return
		}
	}
	approvalArgs := sharedAgentAccessPolicyArgs(rawBody, delegateForwardBody)
	sharedApprovedID, _, polErr := h.evaluateAgentAccessPolicyWithStepUp(
		r.Context(),
		r,
		tenant,
		caller,
		sharedAgentAccessPolicyFacts(shared, preTrust),
		"invoke",
		approvalArgs,
		effectiveAP,
		nil,
	)
	if polErr != nil {
		writeQuotaFailure(w, r, polErr)
		return
	}

	var delegateApprovedID string
	// Enforce delegate connection allowlist, quarantine/trust/CEL rules, and caller authz BEFORE opening parentUsage (F-09, F-03).
	if ver.Spec.DelegateConnectionID != "" {
		connID := ver.Spec.DelegateConnectionID
		exposedName := connID
		if effectiveAP != nil {
			for _, entry := range effectiveAP.Agents {
				if entry.ConnectionRef == connID {
					exposedName = entry.Name
					break
				}
			}
		}
		connRec, gErr := h.Store.Get(r.Context(), tenant, "agent-connection", connID)
		if gErr != nil {
			writeAgentPlexError(w, r, gErr)
			return
		}
		connDigest := agentConnectionDigest(connRec.Spec)
		connSum, tErr := h.evaluateConnectionTrust(r.Context(), tenant, connID, connDigest)
		if tErr != nil {
			writeAgentPlexError(w, r, tErr)
			return
		}
		connAllowed, _, connErrClass, connDenyMsg := h.checkAgentTrustAndLocalRules(
			r.Context(),
			caller,
			exposedName,
			connID,
			"",
			connDigest,
			connSum,
			delegateForwardBody,
			effectiveAP,
		)
		if !connAllowed {
			status, code := trustOrAccessPolicyHTTPError(connErrClass)
			Error(w, r, status, code, connDenyMsg)
			return
		}
		connFacts := accesspolicy.AgentFacts{
			ID:       connID,
			Name:     exposedName,
			TenantID: tenant,
			Protocol: string(delegateConn.Provider),
			Trust:    *accessPolicyTrustFacts(connSum),
		}
		var connPolErr *execution.StatusError
		delegateApprovedID, _, connPolErr = h.evaluateAgentAccessPolicyWithStepUp(
			r.Context(),
			r,
			tenant,
			caller,
			connFacts,
			delegateOp,
			delegateForwardBody,
			effectiveAP,
			nil,
		)
		if connPolErr != nil {
			writeQuotaFailure(w, r, connPolErr)
			return
		}
		allowedConn, cErr := h.authorizeDelegateConnection(r.Context(), caller, connID)
		if cErr != nil || !allowedConn {
			Error(w, r, http.StatusForbidden, "SHARE_ACCESS_DENIED", fmt.Sprintf("caller is not authorized to invoke delegate connection %q", connID))
			return
		}
	}

	if effectiveAP != nil && effectiveAP.QoS != nil && h.Quota == nil {
		Error(w, r, http.StatusServiceUnavailable, "QUOTA_UNAVAILABLE", "access point QoS requires quota enforcement, which is not configured")
		return
	}

	// Resolve all pinned skills under BOTH the SharedAgent owner's and the invoking caller's permissions & trust gates (F-08, F-03, F-07).
	type resolvedSkillUse struct {
		sk           *skillsplex.Skill
		ver          *skillsplex.SkillVersion
		recordedName string
		minTier      string
		approvedID   string
	}
	var resolvedSkills []resolvedSkillUse
	var ownerCaller sharing.Caller
	skillDigests := make(map[string]string, len(ver.Spec.SkillRefs))
	var skillSections []string
	if len(ver.Spec.SkillRefs) > 0 {
		skSvc := h.skillsPlexService()
		if skSvc == nil {
			Error(w, r, http.StatusServiceUnavailable, "STORE_UNAVAILABLE", "skill registry unavailable")
			return
		}
		ownerCaller = resolveSharedAgentOwnerCaller(tenant, shared.Owner, ver, caller)
		tierFn := h.skillTierLookup(tenant)
		for _, pin := range ver.Spec.SkillRefs {
			pinSel := pin.Version
			if pinSel == "" && pin.Digest != "" {
				pinSel = pin.Digest
			}
			if _, _, ownerErr := skSvc.GetBundle(r.Context(), ownerCaller, pin.SkillID, pinSel, tierFn); ownerErr != nil {
				Error(w, r, http.StatusForbidden, "SHARE_ACCESS_DENIED", fmt.Sprintf("shared agent owner is not authorized to use referenced skill %q", pin.SkillID))
				return
			}
			sk, skVer, skErr := skSvc.GetBundle(r.Context(), caller, pin.SkillID, pinSel, tierFn)
			if skErr != nil {
				writeSkillsPlexError(w, r, skErr)
				return
			}
			if pin.Digest != "" && skVer.Digest != pin.Digest {
				Error(w, r, http.StatusForbidden, "TRUST_POLICY_DENIED", fmt.Sprintf("pinned skill %q resolved digest %s, expected %s", sk.ID, skVer.Digest, pin.Digest))
				return
			}
			skSum, tErr := h.evaluateSkillTrust(r.Context(), tenant, sk, skVer.Digest)
			if tErr != nil {
				writeSkillsPlexError(w, r, tErr)
				return
			}
			effectiveMinSkillTier := pin.MinTrustTier
			if effectiveAP != nil && effectiveAP.MinSkillTrustTier != "" {
				pRank, _ := trust.TierRank(effectiveMinSkillTier)
				apRank, _ := trust.TierRank(effectiveAP.MinSkillTrustTier)
				if effectiveMinSkillTier == "" || apRank > pRank {
					effectiveMinSkillTier = effectiveAP.MinSkillTrustTier
				}
			}
			skAllowed, _, skErrClass, skDenyMsg := h.checkSkillTrustAndLocalRules(r.Context(), caller, sk, skVer, skSum, effectiveMinSkillTier, effectiveAP)
			if !skAllowed {
				status, code := trustOrAccessPolicyHTTPError(skErrClass)
				Error(w, r, status, code, skDenyMsg)
				return
			}
			skApprovedID, _, skPolErr := h.evaluateSkillAccessPolicyWithStepUp(r.Context(), r, tenant, caller, skillAccessPolicyFacts(sk, skSum), skVer.Version, skVer.Digest, "skills/bundle", effectiveAP, nil)
			if skPolErr != nil {
				writeQuotaFailure(w, r, skPolErr)
				return
			}
			recordedName := sk.Name
			if recordedName == "" {
				recordedName = sk.ID
			}
			resolvedSkills = append(resolvedSkills, resolvedSkillUse{
				sk:           sk,
				ver:          skVer,
				recordedName: recordedName,
				minTier:      effectiveMinSkillTier,
				approvedID:   skApprovedID,
			})
			skillDigests[sk.ID] = skVer.Digest
			if md := extractSkillMarkdown(sk, skVer); md != "" {
				skillSections = append(skillSections, md)
			}
		}
	}

	// Build model request BEFORE parentUsage when executing via model backend.
	var wireProto string
	var modelReq *http.Request
	childDispatchCtx, _ := newChildRequestContext(r.Context(), parentReqID)
	if effectiveCall != nil {
		childDispatchCtx = withAccessPointCall(childDispatchCtx, effectiveCall)
	}
	if ver.Spec.DelegateConnectionID == "" && ver.Spec.Delegation == nil {
		sysPrompt := composeSystemPrompt(ver.Spec.Instructions, skillSections)
		var mStatus int
		var mCode, mMsg string
		var okReq bool
		wireProto, modelReq, mStatus, mCode, mMsg, okReq = h.buildInProcessModelRequest(r, childDispatchCtx, tenant, *effectiveAP, ver.Spec, sysPrompt, userMsgs)
		if !okReq {
			Error(w, r, mStatus, mCode, mMsg)
			return
		}
		namespaceChildIdempotencyHeader(modelReq.Header, "child-model:"+shared.ID)
	}

	// Admit the parent A2APlex exchange through QuotaHost BEFORE preparing child
	// skills or dispatching any child model or delegate call.
	var rawParentLease execution.Lease
	if h.Quota != nil {
		var prepErr error
		rawParentLease, prepErr = h.prepareSharedAgentQuotaLease(r.Context(), r, tenant, caller, shared, ver, delegateOp, delegateForwardBody, rawBody, effectiveAP)
		if prepErr != nil {
			sink := newBufferedResponseWriter()
			func() {
				pw, _, parentUsage := h.beginUsage(sink, r, tenant, usageledger.PlaneA2A, shared.ID)
				defer parentUsage.finish()
				parentUsage.set(func(rec *usageledger.Record) {
					rec.Provider = "aiplex-agent"
					rec.Operation = "invoke"
					rec.ModelID = ver.Spec.Model
					rec.ResourceVersion = ver.Version
					rec.ResourceDigest = ver.Digest
					if rec.CallerKind == "" {
						rec.CallerKind = caller.CallerKind
					}
					if rec.PrincipalID == "" {
						rec.PrincipalID = caller.PrincipalID
					}
				})
				parentUsage.noteError(prepErr)
				pw.WriteHeader(quotaErrorStatus(prepErr))
			}()
			h.flushLedger()
			writeQuotaFailure(w, r, prepErr)
			return
		}
	}
	var parentQuotaAttemptID string
	if receipt, ok := rawParentLease.(execution.Receipt); ok {
		parentQuotaAttemptID = receipt.AttemptID()
	}
	if parentQuotaAttemptID != "" {
		childDispatchCtx = withParentQuotaAttempts(childDispatchCtx, parentQuotaAttemptID)
		if modelReq != nil {
			modelReq = modelReq.WithContext(withParentQuotaAttempts(modelReq.Context(), parentQuotaAttemptID))
		}
	}

	// Execute parent A2APlex exchange into a buffer so parent quota settlement,
	// sequential child skill exchanges, child model/delegate execution, ledger
	// flush, and trust re-evaluation complete before encoding the 200 JSON body.
	parentBuf := newBufferedResponseWriter()
	var parentAttemptID string
	var quotaFailedErr error
	var outputText string
	var rawRespJSON json.RawMessage
	var children []agentplex.ChildInvocation
	var rootRequestID string
	var childFailed bool
	var childFailStatus int
	var childFailHeaders http.Header
	var childFailBody []byte

	func() {
		pw, _, parentUsage := h.beginUsage(parentBuf, r, tenant, usageledger.PlaneA2A, shared.ID)
		defer parentUsage.finish()
		parentUsage.set(func(rec *usageledger.Record) {
			rec.Provider = "aiplex-agent"
			rec.Operation = "invoke"
			rec.ModelID = ver.Spec.Model
			rec.ResourceVersion = ver.Version
			rec.ResourceDigest = ver.Digest
			if rec.CallerKind == "" {
				rec.CallerKind = caller.CallerKind
			}
			if rec.PrincipalID == "" {
				rec.PrincipalID = caller.PrincipalID
			}
		})
		if sharedApprovedID != "" {
			parentUsage.setApprovalID(sharedApprovedID)
		} else if delegateApprovedID != "" {
			parentUsage.setApprovalID(delegateApprovedID)
		}
		var parentLease execution.Lease
		if rawParentLease == nil {
			parentUsage.uncosted()
		} else {
			var dispErr error
			parentLease, parentAttemptID, dispErr = beginSharedAgentQuotaLease(r.Context(), parentUsage, rawParentLease)
			if dispErr != nil {
				quotaFailedErr = dispErr
				parentUsage.noteError(dispErr)
				pw.WriteHeader(quotaErrorStatus(dispErr))
				return
			}
		}

		for idx, rs := range resolvedSkills {
			childSkillCtx, _ := newChildRequestContext(r.Context(), parentReqID)
			if effectiveCall != nil {
				childSkillCtx = withAccessPointCall(childSkillCtx, effectiveCall)
			}
			if parentQuotaAttemptID != "" {
				childSkillCtx = withParentQuotaAttempts(childSkillCtx, parentQuotaAttemptID)
			}
			childSkillReq := r.WithContext(childSkillCtx)
			sink := newBufferedResponseWriter()
			var skillErr error
			func() {
				bw, _, usage := h.beginUsage(sink, childSkillReq, tenant, usageledger.PlaneSkills, rs.sk.ID)
				defer usage.finish()
				usage.set(func(rec *usageledger.Record) {
					rec.Provider = "aiplex-skills"
					rec.Operation = "skills/bundle"
					rec.SkillName = rs.recordedName
					rec.ResourceVersion = rs.ver.Version
					rec.ResourceDigest = rs.ver.Digest
					if rec.CallerKind == "" {
						rec.CallerKind = caller.CallerKind
					}
					if rec.PrincipalID == "" {
						rec.PrincipalID = caller.PrincipalID
					}
				})
				if rs.approvedID != "" {
					usage.setApprovalID(rs.approvedID)
				}
				if h.Quota == nil {
					usage.uncosted()
					bw.WriteHeader(http.StatusOK)
					return
				}
				suffix := strconv.Itoa(idx) + ":" + rs.sk.ID
				rawLease, prepErr := h.prepareSkillQuotaLease(childSkillCtx, childSkillReq, tenant, caller, &ownerCaller, rs.sk, rs.ver, rs.minTier, effectiveAP, suffix)
				if prepErr != nil {
					skillErr = prepErr
					usage.noteError(prepErr)
					bw.WriteHeader(quotaErrorStatus(prepErr))
					return
				}
				if _, settleErr := settleSkillQuotaLease(childSkillCtx, usage, rawLease, rs.sk, rs.ver); settleErr != nil {
					skillErr = settleErr
					bw.WriteHeader(quotaErrorStatus(settleErr))
					return
				}
				bw.WriteHeader(http.StatusOK)
			}()
			if skillErr != nil {
				if parentLease != nil {
					_ = finishLease(r.Context(), usageledger.PlaneA2A, parentLease, execution.Result{Err: skillErr, NotSent: true})
				}
				quotaFailedErr = skillErr
				parentUsage.noteError(skillErr)
				pw.WriteHeader(quotaErrorStatus(skillErr))
				return
			}
		}

		if ver.Spec.Delegation != nil {
			childBuf := newBufferedResponseWriter()
			var delegationErr error
			children, outputText, rootRequestID, delegationErr = h.invokeDelegateChildren(childBuf, r.WithContext(childDispatchCtx), tenant, caller, shared, ver, effectiveAP, effectiveCall, parentReqID, parentAttemptID, inPayload.Input, approvalArgs)
			status := childBuf.statusCode()
			if delegationErr != nil {
				childFailed, childFailStatus, childFailHeaders, childFailBody = true, status, childBuf.Header(), childBuf.body.Bytes()
				parentUsage.noteClass(childInvocationErrorClass(status, childFailHeaders, childFailBody, "child_invocation_failed"))
			}
			// The parent ran its orchestration even when a later sibling was refused.
			// Account for its local invocation separately from each child's provider usage.
			if finErr := finishSharedAgentQuotaLease(r.Context(), parentLease, shared, ver, http.StatusOK, delegationErr); finErr != nil {
				quotaFailedErr = finErr
				parentUsage.noteError(finErr)
				pw.WriteHeader(quotaErrorStatus(finErr))
				return
			}
			pw.WriteHeader(status)
			return
		}

		if ver.Spec.DelegateConnectionID != "" {
			if identity := GetWIFIdentity(r.Context()); identity != nil && identity.PrincipalID != "" {
				childDispatchCtx = connections.WithDelegatedPrincipal(childDispatchCtx, tenant, identity.PrincipalID)
			}
			childDispatchCtx = withAlertSink(childDispatchCtx, h.alertSink())
			inner := delegateRequest(r.WithContext(childDispatchCtx), effectiveCall, "/api/v1/a2a/connections/"+ver.Spec.DelegateConnectionID+"/invoke", ver.Spec.DelegateConnectionID, delegateForwardBody)
			namespaceChildIdempotencyHeader(inner.Header, "child-delegate:"+shared.ID)
			childBuf := newBufferedResponseWriter()
			h.InvokeAgent(childBuf, inner)
			if childBuf.statusCode() >= 400 {
				childFailed = true
				childFailStatus = childBuf.statusCode()
				childFailHeaders = childBuf.Header()
				childFailBody = childBuf.body.Bytes()
				errClass := childInvocationErrorClass(childFailStatus, childFailHeaders, childFailBody, "delegate_invocation_failed")
				_ = finishSharedAgentQuotaLease(r.Context(), parentLease, shared, ver, childFailStatus, errors.New(errClass))
				parentUsage.noteClass(errClass)
				pw.WriteHeader(childFailStatus)
				return
			}
			if finErr := finishSharedAgentQuotaLease(r.Context(), parentLease, shared, ver, http.StatusOK, nil); finErr != nil {
				quotaFailedErr = finErr
				parentUsage.noteError(finErr)
				pw.WriteHeader(quotaErrorStatus(finErr))
				return
			}
			rawBytes := bytes.TrimSpace(childBuf.body.Bytes())
			if json.Valid(rawBytes) {
				rawRespJSON = append(json.RawMessage(nil), rawBytes...)
			}
			outputText = extractModelOutputText("", rawBytes)
			if outputText == "" && len(rawBytes) > 0 {
				outputText = string(rawBytes)
			}
			pw.WriteHeader(http.StatusOK)
			return
		}

		childBuf := newBufferedResponseWriter()
		h.AccessPointModel(wireProto)(childBuf, modelReq)
		if childBuf.statusCode() >= 400 {
			childFailed = true
			childFailStatus = childBuf.statusCode()
			childFailHeaders = childBuf.Header()
			childFailBody = childBuf.body.Bytes()
			errClass := childInvocationErrorClass(childFailStatus, childFailHeaders, childFailBody, "model_invocation_failed")
			_ = finishSharedAgentQuotaLease(r.Context(), parentLease, shared, ver, childFailStatus, errors.New(errClass))
			parentUsage.noteClass(errClass)
			pw.WriteHeader(childFailStatus)
			return
		}
		if finErr := finishSharedAgentQuotaLease(r.Context(), parentLease, shared, ver, http.StatusOK, nil); finErr != nil {
			quotaFailedErr = finErr
			parentUsage.noteError(finErr)
			pw.WriteHeader(quotaErrorStatus(finErr))
			return
		}
		rawBytes := bytes.TrimSpace(childBuf.body.Bytes())
		if json.Valid(rawBytes) {
			rawRespJSON = append(json.RawMessage(nil), rawBytes...)
		}
		outputText = extractModelOutputText(wireProto, rawBytes)
		pw.WriteHeader(http.StatusOK)
	}()

	h.flushLedger()
	if ver.Spec.Delegation != nil && parentAttemptID != "" {
		w.Header().Set(execution.AttemptHeader, parentAttemptID)
	}
	if quotaFailedErr != nil {
		if ver.Spec.Delegation != nil && parentAttemptID != "" {
			failure := newBufferedResponseWriter()
			writeQuotaFailure(failure, r, quotaFailedErr)
			writeDelegationFailure(w, r, failure.statusCode(), failure.Header(), failure.body.Bytes(), children)
			return
		}
		writeQuotaFailure(w, r, quotaFailedErr)
		return
	}

	updatedTrust, err := h.evaluateAgentTrust(r.Context(), tenant, shared, ver.Digest)
	if err != nil {
		updatedTrust = preTrust
	}

	if childFailed {
		if ver.Spec.Delegation != nil {
			writeDelegationFailure(w, r, childFailStatus, childFailHeaders, childFailBody, children)
			return
		}
		copyBufferedHeaders(w.Header(), childFailHeaders)
		w.WriteHeader(childFailStatus)
		_, _ = w.Write(childFailBody)
		return
	}

	if parentAttemptID != "" {
		w.Header().Set(execution.AttemptHeader, parentAttemptID)
	}
	if len(skillDigests) == 0 {
		skillDigests = nil
	}
	var runID string
	if grant := delegationFrom(r.Context()); grant != nil {
		runID = grant.run.id
		rootRequestID = grant.run.rootRequest
	}
	w.Header().Set("Cache-Control", "no-store")
	JSON(w, http.StatusOK, SharedAgentInvokeResponse{
		DelegationRunID: runID,
		RootRequestID:   rootRequestID, Children: children,
		AgentID:              shared.ID,
		Version:              ver.Version,
		Digest:               ver.Digest,
		RequestID:            parentReqID,
		Model:                ver.Spec.Model,
		DelegateConnectionID: ver.Spec.DelegateConnectionID,
		SkillDigests:         skillDigests,
		Output:               outputText,
		Response:             rawRespJSON,
		Trust:                updatedTrust,
	})
}

func sharedAgentAccessPolicyArgs(rawBody, delegateForwardBody []byte) []byte {
	if len(bytes.TrimSpace(rawBody)) > 0 {
		return rawBody
	}
	return delegateForwardBody
}

func (h *ConnectedHandler) prepareSharedAgentQuotaLease(
	ctx context.Context,
	r *http.Request,
	tenant string,
	caller sharing.Caller,
	shared *agentplex.SharedAgent,
	ver *agentplex.SharedAgentVersion,
	delegateOp string,
	delegateForwardBody []byte,
	rawBody []byte,
	ap *AccessPoint,
) (execution.Lease, error) {
	if h.Quota == nil {
		return nil, nil
	}
	trustedCtx, err := h.trusted(r, shared.ID)
	if err != nil {
		return nil, quotaStatus(http.StatusUnauthorized, "QUOTA_IDENTITY_REQUIRED", "verified quota identity required")
	}
	headers := http.Header{}
	for _, key := range []string{"Idempotency-Key", "X-Aiplex-Funding-Account", "X-Aiplex-Operation-Id"} {
		if values := r.Header.Values(key); len(values) > 0 {
			headers[key] = append([]string(nil), values...)
		}
	}
	configSnap := struct {
		AgentID  string `json:"agent_id"`
		Revision uint64 `json:"revision"`
		Version  string `json:"version"`
		Digest   string `json:"digest"`
	}{shared.ID, shared.Revision, ver.Version, ver.Digest}
	svc := h.agentPlexService()
	approvalArgs := sharedAgentAccessPolicyArgs(rawBody, delegateForwardBody)
	reauthorize := func(callCtx context.Context) error {
		if svc == nil {
			return quotaStatus(http.StatusServiceUnavailable, "QUOTA_AGENT_UNAVAILABLE", "agent registry unavailable")
		}
		freshAg, freshVer, rErr := svc.ResolveForInvoke(callCtx, caller, shared.ID, ver.Version, h.agentTierLookup(tenant))
		if rErr != nil || freshVer.Digest != ver.Digest {
			return quotaStatus(http.StatusForbidden, "QUOTA_AGENT_GRANT_REVOKED", "current shared agent access required")
		}
		freshSum, tErr := h.evaluateAgentTrust(callCtx, tenant, freshAg, freshVer.Digest)
		if tErr != nil {
			return quotaStatus(http.StatusServiceUnavailable, "QUOTA_AGENT_UNAVAILABLE", "shared agent trust evaluation unavailable")
		}
		stillAllowed, _, _, _ := h.checkAgentTrustAndLocalRules(callCtx, caller, freshAg.ID, "agentplex", freshVer.Version, freshVer.Digest, freshSum, delegateForwardBody, ap)
		if !stillAllowed {
			return quotaStatus(http.StatusForbidden, "QUOTA_AGENT_POLICY_DENIED", "shared agent trust or policy check denied dispatch")
		}
		if freshVer.Spec.DelegateConnectionID != "" && !bytes.Equal(rawBody, delegateForwardBody) {
			rawAllowed, _, _, _ := h.checkAgentTrustAndLocalRules(callCtx, caller, freshAg.ID, "agentplex", freshVer.Version, freshVer.Digest, freshSum, rawBody, ap)
			if !rawAllowed {
				return quotaStatus(http.StatusForbidden, "QUOTA_AGENT_POLICY_DENIED", "shared agent trust or policy check denied dispatch")
			}
		}
		if _, _, polErr := h.evaluateAgentAccessPolicyWithStepUp(callCtx, r, tenant, caller, sharedAgentAccessPolicyFacts(freshAg, freshSum), "invoke", approvalArgs, ap, nil); polErr != nil {
			return polErr
		}
		if freshVer.Spec.DelegateConnectionID != "" {
			connID := freshVer.Spec.DelegateConnectionID
			exposedName := connID
			if ap != nil {
				for _, entry := range ap.Agents {
					if entry.ConnectionRef == connID {
						exposedName = entry.Name
						break
					}
				}
			}
			connRec, gErr := h.Store.Get(callCtx, tenant, "agent-connection", connID)
			if gErr != nil {
				return quotaStatus(http.StatusForbidden, "QUOTA_AGENT_GRANT_REVOKED", "delegate connection unavailable")
			}
			var connMeta struct {
				Provider string `json:"provider"`
			}
			_ = json.Unmarshal(connRec.Spec, &connMeta)
			connDigest := agentConnectionDigest(connRec.Spec)
			connSum, ctErr := h.evaluateConnectionTrust(callCtx, tenant, connID, connDigest)
			if ctErr != nil {
				return quotaStatus(http.StatusServiceUnavailable, "QUOTA_AGENT_UNAVAILABLE", "delegate connection trust evaluation unavailable")
			}
			connAllowed, _, _, _ := h.checkAgentTrustAndLocalRules(callCtx, caller, exposedName, connID, "", connDigest, connSum, delegateForwardBody, ap)
			if !connAllowed {
				return quotaStatus(http.StatusForbidden, "QUOTA_AGENT_POLICY_DENIED", "delegate connection trust or policy check denied dispatch")
			}
			connFacts := accesspolicy.AgentFacts{
				ID:       connID,
				Name:     exposedName,
				TenantID: tenant,
				Protocol: connMeta.Provider,
				Trust:    *accessPolicyTrustFacts(connSum),
			}
			if _, _, connPolErr := h.evaluateAgentAccessPolicyWithStepUp(callCtx, r, tenant, caller, connFacts, delegateOp, delegateForwardBody, ap, nil); connPolErr != nil {
				return connPolErr
			}
			allowedConn, cErr := h.authorizeDelegateConnection(callCtx, caller, connID)
			if cErr != nil || !allowedConn {
				return quotaStatus(http.StatusForbidden, "QUOTA_AGENT_GRANT_REVOKED", "delegate connection authorization revoked")
			}
		}
		return nil
	}
	ctx = withAlertSink(ctx, h.alertSink())
	return h.Quota.Prepare(ctx, r, QuotaInvocation{
		Context:       trustedCtx,
		Plane:         usageledger.PlaneA2A,
		ResourceID:    shared.ID,
		OperationID:   "invoke",
		Model:         ver.Spec.Model,
		Target:        quotaplex.Target{Provider: "aiplex-agent"},
		Method:        r.Method,
		Path:          r.URL.Path,
		RawQuery:      r.URL.RawQuery,
		Body:          delegateForwardBody,
		Headers:       headers,
		Configuration: configSnap,
		Reauthorize:   reauthorize,
	})
}

func beginSharedAgentQuotaLease(
	ctx context.Context,
	usage *usageCapture,
	rawLease execution.Lease,
) (execution.Lease, string, error) {
	var attemptID string
	if receipt, ok := rawLease.(execution.Receipt); ok {
		attemptID = receipt.AttemptID()
	}
	lease := rawLease
	if usage != nil {
		lease = usage.wrapLease(rawLease)
	}
	if dispErr := lease.BeforeDispatch(ctx); dispErr != nil {
		_ = finishLease(ctx, usageledger.PlaneA2A, lease, execution.Result{Err: dispErr, NotSent: true})
		return nil, attemptID, dispErr
	}
	return lease, attemptID, nil
}

func finishSharedAgentQuotaLease(
	ctx context.Context,
	lease execution.Lease,
	shared *agentplex.SharedAgent,
	ver *agentplex.SharedAgentVersion,
	statusCode int,
	cause error,
) error {
	if lease == nil {
		return nil
	}
	if execution.RejectedBeforeProcessing(statusCode) {
		return lease.Finish(ctx, execution.Result{
			StatusCode:       statusCode,
			ResponseComplete: true,
			Rejected:         true,
			Err:              cause,
		})
	}
	if obsErr := lease.Observe(ctx, execution.Observation{
		Source:     "upstream",
		ResourceID: shared.ID + "@" + ver.Version,
		Counters:   map[string]int64{"requests": 1},
		Cumulative: true,
		Terminal:   true,
	}); obsErr != nil {
		return errors.Join(obsErr, lease.Finish(ctx, execution.Result{
			StatusCode:       statusCode,
			ResponseComplete: true,
			Err:              obsErr,
		}))
	}
	return lease.Finish(ctx, execution.Result{
		StatusCode:       statusCode,
		ResponseComplete: true,
		Terminal:         true,
		Err:              cause,
	})
}

// InvokeSharedAgent serves POST /api/v1/a2a/shared/{id}/invoke.
func (h *ConnectedHandler) InvokeSharedAgent(w http.ResponseWriter, r *http.Request) {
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
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return
	}
	maxBody := h.maxAgentBodyBytes()
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || int64(len(data)) > maxBody {
		Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "request body exceeds 8 MiB")
		return
	}
	h.executeSharedAgentInvocation(w, r, tenant, caller, idParam(r), data, nil, nil, false)
}

func (h *ConnectedHandler) accessPointAgentGate(w http.ResponseWriter, r *http.Request) (string, AccessPoint, *accessPointCall, sharing.Caller, bool) {
	fail := func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		Error(w, r, status, code, message)
	}
	tenant, ap, call, ok := h.accessPointGate(w, r, fail)
	if !ok {
		return "", AccessPoint{}, nil, sharing.Caller{}, false
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	if !h.moduleEnabled("a2aplex") {
		Error(w, r, http.StatusNotFound, "MODULE_DISABLED", "agent endpoints are disabled")
		return "", AccessPoint{}, nil, sharing.Caller{}, false
	}
	caller, err := h.sharingCaller(r, tenant)
	if err != nil {
		writeAgentPlexError(w, r, err)
		return "", AccessPoint{}, nil, sharing.Caller{}, false
	}
	return tenant, ap, call, caller, true
}

// AccessPointCreateSharedAgent serves POST /ap/{apid}/agents/shared.
func (h *ConnectedHandler) AccessPointCreateSharedAgent(w http.ResponseWriter, r *http.Request) {
	tenant, ap, call, caller, ok := h.accessPointAgentGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.createSharedAgentForCaller(w, r, tenant, caller, ap.ID)
}

// AccessPointGetSharedAgent serves GET /ap/{apid}/agents/shared/{id}.
func (h *ConnectedHandler) AccessPointGetSharedAgent(w http.ResponseWriter, r *http.Request) {
	tenant, _, call, caller, ok := h.accessPointAgentGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.getSharedAgentForCaller(w, r, tenant, caller, idParam(r))
}

// AccessPointPublishSharedAgentVersion serves POST /ap/{apid}/agents/shared/{id}/versions.
func (h *ConnectedHandler) AccessPointPublishSharedAgentVersion(w http.ResponseWriter, r *http.Request) {
	tenant, ap, call, caller, ok := h.accessPointAgentGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.publishSharedAgentVersionForCaller(w, r, tenant, caller, idParam(r), ap.ID)
}

// AccessPointUpdateSharedAgentShares serves PUT /ap/{apid}/agents/shared/{id}/shares.
func (h *ConnectedHandler) AccessPointUpdateSharedAgentShares(w http.ResponseWriter, r *http.Request) {
	tenant, _, call, caller, ok := h.accessPointAgentGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.updateSharedAgentSharesForCaller(w, r, tenant, caller, idParam(r))
}

// AccessPointForkSharedAgent serves POST /ap/{apid}/agents/shared/{id}/fork.
func (h *ConnectedHandler) AccessPointForkSharedAgent(w http.ResponseWriter, r *http.Request) {
	tenant, _, call, caller, ok := h.accessPointAgentGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.forkSharedAgentForCaller(w, r, tenant, caller, idParam(r))
}

// AccessPointGetAgentTrust serves GET /ap/{apid}/agents/{agent}/trust.
func (h *ConnectedHandler) AccessPointGetAgentTrust(w http.ResponseWriter, r *http.Request) {
	tenant, ap, call, caller, ok := h.accessPointAgentGate(w, r)
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	agentName := chi.URLParam(r, "agent")
	for _, entry := range ap.Agents {
		if entry.Name == agentName {
			connRec, err := h.Store.Get(r.Context(), tenant, "agent-connection", entry.ConnectionRef)
			if err != nil {
				Error(w, r, http.StatusNotFound, "AGENT_NOT_FOUND", "agent connection not found")
				return
			}
			var conn cloudagents.Connection
			if err := json.Unmarshal(connRec.Spec, &conn); err != nil {
				Error(w, r, http.StatusServiceUnavailable, "AGENT_UNAVAILABLE", "agent connection is invalid")
				return
			}
			connDigest := agentConnectionDigest(connRec.Spec)
			if !h.canInspectAgentConnection(r, tenant, entry.ConnectionRef, connDigest, conn) {
				Error(w, r, http.StatusForbidden, "SHARE_ACCESS_DENIED", "caller is not authorized to inspect this agent")
				return
			}
			sum, err := h.evaluateConnectionTrust(r.Context(), tenant, entry.ConnectionRef, connDigest)
			if err != nil {
				writeAgentPlexError(w, r, err)
				return
			}
			JSON(w, http.StatusOK, sum)
			return
		}
	}
	h.getSharedAgentTrustForCaller(w, r, tenant, caller, agentName)
}

func childInvocationErrorClass(status int, header http.Header, body []byte, fallback string) string {
	code := strings.ToUpper(strings.TrimSpace(header.Get(errorcode.Header)))
	if code == "" {
		if bodyCode, _, ok := aiplexError(header.Get("Content-Type"), body); ok && bodyCode != "" {
			code = strings.ToUpper(strings.TrimSpace(bodyCode))
		}
	}
	if hookCode(code) {
		return strings.ToLower(code)
	}
	if strings.HasPrefix(code, "QUOTA_") {
		return strings.ToLower(code)
	}
	switch status {
	case http.StatusUnauthorized:
		return "unauthenticated"
	case http.StatusProxyAuthRequired:
		return "unauthorized"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusForbidden:
		switch code {
		case "PERMISSION_DENIED", "ACTION_DENIED", "CALLER_NOT_ALLOWED",
			"SHARE_ACCESS_DENIED", "TRUST_POLICY_DENIED", "TOOL_POLICY_DENIED":
			return strings.ToLower(code)
		default:
			return "forbidden"
		}
	}
	return fallback
}
