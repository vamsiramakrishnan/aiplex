// Package sharing implements unified tenant-scoped ownership, visibility,
// capability grants, delegation guards, and lineage provenance for AIPlex
// resources (SkillsPlex, AgentPlex, and shared surfaces).
//
// All authorization checks fail closed: missing or mismatched tenant identity,
// unknown group membership on group checks, expired grants, unverified pinned
// digests/versions, and quarantined or insufficient trust tiers are refused.
package sharing

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Visibility controls baseline discoverability and access within a tenant.
type Visibility string

const (
	VisibilityPrivate Visibility = "private"
	VisibilityShared  Visibility = "shared"
	VisibilityTenant  Visibility = "tenant"
)

// Verb names an action on a shared resource.
type Verb string

const (
	VerbRead   Verb = "read"
	VerbUse    Verb = "use"
	VerbInvoke Verb = "invoke"
	VerbFork   Verb = "fork"
	VerbManage Verb = "manage"
)

// SubjectKind classifies the target of a Grant.
type SubjectKind string

const (
	SubjectPrincipal SubjectKind = "principal"
	SubjectGroup     SubjectKind = "group"
	SubjectAgent     SubjectKind = "agent"
	SubjectClient    SubjectKind = "client"
)

// Verified caller kinds.
const (
	CallerUser   = "user"
	CallerAgent  = "agent"
	CallerClient = "client"
)

// Bounds on sharing metadata.
const (
	MaxGrants       = 128
	MaxVerbsPerRule = 8
	MaxIDLength     = 256
	MaxGroupLength  = 1100
)

var (
	ErrUnauthorized      = errors.New("sharing: unauthorized")
	ErrForbidden         = errors.New("sharing: forbidden")
	ErrInvalidOwner      = errors.New("sharing: invalid owner")
	ErrInvalidGrant      = errors.New("sharing: invalid grant")
	ErrInvalidVisibility = errors.New("sharing: invalid visibility")

	digestPattern       = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	versionPattern      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	sourcePrefixPattern = regexp.MustCompile(`^source-[0-9a-f]{64}:`)
)

// Owner identifies the verified principal, optional group, and optional
// creating/owning agent of a resource.
type Owner struct {
	PrincipalID string `json:"principal_id,omitempty"`
	Group       string `json:"group,omitempty"`
	AgentID     string `json:"agent_id,omitempty"`
}

// LineageRef points to the immutable upstream resource version from which a
// resource was forked.
type LineageRef struct {
	ResourceKind     string `json:"resource_kind"`
	ResourceID       string `json:"resource_id"`
	Version          string `json:"version,omitempty"`
	Digest           string `json:"digest,omitempty"`
	OwnerPrincipalID string `json:"owner_principal_id,omitempty"`
}

// Clone returns a deep copy of LineageRef.
func (l *LineageRef) Clone() *LineageRef {
	if l == nil {
		return nil
	}
	cp := *l
	return &cp
}

// Provenance records immutable creation and fork lineage facts derived from
// the verified caller identity.
type Provenance struct {
	CreatedByPrincipalID string      `json:"created_by_principal_id,omitempty"`
	CreatedByAgentID     string      `json:"created_by_agent_id,omitempty"`
	CreatedByCallerKind  string      `json:"created_by_caller_kind,omitempty"`
	CreatedAt            time.Time   `json:"created_at"`
	ForkedFrom           *LineageRef `json:"forked_from,omitempty"`
}

// Clone returns a deep copy of Provenance.
func (p Provenance) Clone() Provenance {
	p.ForkedFrom = p.ForkedFrom.Clone()
	return p
}

// NewProvenance stamps Provenance from a verified Caller and clock.
func NewProvenance(caller Caller, now time.Time, forkedFrom *LineageRef) Provenance {
	return Provenance{
		CreatedByPrincipalID: caller.PrincipalID,
		CreatedByAgentID:     caller.AgentID,
		CreatedByCallerKind:  caller.CallerKind,
		CreatedAt:            now.UTC(),
		ForkedFrom:           forkedFrom.Clone(),
	}
}

