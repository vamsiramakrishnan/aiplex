package marketplace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// TrustEvaluator resolves earned trust summaries for tenant assets.
// *trust.Service satisfies this interface.
type TrustEvaluator interface {
	Evaluate(ctx context.Context, target trust.Target) (trust.Summary, error)
}

// CatalogOption configures a CatalogService.
type CatalogOption func(*CatalogService)

// WithSkillsService overrides the SkillsPlex service used to list skills.
func WithSkillsService(svc *skillsplex.Service) CatalogOption {
	return func(s *CatalogService) {
		s.skills = svc
	}
}

// WithAgentsService overrides the AgentPlex service used to list shared agents.
func WithAgentsService(svc *agentplex.Service) CatalogOption {
	return func(s *CatalogService) {
		s.agents = svc
	}
}

// WithTrustService wires an optional trust evaluator (for example *trust.Service).
func WithTrustService(eval TrustEvaluator) CatalogOption {
	return func(s *CatalogService) {
		s.trust = eval
	}
}

// WithPolicyChecker sets a default fail-closed admission PolicyChecker on CatalogService.
func WithPolicyChecker(fn PolicyChecker) CatalogOption {
	return func(s *CatalogService) {
		s.policyChecker = fn
	}
}

// WithClock overrides the clock used for sharing grant expiry checks.
func WithClock(now func() time.Time) CatalogOption {
	return func(s *CatalogService) {
		if now != nil {
			s.now = now
		}
	}
}

// CatalogService aggregates sanitized, sharing-authorized, policy-filtered
// assets across skills, shared agents, tool connections, and agent connections.
type CatalogService struct {
	store         resources.Store
	skills        *skillsplex.Service
	agents        *agentplex.Service
	trust         TrustEvaluator
	policyChecker PolicyChecker
	now           func() time.Time
}

