package apiserver

import (
	"testing"
	"time"
)

func TestProviderLimitTenantDigestsAreIsolatedAndCanonical(t *testing.T) {
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	build := func(es ...providerLimitEvidence) *declaredProviderLimits {
		t.Helper()
		a, err := newDeclaredProviderLimits(es, now)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a, b := sampleProviderLimit(now), sampleProviderLimit(now)
	b.TenantID = "neighbor"
	stream := b
	stream.BindingID = "stream"
	before := build(a, b, stream)
	reordered := build(stream, a, b)
	if before.ConfigurationDigest() != reordered.ConfigurationDigest() || before.TenantConfigurationDigest(b.TenantID) != reordered.TenantConfigurationDigest(b.TenantID) {
		t.Fatal("reordering attestations changed a pin")
	}
	if before.TenantConfigurationDigest(b.TenantID) != build(b, stream).ConfigurationDigest() || before.TenantConfigurationDigest("missing") != build().ConfigurationDigest() {
		t.Fatal("tenant pin is not its complete canonical subset")
	}
	a.ExpiresAt = a.ExpiresAt.Add(7 * 24 * time.Hour)
	renewed := build(a, b, stream)
	if before.ConfigurationDigest() == renewed.ConfigurationDigest() || before.TenantConfigurationDigest(a.TenantID) == renewed.TenantConfigurationDigest(a.TenantID) || before.TenantConfigurationDigest(b.TenantID) != renewed.TenantConfigurationDigest(b.TenantID) {
		t.Fatal("renewing one tenant must change the legacy and that tenant's pins only")
	}
}
