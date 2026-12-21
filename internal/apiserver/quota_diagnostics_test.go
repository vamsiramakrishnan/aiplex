package apiserver

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

type captureAlertSink struct {
	mu     sync.Mutex
	events []alerts.Event
}

func (s *captureAlertSink) Enqueue(ev alerts.Event) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return true
}

func (s *captureAlertSink) snapshot() []alerts.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]alerts.Event(nil), s.events...)
}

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

	sink := &captureAlertSink{}
	rt := &quotaRuntime{
		limits:    limits,
		alertSink: sink,
		warnAfter: time.Hour,
		clock:     func() time.Time { return now },
	}

	rt.warnLimitExpiry()
	// Calling again at the same timestamp must not emit duplicate alerts.
	rt.warnLimitExpiry()

	evts := sink.snapshot()
	if len(evts) != 2 {
		t.Fatalf("expected 2 provider_limit_expiry alerts, got %d: %+v", len(evts), evts)
	}
	for _, ev := range evts {
		if ev.Type != alerts.EventProviderLimitExpiry {
			t.Fatalf("unexpected alert type: %s", ev.Type)
		}
	}

	health, ok := rt.healthMetrics()
	if !ok || health.ExpiredProviderLimits != 1 || health.ExpiringProviderLimits != 1 {
		t.Fatalf("unexpected health metrics: ok=%v %+v", ok, health)
	}

	// Pending failures should be counted in healthMetrics and deduplicated within 1 hour.
	rt.recordRecoveryFailures("tenant-a", 0, quotaplex.RecoveryReport{
		Failed:   2,
		Failures: []quotaplex.RecoveryFailure{{ID: "ev-1", Code: "model_version_mismatch"}},
	})
	firstWarned := rt.failureWarnings[quotaFailureWarnKey{tenant: "tenant-a", kind: 0}].warnedAt
	now = base.Add(10 * time.Minute)
	rt.recordRecoveryFailures("tenant-a", 0, quotaplex.RecoveryReport{
		Failed:   2,
		Failures: []quotaplex.RecoveryFailure{{ID: "ev-1", Code: "model_version_mismatch"}},
	})
	if got := rt.failureWarnings[quotaFailureWarnKey{tenant: "tenant-a", kind: 0}].warnedAt; !got.Equal(firstWarned) {
		t.Fatalf("expected identical failure within 1h to be deduplicated, warnedAt changed %v -> %v", firstWarned, got)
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
	rt.recordRecoveryFailures("tenant-a", 0, quotaplex.RecoveryReport{Failed: 0})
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