// NewCatalogService constructs a CatalogService backed by store and options.
func NewCatalogService(store resources.Store, opts ...CatalogOption) *CatalogService {
	s := &CatalogService{
		store: store,
		now:   time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.store != nil {
		if s.skills == nil {
			s.skills = skillsplex.NewService(s.store, skillsplex.WithTierRank(trust.TierRank), skillsplex.WithClock(s.now))
		}
		if s.agents == nil {
			s.agents = agentplex.NewService(s.store, agentplex.WithTierRank(trust.TierRank), agentplex.WithClock(s.now))
		}
	}
	return s
}

type trustInfo struct {
	tier           string
	quarantined    bool
	score          *float64
	sampleCount    *int64
	distinctGroups *int64
}

type trustCache struct {
	eval    TrustEvaluator
	entries map[[3]string]trustInfo
}

func newTrustCache(eval TrustEvaluator) *trustCache {
	return &trustCache{
		eval:    eval,
		entries: make(map[[3]string]trustInfo),
	}
}

func (c *trustCache) resolve(
	ctx context.Context,
	tenantID, ledgerPlane, resourceID, digest string,
	owner sharing.Owner,
	prov sharing.Provenance,
) (trustInfo, error) {
	if c.eval == nil {
		return trustInfo{tier: trust.TierUnverified}, nil
	}
	key := [3]string{ledgerPlane, resourceID, digest}
	if cached, ok := c.entries[key]; ok {
		return cached, nil
	}
	sum, err := c.eval.Evaluate(ctx, trust.Target{
		TenantID:     tenantID,
		Plane:        ledgerPlane,
		ResourceID:   resourceID,
		TargetDigest: digest,
		Owner:        owner,
		Provenance:   prov,
	})
	if err != nil {
		return trustInfo{}, err
	}
	tier := sum.Tier
	if tier == "" {
		tier = trust.TierUnverified
	}
	info := trustInfo{
		tier:           tier,
		quarantined:    sum.Quarantined || tier == trust.TierQuarantined,
		score:          copyFloat64Ptr(sum.TrustScore),
		distinctGroups: copyInt64Ptr(sum.DistinctGroups),
	}
	ledgerKnown := true
	if hl, ok := c.eval.(interface{ HasLedger() bool }); ok {
		ledgerKnown = hl.HasLedger()
	}
	if digest != "" && (ledgerKnown || sum.TotalManagedUses > 0) {
		sc := sum.TotalManagedUses
		info.sampleCount = &sc
	}
	c.entries[key] = info
	return info, nil
}

// List returns a tenant-scoped, fail-closed, deterministically sorted and
// paginated catalog page matching q.
func (s *CatalogService) List(ctx context.Context, q CatalogQuery) (CatalogPage, error) {
	if err := ctx.Err(); err != nil {
		return CatalogPage{}, err
	}
	tenantID := strings.TrimSpace(q.TenantID)
	if tenantID == "" {
		return CatalogPage{}, fmt.Errorf("%w: tenant_id is required", sharing.ErrUnauthorized)
	}
	if strings.TrimSpace(q.Caller.TenantID) == "" || q.Caller.TenantID != tenantID {
		return CatalogPage{}, fmt.Errorf("%w: caller tenant mismatch", sharing.ErrForbidden)
	}

	plane := strings.TrimSpace(q.Plane)
	if plane != "" && !ValidPlane(plane) {
		return CatalogPage{}, fmt.Errorf("%w: unsupported plane %q", ErrInvalidQuery, q.Plane)
	}
	visFilter := sharing.Visibility(strings.TrimSpace(q.Visibility))
	if visFilter != "" && !sharing.ValidVisibility(visFilter) {
		return CatalogPage{}, fmt.Errorf("%w: invalid visibility %q", ErrInvalidQuery, q.Visibility)
	}
	minTier := strings.TrimSpace(q.MinTrustTier)
	if minTier != "" {
		if rank, ok := trust.TierRank(minTier); !ok || rank < 0 {
			return CatalogPage{}, fmt.Errorf("%w: invalid min_trust_tier %q", ErrInvalidQuery, q.MinTrustTier)
		}
	}
	if q.Limit < 0 || q.Offset < 0 {
		return CatalogPage{}, fmt.Errorf("%w: limit and offset must be non-negative", ErrInvalidQuery)
	}
	limit := q.Limit
	if limit == 0 {
		limit = DefaultLimit
	} else if limit > MaxLimit {
		limit = MaxLimit
	}
	offset := q.Offset

	// Delegated agents can never exercise operator privileges.
	isOperator := q.Caller.CallerKind != sharing.CallerAgent && (q.IsOperator || q.Caller.IsAdmin)
	includeUnadmitted := q.Caller.CallerKind != sharing.CallerAgent && q.IsOperator && q.IncludeUnadmitted

	effectiveCaller := q.Caller
	effectiveCaller.IsAdmin = isOperator

	now := time.Now().UTC()
	if s != nil && s.now != nil {
		now = s.now().UTC()
	}

	var trustEval TrustEvaluator
	if s != nil {
		trustEval = s.trust
	}
	tc := newTrustCache(trustEval)

	checkPolicy := func(planeName, id, kind string) (bool, error) {
		if s != nil && s.policyChecker != nil {
			allowed, err := s.policyChecker(ctx, planeName, id, kind)
			if err != nil {
				return false, err
			}
			if !allowed && !includeUnadmitted {
				return false, nil
			}
		}
		if q.PolicyFilter != nil {
			allowed, err := q.PolicyFilter(ctx, planeName, id, kind)
			if err != nil {
				return false, err
			}
			if !allowed && !includeUnadmitted {
				return false, nil
			}
		}
		return true, nil
	}

	var entries []CatalogEntry

	// 1. Skills (PlaneSkill / KindSkill).
	if (plane == "" || plane == PlaneSkill) && s != nil && s.skills != nil {
		skillEntries, err := s.collectSkills(ctx, tenantID, effectiveCaller, includeUnadmitted, visFilter, minTier, q.Tag, q.Query, now, tc, checkPolicy)
		if err != nil {
			return CatalogPage{}, err
		}
		entries = append(entries, skillEntries...)
	}

	// 2. Agents (PlaneAgent / KindSharedAgent + KindAgentConnection).
	if (plane == "" || plane == PlaneAgent) && s != nil {
		if s.agents != nil {
			sharedAgentEntries, err := s.collectSharedAgents(ctx, tenantID, effectiveCaller, includeUnadmitted, visFilter, minTier, q.Tag, q.Query, now, tc, checkPolicy)
			if err != nil {
				return CatalogPage{}, err
			}
			entries = append(entries, sharedAgentEntries...)
		}
		if s.store != nil {
			connAgentEntries, err := s.collectAgentConnections(ctx, tenantID, effectiveCaller, isOperator, includeUnadmitted, visFilter, minTier, q.Tag, q.Query, now, tc, checkPolicy)
			if err != nil {
				return CatalogPage{}, err
			}
			entries = append(entries, connAgentEntries...)
		}
	}

	// 3. Tools (PlaneTool / KindToolConnection).
	if (plane == "" || plane == PlaneTool) && s != nil && s.store != nil {
		toolEntries, err := s.collectToolConnections(ctx, tenantID, effectiveCaller, isOperator, includeUnadmitted, visFilter, minTier, q.Tag, q.Query, now, tc, checkPolicy)
		if err != nil {
			return CatalogPage{}, err
		}
		entries = append(entries, toolEntries...)
	}

	sort.Slice(entries, func(i, j int) bool {
		ri := tierSortRank(entries[i].TrustTier)
		rj := tierSortRank(entries[j].TrustTier)
		if ri != rj {
			return ri > rj
		}
		if entries[i].Name != entries[j].Name {
			return entries[i].Name < entries[j].Name
		}
		if entries[i].ID != entries[j].ID {
			return entries[i].ID < entries[j].ID
		}
		if entries[i].Plane != entries[j].Plane {
			return entries[i].Plane < entries[j].Plane
		}
		return entries[i].ResourceKind < entries[j].ResourceKind
	})

	total := len(entries)
	if offset >= total {
		return CatalogPage{
			Entries: []CatalogEntry{},
			Total:   total,
			Limit:   limit,
			Offset:  offset,
		}, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	pageEntries := make([]CatalogEntry, end-offset)
	copy(pageEntries, entries[offset:end])
	return CatalogPage{
		Entries: pageEntries,
		Total:   total,
		Limit:   limit,
		Offset:  offset,
	}, nil
}

func (s *CatalogService) collectSkills(
	ctx context.Context,
	tenantID string,
	caller sharing.Caller,
	includeUnadmitted bool,
	visFilter sharing.Visibility,
	minTier, tagFilter, queryFilter string,
	now time.Time,
	tc *trustCache,
	checkPolicy func(plane, id, kind string) (bool, error),
) ([]CatalogEntry, error) {
	ownerByID := make(map[string]sharing.Owner)
	provByID := make(map[string]sharing.Provenance)
	if s.store != nil {
		if recs, err := s.store.List(ctx, tenantID, skillsplex.KindSkill); err == nil {
			for _, rec := range recs {
				var meta struct {
					Owner      sharing.Owner      `json:"owner"`
					Provenance sharing.Provenance `json:"provenance"`
				}
				if json.Unmarshal(rec.Spec, &meta) == nil {
					ownerByID[rec.ID] = meta.Owner
					provByID[rec.ID] = meta.Provenance
				}
			}
		}
	}

	tierLookup := func(ctx context.Context, skillID, digest string) (string, error) {
		info, err := tc.resolve(ctx, tenantID, usageledger.PlaneSkills, skillID, digest, ownerByID[skillID], provByID[skillID])
		if err != nil {
			return "", err
		}
		return info.tier, nil
	}

	skills, err := s.skills.ListVisible(ctx, caller, skillsplex.ListFilter{}, tierLookup)
	if err != nil {
		return nil, err
	}

	out := make([]CatalogEntry, 0, len(skills))
	for _, sk := range skills {
		if sk == nil || sk.TenantID != tenantID {
			continue
		}
		vis := normalizeVisibility(sk.Visibility)
		if visFilter != "" && vis != visFilter {
			continue
		}
		tags := sanitizeTags(sk.Tags)
		if !matchesTagFilter(tags, tagFilter) {
			continue
		}
		if !matchesQueryFilter(sk.ID, sk.Name, sk.Description, nil, queryFilter) {
			continue
		}

		chosenVer, chosenDigest, info, ok, err := selectReadableSkillVersion(ctx, caller, sk, now, tc)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if info.quarantined && !includeUnadmitted {
			continue
		}
		if minTier != "" && !trust.MeetTier(info.tier, minTier) {
			continue
		}
		allowed, err := checkPolicy(PlaneSkill, sk.ID, skillsplex.KindSkill)
		if err != nil {
			return nil, err
		}
		if !allowed {
			continue
		}
		name := sk.Name
		if name == "" {
			name = sk.ID
		}
		out = append(out, CatalogEntry{
			ID:             sk.ID,
			Plane:          PlaneSkill,
			ResourceKind:   skillsplex.KindSkill,
			Name:           name,
			Description:    sk.Description,
			LatestVersion:  chosenVer,
			LatestDigest:   chosenDigest,
			Owner:          sk.Owner,
			Visibility:     vis,
			Tags:           tags,
			TrustTier:      info.tier,
			TrustScore:     copyFloat64Ptr(info.score),
			SampleCount:    copyInt64Ptr(info.sampleCount),
			DistinctGroups: copyInt64Ptr(info.distinctGroups),
		})
	}
	return out, nil
}

func selectReadableSkillVersion(
	ctx context.Context,
	caller sharing.Caller,
	sk *skillsplex.Skill,
	now time.Time,
	tc *trustCache,
) (string, string, trustInfo, bool, error) {
	latestInfo, err := tc.resolve(ctx, sk.TenantID, usageledger.PlaneSkills, sk.ID, sk.LatestDigest, sk.Owner, sk.Provenance)
	if err != nil {
		return "", "", trustInfo{}, false, err
	}
	if dec := sharing.Authorize(caller, sk.TenantID, sk.Owner, sk.Visibility, sk.Grants, sharing.VerbRead, sk.LatestVersion, sk.LatestDigest, latestInfo.tier, trust.TierRank, now); dec.Allowed {
		return sk.LatestVersion, sk.LatestDigest, latestInfo, true, nil
	}
	for i := len(sk.Versions) - 1; i >= 0; i-- {
		vs := sk.Versions[i]
		if vs.Version == sk.LatestVersion && vs.Digest == sk.LatestDigest {
			continue
		}
		vInfo, err := tc.resolve(ctx, sk.TenantID, usageledger.PlaneSkills, sk.ID, vs.Digest, sk.Owner, sk.Provenance)
		if err != nil {
			return "", "", trustInfo{}, false, err
		}
		if dec := sharing.Authorize(caller, sk.TenantID, sk.Owner, sk.Visibility, sk.Grants, sharing.VerbRead, vs.Version, vs.Digest, vInfo.tier, trust.TierRank, now); dec.Allowed {
			return vs.Version, vs.Digest, vInfo, true, nil
		}
	}
	return "", "", trustInfo{}, false, nil
}

func (s *CatalogService) collectSharedAgents(
	ctx context.Context,
	tenantID string,
	caller sharing.Caller,
	includeUnadmitted bool,
	visFilter sharing.Visibility,
	minTier, tagFilter, queryFilter string,
	now time.Time,
	tc *trustCache,
	checkPolicy func(plane, id, kind string) (bool, error),
) ([]CatalogEntry, error) {
	ownerByID := make(map[string]sharing.Owner)
	provByID := make(map[string]sharing.Provenance)
	if s.store != nil {
		if recs, err := s.store.List(ctx, tenantID, agentplex.KindSharedAgent); err == nil {
			for _, rec := range recs {
				var meta struct {
					Owner      sharing.Owner      `json:"owner"`
					Provenance sharing.Provenance `json:"provenance"`
				}
				if json.Unmarshal(rec.Spec, &meta) == nil {
					ownerByID[rec.ID] = meta.Owner
					provByID[rec.ID] = meta.Provenance
				}
			}
		}
	}

	tierLookup := func(ctx context.Context, agentID, digest string) (string, error) {
		info, err := tc.resolve(ctx, tenantID, usageledger.PlaneA2A, agentID, digest, ownerByID[agentID], provByID[agentID])
		if err != nil {
			return "", err
		}
		return info.tier, nil
	}

	agents, err := s.agents.ListVisible(ctx, caller, agentplex.ListFilter{}, tierLookup)
	if err != nil {
		return nil, err
	}

	out := make([]CatalogEntry, 0, len(agents))
	for _, ag := range agents {
		if ag == nil || ag.TenantID != tenantID {
			continue
		}
		vis := normalizeVisibility(ag.Visibility)
		if visFilter != "" && vis != visFilter {
			continue
		}
		tags := sanitizeTags(ag.Tags)
		if !matchesTagFilter(tags, tagFilter) {
			continue
		}
		if !matchesQueryFilter(ag.ID, ag.Name, ag.Description, nil, queryFilter) {
			continue
		}

		chosenVer, chosenDigest, info, ok, err := selectReadableAgentVersion(ctx, caller, ag, now, tc)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if info.quarantined && !includeUnadmitted {
			continue
		}
		if minTier != "" && !trust.MeetTier(info.tier, minTier) {
			continue
		}
		allowed, err := checkPolicy(PlaneAgent, ag.ID, agentplex.KindSharedAgent)
		if err != nil {
			return nil, err
		}
		if !allowed {
			continue
		}
		name := ag.Name
		if name == "" {
			name = ag.ID
		}
		out = append(out, CatalogEntry{
			ID:             ag.ID,
			Plane:          PlaneAgent,
			ResourceKind:   agentplex.KindSharedAgent,
			Name:           name,
			Description:    ag.Description,
			LatestVersion:  chosenVer,
			LatestDigest:   chosenDigest,
			Owner:          ag.Owner,
			Visibility:     vis,
			Tags:           tags,
			TrustTier:      info.tier,
			TrustScore:     copyFloat64Ptr(info.score),
			SampleCount:    copyInt64Ptr(info.sampleCount),
			DistinctGroups: copyInt64Ptr(info.distinctGroups),
		})
	}
	return out, nil
}

func selectReadableAgentVersion(
	ctx context.Context,
	caller sharing.Caller,
	ag *agentplex.SharedAgent,
	now time.Time,
	tc *trustCache,
) (string, string, trustInfo, bool, error) {
	latestInfo, err := tc.resolve(ctx, ag.TenantID, usageledger.PlaneA2A, ag.ID, ag.LatestDigest, ag.Owner, ag.Provenance)
	if err != nil {
		return "", "", trustInfo{}, false, err
	}
	if dec := sharing.Authorize(caller, ag.TenantID, ag.Owner, ag.Visibility, ag.Grants, sharing.VerbRead, ag.LatestVersion, ag.LatestDigest, latestInfo.tier, trust.TierRank, now); dec.Allowed {
		return ag.LatestVersion, ag.LatestDigest, latestInfo, true, nil
	}
	for i := len(ag.Versions) - 1; i >= 0; i-- {
		vs := ag.Versions[i]
		if vs.Version == ag.LatestVersion && vs.Digest == ag.LatestDigest {
			continue
		}
		vInfo, err := tc.resolve(ctx, ag.TenantID, usageledger.PlaneA2A, ag.ID, vs.Digest, ag.Owner, ag.Provenance)
		if err != nil {
			return "", "", trustInfo{}, false, err
		}
		if dec := sharing.Authorize(caller, ag.TenantID, ag.Owner, ag.Visibility, ag.Grants, sharing.VerbRead, vs.Version, vs.Digest, vInfo.tier, trust.TierRank, now); dec.Allowed {
			return vs.Version, vs.Digest, vInfo, true, nil
		}
	}
	return "", "", trustInfo{}, false, nil
}

type connectionACL struct {
	ConnectionID string             `json:"connection_id"`
	TenantID     string             `json:"tenant_id"`
	Owner        sharing.Owner      `json:"owner"`
	Visibility   sharing.Visibility `json:"visibility"`
	Grants       []sharing.Grant    `json:"grants"`
}

func loadConnectionACL(
	ctx context.Context,
	store resources.Store,
	tenantID, aclKind, connID string,
) (owner sharing.Owner, vis sharing.Visibility, grants []sharing.Grant, found bool, malformed bool, err error) {
	rec, err := store.Get(ctx, tenantID, aclKind, connID)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			return sharing.Owner{}, "", nil, false, false, nil
		}
		return sharing.Owner{}, "", nil, false, false, err
	}
	if rec.TenantID != tenantID || rec.Kind != aclKind || rec.ID != connID {
		return sharing.Owner{}, "", nil, true, true, nil
	}
	var acl connectionACL
	if err := json.Unmarshal(rec.Spec, &acl); err != nil || acl.TenantID != tenantID || acl.ConnectionID != connID {
		return sharing.Owner{}, "", nil, true, true, nil
	}
	return acl.Owner, acl.Visibility, acl.Grants, true, false, nil
}