// Grant delegates bounded verbs on a resource to a verified subject, optionally
// pinned to a version, digest, minimum trust tier, and expiration time.
type Grant struct {
	ID            string      `json:"id,omitempty"`
	SubjectKind   SubjectKind `json:"subject_kind"`
	Subject       string      `json:"subject"`
	Verbs         []Verb      `json:"verbs"`
	PinnedVersion string      `json:"pinned_version,omitempty"`
	PinnedDigest  string      `json:"pinned_digest,omitempty"`
	MinTrustTier  string      `json:"min_trust_tier,omitempty"`
	ExpiresAt     *time.Time  `json:"expires_at,omitempty"`
	GrantedBy     string      `json:"granted_by,omitempty"`
	GrantedAt     time.Time   `json:"granted_at,omitempty"`
}

// Clone returns a deep copy of Grant.
func (g Grant) Clone() Grant {
	g.Verbs = append([]Verb(nil), g.Verbs...)
	if g.ExpiresAt != nil {
		t := g.ExpiresAt.UTC()
		g.ExpiresAt = &t
	}
	return g
}

// CloneGrants returns deep copies of grants.
func CloneGrants(grants []Grant) []Grant {
	if len(grants) == 0 {
		return nil
	}
	out := make([]Grant, len(grants))
	for i, g := range grants {
		out[i] = g.Clone()
	}
	return out
}

// NewGrantID generates a random grant identifier.
func NewGrantID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return "gr_" + hex.EncodeToString(b[:])
}

// Caller represents the verified identity making a sharing or registry request.
// Fields must be populated solely from verified authentication evidence.
type Caller struct {
	TenantID    string   `json:"tenant_id"`
	PrincipalID string   `json:"principal_id"`
	CallerKind  string   `json:"caller_kind"`
	IsWorkforce bool     `json:"is_workforce,omitempty"`
	GroupSource string   `json:"group_source,omitempty"`
	Groups      []string `json:"groups,omitempty"`
	RawGroups   []string `json:"raw_groups,omitempty"`
	GroupsKnown bool     `json:"groups_known,omitempty"`
	AgentID     string   `json:"agent_id,omitempty"`
	ClientID    string   `json:"client_id,omitempty"`
	IsAdmin     bool     `json:"is_admin,omitempty"`
}

// IsSourceQualifiedGroup reports whether group carries a canonical
// "source-<64hex>:<id>" membership source prefix.
func IsSourceQualifiedGroup(group string) bool {
	return len(group) > 72 && sourcePrefixPattern.MatchString(group)
}

// StripGroupSource removes a canonical "source-<64hex>:" prefix when present.
func StripGroupSource(group string) string {
	if IsSourceQualifiedGroup(group) {
		return group[72:]
	}
	return group
}

// QualifyGroup namespaces a raw group ID under source ("source-<64hex>:<group>")
// when source is non-empty and group is not already source-qualified.
func QualifyGroup(source, group string) string {
	if source == "" || group == "" || IsSourceQualifiedGroup(group) {
		return group
	}
	return source + ":" + group
}

// QualifyGroups returns a copy of groups with each entry qualified under source.
// Preserves nil vs empty slice semantics.
func QualifyGroups(source string, groups []string) []string {
	if groups == nil {
		return nil
	}
	out := make([]string, len(groups))
	for i, g := range groups {
		out[i] = QualifyGroup(source, g)
	}
	return out
}

