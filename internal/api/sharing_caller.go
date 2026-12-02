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

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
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
	if h.SkillsPlex == nil {
		h.SkillsPlex = skillsplex.NewService(h.Store, skillsplex.WithTierRank(trust.TierRank))
	}
	if h.AgentPlex == nil {
		h.AgentPlex = agentplex.NewService(h.Store, agentplex.WithTierRank(trust.TierRank), agentplex.WithConnectionAuthorizer(h.authorizeDelegateConnection))
	}
	var opts []trust.Option
	if feedback != nil {
		opts = append(opts, trust.WithFeedbackStore(feedback))
	}
	h.Trust = trust.NewService(ledger, h.Store, opts...)
	h.trustWiredWithLedger = ledger != nil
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
	return agentplex.NewService(h.Store, agentplex.WithTierRank(trust.TierRank), agentplex.WithConnectionAuthorizer(h.authorizeDelegateConnection))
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
	return trust.NewService(ledger, h.Store)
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
	return trust.NewService(ledger, h.Store)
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

func (h *ConnectedHandler) effectiveScopes(ctx context.Context, identity *models.WIFIdentity, scopes []string) []string {
	if h == nil || identity == nil || identity.ActorID == "" || h.AccessPoint.Agents == nil {
		return scopes
	}
	ag := auth.LookupDelegatedAgent(ctx, h.AccessPoint.Agents, identity)
	if ag == nil {
		return scopes
	}
	if ag.Status != "" && ag.Status != "active" {
		return auth.IntersectScopePatterns(scopes, nil)
	}
	if len(ag.AllowedScopes) > 0 {
		return auth.IntersectScopePatterns(scopes, ag.AllowedScopes)
	}
	return scopes
}

// classifyAccessPointCaller resolves verified caller kind and ClientPlex
// registration ID strictly from verified identity and tenant resources.
func (h *ConnectedHandler) classifyAccessPointCaller(ctx context.Context, tenant string, identity *models.WIFIdentity) (accessPointCaller, error) {
	if call := accessPointCallFrom(ctx); call != nil {
		return accessPointCaller{Kind: call.CallerKind, ClientID: call.ClientID}, nil
	}
	if h == nil || h.Store == nil {
		if identity == nil || identity.PrincipalID == "" {
			return accessPointCaller{}, fmt.Errorf("verified identity required")
		}
		if identity.ActorID != "" || !identity.IsWorkforce {
			return accessPointCaller{Kind: CallerAgent}, nil
		}
		return accessPointCaller{Kind: CallerUser}, nil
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
				Groups:      []string{},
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
	caller := sharing.Caller{
		TenantID:    tenant,
		PrincipalID: identity.PrincipalID,
		CallerKind:  resolved.Kind,
		IsWorkforce: identity.IsWorkforce,
		AgentID:     agentID,
		ClientID:    clientID,
		IsAdmin:     HasRole(access, models.RoleAdmin),
	}
	if identity.HasKnownGroups() {
		caller.GroupsKnown = true
		caller.Groups = append([]string{}, identity.Groups...)
	}
	return caller, nil
}

// policyCallerFromSharing converts a verified sharing.Caller into toolpolicy.Caller
// for CEL evaluation on SkillRules and AgentRules.
func policyCallerFromSharing(c sharing.Caller) toolpolicy.Caller {
	out := toolpolicy.Caller{
		Kind:        c.CallerKind,
		Principal:   c.PrincipalID,
		GroupsKnown: c.GroupsKnown,
		Agent:       c.AgentID,
		Client:      c.ClientID,
	}
	if c.GroupsKnown {
		out.Groups = append([]string{}, c.Groups...)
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
		scopes := h.effectiveScopes(ctx, GetWIFIdentity(ctx), access.Scopes)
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
