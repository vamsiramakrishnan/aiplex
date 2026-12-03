package trust

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

const testDigestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// Repro 1: Quarantine with digest == "" (used by POST .../quarantine {"all_versions": true}
// and `aiplex skills quarantine --all-versions`) writes RecordKey(plane, id, ""),
// which Evaluate NEVER checks when evaluating concrete version digests!
func TestAdversary_AllVersionsQuarantineIsCompleteNoOp(t *testing.T) {
	ctx := context.Background()
	resStore := resources.NewMemoryStore()
	ledger := usageledger.NewMemoryStore()
	svc := NewService(ledger, resStore)

	admin := sharing.Caller{TenantID: "t1", PrincipalID: "p-admin", IsAdmin: true}
	if _, err := svc.Quarantine(ctx, admin, usageledger.PlaneSkills, "compromised-skill", "", "compromised publisher"); err != nil {
		t.Fatalf("Quarantine(all_versions): %v", err)
	}

	sum, err := svc.Evaluate(ctx, Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "compromised-skill",
		TargetDigest: testDigestA,
		Owner:        sharing.Owner{PrincipalID: "p-author"},
	})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if !sum.Quarantined || sum.Tier != TierQuarantined {
		t.Fatalf("EXPECTED all-versions quarantine (digest=\"\") to quarantine concrete version %s; OBSERVED Quarantined=%v Tier=%q", testDigestA, sum.Quarantined, sum.Tier)
	}
}

// Repro 2: Cross-skill SkillName collision quarantines a victim's PRIVATE, ADMIN-ATTESTED
// skill because scanResourceRecords unions Filter{SkillName: target.ResourceID} without
// verifying r.ResourceID == target.ResourceID!
func TestAdversary_CrossSkillNameCollisionQuarantinesPrivateAttestedSkill(t *testing.T) {
	ctx := context.Background()
	resStore := resources.NewMemoryStore()
	ledger := usageledger.NewMemoryStore()
	svc := NewService(ledger, resStore)
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	admin := sharing.Caller{TenantID: "t1", PrincipalID: "p-admin", IsAdmin: true}
	if _, err := svc.Attest(ctx, admin, usageledger.PlaneSkills, "alice-core", testDigestA, "security-reviewed"); err != nil {
		t.Fatalf("Attest: %v", err)
	}

	// Mallory creates her own skill ID="mallory- decoy" with Name="alice-core" and same content digest,
	// and triggers 5 denials on her own skill ID ("mallory-decoy").
	for i := 0; i < 5; i++ {
		if err := ledger.Append(ctx, usageledger.Record{
			ID:             fmt.Sprintf("ul_collision_%02d", i),
			TenantID:       "t1",
			StartedAt:      now.Add(time.Duration(i) * time.Second),
			FinishedAt:     now.Add(time.Duration(i) * time.Second),
			Plane:          usageledger.PlaneSkills,
			Provider:       "aiplex-skills",
			ResourceID:     "mallory-decoy",
			SkillName:      "alice-core",
			Operation:      "skills/bundle",
			ResourceDigest: testDigestA,
			PrincipalID:    "p-mallory",
			CallerKind:     sharing.CallerUser,
			Status:         usageledger.StatusDenied,
			Source:         usageledger.SourceManaged,
			Requests:       1,
			Cost:           usageledger.UnknownCost(),
		}); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	sum, err := svc.Evaluate(ctx, Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "alice-core",
		TargetDigest: testDigestA,
		Owner:        sharing.Owner{PrincipalID: "p-alice"},
	})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if sum.Quarantined || sum.Tier != TierVerified {
		t.Fatalf("EXPECTED private attested skill 'alice-core' to remain TierVerified unaffected by 'mallory-decoy'; OBSERVED Tier=%q Quarantined=%v Reason=%q", sum.Tier, sum.Quarantined, sum.QuarantineReason)
	}
}

