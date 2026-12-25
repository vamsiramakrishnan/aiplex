// Package trust computes deterministic, Sybil-resistant, digest-pinned earned
// trust tiers and scores from managed AIPlex usage ledger telemetry, operator
// attestations, and automatic/manual quarantine state.
package trust

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Trust tiers in strict ascending rank order.
const (
	TierQuarantined = "quarantined" // -1
	TierUnverified  = "unverified"  //  0
	TierEmerging    = "emerging"    //  1
	TierTrusted     = "trusted"     //  2
	TierVerified    = "verified"    //  3
)

// Resource kinds persisted in pkg/resources.Store.
const (
	KindTrustAttestation = "trust-attestation"
	KindTrustQuarantine  = "trust-quarantine"
)

// WilsonZ95 is the standard normal quantile for a 95% two-sided (97.5% one-sided) Wilson interval.
const WilsonZ95 = 1.959963984540054

// MaxLedgerScanRecords bounds the ledger records scanned for a single trust evaluation.
const MaxLedgerScanRecords = 200_000

var (
	ErrUnauthorized = errors.New("trust: operator privileges required")
	ErrInvalid      = errors.New("trust: invalid trust target or parameters")
	ErrNotFound     = errors.New("trust: record not found")
)

// TierRank maps a trust tier to its integer rank:
// quarantined (-1) < unverified (0) < emerging (1) < trusted (2) < verified (3).
func TierRank(tier string) (int, bool) {
	switch tier {
	case TierQuarantined:
		return -1, true
	case TierUnverified:
		return 0, true
	case TierEmerging:
		return 1, true
	case TierTrusted:
		return 2, true
	case TierVerified:
		return 3, true
	default:
		return 0, false
	}
}

// MeetTier reports whether actual meets or exceeds required.
// Whenever actual == TierQuarantined, MeetTier returns false unconditionally.
func MeetTier(actual, required string) bool {
	if actual == TierQuarantined {
		return false
	}
	aRank, okA := TierRank(actual)
	if !okA || aRank < 0 {
		return false
	}
	if required == "" {
		return true
	}
	rRank, okR := TierRank(required)
	if !okR || rRank < 0 {
		return false
	}
	return aRank >= rRank
}

// RecordKey computes the canonical resources.Store ID for an attestation or
// quarantine record: hex(sha256(plane + "\x00" + resourceID + "\x00" + digest)).
func RecordKey(plane, resourceID, digest string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(plane))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(resourceID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(digest))
	return hex.EncodeToString(h.Sum(nil))
}

// WilsonLowerBound95 computes the exact Wilson 95% score lower bound over
// successes and total trials n (z = 1.959963984540054). Returns (0, false) when
// n <= 0 or successes is out of [0, n].
func WilsonLowerBound95(successes, n int64) (float64, bool) {
	if n <= 0 || successes < 0 || successes > n {
		return 0, false
	}
	fn := float64(n)
	phat := float64(successes) / fn
	z2 := WilsonZ95 * WilsonZ95
	denom := 1.0 + z2/fn
	inner := (phat*(1.0-phat) + z2/(4.0*fn)) / fn
	if inner < 0 {
		inner = 0
	}
	lower := (phat + z2/(2.0*fn) - WilsonZ95*math.Sqrt(inner)) / denom
	if lower < 0 {
		lower = 0
	}
	if lower > 1 {
		lower = 1
	}
	return lower, true
}

// Policy configures Sybil caps, quarantine triggers, and tier promotion thresholds.
type Policy struct {
	MaxUsesPerPrincipalPerDay     int     `json:"max_uses_per_principal_per_day"`
	ExcludeOwnerFromPeerCount     bool    `json:"exclude_owner_from_peer_count"`
	NegativeFeedbackPenalty       int64   `json:"negative_feedback_penalty"`
	QuarantineNegativePrincipals  int64   `json:"quarantine_negative_principals"`
	EmergingMinUses               int64   `json:"emerging_min_uses"`
	EmergingMinNonOwnerPrincipals int64   `json:"emerging_min_non_owner_principals"`
	EmergingMinWilson             float64 `json:"emerging_min_wilson"`
	TrustedMinUses                int64   `json:"trusted_min_uses"`
	TrustedMinNonOwnerPrincipals  int64   `json:"trusted_min_non_owner_principals"`
	TrustedMinWorkforceUsers      int64   `json:"trusted_min_workforce_users"`
	TrustedMinWilson              float64 `json:"trusted_min_wilson"`
}

