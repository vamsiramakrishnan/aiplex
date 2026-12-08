package identityplex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/directory"
	"github.com/vamsiramakrishnan/aiplex/pkg/membership"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// GroupView is a fail-closed, source-qualified membership view produced by
// MembershipBroker. Unavailable views always leave Available=false and Groups=nil.
type GroupView struct {
	Available         bool                 `json:"available"`
	Source            string               `json:"source,omitempty"`
	LegacySource      string               `json:"legacy_source,omitempty"`
	Groups            []quotaplex.GroupRef `json:"groups,omitempty"`
	BareIDs           []string             `json:"bare_ids,omitempty"`
	ObservedAt        time.Time            `json:"observed_at,omitempty"`
	ExpiresAt         time.Time            `json:"expires_at,omitempty"`
	UnavailableReason string               `json:"unavailable_reason,omitempty"`
}

// ValidAt reports whether v is available and fresh at now.
func (v GroupView) ValidAt(now time.Time) bool {
	if !v.Available || v.Groups == nil || v.ObservedAt.IsZero() || v.ExpiresAt.IsZero() || now.IsZero() {
		return false
	}
	if v.ObservedAt.After(now) || !v.ExpiresAt.After(now) || !v.ExpiresAt.After(v.ObservedAt) {
		return false
	}
	return true
}

// Matches reports whether v contains ref at now, failing closed whenever
// Available == false or the evidence is expired.
func (v GroupView) Matches(ref quotaplex.GroupRef, now time.Time) bool {
	if !v.ValidAt(now) || ref.Source == "" || ref.ID == "" {
		return false
	}
	return slices.Contains(v.Groups, ref)
}

// ToQuotaMembership projects v into a quotaplex.Membership at now, failing
// closed whenever Available == false or the evidence is expired.
func (v GroupView) ToQuotaMembership(ref contracts.SnapshotRef, tenantID, subjectID string, now time.Time) (quotaplex.Membership, error) {
	if !v.ValidAt(now) {
		return quotaplex.Membership{}, membership.ErrUnavailable
	}
	if !membership.Text(ref.ID) || !membership.Text(ref.Version) || !membership.Text(tenantID) || !membership.Text(subjectID) {
		return quotaplex.Membership{}, membership.ErrInvalidEvidence
	}
	return quotaplex.Membership{
		Ref:       ref,
		TenantID:  tenantID,
		SubjectID: subjectID,
		Groups:    append([]quotaplex.GroupRef{}, v.Groups...),
		IssuedAt:  v.ObservedAt,
		ExpiresAt: v.ExpiresAt,
	}, nil
}

// LegacyMembershipSource computes the deterministic "source-<sha256>" legacy
// source identifier matching AIPlex's issuer+pool group namespacing.
func LegacyMembershipSource(issuer, poolID string) string {
	if issuer == "" || poolID == "" {
		return ""
	}
	raw, _ := json.Marshal([]string{issuer, poolID})
	digest := sha256.Sum256(raw)
	return "source-" + hex.EncodeToString(digest[:])
}

// MembershipBrokerConfig configures a MembershipBroker.
type MembershipBrokerConfig struct {
	Authority          membership.Authority
	AuthorityName      string
	AllowedSources     []string
	CacheTTL           time.Duration
	CacheCapacity      int
	MaxAge             time.Duration
	LegacySource       string
	DeriveLegacySource bool
	Clock              func() time.Time
}

// MembershipBroker wraps a primary membership.Authority (optionally cached in
// membership.Cache) and optionally attaches a secondary compatibility LegacySource
// ("source-<sha256>") during migration, failing closed on unavailability or expiry.
type MembershipBroker struct {
	authority          membership.Authority
	resolver           membership.Authority
	cache              *membership.Cache
	authorityName      string
	allowedSources     []string
	maxAge             time.Duration
	legacySource       string
	deriveLegacySource bool
	clock              func() time.Time
}

type namedAuthority interface {
	Name() string
	Source() string
}

type invalidatableAuthority interface {
	Invalidate(membership.Query, time.Time) error
}

// NewMembershipBroker validates cfg and builds a fail-closed MembershipBroker.
func NewMembershipBroker(cfg MembershipBrokerConfig) (*MembershipBroker, error) {
	if !membership.ValidAuthority(cfg.Authority) {
		return nil, fmt.Errorf("valid membership authority is required")
	}
	maxAge := cfg.MaxAge
	if maxAge == 0 {
		maxAge = 5 * time.Minute
	}
	if maxAge < time.Second || maxAge > 5*time.Minute {
		return nil, fmt.Errorf("membership max_age must be between 1s and 5m")
	}
	if cfg.CacheTTL < 0 || cfg.CacheTTL > 5*time.Minute {
		return nil, fmt.Errorf("membership cache TTL must be between 0 and 5m")
	}
	if cfg.LegacySource != "" && !membership.Text(cfg.LegacySource) {
		return nil, fmt.Errorf("invalid legacy_source")
	}
	var allowed []string
	for _, s := range cfg.AllowedSources {
		if !membership.Text(s) {
			return nil, fmt.Errorf("invalid allowed_sources entry")
		}
		if !slices.Contains(allowed, s) {
			allowed = append(allowed, s)
		}
	}
	authorityName := cfg.AuthorityName
	if na, ok := cfg.Authority.(namedAuthority); ok {
		if authorityName == "" {
			authorityName = na.Name()
		}
		if len(allowed) == 0 && na.Source() != "" {
			allowed = []string{na.Source()}
		}
	}
	if authorityName != "" && !membership.Text(authorityName) {
		return nil, fmt.Errorf("invalid authority_name")
	}

	resolver := cfg.Authority
	var cache *membership.Cache
	if cfg.CacheTTL > 0 {
		capSize := cfg.CacheCapacity
		if capSize == 0 {
			capSize = 1024
		}
		c, err := membership.NewCache(cfg.Authority, cfg.CacheTTL, capSize)
		if err != nil {
			return nil, err
		}
		cache = c
		resolver = c
	} else if c, ok := cfg.Authority.(*membership.Cache); ok {
		cache = c
	}

	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}

	return &MembershipBroker{
		authority:          cfg.Authority,
		resolver:           resolver,
		cache:              cache,
		authorityName:      authorityName,
		allowedSources:     allowed,
		maxAge:             maxAge,
		legacySource:       cfg.LegacySource,
		deriveLegacySource: cfg.DeriveLegacySource,
		clock:              clock,
	}, nil
}

