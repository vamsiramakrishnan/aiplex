package usageledger

import (
	"strings"
	"testing"
	"time"
)

func TestRecordPolicyFieldsValidationAndClone(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	base := func() Record {
		return Record{
			ID:               "rec-1",
			Source:           SourceManaged,
			Plane:            PlaneLLM,
			TenantID:         "tenant-1",
			Status:           StatusDenied,
			ErrorClass:       "ACCESS_POLICY_DENIED",
			PolicyID:         "deny-frontier",
			PolicyRule:       "deny-opus-interns",
			AuditPolicyRules: []string{"audit-policy/audit-rule-1"},
			Cost:             UnknownCost(),
			StartedAt:        now,
			FinishedAt:       now,
		}
	}

	r := base()
	if err := r.ValidateWith(ValidationOptions{}); err != nil {
		t.Fatalf("expected valid record with policy fields, got %v", err)
	}
	cloned := r.Clone()
	cloned.AuditPolicyRules[0] = "mutated"
	if r.AuditPolicyRules[0] != "audit-policy/audit-rule-1" {
		t.Fatalf("Clone did not deep-copy AuditPolicyRules")
	}

	tooLongID := base()
	tooLongID.PolicyID = strings.Repeat("a", 129)
	if err := tooLongID.ValidateWith(ValidationOptions{}); err == nil {
		t.Fatalf("expected PolicyID > 128 bytes to fail validation")
	}

	tooLongRule := base()
	tooLongRule.PolicyRule = strings.Repeat("b", 129)
	if err := tooLongRule.ValidateWith(ValidationOptions{}); err == nil {
		t.Fatalf("expected PolicyRule > 128 bytes to fail validation")
	}

	tooManyAudit := base()
	tooManyAudit.AuditPolicyRules = make([]string, 17)
	for i := range tooManyAudit.AuditPolicyRules {
		tooManyAudit.AuditPolicyRules[i] = "p/r"
	}
	if err := tooManyAudit.ValidateWith(ValidationOptions{}); err == nil {
		t.Fatalf("expected > 16 audit_policy_rules to fail validation")
	}
}