// DefaultPolicy returns the standard AIPlex trust evaluation policy.
func DefaultPolicy() Policy {
	return Policy{
		MaxUsesPerPrincipalPerDay:     5,
		ExcludeOwnerFromPeerCount:     true,
		NegativeFeedbackPenalty:       2,
		QuarantineNegativePrincipals:  3,
		EmergingMinUses:               5,
		EmergingMinNonOwnerPrincipals: 2,
		EmergingMinWilson:             0.50,
		TrustedMinUses:                20,
		TrustedMinNonOwnerPrincipals:  5,
		TrustedMinWorkforceUsers:      0,
		TrustedMinWilson:              0.75,
	}
}

func (p Policy) normalized() Policy {
	def := DefaultPolicy()
	if p == (Policy{}) {
		return def
	}
	out := p
	if out.MaxUsesPerPrincipalPerDay <= 0 {
		out.MaxUsesPerPrincipalPerDay = def.MaxUsesPerPrincipalPerDay
	}
	if out.NegativeFeedbackPenalty <= 0 {
		out.NegativeFeedbackPenalty = def.NegativeFeedbackPenalty
	}
	if out.QuarantineNegativePrincipals <= 0 {
		out.QuarantineNegativePrincipals = def.QuarantineNegativePrincipals
	}
	if out.EmergingMinUses <= 0 {
		out.EmergingMinUses = def.EmergingMinUses
	}
	if out.EmergingMinNonOwnerPrincipals <= 0 {
		out.EmergingMinNonOwnerPrincipals = def.EmergingMinNonOwnerPrincipals
	}
	if out.EmergingMinWilson <= 0 {
		out.EmergingMinWilson = def.EmergingMinWilson
	}
	if out.TrustedMinUses <= 0 {
		out.TrustedMinUses = def.TrustedMinUses
	}
	if out.TrustedMinNonOwnerPrincipals <= 0 {
		out.TrustedMinNonOwnerPrincipals = def.TrustedMinNonOwnerPrincipals
	}
	if out.TrustedMinWilson <= 0 {
		out.TrustedMinWilson = def.TrustedMinWilson
	}
	return out
}

// Summary holds the complete deterministic trust evaluation for one resource digest.
// Unknown ratios/scores on zero attempts are nil (omitted in JSON), never zero.
type Summary struct {
	Tier                       string   `json:"tier"`
	Digest                     string   `json:"digest,omitempty"`
	Attested                   bool     `json:"attested"`
	AttestedBy                 string   `json:"attested_by,omitempty"`
	Quarantined                bool     `json:"quarantined"`
	QuarantineReason           string   `json:"quarantine_reason,omitempty"`
	TotalManagedUses           int64    `json:"total_managed_uses"`
	DeduplicatedUses           int64    `json:"deduplicated_uses"`
	SelfUses                   int64    `json:"self_uses"`
	DistinctPrincipals         int64    `json:"distinct_principals"`
	DistinctNonOwnerPrincipals int64    `json:"distinct_non_owner_principals"`
	DistinctWorkforceUsers     int64    `json:"distinct_workforce_users"`
	DistinctGroups             *int64   `json:"distinct_groups,omitempty"`
	Errors                     int64    `json:"errors"`
	Denied                     int64    `json:"denied"`
	ConsecutiveErrors          int64    `json:"consecutive_errors"`
	SuccessRate                *float64 `json:"success_rate,omitempty"`
	WilsonLowerBound           *float64 `json:"wilson_lower_bound,omitempty"`
	TrustScore                 *float64 `json:"trust_score,omitempty"`
	PositiveFeedbackPrincipals int64    `json:"positive_feedback_principals"`
	NegativeFeedbackPrincipals int64    `json:"negative_feedback_principals"`
	ReportedUsesAdvisory       int64    `json:"reported_uses_advisory"`
	PriorLineageUses           int64    `json:"prior_lineage_uses"`
}

