package trust_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestWilsonScoreAndMeetTierInvariants(t *testing.T) {
	// 1/1 -> ~0.2065 vs 25/25 -> ~0.8668
	w1, ok1 := trust.WilsonLowerBound95(1, 1)
	if !ok1 || math.Abs(w1-0.206549) > 0.001 {
		t.Fatalf("WilsonLowerBound95(1, 1) = %f (ok=%v), want ~0.2065", w1, ok1)
	}
	w25, ok25 := trust.WilsonLowerBound95(25, 25)
	if !ok25 || math.Abs(w25-0.866808) > 0.001 {
		t.Fatalf("WilsonLowerBound95(25, 25) = %f (ok=%v), want ~0.8668", w25, ok25)
	}
	if _, ok0 := trust.WilsonLowerBound95(0, 0); ok0 {
		t.Fatalf("WilsonLowerBound95(0, 0) must return ok=false")
	}

	// MeetTier: quarantined ALWAYS returns false!
	for _, req := range []string{"", trust.TierQuarantined, trust.TierUnverified, trust.TierEmerging, trust.TierTrusted, trust.TierVerified} {
		if trust.MeetTier(trust.TierQuarantined, req) {
			t.Errorf("MeetTier(quarantined, %q) must be false", req)
		}
	}
	if !trust.MeetTier(trust.TierTrusted, trust.TierEmerging) || !trust.MeetTier(trust.TierVerified, trust.TierTrusted) || trust.MeetTier(trust.TierEmerging, trust.TierTrusted) {
		t.Fatalf("MeetTier ordering broken")
	}
}

