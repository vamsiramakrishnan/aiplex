package agentplex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

// VersionSummary summarizes one immutable published version on SharedAgent metadata.
type VersionSummary struct {
	Version     string    `json:"version"`
	Digest      string    `json:"digest"`
	PublishedBy string    `json:"published_by,omitempty"`
	PublishedAt time.Time `json:"published_at"`
	Notes       string    `json:"notes,omitempty"`
}

// SharedAgent is the tenant-scoped mutable metadata record (KindSharedAgent = "shared-agent").
type SharedAgent struct {
	ID            string             `json:"id"`
	TenantID      string             `json:"tenant_id"`
	Name          string             `json:"name"`
	Description   string             `json:"description,omitempty"`
	Tags          map[string]string  `json:"tags,omitempty"`
	Owner         sharing.Owner      `json:"owner"`
	Visibility    sharing.Visibility `json:"visibility"`
	Grants        []sharing.Grant    `json:"grants,omitempty"`
	Provenance    sharing.Provenance `json:"provenance"`
	LatestVersion string             `json:"latest_version"`
	LatestDigest  string             `json:"latest_digest"`
	Versions      []VersionSummary   `json:"versions,omitempty"`
	Revision      uint64             `json:"revision"`
	UpdatedAt     time.Time          `json:"updated_at"`
}

// Clone returns a deep copy of SharedAgent.
func (a *SharedAgent) Clone() *SharedAgent {
	if a == nil {
		return nil
	}
	cp := *a
	cp.Grants = sharing.CloneGrants(a.Grants)
	cp.Provenance = a.Provenance.Clone()
	cp.Versions = append([]VersionSummary(nil), a.Versions...)
	if len(a.Tags) > 0 {
		cp.Tags = make(map[string]string, len(a.Tags))
		for k, v := range a.Tags {
			cp.Tags[k] = v
		}
	}
	return &cp
}

// AuthorizerContext records the server-verified authorization context of the
// caller that published a SharedAgentVersion. It is persisted inside the
// version store record for off-request owner skill checks and omitted from
// public SharedAgentVersion JSON responses.
type AuthorizerContext struct {
	PrincipalID string   `json:"principal_id,omitempty"`
	AgentID     string   `json:"agent_id,omitempty"`
	IsWorkforce bool     `json:"is_workforce,omitempty"`
	GroupSource string   `json:"group_source,omitempty"`
	Groups      []string `json:"groups,omitempty"`
	GroupsKnown bool     `json:"groups_known,omitempty"`
	ClientID    string   `json:"client_id,omitempty"`
}

// Clone returns a deep copy of AuthorizerContext.
func (a *AuthorizerContext) Clone() *AuthorizerContext {
	if a == nil {
		return nil
	}
	cp := *a
	if a.Groups != nil {
		cp.Groups = append([]string(nil), a.Groups...)
	}
	return &cp
}

func authorizerFromCaller(caller sharing.Caller) *AuthorizerContext {
	var groups []string
	if caller.GroupsKnown {
		groups = sharing.QualifyGroups(caller.GroupSource, caller.Groups)
		if groups == nil {
			groups = []string{}
		}
	}
	return &AuthorizerContext{
		PrincipalID: caller.PrincipalID,
		AgentID:     caller.AgentID,
		IsWorkforce: caller.IsWorkforce,
		GroupSource: caller.GroupSource,
		Groups:      groups,
		GroupsKnown: caller.GroupsKnown,
		ClientID:    caller.ClientID,
	}
}

// SharedAgentVersion is one immutable published agent version (KindSharedAgentVersion = "shared-agent-version").
type SharedAgentVersion struct {
	AgentID    string             `json:"agent_id"`
	TenantID   string             `json:"tenant_id"`
	Version    string             `json:"version"`
	Digest     string             `json:"digest"`
	Spec       AgentSpec          `json:"spec"`
	Notes      string             `json:"notes,omitempty"`
	Provenance sharing.Provenance `json:"provenance"`
	Revision   uint64             `json:"revision"`
	Authorizer *AuthorizerContext `json:"-"`
}

// Clone returns a deep copy of SharedAgentVersion.
func (v *SharedAgentVersion) Clone() *SharedAgentVersion {
	if v == nil {
		return nil
	}
	cp := *v
	cp.Spec = v.Spec.Clone()
	cp.Provenance = v.Provenance.Clone()
	cp.Authorizer = v.Authorizer.Clone()
	return &cp
}

// TierLookup resolves the earned trust tier for (agentID, digest).
// When nil, versions default to "unverified". Returning an error fails closed.
type TierLookup func(ctx context.Context, agentID, digest string) (string, error)

// ConnectionAuthorizer checks whether a non-operator caller has invoke access
// on an existing agent-connection in caller.TenantID.
type ConnectionAuthorizer func(ctx context.Context, caller sharing.Caller, connectionID string) (bool, error)

// SkillAuthorizer verifies that the publishing caller holds VerbUse on a
// referenced SkillPin before embedding it in a SharedAgent version.
type SkillAuthorizer func(ctx context.Context, caller sharing.Caller, pin SkillPin) error

// CreateInput holds parameters for creating a new shared agent and its initial version.
type CreateInput struct {
	ID         string             `json:"id"`
	Version    string             `json:"version,omitempty"`
	Notes      string             `json:"notes,omitempty"`
	Spec       AgentSpec          `json:"spec"`
	Owner      sharing.Owner      `json:"owner,omitempty"`
	Visibility sharing.Visibility `json:"visibility,omitempty"`
	Grants     []sharing.Grant    `json:"grants,omitempty"`
}