// ToolPolicyFacts converts Summary into toolpolicy.TrustFacts for CEL policy evaluation.
func (s Summary) ToolPolicyFacts() toolpolicy.TrustFacts {
	out := toolpolicy.TrustFacts{
		Tier:                       s.Tier,
		Digest:                     s.Digest,
		Attested:                   s.Attested,
		Quarantined:                s.Quarantined,
		DeduplicatedUses:           s.DeduplicatedUses,
		DistinctPrincipals:         s.DistinctPrincipals,
		DistinctNonOwnerPrincipals: s.DistinctNonOwnerPrincipals,
	}
	if s.DistinctGroups != nil {
		v := *s.DistinctGroups
		out.DistinctGroups = &v
	}
	if s.SuccessRate != nil {
		v := *s.SuccessRate
		out.SuccessRate = &v
	}
	if s.WilsonLowerBound != nil {
		v := *s.WilsonLowerBound
		out.WilsonLowerBound = &v
	}
	if s.TrustScore != nil {
		v := *s.TrustScore
		out.TrustScore = &v
	}
	return out
}

// Target identifies the exact tenant resource digest being evaluated.
type Target struct {
	TenantID     string
	Plane        string
	ResourceID   string
	TargetDigest string
	Owner        sharing.Owner
	Provenance   sharing.Provenance
}

// Option configures a Service.
type Option func(*Service)

// WithPolicy overrides the trust evaluation Policy.
func WithPolicy(p Policy) Option {
	return func(s *Service) {
		s.policy = p.normalized()
	}
}

// WithFeedbackStore wires a usageledger.FeedbackStore for per-principal feedback signals.
func WithFeedbackStore(fb usageledger.FeedbackStore) Option {
	return func(s *Service) {
		s.feedback = fb
	}
}

// WithClock overrides the service clock for deterministic testing.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// Verdict describes an automatic quarantine triggered during Evaluate.
type Verdict struct {
	Reason  string
	Summary Summary
}

// WithOnAutoQuarantine registers an optional hook invoked when Evaluate
// transitions a resource into automatic quarantine.
func WithOnAutoQuarantine(fn func(ctx context.Context, target Target, verdict Verdict)) Option {
	return func(s *Service) {
		s.OnAutoQuarantine = fn
	}
}

// Service evaluates earned trust and manages attestations and quarantines.
type Service struct {
	ledger           usageledger.Store
	feedback         usageledger.FeedbackStore
	resources        resources.Store
	policy           Policy
	now              func() time.Time
	OnAutoQuarantine func(ctx context.Context, target Target, verdict Verdict)
}

// Evaluator aliases Service for callers using trust.Evaluator naming.
type Evaluator = Service

