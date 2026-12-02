package toolpolicy

import (
	"context"
	"testing"
)

func TestTrustPolicyEvaluationAndUnknownFailClosed(t *testing.T) {
	ctx := context.Background()

	// Undeclared field on trust rejected at compile time.
	if _, err := Compile([]Rule{deny("bad-trust", "trust.nonexistent == true")}); err == nil {
		t.Fatalf("expected undeclared trust field to be rejected at compile time")
	}

	// Default nil Trust defaults to unverified, 0 uses, not attested/quarantined,
	// and FAILS CLOSED when a rule reads unknown success_rate or trust_score without guarding!
	unverifiedFacts := facts(`{}`) // Trust == nil
	setRequireTrusted := mustCompile(t,
		deny("block-quarantined", "trust.quarantined == true"),
		allow("require-trusted", "tier_at_least(trust.tier, 'trusted') && trust.distinct_non_owner_principals >= 5"),
	)
	if dec := setRequireTrusted.Evaluate(ctx, unverifiedFacts); dec.Allowed || dec.Class != ClassDenied || dec.Reason != ReasonNoAllowRule {
		t.Fatalf("expected nil Trust to default to unverified and miss allow rule: %+v", dec)
	}

	unguardedRate := mustCompile(t, allow("high-rate", "trust.success_rate >= 0.95"))
	if dec := unguardedRate.Evaluate(ctx, unverifiedFacts); dec.Allowed || dec.Class != ClassError || dec.Reason != ReasonEvalError {
		t.Fatalf("expected unguarded trust.success_rate on unknown metrics to fail closed with ClassError: %+v", dec)
	}
	unguardedScore := mustCompile(t, allow("high-score", "trust.trust_score >= 0.80"))
	if dec := unguardedScore.Evaluate(ctx, unverifiedFacts); dec.Allowed || dec.Class != ClassError || dec.Reason != ReasonEvalError {
		t.Fatalf("expected unguarded trust.trust_score on unknown metrics to fail closed with ClassError: %+v", dec)
	}

	// Guarded check via trust.has_metrics or has(trust.success_rate) evaluates cleanly without error.
	guarded := mustCompile(t, allow("guarded-rate", "trust.has_metrics && has(trust.success_rate) && trust.success_rate >= 0.95"))
	if dec := guarded.Evaluate(ctx, unverifiedFacts); dec.Allowed || dec.Class != ClassDenied {
		t.Fatalf("expected guarded rule on unknown metrics to evaluate cleanly to false (ClassDenied): %+v", dec)
	}

	// Populated TrustFacts with trusted tier + metrics allows both setRequireTrusted and guarded!
	sr := 0.98
	ts := 0.88
	dg := int64(3)
	trustedInput := EvalInput(facts(`{}`))
	trustedInput.Trust = &TrustFacts{
		Tier:                       "trusted",
		Digest:                     "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Attested:                   false,
		Quarantined:                false,
		DeduplicatedUses:           25,
		DistinctPrincipals:         6,
		DistinctNonOwnerPrincipals: 5,
		DistinctGroups:             &dg,
		SuccessRate:                &sr,
		TrustScore:                 &ts,
	}
	if dec := setRequireTrusted.Evaluate(ctx, trustedInput); !dec.Allowed {
		t.Fatalf("expected trusted input to pass setRequireTrusted: %+v", dec)
	}
	if dec := guarded.Evaluate(ctx, trustedInput); !dec.Allowed {
		t.Fatalf("expected trusted input to pass guarded rate rule: %+v", dec)
	}

	// Quarantined always fails tier_at_least and triggers block-quarantined deny rule!
	quarantinedInput := trustedInput
	qCopy := *trustedInput.Trust
	qCopy.Tier = "quarantined"
	qCopy.Quarantined = true
	quarantinedInput.Trust = &qCopy
	if dec := setRequireTrusted.Evaluate(ctx, quarantinedInput); dec.Allowed || dec.RuleID != "block-quarantined" {
		t.Fatalf("expected quarantined input to match block-quarantined: %+v", dec)
	}
}