// PublishVersionInput holds parameters for publishing a new immutable agent version.
type PublishVersionInput struct {
	Version          string    `json:"version,omitempty"`
	Notes            string    `json:"notes,omitempty"`
	Spec             AgentSpec `json:"spec"`
	ExpectedRevision uint64    `json:"expected_revision,omitempty"`
}

// ListFilter narrows ListVisible results within a tenant.
type ListFilter struct {
	OwnerPrincipalID string
	OwnerGroup       string
	Visibility       sharing.Visibility
	Tags             map[string]string
	Query            string
}

// ForkInput holds parameters for cloning an existing shared agent version into a new shared agent.
type ForkInput struct {
	NewID          string             `json:"new_id"`
	NewName        string             `json:"new_name,omitempty"`
	Description    string             `json:"description,omitempty"`
	SourceVersion  string             `json:"source_version,omitempty"`
	InitialVersion string             `json:"initial_version,omitempty"`
	Owner          sharing.Owner      `json:"owner,omitempty"`
	Visibility     sharing.Visibility `json:"visibility,omitempty"`
	Grants         []sharing.Grant    `json:"grants,omitempty"`
}

// Option configures a Service.
type Option func(*Service)

// WithClock overrides the service clock for deterministic testing.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithTierRank overrides the trust-tier rank comparator used during authorization.
func WithTierRank(fn func(string) (int, bool)) Option {
	return func(s *Service) {
		if fn != nil {
			s.tierRank = fn
		}
	}
}

// WithConnectionAuthorizer configures how non-operator DelegateConnectionID
// invoke permission is verified.
func WithConnectionAuthorizer(fn ConnectionAuthorizer) Option {
	return func(s *Service) {
		s.connAuthz = fn
	}
}

// WithSkillAuthorizer configures how SkillRefs permission is verified at
// Create, PublishVersion, and Fork time.
func WithSkillAuthorizer(fn SkillAuthorizer) Option {
	return func(s *Service) {
		s.skillAuthz = fn
	}
}

// Service manages tenant-scoped shared agents and immutable versions over resources.Store.
type Service struct {
	store      resources.Store
	now        func() time.Time
	tierRank   func(string) (int, bool)
	connAuthz  ConnectionAuthorizer
	skillAuthz SkillAuthorizer
}