// QualifyGrantsForCaller canonicalizes SubjectGroup grant subjects with
// caller.GroupSource when caller is bound to a verified membership source.
func QualifyGrantsForCaller(caller Caller, grants []Grant) []Grant {
	if len(grants) == 0 || caller.GroupSource == "" {
		return grants
	}
	out := make([]Grant, len(grants))
	for i, g := range grants {
		cp := g.Clone()
		if cp.SubjectKind == SubjectGroup && cp.Subject != "" {
			cp.Subject = QualifyGroup(caller.GroupSource, cp.Subject)
		}
		out[i] = cp
	}
	return out
}

// CallerMatchesGroup reports whether caller is a verified member of storedGroup.
// When caller.GroupSource is set, storedGroup must be source-qualified and match
// caller's own membership source (failing closed on unqualified legacy groups or
// groups from a different identity provider or pool).
func CallerMatchesGroup(caller Caller, storedGroup string) bool {
	if storedGroup == "" || !caller.GroupsKnown || len(caller.Groups) == 0 {
		return false
	}
	if caller.GroupSource != "" {
		if !IsSourceQualifiedGroup(storedGroup) {
			return false
		}
		prefix := caller.GroupSource + ":"
		for _, g := range caller.Groups {
			qg := g
			if !IsSourceQualifiedGroup(qg) {
				qg = prefix + qg
			} else if !strings.HasPrefix(qg, prefix) {
				continue
			}
			if qg == storedGroup {
				return true
			}
		}
		return false
	}
	return slices.Contains(caller.Groups, storedGroup)
}

// Decision describes an authorization outcome and why it was reached.
type Decision struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason"`
	GrantID string `json:"grant_id,omitempty"`
}