func TestUnknownIsNeverZeroManagedOnlyAndDigestReset(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ledger := usageledger.NewMemoryStore()
	resStore := resources.NewMemoryStore()
	eval := trust.NewEvaluator(ledger, resStore, trust.WithClock(func() time.Time { return now }))

	d1 := "sha256:" + strings.Repeat("1", 64)
	d2 := "sha256:" + strings.Repeat("2", 64)
	owner := sharing.Owner{PrincipalID: "p-owner", Group: "owner-group"}

	// Zero attempts -> SuccessRate, WilsonLowerBound, TrustScore, DistinctGroups MUST be nil!
	emptySum, err := eval.Evaluate(ctx, trust.Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "my-skill",
		TargetDigest: d2,
		Owner:        owner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if emptySum.Tier != trust.TierUnverified || emptySum.SuccessRate != nil || emptySum.WilsonLowerBound != nil || emptySum.TrustScore != nil || emptySum.DistinctGroups != nil {
		t.Fatalf("0-attempt summary violated unknown-is-never-zero: %+v", emptySum)
	}
	rawJSON, _ := json.Marshal(emptySum)
	for _, omitted := range []string{`"success_rate"`, `"wilson_lower_bound"`, `"trust_score"`, `"distinct_groups"`} {
		if strings.Contains(string(rawJSON), omitted) {
			t.Errorf("0-attempt JSON leaked zero for %s: %s", omitted, rawJSON)
		}
	}

	// Inject 50 REPORTED records on d2 across 10 principals + 30 MANAGED records on d1 (prior lineage).
	for i := 0; i < 50; i++ {
		_ = ledger.Append(ctx, usageledger.Record{
			ID:             fmt.Sprintf("rep_%d", i),
			TenantID:       "t1",
			StartedAt:      now.Add(time.Duration(i) * time.Second),
			FinishedAt:     now.Add(time.Duration(i)*time.Second + 5*time.Millisecond),
			LatencyMS:      5,
			Plane:          usageledger.PlaneSkills,
			ResourceID:     "my-skill",
			SkillName:      "my-skill",
			ResourceDigest: d2,
			PrincipalID:    fmt.Sprintf("p-peer-%d", i%10),
			CallerKind:     "user",
			Status:         usageledger.StatusOK,
			Source:         usageledger.SourceReported,
			Requests:       1,
			Cost:           usageledger.UnknownCost(),
		})
	}
	for i := 0; i < 30; i++ {
		_ = ledger.Append(ctx, usageledger.Record{
			ID:             fmt.Sprintf("old_%d", i),
			TenantID:       "t1",
			StartedAt:      now.Add(time.Duration(i) * time.Minute),
			FinishedAt:     now.Add(time.Duration(i)*time.Minute + 10*time.Millisecond),
			LatencyMS:      10,
			Plane:          usageledger.PlaneSkills,
			ResourceID:     "my-skill",
			SkillName:      "my-skill",
			ResourceDigest: d1, // old digest!
			PrincipalID:    fmt.Sprintf("p-peer-%d", i%6),
			CallerKind:     "user",
			Status:         usageledger.StatusOK,
			Source:         usageledger.SourceManaged,
			Requests:       1,
			Cost:           usageledger.UnknownCost(),
		})
	}

	// Evaluate d2: MUST remain unverified with 0 TotalManagedUses, 50 ReportedUsesAdvisory, 30 PriorLineageUses!
	sumD2, err := eval.Evaluate(ctx, trust.Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "my-skill",
		TargetDigest: d2,
		Owner:        owner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if sumD2.Tier != trust.TierUnverified ||
		sumD2.TotalManagedUses != 0 ||
		sumD2.DeduplicatedUses != 0 ||
		sumD2.ReportedUsesAdvisory != 50 ||
		sumD2.PriorLineageUses != 30 ||
		sumD2.SuccessRate != nil ||
		sumD2.WilsonLowerBound != nil ||
		sumD2.TrustScore != nil {
		t.Fatalf("reported or prior-digest records polluted d2 trust: %+v", sumD2)
	}

	// Empty TargetDigest -> always unverified!
	noDigestSum, err := eval.Evaluate(ctx, trust.Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "my-skill",
		TargetDigest: "",
		Owner:        owner,
	})
	if err != nil || noDigestSum.Tier != trust.TierUnverified || noDigestSum.PriorLineageUses != 30 {
		t.Fatalf("empty TargetDigest failed invariant: %+v err=%v", noDigestSum, err)
	}
}

func TestSybilDailyCapOwnerExclusionAndPrincipalFeedbackDeduplication(t *testing.T) {
	ctx := context.Background()
	day1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ledger := usageledger.NewMemoryStore()
	fbStore := usageledger.NewMemoryFeedbackStore(1000)
	resStore := resources.NewMemoryStore()
	eval := trust.NewEvaluator(ledger, resStore, trust.WithFeedbackStore(fbStore), trust.WithClock(func() time.Time { return day1.Add(48 * time.Hour) }))

	digest := "sha256:" + strings.Repeat("c", 64)
	owner := sharing.Owner{PrincipalID: "p-owner", Group: "owner-team"}

	// Sybil attempt 1: Owner and owner-group member call 100 times in a tight loop!
	for i := 0; i < 60; i++ {
		principal := "p-owner"
		var groups []string
		if i >= 30 {
			principal = "p-owner-teammate"
			groups = []string{"owner-team"}
		}
		recID := fmt.Sprintf("self_%d", i)
		_ = ledger.Append(ctx, usageledger.Record{
			ID:             recID,
			TenantID:       "t1",
			StartedAt:      day1.Add(time.Duration(i) * time.Second),
			FinishedAt:     day1.Add(time.Duration(i)*time.Second + time.Millisecond),
			LatencyMS:      1,
			Plane:          usageledger.PlaneSkills,
			ResourceID:     "sybil-skill",
			ResourceDigest: digest,
			PrincipalID:    principal,
			CallerKind:     "user",
			CallerGroups:   groups,
			Status:         usageledger.StatusOK,
			Source:         usageledger.SourceManaged,
			Requests:       1,
			Cost:           usageledger.UnknownCost(),
		})
		// Same single principal spams +1 feedback on all 60 records!
		_ = fbStore.Append(ctx, usageledger.Feedback{
			ID:        fmt.Sprintf("fb_spam_%d", i),
			TenantID:  "t1",
			RecordID:  recID,
			By:        "p-spammer",
			CreatedAt: day1.Add(time.Duration(i) * time.Second),
			Score:     1.0,
		})
	}

	s1, err := eval.Evaluate(ctx, trust.Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "sybil-skill",
		TargetDigest: digest,
		Owner:        owner,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 2 principals on 1 UTC day capped at 5/day each => DeduplicatedUses == 10 (out of 60 TotalManagedUses)!
	// Both are owner / owner-team => SelfUses == 60, DistinctNonOwnerPrincipals == 0 => Tier stays unverified!
	// 60 feedbacks by "p-spammer" => PositiveFeedbackPrincipals == 1!
	if s1.TotalManagedUses != 60 || s1.DeduplicatedUses != 10 || s1.SelfUses != 60 || s1.DistinctNonOwnerPrincipals != 0 || s1.PositiveFeedbackPrincipals != 1 || s1.Tier != trust.TierUnverified {
		t.Fatalf("Sybil defenses failed: %+v", s1)
	}

	// Now 5 genuine independent workforce peers each use it 5 times on day 2 -> 25 peer deduplicated uses -> earns Trusted!
	day2 := day1.Add(24 * time.Hour)
	for p := 1; p <= 5; p++ {
		for u := 0; u < 5; u++ {
			_ = ledger.Append(ctx, usageledger.Record{
				ID:             fmt.Sprintf("peer_%d_%d", p, u),
				TenantID:       "t1",
				StartedAt:      day2.Add(time.Duration(p*10+u) * time.Second),
				FinishedAt:     day2.Add(time.Duration(p*10+u)*time.Second + 10*time.Millisecond),
				LatencyMS:      10,
				Plane:          usageledger.PlaneSkills,
				ResourceID:     "sybil-skill",
				ResourceDigest: digest,
				PrincipalID:    fmt.Sprintf("p-peer-%d", p),
				CallerKind:     "user",
				CallerGroups:   []string{fmt.Sprintf("team-%d", p)},
				Status:         usageledger.StatusOK,
				Source:         usageledger.SourceManaged,
				Requests:       1,
				Cost:           usageledger.UnknownCost(),
			})
		}
	}

	s2, err := eval.Evaluate(ctx, trust.Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "sybil-skill",
		TargetDigest: digest,
		Owner:        owner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if s2.Tier != trust.TierTrusted || s2.DistinctNonOwnerPrincipals != 5 || s2.DistinctWorkforceUsers != 7 {
		t.Fatalf("expected TierTrusted after genuine peer adoption, got %+v", s2)
	}
	if s2.DistinctGroups == nil || *s2.DistinctGroups != 6 {
		t.Fatalf("expected 6 distinct groups (owner-team + team-1..5), got %v", s2.DistinctGroups)
	}
}

func TestAutoQuarantineOperatorClearAttestationAndEndToEndSkillsPolicy(t *testing.T) {
	ctx := context.Background()
	curTime := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ledger := usageledger.NewMemoryStore()
	fbStore := usageledger.NewMemoryFeedbackStore(1000)
	resStore := resources.NewMemoryStore()

	eval := trust.NewEvaluator(ledger, resStore, trust.WithFeedbackStore(fbStore), trust.WithClock(func() time.Time { return curTime }))
	skillSvc := skillsplex.NewService(resStore, skillsplex.WithClock(func() time.Time { return curTime }))

	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true}
	bob := sharing.Caller{TenantID: "t1", PrincipalID: "p-bob", CallerKind: sharing.CallerUser, IsWorkforce: true}
	operator := sharing.Caller{TenantID: "t1", PrincipalID: "p-ops", CallerKind: sharing.CallerUser, IsAdmin: true}

	sk, ver, err := skillSvc.Create(ctx, alice, skillsplex.CreateInput{
		ID:         "deploy-helper",
		Visibility: sharing.VisibilityShared,
		Files:      []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Deploy Helper\n"}},
		Grants: []sharing.Grant{{
			SubjectKind:  sharing.SubjectPrincipal,
			Subject:      "p-bob",
			Verbs:        []sharing.Verb{sharing.VerbUse},
			MinTrustTier: trust.TierVerified,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	tierLookup := eval.TierLookupForPlane("t1", usageledger.PlaneSkills, func(_ context.Context, id string) (sharing.Owner, error) {
		if id == sk.ID {
			return sk.Owner, nil
		}
		return sharing.Owner{}, nil
	})

	// Before attestation, Bob is denied by MinTrustTier=verified.
	if _, _, err := skillSvc.GetBundle(ctx, bob, "deploy-helper", "v1", tierLookup); !errors.Is(err, skillsplex.ErrForbidden) {
		t.Fatalf("expected unverified skill to fail MinTrustTier=verified grant, got %v", err)
	}

	// Non-operator cannot attest or quarantine!
	if _, err := eval.Attest(ctx, alice, usageledger.PlaneSkills, "deploy-helper", ver.Digest, "self-attest"); !errors.Is(err, trust.ErrUnauthorized) {
		t.Fatalf("expected non-operator Attest to fail with ErrUnauthorized, got %v", err)
	}

	// Operator attests digest -> Tier becomes verified (even with 0 attempts; SuccessRate stays nil, TrustScore is 1.0)!
	if _, err := eval.Attest(ctx, operator, usageledger.PlaneSkills, "deploy-helper", ver.Digest, "security reviewed"); err != nil {
		t.Fatalf("operator Attest: %v", err)
	}
	attestedSum, err := eval.Evaluate(ctx, trust.Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "deploy-helper",
		TargetDigest: ver.Digest,
		Owner:        sk.Owner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if attestedSum.Tier != trust.TierVerified || !attestedSum.Attested || attestedSum.SuccessRate != nil || attestedSum.WilsonLowerBound != nil || attestedSum.TrustScore == nil || *attestedSum.TrustScore != 1.0 {
		t.Fatalf("attested 0-attempt summary mismatch: %+v", attestedSum)
	}

	// Bob can now GetBundle!
	if _, _, err := skillSvc.GetBundle(ctx, bob, "deploy-helper", "v1", tierLookup); err != nil {
		t.Fatalf("expected Bob GetBundle to succeed once verified: %v", err)
	}

	// Trigger AUTO-QUARANTINE via 5 consecutive managed errors -> overrides attestation!
	for i := 0; i < 5; i++ {
		curTime = curTime.Add(time.Second)
		_ = ledger.Append(ctx, usageledger.Record{
			ID:             fmt.Sprintf("err_%d", i),
			TenantID:       "t1",
			StartedAt:      curTime,
			FinishedAt:     curTime.Add(5 * time.Millisecond),
			LatencyMS:      5,
			Plane:          usageledger.PlaneSkills,
			ResourceID:     "deploy-helper",
			ResourceDigest: ver.Digest,
			PrincipalID:    fmt.Sprintf("p-user-%d", i),
			CallerKind:     "user",
			Status:         usageledger.StatusError,
			Source:         usageledger.SourceManaged,
			Requests:       1,
			Cost:           usageledger.UnknownCost(),
		})
	}

	qSum, err := eval.Evaluate(ctx, trust.Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "deploy-helper",
		TargetDigest: ver.Digest,
		Owner:        sk.Owner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !qSum.Quarantined || qSum.Tier != trust.TierQuarantined || qSum.ConsecutiveErrors != 5 {
		t.Fatalf("expected auto-quarantine after 5 consecutive errors, got %+v", qSum)
	}
	// Quarantined skill is now blocked in BOTH skillsplex AND toolpolicy!
	if _, _, err := skillSvc.GetBundle(ctx, bob, "deploy-helper", "v1", tierLookup); !errors.Is(err, skillsplex.ErrForbidden) {
		t.Fatalf("quarantined skill MUST fail GetBundle grant check, got %v", err)
	}
	pol, err := toolpolicy.Compile([]toolpolicy.Rule{{
		ID:     "deny-quarantined",
		When:   "trust.quarantined || !tier_at_least(trust.tier, 'emerging')",
		Effect: toolpolicy.Deny,
	}})
	if err != nil {
		t.Fatal(err)
	}
	tf := qSum.ToolPolicyFacts()
	if dec := pol.Evaluate(ctx, toolpolicy.EvalInput{ToolName: "deploy-helper", HasArgs: true, Args: map[string]any{}, Trust: &tf}); dec.Allowed {
		t.Fatalf("toolpolicy must deny quarantined skill")
	}

	// Operator explicitly clears quarantine at a newer revision!
	curTime = curTime.Add(time.Minute)
	clearRec, err := eval.ClearQuarantine(ctx, operator, usageledger.PlaneSkills, "deploy-helper", ver.Digest, "transient upstream outage resolved")
	if err != nil || clearRec.Revision < 2 {
		t.Fatalf("ClearQuarantine failed: rec=%+v err=%v", clearRec, err)
	}

	clearedSum, err := eval.Evaluate(ctx, trust.Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "deploy-helper",
		TargetDigest: ver.Digest,
		Owner:        sk.Owner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if clearedSum.Quarantined || clearedSum.Tier != trust.TierVerified {
		t.Fatalf("operator clear at newer revision must lift auto-quarantine: %+v", clearedSum)
	}

	// 3 NEW distinct principals posting negative feedback AFTER the clear re-triggers auto-quarantine!
	for i := 0; i < 3; i++ {
		curTime = curTime.Add(time.Second)
		recID := fmt.Sprintf("post_clear_%d", i)
		_ = ledger.Append(ctx, usageledger.Record{
			ID:             recID,
			TenantID:       "t1",
			StartedAt:      curTime,
			FinishedAt:     curTime.Add(time.Millisecond),
			LatencyMS:      1,
			Plane:          usageledger.PlaneSkills,
			ResourceID:     "deploy-helper",
			ResourceDigest: ver.Digest,
			PrincipalID:    fmt.Sprintf("p-critic-%d", i),
			CallerKind:     "user",
			Status:         usageledger.StatusOK,
			Source:         usageledger.SourceManaged,
			Requests:       1,
			Cost:           usageledger.UnknownCost(),
		})
		_ = fbStore.Append(ctx, usageledger.Feedback{
			ID:        fmt.Sprintf("fb_neg_%d", i),
			TenantID:  "t1",
			RecordID:  recID,
			By:        fmt.Sprintf("p-critic-%d", i),
			CreatedAt: curTime,
			Score:     -1.0,
		})
	}
	reqSum, err := eval.Evaluate(ctx, trust.Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "deploy-helper",
		TargetDigest: ver.Digest,
		Owner:        sk.Owner,
	})
	if err != nil || !reqSum.Quarantined || reqSum.Tier != trust.TierQuarantined {
		t.Fatalf("expected 3 new negative feedback principals post-clear to re-trigger auto-quarantine, got %+v err=%v", reqSum, err)
	}
}

func TestTrustConcurrentEvaluateAndAttestRaceSafety(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	ledger := usageledger.NewMemoryStore()
	resStore := resources.NewMemoryStore()
	eval := trust.NewEvaluator(ledger, resStore)
	digest := "sha256:" + strings.Repeat("d", 64)
	operator := sharing.Caller{TenantID: "t1", PrincipalID: "p-ops", IsAdmin: true}

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(2)
		go func(idx int) {
			defer wg.Done()
			_ = ledger.Append(ctx, usageledger.Record{
				ID:             fmt.Sprintf("race_%d", idx),
				TenantID:       "t1",
				StartedAt:      now.Add(time.Duration(idx) * time.Millisecond),
				FinishedAt:     now.Add(time.Duration(idx+1) * time.Millisecond),
				LatencyMS:      1,
				Plane:          usageledger.PlaneSkills,
				ResourceID:     "race-skill",
				ResourceDigest: digest,
				PrincipalID:    fmt.Sprintf("p-%d", idx),
				CallerKind:     "user",
				Status:         usageledger.StatusOK,
				Source:         usageledger.SourceManaged,
				Requests:       1,
				Cost:           usageledger.UnknownCost(),
			})
		}(i)
		go func(idx int) {
			defer wg.Done()
			if idx%3 == 0 {
				_, _ = eval.Attest(ctx, operator, usageledger.PlaneSkills, "race-skill", digest, "ok")
			}
			_, err := eval.Evaluate(ctx, trust.Target{
				TenantID:     "t1",
				Plane:        usageledger.PlaneSkills,
				ResourceID:   "race-skill",
				TargetDigest: digest,
			})
			if err != nil {
				t.Errorf("concurrent Evaluate error: %v", err)
			}
		}(i)
	}
	wg.Wait()
}
