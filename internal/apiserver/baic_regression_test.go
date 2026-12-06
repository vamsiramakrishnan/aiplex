package apiserver

import (
	"context"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestDeclaredProviderLimitsRequiresBillingAccountAndRegionForBusinessAICode(t *testing.T) {
	now := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	base := providerLimitEvidence{
		ID:                    "ev-baic-1",
		TenantID:              "tenant",
		BindingID:             "bind-baic-1",
		Provider:              modelapi.ProviderBusinessAICode,
		Model:                 "claude-opus-5-5",
		ModelVersion:          "claude-opus-5-5",
		InputCeiling:          32000,
		CombinedOutputCeiling: 4096,
		SourceRef:             "https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings",
		IssuedAt:              now.Add(-time.Hour),
		ExpiresAt:             now.Add(24 * time.Hour),
	}

	missingBoth := base
	if _, err := newDeclaredProviderLimits([]providerLimitEvidence{missingBoth}, now); err == nil {
		t.Fatal("expected newDeclaredProviderLimits to reject empty billing_account and region for google-businessaicode")
	}

	missingRegion := base
	missingRegion.BillingAccount = "ge-prod"
	if _, err := newDeclaredProviderLimits([]providerLimitEvidence{missingRegion}, now); err == nil {
		t.Fatal("expected newDeclaredProviderLimits to reject empty region for google-businessaicode")
	}

	missingBilling := base
	missingBilling.Region = "global"
	if _, err := newDeclaredProviderLimits([]providerLimitEvidence{missingBilling}, now); err == nil {
		t.Fatal("expected newDeclaredProviderLimits to reject empty billing_account for google-businessaicode")
	}

	complete := base
	complete.BillingAccount = "ge-prod"
	complete.Region = "global"
	authority, err := newDeclaredProviderLimits([]providerLimitEvidence{complete}, now)
	if err != nil {
		t.Fatalf("newDeclaredProviderLimits rejected complete google-businessaicode evidence: %v", err)
	}
	proof, err := authority.Bounds(context.Background(), api.QuotaBoundsRequest{
		TenantID:        "tenant",
		BindingID:       "bind-baic-1",
		Model:           "claude-opus-5-5",
		RequestedOutput: 512,
		At:              now,
		Target: quotaplex.Target{
			Plane:          "llmplex",
			Provider:       modelapi.ProviderBusinessAICode,
			Operation:      modelapi.BusinessAICodeGenerateOperation,
			ModelVersion:   "claude-opus-5-5",
			BillingAccount: "ge-prod",
			Region:         "global",
		},
	})
	if err != nil {
		t.Fatalf("Bounds failed for matching google-businessaicode evidence: %v", err)
	}
	if proof.NativeBounds["uncached_input_tokens"] != 32000 || proof.NativeBounds["output_tokens"] != 512 || proof.NativeBounds["thought_tokens"] != 512 {
		t.Fatalf("unexpected NativeBounds: %+v", proof.NativeBounds)
	}
}
