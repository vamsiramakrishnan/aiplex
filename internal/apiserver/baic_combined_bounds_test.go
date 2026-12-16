package apiserver

import (
	"context"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestDeclaredBAICCombinedTokenBoundsPinAuthority(t *testing.T) {
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	e := providerLimitEvidence{ID: "ev", TenantID: "tenant", BindingID: "binding", Provider: modelapi.ProviderBusinessAICode, Model: "model", ModelVersion: "model-001", BillingAccount: "project", Region: "global", InputCeiling: 1000, CombinedOutputCeiling: 100, SourceRef: "verified", IssuedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour)}
	req := api.QuotaBoundsRequest{TenantID: e.TenantID, BindingID: e.BindingID, Model: e.Model, RequestedOutput: 20, At: now, Target: quotaplex.Target{Provider: e.Provider, ModelVersion: e.ModelVersion, BillingAccount: e.BillingAccount, Region: e.Region}}
	var oldDigest, oldRef string
	for _, enabled := range []bool{false, true} {
		e.CombinedTokenBounds = enabled
		a, err := newDeclaredProviderLimits([]providerLimitEvidence{e}, now)
		if err != nil {
			t.Fatal(err)
		}
		proof, err := a.Bounds(context.Background(), req)
		if err != nil || proof.CombinedTokenBounds != enabled || proof.NativeBounds["thought_tokens"] != 20 || proof.NativeBounds["cached_tokens"] != 1000 {
			t.Fatalf("unexpected proof %+v %v", proof, err)
		}
		if oldDigest == a.ConfigurationDigest() || oldRef == proof.EvidenceRef {
			t.Fatal("combined evidence must be pinned in the manifest and proof")
		}
		oldDigest, oldRef = a.ConfigurationDigest(), proof.EvidenceRef
	}
	e.Provider = "google"
	if _, err := newDeclaredProviderLimits([]providerLimitEvidence{e}, now); err == nil {
		t.Fatal("combined token bounds enabled for a different provider")
	}
	e.Provider, e.CombinedOutputCeiling = modelapi.ProviderBusinessAICode, 0
	if _, err := newDeclaredProviderLimits([]providerLimitEvidence{e}, now); err == nil {
		t.Fatal("combined token bounds enabled without output evidence")
	}
}