// NewService creates a trust evaluation service over ledger and resources.Store.
func NewService(ledger usageledger.Store, resStore resources.Store, opts ...Option) *Service {
	s := &Service{
		ledger:    ledger,
		resources: resStore,
		policy:    DefaultPolicy(),
		now:       time.Now,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// NewEvaluator is an alias for NewService.
func NewEvaluator(ledger usageledger.Store, resStore resources.Store, opts ...Option) *Evaluator {
	return NewService(ledger, resStore, opts...)
}

// HasLedger reports whether this trust service is backed by a usage ledger.
func (s *Service) HasLedger() bool {
	return s != nil && s.ledger != nil
}

func (s *Service) scanResourceRecords(ctx context.Context, tenantID, plane, resourceID string) (managed []usageledger.Record, reportedCount int64, err error) {
	if s.ledger == nil {
		return nil, 0, nil
	}
	seen := make(map[string]bool)

	collectManaged := func(f usageledger.Filter) error {
		cursor := ""
		for {
			page, lErr := s.ledger.List(ctx, tenantID, usageledger.Query{
				Filter: f,
				Limit:  usageledger.MaxLimit,
				Cursor: cursor,
			})
			if lErr != nil {
				return lErr
			}
			for _, r := range page.Records {
				if r.ResourceID != resourceID || r.Source != usageledger.SourceManaged || seen[r.ID] {
					continue
				}
				seen[r.ID] = true
				managed = append(managed, r)
				if len(managed) >= MaxLedgerScanRecords {
					return nil
				}
			}
			if page.NextCursor == "" {
				return nil
			}
			cursor = page.NextCursor
		}
	}

	if err := collectManaged(usageledger.Filter{
		Plane:      plane,
		ResourceID: resourceID,
		Source:     usageledger.SourceManaged,
	}); err != nil {
		return nil, 0, err
	}

	// Separately count advisory reported records for this exact ResourceID so
	// reported floods can never displace managed trust history.
	repCursor := ""
	seenRep := make(map[string]bool)
	for {
		page, rErr := s.ledger.List(ctx, tenantID, usageledger.Query{
			Filter: usageledger.Filter{
				Plane:      plane,
				ResourceID: resourceID,
				Source:     usageledger.SourceReported,
			},
			Limit:  usageledger.MaxLimit,
			Cursor: repCursor,
		})
		if rErr != nil {
			return nil, 0, rErr
		}
		for _, r := range page.Records {
			if r.ResourceID != resourceID || r.Source != usageledger.SourceReported || seenRep[r.ID] {
				continue
			}
			seenRep[r.ID] = true
			reportedCount++
			if reportedCount >= MaxLedgerScanRecords {
				break
			}
		}
		if page.NextCursor == "" || reportedCount >= MaxLedgerScanRecords {
			break
		}
		repCursor = page.NextCursor
	}

	// Ensure deterministic newest-first order (StartedAt desc, ID desc).
	slices.SortFunc(managed, func(a, b usageledger.Record) int {
		if a.ID == b.ID {
			return 0
		}
		if usageledger.Less(a, b) {
			return -1
		}
		return 1
	})
	return managed, reportedCount, nil
}

// count tallies the calls of one version and what people said about them. lineage is the
// number of calls of the resource's other versions.
func (s *Service) count(ctx context.Context, target Target, policy Policy) (t *tally, lineage, reported int64, err error) {
	records, reported, err := s.scanResourceRecords(ctx, target.TenantID, target.Plane, target.ResourceID)
	if err != nil {
		return nil, 0, 0, err
	}
	t = newTally()
	var used []string
	for _, r := range slices.Backward(records) {
		if target.TargetDigest == "" || r.ResourceDigest != target.TargetDigest {
			lineage++
			continue
		}
		t.add(target, policy, r)
		// Who was refused, or caused the error, has not seen the version at work.
		if r.Status != usageledger.StatusDenied && (r.Status != usageledger.StatusError || ResourceFailure(r.ErrorClass)) {
			used = append(used, r.ID)
		}
	}
	if s.feedback == nil {
		return t, lineage, reported, nil
	}
	for ids := range slices.Chunk(used, usageledger.MaxLimit) {
		latest, err := s.feedback.Latest(ctx, target.TenantID, ids)
		if err != nil {
			return nil, 0, 0, err
		}
		for _, id := range ids {
			if _, judged := latest[id]; !judged {
				continue
			}
			history, err := s.feedback.History(ctx, target.TenantID, id, usageledger.MaxFeedbackHistory)
			if err != nil {
				return nil, 0, 0, err
			}
			for _, f := range slices.Backward(history) {
				t.judge(f)
			}
		}
	}
	return t, lineage, reported, nil
}

// Evaluate computes the deterministic trust Summary for target.
func (s *Service) Evaluate(ctx context.Context, target Target) (Summary, error) {
	if strings.TrimSpace(target.TenantID) == "" || strings.TrimSpace(target.Plane) == "" || strings.TrimSpace(target.ResourceID) == "" {
		return Summary{}, fmt.Errorf("%w: tenant_id, plane, and resource_id are required", ErrInvalid)
	}
	policy := s.policy.normalized()
	t, lineage, reported, err := s.count(ctx, target, policy)
	if err != nil {
		return Summary{}, err
	}
	out := t.summary(policy)
	out.Digest, out.PriorLineageUses, out.ReportedUsesAdvisory = target.TargetDigest, lineage, reported

	allQState, qState, qRev, err := s.loadEvaluateState(ctx, target, &out)
	if err != nil {
		return Summary{}, err
	}
	newlyLocked := s.applyQuarantine(ctx, target, policy, t, allQState, qState, qRev, &out)
	out.TrustScore = t.score(policy, out)
	switch {
	case out.Quarantined:
		out.Tier = TierQuarantined
	case out.Attested:
		out.Tier = TierVerified
	}
	if newlyLocked && s.OnAutoQuarantine != nil {
		s.OnAutoQuarantine(ctx, target, Verdict{Reason: out.QuarantineReason, Summary: out})
	}
	return out, nil
}

func (s *Service) loadEvaluateState(ctx context.Context, target Target, out *Summary) (allQState, qState *QuarantineRecord, qRev uint64, err error) {
	if s.resources == nil {
		return nil, nil, 0, nil
	}
	if qAll, _, qErr := s.getQuarantineState(ctx, target.TenantID, target.Plane, target.ResourceID, ""); qErr == nil {
		allQState = qAll
	} else if !errors.Is(qErr, ErrNotFound) {
		return nil, nil, 0, qErr
	}
	if target.TargetDigest == "" {
		return allQState, allQState, 0, nil
	}
	if qRec, qRevision, qErr := s.getQuarantineState(ctx, target.TenantID, target.Plane, target.ResourceID, target.TargetDigest); qErr == nil {
		qState = qRec
		qRev = qRevision
	} else if !errors.Is(qErr, ErrNotFound) {
		return nil, nil, 0, qErr
	}
	if att, aErr := s.GetAttestation(ctx, target.TenantID, target.Plane, target.ResourceID, target.TargetDigest); aErr == nil && att != nil {
		out.Attested = true
		out.AttestedBy = att.AttestedBy
	} else if aErr != nil && !errors.Is(aErr, ErrNotFound) {
		return nil, nil, 0, aErr
	}
	return allQState, qState, qRev, nil
}

// applyQuarantine says in out whether the version is locked and why: by an operator, or
// because several people judged it negatively since the last decision that is stored for it
// or for all versions. Who stored that does not matter, as 2.2.0 locks a version for errors
// over the decision of an operator. It stores a lock for judgements, and reports whether it
// was the one to do so.
func (s *Service) applyQuarantine(ctx context.Context, target Target, policy Policy, t *tally, allQState, qState *QuarantineRecord, qRev uint64, out *Summary) (stored bool) {
	var decided time.Time
	for _, q := range []*QuarantineRecord{allQState, qState} {
		if q.Holds() {
			out.Quarantined, out.QuarantineReason = true, q.Reason
			return false
		}
		if q != nil && q.UpdatedAt.After(decided) {
			decided = q.UpdatedAt
		}
	}
	against := t.negativeSince(decided)
	if against < policy.QuarantineNegativePrincipals {
		return false
	}
	out.Quarantined, out.QuarantineReason = true, fmt.Sprintf("auto_quarantine: %d negative feedback principals", against)
	err := s.persistAutoQuarantine(ctx, target.TenantID, target.Plane, target.ResourceID, target.TargetDigest, out.QuarantineReason, qRev)
	if err != nil && !errors.Is(err, resources.ErrConflict) {
		slog.Warn("trust: persist auto-quarantine failed", "tenant", target.TenantID, "plane", target.Plane, "resource_id", target.ResourceID, "err", err)
	}
	return !errors.Is(err, resources.ErrConflict)
}

// TierLookupForPlane returns a context-aware tier lookup function compatible
// with skillsplex.TierLookup and agentplex.TierLookup.
func (s *Service) TierLookupForPlane(
	tenantID, plane string,
	ownerLookup func(ctx context.Context, resourceID string) (sharing.Owner, error),
) func(ctx context.Context, resourceID, digest string) (string, error) {
	return func(ctx context.Context, resourceID, digest string) (string, error) {
		var owner sharing.Owner
		if ownerLookup != nil {
			var err error
			owner, err = ownerLookup(ctx, resourceID)
			if err != nil {
				return "", err
			}
		}
		sum, err := s.Evaluate(ctx, Target{
			TenantID:     tenantID,
			Plane:        plane,
			ResourceID:   resourceID,
			TargetDigest: digest,
			Owner:        owner,
		})
		if err != nil {
			return "", err
		}
		return sum.Tier, nil
	}
}
