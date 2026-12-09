package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// DevLocalPrincipalID is the canonical principal assigned to unauthenticated
// local development control-plane requests (/api/) when Development mode is enabled.
const DevLocalPrincipalID = "principal-dev-local"

// KindAgentConnectionACL stores optional tenant-scoped sharing policy
// (owner, visibility, grants) alongside a saved agent-connection without
// mutating cloudagents.Connection's strict specification schema.
const KindAgentConnectionACL = "agent-connection-acl"

// AgentConnectionACL is the companion sharing record for a saved agent-connection.
type AgentConnectionACL struct {
	ConnectionID string             `json:"connection_id"`
	TenantID     string             `json:"tenant_id"`
	Owner        sharing.Owner      `json:"owner"`
	Visibility   sharing.Visibility `json:"visibility"`
	Grants       []sharing.Grant    `json:"grants,omitempty"`
}

// ConfigureSharingAndTrust wires SkillsPlex, AgentPlex, and Trust onto h
// backed by the tenant resource store, usage ledger, and feedback store.
func (h *ConnectedHandler) ConfigureSharingAndTrust(ledger usageledger.Store, feedback usageledger.FeedbackStore) {
	if h == nil || h.Store == nil {
		return
	}
	h.feedbackStore = feedback
	if h.SkillsPlex == nil {
		h.SkillsPlex = skillsplex.NewService(h.Store, skillsplex.WithTierRank(trust.TierRank))
	}
	h.AgentPlex = agentplex.NewService(
		h.Store,
		agentplex.WithTierRank(trust.TierRank),
		agentplex.WithConnectionAuthorizer(h.authorizeDelegateConnection),
		agentplex.WithSkillAuthorizer(h.authorizeAgentSkillPin),
	)
	opts := h.trustBaseOptions(feedback)
	h.Trust = trust.NewService(ledger, h.Store, opts...)
	h.trustWiredWithLedger = ledger != nil
}

func (h *ConnectedHandler) trustBaseOptions(feedback usageledger.FeedbackStore) []trust.Option {
	var opts []trust.Option
	if feedback != nil {
		opts = append(opts, trust.WithFeedbackStore(feedback))
	}
	opts = append(opts, trust.WithOnAutoQuarantine(func(_ context.Context, target trust.Target, verdict trust.Verdict) {
		if h == nil || h.Alerts == nil {
			return
		}
		reason := verdict.Reason
		if reason == "" {
			reason = verdict.Summary.QuarantineReason
		}
		if reason == "" {
			reason = "auto-quarantined"
		}
		emitTrustQuarantinedAlert(h.Alerts, target.TenantID, target.Plane, target.ResourceID, target.TargetDigest, reason)
	}))
	return opts
}

func (h *ConnectedHandler) skillsPlexService() *skillsplex.Service {
	if h == nil || h.Store == nil {
		return nil
	}
	if h.SkillsPlex != nil {
		return h.SkillsPlex
	}
	return skillsplex.NewService(h.Store, skillsplex.WithTierRank(trust.TierRank))
}

func (h *ConnectedHandler) agentPlexService() *agentplex.Service {
	if h == nil || h.Store == nil {
		return nil
	}
	if h.AgentPlex != nil {
		return h.AgentPlex
	}
	return agentplex.NewService(
		h.Store,
		agentplex.WithTierRank(trust.TierRank),
		agentplex.WithConnectionAuthorizer(h.authorizeDelegateConnection),
		agentplex.WithSkillAuthorizer(h.authorizeAgentSkillPin),
	)
}

func (h *ConnectedHandler) trustService() *trust.Service {
	if h == nil {
		return nil
	}
	if h.Ledger != nil {
		h.Ledger.Flush()
	}
	if h.Trust != nil {
		if h.Ledger == nil || h.Ledger.Store() == nil {
			return h.Trust
		}
		// Ensure direct test fixtures that set h.Ledger after NewConnectedHandler
		// still read from h.Ledger.Store() when ConfigureSharingAndTrust was not called.
		return h.ensureTrustLedger()
	}
	if h.Store == nil {
		return nil
	}
	var ledger usageledger.Store
	if h.Ledger != nil {
		ledger = h.Ledger.Store()
	}
	return trust.NewService(ledger, h.Store, h.trustBaseOptions(h.feedbackStore)...)
}