func validBoundedString(s string, max int) bool {
	if s == "" || len(s) > max || !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// ValidVisibility reports whether v is a supported Visibility.
func ValidVisibility(v Visibility) bool {
	switch v {
	case VisibilityPrivate, VisibilityShared, VisibilityTenant:
		return true
	default:
		return false
	}
}

// NormalizeVisibility defaults empty visibility to VisibilityPrivate (or
// VisibilityShared when hasGrants is true) and validates it.
func NormalizeVisibility(v Visibility, hasGrants bool) (Visibility, error) {
	if v == "" {
		if hasGrants {
			return VisibilityShared, nil
		}
		return VisibilityPrivate, nil
	}
	if !ValidVisibility(v) {
		return "", fmt.Errorf("%w: %q must be private, shared or tenant", ErrInvalidVisibility, v)
	}
	return v, nil
}

// ValidVerb reports whether v is one of the 5 supported sharing verbs.
func ValidVerb(v Verb) bool {
	switch v {
	case VerbRead, VerbUse, VerbInvoke, VerbFork, VerbManage:
		return true
	default:
		return false
	}
}

// VerbImplies reports whether possessing granted satisfies requested.
// manage implies read; use implies invoke and read; invoke implies read.
func VerbImplies(granted, requested Verb) bool {
	if !ValidVerb(granted) || !ValidVerb(requested) {
		return false
	}
	if granted == requested {
		return true
	}
	if granted == VerbUse && requested == VerbInvoke {
		return true
	}
	if requested == VerbRead && (granted == VerbManage || granted == VerbUse || granted == VerbInvoke) {
		return true
	}
	return false
}

func hasVerb(verbs []Verb, requested Verb) bool {
	for _, v := range verbs {
		if VerbImplies(v, requested) {
			return true
		}
	}
	return false
}

// ValidSubjectKind reports whether k is a supported grant SubjectKind.
func ValidSubjectKind(k SubjectKind) bool {
	switch k {
	case SubjectPrincipal, SubjectGroup, SubjectAgent, SubjectClient:
		return true
	default:
		return false
	}
}

// ValidDigest reports whether d is a canonical lowercase sha256:<64hex> digest.
func ValidDigest(d string) bool {
	return digestPattern.MatchString(d)
}

// ValidVersionLabel reports whether v is a valid version label.
func ValidVersionLabel(v string) bool {
	return v != "." && v != ".." && versionPattern.MatchString(v)
}

// DefaultTierRank maps canonical AIPlex trust tiers to their total order:
// quarantined (-1) < unverified (0) < emerging (1) < trusted (2) < verified (3).
func DefaultTierRank(tier string) (int, bool) {
	switch tier {
	case "quarantined":
		return -1, true
	case "unverified":
		return 0, true
	case "emerging":
		return 1, true
	case "trusted":
		return 2, true
	case "verified":
		return 3, true
	default:
		return 0, false
	}
}

// ValidateOwnerForCaller validates and stamps Owner fields from the verified Caller:
//   - Fails closed when caller.TenantID is empty or non-admin caller has no PrincipalID.
//   - Stamps PrincipalID = caller.PrincipalID when empty; rejects mismatched PrincipalID unless caller.IsAdmin.
//   - Rejects Group != "" unless caller.IsAdmin || (caller.GroupsKnown && slices.Contains(caller.Groups, requested.Group)).
//   - When caller.CallerKind == "agent", stamps AgentID = caller.AgentID and rejects mismatched AgentID unless caller.IsAdmin.
//   - When caller.CallerKind != "agent", rejects non-empty AgentID unless caller.IsAdmin.
func ValidateOwnerForCaller(caller Caller, requested Owner) (Owner, error) {
	if !validBoundedString(caller.TenantID, MaxIDLength) {
		return Owner{}, fmt.Errorf("%w: verified tenant_id required", ErrUnauthorized)
	}
	if !caller.IsAdmin && !validBoundedString(caller.PrincipalID, MaxIDLength) {
		return Owner{}, fmt.Errorf("%w: verified principal_id required", ErrUnauthorized)
	}
	out := requested
	if out.PrincipalID == "" {
		out.PrincipalID = caller.PrincipalID
	} else if out.PrincipalID != caller.PrincipalID && !caller.IsAdmin {
		return Owner{}, fmt.Errorf("%w: cannot assign owner principal %q different from caller %q", ErrInvalidOwner, out.PrincipalID, caller.PrincipalID)
	}
	if out.PrincipalID != "" && !validBoundedString(out.PrincipalID, MaxIDLength) {
		return Owner{}, fmt.Errorf("%w: invalid principal_id", ErrInvalidOwner)
	}

	if out.Group != "" {
		if !validBoundedString(out.Group, MaxGroupLength) {
			return Owner{}, fmt.Errorf("%w: invalid owner group", ErrInvalidOwner)
		}
		if caller.GroupSource != "" {
			out.Group = QualifyGroup(caller.GroupSource, out.Group)
			if !validBoundedString(out.Group, MaxGroupLength) {
				return Owner{}, fmt.Errorf("%w: invalid owner group", ErrInvalidOwner)
			}
		}
		if !caller.IsAdmin && !CallerMatchesGroup(caller, out.Group) {
			return Owner{}, fmt.Errorf("%w: caller is not a verified member of group %q", ErrInvalidOwner, out.Group)
		}
	}

	if caller.CallerKind == CallerAgent {
		if !caller.IsAdmin && !validBoundedString(caller.AgentID, MaxIDLength) {
			return Owner{}, fmt.Errorf("%w: agent caller requires verified agent_id", ErrInvalidOwner)
		}
		if out.AgentID == "" {
			out.AgentID = caller.AgentID
		} else if out.AgentID != caller.AgentID && !caller.IsAdmin {
			return Owner{}, fmt.Errorf("%w: agent caller %q cannot set owner agent_id %q", ErrInvalidOwner, caller.AgentID, out.AgentID)
		}
	} else if out.AgentID != "" && !caller.IsAdmin {
		return Owner{}, fmt.Errorf("%w: non-agent caller cannot assign owner agent_id %q", ErrInvalidOwner, out.AgentID)
	}
	if out.AgentID != "" && !validBoundedString(out.AgentID, MaxIDLength) {
		return Owner{}, fmt.Errorf("%w: invalid owner agent_id", ErrInvalidOwner)
	}
	return out, nil
}

// ValidateGrants validates a slice of grants statically: bounded count, valid
// SubjectKind, non-empty Subject, non-empty valid Verbs, valid PinnedVersion,
// valid PinnedDigest, valid MinTrustTier (non-quarantined), and rejects agent
// self-escalation (granting VerbManage to SubjectAgent by the same agent).
func ValidateGrants(grants []Grant) error {
	if len(grants) > MaxGrants {
		return fmt.Errorf("%w: grants bounded to %d entries", ErrInvalidGrant, MaxGrants)
	}
	seenIDs := make(map[string]bool, len(grants))
	for i, g := range grants {
		if g.ID != "" {
			if !validBoundedString(g.ID, MaxIDLength) {
				return fmt.Errorf("%w: grant[%d] invalid id", ErrInvalidGrant, i)
			}
			if seenIDs[g.ID] {
				return fmt.Errorf("%w: duplicate grant id %q", ErrInvalidGrant, g.ID)
			}
			seenIDs[g.ID] = true
		}
		if !ValidSubjectKind(g.SubjectKind) {
			return fmt.Errorf("%w: grant[%d] invalid subject_kind %q", ErrInvalidGrant, i, g.SubjectKind)
		}
		maxSubjLen := MaxIDLength
		if g.SubjectKind == SubjectGroup {
			maxSubjLen = MaxGroupLength
		}
		if !validBoundedString(g.Subject, maxSubjLen) {
			return fmt.Errorf("%w: grant[%d] subject required", ErrInvalidGrant, i)
		}
		if len(g.Verbs) == 0 || len(g.Verbs) > MaxVerbsPerRule {
			return fmt.Errorf("%w: grant[%d] must specify between 1 and %d verbs", ErrInvalidGrant, i, MaxVerbsPerRule)
		}
		seenVerbs := make(map[Verb]bool, len(g.Verbs))
		grantsManage := false
		for _, v := range g.Verbs {
			if !ValidVerb(v) {
				return fmt.Errorf("%w: grant[%d] invalid verb %q", ErrInvalidGrant, i, v)
			}
			if seenVerbs[v] {
				return fmt.Errorf("%w: grant[%d] duplicate verb %q", ErrInvalidGrant, i, v)
			}
			seenVerbs[v] = true
			if v == VerbManage {
				grantsManage = true
			}
		}
		if g.PinnedVersion != "" && !ValidVersionLabel(g.PinnedVersion) {
			return fmt.Errorf("%w: grant[%d] invalid pinned_version %q", ErrInvalidGrant, i, g.PinnedVersion)
		}
		if g.PinnedDigest != "" && !ValidDigest(g.PinnedDigest) {
			return fmt.Errorf("%w: grant[%d] invalid pinned_digest %q", ErrInvalidGrant, i, g.PinnedDigest)
		}
		if g.MinTrustTier != "" {
			rank, ok := DefaultTierRank(g.MinTrustTier)
			if !ok || rank < 0 {
				return fmt.Errorf("%w: grant[%d] invalid min_trust_tier %q", ErrInvalidGrant, i, g.MinTrustTier)
			}
		}
		if g.GrantedBy != "" && !validBoundedString(g.GrantedBy, MaxIDLength) {
			return fmt.Errorf("%w: grant[%d] invalid granted_by", ErrInvalidGrant, i)
		}
		// Reject self-escalation: an agent cannot grant VerbManage to SubjectAgent
		// when GrantedBy identifies itself or a non-owner agent marker.
		if g.SubjectKind == SubjectAgent && grantsManage {
			if g.GrantedBy != "" && (g.GrantedBy == g.Subject || g.GrantedBy == "agent:"+g.Subject || strings.HasPrefix(g.GrantedBy, "non-owner-agent:")) {
				return fmt.Errorf("%w: grant[%d] agent self-escalation to manage is forbidden", ErrInvalidGrant, i)
			}
		}
	}
	return nil
}

// ValidateGrantsForCaller enforces ValidateGrants plus caller-aware escalation
// rules: a non-owner agent (caller.CallerKind == "agent" where owner.AgentID !=
// caller.AgentID) can never grant VerbManage to SubjectAgent, no agent can
// self-grant SubjectAgent VerbManage to itself, and non-admin agents cannot
// grant VerbManage to SubjectClient.
func ValidateGrantsForCaller(caller Caller, owner Owner, grants []Grant) error {
	if err := ValidateGrants(grants); err != nil {
		return err
	}
	if caller.CallerKind == CallerAgent && !caller.IsAdmin {
		isOwnerAgent := owner.AgentID != "" && owner.AgentID == caller.AgentID
		for i, g := range grants {
			if slices.Contains(g.Verbs, VerbManage) {
				switch g.SubjectKind {
				case SubjectAgent:
					if !isOwnerAgent {
						return fmt.Errorf("%w: grant[%d] non-owner agent %q cannot grant manage to agent %q", ErrInvalidGrant, i, caller.AgentID, g.Subject)
					}
					if g.Subject == caller.AgentID {
						return fmt.Errorf("%w: grant[%d] agent %q cannot grant manage to itself", ErrInvalidGrant, i, caller.AgentID)
					}
				case SubjectClient:
					return fmt.Errorf("%w: grant[%d] agent %q cannot grant manage to client %q", ErrInvalidGrant, i, caller.AgentID, g.Subject)
				}
			}
		}
	}
	return nil
}

// Authorize evaluates whether caller may perform verb on a tenant resource.
// Every ambiguous or missing security input fails closed.
func Authorize(
	caller Caller,
	tenantID string,
	owner Owner,
	visibility Visibility,
	grants []Grant,
	verb Verb,
	targetVersion, targetDigest, targetTrustTier string,
	tierRank func(string) (int, bool),
	now time.Time,
) Decision {
	// 1. Strict tenant isolation (fail closed).
	if caller.TenantID == "" || tenantID == "" || caller.TenantID != tenantID {
		return Decision{Allowed: false, Reason: "tenant_mismatch"}
	}
	if !ValidVerb(verb) {
		return Decision{Allowed: false, Reason: "invalid_verb"}
	}

	rankFn := tierRank
	if rankFn == nil {
		rankFn = DefaultTierRank
	}
	isQuarantined := targetTrustTier == "quarantined"
	if !isQuarantined && targetTrustTier != "" {
		if gotRank, okGot := rankFn(targetTrustTier); !okGot || gotRank < 0 {
			isQuarantined = true
		}
	}
	quarantineVeto := func(dec Decision) Decision {
		if dec.Allowed && isQuarantined && (verb == VerbUse || verb == VerbInvoke || verb == VerbFork) {
			return Decision{Allowed: false, Reason: "quarantined"}
		}
		return dec
	}

	// 2. Verified human tenant admin bypass (delegated agents never qualify).
	if caller.IsAdmin && caller.CallerKind != CallerAgent {
		return quarantineVeto(Decision{Allowed: true, Reason: "admin"})
	}

	// Require at least one verified caller identifier for non-admin requests.
	if caller.PrincipalID == "" && caller.AgentID == "" && caller.ClientID == "" && (!caller.GroupsKnown || len(caller.Groups) == 0) {
		return Decision{Allowed: false, Reason: "unauthenticated_caller"}
	}

	vis := visibility
	if vis == "" {
		vis = VisibilityPrivate
	}
	if !ValidVisibility(vis) {
		return Decision{Allowed: false, Reason: "invalid_visibility"}
	}

	// 3. Owner check with delegated-agent guard on VerbManage.
	delegatedManageBlocked := false
	isPrincipalOwner := owner.PrincipalID != "" && caller.PrincipalID == owner.PrincipalID
	if isPrincipalOwner {
		if verb == VerbManage && caller.CallerKind == CallerAgent {
			if owner.AgentID != "" && owner.AgentID == caller.AgentID {
				return quarantineVeto(Decision{Allowed: true, Reason: "owner"})
			}
			delegatedManageBlocked = true
		} else {
			return quarantineVeto(Decision{Allowed: true, Reason: "owner"})
		}
	}

	isGroupOwner := CallerMatchesGroup(caller, owner.Group)
	if isGroupOwner {
		if verb == VerbManage && caller.CallerKind == CallerAgent {
			if owner.AgentID != "" && owner.AgentID == caller.AgentID {
				return quarantineVeto(Decision{Allowed: true, Reason: "group_owner"})
			}
			delegatedManageBlocked = true
		} else {
			return quarantineVeto(Decision{Allowed: true, Reason: "group_owner"})
		}
	}

	// 4. Tenant-wide visibility allows read, use, invoke, fork (never manage).
	if vis == VisibilityTenant && verb != VerbManage {
		return quarantineVeto(Decision{Allowed: true, Reason: "tenant_visibility"})
	}

	// 5. Explicit capability grants.
	// On private resources, non-owner sharing grants are inactive; only an
	// owner's explicit SubjectAgent delegation grant may satisfy the delegation
	// guard above.
	for _, g := range grants {
		if vis == VisibilityPrivate {
			if !(delegatedManageBlocked && g.SubjectKind == SubjectAgent) {
				continue
			}
		}
		if g.ExpiresAt != nil {
			if now.IsZero() || !now.Before(*g.ExpiresAt) {
				continue
			}
		}
		if !hasVerb(g.Verbs, verb) {
			continue
		}
		subjectMatched := false
		switch g.SubjectKind {
		case SubjectPrincipal:
			// Delegation guard: a delegated agent cannot exercise a human
			// principal's VerbManage grant without an explicit SubjectAgent grant.
			if verb == VerbManage && caller.CallerKind == CallerAgent {
				subjectMatched = false
			} else {
				subjectMatched = caller.PrincipalID != "" && caller.PrincipalID == g.Subject
			}
		case SubjectGroup:
			if verb == VerbManage && caller.CallerKind == CallerAgent {
				subjectMatched = false
			} else {
				subjectMatched = CallerMatchesGroup(caller, g.Subject)
			}
		case SubjectAgent:
			subjectMatched = caller.CallerKind == CallerAgent && caller.AgentID != "" && caller.AgentID == g.Subject
		case SubjectClient:
			if verb == VerbManage && caller.CallerKind == CallerAgent {
				subjectMatched = false
			} else {
				subjectMatched = caller.ClientID != "" && caller.ClientID == g.Subject
			}
		}
		if !subjectMatched {
			continue
		}
		if g.PinnedVersion != "" && (targetVersion == "" || targetVersion != g.PinnedVersion) {
			continue
		}
		if g.PinnedDigest != "" && (targetDigest == "" || targetDigest != g.PinnedDigest) {
			continue
		}
		if isQuarantined && (verb == VerbUse || verb == VerbInvoke || verb == VerbFork) {
			return Decision{Allowed: false, Reason: "quarantined"}
		}
		if g.MinTrustTier != "" {
			if targetTrustTier == "" {
				continue
			}
			reqRank, okReq := rankFn(g.MinTrustTier)
			gotRank, okGot := rankFn(targetTrustTier)
			if !okReq || !okGot || gotRank < 0 || gotRank < reqRank {
				continue
			}
		}
		return quarantineVeto(Decision{Allowed: true, Reason: "grant", GrantID: g.ID})
	}

	if delegatedManageBlocked {
		return Decision{Allowed: false, Reason: "delegated_agent_requires_explicit_grant"}
	}
	return Decision{Allowed: false, Reason: "denied"}
}
