package quotaplex

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestRecoveryPoisonBackoffDoesNotStarveLaterTerminalEvidence(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	policy := engineFixturePolicy(now)
	policy.Meters["rows"] = Meter{ID: "rows", Unit: "rows", Billable: true}
	engine := engineFixture(t, policy, func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	poison := terminalEvidenceFixture(t, engine, now, "poison", "a-poison", 4)
	poison.Settlement.Usage["rows"] = 1 // Known raw work, unknown price: preserve facts.
	if _, err := engine.EnqueueTerminal(ctx, poison); err != nil {
		t.Fatal(err)
	}
	good := terminalEvidenceFixture(t, engine, now, "good", "b-good", 5)
	if _, err := engine.EnqueueTerminal(ctx, good); err != nil {
		t.Fatal(err)
	}
	worker, err := NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	report, err := worker.RunOnce(ctx, RecoveryPage{TenantID: "tenant", Limit: 16})
	if err != nil || report.Scanned != 2 || report.Settled != 1 || report.Failed != 1 || report.Pending != 1 || !report.Done {
		t.Fatal(report, err)
	}
	ack, err := engine.GetUsageAcknowledgement(ctx, "tenant", "a-poison")
	if err != nil || ack.Status != UsagePending || ack.LastErrorCode != "price_unavailable" {
		t.Fatal(ack, err)
	}
	if report, err = worker.RunOnce(ctx, RecoveryPage{TenantID: "tenant", Limit: 16}); err != nil || report.Scanned != 1 || report.Deferred != 1 || report.Failed != 0 {
		t.Fatal(report, err)
	}
	info, err := engine.GetAttempt(ctx, "tenant", "poison")
	if err != nil || info.Decision.State != "dispatching" {
		t.Fatal(info, err)
	}
	balance, err := engine.BudgetBalance(ctx, "tenant", terminalTokenKey(t, info))
	if err != nil || balance.Held != 10 || balance.Consumed != 5 {
		t.Fatal("poison lost exposure or healthy event double charged", balance, err)
	}
}

// The backlog counts what waits, not what failed just now: an event that keeps
// failing stays visible between two attempts to settle it.
func TestBacklogShowsWaitingAndFailingEvents(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	start := now
	policy := roomyPolicy(now)
	policy.Meters["rows"] = Meter{ID: "rows", Unit: "rows", Billable: true}
	engine := engineFixture(t, policy, func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	accept := func(attempt, event string, rows int64) {
		t.Helper()
		evidence := terminalEvidenceFixture(t, engine, now, attempt, event, 4)
		if rows > 0 {
			evidence.Settlement.Usage["rows"] = rows // has no price
		}
		if _, err := engine.EnqueueTerminal(t.Context(), evidence); err != nil {
			t.Fatal(err)
		}
	}
	accept("first", "a", 1)
	now = now.Add(time.Minute)
	accept("second", "b", 1)
	accept("third", "c", 0)
	worker, err := NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	// scan reads the whole list, two events at a time.
	scan := func(ctx context.Context) RecoveryReport {
		t.Helper()
		var sum RecoveryReport
		for !sum.Done {
			page, err := worker.RunOnce(ctx, RecoveryPage{TenantID: "tenant", AfterID: sum.NextAfterID, Limit: 2})
			if err != nil {
				t.Fatal(err)
			}
			sum.Merge(page)
		}
		return sum
	}
	requireBacklog := func(report RecoveryReport, events, failing int, oldest time.Duration) {
		t.Helper()
		b := report.Backlog
		if age, known := b.OldestAge(); b.Events != events || b.Failing["price_unavailable"] != failing || len(b.Failing) > 1 || !known || age != oldest {
			t.Fatalf("%+v", b)
		}
	}
	now = now.Add(time.Second)
	report := scan(t.Context())
	if report.Scanned != 3 || report.Settled != 1 || report.Failed != 2 || len(report.Failures) != 2 {
		t.Fatalf("%+v", report)
	}
	requireBacklog(report, 2, 2, now.Sub(start))

	report = scan(t.Context())
	if report.Scanned != 2 || report.Deferred != 2 || report.Failed != 0 {
		t.Fatalf("%+v", report)
	}
	requireBacklog(report, 2, 2, now.Sub(start))

	// Release 2.2 listed events without a time. The age of the oldest is then
	// unknown, but the event is counted.
	if err := engine.store.Update(t.Context(), "tenant", func(tx Tx) error {
		return tx.Put(terminalPendingKind, "a", terminalAttemptRecord{EventID: "a", Digest: "unread"})
	}); err != nil {
		t.Fatal(err)
	}
	report = scan(t.Context())
	if _, known := report.Backlog.OldestAge(); known || report.Backlog.Events != 2 || report.Backlog.UndatedEvents != 1 {
		t.Fatalf("%+v", report.Backlog)
	}
}

func TestRecoveryOnlyAbortsExpiredUndispatchedAdmission(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine := engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	if decision := engineAdmit(t, engine, engineFixtureDemand(now, "never-dispatched", 10)); !decision.Allowed {
		t.Fatal(decision)
	}
	evidence := terminalEvidenceFixture(t, engine, now, "possibly-dispatched", "event", 4)
	if err := engine.MarkUnknown(ctx, evidence.Settlement.Claim, "lost upstream response"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	worker, err := NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	report, err := worker.RecoverAttempts(ctx, RecoveryPage{TenantID: "tenant", Limit: 16})
	if err != nil || report.Aborted != 1 || report.Pending != 1 || report.Failed != 0 {
		t.Fatal(report, err)
	}
	absent, err := engine.GetAttempt(ctx, "tenant", "never-dispatched")
	if err != nil || absent.Decision.State != "aborted" {
		t.Fatal(absent, err)
	}
	uncertain, err := engine.GetAttempt(ctx, "tenant", "possibly-dispatched")
	if err != nil || uncertain.Decision.State != "unknown" {
		t.Fatal("expired membership forgave provider uncertainty", uncertain, err)
	}
	balance, err := engine.BudgetBalance(ctx, "tenant", terminalTokenKey(t, uncertain))
	if err != nil || balance.Held != 10 || balance.Consumed != 0 {
		t.Fatal(balance, err)
	}
}

func TestTrustedRecoveryResolverRetriesReadsAndPinsTerminalFacts(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine := engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	evidence := terminalEvidenceFixture(t, engine, now, "job-attempt", "job-terminal", 7)
	if err := engine.MarkUnknown(ctx, evidence.Settlement.Claim, "waiting for trusted completion"); err != nil {
		t.Fatal(err)
	}
	calls := 0
	ready := false
	worker, err := NewRecovery(engine, TrustedRecoveryResolverFunc(func(_ context.Context, info AttemptInfo) (*TerminalEvidence, error) {
		calls++
		if info.ProviderResource != "job/job-attempt" || info.Claim != evidence.Settlement.Claim {
			t.Fatal("resolver received another attempt", info)
		}
		info.Demand.Bounds["tokens"] = 999 // Returned read facts are isolated.
		if !ready {
			return nil, nil
		}
		return &evidence, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	page := RecoveryPage{TenantID: "tenant", Limit: 16}
	if report, err := worker.RecoverAttempts(ctx, page); err != nil || report.Pending != 1 || calls != 1 {
		t.Fatal(report, err, calls)
	}
	if report, err := worker.RecoverAttempts(ctx, page); err != nil || report.Deferred != 1 || calls != 1 {
		t.Fatal(report, err, calls)
	}
	now = now.Add(time.Second)
	ready = true
	if report, err := worker.RecoverAttempts(ctx, page); err != nil || report.Settled != 1 || calls != 2 {
		t.Fatal(report, err, calls)
	}
	info, err := engine.GetAttempt(ctx, "tenant", "job-attempt")
	if err != nil || info.Actual["tokens"] != 7 || info.Actual["usd"] != 11 || info.Demand.Bounds["tokens"] != 10 {
		t.Fatal(info, err)
	}
}

func TestRecoveryResolverCannotRetargetAttemptOrNativeResource(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine := engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	evidence := terminalEvidenceFixture(t, engine, now, "job-attempt", "job-terminal", 7)
	evidence.Settlement.ProviderResourceID = "another-job"
	worker, err := NewRecovery(engine, TrustedRecoveryResolverFunc(func(context.Context, AttemptInfo) (*TerminalEvidence, error) { return &evidence, nil }))
	if err != nil {
		t.Fatal(err)
	}
	report, err := worker.RecoverAttempts(ctx, RecoveryPage{TenantID: "tenant", Limit: 16})
	if err != nil || report.Failed != 1 || report.Settled != 0 {
		t.Fatal(report, err)
	}
	if _, err := engine.GetUsageAcknowledgement(ctx, "tenant", "job-terminal"); !errors.Is(err, ErrNotFound) {
		t.Fatal("retargeted evidence was acknowledged", err)
	}
	info, err := engine.GetAttempt(ctx, "tenant", "job-attempt")
	if err != nil || info.Decision.State != "dispatching" {
		t.Fatal(info, err)
	}
}

func TestRecoveryResolverLeaseAllowsOneConcurrentRead(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine := engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	evidence := terminalEvidenceFixture(t, engine, now, "job-attempt", "job-terminal", 7)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	worker, err := NewRecovery(engine, TrustedRecoveryResolverFunc(func(context.Context, AttemptInfo) (*TerminalEvidence, error) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-release
		return &evidence, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 16)
	for i := 0; i < 16; i++ {
		go func() {
			_, err := worker.RecoverAttempts(ctx, RecoveryPage{TenantID: "tenant", Limit: 16})
			results <- err
		}()
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("resolver did not begin")
	}
	for i := 0; i < 15; i++ {
		select {
		case err := <-results:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("other workers did not defer")
		}
	}
	close(release)
	if err := <-results; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("concurrent workers repeated status lookup", calls.Load())
	}
}

func TestRecoveryLoanMaintenancePreservesHeldCreditAndHandlesLateAbort(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine := engineFixture(t, loanFixturePolicy(now), func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	loan := loanGrant(t, engine, "loan", 50, now.Add(time.Minute))
	demand := loanFixtureDemand(now, "held", "borrower", 60)
	if decision := engineAdmit(t, engine, demand); !decision.Allowed {
		t.Fatal(decision)
	}
	worker, err := NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	page := RecoveryPage{TenantID: "tenant", Limit: 16}
	if report, err := worker.ReconcileLoans(ctx, page); err != nil || report.Returned != 0 || report.Pending != 1 {
		t.Fatal(report, err)
	}
	if balance := loanBalance(t, engine, loan.Borrower.Key); balance.Held != 60 || balance.Credited != 50 {
		t.Fatal("worker recalled held credit", balance)
	}
	if err := engine.Abort(ctx, "tenant", "held"); err != nil {
		t.Fatal(err)
	}
	if report, err := worker.ReconcileLoans(ctx, page); err != nil || report.Returned != 1 || report.Pending != 0 {
		t.Fatal(report, err)
	}
	if balance := loanBalance(t, engine, loan.Borrower.Key); balance.Held != 0 || balance.Credited != 0 || balance.Available != 10 {
		t.Fatal(balance)
	}
}

func TestRecoveryPagesAdvanceAcrossPoisonAndEnforceTenant(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine := engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	for _, id := range []string{"a", "b"} {
		evidence := terminalEvidenceFixture(t, engine, now, id, id, 1)
		if _, err := engine.EnqueueTerminal(ctx, evidence); err != nil {
			t.Fatal(err)
		}
	}
	worker, err := NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, err := worker.RunOnce(ctx, RecoveryPage{TenantID: "tenant", Limit: 1})
	if err != nil || first.Settled != 1 || first.NextAfterID != "a" || first.Done {
		t.Fatal(first, err)
	}
	second, err := worker.RunOnce(ctx, RecoveryPage{TenantID: "tenant", AfterID: first.NextAfterID, Limit: 1})
	if err != nil || second.Settled != 1 || second.NextAfterID != "b" {
		t.Fatal(second, err)
	}
	last, err := worker.RunOnce(ctx, RecoveryPage{TenantID: "tenant", AfterID: second.NextAfterID, Limit: 1})
	if err != nil || !last.Done || last.Scanned != 0 {
		t.Fatal(last, err)
	}
	for _, fn := range []func(context.Context, RecoveryPage) (RecoveryReport, error){worker.RunOnce, worker.RecoverAttempts, worker.ReconcileLoans} {
		if _, err := fn(ctx, RecoveryPage{TenantID: "other", Limit: 16}); err == nil {
			t.Fatal("cross-tenant recovery accepted")
		}
		if _, err := fn(ctx, RecoveryPage{TenantID: "tenant", Limit: MaxTransactionRecords + 1}); err == nil {
			t.Fatal("unbounded page accepted")
		}
	}
}

// A late provider read must not publish evidence after another worker has
// taken over, even when the new worker is still waiting for a final result.
func TestRecoveryResolverTakeoverFencesStaleEvidence(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	store := NewMemoryStore()
	policy := engineFixturePolicy(now)
	clock := func() time.Time { return now }
	first := engineFixture(t, policy, clock, store)
	engineActivate(t, first, "")
	stale := terminalEvidenceFixture(t, first, now, "job", "stale", 1)
	if err := first.MarkUnknown(ctx, stale.Settlement.Claim, "no response"); err != nil {
		t.Fatal(err)
	}
	page := RecoveryPage{TenantID: "tenant", Limit: 1}
	current := engineFixture(t, policy, clock, store)
	fresh := stale
	fresh.Settlement.EventID = "final"
	fresh.Settlement.Usage = Vector{"requests": 1, "tokens": 7}
	calls := 0
	successor, err := NewRecovery(current, TrustedRecoveryResolverFunc(func(context.Context, AttemptInfo) (*TerminalEvidence, error) {
		calls++
		if calls == 1 {
			return nil, nil
		}
		return &fresh, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	original, err := NewRecovery(first, TrustedRecoveryResolverFunc(func(context.Context, AttemptInfo) (*TerminalEvidence, error) {
		// Schedule a full second worker pass during the first provider read.
		now = now.Add(resolverLease)
		if report, err := successor.RecoverAttempts(ctx, page); err != nil || report.Pending != 1 || calls != 1 {
			t.Fatalf("takeover: %+v calls=%d err=%v", report, calls, err)
		}
		return &stale, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if ack, err := original.resolveAttempt(ctx, "tenant", "job"); !errors.Is(err, ErrRecoveryLeaseLost) || ack.Status != "" {
		t.Errorf("superseded generation was acknowledged: %+v err=%v", ack, err)
	}
	if ack, err := current.GetUsageAcknowledgement(ctx, "tenant", "stale"); !errors.Is(err, ErrNotFound) {
		t.Errorf("stale result became durable: %+v %v", ack, err)
	}
	info, err := current.GetAttempt(ctx, "tenant", "job")
	if err != nil || info.Decision.State != "unknown" {
		t.Fatalf("stale result changed attempt: state=%s actual=%v err=%v", info.Decision.State, info.Actual, err)
	}
	key := terminalTokenKey(t, info)
	if b, err := current.BudgetBalance(ctx, "tenant", key); err != nil || b.Held != 10 || b.Consumed != 0 {
		t.Fatal("lost uncertain exposure", b, err)
	}
	if report, err := successor.RecoverAttempts(ctx, page); err != nil || report.Deferred != 1 || calls != 1 {
		t.Fatal("successor backoff lost", report, calls, err)
	}
	now = now.Add(terminalBackoff(2))
	if report, err := successor.RecoverAttempts(ctx, page); err != nil || report.Settled != 1 || calls != 2 {
		t.Fatal("fresh evidence could not settle", report, calls, err)
	}
	if b, err := current.BudgetBalance(ctx, "tenant", key); err != nil || b.Held != 0 || b.Consumed != 7 {
		t.Fatal("expected one current charge", b, err)
	}
}

// A bad index entry must not cause recovery of A to charge B and drop A
// from the reported unknown exposure. Exercise one page at a time.
func TestRecoveryAttemptRequiresMatchingTerminalIndex(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	store := NewMemoryStore()
	engine := engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, store)
	engineActivate(t, engine, "")
	a := terminalEvidenceFixture(t, engine, now, "a", "event-a", 3)
	if err := engine.MarkUnknown(ctx, a.Settlement.Claim, "timeout"); err != nil {
		t.Fatal(err)
	}
	b := terminalEvidenceFixture(t, engine, now, "b", "event-b", 5)
	ack, err := engine.EnqueueTerminal(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(ctx, "tenant", func(tx Tx) error {
		return tx.Put(terminalAttemptKind, "a", terminalAttemptRecord{EventID: ack.EventID, Digest: ack.EvidenceDigest})
	}); err != nil {
		t.Fatal(err)
	}
	worker, err := NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, attempt := range []string{"a", "b"} {
		report, err := worker.RecoverAttempts(ctx, pageOf(engine, attempt))
		if err != nil || report.Scanned != 1 {
			t.Fatal(report, err)
		}
		got, err := engine.GetUsageAcknowledgement(ctx, "tenant", "event-b")
		if err != nil {
			t.Fatal(err)
		}
		if attempt == "b" {
			if report.Settled != 1 || report.Failed != 0 || got.Status != UsageSettled {
				t.Fatal("healthy event starved", report, got)
			}
			break
		}
		if report.Failed != 1 || report.Settled != 0 || report.Unknown == nil || report.Unknown.Attempts != 1 {
			t.Errorf("wrong attempt reported settled: %+v", report)
		}
		if got.Status != UsagePending || got.Attempts != 0 {
			t.Errorf("unrelated event processed: %+v", got)
		}
	}
}

// pageOf is the page of open attempts that holds just this one.
func pageOf(engine *Engine, attempt string) RecoveryPage {
	entry := openAttemptKey("human", attempt).ID
	before := entry[:len(entry)-1] + string(entry[len(entry)-1]-1) + "~"
	return RecoveryPage{TenantID: engine.tenant, AfterID: before, Limit: 1}
}

// Model a lock wait before the backend opens its first transaction snapshot.
type delayedRecoveryStore struct {
	Store
	beforeWrite func()
}

func (s *delayedRecoveryStore) Update(ctx context.Context, tenant string, fn func(Tx) error) error {
	if delay := s.beforeWrite; delay != nil {
		s.beforeWrite = nil
		delay()
	}
	return s.Store.Update(ctx, tenant, fn)
}

func TestRecoveryTimesStartAfterStorageWait(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	store := &delayedRecoveryStore{Store: NewMemoryStore()}
	engine := engineFixture(t, engineFixturePolicy(now), func() time.Time { return now }, store)
	engineActivate(t, engine, "")
	evidence := terminalEvidenceFixture(t, engine, now, "job", "event", 7)
	delay := func() { now = now.Add(resolverLease) }
	store.beforeWrite = delay
	worker, err := NewRecovery(engine, TrustedRecoveryResolverFunc(func(ctx context.Context, _ AttemptInfo) (*TerminalEvidence, error) {
		var state attemptRecoveryRecord
		if err := store.View(ctx, "tenant", func(tx Tx) error { return tx.Get(attemptRecoveryKind, "job", &state) }); err != nil {
			return nil, err
		}
		if !state.LeaseUntil.Equal(now.Add(resolverLease)) {
			t.Errorf("resolver lease remaining after lock wait: %v", state.LeaseUntil.Sub(now))
		}
		return nil, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := worker.resolveAttempt(ctx, "tenant", "job"); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.EnqueueTerminal(ctx, evidence); err != nil {
		t.Fatal(err)
	}
	// The settlement fails. Recording the failure then waits for storage, and
	// the delay before the next try must not have passed by then.
	fail := &terminalFailStore{Store: store}
	fail.failAt.Store(1)
	engine.store = fail
	store.beforeWrite = delay
	ack, err := engine.ProcessTerminal(ctx, "tenant", "event")
	if err == nil || !ack.NextAttemptAt.Equal(now.Add(time.Second)) {
		t.Fatalf("next attempt after a storage wait: %+v %v", ack, err)
	}
	if _, err := engine.ProcessTerminal(ctx, "tenant", "event"); !errors.Is(err, ErrRecoveryDeferred) {
		t.Fatal(err)
	}
}
