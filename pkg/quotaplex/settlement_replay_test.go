package quotaplex

import (
	"errors"
	"testing"
	"time"
)

// Exercise both orders of direct delivery and durable outbox delivery, including
// identical zero-dollar outcomes with distinct provider pricing provenance.
func FuzzSettlementReplay(f *testing.F) {
	f.Add(uint16(0), false, false, false)
	f.Add(uint16(7), true, true, false)
	f.Add(uint16(10), false, true, true)
	f.Add(uint16(15), true, false, true)
	f.Fuzz(func(t *testing.T, tokens uint16, unpriced, queued, proof bool) {
		ctx := t.Context()
		now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		store := NewMemoryStore()
		engine := engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, store)
		engineActivate(t, engine, "")
		evidence := terminalEvidenceFixture(t, engine, now, "attempt", "event", int64(tokens))
		evidence.Settlement.Unpriced = unpriced
		if proof {
			evidence.Settlement.ModelVersion = "resolved-v1"
		}
		if queued {
			if _, err := engine.EnqueueTerminal(ctx, evidence); err != nil {
				t.Fatal(err)
			}
			if ack, err := engine.ProcessTerminal(ctx, "tenant", "event"); err != nil || ack.Status != UsageSettled {
				t.Fatal(ack, err)
			}
		} else if _, err := engine.Settle(ctx, evidence.Settlement); err != nil {
			t.Fatal(err)
		}

		// Simulate losing the response and restarting the worker.
		engine = engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, store)
		for _, event := range []string{"event", "second-observation"} {
			changed := evidence
			changed.Settlement.EventID = event
			changed.Settlement.Unpriced = !unpriced
			if _, err := engine.Settle(ctx, changed.Settlement); !errors.Is(err, ErrConflict) {
				t.Fatalf("changed pricing in direct replay %q: %v", event, err)
			}
			if _, err := engine.EnqueueTerminal(ctx, changed); !errors.Is(err, ErrConflict) {
				t.Fatalf("changed pricing in outbox replay %q: %v", event, err)
			}
			replay := evidence.Settlement
			replay.EventID = event
			if _, err := engine.Settle(ctx, replay); err != nil {
				t.Fatal(err)
			}
		}
		if ack, err := engine.EnqueueTerminal(ctx, evidence); err != nil || ack.Status != UsageSettled {
			t.Fatal(ack, err)
		}
		info, err := engine.GetAttempt(ctx, "tenant", "attempt")
		if err != nil || info.Unpriced != unpriced || info.Decision.Overrun != (tokens > 10) {
			t.Fatal(info, err)
		}
		usd := (3*int64(tokens) + 1) / 2
		if unpriced {
			usd = 0
		}
		want := Vector{"tokens": int64(tokens), "usd": usd}
		for _, limit := range info.Plan.Budgets {
			bal, err := engine.BudgetBalance(ctx, "tenant", limit.Key)
			if err != nil || bal.Held != 0 || bal.Consumed != want[limit.MeterID] || bal.Available != limit.Limit-want[limit.MeterID] {
				t.Fatal(bal, err)
			}
		}
	})
}

func TestPendingTerminalEvidencePinsUsageAndEvent(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	engine := engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	first := terminalEvidenceFixture(t, engine, now, "one", "event", 7)
	second := terminalEvidenceFixture(t, engine, now, "two", "other", 3)
	if _, err := engine.EnqueueTerminal(ctx, first); err != nil {
		t.Fatal(err)
	}
	changed := first.Settlement
	changed.Unpriced = true
	alternate := first.Settlement
	alternate.EventID = "another-event"
	alternate.Usage = Vector{"requests": 1, "tokens": 2}
	other := second.Settlement
	other.EventID = first.Settlement.EventID
	for _, s := range []Settlement{changed, alternate, other} {
		if _, err := engine.Settle(ctx, s); !errors.Is(err, ErrConflict) {
			t.Fatalf("direct settlement displaced queued evidence for %s/%s: %v", s.AttemptID, s.EventID, err)
		}
	}
	if ack, err := engine.ProcessTerminal(ctx, "tenant", "event"); err != nil || ack.Status != UsageSettled {
		t.Fatal(ack, err)
	}
	if _, err := engine.Settle(ctx, second.Settlement); err != nil {
		t.Fatal(err)
	}
}

// Earlier releases persisted the flag in the outbox but lost it on the attempt.
func TestUnpricedWorkerRestartAcrossUpgrade(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	store := NewMemoryStore()
	engine := engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, store)
	engineActivate(t, engine, "")
	evidence := terminalEvidenceFixture(t, engine, now, "attempt", "event", 7)
	evidence.Settlement.Unpriced = true
	if _, err := engine.EnqueueTerminal(ctx, evidence); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Settle(ctx, evidence.Settlement); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(ctx, "tenant", func(tx Tx) error {
		var attempt attemptRecord
		if err := tx.Get(attemptKind, "attempt", &attempt); err != nil {
			return err
		}
		attempt.Unpriced = false
		return tx.Put(attemptKind, "attempt", attempt)
	}); err != nil {
		t.Fatal(err)
	}
	restarted := engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, store)
	if ack, err := restarted.ProcessTerminal(ctx, "tenant", "event"); err != nil || ack.Status != UsageSettled {
		t.Fatal(ack, err)
	}
	info, err := restarted.GetAttempt(ctx, "tenant", "attempt")
	if err != nil || !info.Unpriced || info.Actual["usd"] != 0 {
		t.Fatal(info, err)
	}
	bal, err := restarted.BudgetBalance(ctx, "tenant", terminalTokenKey(t, info))
	if err != nil || bal.Consumed != 7 || bal.Held != 0 {
		t.Fatal(bal, err)
	}
}

func TestDirectAndQueuedSettlementRace(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for range 15 {
		engine := engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, NewMemoryStore())
		engineActivate(t, engine, "")
		evidence := terminalEvidenceFixture(t, engine, now, "attempt", "event", 7)
		direct := evidence.Settlement
		direct.Unpriced = true
		direct.EventID = "direct"
		begin := make(chan struct{})
		enqueueResult := make(chan error, 1)
		go func() {
			<-begin
			_, err := engine.EnqueueTerminal(ctx, evidence)
			enqueueResult <- err
		}()
		close(begin)
		_, directErr := engine.Settle(ctx, direct)
		queuedErr := <-enqueueResult
		switch {
		case queuedErr == nil && errors.Is(directErr, ErrConflict):
			if ack, err := engine.ProcessTerminal(ctx, "tenant", "event"); err != nil || ack.Status != UsageSettled {
				t.Fatal(ack, err)
			}
		case directErr == nil && errors.Is(queuedErr, ErrConflict):
			if _, err := engine.GetUsageAcknowledgement(ctx, "tenant", "event"); !errors.Is(err, ErrNotFound) {
				t.Fatal("conflicting event stayed queued", err)
			}
		default:
			t.Fatalf("expected one winner, got direct %v queued %v", directErr, queuedErr)
		}
		info, err := engine.GetAttempt(ctx, "tenant", "attempt")
		if err != nil || info.Unpriced != (directErr == nil) || info.Actual["tokens"] != 7 {
			t.Fatal(info, err)
		}
	}
}