func (h *ConnectedHandler) ensureTrustLedger() *trust.Service {
	// If ConfigureSharingAndTrust already wired a ledger, h.Trust has it;
	// if NewConnectedHandler initialized h.Trust with nil ledger and a test
	// later assigned h.Ledger, build an evaluator backed by h.Ledger.Store().
	if h.Trust != nil && h.trustHasLedger() {
		return h.Trust
	}
	var ledger usageledger.Store
	if h.Ledger != nil {
		ledger = h.Ledger.Store()
	}
	return trust.NewService(ledger, h.Store, h.trustBaseOptions(h.feedbackStore)...)
}

func (h *ConnectedHandler) trustHasLedger() bool {
	if h == nil || h.Trust == nil {
		return false
	}
	// ConfigureSharingAndTrust is the canonical wiring path; detect whether
	// h.Trust was left as the nil-ledger placeholder from NewConnectedHandler
	// by checking whether h.Ledger was attached afterwards. We store no mutable
	// global state: ConfigureSharingAndTrust replaces h.Trust after h.Ledger is set.
	return h.trustWiredWithLedger
}

func (h *ConnectedHandler) effectiveScopes(ctx context.Context, identity *models.WIFIdentity, scopes []string) ([]string, error) {
	if h == nil || identity == nil || identity.ActorID == "" || h.AccessPoint.Agents == nil {
		return scopes, nil
	}
	ag, err := auth.LookupDelegatedAgent(ctx, h.AccessPoint.Agents, identity)
	if err != nil {
		return nil, err
	}
	if ag == nil {
		return auth.IntersectScopePatterns(scopes, nil), nil
	}
	if ag.Status != "" && ag.Status != models.AgentStatusActive {
		return auth.IntersectScopePatterns(scopes, nil), nil
	}
	return auth.IntersectScopePatterns(scopes, ag.AllowedScopes), nil
}

// classifyAccessPointCaller resolves verified caller kind and ClientPlex
// registration ID strictly from verified identity and tenant resources.
func (h *ConnectedHandler) classifyAccessPointCaller(ctx context.Context, tenant string, identity *models.WIFIdentity) (accessPointCaller, error) {
	if call := accessPointCallFrom(ctx); call != nil {
		return accessPointCaller{Kind: call.CallerKind, ClientID: call.ClientID}, nil
	}
	return h.resolveAccessPointCaller(ctx, tenant, identity)
}

// sharingCaller derives a sharing.Caller strictly from verified authentication
// evidence in r.Context() and the verified tenant string (never from request
// headers, query strings, or body fields).
func (h *ConnectedHandler) sharingCaller(r *http.Request, tenant string) (sharing.Caller, error) {
	if strings.TrimSpace(tenant) == "" {
		return sharing.Caller{}, sharing.ErrUnauthorized
	}
	identity := GetWIFIdentity(r.Context())
	access := GetWIFAccess(r.Context())
	if identity == nil {
		devCtx, _ := r.Context().Value(keyDevelopment).(bool)
		if (h != nil && h.Development || devCtx) && strings.HasPrefix(r.URL.Path, "/api/") {
			return sharing.Caller{
				TenantID:    tenant,
				PrincipalID: DevLocalPrincipalID,
				CallerKind:  sharing.CallerUser,
				IsWorkforce: true,
				GroupSource: auth.MembershipSource("dev-local", tenant),
				Groups:      []string{},
				RawGroups:   []string{},
				GroupsKnown: true,
				IsAdmin:     true,
			}, nil
		}
		return sharing.Caller{}, sharing.ErrUnauthorized
	}
	if identity.PrincipalID == "" {
		return sharing.Caller{}, sharing.ErrUnauthorized
	}
	resolved, err := h.classifyAccessPointCaller(r.Context(), tenant, identity)
	if err != nil {
		return sharing.Caller{}, err
	}
	var agentID string
	switch {
	case identity.ActorID != "":
		agentID = identity.ActorID
	case !identity.IsWorkforce:
		agentID = identity.PrincipalID
	}
	clientID := resolved.ClientID
	if clientID == "" && identity.AuthorizedParty != "" {
		clientID = identity.AuthorizedParty
	}
	groupSource := auth.MembershipSource(identity.Provider, identity.PoolID)
	caller := sharing.Caller{
		TenantID:    tenant,
		PrincipalID: identity.PrincipalID,
		CallerKind:  resolved.Kind,
		IsWorkforce: identity.IsWorkforce,
		GroupSource: groupSource,
		AgentID:     agentID,
		ClientID:    clientID,
		IsAdmin:     resolved.Kind != CallerAgent && identity.ActorID == "" && HasRole(access, models.RoleAdmin),
	}
	if view, known := auth.VerifiedIdentityGroups(identity, time.Now()); known {
		caller.GroupsKnown = true
		caller.GroupSource = view.Source
		caller.RawGroups = append([]string{}, view.IDs...)
		caller.Groups = sharing.QualifyGroups(view.Source, view.IDs)
	}
	return caller, nil
}