// NewService constructs an AgentPlex registry service over store.
func NewService(store resources.Store, opts ...Option) *Service {
	s := &Service{
		store:    store,
		now:      time.Now,
		tierRank: sharing.DefaultTierRank,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func versionRecordID(agentID, version, digest string) string {
	return agentID + "@" + version + "@" + digest
}

func legacyVersionRecordID(agentID, version string) string {
	return agentID + "@" + version
}

func nextVersionLabel(versions []VersionSummary) string {
	maxN := len(versions)
	seen := make(map[string]bool, len(versions))
	for _, v := range versions {
		seen[v.Version] = true
		if strings.HasPrefix(v.Version, "v") {
			if n, err := strconv.Atoi(v.Version[1:]); err == nil && n > maxN {
				maxN = n
			}
		}
	}
	for n := maxN + 1; ; n++ {
		cand := "v" + strconv.Itoa(n)
		if !seen[cand] {
			return cand
		}
	}
}

func stampGrants(grants []sharing.Grant, grantedBy string, now time.Time) []sharing.Grant {
	if len(grants) == 0 {
		return nil
	}
	out := make([]sharing.Grant, len(grants))
	for i, g := range grants {
		cp := g.Clone()
		if cp.ID == "" {
			cp.ID = sharing.NewGrantID()
		}
		if cp.GrantedBy == "" {
			cp.GrantedBy = grantedBy
		}
		if cp.GrantedAt.IsZero() {
			cp.GrantedAt = now.UTC()
		}
		out[i] = cp
	}
	return out
}

func validateNotes(notes string) error {
	if notes == "" {
		return nil
	}
	if len(notes) > MaxNotesBytes || !utf8.ValidString(notes) {
		return fmt.Errorf("%w: notes exceeds %d bytes or is invalid UTF-8", ErrInvalid, MaxNotesBytes)
	}
	for _, r := range notes {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f {
			return fmt.Errorf("%w: notes contains control characters", ErrInvalid)
		}
	}
	return nil
}

func (s *Service) requireCallerTenant(caller sharing.Caller) error {
	if strings.TrimSpace(caller.TenantID) == "" || s.store == nil {
		return sharing.ErrUnauthorized
	}
	return nil
}

func (s *Service) resolveTier(ctx context.Context, tierLookup TierLookup, agentID, digest string) (string, error) {
	if tierLookup == nil {
		return "unverified", nil
	}
	tier, err := tierLookup(ctx, agentID, digest)
	if err != nil {
		return "", err
	}
	if tier == "" {
		return "unverified", nil
	}
	return tier, nil
}

// verifyDelegateConnection ensures that DelegateConnectionID points to a saved
// agent-connection in caller.TenantID and that caller either is an operator
// (IsAdmin) or has invoke permission on that connection.
func (s *Service) verifyDelegateConnection(ctx context.Context, caller sharing.Caller, connID string, now time.Time) error {
	if connID == "" {
		return nil
	}
	connRec, err := s.store.Get(ctx, caller.TenantID, KindAgentConnection, connID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return fmt.Errorf("%w: delegate_connection_id %q does not exist", ErrInvalid, connID)
		}
		return err
	}
	if connRec.TenantID != caller.TenantID {
		return ErrForbidden
	}
	if caller.IsAdmin {
		return nil
	}
	if s.connAuthz != nil {
		allowed, err := s.connAuthz(ctx, caller, connID)
		if err != nil {
			return err
		}
		if !allowed {
			return fmt.Errorf("%w: caller is not authorized to invoke delegate_connection_id %q", ErrForbidden, connID)
		}
		return nil
	}
	// Default fail-closed check against sharing envelope on the saved agent-connection.
	var sharingEnvelope struct {
		Owner      sharing.Owner      `json:"owner"`
		Visibility sharing.Visibility `json:"visibility"`
		Grants     []sharing.Grant    `json:"grants"`
	}
	if err := json.Unmarshal(connRec.Spec, &sharingEnvelope); err != nil {
		return fmt.Errorf("%w: delegate_connection_id %q cannot be authorized", ErrForbidden, connID)
	}
	dec := sharing.Authorize(caller, caller.TenantID, sharingEnvelope.Owner, sharingEnvelope.Visibility, sharingEnvelope.Grants, sharing.VerbInvoke, "", "", "unverified", s.tierRank, now)
	if !dec.Allowed {
		return fmt.Errorf("%w: caller lacks invoke permission on delegate_connection_id %q", ErrForbidden, connID)
	}
	return nil
}

// A publishing principal must already be able to invoke every pinned target.
func (s *Service) verifyDelegateAgents(ctx context.Context, caller sharing.Caller, delegation *Delegation, lookup TierLookup) error {
	if delegation == nil {
		return nil
	}
	for _, pin := range delegation.Children {
		if _, _, err := s.ResolveForInvoke(ctx, caller, pin.AgentID, pin.Digest, lookup); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) verifySkillRefs(ctx context.Context, caller sharing.Caller, pins []SkillPin) error {
	if len(pins) == 0 || s.skillAuthz == nil {
		return nil
	}
	for _, pin := range pins {
		if err := s.skillAuthz(ctx, caller, pin); err != nil {
			return err
		}
	}
	return nil
}

const maxSubagentGraphDepth = 256

// checkSubagentCycles verifies both direct self-reference and transitive cycles
// across the latest versions of referenced subagents in caller.TenantID,
// failing closed if traversal exceeds maxSubagentGraphDepth.
func (s *Service) checkSubagentCycles(ctx context.Context, tenantID, selfID string, directRefs []string) error {
	if len(directRefs) == 0 {
		return nil
	}
	visited := make(map[string]bool)
	inStack := map[string]bool{selfID: true}
	var dfs func(cur string, depth int) error
	dfs = func(cur string, depth int) error {
		if inStack[cur] {
			return fmt.Errorf("%w: subagent reference cycle involving %q", ErrCycle, cur)
		}
		if depth > maxSubagentGraphDepth {
			return fmt.Errorf("%w: subagent reference graph exceeds maximum depth (%d)", ErrCycle, maxSubagentGraphDepth)
		}
		if visited[cur] {
			return nil
		}
		inStack[cur] = true
		defer func() {
			delete(inStack, cur)
		}()
		rec, err := s.store.Get(ctx, tenantID, KindSharedAgent, cur)
		if err != nil {
			if errors.Is(err, resources.ErrNotFound) {
				visited[cur] = true
				return nil
			}
			return err
		}
		ag, err := decodeAgentRecord(rec, tenantID)
		if err != nil || ag.LatestVersion == "" {
			visited[cur] = true
			return nil
		}
		verRec, err := s.store.Get(ctx, tenantID, KindSharedAgentVersion, versionRecordID(cur, ag.LatestVersion, ag.LatestDigest))
		if errors.Is(err, resources.ErrNotFound) {
			verRec, err = s.store.Get(ctx, tenantID, KindSharedAgentVersion, legacyVersionRecordID(cur, ag.LatestVersion))
		}
		if err != nil {
			if errors.Is(err, resources.ErrNotFound) {
				visited[cur] = true
				return nil
			}
			return err
		}
		ver, err := decodeAgentVersionRecord(verRec, tenantID)
		if err != nil {
			visited[cur] = true
			return nil
		}
		for _, next := range ver.Spec.SubagentRefs {
			if err := dfs(next, depth+1); err != nil {
				return err
			}
		}
		visited[cur] = true
		return nil
	}
	for _, ref := range directRefs {
		if err := dfs(ref, 1); err != nil {
			return err
		}
	}
	return nil
}

func decodeAgentRecord(rec resources.Record, expectedTenant string) (*SharedAgent, error) {
	if rec.TenantID != expectedTenant || rec.Kind != KindSharedAgent {
		return nil, fmt.Errorf("%w: shared agent namespace mismatch", ErrInvalid)
	}
	var ag SharedAgent
	if err := json.Unmarshal(rec.Spec, &ag); err != nil {
		return nil, fmt.Errorf("%w: malformed shared agent record: %v", ErrInvalid, err)
	}
	if ag.TenantID != expectedTenant || ag.ID != rec.ID {
		return nil, fmt.Errorf("%w: shared agent identity mismatch", ErrInvalid)
	}
	ag.Revision = rec.Revision
	return &ag, nil
}

type storedSharedAgentVersion struct {
	SharedAgentVersion
	Authorizer *AuthorizerContext `json:"authorizer,omitempty"`
}

func encodeAgentVersionRecord(ver *SharedAgentVersion) ([]byte, error) {
	return json.Marshal(storedSharedAgentVersion{
		SharedAgentVersion: *ver,
		Authorizer:         ver.Authorizer,
	})
}

func decodeAgentVersionRecord(rec resources.Record, expectedTenant string) (*SharedAgentVersion, error) {
	if rec.TenantID != expectedTenant || rec.Kind != KindSharedAgentVersion {
		return nil, fmt.Errorf("%w: shared agent version namespace mismatch", ErrInvalid)
	}
	var stored storedSharedAgentVersion
	if err := json.Unmarshal(rec.Spec, &stored); err != nil {
		return nil, fmt.Errorf("%w: malformed shared agent version record: %v", ErrInvalid, err)
	}
	ver := stored.SharedAgentVersion
	ver.Authorizer = stored.Authorizer.Clone()
	if ver.TenantID != expectedTenant {
		return nil, fmt.Errorf("%w: shared agent version tenant mismatch", ErrInvalid)
	}
	computed, err := CanonicalDigest(ver.Spec)
	if err != nil || computed != ver.Digest {
		return nil, fmt.Errorf("%w: stored shared agent version failed integrity check", ErrInvalid)
	}
	ver.Revision = rec.Revision
	return &ver, nil
}

// Create creates a new tenant-scoped shared agent and its initial version.
func (s *Service) Create(ctx context.Context, caller sharing.Caller, in CreateInput, tierLookup ...TierLookup) (*SharedAgent, *SharedAgentVersion, error) {
	var lookup TierLookup
	if len(tierLookup) > 0 {
		lookup = tierLookup[0]
	}
	return s.createWithLineage(ctx, caller, in, nil, lookup)
}

func (s *Service) createWithLineage(ctx context.Context, caller sharing.Caller, in CreateInput, forkedFrom *sharing.LineageRef, lookup TierLookup) (*SharedAgent, *SharedAgentVersion, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, nil, err
	}
	if !ValidSlug(in.ID) {
		return nil, nil, fmt.Errorf("%w: agent id %q must be a lowercase slug without '--'", ErrInvalid, in.ID)
	}
	if err := validateNotes(in.Notes); err != nil {
		return nil, nil, err
	}
	verLabel := in.Version
	if verLabel == "" {
		verLabel = "v1"
	} else if !sharing.ValidVersionLabel(verLabel) {
		return nil, nil, fmt.Errorf("%w: invalid version %q", ErrInvalid, verLabel)
	}
	normSpec, err := ValidateAndNormalizeSpec(in.ID, in.Spec)
	if err != nil {
		return nil, nil, err
	}
	digest, err := CanonicalDigest(normSpec)
	if err != nil {
		return nil, nil, err
	}

	now := s.now().UTC()
	if err := s.verifyDelegateConnection(ctx, caller, normSpec.DelegateConnectionID, now); err != nil {
		return nil, nil, err
	}
	if err := s.verifyDelegateAgents(ctx, caller, normSpec.Delegation, lookup); err != nil {
		return nil, nil, err
	}
	if err := s.verifySkillRefs(ctx, caller, normSpec.SkillRefs); err != nil {
		return nil, nil, err
	}
	if err := s.checkSubagentCycles(ctx, caller.TenantID, in.ID, normSpec.SubagentRefs); err != nil {
		return nil, nil, err
	}

	owner, err := sharing.ValidateOwnerForCaller(caller, in.Owner)
	if err != nil {
		return nil, nil, err
	}
	grants := sharing.QualifyGrantsForCaller(caller, stampGrants(in.Grants, caller.PrincipalID, now))
	if err := sharing.ValidateGrantsForCaller(caller, owner, grants); err != nil {
		return nil, nil, err
	}
	vis, err := sharing.NormalizeVisibility(in.Visibility, len(grants) > 0)
	if err != nil {
		return nil, nil, err
	}

	if _, err := s.store.Get(ctx, caller.TenantID, KindSharedAgent, in.ID); err == nil {
		return nil, nil, ErrAlreadyExists
	} else if !errors.Is(err, resources.ErrNotFound) {
		return nil, nil, err
	}

	prov := sharing.NewProvenance(caller, now, forkedFrom)
	ver := &SharedAgentVersion{
		AgentID:    in.ID,
		TenantID:   caller.TenantID,
		Version:    verLabel,
		Digest:     digest,
		Spec:       normSpec,
		Notes:      in.Notes,
		Provenance: prov,
		Authorizer: authorizerFromCaller(caller),
	}
	verBytes, err := encodeAgentVersionRecord(ver)
	if err != nil {
		return nil, nil, err
	}
	verRecID := versionRecordID(in.ID, verLabel, digest)
	savedVer, err := s.store.Put(ctx, resources.Record{
		TenantID: caller.TenantID,
		Kind:     KindSharedAgentVersion,
		ID:       verRecID,
		Spec:     verBytes,
	}, 0)
	if err != nil {
		if errors.Is(err, resources.ErrConflict) {
			reread, rErr := s.store.Get(ctx, caller.TenantID, KindSharedAgentVersion, verRecID)
			if rErr != nil {
				return nil, nil, ErrAlreadyExists
			}
			rVer, dErr := decodeAgentVersionRecord(reread, caller.TenantID)
			if dErr != nil {
				return nil, nil, dErr
			}
			ver = rVer
			savedVer = reread
		} else {
			return nil, nil, err
		}
	}
	ver.Revision = savedVer.Revision

	ag := &SharedAgent{
		ID:            in.ID,
		TenantID:      caller.TenantID,
		Name:          normSpec.Name,
		Description:   normSpec.Description,
		Tags:          normSpec.Tags,
		Owner:         owner,
		Visibility:    vis,
		Grants:        grants,
		Provenance:    prov,
		LatestVersion: verLabel,
		LatestDigest:  digest,
		Versions: []VersionSummary{{
			Version:     verLabel,
			Digest:      digest,
			PublishedBy: caller.PrincipalID,
			PublishedAt: now,
			Notes:       in.Notes,
		}},
		UpdatedAt: now,
	}
	agBytes, err := json.Marshal(ag)
	if err != nil {
		return nil, nil, err
	}
	savedAg, err := s.store.Put(ctx, resources.Record{
		TenantID: caller.TenantID,
		Kind:     KindSharedAgent,
		ID:       in.ID,
		Spec:     agBytes,
	}, 0)
	if err != nil {
		// Never delete verRecID here: it is immutable and digest-addressed, so a
		// concurrent creator of the same (id, version, digest) may have just won
		// the parent Put and committed a reference to savedVer.
		if errors.Is(err, resources.ErrConflict) {
			return nil, nil, ErrAlreadyExists
		}
		return nil, nil, err
	}
	ag.Revision = savedAg.Revision
	return ag.Clone(), ver.Clone(), nil
}

// PublishVersion publishes a new immutable version of shared agent id (requires VerbManage).
func (s *Service) PublishVersion(ctx context.Context, caller sharing.Caller, id string, in PublishVersionInput, tierLookup ...TierLookup) (*SharedAgent, *SharedAgentVersion, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, nil, err
	}
	if !ValidSlug(id) {
		return nil, nil, ErrNotFound
	}
	if err := validateNotes(in.Notes); err != nil {
		return nil, nil, err
	}
	normSpec, err := ValidateAndNormalizeSpec(id, in.Spec)
	if err != nil {
		return nil, nil, err
	}
	digest, err := CanonicalDigest(normSpec)
	if err != nil {
		return nil, nil, err
	}
	var lookup TierLookup
	if len(tierLookup) > 0 {
		lookup = tierLookup[0]
	}

	now := s.now().UTC()
	agRec, err := s.store.Get(ctx, caller.TenantID, KindSharedAgent, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	ag, err := decodeAgentRecord(agRec, caller.TenantID)
	if err != nil {
		return nil, nil, err
	}
	latestTier, err := s.resolveTier(ctx, lookup, ag.ID, ag.LatestDigest)
	if err != nil {
		return nil, nil, err
	}
	dec := sharing.Authorize(caller, ag.TenantID, ag.Owner, ag.Visibility, ag.Grants, sharing.VerbManage, ag.LatestVersion, ag.LatestDigest, latestTier, s.tierRank, now)
	if !dec.Allowed {
		return nil, nil, fmt.Errorf("%w: %s", ErrForbidden, dec.Reason)
	}
	if in.ExpectedRevision != 0 && in.ExpectedRevision != ag.Revision {
		return nil, nil, ErrConflict
	}

	if err := s.verifyDelegateConnection(ctx, caller, normSpec.DelegateConnectionID, now); err != nil {
		return nil, nil, err
	}
	if err := s.verifyDelegateAgents(ctx, caller, normSpec.Delegation, lookup); err != nil {
		return nil, nil, err
	}
	if err := s.verifySkillRefs(ctx, caller, normSpec.SkillRefs); err != nil {
		return nil, nil, err
	}
	if err := s.checkSubagentCycles(ctx, caller.TenantID, id, normSpec.SubagentRefs); err != nil {
		return nil, nil, err
	}

	verLabel := in.Version
	if verLabel == "" {
		verLabel = nextVersionLabel(ag.Versions)
	} else if !sharing.ValidVersionLabel(verLabel) {
		return nil, nil, fmt.Errorf("%w: invalid version %q", ErrInvalid, verLabel)
	}

	for _, vs := range ag.Versions {
		if vs.Version == verLabel && vs.Digest != digest {
			return nil, nil, ErrVersionImmutable
		}
	}

	verRecID := versionRecordID(id, verLabel, digest)
	var publishedVer *SharedAgentVersion

	existingVerRec, err := s.store.Get(ctx, caller.TenantID, KindSharedAgentVersion, verRecID)
	switch {
	case err == nil:
		existingVer, decErr := decodeAgentVersionRecord(existingVerRec, caller.TenantID)
		if decErr != nil {
			return nil, nil, decErr
		}
		if existingVer.Digest != digest {
			return nil, nil, ErrVersionImmutable
		}
		publishedVer = existingVer
	case errors.Is(err, resources.ErrNotFound):
		prov := sharing.NewProvenance(caller, now, nil)
		newVer := &SharedAgentVersion{
			AgentID:    id,
			TenantID:   caller.TenantID,
			Version:    verLabel,
			Digest:     digest,
			Spec:       normSpec,
			Notes:      in.Notes,
			Provenance: prov,
			Authorizer: authorizerFromCaller(caller),
		}
		verBytes, mErr := encodeAgentVersionRecord(newVer)
		if mErr != nil {
			return nil, nil, mErr
		}
		savedVerRec, pErr := s.store.Put(ctx, resources.Record{
			TenantID: caller.TenantID,
			Kind:     KindSharedAgentVersion,
			ID:       verRecID,
			Spec:     verBytes,
		}, 0)
		if pErr != nil {
			if errors.Is(pErr, resources.ErrConflict) {
				reread, rErr := s.store.Get(ctx, caller.TenantID, KindSharedAgentVersion, verRecID)
				if rErr != nil {
					return nil, nil, ErrConflict
				}
				rVer, dErr := decodeAgentVersionRecord(reread, caller.TenantID)
				if dErr != nil {
					return nil, nil, dErr
				}
				if rVer.Digest != digest {
					return nil, nil, ErrVersionImmutable
				}
				publishedVer = rVer
			} else {
				return nil, nil, pErr
			}
		} else {
			newVer.Revision = savedVerRec.Revision
			publishedVer = newVer
		}
	default:
		return nil, nil, err
	}

	for attempt := 0; attempt < 16; attempt++ {
		curRec, gErr := s.store.Get(ctx, caller.TenantID, KindSharedAgent, id)
		if gErr != nil {
			if errors.Is(gErr, resources.ErrNotFound) {
				return nil, nil, ErrNotFound
			}
			return nil, nil, gErr
		}
		curAg, dErr := decodeAgentRecord(curRec, caller.TenantID)
		if dErr != nil {
			return nil, nil, dErr
		}
		if in.ExpectedRevision != 0 && curRec.Revision != in.ExpectedRevision {
			return nil, nil, ErrConflict
		}
		curTier, tErr := s.resolveTier(ctx, lookup, curAg.ID, curAg.LatestDigest)
		if tErr != nil {
			return nil, nil, tErr
		}
		reDec := sharing.Authorize(caller, curAg.TenantID, curAg.Owner, curAg.Visibility, curAg.Grants, sharing.VerbManage, curAg.LatestVersion, curAg.LatestDigest, curTier, s.tierRank, now)
		if !reDec.Allowed {
			return nil, nil, fmt.Errorf("%w: %s", ErrForbidden, reDec.Reason)
		}
		alreadyListed := false
		for _, vs := range curAg.Versions {
			if vs.Version == verLabel {
				if vs.Digest != digest {
					return nil, nil, ErrVersionImmutable
				}
				alreadyListed = true
				break
			}
		}
		if alreadyListed {
			return curAg.Clone(), publishedVer.Clone(), nil
		}
		curAg.Versions = append(curAg.Versions, VersionSummary{
			Version:     verLabel,
			Digest:      digest,
			PublishedBy: caller.PrincipalID,
			PublishedAt: now,
			Notes:       in.Notes,
		})
		curAg.LatestVersion = verLabel
		curAg.LatestDigest = digest
		curAg.Name = normSpec.Name
		curAg.Description = normSpec.Description
		curAg.Tags = normSpec.Tags
		curAg.UpdatedAt = now
		curAg.Revision = 0
		specBytes, mErr := json.Marshal(curAg)
		if mErr != nil {
			return nil, nil, mErr
		}
		savedRec, pErr := s.store.Put(ctx, resources.Record{
			TenantID: caller.TenantID,
			Kind:     KindSharedAgent,
			ID:       id,
			Spec:     specBytes,
		}, curRec.Revision)
		if errors.Is(pErr, resources.ErrConflict) {
			if in.ExpectedRevision != 0 {
				return nil, nil, ErrConflict
			}
			continue
		}
		if pErr != nil {
			return nil, nil, pErr
		}
		curAg.Revision = savedRec.Revision
		return curAg.Clone(), publishedVer.Clone(), nil
	}
	return nil, nil, ErrConflict
}

// CanReadVersion reports whether caller is authorized to read a specific
// published version/digest of ag at resolved trust tier.
func (s *Service) CanReadVersion(caller sharing.Caller, ag *SharedAgent, verLabel, digest, tier string) bool {
	if ag == nil {
		return false
	}
	if tier == "" {
		tier = "unverified"
	}
	return sharing.Authorize(caller, ag.TenantID, ag.Owner, ag.Visibility, ag.Grants, sharing.VerbRead, verLabel, digest, tier, s.tierRank, s.now().UTC()).Allowed
}

func (s *Service) canReadAgent(ctx context.Context, caller sharing.Caller, ag *SharedAgent, tierLookup TierLookup, now time.Time) (bool, error) {
	latestTier, err := s.resolveTier(ctx, tierLookup, ag.ID, ag.LatestDigest)
	if err != nil {
		return false, err
	}
	if dec := sharing.Authorize(caller, ag.TenantID, ag.Owner, ag.Visibility, ag.Grants, sharing.VerbRead, ag.LatestVersion, ag.LatestDigest, latestTier, s.tierRank, now); dec.Allowed {
		return true, nil
	}
	for _, vs := range ag.Versions {
		if vs.Version == ag.LatestVersion && vs.Digest == ag.LatestDigest {
			continue
		}
		verTier, tErr := s.resolveTier(ctx, tierLookup, ag.ID, vs.Digest)
		if tErr != nil {
			return false, tErr
		}
		if vDec := sharing.Authorize(caller, ag.TenantID, ag.Owner, ag.Visibility, ag.Grants, sharing.VerbRead, vs.Version, vs.Digest, verTier, s.tierRank, now); vDec.Allowed {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) resolveAgentVersion(ctx context.Context, tenantID string, ag *SharedAgent, selector string) (*SharedAgentVersion, error) {
	targetVer := selector
	if targetVer == "" {
		targetVer = ag.LatestVersion
	} else if targetVer == "latest" {
		hasLiteralLatest := false
		for _, vs := range ag.Versions {
			if vs.Version == "latest" {
				hasLiteralLatest = true
				break
			}
		}
		if !hasLiteralLatest {
			targetVer = ag.LatestVersion
		}
	}
	if strings.HasPrefix(targetVer, "sha256:") {
		if !sharing.ValidDigest(targetVer) {
			return nil, fmt.Errorf("%w: invalid digest %q", ErrInvalid, targetVer)
		}
		matched := ""
		for i := len(ag.Versions) - 1; i >= 0; i-- {
			if ag.Versions[i].Digest == targetVer {
				matched = ag.Versions[i].Version
				break
			}
		}
		if matched == "" {
			return nil, ErrVersionNotFound
		}
		targetVer = matched
	} else if !sharing.ValidVersionLabel(targetVer) {
		return nil, fmt.Errorf("%w: invalid version %q", ErrInvalid, targetVer)
	}
	var committed *VersionSummary
	for i := range ag.Versions {
		if ag.Versions[i].Version == targetVer {
			committed = &ag.Versions[i]
			break
		}
	}
	if committed == nil {
		return nil, ErrVersionNotFound
	}
	verRec, err := s.store.Get(ctx, tenantID, KindSharedAgentVersion, versionRecordID(ag.ID, targetVer, committed.Digest))
	if errors.Is(err, resources.ErrNotFound) {
		verRec, err = s.store.Get(ctx, tenantID, KindSharedAgentVersion, legacyVersionRecordID(ag.ID, targetVer))
	}
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, ErrVersionNotFound
		}
		return nil, err
	}
	ver, err := decodeAgentVersionRecord(verRec, tenantID)
	if err != nil {
		return nil, err
	}
	if ver.Digest != committed.Digest || (strings.HasPrefix(selector, "sha256:") && ver.Digest != selector) {
		return nil, ErrVersionNotFound
	}
	return ver, nil
}

// Get returns shared agent metadata when caller has VerbRead.
func (s *Service) Get(ctx context.Context, caller sharing.Caller, id string, tierLookup TierLookup) (*SharedAgent, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, err
	}
	if !ValidSlug(id) {
		return nil, ErrNotFound
	}
	rec, err := s.store.Get(ctx, caller.TenantID, KindSharedAgent, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	ag, err := decodeAgentRecord(rec, caller.TenantID)
	if err != nil {
		return nil, err
	}
	allowed, err := s.canReadAgent(ctx, caller, ag, tierLookup, s.now().UTC())
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrForbidden
	}
	return ag.Clone(), nil
}