func (s *CatalogService) collectAgentConnections(
	ctx context.Context,
	tenantID string,
	caller sharing.Caller,
	isOperator, includeUnadmitted bool,
	visFilter sharing.Visibility,
	minTier, tagFilter, queryFilter string,
	now time.Time,
	tc *trustCache,
	checkPolicy func(plane, id, kind string) (bool, error),
) ([]CatalogEntry, error) {
	records, err := s.store.List(ctx, tenantID, agentplex.KindAgentConnection)
	if err != nil {
		return nil, err
	}
	out := make([]CatalogEntry, 0, len(records))
	for _, rec := range records {
		if rec.TenantID != tenantID || rec.Kind != agentplex.KindAgentConnection {
			continue
		}
		var spec struct {
			ID           string               `json:"id"`
			TenantID     string               `json:"tenant_id"`
			Name         string               `json:"name"`
			Description  string               `json:"description"`
			Provider     cloudagents.Provider `json:"provider"`
			AgentID      string               `json:"agent_id"`
			APIVersion   string               `json:"api_version"`
			Tags         map[string]string    `json:"tags"`
			Capabilities []string             `json:"capabilities"`
			Owner        sharing.Owner        `json:"owner"`
			Visibility   sharing.Visibility   `json:"visibility"`
			Grants       []sharing.Grant      `json:"grants"`
		}
		if err := json.Unmarshal(rec.Spec, &spec); err != nil {
			continue
		}
		if spec.TenantID != "" && spec.TenantID != tenantID {
			continue
		}
		if spec.ID != "" && spec.ID != rec.ID {
			continue
		}

		owner, vis, grants := spec.Owner, spec.Visibility, spec.Grants
		aclOwner, aclVis, aclGrants, found, malformed, aclErr := loadConnectionACL(ctx, s.store, tenantID, KindAgentConnectionACL, rec.ID)
		if aclErr != nil {
			return nil, aclErr
		}
		if malformed && !isOperator {
			continue
		}
		if found && !malformed {
			owner, vis, grants = aclOwner, aclVis, aclGrants
		}
		vis = normalizeVisibility(vis)

		digest := canonicalSpecDigest(rec.Spec)
		info, err := tc.resolve(ctx, tenantID, usageledger.PlaneA2A, rec.ID, digest, owner, sharing.Provenance{})
		if err != nil {
			return nil, err
		}
		dec := sharing.Authorize(caller, tenantID, owner, vis, grants, sharing.VerbRead, spec.APIVersion, digest, info.tier, trust.TierRank, now)
		if !dec.Allowed {
			continue
		}
		if info.quarantined && !includeUnadmitted {
			continue
		}
		if minTier != "" && !trust.MeetTier(info.tier, minTier) {
			continue
		}
		if visFilter != "" && vis != visFilter {
			continue
		}

		name := strings.TrimSpace(spec.Name)
		if name == "" {
			name = rec.ID
		}
		tags := sanitizeTags(spec.Tags)
		if !matchesTagFilter(tags, tagFilter) {
			continue
		}
		caps := sanitizeCapabilities(spec.Capabilities)
		if len(caps) == 0 {
			caps = agentProviderCapabilities(spec.Provider, spec.AgentID)
		}
		if !matchesQueryFilter(rec.ID, name, spec.Description, caps, queryFilter) {
			continue
		}
		allowed, err := checkPolicy(PlaneAgent, rec.ID, agentplex.KindAgentConnection)
		if err != nil {
			return nil, err
		}
		if !allowed {
			continue
		}

		out = append(out, CatalogEntry{
			ID:             rec.ID,
			Plane:          PlaneAgent,
			ResourceKind:   agentplex.KindAgentConnection,
			Name:           name,
			Description:    spec.Description,
			LatestVersion:  spec.APIVersion,
			LatestDigest:   digest,
			Owner:          owner,
			Visibility:     vis,
			Tags:           tags,
			TrustTier:      info.tier,
			TrustScore:     copyFloat64Ptr(info.score),
			SampleCount:    copyInt64Ptr(info.sampleCount),
			DistinctGroups: copyInt64Ptr(info.distinctGroups),
			Capabilities:   caps,
		})
	}
	return out, nil
}