func (b *MembershipBroker) now() time.Time {
	if b != nil && b.clock != nil {
		return b.clock().UTC()
	}
	return time.Now().UTC()
}

// Resolve queries the authoritative membership source and projects both
// native directory GroupRefs and (when configured) LegacySource compatibility
// GroupRefs, failing closed on any error or expired/invalid evidence.
func (b *MembershipBroker) Resolve(ctx context.Context, q membership.Query) (GroupView, error) {
	if err := ctx.Err(); err != nil {
		return GroupView{Available: false, UnavailableReason: "membership lookup was cancelled or timed out"}, err
	}
	if b == nil || b.resolver == nil {
		return GroupView{Available: false, UnavailableReason: "membership authority is not configured"}, membership.ErrUnavailable
	}
	if err := q.Validate(); err != nil {
		return GroupView{Available: false, UnavailableReason: "membership query is invalid"}, err
	}

	start := b.now()
	snap, err := b.resolver.Resolve(ctx, q, start)
	if err != nil {
		return GroupView{Available: false, UnavailableReason: safeMembershipReason(err)}, err
	}

	checked := b.now()
	if start.After(checked) {
		checked = start
	}
	authName := b.authorityName
	if authName == "" {
		authName = snap.Authority
	}
	sources := b.allowedSources
	if len(sources) == 0 {
		sources = snapshotSources(snap)
	}
	if !membership.Text(authName) || membership.Validate(snap, q, authName, sources, checked, b.maxAge) != nil {
		return GroupView{Available: false, UnavailableReason: "membership evidence is invalid or expired"}, membership.ErrInvalidEvidence
	}

	primarySource := ""
	if len(b.allowedSources) == 1 {
		primarySource = b.allowedSources[0]
	} else if len(snap.Groups) > 0 {
		primarySource = snap.Groups[0].Source
	} else if na, ok := b.authority.(namedAuthority); ok {
		primarySource = na.Source()
	}

	legacySource := b.legacySource
	if legacySource == "" && b.deriveLegacySource {
		legacySource = LegacyMembershipSource(q.Issuer, q.PoolID)
	}

	bareSeen := make(map[string]bool, len(snap.Groups))
	bareIDs := make([]string, 0, len(snap.Groups))
	refSeen := make(map[quotaplex.GroupRef]bool, len(snap.Groups)*2)
	refs := make([]quotaplex.GroupRef, 0, len(snap.Groups)*2)

	for _, g := range snap.Groups {
		if !bareSeen[g.ID] {
			bareSeen[g.ID] = true
			bareIDs = append(bareIDs, g.ID)
		}
		nativeRef := quotaplex.GroupRef{Source: g.Source, ID: g.ID}
		if !refSeen[nativeRef] {
			refSeen[nativeRef] = true
			refs = append(refs, nativeRef)
		}
		if legacySource != "" && legacySource != g.Source {
			legacyRef := quotaplex.GroupRef{Source: legacySource, ID: g.ID}
			if !refSeen[legacyRef] {
				refSeen[legacyRef] = true
				refs = append(refs, legacyRef)
			}
		}
	}
	sort.Strings(bareIDs)
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Source == refs[j].Source {
			return refs[i].ID < refs[j].ID
		}
		return refs[i].Source < refs[j].Source
	})

	return GroupView{
		Available:    true,
		Source:       primarySource,
		LegacySource: legacySource,
		Groups:       refs,
		BareIDs:      bareIDs,
		ObservedAt:   snap.IssuedAt.UTC(),
		ExpiresAt:    snap.ExpiresAt.UTC(),
	}, nil
}

// Invalidate fences cached membership entries for q when caching is enabled.
func (b *MembershipBroker) Invalidate(q membership.Query, notBefore time.Time) error {
	if b == nil {
		return membership.ErrUnavailable
	}
	if b.cache != nil {
		return b.cache.Invalidate(q, notBefore)
	}
	if inv, ok := b.authority.(invalidatableAuthority); ok {
		return inv.Invalidate(q, notBefore)
	}
	return q.Validate()
}

func snapshotSources(snap membership.Snapshot) []string {
	seen := make(map[string]bool, len(snap.Groups))
	var out []string
	for _, g := range snap.Groups {
		if membership.Text(g.Source) && !seen[g.Source] {
			seen[g.Source] = true
			out = append(out, g.Source)
		}
	}
	return out
}

func safeMembershipReason(err error) string {
	var de *directory.Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &de):
		return de.Reason
	case errors.Is(err, membership.ErrInvalidEvidence):
		return "the membership authority returned an invalid membership view"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "membership lookup was cancelled or timed out"
	default:
		return "authoritative membership is unavailable"
	}
}
