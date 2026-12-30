package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// usageBatchStores runs a test on SQLite and, when a test database is set, on
// PostgreSQL.
func usageBatchStores(t *testing.T, run func(t *testing.T, open func(*testing.T) *Store)) {
	t.Run("sqlite", func(t *testing.T) { run(t, contractStore) })
	t.Run("postgres", func(t *testing.T) {
		postgresTestDSN(t) // skips without a test database
		run(t, func(t *testing.T) *Store {
			t.Helper()
			s, err := Open(t.Context(), DialectPostgres, postgresTestDSN(t))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			return s
		})
	})
}

// usageTestTime is a fixed start time for usage records in these tests, and
// usageTestRetention keeps them readable whatever the wall clock says.
var usageTestTime = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

const usageTestRetention = 100 * 365 * 24 * time.Hour

func batchUsage(at time.Time) []usageledger.Record {
	tagged := contractUsage("tagged", at)
	tagged.Tags = map[string]string{"workflow": "needle", "team": "core"}
	tagged.BudgetIDs = []string{"b1", "b2"}
	tagged.RequestID, tagged.TraceID = "req-1", "0af7651916cd43dd8448eb211c80319c"
	tagged.Operation, tagged.Batch = "responses", true
	plain := contractUsage("plain", at.Add(time.Second))
	other := contractUsage("tagged", at.Add(2*time.Second))
	other.TenantID = "other"
	return []usageledger.Record{tagged, plain, other}
}

// usageRows returns every row Append writes, in the record table and in the
// tables its triggers fill.
func usageRows(t *testing.T, s *Store) []string {
	t.Helper()
	var out []string
	for _, query := range []string{
		`SELECT * FROM usage_ledger_records ORDER BY tenant_id, id`,
		`SELECT * FROM usage_ledger_tags ORDER BY tenant_id, record_id, tag_key`,
		`SELECT * FROM usage_ledger_budgets ORDER BY tenant_id, record_id, budget_id`,
	} {
		rows, err := s.db.QueryContext(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]sql.NullString, len(cols))
			dest := make([]any, len(cols))
			for i := range values {
				dest[i] = &values[i]
			}
			if err := rows.Scan(dest...); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprint(cols, values))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
	}
	return out
}

func usageIDs(t *testing.T, ledger usageledger.Store, tenant string, f usageledger.Filter) []string {
	t.Helper()
	page, err := ledger.List(t.Context(), tenant, usageledger.Query{Filter: f})
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, r := range page.Records {
		ids = append(ids, r.ID)
	}
	return ids
}

func appendBatch(t *testing.T, ledger usageledger.Store, records []usageledger.Record) []error {
	t.Helper()
	errs := ledger.(usageledger.BatchAppender).AppendBatch(t.Context(), records)
	if len(errs) != len(records) {
		t.Fatalf("got %d errors for %d records", len(errs), len(records))
	}
	return errs
}

func TestUsageAppendBatchWritesTheSameRowsAsAppend(t *testing.T) {
	usageBatchStores(t, func(t *testing.T, open func(*testing.T) *Store) {
		records := batchUsage(usageTestTime.Add(-time.Minute))
		single, batched := open(t), open(t)
		one, many := single.UsageLedger(usageTestRetention), batched.UsageLedger(usageTestRetention)
		for _, r := range records {
			if err := one.Append(t.Context(), r); err != nil {
				t.Fatal(err)
			}
		}
		for i, err := range appendBatch(t, many, records) {
			if err != nil {
				t.Fatalf("record %d: %v", i, err)
			}
		}
		if want, got := usageRows(t, single), usageRows(t, batched); !reflect.DeepEqual(want, got) {
			t.Fatalf("batch rows differ from Append rows:\nwant %v\ngot  %v", want, got)
		}
		for _, f := range []usageledger.Filter{
			{}, {Tags: map[string]string{"workflow": "needle"}}, {BudgetID: "b2"}, {Operation: "responses"},
		} {
			want, got := usageIDs(t, one, "acme", f), usageIDs(t, many, "acme", f)
			if len(want) == 0 || !reflect.DeepEqual(want, got) {
				t.Fatalf("filter %+v: Append lists %v, batch lists %v", f, want, got)
			}
		}
	})
}

func TestUsageAppendBatchReportsEachRecordsFailure(t *testing.T) {
	usageBatchStores(t, func(t *testing.T, open func(*testing.T) *Store) {
		at := usageTestTime.Add(-time.Minute)
		ledger := open(t).UsageLedger(usageTestRetention)
		if err := ledger.Append(t.Context(), contractUsage("stored", at)); err != nil {
			t.Fatal(err)
		}
		invalid := contractUsage("invalid", at)
		invalid.TenantID = ""
		changed := contractUsage("stored", at)
		changed.ModelID = "another-model"
		errs := appendBatch(t, ledger, []usageledger.Record{
			changed, contractUsage("first", at), invalid, contractUsage("first", at), contractUsage("last", at),
		})
		if !errors.Is(errs[0], usageledger.ErrConflict) || !errors.Is(errs[3], usageledger.ErrConflict) {
			t.Fatalf("duplicates must conflict: %v", errs)
		}
		if errs[1] != nil || errs[4] != nil {
			t.Fatalf("valid records must be stored: %v", errs)
		}
		if want := ledger.Append(t.Context(), invalid); errs[2] == nil || want == nil || errs[2].Error() != want.Error() {
			t.Fatalf("invalid record: batch says %v, Append says %v", errs[2], want)
		}
		if ids := usageIDs(t, ledger, "acme", usageledger.Filter{}); fmt.Sprint(ids) != "[stored last first]" {
			t.Fatalf("stored records: %v", ids)
		}
		got, err := ledger.Get(t.Context(), "acme", "stored")
		if err != nil || got.ModelID != "test-model" {
			t.Fatalf("a conflict must not replace the record: %+v, %v", got, err)
		}
	})
}