func (s *CatalogService) collectToolConnections(
	ctx context.Context,
	tenantID string,
	caller sharing.Caller,
	isOperator, includeUnadmitted bool,
	visFilter sharing.Visibility,
	minTier, tagFilter, queryFilter string,
	now time.Time,
	tc *trustCache,
	checkPolicy func(plane, id, kind string) (bool, error),
) ([]CatalogEntry, error) {
	records, err := s.store.List(ctx, tenantID, KindToolConnection)
	if err != nil {
		return nil, err
	}
	out := make([]CatalogEntry, 0, len(records))
	for _, rec := range records {
		if rec.TenantID != tenantID || rec.Kind != KindToolConnection {
			continue
		}
		// Decode strictly an allowlist of safe metadata fields; never touch
		// auth, secret_ref, client_secret_ref, identity_ref, or endpoint URLs.
		var spec struct {
			ID          string             `json:"id"`
			Name        string             `json:"name"`
			Description string             `json:"description"`
			Tags        map[string]string  `json:"tags"`
			Owner       sharing.Owner      `json:"owner"`
			Visibility  sharing.Visibility `json:"visibility"`
			Grants      []sharing.Grant    `json:"grants"`
			Execution   *struct {
				AllowedTools []string `json:"allowed_tools"`
			} `json:"execution"`
			Tools      *toolexec.ToolPolicy `json:"tools"`
			Provenance *struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"provenance"`
		}
		if err := json.Unmarshal(rec.Spec, &spec); err != nil {
			continue
		}
		if spec.ID != "" && spec.ID != rec.ID {
			continue
		}

		owner, vis, grants := spec.Owner, spec.Visibility, spec.Grants
		aclOwner, aclVis, aclGrants, found, malformed, aclErr := loadConnectionACL(ctx, s.store, tenantID, KindToolConnectionACL, rec.ID)
		if aclErr != nil {
			return nil, aclErr
		}
		if malformed && !isOperator {
			continue
		}
		if found && !malformed {
			owner, vis, grants = aclOwner, aclVis, aclGrants
		}
		vis = normalizeVisibility(vis)

		var version string
		if spec.Provenance != nil {
			version = spec.Provenance.Version
		}
		digest := canonicalSpecDigest(rec.Spec)
		info, err := tc.resolve(ctx, tenantID, usageledger.PlaneMCP, rec.ID, digest, owner, sharing.Provenance{})
		if err != nil {
			return nil, err
		}
		dec := sharing.Authorize(caller, tenantID, owner, vis, grants, sharing.VerbRead, version, digest, info.tier, trust.TierRank, now)
		if !dec.Allowed {
			continue
		}
		if info.quarantined && !includeUnadmitted {
			continue
		}
		if minTier != "" && !trust.MeetTier(info.tier, minTier) {
			continue
		}
		if visFilter != "" && vis != visFilter {
			continue
		}

		name := strings.TrimSpace(spec.Name)
		if name == "" && spec.Provenance != nil {
			name = strings.TrimSpace(spec.Provenance.Name)
		}
		if name == "" {
			name = rec.ID
		}
		tags := sanitizeTags(spec.Tags)
		if !matchesTagFilter(tags, tagFilter) {
			continue
		}
		var allowedTools []string
		if spec.Execution != nil {
			allowedTools = spec.Execution.AllowedTools
		}
		caps := extractToolCapabilities(allowedTools, spec.Tools)
		if !matchesQueryFilter(rec.ID, name, spec.Description, caps, queryFilter) {
			continue
		}
		allowed, err := checkPolicy(PlaneTool, rec.ID, KindToolConnection)
		if err != nil {
			return nil, err
		}
		if !allowed {
			continue
		}

		out = append(out, CatalogEntry{
			ID:             rec.ID,
			Plane:          PlaneTool,
			ResourceKind:   KindToolConnection,
			Name:           name,
			Description:    spec.Description,
			LatestVersion:  version,
			LatestDigest:   digest,
			Owner:          owner,
			Visibility:     vis,
			Tags:           tags,
			TrustTier:      info.tier,
			TrustScore:     copyFloat64Ptr(info.score),
			SampleCount:    copyInt64Ptr(info.sampleCount),
			DistinctGroups: copyInt64Ptr(info.distinctGroups),
			Capabilities:   caps,
		})
	}
	return out, nil
}

func extractToolCapabilities(allowedTools []string, policy *toolexec.ToolPolicy) []string {
	var raw []string
	if len(allowedTools) > 0 {
		raw = allowedTools
	} else if policy != nil && len(policy.Allow) > 0 {
		raw = policy.Allow
	}
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, name := range raw {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if policy != nil && !policy.Permits(name) {
			continue
		}
		if isSensitiveKey(name) {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeCapabilities(caps []string) []string {
	if len(caps) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(caps))
	out := make([]string, 0, len(caps))
	for _, c := range caps {
		c = strings.TrimSpace(c)
		if c == "" || isSensitiveKey(c) {
			continue
		}
		if _, dup := seen[c]; dup {
			continue
		}
		seen[c] = struct{}{}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func agentProviderCapabilities(provider cloudagents.Provider, agentID string) []string {
	switch provider {
	case cloudagents.GoogleRuntime:
		return []string{"query", "stream-query"}
	case cloudagents.GeminiEnterprise:
		return []string{"assist", "stream-assist", "search", "answer", "converse"}
	case cloudagents.BedrockAgent, cloudagents.AgentCoreRuntime:
		return []string{"invoke"}
	case cloudagents.FoundryAgent:
		if agentID != "" {
			return []string{"agent-responses"}
		}
		return []string{"responses"}
	case cloudagents.CopilotStudio:
		return []string{"start-conversation", "send-activity", "get-activities"}
	case cloudagents.ProviderA2A:
		return []string{"send", "send-subscribe", "get", "cancel", "card"}
	default:
		return nil
	}
}

func normalizeVisibility(v sharing.Visibility) sharing.Visibility {
	if v == "" {
		return sharing.VisibilityPrivate
	}
	return v
}

func isSensitiveKey(k string) bool {
	lower := strings.ToLower(strings.TrimSpace(k))
	switch lower {
	case "auth", "secret", "secrets", "secret_ref", "identity_ref", "api_key",
		"client_secret", "client_secret_ref", "password", "token", "access_token",
		"refresh_token", "private_key", "credential", "credentials", "authorization":
		return true
	}
	for _, frag := range []string{"secret", "password", "credential", "private_key", "api_key", "identity_ref", "access_token", "refresh_token"} {
		if strings.Contains(lower, frag) {
			return true
		}
	}
	return false
}

func sanitizeTags(tags map[string]string) map[string]string {
	if len(tags) == 0 {
		return nil
	}
	out := make(map[string]string, len(tags))
	for k, v := range tags {
		if isSensitiveKey(k) {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func matchesTagFilter(tags map[string]string, raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return true
	}
	if len(tags) == 0 {
		return false
	}
	if k, v, ok := strings.Cut(raw, "="); ok {
		val, exists := tags[strings.TrimSpace(k)]
		return exists && val == strings.TrimSpace(v)
	}
	if k, v, ok := strings.Cut(raw, ":"); ok {
		val, exists := tags[strings.TrimSpace(k)]
		return exists && val == strings.TrimSpace(v)
	}
	val, exists := tags[raw]
	return exists && val != "" && !strings.EqualFold(val, "false")
}

func matchesQueryFilter(id, name, desc string, caps []string, raw string) bool {
	q := strings.ToLower(strings.TrimSpace(raw))
	if q == "" {
		return true
	}
	if strings.Contains(strings.ToLower(id), q) ||
		strings.Contains(strings.ToLower(name), q) ||
		strings.Contains(strings.ToLower(desc), q) {
		return true
	}
	for _, c := range caps {
		if strings.Contains(strings.ToLower(c), q) {
			return true
		}
	}
	return false
}

func tierSortRank(tier string) int {
	if tier == "" {
		tier = trust.TierUnverified
	}
	if rank, ok := trust.TierRank(tier); ok {
		return rank
	}
	return -2
}

func canonicalSpecDigest(rawSpec []byte) string {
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

func copyFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