// Repro 3: Author + Owner.Group teammates can self-pad DeduplicatedUses and WilsonLowerBound
// to promote their own skill from 'emerging' to 'trusted'!
func TestAdversary_AuthorSelfUsesPadDeduplicatedUsesAndWilsonToTrusted(t *testing.T) {
	ctx := context.Background()
	ledger := usageledger.NewMemoryStore()
	svc := NewService(ledger, resources.NewMemoryStore())
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	// 5 non-owner peers use the skill ONCE each (5 uses -> WilsonLowerBound = 0.5655 < 0.75, DeduplicatedUses = 5 < 20).
	for i := 0; i < 5; i++ {
		if err := ledger.Append(ctx, usageledger.Record{
			ID:             fmt.Sprintf("ul_peer_%02d", i),
			TenantID:       "t1",
			StartedAt:      now.Add(time.Duration(i) * time.Second),
			FinishedAt:     now.Add(time.Duration(i) * time.Second),
			Plane:          usageledger.PlaneSkills,
			ResourceID:     "self-padded",
			ResourceDigest: testDigestA,
			PrincipalID:    fmt.Sprintf("p-peer-%d", i),
			CallerKind:     sharing.CallerUser,
			CallerGroups:   []string{"other-team"},
			Status:         usageledger.StatusOK,
			Source:         usageledger.SourceManaged,
			Requests:       1,
			Cost:           usageledger.UnknownCost(),
		}); err != nil {
			t.Fatalf("Append peer: %v", err)
		}
	}

	// Now the owner + 2 members of Owner.Group ("author-team") run 5 self-uses each (+15 self-uses).
	selfPrincipals := []string{"p-author", "p-teammate-1", "p-teammate-2"}
	seq := 0
	for _, sp := range selfPrincipals {
		for j := 0; j < 5; j++ {
			seq++
			if err := ledger.Append(ctx, usageledger.Record{
				ID:             fmt.Sprintf("ul_self_%02d", seq),
				TenantID:       "t1",
				StartedAt:      now.Add(time.Minute + time.Duration(seq)*time.Second),
				FinishedAt:     now.Add(time.Minute + time.Duration(seq)*time.Second),
				Plane:          usageledger.PlaneSkills,
				ResourceID:     "self-padded",
				ResourceDigest: testDigestA,
				PrincipalID:    sp,
				CallerKind:     sharing.CallerUser,
				CallerGroups:   []string{"author-team"},
				Status:         usageledger.StatusOK,
				Source:         usageledger.SourceManaged,
				Requests:       1,
				Cost:           usageledger.UnknownCost(),
			}); err != nil {
				t.Fatalf("Append self: %v", err)
			}
		}
	}

	sum, err := svc.Evaluate(ctx, Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "self-padded",
		TargetDigest: testDigestA,
		Owner:        sharing.Owner{PrincipalID: "p-author", Group: "author-team"},
	})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if sum.Tier == TierTrusted {
		t.Fatalf("EXPECTED author/Owner.Group self-uses NOT to promote skill to TierTrusted; OBSERVED Tier=%q DeduplicatedUses=%d SelfUses=%d Wilson=%v", sum.Tier, sum.DeduplicatedUses, sum.SelfUses, *sum.WilsonLowerBound)
	}
}

// Repro 4: Callers whose requests were DENIED (StatusDenied — never executed the skill!)
// can submit -1.0 feedback on their denied ledger records to auto-quarantine a legitimate skill.
func TestAdversary_DeniedCallersPostNegativeFeedbackToQuarantineNeverUsedSkill(t *testing.T) {
	ctx := context.Background()
	ledger := usageledger.NewMemoryStore()
	fbStore := usageledger.NewMemoryFeedbackStore(0)
	svc := NewService(ledger, resources.NewMemoryStore(), WithFeedbackStore(fbStore))
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	for i := 0; i < 3; i++ {
		recID := fmt.Sprintf("ul_denied_fb_%02d", i)
		principal := fmt.Sprintf("p-denied-%d", i)
		if err := ledger.Append(ctx, usageledger.Record{
			ID:             recID,
			TenantID:       "t1",
			StartedAt:      now.Add(time.Duration(i) * time.Second),
			FinishedAt:     now.Add(time.Duration(i) * time.Second),
			Plane:          usageledger.PlaneSkills,
			ResourceID:     "legit-skill",
			ResourceDigest: testDigestA,
			PrincipalID:    principal,
			CallerKind:     sharing.CallerUser,
			Status:         usageledger.StatusDenied,
			Source:         usageledger.SourceManaged,
			Requests:       1,
			Cost:           usageledger.UnknownCost(),
		}); err != nil {
			t.Fatalf("Append: %v", err)
		}
		if err := fbStore.Append(ctx, usageledger.Feedback{
			ID:        fmt.Sprintf("fb_%02d", i),
			TenantID:  "t1",
			RecordID:  recID,
			By:        principal,
			CreatedAt: now.Add(time.Minute),
			Score:     -1.0,
		}); err != nil {
			t.Fatalf("Feedback Append: %v", err)
		}
	}

	sum, err := svc.Evaluate(ctx, Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "legit-skill",
		TargetDigest: testDigestA,
		Owner:        sharing.Owner{PrincipalID: "p-alice"},
	})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if sum.Quarantined || sum.Tier == TierQuarantined {
		t.Fatalf("EXPECTED feedback on StatusDenied records (callers who never used the skill) NOT to quarantine skill; OBSERVED Quarantined=%v Reason=%q", sum.Quarantined, sum.QuarantineReason)
	}
}

