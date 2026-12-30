package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// countEntriesRead returns a function that tells how many rows and index entries of
// a table the statements of this pool have read. From now on the pool has only one
// connection, because every session reports its own counters.
func countEntriesRead(t *testing.T, db *sql.DB, table string) func() int64 {
	t.Helper()
	db.SetMaxOpenConns(1)
	return func() (n int64) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), `SELECT pg_stat_force_next_flush()`); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRowContext(t.Context(), `SELECT seq_tup_read + (SELECT COALESCE(SUM(idx_tup_read), 0) FROM pg_stat_user_indexes i WHERE i.relid = t.relid)
			FROM pg_stat_user_tables t WHERE schemaname = current_schema() AND relname = $1`, table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
}

// A kind that grows between two ANALYZE runs, such as the first large batch of
// budget adjustments, must not turn reads by key into scans of the kind.
func TestPostgresReadsByKeyWithStaleStatistics(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, DialectPostgres, postgresTestDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	exec := func(query string) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	store := s.ModuleResources()
	put := func(kind string, n int) {
		t.Helper()
		items := make([]resources.BatchPutItem, n)
		for i := range items {
			items[i].Record = resources.Record{TenantID: "acme", Kind: kind, ID: fmt.Sprintf("r%04d", i), Spec: json.RawMessage(`{}`)}
		}
		results, err := store.(resources.BatchPutter).PutBatch(ctx, items)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range results {
			if r.Err != nil {
				t.Fatal(r.Err)
			}
		}
	}
	const rows = 2000
	exec(`ALTER TABLE module_resources SET (autovacuum_enabled = false)`)
	put("budget", 5)
	exec(`ANALYZE module_resources`)

	entriesRead := countEntriesRead(t, s.db, "module_resources")
	before := entriesRead()
	put("budget-adjustment", rows)
	if n := entriesRead() - before; n > 10*rows {
		t.Errorf("%d writes read %d index entries", rows, n)
	}
	before = entriesRead()
	for i := range 50 {
		id := fmt.Sprintf("r%04d", i)
		if _, err := store.Get(ctx, "acme", "budget-adjustment", id); err != nil {
			t.Fatal(err)
		}
		if _, err := store.(resources.BatchStore).ApplyBatch(ctx, "acme", "budget-adjustment", []resources.BatchOp{{Record: resources.Record{TenantID: "acme", Kind: "budget-adjustment", ID: id, Spec: json.RawMessage(`{}`)}, Expected: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if n := entriesRead() - before; n > 50*10 {
		t.Errorf("50 reads and 50 updates read %d index entries", n)
	}
	before = entriesRead()
	page, err := store.(resources.PagedStore).ListPage(ctx, "acme", "budget-adjustment", resources.Query{Limit: 100})
	if err != nil || len(page.Records) != 100 {
		t.Fatal(err, len(page.Records))
	}
	if n := entriesRead() - before; n > 300 {
		t.Errorf("a page of 100 read %d index entries", n)
	}
}

// A rolling upgrade runs the migration while replicas of 2.2.0 read and write
// the table and, now and then, a backup reads it for hours.
func TestPostgresIndexMigrationWhileOthersWork(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	dsn := postgresTestDSN(t)
	old, err := Open(ctx, DialectPostgres, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	// Enough rows that replicas are at work while the index is built.
	for _, query := range []string{
		`DROP INDEX idx_module_resources_live`,
		`CREATE INDEX idx_module_resources_list ON module_resources (tenant_id, kind, deleted, id)`,
		`CREATE INDEX idx_module_resources_page ON module_resources (tenant_id, kind, deleted, id COLLATE "C")`,
		`CREATE INDEX idx_quota_records_scan ON quota_records (tenant_id, kind, id)`,
		`DROP TABLE aiplex_breaker_states`,
		`DELETE FROM aiplex_schema_versions WHERE version_id >= 8`,
		`INSERT INTO module_resources (tenant_id, kind, id, revision, spec_json, updated_at_ns)
			SELECT 'acme', 'budget-adjustment', 'r' || n, 1, '{}', 0 FROM generate_series(1, 50000) n`,
	} {
		if _, err := old.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	backup, err := old.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = backup.Rollback() }()
	if err := backup.QueryRowContext(ctx, `SELECT COUNT(*) FROM module_resources`).Scan(new(int)); err != nil {
		t.Fatal(err)
	}

	store := old.ModuleResources()
	stop := make(chan struct{})
	var replicas sync.WaitGroup
	keepCalling := func(call func(context.Context) error) {
		replicas.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				ctx, done := context.WithTimeout(ctx, 2*time.Second)
				err := call(ctx)
				done()
				if err != nil {
					t.Errorf("a replica was held up: %v", err)
					return
				}
			}
		})
	}
	rec := resources.Record{TenantID: "acme", Kind: "budget", ID: "team", Spec: json.RawMessage(`{}`)}
	keepCalling(func(ctx context.Context) error {
		var err error
		rec, err = store.Put(ctx, rec, rec.Revision)
		return err
	})
	for range 3 {
		keepCalling(func(ctx context.Context) error {
			_, err := store.Get(ctx, "acme", "budget-adjustment", "r1")
			return err
		})
	}

	// The first new replica gives up while the backup still runs, as a startup
	// probe makes it do. The next one has to finish what it began.
	short, done := context.WithTimeout(ctx, 2*time.Second)
	defer done()
	if first, err := Open(short, DialectPostgres, dsn); err == nil {
		first.Close()
		t.Error("the migration did not wait for the backup")
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Error(err)
	}
	if err := backup.Rollback(); err != nil {
		t.Error(err)
	}
	if second, err := Open(ctx, DialectPostgres, dsn); err != nil {
		t.Error(err)
	} else {
		second.Close()
	}
	close(stop)
	replicas.Wait()
	var indexes string
	if err := old.db.QueryRowContext(ctx, `SELECT string_agg(indexname, ' ' ORDER BY indexname) FROM pg_indexes WHERE schemaname = current_schema() AND tablename IN ('module_resources', 'quota_records')`).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != "idx_module_resources_live module_resources_pkey quota_records_pkey" {
		t.Errorf("indexes: %s", indexes)
	}
}
