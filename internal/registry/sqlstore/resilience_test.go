package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestSQLiteResilience(t *testing.T) {
	qualifyQuotaRecovery(t, DialectSQLite, filepath.Join(t.TempDir(), "recovery.db"))
}

func TestPostgresResilience(t *testing.T) {
	qualifyQuotaRecovery(t, DialectPostgres, postgresTestDSN(t))
}

// Two independent pools, one budget. An accepted provider result must survive
// loss of its acknowledgement, including a complete restart of both pools.
func qualifyQuotaRecovery(t *testing.T, dialect Dialect, dsn string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	policy, err := quotaplex.Compile(sqliteLinPolicy(now))
	if err != nil {
		t.Fatal(err)
	}
	open := func() (*Store, *quotaplex.Engine) {
		t.Helper()
		s, err := Open(ctx, dialect, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		e, err := quotaplex.NewEngine(policy, s.QuotaStore(), func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		return s, e
	}
	a, first := open()
	b, second := open()
	if err := first.Activate(ctx, ""); err != nil {
		t.Fatal(err)
	}
	const limit = 10
	var admitted []string
	for wave := range 12 {
		var wg sync.WaitGroup
		var decisions [2]quotaplex.Decision
		for i, engine := range []*quotaplex.Engine{first, second} {
			wg.Go(func() {
				d := sqliteLinDemand(now, fmt.Sprintf("op-%02d-%d", wave, i), "lender", 1)
				decision, err := engine.Admit(ctx, d)
				if err != nil {
					t.Errorf("admit %s: %v", d.AttemptID, err)
					return
				}
				decisions[i] = decision
			})
		}
		wg.Wait()
		if t.Failed() {
			return
		}
		for _, d := range decisions {
			if d.Allowed {
				admitted = append(admitted, d.AttemptID)
			} else if d.Reason != quotaplex.ReasonBudgetExhausted {
				t.Fatalf("unexpected denial: %+v", d)
			}
		}
	}
	if len(admitted) != limit {
		t.Fatalf("granted %d of 24, want %d", len(admitted), limit)
	}
	for _, id := range admitted {
		claim, err := second.ClaimDispatch(ctx, "tenant", id)
		if err != nil {
			t.Fatal(err)
		}
		ev := quotaplex.TerminalEvidence{
			Version: quotaplex.Version, ProducerID: "worker", ConfigurationDigest: sqliteLinDemand(now, id, "lender", 1).Target.ConfigurationDigest,
			Settlement: quotaplex.Settlement{
				TenantID: "tenant", AttemptID: id, EventID: id, Claim: claim,
				Usage: quotaplex.Vector{"requests": 1, "tokens": 1}, ModelVersion: "resolved-v1",
			},
		}
		if ack, err := first.EnqueueTerminal(ctx, ev); err != nil || ack.Status != quotaplex.UsagePending {
			t.Fatalf("queue %s: %+v %v", id, ack, err)
		}
	}
	event := admitted[0]
	info, err := first.GetAttempt(ctx, "tenant", event)
	if err != nil || len(info.Plan.Budgets) != 1 {
		t.Fatalf("read plan: %v %v", info.Plan.Budgets, err)
	}
	checkBalance := func(e *quotaplex.Engine, consumed int64) {
		t.Helper()
		balance, err := e.BudgetBalance(ctx, "tenant", info.Plan.Budgets[0].Key)
		if err != nil || balance.Consumed != consumed || balance.Held != limit-consumed || balance.Available != 0 {
			t.Fatalf("want %d consumed, %d held: %+v %v", consumed, limit-consumed, balance, err)
		}
	}
	checkBalance(second, 0)

	// Reject the last write *after* the ledger transaction commits. A failed
	// update must also roll back the removal of the terminal-pending marker.
	block := `CREATE TRIGGER fail_ack BEFORE UPDATE ON quota_records
		WHEN NEW.kind='terminal-work' AND json_extract(NEW.value_json, '$.ack.status')='settled'
		BEGIN SELECT RAISE(ABORT, 'fail_ack'); END`
	unblock := "DROP TRIGGER fail_ack"
	if dialect == DialectPostgres {
		block = `ALTER TABLE quota_records ADD CONSTRAINT fail_ack
			CHECK (kind <> 'terminal-work' OR value_json::jsonb->'ack'->>'status' <> 'settled')`
		unblock = "ALTER TABLE quota_records DROP CONSTRAINT fail_ack"
	}
	if _, err := a.db.ExecContext(ctx, block); err != nil {
		t.Fatal(err)
	}
	if _, err := second.ProcessTerminal(ctx, "tenant", event); err == nil || !strings.Contains(err.Error(), "fail_ack") {
		t.Fatalf("missing injected acknowledgement error: %v", err)
	}
	checkBalance(first, 1)
	if _, err := a.db.ExecContext(ctx, unblock); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(a.Close(), b.Close()); err != nil {
		t.Fatal(err)
	}
	if d, err := first.Admit(ctx, sqliteLinDemand(now, "offline", "borrower", 1)); err == nil || d.Allowed {
		t.Fatalf("admission during outage: %+v %v", d, err)
	}

	_, restarted := open()
	if _, err := restarted.ProcessTerminal(ctx, "tenant", event); !errors.Is(err, quotaplex.ErrRecoveryDeferred) {
		t.Fatalf("active lease ignored: %v", err)
	}
	now = now.Add(time.Minute)
	worker, err := quotaplex.NewRecovery(restarted, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{limit, 0} {
		report, err := worker.RunOnce(ctx, quotaplex.RecoveryPage{TenantID: "tenant", Limit: 32})
		if err != nil || report.Scanned != want || report.Settled != want || report.Failed != 0 {
			t.Fatalf("recovery: %+v %v", report, err)
		}
		checkBalance(restarted, limit)
	}
	for _, id := range admitted {
		if _, err := restarted.ClaimDispatch(ctx, "tenant", id); !errors.Is(err, quotaplex.ErrDispatchClaimed) {
			t.Fatalf("dispatch replay %s: %v", id, err)
		}
	}
	t.Log("24 attempts, 10 grants, 14 budget denials, 1 interrupted acknowledgement, 10 settled, no duplicate dispatch")
}

func TestSQLiteResilienceCancelBehindWriter(t *testing.T) {
	s, err := Open(t.Context(), DialectSQLite, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	store := s.QuotaStore()
	err = store.Update(t.Context(), "tenant", func(quotaplex.Tx) error {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		results := make(chan error, 3)
		fn := func(quotaplex.Tx) error { return errors.New("called after cancellation") }
		go func() { results <- store.Update(ctx, "tenant", fn) }()
		go func() { results <- store.View(ctx, "tenant", fn) }()
		go func() { _, _, _, err := s.ReadIdentityAccess(ctx, "caller"); results <- err }()
		for range cap(results) {
			select {
			case err := <-results:
				if !errors.Is(err, context.DeadlineExceeded) {
					return fmt.Errorf("lost cancellation: %v", err)
				}
			case <-time.After(2 * time.Second):
				return errors.New("cancelled waiter stuck behind active transaction")
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteResiliencePanicReturnsConnection(t *testing.T) {
	s, err := Open(t.Context(), DialectSQLite, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sentinel := errors.New("interrupted callback")
	func() {
		defer func() {
			if value := recover(); value != sentinel {
				t.Fatalf("callback panic changed: %v", value)
			}
		}()
		_ = s.QuotaStore().Update(t.Context(), "tenant", func(quotaplex.Tx) error { panic(sentinel) })
	}()
	if n := s.db.Stats().InUse; n != 0 {
		t.Fatalf("lost pool capacity after panic: %d connection(s) in use", n)
	}
}

// A separate connection with no busy wait probes the actual lock state
// before the callback has issued any SQL. Readers must never take the writer.
func TestSQLiteResilienceWriterReservation(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		reserve     bool
	}{
		{"plain", "", true},
		{"with pragma", "?_pragma=foreign_keys(1)", true},
		{"explicit deferred", "?_txlock=deferred", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "stores.db")
			s, err := Open(ctx, DialectSQLite, path+tc.query)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			peer, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer peer.Close()
			probe := func(reserved bool) func(quotaplex.Tx) error {
				return func(quotaplex.Tx) error {
					_, err := peer.ExecContext(ctx, "BEGIN IMMEDIATE; ROLLBACK;")
					if !reserved {
						return err
					}
					var busy *sqlite.Error
					if !errors.As(err, &busy) || busy.Code()&0xff != sqlite3.SQLITE_BUSY {
						return fmt.Errorf("writer did not hold the expected reservation: %v", err)
					}
					return nil
				}
			}
			if err := s.QuotaStore().Update(ctx, "tenant", probe(tc.reserve)); err != nil {
				t.Fatal(err)
			}
			if err := s.QuotaStore().View(ctx, "tenant", probe(false)); err != nil {
				t.Fatalf("read-only transaction blocked a writer: %v", err)
			}
		})
	}
}

// A failed final outbox insert must leave no event or attempt index behind.
// The hold and recovery backoff must survive closing the entire database.
func TestSQLiteResolverRecoveryAfterPartialEnqueue(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "resolver.db")
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	policy, err := quotaplex.Compile(sqliteLinPolicy(now))
	if err != nil {
		t.Fatal(err)
	}
	key, _ := sqliteBudgetKeys(t, policy, now)
	calls := 0
	resolver := quotaplex.TrustedRecoveryResolverFunc(func(_ context.Context, info quotaplex.AttemptInfo) (*quotaplex.TerminalEvidence, error) {
		calls++
		return &quotaplex.TerminalEvidence{
			Version: quotaplex.Version, ProducerID: "job-reader", ConfigurationDigest: info.Demand.Target.ConfigurationDigest,
			Settlement: quotaplex.Settlement{
				TenantID: "tenant", AttemptID: "job", EventID: "final", Claim: info.Claim,
				ProviderResourceID: "jobs/42", ModelVersion: "resolved-v1", Usage: quotaplex.Vector{"requests": 1, "tokens": 7},
			},
		}, nil
	})
	open := func() (*Store, *quotaplex.Engine, *quotaplex.Recovery) {
		t.Helper()
		store, err := Open(ctx, DialectSQLite, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		engine, err := quotaplex.NewEngine(policy, store.QuotaStore(), func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		worker, err := quotaplex.NewRecovery(engine, resolver)
		if err != nil {
			t.Fatal(err)
		}
		return store, engine, worker
	}
	store, engine, worker := open()
	if err := engine.Activate(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if d, err := engine.Admit(ctx, sqliteLinDemand(now, "job", "lender", 10)); err != nil || !d.Allowed {
		t.Fatal(d, err)
	}
	claim, err := engine.ClaimDispatch(ctx, "tenant", "job")
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.RecordProviderResource(ctx, claim, "jobs/42"); err != nil {
		t.Fatal(err)
	}
	if err := engine.MarkUnknown(ctx, claim, "connection lost"); err != nil {
		t.Fatal(err)
	}
	const interrupt = `CREATE TRIGGER interrupt BEFORE INSERT ON quota_records
		WHEN NEW.kind = 'terminal-work'
		BEGIN SELECT RAISE(ABORT, 'interrupted enqueue'); END`
	if _, err := store.db.ExecContext(ctx, interrupt); err != nil {
		t.Fatal(err)
	}
	page := quotaplex.RecoveryPage{TenantID: "tenant", Limit: 8}
	if r, err := worker.RecoverAttempts(ctx, page); err != nil || r.Failed != 1 || r.Unknown == nil || r.Unknown.Attempts != 1 || calls != 1 {
		t.Fatal("lost unknown work on failed enqueue", r, calls, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, engine, worker = open()
	if _, err := store.db.ExecContext(ctx, "DROP TRIGGER interrupt"); err != nil {
		t.Fatal(err)
	}
	var records int
	if err := store.db.QueryRowContext(ctx, "SELECT count(*) FROM quota_records WHERE kind LIKE 'terminal-%'").Scan(&records); err != nil || records != 0 {
		t.Fatal("partial enqueue survived rollback", records, err)
	}
	if b, err := engine.BudgetBalance(ctx, "tenant", key); err != nil || b.Held != 10 || b.Consumed != 0 {
		t.Fatal("lost hold on restart", b, err)
	}
	if r, err := worker.RecoverAttempts(ctx, page); err != nil || r.Deferred != 1 || calls != 1 {
		t.Fatal("restart skipped backoff", r, calls, err)
	}
	now = now.Add(time.Second)
	for _, want := range []int{1, 0} {
		if r, err := worker.RecoverAttempts(ctx, page); err != nil || r.Settled != want || r.Pending != 0 || calls != 2 {
			t.Fatal("failed to converge", r, calls, err)
		}
		if b, err := engine.BudgetBalance(ctx, "tenant", key); err != nil || b.Held != 0 || b.Consumed != 7 || b.Available != 3 {
			t.Fatal("incorrect final charge", b, err)
		}
	}
}
