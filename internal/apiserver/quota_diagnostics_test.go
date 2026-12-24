package apiserver

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestQuotaRuntimeDiagnosticsAndLimitExpiryAlert(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := base

	limits, err := newDeclaredProviderLimits([]providerLimitEvidence{
		{
			ID:                    "lim-expiring",
			TenantID:              "tenant-a",
			BindingID:             "bind-expiring",
			Provider:              modelapi.ProviderBusinessAICode,
			Model:                 "base-medium",
			ModelVersion:          "base",
			BillingAccount:        "proj-1",
			Region:                "global",
			InputCeiling:          100000,
			CombinedOutputCeiling: 8192,
			SourceRef:             "doc-1",
			IssuedAt:              base.Add(-24 * time.Hour),
			ExpiresAt:             base.Add(3 * 24 * time.Hour),
		},
		{
			ID:                    "lim-expired",
			TenantID:              "tenant-a",
			BindingID:             "bind-expired",
			Provider:              modelapi.ProviderBusinessAICode,
			Model:                 "base-medium",
			ModelVersion:          "base",
			BillingAccount:        "proj-1",
			Region:                "global",
			InputCeiling:          100000,
			CombinedOutputCeiling: 8192,
			SourceRef:             "doc-2",
			IssuedAt:              base.Add(-48 * time.Hour),
			ExpiresAt:             base.Add(-1 * time.Hour),
		},
	}, base)
	if err != nil {
		t.Fatalf("newDeclaredProviderLimits: %v", err)
	}

	rt := &quotaRuntime{
		limits:    limits,
		warnAfter: time.Hour,
		clock:     func() time.Time { return now },
	}

	conditions, err := rt.alertConditions(t.Context(), "tenant-a")
	if err != nil || len(conditions) != 2 {
		t.Fatalf("expected 2 conditions, got %v: %+v", err, conditions)
	}
	for _, c := range conditions {
		if c.Event.Type != alerts.EventProviderLimitExpiry || c.Event.ValidateContentFree() != nil {
			t.Fatalf("unexpected condition: %+v", c)
		}
	}
	if other, err := rt.alertConditions(t.Context(), "tenant-b"); err != nil || len(other) != 0 {
		t.Fatalf("conditions leaked to another tenant: %v %+v", err, other)
	}

	health, ok := rt.healthMetrics()
	if !ok || health.ExpiredProviderLimits != 1 || health.ExpiringProviderLimits != 1 {
		t.Fatalf("unexpected health metrics: ok=%v %+v", ok, health)
	}

	// Pending failures should be counted in healthMetrics and logged once an hour,
	// however many there are.
	logs := captureLog(t)
	fake := &scriptedRecovery{}
	rt.workers = []quotaWorker{{tenant: "tenant-a", recovery: fake}}
	failing := func(failed int) map[string][]scriptedPage {
		return map[string][]scriptedPage{"loans": {{report: quotaplex.RecoveryReport{
			Done: true, Failed: failed, Failures: []quotaplex.RecoveryFailure{{ID: "loan-1", Code: "settlement_conflict"}},
		}}}}
	}
	for _, scan := range []struct {
		at     time.Duration
		failed int
	}{{0, 1}, {10 * time.Minute, 3}, {65 * time.Minute, 2}} {
		now, fake.script = base.Add(scan.at), failing(scan.failed)
		rt.pass(t.Context())
	}
	if n := strings.Count(logs.String(), "quota recovery has pending failures"); n != 2 || !strings.Contains(logs.String(), `"codes":{"settlement_conflict":1}`) || strings.Contains(logs.String(), "loan-1") {
		t.Fatalf("%d warnings in 65 minutes: %s", n, logs)
	}
	// A failure that was gone in between is a new one, also within the hour.
	for _, script := range []map[string][]scriptedPage{nil, failing(2)} {
		fake.script = script
		rt.pass(t.Context())
	}
	if n := strings.Count(logs.String(), "quota recovery has pending failures"); n != 3 {
		t.Fatalf("%d warnings after the failure came back: %s", n, logs)
	}

	health, _ = rt.healthMetrics()
	if health.PendingRecoveryFailures != 2 {
		t.Fatalf("expected PendingRecoveryFailures=2, got %d", health.PendingRecoveryFailures)
	}

	warnings, err := rt.Diagnostics(context.Background(), "tenant-a")
	if err != nil {
		t.Fatalf("Diagnostics: %v", err)
	}
	codes := map[string]bool{}
	for _, w := range warnings {
		codes[w.Code] = true
	}
	for _, want := range []string{"QUOTA_PROVIDER_LIMIT_EXPIRED", "QUOTA_PROVIDER_LIMIT_EXPIRING", "QUOTA_RECOVERY_PENDING_FAILURES"} {
		if !codes[want] {
			t.Fatalf("expected warning code %s in diagnostics, got %+v", want, warnings)
		}
	}

	// Clearing failures resets count and diagnostic warning.
	rt.pass(t.Context())
	warnings, err = rt.Diagnostics(context.Background(), "tenant-a")
	if err != nil {
		t.Fatalf("Diagnostics after clear: %v", err)
	}
	for _, w := range warnings {
		if w.Code == "QUOTA_RECOVERY_PENDING_FAILURES" {
			t.Fatalf("expected pending failure warning to clear, got %+v", warnings)
		}
	}

	// Other tenant sees no tenant-a warnings.
	otherWarnings, err := rt.Diagnostics(context.Background(), "tenant-b")
	if err != nil {
		t.Fatalf("Diagnostics tenant-b: %v", err)
	}
	if len(otherWarnings) != 0 {
		t.Fatalf("expected tenant isolation in diagnostics, got %+v", otherWarnings)
	}
	var _ []api.OperatorWarning = otherWarnings
}
