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
	QuarantineConsecutiveErrors   int64   `json:"quarantine_consecutive_errors"`
	QuarantineNegativePrincipals  int64   `json:"quarantine_negative_principals"`
	QuarantinePolicyDenials       int64   `json:"quarantine_policy_denials"`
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
		QuarantineConsecutiveErrors:   5,
		QuarantineNegativePrincipals:  3,
		QuarantinePolicyDenials:       5,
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
	if out.QuarantineConsecutiveErrors <= 0 {
		out.QuarantineConsecutiveErrors = def.QuarantineConsecutiveErrors
	}
	if out.QuarantineNegativePrincipals <= 0 {
		out.QuarantineNegativePrincipals = def.QuarantineNegativePrincipals
	}
	if out.QuarantinePolicyDenials <= 0 {
		out.QuarantinePolicyDenials = def.QuarantinePolicyDenials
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

func isClientRequestError(r usageledger.Record) bool {
	if r.HTTPStatus >= 400 && r.HTTPStatus < 500 {
		return true
	}
	switch r.ErrorClass {
	case "bad_request", "invalid_invocation", "not_found":
		return true
	}
	return false
}

func isCallerEligibilityDenial(r usageledger.Record) bool {
	if r.HTTPStatus == 401 || r.HTTPStatus == 407 || r.HTTPStatus == 429 {
		return true
	}
	if strings.HasPrefix(r.ErrorClass, "quota_") {
		return true
	}
	switch r.ErrorClass {
	case "unauthenticated", "unauthorized", "forbidden", "permission_denied",
		"action_denied", "caller_not_allowed", "share_access_denied",
		"trust_policy_denied", "caller_eligibility_denied", "rate_limited",
		"quota_exceeded", "budget_exceeded", "capacity_shed", "tool_policy_denied":
		return true
	}
	switch r.ToolPolicyRule {
	case "min_skill_trust_tier", "min_agent_trust_tier", "delegate_connection_authz", "quarantine":
		return true
	}
	return false
}

func denialPrincipalKey(r usageledger.Record) string {
	if r.PrincipalID != "" {
		return r.PrincipalID
	}
	return "anon:" + r.ID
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

type principalFeedback struct {
	score     float64
	createdAt time.Time
}

func (s *Service) countFeedbackByPrincipal(ctx context.Context, tenantID string, recordIDs []string) (pos, neg int64, err error) {
	if s.feedback == nil || len(recordIDs) == 0 {
		return 0, 0, nil
	}
	latestByPrincipal := make(map[string]principalFeedback)
	const batchSize = 1000
	for start := 0; start < len(recordIDs); start += batchSize {
		end := start + batchSize
		if end > len(recordIDs) {
			end = len(recordIDs)
		}
		chunk := recordIDs[start:end]
		latestMap, lErr := s.feedback.Latest(ctx, tenantID, chunk)
		if lErr != nil {
			return 0, 0, lErr
		}
		// Iterate deterministic order of record IDs that actually carry feedback.
		for _, recID := range chunk {
			if _, has := latestMap[recID]; !has {
				continue
			}
			hist, hErr := s.feedback.History(ctx, tenantID, recID, usageledger.MaxFeedbackHistory)
			if hErr != nil {
				return 0, 0, hErr
			}
			// History is newest-first; iterate oldest-to-newest so later judgements win cleanly.
			for i := len(hist) - 1; i >= 0; i-- {
				fb := hist[i]
				if fb.By == "" {
					continue
				}
				prev, exists := latestByPrincipal[fb.By]
				if !exists || !fb.CreatedAt.Before(prev.createdAt) {
					latestByPrincipal[fb.By] = principalFeedback{score: fb.Score, createdAt: fb.CreatedAt}
				}
			}
		}
	}
	for _, pf := range latestByPrincipal {
		switch {
		case pf.score > 0:
			pos++
		case pf.score < 0:
			neg++
		}
	}
	return pos, neg, nil
}

type digestEvalStats struct {
	okCount                    int64
	faultDeniedCount           int64
	peerOKCount                int64
	peerErrors                 int64
	peerFaultDenied            int64
	peerDeduplicatedUses       int64
	postClearConsecutiveErrors int64
	peerWorkforceUsersCount    int64
	faultDeniedPrincipalCount  int64
	feedbackEligibleIDs        []string
}

// Evaluate computes the deterministic trust Summary for target.
func (s *Service) Evaluate(ctx context.Context, target Target) (Summary, error) {
	if strings.TrimSpace(target.TenantID) == "" || strings.TrimSpace(target.Plane) == "" || strings.TrimSpace(target.ResourceID) == "" {
		return Summary{}, fmt.Errorf("%w: tenant_id, plane, and resource_id are required", ErrInvalid)
	}
	policy := s.policy.normalized()
	out := Summary{Tier: TierUnverified, Digest: target.TargetDigest}

	records, reportedCount, err := s.scanResourceRecords(ctx, target.TenantID, target.Plane, target.ResourceID)
	if err != nil {
		return Summary{}, err
	}
	out.ReportedUsesAdvisory = reportedCount

	allQState, qState, qRev, err := s.loadEvaluateState(ctx, target, &out)
	if err != nil {
		return Summary{}, err
	}
	if target.TargetDigest == "" {
		out.PriorLineageUses = int64(len(records))
		if allQState != nil && allQState.Active {
			out.Quarantined = true
			out.QuarantineReason = allQState.Reason
			out.Tier = TierQuarantined
		}
		return out, nil
	}

	var clearedAt *time.Time
	if qState != nil && !qState.Active && qState.ClearedAt != nil {
		clearedAt = qState.ClearedAt
	}
	stats := collectDigestStats(target, policy, records, clearedAt, &out)

	posFB, negFB, err := s.countFeedbackByPrincipal(ctx, target.TenantID, stats.feedbackEligibleIDs)
	if err != nil {
		return Summary{}, err
	}
	out.PositiveFeedbackPrincipals = posFB
	out.NegativeFeedbackPrincipals = negFB

	s.applyQuarantineAndScore(ctx, target, policy, allQState, qState, qRev, clearedAt, stats, &out)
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

func isOwnerRecord(target Target, policy Policy, r usageledger.Record) bool {
	if target.Owner.PrincipalID != "" && r.PrincipalID == target.Owner.PrincipalID {
		return true
	}
	if target.Provenance.CreatedByPrincipalID != "" && r.PrincipalID == target.Provenance.CreatedByPrincipalID {
		return true
	}
	if target.Owner.AgentID != "" && (r.ActorID == target.Owner.AgentID || r.PrincipalID == target.Owner.AgentID) {
		return true
	}
	if target.Provenance.CreatedByAgentID != "" && (r.ActorID == target.Provenance.CreatedByAgentID || r.PrincipalID == target.Provenance.CreatedByAgentID) {
		return true
	}
	if !policy.ExcludeOwnerFromPeerCount || target.Owner.Group == "" || r.CallerGroups == nil {
		return false
	}
	if slices.Contains(r.CallerGroups, target.Owner.Group) {
		return true
	}
	if !sharing.IsSourceQualifiedGroup(target.Owner.Group) {
		return false
	}
	rawOwnerGroup := sharing.StripGroupSource(target.Owner.Group)
	for _, cg := range r.CallerGroups {
		if !sharing.IsSourceQualifiedGroup(cg) && cg == rawOwnerGroup {
			return true
		}
	}
	return false
}

func collectDigestStats(target Target, policy Policy, records []usageledger.Record, clearedAt *time.Time, out *Summary) digestEvalStats {
	var (
		stats                 digestEvalStats
		streakOpen            = true
		postClearStreakOpen   = true
		dailyUses             = make(map[[2]string]int)
		dailyPeerUses         = make(map[[2]string]int)
		principals            = make(map[string]bool)
		nonOwnerPrincipals    = make(map[string]bool)
		workforceUsers        = make(map[string]bool)
		peerWorkforceUsers    = make(map[string]bool)
		faultDeniedPrincipals = make(map[string]bool)
		groupsKnown           bool
		groups                = make(map[string]bool)
	)
	for _, r := range records {
		if r.Source != usageledger.SourceManaged {
			continue
		}
		if r.ResourceDigest != target.TargetDigest {
			out.PriorLineageUses++
			continue
		}
		isOwner := isOwnerRecord(target, policy, r)
		unknownGroup := policy.ExcludeOwnerFromPeerCount && target.Owner.Group != "" && r.CallerGroups == nil
		isEligiblePeer := !isOwner && !unknownGroup && r.PrincipalID != ""

		out.TotalManagedUses++
		if r.Status != usageledger.StatusDenied && !isClientRequestError(r) {
			stats.feedbackEligibleIDs = append(stats.feedbackEligibleIDs, r.ID)
		}
		applyRecordStatus(r, isEligiblePeer, clearedAt, &streakOpen, &postClearStreakOpen, faultDeniedPrincipals, out, &stats)

		if (r.Status == usageledger.StatusDenied && isCallerEligibilityDenial(r)) ||
			(r.Status == usageledger.StatusError && isClientRequestError(r)) {
			continue
		}
		dayKey := [2]string{r.PrincipalID, r.StartedAt.UTC().Format("2006-01-02")}
		if dailyUses[dayKey] < policy.MaxUsesPerPrincipalPerDay {
			dailyUses[dayKey]++
			out.DeduplicatedUses++
		}
		if isEligiblePeer && dailyPeerUses[dayKey] < policy.MaxUsesPerPrincipalPerDay {
			dailyPeerUses[dayKey]++
			stats.peerDeduplicatedUses++
		}
		if isOwner {
			out.SelfUses++
		}
		recordPrincipalBreadth(r, isEligiblePeer, principals, nonOwnerPrincipals, workforceUsers, peerWorkforceUsers)
		if r.CallerGroups != nil {
			groupsKnown = true
			for _, g := range r.CallerGroups {
				if g != "" {
					groups[g] = true
				}
			}
		}
	}
	out.DistinctPrincipals = int64(len(principals))
	out.DistinctNonOwnerPrincipals = int64(len(nonOwnerPrincipals))
	out.DistinctWorkforceUsers = int64(len(workforceUsers))
	if groupsKnown {
		dg := int64(len(groups))
		out.DistinctGroups = &dg
	}
	stats.peerWorkforceUsersCount = int64(len(peerWorkforceUsers))
	stats.faultDeniedPrincipalCount = int64(len(faultDeniedPrincipals))
	return stats
}

func applyRecordStatus(
	r usageledger.Record,
	isEligiblePeer bool,
	clearedAt *time.Time,
	streakOpen, postClearStreakOpen *bool,
	faultDeniedPrincipals map[string]bool,
	out *Summary,
	stats *digestEvalStats,
) {
	switch r.Status {
	case usageledger.StatusOK:
		stats.okCount++
		if isEligiblePeer {
			stats.peerOKCount++
		}
		*streakOpen = false
		*postClearStreakOpen = false
	case usageledger.StatusError:
		if isClientRequestError(r) {
			return
		}
		out.Errors++
		if isEligiblePeer {
			stats.peerErrors++
		}
		if *streakOpen {
			out.ConsecutiveErrors++
		}
		if clearedAt != nil {
			if r.StartedAt.After(*clearedAt) && *postClearStreakOpen {
				stats.postClearConsecutiveErrors++
			} else if !r.StartedAt.After(*clearedAt) {
				*postClearStreakOpen = false
			}
		}
	case usageledger.StatusDenied:
		out.Denied++
		if !isCallerEligibilityDenial(r) {
			stats.faultDeniedCount++
			faultDeniedPrincipals[denialPrincipalKey(r)] = true
			if isEligiblePeer {
				stats.peerFaultDenied++
			}
			*streakOpen = false
			*postClearStreakOpen = false
		}
	}
}

func recordPrincipalBreadth(r usageledger.Record, isEligiblePeer bool, principals, nonOwner, workforce, peerWorkforce map[string]bool) {
	if r.PrincipalID == "" {
		return
	}
	principals[r.PrincipalID] = true
	if isEligiblePeer {
		nonOwner[r.PrincipalID] = true
	}
	if r.CallerKind == sharing.CallerUser || r.CallerKind == sharing.CallerClient {
		workforce[r.PrincipalID] = true
		if isEligiblePeer {
			peerWorkforce[r.PrincipalID] = true
		}
	}
}

func resolveAutoQuarantineReason(policy Policy, out Summary, stats digestEvalStats, qState *QuarantineRecord, clearedAt *time.Time) string {
	if clearedAt != nil {
		switch {
		case stats.postClearConsecutiveErrors >= policy.QuarantineConsecutiveErrors:
			return fmt.Sprintf("auto_quarantine: %d consecutive errors since operator clear", stats.postClearConsecutiveErrors)
		case out.NegativeFeedbackPrincipals-qState.ClearedNegativePrincipals >= policy.QuarantineNegativePrincipals:
			return fmt.Sprintf("auto_quarantine: %d new negative feedback principals since operator clear", out.NegativeFeedbackPrincipals-qState.ClearedNegativePrincipals)
		case stats.faultDeniedPrincipalCount-qState.ClearedPolicyDenials >= policy.QuarantinePolicyDenials:
			return fmt.Sprintf("auto_quarantine: %d new policy denials since operator clear", stats.faultDeniedPrincipalCount-qState.ClearedPolicyDenials)
		}
		return ""
	}
	switch {
	case out.ConsecutiveErrors >= policy.QuarantineConsecutiveErrors:
		return fmt.Sprintf("auto_quarantine: %d consecutive errors", out.ConsecutiveErrors)
	case out.NegativeFeedbackPrincipals >= policy.QuarantineNegativePrincipals:
		return fmt.Sprintf("auto_quarantine: %d negative feedback principals", out.NegativeFeedbackPrincipals)
	case stats.faultDeniedPrincipalCount >= policy.QuarantinePolicyDenials:
		return fmt.Sprintf("auto_quarantine: %d policy denials", stats.faultDeniedPrincipalCount)
	}
	return ""
}

func (s *Service) applyQuarantineAndScore(
	ctx context.Context,
	target Target,
	policy Policy,
	allQState, qState *QuarantineRecord,
	qRev uint64,
	clearedAt *time.Time,
	stats digestEvalStats,
	out *Summary,
) {
	quarantined, autoReason, autoTriggered := s.resolveQuarantineStatus(
		ctx, target, policy, allQState, qState, qRev, clearedAt, stats, out,
	)
	computeTrustScoreAndTier(policy, stats, quarantined, out)
	if autoTriggered && s.OnAutoQuarantine != nil {
		s.OnAutoQuarantine(ctx, target, Verdict{
			Reason:  autoReason,
			Summary: *out,
		})
	}
}

func (s *Service) resolveQuarantineStatus(
	ctx context.Context,
	target Target,
	policy Policy,
	allQState, qState *QuarantineRecord,
	qRev uint64,
	clearedAt *time.Time,
	stats digestEvalStats,
	out *Summary,
) (quarantined bool, autoReason string, autoTriggered bool) {
	quarantineReason := ""
	switch {
	case allQState != nil && allQState.Active:
		quarantined = true
		quarantineReason = allQState.Reason
	case qState != nil && qState.Active:
		quarantined = true
		quarantineReason = qState.Reason
	default:
		autoReason = resolveAutoQuarantineReason(policy, *out, stats, qState, clearedAt)
		if autoReason != "" {
			quarantined = true
			quarantineReason = autoReason
			autoTriggered = true
			if s.resources != nil {
				if pErr := s.persistAutoQuarantine(ctx, target.TenantID, target.Plane, target.ResourceID, target.TargetDigest, autoReason, qRev); pErr != nil {
					if errors.Is(pErr, resources.ErrConflict) {
						autoTriggered = false
					} else {
						slog.Warn("trust: persist auto-quarantine failed", "tenant", target.TenantID, "plane", target.Plane, "resource_id", target.ResourceID, "err", pErr)
					}
				}
			}
		}
	}
	out.Quarantined = quarantined
	out.QuarantineReason = quarantineReason
	return quarantined, autoReason, autoTriggered
}

func computeTrustScoreAndTier(policy Policy, stats digestEvalStats, quarantined bool, out *Summary) {
	attempts := stats.okCount + out.Errors + stats.faultDeniedCount
	if attempts > 0 {
		sr := float64(stats.okCount) / float64(attempts)
		out.SuccessRate = &sr
	}
	peerAttempts := stats.peerOKCount + stats.peerErrors + stats.peerFaultDenied
	if peerAttempts > 0 {
		wilsonTrials := peerAttempts + out.NegativeFeedbackPrincipals*policy.NegativeFeedbackPenalty
		if w, ok := WilsonLowerBound95(stats.peerOKCount, wilsonTrials); ok {
			out.WilsonLowerBound = &w
			if quarantined {
				zero := 0.0
				out.TrustScore = &zero
			} else {
				peerFactor := math.Min(1.0, float64(out.DistinctNonOwnerPrincipals)/float64(policy.TrustedMinNonOwnerPrincipals))
				volFactor := math.Min(1.0, float64(stats.peerDeduplicatedUses)/float64(policy.TrustedMinUses))
				score := 0.65*w + 0.20*peerFactor + 0.15*volFactor
				if netFB := out.PositiveFeedbackPrincipals - out.NegativeFeedbackPrincipals; netFB > 0 {
					score += math.Min(0.05, 0.01*float64(netFB))
				}
				if out.Attested && score < 0.90 {
					score = 0.90
				}
				score = math.Max(0.0, math.Min(1.0, score))
				out.TrustScore = &score
			}
		}
	} else if quarantined && attempts > 0 {
		zero := 0.0
		out.TrustScore = &zero
	} else if !quarantined && out.Attested {
		attestedScore := 1.0
		out.TrustScore = &attestedScore
	}

	switch {
	case quarantined:
		out.Tier = TierQuarantined
	case out.Attested:
		out.Tier = TierVerified
	case out.WilsonLowerBound != nil &&
		stats.peerDeduplicatedUses >= policy.TrustedMinUses &&
		out.DistinctNonOwnerPrincipals >= policy.TrustedMinNonOwnerPrincipals &&
		stats.peerWorkforceUsersCount >= policy.TrustedMinWorkforceUsers &&
		*out.WilsonLowerBound >= policy.TrustedMinWilson:
		out.Tier = TierTrusted
	case out.WilsonLowerBound != nil &&
		stats.peerDeduplicatedUses >= policy.EmergingMinUses &&
		out.DistinctNonOwnerPrincipals >= policy.EmergingMinNonOwnerPrincipals &&
		*out.WilsonLowerBound >= policy.EmergingMinWilson:
		out.Tier = TierEmerging
	default:
		out.Tier = TierUnverified
	}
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
