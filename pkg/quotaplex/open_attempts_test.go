package quotaplex

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"
)

// auditOpenAttempts runs one whole round of the audit.
func auditOpenAttempts(t *testing.T, worker *Recovery) (listed int) {
	t.Helper()
	for range 100 {
		audit, err := worker.AuditAttempts(t.Context(), worker.engine.tenant)
		if err != nil {
			t.Fatal(err)
		}
		listed += audit.Listed
		if !audit.Due {
			if !audit.Complete {
				t.Fatal("the round ended without completing the audit")
			}
			return listed
		}
	}
	t.Fatal("the audit does not end")
	return 0
}

// openIDs returns the attempts on the list, as stored.
func openIDs(t *testing.T, engine *Engine) []string {
	t.Helper()
	var ids []string
	if err := engine.store.View(t.Context(), engine.tenant, func(tx Tx) error {
		ids = nil
		entries, err := tx.List(openAttemptKind)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			var open openAttemptRecord
			if err := DecodeStoreValue(entry.Value, &open); err != nil {
				return err
			}
			if entry.ID != openAttemptKey("human", open.AttemptID).ID {
				return fmt.Errorf("entry of %s has the wrong key", open.AttemptID)
			}
			ids = append(ids, open.AttemptID)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	return ids
}

func requireOpen(t *testing.T, engine *Engine, want ...string) {
	t.Helper()
	if got := openIDs(t, engine); !slices.Equal(got, want) {
		t.Fatalf("open attempts %v, want %v", got, want)
	}
}

func openFixture(t *testing.T, now *time.Time) (*Engine, *Recovery) {
	t.Helper()
	engine := engineFixture(t, roomyPolicy(*now), func() time.Time { return *now }, NewMemoryStore())
	engineActivate(t, engine, "")
	worker, err := NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	return engine, worker
}

func TestOpenAttemptsFollowTheLifecycle(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine, _ := openFixture(t, &now)
	requireOpen(t, engine)

	engineAdmit(t, engine, engineFixtureDemand(now, "aborted", 1))
	requireOpen(t, engine, "aborted")
	if err := engine.Abort(ctx, "tenant", "aborted"); err != nil {
		t.Fatal(err)
	}
	requireOpen(t, engine)

	direct := terminalEvidenceFixture(t, engine, now, "direct", "event-direct", 3)
	if _, err := engine.Settle(ctx, direct.Settlement); err != nil {
		t.Fatal(err)
	}
	requireOpen(t, engine)

	unknown := terminalEvidenceFixture(t, engine, now, "unknown", "event-unknown", 3)
	if err := engine.MarkUnknown(ctx, unknown.Settlement.Claim, "timeout"); err != nil {
		t.Fatal(err)
	}
	// Accepted evidence alone releases nothing.
	if _, err := engine.EnqueueTerminal(ctx, unknown); err != nil {
		t.Fatal(err)
	}
	requireOpen(t, engine, "unknown")
	if _, err := engine.ProcessTerminal(ctx, "tenant", "event-unknown"); err != nil {
		t.Fatal(err)
	}
	requireOpen(t, engine)

	denied := engineFixtureDemand(now, "denied", 1000)
	if decision := engineAdmit(t, engine, denied); decision.Allowed {
		t.Fatal(decision)
	}
	requireOpen(t, engine)

	// Replays of an ended attempt do not list it again.
	if decision := engineAdmit(t, engine, engineFixtureDemand(now, "direct", 10)); decision.State != "settled" {
		t.Fatal(decision)
	}
	requireOpen(t, engine)
}

// forget removes the entry of an attempt, which leaves the store as release 2.2
// would have written it.
func forget(t *testing.T, engine *Engine, attempts ...string) {
	t.Helper()
	if err := engine.store.Update(t.Context(), engine.tenant, func(tx Tx) error {
		for _, attempt := range attempts {
			if err := tx.Delete(openAttemptKind, openAttemptKey("human", attempt).ID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAuditListsAttemptsOfAnEarlierRelease(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine, worker := openFixture(t, &now)
	unknownFixture(t, engine, engineFixtureDemand(now, "old-unknown", 5))
	engineAdmit(t, engine, engineFixtureDemand(now, "old-admitted", 5))
	settled := terminalEvidenceFixture(t, engine, now, "old-settled", "event", 5)
	if _, err := engine.CompleteTerminal(ctx, settled); err != nil {
		t.Fatal(err)
	}
	forget(t, engine, "old-unknown", "old-admitted")

	// Until the audit is through, a summary says that it may miss something.
	report, err := worker.RecoverAttempts(ctx, RecoveryPage{TenantID: "tenant", Limit: 16})
	if err != nil || report.Scanned != 0 || !report.Done || !report.Unknown.Unaudited || report.Unknown.Complete() {
		t.Fatalf("%+v %+v %v", report, report.Unknown, err)
	}
	inventory, err := engine.InventoryUnknown(ctx, "tenant", 0, "", 16)
	if err != nil || !inventory.Unaudited || inventory.Unknown.Complete() {
		t.Fatalf("%+v %v", inventory, err)
	}

	if listed := auditOpenAttempts(t, worker); listed != 2 {
		t.Fatalf("listed %d", listed)
	}
	requireOpen(t, engine, "old-admitted", "old-unknown")
	report, err = worker.RecoverAttempts(ctx, RecoveryPage{TenantID: "tenant", Limit: 16})
	if err != nil || report.Unknown.Attempts != 1 || !report.Unknown.Complete() {
		t.Fatalf("%+v %v", report.Unknown, err)
	}

	// The round is over: nothing is read until the next one. It comes soon after
	// a round that found something, since older replicas may still be admitting.
	forget(t, engine, "old-unknown")
	now = now.Add(attemptAuditRepeat - time.Second)
	if listed := auditOpenAttempts(t, worker); listed != 0 {
		t.Fatal("the audit ran before it was due")
	}
	now = now.Add(time.Second)
	if listed := auditOpenAttempts(t, worker); listed != 1 {
		t.Fatal("the next round missed an attempt")
	}
	now = now.Add(attemptAuditRepeat)
	if listed := auditOpenAttempts(t, worker); listed != 0 {
		t.Fatal("nothing was missing")
	}
	forget(t, engine, "old-unknown")
	now = now.Add(attemptAuditRepeat)
	if listed := auditOpenAttempts(t, worker); listed != 0 {
		t.Fatal("a round without findings is followed by a long pause")
	}
	now = now.Add(attemptAuditInterval)
	if listed := auditOpenAttempts(t, worker); listed != 1 {
		t.Fatal("the daily round missed an attempt")
	}
}

func TestAuditSharesItsProgress(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine, first := openFixture(t, &now)
	second, err := NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	const count = attemptAuditPage + 5
	var missing []string
	if err := engine.store.Update(t.Context(), "tenant", func(tx Tx) error {
		missing = nil
		for i := range count {
			id := fmt.Sprintf("attempt-%04d", i)
			missing = append(missing, id)
			demand := engineFixtureDemand(now, id, 1)
			if err := tx.Create(attemptKind, id, attemptRecord{Demand: demand, Decision: Decision{TenantID: "tenant", AttemptID: id, State: "unknown"}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	one, err := first.AuditAttempts(t.Context(), "tenant")
	if err != nil || one.Listed != attemptAuditPage || !one.Due || one.Complete {
		t.Fatalf("%+v %v", one, err)
	}
	two, err := second.AuditAttempts(t.Context(), "tenant")
	if err != nil || two.Listed != count-attemptAuditPage || two.Due || !two.Complete {
		t.Fatalf("the second replica repeated the first one's page: %+v %v", two, err)
	}
	requireOpen(t, engine, missing...)
}

// Replicas of release 2.2 end attempts without taking them off the list.
func TestRecoveryCorrectsStaleEntries(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine, worker := openFixture(t, &now)
	unknownFixture(t, engine, engineFixtureDemand(now, "open", 5))
	settled := terminalEvidenceFixture(t, engine, now, "ended", "event", 5)
	if _, err := engine.CompleteTerminal(ctx, settled); err != nil {
		t.Fatal(err)
	}
	misplaced := openAttemptKey("someone-else", "open")
	if err := engine.store.Update(ctx, "tenant", func(tx Tx) error {
		if err := listAttempt(tx, "human", "ended"); err != nil {
			return err
		}
		if err := listAttempt(tx, "human", "gone"); err != nil {
			return err
		}
		if err := tx.Put(misplaced.Kind, misplaced.ID, openAttemptRecord{AttemptID: "open"}); err != nil {
			return err
		}
		return tx.Put(openAttemptKind, "0-malformed", map[string]string{"other": "shape"})
	}); err != nil {
		t.Fatal(err)
	}
	auditOpenAttempts(t, worker)
	report, err := worker.RecoverAttempts(ctx, RecoveryPage{TenantID: "tenant", Limit: 16})
	if err != nil || report.Failed != 0 || report.Unknown.Attempts != 1 {
		t.Fatalf("%+v %v", report, err)
	}
	requireOpen(t, engine, "open")
}

// An attempt that cannot be read may hold capacity. It stays on the list, is
// reported and does not hide the others.
func TestUnreadableAttemptStaysVisible(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine, worker := openFixture(t, &now)
	unknownFixture(t, engine, engineFixtureDemand(now, "readable", 5))
	unknownFixture(t, engine, engineFixtureDemand(now, "broken", 5))
	if err := engine.store.Update(ctx, "tenant", func(tx Tx) error {
		return tx.Put(attemptKind, "broken", json.RawMessage(`{"demand":7}`))
	}); err != nil {
		t.Fatal(err)
	}
	auditOpenAttempts(t, worker)
	for range 2 {
		report, err := worker.RecoverAttempts(ctx, RecoveryPage{TenantID: "tenant", Limit: 16})
		if err != nil || report.Unknown.Attempts != 1 || report.Unknown.Unreadable != 1 || report.Unknown.Complete() || report.Failed != 1 {
			t.Fatalf("%+v %v", report, err)
		}
	}
	inventory, err := engine.InventoryUnknown(ctx, "tenant", 0, "", 16)
	if err != nil || inventory.Unknown.Unreadable != 1 || len(inventory.Records) != 2 || !slices.ContainsFunc(inventory.Records, func(r Record) bool { return r.ID == "broken" }) {
		t.Fatalf("%+v %v", inventory, err)
	}
	info, err := engine.GetAttempt(ctx, "tenant", "readable")
	if err != nil {
		t.Fatal(err)
	}
	key := terminalTokenKey(t, info)
	holds, complete, err := engine.PrincipalUnknownExposure(ctx, "tenant", "human", map[string]struct{}{key: {}})
	if err != nil || complete || holds[key].Attempts != 1 {
		t.Fatal("an unreadable attempt must make the figure a lower bound", holds, complete, err)
	}
	// Nobody else is affected, unless the audit could not tell whose it is.
	if _, complete, err = engine.PrincipalUnknownExposure(ctx, "tenant", "someone-else", map[string]struct{}{key: {}}); err != nil || complete {
		t.Fatal("an attempt without a known principal may belong to anyone", complete, err)
	}
}