// ResolveForInvoke resolves latest (empty), an exact version label, or an exact
// sha256:... digest of shared agent id and authorizes VerbInvoke against it.
func (s *Service) ResolveForInvoke(ctx context.Context, caller sharing.Caller, id, versionOrDigest string, tierLookup TierLookup) (*SharedAgent, *SharedAgentVersion, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, nil, err
	}
	if !ValidSlug(id) {
		return nil, nil, ErrNotFound
	}
	rec, err := s.store.Get(ctx, caller.TenantID, KindSharedAgent, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	ag, err := decodeAgentRecord(rec, caller.TenantID)
	if err != nil {
		return nil, nil, err
	}
	ver, err := s.resolveAgentVersion(ctx, caller.TenantID, ag, versionOrDigest)
	if err != nil {
		canRead, rErr := s.canReadAgent(ctx, caller, ag, tierLookup, s.now().UTC())
		if rErr != nil {
			return nil, nil, rErr
		}
		if !canRead {
			return nil, nil, ErrForbidden
		}
		return nil, nil, err
	}
	tier, err := s.resolveTier(ctx, tierLookup, ag.ID, ver.Digest)
	if err != nil {
		return nil, nil, err
	}
	dec := sharing.Authorize(caller, ag.TenantID, ag.Owner, ag.Visibility, ag.Grants, sharing.VerbInvoke, ver.Version, ver.Digest, tier, s.tierRank, s.now().UTC())
	if !dec.Allowed {
		return nil, nil, fmt.Errorf("%w: %s", ErrForbidden, dec.Reason)
	}
	return ag.Clone(), ver.Clone(), nil
}

