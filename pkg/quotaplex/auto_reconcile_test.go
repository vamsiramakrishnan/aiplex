package quotaplex

import (
	"context"
	"testing"
	"time"
)

func TestRecoveryAutoResolvesClientDisconnectAndReportsPrincipalUnknownExposure(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	policy := engineFixturePolicy(now)
	for i := range policy.Rates {
		policy.Rates[i].Rate = 20
		policy.Rates[i].Burst = 20
	}
	for i := range policy.Concurrency {
		policy.Concurrency[i].Limit = 20
	}
	for i := range policy.Budgets {
		policy.Budgets[i].Limit = 1000
	}
	engine := engineFixture(t, policy, func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")

	// Admit and claim a request with worst-case bound = 10 tokens.
	ev := terminalEvidenceFixture(t, engine, now, "disconnect-1", "ev-unused", 3)
	if err := engine.MarkUnknownWithObserved(ctx, ev.Settlement.Claim, "client_disconnected", Vector{"tokens": 3}); err != nil {
		t.Fatalf("MarkUnknownWithObserved: %v", err)
	}
	info, err := engine.GetAttempt(ctx, "tenant", "disconnect-1")
	if err != nil {
		t.Fatalf("GetAttempt: %v", err)
	}
	if info.UnknownReason != "client_disconnected" || info.ObservedUsage["tokens"] != 3 || !info.UnknownAt.Equal(now) {
		t.Fatalf("unexpected attempt unknown metadata: reason=%q observed=%v unknownAt=%v", info.UnknownReason, info.ObservedUsage, info.UnknownAt)
	}
	tokKey := terminalTokenKey(t, info)
	worker, err := NewRecovery(engine, nil)
	if err != nil {
		t.Fatalf("NewRecovery: %v", err)
	}
	if _, complete, err := engine.PrincipalUnknownExposure(ctx, "tenant", info.Demand.Context.PrincipalID, map[string]struct{}{tokKey: {}}); err != nil || complete {
		t.Fatalf("the list of open attempts was called complete before its first audit: %v", err)
	}
	auditOpenAttempts(t, worker)

	// PrincipalUnknownExposure must report the held exposure for the owning principal only.
	holds, complete, err := engine.PrincipalUnknownExposure(ctx, "tenant", info.Demand.Context.PrincipalID, map[string]struct{}{tokKey: {}})
	if err != nil || !complete {
		t.Fatalf("PrincipalUnknownExposure: err=%v complete=%v", err, complete)
	}
	if h := holds[tokKey]; h.Attempts != 1 || h.Amount != 10 {
		t.Fatalf("expected 1 unknown attempt holding 10, got %+v", h)
	}
	otherHolds, _, err := engine.PrincipalUnknownExposure(ctx, "tenant", "someone-else", map[string]struct{}{tokKey: {}})
	if err != nil || len(otherHolds) != 0 {
		t.Fatalf("expected isolation for other principal, got %+v err=%v", otherHolds, err)
	}

	// Also mark a batch attempt and a model_version_mismatch attempt as unknown;
	// neither may ever be auto-resolved even after expiry.
	evBatch := terminalEvidenceFixture(t, engine, now, "batch-1", "ev-batch", 2)
	if err := engine.MarkUnknown(ctx, evBatch.Settlement.Claim, "batch_results_pending"); err != nil {
		t.Fatalf("MarkUnknown batch: %v", err)
	}
	evDrift := terminalEvidenceFixture(t, engine, now, "drift-1", "ev-drift", 2)
	if err := engine.MarkUnknown(ctx, evDrift.Settlement.Claim, "model_version_mismatch"); err != nil {
		t.Fatalf("MarkUnknown drift: %v", err)
	}
	evStale := terminalEvidenceFixture(t, engine, now, "stale-1", "ev-stale", 2)
	if err := engine.MarkUnknownWithObserved(ctx, evStale.Settlement.Claim, "terminal usage unavailable", Vector{"tokens": 4}); err != nil {
		t.Fatalf("MarkUnknown stale: %v", err)
	}

	var autoReasons []string
	worker.SetAutoResolution(5*time.Minute, 24*time.Hour, func(_ context.Context, reason string) {
		autoReasons = append(autoReasons, reason)
	})

	// Before grace period elapses, all 4 unknown attempts remain pending and retain holds.
	now = now.Add(2 * time.Minute)
	report, err := worker.RecoverAttempts(ctx, RecoveryPage{TenantID: "tenant", Limit: 32})
	if err != nil || report.Settled != 0 || report.Unknown.Attempts != 4 {
		t.Fatalf("expected 0 settled and 4 unknown before grace, got report=%+v err=%v", report, err)
	}

	// After 5m grace period, only client_disconnected auto-settles from observed usage (3 tokens).
	now = now.Add(4 * time.Minute)
	report, err = worker.RecoverAttempts(ctx, RecoveryPage{TenantID: "tenant", Limit: 32})
	if err != nil || report.Settled != 1 || report.Unknown.Attempts != 3 {
		t.Fatalf("expected 1 settled and 3 unknown after disconnect grace, got report=%+v err=%v", report, err)
	}
	if len(autoReasons) != 1 || autoReasons[0] != "client_disconnected" {
		t.Fatalf("expected auto reason client_disconnected, got %v", autoReasons)
	}
	afterDisconnect, err := engine.GetAttempt(ctx, "tenant", "disconnect-1")
	if err != nil || afterDisconnect.Decision.State != "settled" || afterDisconnect.Actual["tokens"] != 3 {
		t.Fatalf("expected disconnect-1 settled with observed 3 tokens, got %+v err=%v", afterDisconnect, err)
	}

	// After 24h unknown expiry, stale-1 auto-settles with observed 4 tokens, while batch-1 and drift-1 stay unknown!
	now = now.Add(24 * time.Hour)
	report, err = worker.RecoverAttempts(ctx, RecoveryPage{TenantID: "tenant", Limit: 32})
	if err != nil || report.Settled != 1 || report.Unknown.Attempts != 2 {
		t.Fatalf("expected 1 settled and 2 protected unknown after 24h, got report=%+v err=%v", report, err)
	}
	if len(autoReasons) != 2 || autoReasons[1] != "unknown_expired" {
		t.Fatalf("expected second auto reason unknown_expired, got %v", autoReasons)
	}
	afterStale, _ := engine.GetAttempt(ctx, "tenant", "stale-1")
	afterBatch, _ := engine.GetAttempt(ctx, "tenant", "batch-1")
	afterDrift, _ := engine.GetAttempt(ctx, "tenant", "drift-1")
	if afterStale.Decision.State != "settled" || afterStale.Actual["tokens"] != 4 {
		t.Fatalf("expected stale-1 settled with 4 tokens, got %+v", afterStale)
	}
	if afterBatch.Decision.State != "unknown" || afterDrift.Decision.State != "unknown" {
		t.Fatalf("expected batch-1 and drift-1 to stay unknown, got batch=%s drift=%s", afterBatch.Decision.State, afterDrift.Decision.State)
	}
}