func execAll(t *testing.T, s *Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := s.db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// RAISE(FAIL) keeps what the failed statement had already written, so only the
// savepoint removes it.
func TestSQLiteUsageAppendBatchLeavesNothingOfARefusedRecord(t *testing.T) {
	s := contractStore(t)
	execAll(t, s, `CREATE TRIGGER refuse_record AFTER INSERT ON usage_ledger_records
		WHEN NEW.id = 'refused' BEGIN SELECT RAISE(FAIL, 'refused by test'); END`)
	at := usageTestTime.Add(-time.Minute)
	ledger := s.UsageLedger(usageTestRetention)
	errs := appendBatch(t, ledger, []usageledger.Record{
		contractUsage("before", at), contractUsage("refused", at), contractUsage("then", at),
	})
	if errs[0] != nil || errs[1] == nil || errs[2] != nil {
		t.Fatalf("only the refused record may fail: %v", errs)
	}
	if ids := usageIDs(t, ledger, "acme", usageledger.Filter{}); fmt.Sprint(ids) != "[then before]" {
		t.Fatalf("stored records: %v", ids)
	}
}

// RAISE(ROLLBACK) ends the transaction inside it, as a full disk can. Records
// written before are gone, and none after may run outside a transaction.
func TestSQLiteUsageAppendBatchStopsWhenTheTransactionEnds(t *testing.T) {
	s := contractStore(t)
	execAll(t, s, `CREATE TRIGGER end_transaction AFTER INSERT ON usage_ledger_records
		WHEN NEW.id = 'ends' BEGIN SELECT RAISE(ROLLBACK, 'ended by test'); END`)
	at := usageTestTime.Add(-time.Minute)
	ledger := s.UsageLedger(usageTestRetention)
	errs := appendBatch(t, ledger, []usageledger.Record{
		contractUsage("before", at), contractUsage("ends", at), contractUsage("then", at),
	})
	for i, err := range errs {
		if err == nil {
			t.Fatalf("record %d reported stored: %v", i, errs)
		}
	}
	if ids := usageIDs(t, ledger, "acme", usageledger.Filter{}); len(ids) != 0 {
		t.Fatalf("records stored by a failed batch: %v", ids)
	}
}

func TestSQLiteUsageAppendBatchCommitFailureFailsEveryRecord(t *testing.T) {
	s := contractStore(t)
	// A deferred foreign key is checked at commit.
	execAll(t, s,
		`CREATE TABLE commit_parent (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE commit_child (parent INTEGER REFERENCES commit_parent(id) DEFERRABLE INITIALLY DEFERRED)`,
		`CREATE TRIGGER fail_commit AFTER INSERT ON usage_ledger_records
			WHEN NEW.id = 'poison' BEGIN INSERT INTO commit_child VALUES (1); END`,
	)
	at := usageTestTime.Add(-time.Minute)
	ledger := s.UsageLedger(usageTestRetention)
	errs := appendBatch(t, ledger, []usageledger.Record{contractUsage("first", at), contractUsage("poison", at)})
	if errs[0] == nil || errs[1] == nil {
		t.Fatalf("a failed commit must fail every record: %v", errs)
	}
	if ids := usageIDs(t, ledger, "acme", usageledger.Filter{}); len(ids) != 0 {
		t.Fatalf("records stored by a failed commit: %v", ids)
	}
	if err := ledger.Append(t.Context(), contractUsage("after", at)); err != nil {
		t.Fatalf("the store must stay usable: %v", err)
	}
}

func TestSQLiteUsageAppendBatchCancelledContext(t *testing.T) {
	ledger := contractStore(t).UsageLedger(usageTestRetention)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	errs := ledger.(usageledger.BatchAppender).AppendBatch(ctx, []usageledger.Record{contractUsage("never", usageTestTime)})
	if len(errs) != 1 || !errors.Is(errs[0], context.Canceled) {
		t.Fatalf("got %v", errs)
	}
}

// BenchmarkSQLiteUsageAppend32 writes 32 records per operation to a database
// file, one by one and in one batch.
func BenchmarkSQLiteUsageAppend32(b *testing.B) {
	for _, batch := range []bool{false, true} {
		name := "append"
		if batch {
			name = "appendbatch"
		}
		b.Run(name, func(b *testing.B) {
			ctx := context.Background()
			s, err := Open(ctx, DialectSQLite, filepath.Join(b.TempDir(), "usage.db"))
			if err != nil {
				b.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			ledger := s.UsageLedger(usageTestRetention)
			records := make([]usageledger.Record, 32)
			at := usageTestTime
			b.ReportAllocs()
			next := 0
			for b.Loop() {
				for i := range records {
					records[i] = contractUsage(fmt.Sprintf("rec-%09d", next), at)
					next++
				}
				if batch {
					for _, err := range ledger.(usageledger.BatchAppender).AppendBatch(ctx, records) {
						if err != nil {
							b.Fatal(err)
						}
					}
					continue
				}
				for _, r := range records {
					if err := ledger.Append(ctx, r); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