// ListVisible returns all shared agents in caller.TenantID that caller is
// authorized to read and that match filter, ordered by agent ID.
func (s *Service) ListVisible(ctx context.Context, caller sharing.Caller, filter ListFilter, tierLookup TierLookup) ([]*SharedAgent, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, err
	}
	records, err := s.store.List(ctx, caller.TenantID, KindSharedAgent)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	qLower := strings.ToLower(strings.TrimSpace(filter.Query))
	out := make([]*SharedAgent, 0, len(records))
	for _, rec := range records {
		ag, decErr := decodeAgentRecord(rec, caller.TenantID)
		if decErr != nil {
			continue
		}
		if filter.OwnerPrincipalID != "" && ag.Owner.PrincipalID != filter.OwnerPrincipalID {
			continue
		}
		if filter.OwnerGroup != "" &&
			ag.Owner.Group != filter.OwnerGroup &&
			(caller.GroupSource == "" || ag.Owner.Group != sharing.QualifyGroup(caller.GroupSource, filter.OwnerGroup)) {
			continue
		}
		if filter.Visibility != "" && ag.Visibility != filter.Visibility {
			continue
		}
		tagMatch := true
		for k, v := range filter.Tags {
			if ag.Tags[k] != v {
				tagMatch = false
				break
			}
		}
		if !tagMatch {
			continue
		}
		if qLower != "" {
			haystack := strings.ToLower(ag.ID + " " + ag.Name + " " + ag.Description)
			if !strings.Contains(haystack, qLower) {
				continue
			}
		}
		allowed, aErr := s.canReadAgent(ctx, caller, ag, tierLookup, now)
		if aErr != nil {
			return nil, aErr
		}
		if allowed {
			out = append(out, ag.Clone())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// UpdateSharing updates visibility, grants, and optional ownership on shared
// agent id with mandatory optimistic concurrency control via expectedRevision.
func (s *Service) UpdateSharing(
	ctx context.Context,
	caller sharing.Caller,
	id string,
	expectedRevision uint64,
	visibility sharing.Visibility,
	grants []sharing.Grant,
	newOwner *sharing.Owner,
	tierLookup ...TierLookup,
) (*SharedAgent, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, err
	}
	if !ValidSlug(id) {
		return nil, ErrNotFound
	}
	if expectedRevision == 0 {
		return nil, fmt.Errorf("%w: expected_revision is required", ErrConflict)
	}
	var lookup TierLookup
	if len(tierLookup) > 0 {
		lookup = tierLookup[0]
	}
	rec, err := s.store.Get(ctx, caller.TenantID, KindSharedAgent, id)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	ag, err := decodeAgentRecord(rec, caller.TenantID)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	latestTier, err := s.resolveTier(ctx, lookup, ag.ID, ag.LatestDigest)
	if err != nil {
		return nil, err
	}
	dec := sharing.Authorize(caller, ag.TenantID, ag.Owner, ag.Visibility, ag.Grants, sharing.VerbManage, ag.LatestVersion, ag.LatestDigest, latestTier, s.tierRank, now)
	if !dec.Allowed {
		return nil, fmt.Errorf("%w: %s", ErrForbidden, dec.Reason)
	}
	if rec.Revision != expectedRevision {
		return nil, ErrConflict
	}

	originalOwner := ag.Owner
	targetOwner := ag.Owner
	if newOwner != nil {
		isHumanOwner := originalOwner.PrincipalID != "" && caller.PrincipalID == originalOwner.PrincipalID && caller.CallerKind != sharing.CallerAgent
		isHumanAdmin := caller.IsAdmin && caller.CallerKind != sharing.CallerAgent
		if !isHumanOwner && !isHumanAdmin {
			return nil, fmt.Errorf("%w: only the human owner or an administrator may transfer or modify ownership", ErrForbidden)
		}
		validatedOwner, oErr := sharing.ValidateOwnerForCaller(caller, *newOwner)
		if oErr != nil {
			return nil, oErr
		}
		targetOwner = validatedOwner
	}

	stampedGrants := sharing.QualifyGrantsForCaller(caller, stampGrants(grants, caller.PrincipalID, now))
	if err := sharing.ValidateGrantsForCaller(caller, originalOwner, stampedGrants); err != nil {
		return nil, err
	}
	vis, err := sharing.NormalizeVisibility(visibility, len(stampedGrants) > 0)
	if err != nil {
		return nil, err
	}

	ag.Owner = targetOwner
	ag.Visibility = vis
	ag.Grants = stampedGrants
	ag.UpdatedAt = now
	ag.Revision = 0
	specBytes, err := json.Marshal(ag)
	if err != nil {
		return nil, err
	}
	saved, err := s.store.Put(ctx, resources.Record{
		TenantID: caller.TenantID,
		Kind:     KindSharedAgent,
		ID:       id,
		Spec:     specBytes,
	}, expectedRevision)
	if err != nil {
		if errors.Is(err, resources.ErrConflict) {
			return nil, ErrConflict
		}
		return nil, err
	}
	ag.Revision = saved.Revision
	return ag.Clone(), nil
}

// Fork clones an authorized source shared agent version into a new shared agent
// owned by caller with full lineage provenance (requires VerbFork on source).
func (s *Service) Fork(ctx context.Context, caller sharing.Caller, sourceID string, in ForkInput, tierLookup TierLookup) (*SharedAgent, *SharedAgentVersion, error) {
	if err := s.requireCallerTenant(caller); err != nil {
		return nil, nil, err
	}
	if !ValidSlug(sourceID) {
		return nil, nil, ErrNotFound
	}
	srcRec, err := s.store.Get(ctx, caller.TenantID, KindSharedAgent, sourceID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	src, err := decodeAgentRecord(srcRec, caller.TenantID)
	if err != nil {
		return nil, nil, err
	}
	srcVer, err := s.resolveAgentVersion(ctx, caller.TenantID, src, in.SourceVersion)
	if err != nil {
		canRead, rErr := s.canReadAgent(ctx, caller, src, tierLookup, s.now().UTC())
		if rErr != nil {
			return nil, nil, rErr
		}
		if !canRead {
			return nil, nil, ErrForbidden
		}
		return nil, nil, err
	}
	tier, err := s.resolveTier(ctx, tierLookup, src.ID, srcVer.Digest)
	if err != nil {
		return nil, nil, err
	}
	if tier == "quarantined" {
		return nil, nil, fmt.Errorf("%w: quarantined shared agent cannot be forked", ErrForbidden)
	}
	if rank, ok := s.tierRank(tier); !ok || rank < 0 {
		return nil, nil, fmt.Errorf("%w: quarantined shared agent cannot be forked", ErrForbidden)
	}
	dec := sharing.Authorize(caller, src.TenantID, src.Owner, src.Visibility, src.Grants, sharing.VerbFork, srcVer.Version, srcVer.Digest, tier, s.tierRank, s.now().UTC())
	if !dec.Allowed {
		return nil, nil, fmt.Errorf("%w: %s", ErrForbidden, dec.Reason)
	}

	clonedSpec := srcVer.Spec.Clone()
	if in.NewName != "" {
		clonedSpec.Name = in.NewName
	}
	if in.Description != "" {
		clonedSpec.Description = in.Description
	}
	vis := in.Visibility
	if vis == "" && len(in.Grants) == 0 {
		vis = sharing.VisibilityPrivate
	}
	lineage := &sharing.LineageRef{
		ResourceKind:     KindSharedAgent,
		ResourceID:       sourceID,
		Version:          srcVer.Version,
		Digest:           srcVer.Digest,
		OwnerPrincipalID: src.Owner.PrincipalID,
	}
	return s.createWithLineage(ctx, caller, CreateInput{
		ID:         in.NewID,
		Version:    in.InitialVersion,
		Spec:       clonedSpec,
		Owner:      in.Owner,
		Visibility: vis,
		Grants:     in.Grants,
	}, lineage, tierLookup)
}