func splitSharingGroup(c sharing.Caller, rawID, qualified string) (source, id string) {
	source = c.GroupSource
	id = rawID
	if id == "" {
		id = sharing.StripGroupSource(qualified)
	}
	if source == "" && sharing.IsSourceQualifiedGroup(qualified) {
		source = qualified[:71]
	}
	return source, id
}

// policyCallerFromSharing converts a verified sharing.Caller into toolpolicy.Caller
// for CEL evaluation on SkillRules and AgentRules. Per docs/tool-policy-rules.md,
// CEL caller.groups holds raw IdP group IDs (unqualified by membership source),
// while caller.group_refs preserves the verified source qualification.
func policyCallerFromSharing(c sharing.Caller) toolpolicy.Caller {
	out := toolpolicy.Caller{
		Kind:        c.CallerKind,
		Principal:   c.PrincipalID,
		GroupSource: c.GroupSource,
		GroupsKnown: c.GroupsKnown,
		Agent:       c.AgentID,
		Client:      c.ClientID,
	}
	if c.GroupsKnown {
		if c.RawGroups != nil {
			out.Groups = append([]string{}, c.RawGroups...)
		} else {
			out.Groups = make([]string, len(c.Groups))
			for i, g := range c.Groups {
				out.Groups[i] = sharing.StripGroupSource(g)
			}
		}
		refs := make([]accesspolicy.GroupRef, 0, max(len(c.Groups), len(out.Groups)))
		for i := 0; i < len(out.Groups) || i < len(c.Groups); i++ {
			var raw, qual string
			if i < len(out.Groups) {
				raw = out.Groups[i]
			}
			if i < len(c.Groups) {
				qual = c.Groups[i]
			}
			src, gid := splitSharingGroup(c, raw, qual)
			if gid != "" {
				refs = append(refs, accesspolicy.GroupRef{Source: src, ID: gid})
			}
		}
		out.GroupRefs = refs
	}
	return out
}

func accessPolicyCallerFromSharing(c sharing.Caller) accesspolicy.Caller {
	out := accesspolicy.Caller{
		Principal:   c.PrincipalID,
		Subject:     c.PrincipalID,
		Kind:        c.CallerKind,
		Workload:    c.AgentID,
		GroupsKnown: c.GroupsKnown,
	}
	if !c.IsWorkforce && out.Workload == "" {
		out.Workload = c.PrincipalID
	}
	if c.GroupsKnown {
		var raw []string
		if c.RawGroups != nil {
			raw = append([]string{}, c.RawGroups...)
		} else if len(c.Groups) > 0 {
			raw = make([]string, len(c.Groups))
			for i, g := range c.Groups {
				raw[i] = sharing.StripGroupSource(g)
			}
		}
		if len(raw) > 0 || len(c.Groups) > 0 {
			out.Groups = raw
			refs := make([]accesspolicy.GroupRef, 0, max(len(raw), len(c.Groups)))
			for i := 0; i < len(raw) || i < len(c.Groups); i++ {
				var rID, qID string
				if i < len(raw) {
					rID = raw[i]
				}
				if i < len(c.Groups) {
					qID = c.Groups[i]
				}
				src, gid := splitSharingGroup(c, rID, qID)
				if gid != "" {
					refs = append(refs, accesspolicy.GroupRef{Source: src, ID: gid})
				}
			}
			out.GroupRefs = refs
		}
	}
	return out
}

