package quotaplex

import (
	"context"
	"testing"
	"time"
)

// A call that the provider ended gets no report any more. If the operator lets calls
// without one end by themselves, it is booked with the next pass. A call that may still
// run waits for its time.
func TestCallEndedByTheProviderIsBookedWithoutAWait(t *testing.T) {
	for name, test := range map[string]struct {
		disconnect, unknown time.Duration
		booked              bool
	}{
		"on":                        {unknown: 10 * time.Minute, booked: true},
		"off":                       {},
		"only for clients who left": {disconnect: 10 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
			policy := engineFixturePolicy(now)
			policy.Rates, policy.Concurrency = nil, nil
			engine := engineFixture(t, policy, func() time.Time { return now }, NewMemoryStore())
			engineActivate(t, engine, "")
			worker, err := NewRecovery(engine, nil)
			if err != nil {
				t.Fatal(err)
			}
			var labels []string
			worker.SetAutoResolution(test.disconnect, test.unknown, func(_ context.Context, reason string) { labels = append(labels, reason) })
			auditOpenAttempts(t, worker)
			for id, reason := range map[string]string{"ended": UnknownProviderEnded, "given up": "terminal usage unavailable"} {
				if decision := engineAdmit(t, engine, engineFixtureDemand(now, id, 40)); !decision.Allowed {
					t.Fatal(decision)
				}
				claim, err := engine.ClaimDispatch(ctx, "tenant", id)
				if err != nil {
					t.Fatal(err)
				}
				if err := engine.MarkUnknownWithUsage(ctx, claim, reason, PartialUsage{Estimated: Vector{"tokens": 7}}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := worker.RecoverAttempts(ctx, RecoveryPage{TenantID: "tenant", Limit: 100}); err != nil {
				t.Fatal(err)
			}
			requireAttempt(t, engine, "given up", "unknown", "terminal usage unavailable")
			if !test.booked {
				requireAttempt(t, engine, "ended", "unknown", UnknownProviderEnded)
				return
			}
			info := requireAttempt(t, engine, "ended", "settled", UnknownProviderEnded)
			if info.Actual["tokens"] != 7 || info.UsageBasis["tokens"] != UsageEstimated {
				t.Errorf("not booked with the estimate: %v %v", info.Actual, info.UsageBasis)
			}
			if len(labels) != 1 || labels[0] != UnknownProviderEnded {
				t.Errorf("reported as %v", labels)
			}
		})
	}
}
