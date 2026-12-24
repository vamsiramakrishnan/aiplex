package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gofrs/flock"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestSQLiteLegacyBaselineUpgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := migrationFiles.ReadFile("migrations/sqlite/00001_baseline.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, string(baseline)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at_ns BIGINT NOT NULL);
		INSERT INTO schema_migrations VALUES (1, 123);
		INSERT INTO module_resources VALUES ('acme', 'test', 'deleted', 12, 1, '{}', 0);
		UPDATE configuration_head SET generation = 7;
		INSERT INTO quota_records VALUES ('acme', 'bucket', 'one', '{"remaining":9}');`); err != nil {
		t.Fatal(err)
	}
	r := contractUsage("before-upgrade", time.Now().UTC().Add(-time.Minute))
	r.ResourceID, r.Operation, r.ParentRequestID = "surface-one", "responses", "parent-one"
	r.Tags, r.BudgetIDs = map[string]string{"workflow": "old"}, []string{"budget-one", "budget-one"}
	raw, _ := json.Marshal(r)
	if _, err = db.ExecContext(ctx, `INSERT INTO usage_ledger_records (tenant_id,id,started_at_ns,expires_at_ns,principal_id,record_json) VALUES (?,?,?,?,?,?)`, r.TenantID, r.ID, r.StartedAt.UnixNano(), r.StartedAt.Add(time.Hour).UnixNano(), r.PrincipalID, string(raw)); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, DialectSQLite, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var rev, deleted, generation, legacyStamp int
	if err = s.db.QueryRow(`SELECT revision,deleted FROM module_resources WHERE id='deleted'`).Scan(&rev, &deleted); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow(`SELECT generation FROM configuration_head`).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow(`SELECT applied_at_ns FROM schema_migrations WHERE version=1`).Scan(&legacyStamp); err != nil {
		t.Fatal(err)
	}
	if rev != 12 || deleted != 1 || generation != 7 || legacyStamp != 123 {
		t.Fatalf("legacy state changed: %d %d %d %d", rev, deleted, generation, legacyStamp)
	}
	var quota string
	if err = s.db.QueryRow(`SELECT value_json FROM quota_records WHERE tenant_id='acme' AND kind='bucket' AND id='one'`).Scan(&quota); err != nil || quota != `{"remaining":9}` {
		t.Fatalf("legacy quota changed: %q %v", quota, err)
	}
	q := usageledger.Query{Filter: usageledger.Filter{ResourceID: r.ResourceID, Operation: r.Operation, ParentRequestID: r.ParentRequestID, Tags: r.Tags, BudgetID: "budget-one", Visibility: []string{r.PrincipalID}}}
	page, err := s.UsageLedger(time.Hour).List(ctx, "acme", q)
	if err != nil || len(page.Records) != 1 || page.Records[0].ID != r.ID {
		t.Fatalf("backfilled record missing: %+v %v", page, err)
	}
	// The previous release's insert shape remains supported during rolling upgrades.
	r.ID = "old-writer-after-upgrade"
	raw, _ = json.Marshal(r)
	if _, err = s.db.ExecContext(ctx, `INSERT INTO usage_ledger_records (tenant_id,id,started_at_ns,expires_at_ns,principal_id,record_json) VALUES (?,?,?,?,?,?)`, r.TenantID, r.ID, r.StartedAt.UnixNano(), r.StartedAt.Add(time.Hour).UnixNano(), r.PrincipalID, string(raw)); err != nil {
		t.Fatal(err)
	}
	page, err = s.UsageLedger(time.Hour).List(ctx, "acme", q)
	if err != nil || len(page.Records) != 2 {
		t.Fatalf("old writer projection missing: %+v %v", page, err)
	}
	finPage, err := s.UsageLedger(time.Hour).List(ctx, "acme", usageledger.Query{Filter: usageledger.Filter{
		BillingTier:  usageledger.BillingTierUnknown,
		WorkflowLoop: usageledger.WorkflowLoopUnknown,
		ActorOrigin:  usageledger.ActorOriginUnknown,
	}})
	if err != nil || len(finPage.Records) != 2 {
		t.Fatalf("upgraded legacy records should match FinOps unknown filter: %+v %v", finPage, err)
	}
	var versions int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM aiplex_schema_versions WHERE version_id > 0 AND is_applied = 1`).Scan(&versions); err != nil || versions != len(shippedMigrations(t, DialectSQLite)) {
		t.Fatalf("versions=%d err=%v", versions, err)
	}
}