// agentConnectionDigest computes a deterministic sha256:<64hex> digest over the
// canonicalized JSON of a saved agent-connection specification.
func agentConnectionDigest(rawSpec []byte) string {
	var generic any
	dec := json.NewDecoder(bytes.NewReader(rawSpec))
	dec.UseNumber()
	if err := dec.Decode(&generic); err != nil {
		sum := sha256.Sum256(rawSpec)
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	var buf bytes.Buffer
	writeCanonicalSpecJSON(&buf, generic)
	sum := sha256.Sum256(buf.Bytes())
	return "sha256:" + hex.EncodeToString(sum[:])
}

func writeCanonicalSpecJSON(buf *bytes.Buffer, v any) {
	switch x := v.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if x {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		buf.WriteString(x.String())
	case string:
		b, _ := json.Marshal(x)
		buf.Write(b)
	case []any:
		buf.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			writeCanonicalSpecJSON(buf, item)
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			buf.Write(kb)
			buf.WriteByte(':')
			writeCanonicalSpecJSON(buf, x[k])
		}
		buf.WriteByte('}')
	default:
		b, _ := json.Marshal(x)
		buf.Write(b)
	}
}

func (h *ConnectedHandler) loadAgentConnectionACL(ctx context.Context, tenant, connID string) (*AgentConnectionACL, uint64, error) {
	if h == nil || h.Store == nil {
		return nil, 0, resources.ErrNotFound
	}
	rec, err := h.Store.Get(ctx, tenant, KindAgentConnectionACL, connID)
	if err != nil {
		return nil, 0, err
	}
	if rec.TenantID != tenant || rec.Kind != KindAgentConnectionACL || rec.ID != connID {
		return nil, 0, resources.ErrNotFound
	}
	var acl AgentConnectionACL
	if err := json.Unmarshal(rec.Spec, &acl); err != nil || acl.TenantID != tenant || acl.ConnectionID != connID {
		return nil, 0, fmt.Errorf("invalid agent connection sharing record")
	}
	return &acl, rec.Revision, nil
}