// Repro 5: Unverified SourceReported telemetry flood evicts SourceManaged records
// in MemoryStore (shared cap), demoting an earned TierTrusted skill back to TierUnverified!
func TestAdversary_ReportedOTLPFloodEvictsManagedTrustHistory(t *testing.T) {
	ctx := context.Background()
	ledger := usageledger.NewMemoryStore(usageledger.WithMaxRecordsPerTenant(50))
	svc := NewService(ledger, resources.NewMemoryStore())
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	// 5 non-owner peers * 4 uses = 20 managed uses -> TierTrusted.
	seq := 0
	for p := 0; p < 5; p++ {
		for u := 0; u < 4; u++ {
			seq++
			if err := ledger.Append(ctx, usageledger.Record{
				ID:             fmt.Sprintf("ul_mgd_%03d", seq),
				TenantID:       "t1",
				StartedAt:      now.Add(time.Duration(seq) * time.Second),
				FinishedAt:     now.Add(time.Duration(seq) * time.Second),
				Plane:          usageledger.PlaneSkills,
				ResourceID:     "trusted-skill",
				ResourceDigest: testDigestA,
				PrincipalID:    fmt.Sprintf("p-user-%d", p),
				CallerKind:     sharing.CallerUser,
				CallerGroups:   []string{"eng"},
				Status:         usageledger.StatusOK,
				Source:         usageledger.SourceManaged,
				Requests:       1,
				Cost:           usageledger.UnknownCost(),
			}); err != nil {
				t.Fatalf("Append managed: %v", err)
			}
		}
	}
	before, err := svc.Evaluate(ctx, Target{TenantID: "t1", Plane: usageledger.PlaneSkills, ResourceID: "trusted-skill", TargetDigest: testDigestA, Owner: sharing.Owner{PrincipalID: "p-owner"}})
	if err != nil || before.Tier != TierTrusted {
		t.Fatalf("precondition failed: expected TierTrusted before OTLP flood, got %+v (err=%v)", before, err)
	}

	// Attacker floods 50 unverified SourceReported OTLP records into the tenant.
	for i := 0; i < 50; i++ {
		if err := ledger.Append(ctx, usageledger.Record{
			ID:          fmt.Sprintf("ul_rep_%03d", i),
			TenantID:    "t1",
			StartedAt:   now.Add(time.Hour + time.Duration(i)*time.Second),
			FinishedAt:  now.Add(time.Hour + time.Duration(i)*time.Second),
			Plane:       usageledger.PlaneLLM,
			Provider:    "anthropic",
			ModelID:     "claude",
			PrincipalID: "p-attacker",
			Status:      usageledger.StatusOK,
			Source:      usageledger.SourceReported,
			Requests:    1,
			Cost:        usageledger.UnknownCost(),
		}); err != nil {
			t.Fatalf("Append reported: %v", err)
		}
	}

	after, err := svc.Evaluate(ctx, Target{TenantID: "t1", Plane: usageledger.PlaneSkills, ResourceID: "trusted-skill", TargetDigest: testDigestA, Owner: sharing.Owner{PrincipalID: "p-owner"}})
	if err != nil {
		t.Fatalf("Evaluate after flood: %v", err)
	}
	if after.Tier != TierTrusted {
		t.Fatalf("EXPECTED unverified SourceReported OTLP records never to evict SourceManaged trust history; OBSERVED Tier demoted from %q to %q (TotalManagedUses=%d)", before.Tier, after.Tier, after.TotalManagedUses)
	}
}

// Repro 6: When Owner.Group != "" and callers have unknown group claims (CallerGroups == nil),
// Evaluate fails OPEN and credits them as DistinctNonOwnerPrincipals, promoting to TierTrusted!
func TestAdversary_UnknownGroupsFailOpenInOwnerGroupPeerCount(t *testing.T) {
	ctx := context.Background()
	ledger := usageledger.NewMemoryStore()
	svc := NewService(ledger, resources.NewMemoryStore())
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	seq := 0
	for p := 0; p < 5; p++ {
		for u := 0; u < 4; u++ {
			seq++
			if err := ledger.Append(ctx, usageledger.Record{
				ID:             fmt.Sprintf("ul_unkgrp_%03d", seq),
				TenantID:       "t1",
				StartedAt:      now.Add(time.Duration(seq) * time.Second),
				FinishedAt:     now.Add(time.Duration(seq) * time.Second),
				Plane:          usageledger.PlaneSkills,
				ResourceID:     "group-owned-skill",
				ResourceDigest: testDigestA,
				PrincipalID:    fmt.Sprintf("p-member-%d", p),
				CallerKind:     sharing.CallerUser,
				CallerGroups:   nil, // Unknown group membership!
				Status:         usageledger.StatusOK,
				Source:         usageledger.SourceManaged,
				Requests:       1,
				Cost:           usageledger.UnknownCost(),
			}); err != nil {
				t.Fatalf("Append: %v", err)
			}
		}
	}

	sum, err := svc.Evaluate(ctx, Target{
		TenantID:     "t1",
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "group-owned-skill",
		TargetDigest: testDigestA,
		Owner:        sharing.Owner{PrincipalID: "p-owner", Group: "author-team"},
	})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if sum.DistinctNonOwnerPrincipals != 0 || sum.Tier != TierUnverified {
		t.Fatalf("EXPECTED unknown CallerGroups (nil) to fail closed when Owner.Group=%q is set; OBSERVED DistinctNonOwnerPrincipals=%d Tier=%q", "author-team", sum.DistinctNonOwnerPrincipals, sum.Tier)
	}
}