func TestSQLiteMigrationRollbackAndRetry(t *testing.T) {
	s := contractStore(t)
	files := shippedMigrations(t, DialectSQLite)
	const next = "99999_failure.sql"
	files[next] = &fstest.MapFile{Data: []byte("-- +goose Up\nCREATE TABLE migration_probe (id INTEGER);\nINSERT INTO missing_table VALUES (1);\n")}
	p, err := s.migrationProvider(files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Up(context.Background()); err == nil {
		t.Fatal("invalid migration succeeded")
	}
	var n int
	if err = s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='migration_probe'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("DDL not rolled back: %d %v", n, err)
	}
	files[next] = &fstest.MapFile{Data: []byte("-- +goose Up\nCREATE TABLE migration_probe (id INTEGER);\nINSERT INTO migration_probe VALUES (1);\n")}
	p, err = s.migrationProvider(files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Up(context.Background()); err != nil {
		t.Fatalf("applied migration reran: %v", err)
	}
	if err = s.db.QueryRow(`SELECT count(*) FROM migration_probe`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("retry failed: %d %v", n, err)
	}
}

// shippedMigrations returns the migrations of this build, for a test to extend
// or cut short.
func shippedMigrations(t *testing.T, dialect Dialect) fstest.MapFS {
	t.Helper()
	files := fstest.MapFS{}
	names, err := fs.Glob(migrationFiles, "migrations/"+string(dialect)+"/*.sql")
	if err != nil || len(names) == 0 {
		t.Fatal(names, err)
	}
	for _, name := range names {
		data, err := migrationFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		files[path.Base(name)] = &fstest.MapFile{Data: data}
	}
	return files
}

func TestSQLiteUpgradeFrom220AndRollback(t *testing.T) {
	testUpgradeFrom220AndRollback(t, DialectSQLite, "sqlite", filepath.Join(t.TempDir(), "upgrade.db"))
}

func TestPostgresUpgradeFrom220AndRollback(t *testing.T) {
	testUpgradeFrom220AndRollback(t, DialectPostgres, "pgx", postgresTestDSN(t))
}

// 2.2.0 shipped five migrations and created aiplex_rate_limits outside them,
// on the first limited request.
func testUpgradeFrom220AndRollback(t *testing.T, dialect Dialect, driver, dsn string) {
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	release220 := shippedMigrations(t, dialect)
	for name := range release220 {
		if name > "00006" {
			delete(release220, name)
		}
	}
	start220 := func() int {
		t.Helper()
		provider, err := (&Store{db: db, dialect: dialect}).migrationProvider(release220)
		if err != nil {
			t.Fatal(err)
		}
		applied, err := provider.Up(t.Context())
		if err != nil {
			t.Fatalf("2.2.0 does not start: %v", err)
		}
		return len(applied)
	}
	if n := start220(); n != 5 {
		t.Fatalf("2.2.0 applied %d migrations, want 5", n)
	}
	if _, err := db.ExecContext(t.Context(), `CREATE TABLE IF NOT EXISTS aiplex_rate_limits (
		bucket_key TEXT NOT NULL, window_start BIGINT NOT NULL, count BIGINT NOT NULL, PRIMARY KEY (bucket_key, window_start));
		INSERT INTO aiplex_rate_limits VALUES ('gateway:192.0.2.1', 60, 3);`); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), dialect, dsn)
	if err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := db.ExecContext(t.Context(), `SELECT 1 FROM aiplex_rate_limits`); err == nil {
		t.Error("the table 2.2.0 created is still there")
	}
	if n, _, err := s.CallerWindows().CountRequest(t.Context(), "caller", windowsTestTime, time.Minute); err != nil || n != 1 {
		t.Errorf("first count after the upgrade = %d, %v", n, err)
	}
	if n := start220(); n != 0 {
		t.Fatalf("2.2.0 applied %d migrations after a rollback, want none", n)
	}
}

func TestSQLiteMigrationLockCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "locked.db")
	s, err := Open(context.Background(), DialectSQLite, path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	l := flock.New(path + ".migration.lock")
	if err = l.Lock(); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err = Open(ctx, DialectSQLite, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock ignored cancellation: %v", err)
	}
}

func TestSQLiteConcurrentMigrationProcesses(t *testing.T) {
	if path := os.Getenv("AIPLEX_MIGRATION_TEST_PATH"); path != "" {
		s, err := Open(context.Background(), DialectSQLite, path)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
		return
	}
	path := filepath.Join(t.TempDir(), "concurrent.db")
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSQLiteConcurrentMigrationProcesses$")
			cmd.Env = append(os.Environ(), "AIPLEX_MIGRATION_TEST_PATH="+path)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("migration process: %v: %s", err, output)
			}
		}()
	}
	wg.Wait()
}

func TestTypedDatabaseErrorClassification(t *testing.T) {
	for _, code := range []string{"40001", "40P01", "23505", "23502", "22021", "54000", ""} {
		err := fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: code, Message: "arbitrary localized message"})
		if got := isRetryablePGError(err); got != (code == "40001" || code == "40P01") {
			t.Fatalf("retry %s=%v", code, got)
		}
		if got := isUniqueViolation(err); got != (code == "23505") {
			t.Fatalf("unique %s=%v", code, got)
		}
		if got := isRejected(err); got != slices.Contains([]string{"23502", "22021", "54000"}, code) {
			t.Fatalf("rejected %s=%v", code, got)
		}
	}
	spoof := errors.New("SQLSTATE 40001 SQLSTATE 23505 UNIQUE constraint failed")
	if isRetryablePGError(spoof) || isUniqueViolation(spoof) {
		t.Fatal("classified untyped text as a database error")
	}
	s := contractStore(t)
	if _, err := s.db.Exec(`CREATE TABLE constraints_test (id INTEGER PRIMARY KEY, value TEXT UNIQUE NOT NULL, n INTEGER CHECK(n>0)); INSERT INTO constraints_test VALUES (1,'one',1)`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query  string
		unique bool
	}{
		{`INSERT INTO constraints_test VALUES (1,'two',1)`, true},
		{`INSERT INTO constraints_test VALUES (2,'one',1)`, true},
		{`INSERT INTO constraints_test VALUES (2,NULL,1)`, false},
		{`INSERT INTO constraints_test VALUES (2,'two',0)`, false},
	} {
		_, err := s.db.Exec(tc.query)
		if err == nil || isUniqueViolation(fmt.Errorf("wrapped: %w", err)) != tc.unique {
			t.Fatalf("classification %s: %v", tc.query, err)
		}
	}
}