func (h *ConnectedHandler) authorizeDelegateConnection(ctx context.Context, caller sharing.Caller, connID string) (bool, error) {
	if h == nil || h.Store == nil || caller.TenantID == "" || connID == "" {
		return false, nil
	}
	connRec, err := h.Store.Get(ctx, caller.TenantID, "agent-connection", connID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	var conn cloudagents.Connection
	if err := json.Unmarshal(connRec.Spec, &conn); err != nil {
		return false, nil
	}
	if access := GetWIFAccess(ctx); access != nil {
		scopes, err := h.effectiveScopes(ctx, GetWIFIdentity(ctx), access.Scopes)
		if err != nil {
			return false, err
		}
		if scopeAllowed(scopes, "a2a:agent:"+connID+":invoke") {
			return true, nil
		}
		for _, op := range agentConnectionOperations(conn) {
			if scopeAllowed(scopes, "a2a:agent:"+connID+":"+op) {
				return true, nil
			}
		}
	}
	connDigest := agentConnectionDigest(connRec.Spec)
	return h.authorizeAgentConnectionShareCaller(ctx, caller, caller.TenantID, connID, connDigest, sharing.VerbInvoke)
}

func (h *ConnectedHandler) authorizeAgentSkillPin(ctx context.Context, caller sharing.Caller, pin agentplex.SkillPin) error {
	skSvc := h.skillsPlexService()
	if skSvc == nil {
		return fmt.Errorf("%w: skill registry unavailable", agentplex.ErrForbidden)
	}
	pinSel := strings.TrimSpace(pin.Version)
	if pinSel == "" && strings.TrimSpace(pin.Digest) != "" {
		pinSel = strings.TrimSpace(pin.Digest)
	}
	sk, skVer, err := skSvc.GetBundle(ctx, caller, pin.SkillID, pinSel, h.skillTierLookup(caller.TenantID))
	if err != nil {
		return fmt.Errorf("%w: caller is not authorized to use referenced skill %q", agentplex.ErrForbidden, pin.SkillID)
	}
	if pin.Digest != "" && skVer.Digest != pin.Digest {
		return fmt.Errorf("%w: referenced skill %q version %q digest mismatch", agentplex.ErrInvalid, sk.ID, skVer.Version)
	}
	sum, tErr := h.evaluateSkillTrust(ctx, caller.TenantID, sk, skVer.Digest)
	if tErr != nil {
		return tErr
	}
	if sum.Quarantined || sum.Tier == trust.TierQuarantined {
		return fmt.Errorf("%w: referenced skill %q is quarantined", agentplex.ErrForbidden, sk.ID)
	}
	if pin.MinTrustTier != "" && !trust.MeetTier(sum.Tier, pin.MinTrustTier) {
		return fmt.Errorf("%w: referenced skill %q does not meet min_trust_tier %q", agentplex.ErrForbidden, sk.ID, pin.MinTrustTier)
	}
	return nil
}

func isResourceOwnerCaller(caller sharing.Caller, owner sharing.Owner) bool {
	if caller.PrincipalID != "" && caller.PrincipalID == owner.PrincipalID {
		if caller.CallerKind != sharing.CallerAgent || (owner.AgentID != "" && caller.AgentID == owner.AgentID) {
			return true
		}
	}
	return sharing.CallerMatchesGroup(caller, owner.Group)
}

func callerFromResourceOwner(tenant string, owner sharing.Owner) sharing.Caller {
	c := sharing.Caller{
		TenantID:    tenant,
		PrincipalID: owner.PrincipalID,
		CallerKind:  sharing.CallerUser,
		IsWorkforce: owner.AgentID == "",
		AgentID:     owner.AgentID,
	}
	if owner.AgentID != "" {
		c.CallerKind = sharing.CallerAgent
	}
	if owner.Group != "" {
		c.GroupsKnown = true
		c.Groups = []string{owner.Group}
		if sharing.IsSourceQualifiedGroup(owner.Group) {
			c.GroupSource = owner.Group[:71]
			c.RawGroups = []string{owner.Group[72:]}
		}
	}
	return c
}

// resolveSharedAgentOwnerCaller constructs the verified authorization context of
// a SharedAgent's owner when checking referenced skills. When the invoking
// caller is the owner principal, their live verified groups and client context
// are used directly (so IdP group removal takes immediate effect). Otherwise,
// when the version's verified publisher still matches the current owner, the
// publisher's verified publish-time group/client context is preserved.
func resolveSharedAgentOwnerCaller(
	tenant string,
	owner sharing.Owner,
	ver *agentplex.SharedAgentVersion,
	invokingCaller sharing.Caller,
) sharing.Caller {
	c := callerFromResourceOwner(tenant, owner)
	if owner.PrincipalID != "" && invokingCaller.PrincipalID == owner.PrincipalID {
		c.IsWorkforce = invokingCaller.IsWorkforce && owner.AgentID == ""
		c.GroupSource = invokingCaller.GroupSource
		c.Groups = append([]string(nil), invokingCaller.Groups...)
		c.RawGroups = append([]string(nil), invokingCaller.RawGroups...)
		c.GroupsKnown = invokingCaller.GroupsKnown
		if owner.AgentID == invokingCaller.AgentID {
			c.ClientID = invokingCaller.ClientID
			c.IsAdmin = invokingCaller.IsAdmin && invokingCaller.CallerKind != sharing.CallerAgent
		}
		return c
	}
	if ver != nil && ver.Authorizer != nil {
		authz := ver.Authorizer
		if owner.PrincipalID != "" && authz.PrincipalID == owner.PrincipalID && authz.AgentID == owner.AgentID {
			c.IsWorkforce = authz.IsWorkforce && owner.AgentID == ""
			if authz.GroupsKnown {
				c.GroupSource = authz.GroupSource
				c.Groups = append([]string(nil), authz.Groups...)
				c.GroupsKnown = true
			}
			c.ClientID = authz.ClientID
			return c
		}
		if owner.PrincipalID == "" && owner.Group != "" && authz.AgentID == owner.AgentID {
			authCaller := sharing.Caller{
				TenantID:    tenant,
				GroupSource: authz.GroupSource,
				Groups:      authz.Groups,
				GroupsKnown: authz.GroupsKnown,
			}
			if sharing.CallerMatchesGroup(authCaller, owner.Group) {
				if authz.GroupsKnown {
					c.GroupSource = authz.GroupSource
					c.Groups = append([]string(nil), authz.Groups...)
					c.GroupsKnown = true
				}
				c.ClientID = authz.ClientID
			}
		}
	}
	return c
}

func (h *ConnectedHandler) resolveExplicitAccessPoint(r *http.Request, tenant, targetID string) (AccessPoint, *accessPointCall, int, string, string, bool) {
	rec, loadedAP, err := h.loadAccessPointRecord(r.Context(), tenant, targetID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return AccessPoint{}, nil, http.StatusNotFound, "ACCESS_POINT_NOT_FOUND", fmt.Sprintf("access point %q not found", targetID), false
		}
		return AccessPoint{}, nil, http.StatusServiceUnavailable, "ACCESS_POINT_UNAVAILABLE", "access point configuration is unavailable", false
	}
	identity := GetWIFIdentity(r.Context())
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

func (h *ConnectedHandler) accessPointUsageHandler(tenant string) *UsageHandler {
	var ledger usageledger.Store
	if h != nil && h.Ledger != nil {
		h.Ledger.Flush()
		ledger = h.Ledger.Store()
	}
	return &UsageHandler{
		Ledger:           ledger,
		Tenant:           func(*http.Request) (string, error) { return tenant, nil },
		Development:      h != nil && h.Development,
		Feedback:         h.feedbackStore,
		FeedbackComments: h != nil && h.FeedbackComments,
		Tags:             h.Tags,
	}
}

// AccessPointPostFeedback serves POST /ap/{apid}/usage/records/{id}/feedback.
func (h *ConnectedHandler) AccessPointPostFeedback(w http.ResponseWriter, r *http.Request) {
	tenant, _, call, ok := h.accessPointGate(w, r, func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		Error(w, r, status, code, message)
	})
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.accessPointUsageHandler(tenant).PostFeedback(w, r)
}

// AccessPointListFeedback serves GET /ap/{apid}/usage/records/{id}/feedback.
func (h *ConnectedHandler) AccessPointListFeedback(w http.ResponseWriter, r *http.Request) {
	tenant, _, call, ok := h.accessPointGate(w, r, func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		Error(w, r, status, code, message)
	})
	if !ok {
		return
	}
	r = r.WithContext(withAccessPointCall(r.Context(), call))
	h.accessPointUsageHandler(tenant).ListFeedback(w, r)
}

func (h *ConnectedHandler) authorizeAgentConnectionShareRequest(ctx context.Context, r *http.Request, tenant, connID, connDigest string) bool {
	caller, err := h.sharingCaller(r.WithContext(ctx), tenant)
	if err != nil {
		return false
	}
	allowed, err := h.authorizeAgentConnectionShareCaller(ctx, caller, tenant, connID, connDigest, sharing.VerbInvoke)
	return err == nil && allowed
}

func (h *ConnectedHandler) authorizeAgentConnectionShareCaller(ctx context.Context, caller sharing.Caller, tenant, connID, connDigest string, verb sharing.Verb) (bool, error) {
	acl, _, err := h.loadAgentConnectionACL(ctx, tenant, connID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	tier := trust.TierUnverified
	if ts := h.trustService(); ts != nil {
		sum, tErr := ts.Evaluate(ctx, trust.Target{
			TenantID:     tenant,
			Plane:        usageledger.PlaneA2A,
			ResourceID:   connID,
			TargetDigest: connDigest,
			Owner:        acl.Owner,
		})
		if tErr != nil {
			return false, tErr
		}
		tier = sum.Tier
	}
	dec := sharing.Authorize(caller, tenant, acl.Owner, acl.Visibility, acl.Grants, verb, "", connDigest, tier, trust.TierRank, h.now())
	return dec.Allowed, nil
}
