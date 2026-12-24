package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func seedStore(t testing.TB, addr Address, prefix string, n int) {
	t.Helper()
	s, err := Open(t.Context(), addr.Dialect, addr.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for i := range n {
		if _, err := s.ModuleResources().Put(t.Context(), resources.Record{TenantID: "acme", Kind: "access-point", ID: fmt.Sprintf("%s-%d", prefix, i), Spec: []byte(`{"v":1}`)}, 0); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	if err := s.UsageLedger(24*time.Hour).Append(t.Context(), usageledger.Record{
		ID: prefix, TenantID: "acme", StartedAt: now, FinishedAt: now, Plane: usageledger.PlaneLLM, Provider: "p", ModelID: "m",
		AccessPointID: "ap", PrincipalID: "alice", Status: usageledger.StatusOK, Source: usageledger.SourceManaged,
		Cost: usageledger.Cost{Basis: usageledger.BasisUnknown}, BudgetIDs: []string{"b1", "b2"}, Tags: map[string]string{"team": "core"},
	}); err != nil {
		t.Fatal(err)
	}
}

// contents identifies what a database holds, without changing it.
func contents(t testing.TB, addr Address) string {
	t.Helper()
	s, err := openReadOnly(t.Context(), addr)
	if errors.Is(err, ErrStoreMissing) {
		return "missing"
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var out []string
	for _, spec := range append(append([]migrateTableSpec(nil), migrateTables...), derivedUsageTables...) {
		if ok, err := s.hasTable(t.Context(), s.db, spec.name); err != nil || !ok {
			continue
		}
		spec.configRows = ""
		n, d, err := readTable(t.Context(), s, s.db, spec.inTarget(), 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s=%d/%s", spec.name, n, d[:8]))
	}
	return strings.Join(out, " ")
}

func freshAddress(t testing.TB, d Dialect) Address {
	t.Helper()
	if d == DialectPostgres {
		return mustAddress(t, postgresTestDSN(t))
	}
	return mustAddress(t, filepath.Join(t.TempDir(), "store.db"))
}

func eachDirection(t *testing.T, run func(t *testing.T, from, to Address)) {
	for _, d := range [][2]Dialect{{DialectSQLite, DialectSQLite}, {DialectSQLite, DialectPostgres}, {DialectPostgres, DialectSQLite}, {DialectPostgres, DialectPostgres}} {
		t.Run(string(d[0])+"-to-"+string(d[1]), func(t *testing.T) { run(t, freshAddress(t, d[0]), freshAddress(t, d[1])) })
	}
}

func TestMigrateStoreEveryDirection(t *testing.T) {
	eachDirection(t, func(t *testing.T, from, to Address) {
		seedStore(t, from, "new", 7)
		before := contents(t, from)
		plan, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: to, DryRun: true})
		if err != nil || plan.TargetNonEmpty || plan.Tables[0].SourceRows != 7 {
			t.Fatalf("plan = %+v, %v", plan, err)
		}
		if to.Dialect == DialectSQLite {
			if left, _ := os.ReadDir(filepath.Dir(to.dsn)); len(left) != 0 {
				t.Fatalf("a dry run created %v", left)
			}
		} else if got := contents(t, to); got != "" {
			t.Fatalf("a dry run created %s", got)
		}
		seedStore(t, to, "old", 3)
		if _, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: to}); !errors.Is(err, ErrTargetNotEmpty) {
			t.Fatalf("filled target without overwrite: %v", err)
		}
		if plan, err = MigrateStore(t.Context(), MigrateOptions{From: from, To: to, DryRun: true}); err != nil || !errors.Is(plan.Refusal, ErrTargetNotEmpty) || plan.Tables[0].TargetExistingRows != 3 {
			t.Fatalf("plan for a filled target without overwrite = %+v, %v", plan, err)
		}
		if plan, err = MigrateStore(t.Context(), MigrateOptions{From: from, To: to, DryRun: true, Overwrite: true}); err != nil || plan.Refusal != nil {
			t.Fatalf("plan for a filled target with overwrite = %+v, %v", plan, err)
		}
		report, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: to, Overwrite: true})
		if err != nil || !report.Verified || report.Tables[0].CopiedRows != 7 || report.Tables[0].TargetExistingRows != 3 {
			t.Fatalf("report = %+v, %v", report, err)
		}
		if contents(t, to) != before || contents(t, from) != before {
			t.Fatalf("source %s\ntarget %s\nwant %s", contents(t, from), contents(t, to), before)
		}
	})
}

func TestMigrateStoreRefusalsLeaveTheTargetAlone(t *testing.T) {
	dir := t.TempDir()
	file := func(name string, body []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	exec := func(name, sql string) string {
		p := filepath.Join(dir, name)
		seedStore(t, mustAddress(t, p), "x", 1)
		s, err := Open(t.Context(), DialectSQLite, p)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		if _, err := s.db.Exec(sql); err != nil {
			t.Fatal(err)
		}
		return p
	}
	empty, err := Open(t.Context(), DialectSQLite, filepath.Join(dir, "empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	_ = empty.Close()

	target := mustAddress(t, filepath.Join(dir, "target.db"))
	seedStore(t, target, "keep", 5)
	want := contents(t, target)
	for _, tc := range []struct {
		name, from string
		want       error
	}{
		{"typo", filepath.Join(dir, "tpyo.db"), ErrStoreMissing},
		{"typo in directory", filepath.Join(dir, "nowhere", "a.db"), ErrStoreMissing},
		{"directory", dir, ErrStoreUnknown},
		{"text file", file("notes.txt", []byte(strings.Repeat("not a database\n", 100))), ErrStoreUnknown},
		{"zero bytes", file("zero.db", nil), ErrStoreUnknown},
		{"no rows", filepath.Join(dir, "empty.db"), ErrSourceEmpty},
		{"older schema", exec("older.db", `DELETE FROM aiplex_schema_versions WHERE version_id = (SELECT MAX(version_id) FROM aiplex_schema_versions)`), ErrStoreVersion},
		{"newer schema", exec("newer.db", `INSERT INTO aiplex_schema_versions (version_id, is_applied) VALUES (999, 1)`), ErrStoreVersion},
		{"before versioned schemas", exec("prehistoric.db", `DROP TABLE aiplex_schema_versions`), ErrStoreVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, dry := range []bool{true, false} {
				_, err := MigrateStore(t.Context(), MigrateOptions{From: mustAddress(t, tc.from), To: target, Overwrite: true, DryRun: dry})
				if !errors.Is(err, tc.want) {
					t.Fatalf("dry=%v: %v, want %v", dry, err, tc.want)
				}
				t.Log(err)
			}
			if got := contents(t, target); got != want {
				t.Fatalf("target changed: %s, want %s", got, want)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(dir, "tpyo.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the mistyped source was created: %v", err)
	}
	other := filepath.Join(dir, "other-program.db")
	db, err := sql.Open("sqlite", other)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE notes (id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		if _, err := MigrateStore(t.Context(), MigrateOptions{From: target, To: mustAddress(t, other), Overwrite: true, DryRun: dry}); !errors.Is(err, ErrStoreUnknown) {
			t.Fatalf("dry=%v: a file of another program as the target: %v", dry, err)
		}
	}
	var tables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master`).Scan(&tables); err != nil || tables != 1 {
		t.Fatalf("the other program's file now has %d tables, %v", tables, err)
	}
	link := filepath.Join(dir, "link.db")
	if err := os.Symlink(target.dsn, link); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateStore(t.Context(), MigrateOptions{From: mustAddress(t, link), To: target, Overwrite: true}); !errors.Is(err, ErrSameDatabase) {
		t.Fatalf("a link to the target: %v", err)
	}
	if got := contents(t, target); got != want {
		t.Fatalf("target changed: %s, want %s", got, want)
	}
}

// A copy that fails after the target was cleared must put the old data back.
func TestMigrateStoreRollsBack(t *testing.T) {
	eachDirection(t, func(t *testing.T, from, to Address) {
		seedStore(t, from, "new", 3)
		seedStore(t, to, "old", 5)
		want := contents(t, to)

		// The target alters what it is given.
		dst, err := Open(t.Context(), to.Dialect, to.dsn)
		if err != nil {
			t.Fatal(err)
		}
		ddl := `CREATE TRIGGER alter_it AFTER INSERT ON module_resources BEGIN UPDATE module_resources SET revision = 9 WHERE id = NEW.id; END`
		drop := `DROP TRIGGER alter_it`
		if to.Dialect == DialectPostgres {
			ddl = `CREATE FUNCTION alter_it() RETURNS trigger AS $$ BEGIN NEW.revision := 9; RETURN NEW; END; $$ LANGUAGE plpgsql; CREATE TRIGGER alter_it BEFORE INSERT ON module_resources FOR EACH ROW EXECUTE FUNCTION alter_it()`
			drop = `DROP TRIGGER alter_it ON module_resources`
		}
		if _, err := dst.db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
		_, err = MigrateStore(t.Context(), MigrateOptions{From: from, To: to, Overwrite: true})
		if err == nil || !strings.Contains(err.Error(), "verify module_resources") {
			t.Fatalf("altered copy: %v", err)
		}
		if got := contents(t, to); got != want {
			t.Fatalf("target after a failed verification: %s, want %s", got, want)
		}
		if _, err := dst.db.Exec(drop); err != nil {
			t.Fatal(err)
		}
		_ = dst.Close()

		// The source changes while the copy runs.
		report, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: to, Overwrite: true, Progress: func(line string) {
			if strings.HasPrefix(line, "module_resources: ") {
				seedStore(t, from, "late", 1)
			}
		}})
		if !errors.Is(err, ErrSourceChanged) {
			t.Fatalf("changed source: %v", err)
		}
		if report.Tables[0].CopiedRows != 3 {
			t.Fatalf("copied %d rows, want the 3 of the snapshot", report.Tables[0].CopiedRows)
		}
		if got := contents(t, to); got != want {
			t.Fatalf("target after a changed source: %s, want %s", got, want)
		}
	})
}

func TestMigrateStoreNewFileIsPrivate(t *testing.T) {
	from, to := freshAddress(t, DialectSQLite), freshAddress(t, DialectSQLite)
	seedStore(t, from, "new", 1)
	if _, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: to}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(to.dsn)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", info.Mode(), err)
	}
}

// Every table and column must be copied, filled by the target itself, or
// named in notCopied. A new migration fails here until someone decides.
func TestMigrateStoreCoversTheSchema(t *testing.T) {
	derivedColumns := map[string]bool{}
	for _, c := range []string{"resource_id", "operation", "resource_digest", "skill_name", "parent_request_id", "usage_bound", "hook_decision", "batch", "billing_tier", "workflow_loop", "actor_origin"} {
		derivedColumns["usage_ledger_records."+c] = true // usage_ledger_projection trigger
	}
	known := map[string]map[string]bool{}
	for _, spec := range append(append([]migrateTableSpec(nil), migrateTables...), derivedUsageTables...) {
		known[spec.name] = map[string]bool{}
		for _, c := range spec.cols {
			known[spec.name][c.name] = true
		}
	}
	for _, x := range notCopied {
		if !strings.Contains(x.What, " ") {
			known[x.What] = nil
		}
	}
	for _, d := range []Dialect{DialectSQLite, DialectPostgres} {
		t.Run(string(d), func(t *testing.T) {
			addr := freshAddress(t, d)
			s, err := Open(t.Context(), d, addr.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			q := `SELECT m.name, c.name FROM sqlite_master m JOIN pragma_table_info(m.name) c WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%'`
			if d == DialectPostgres {
				q = `SELECT table_name, column_name FROM information_schema.columns WHERE table_schema = current_schema()`
			}
			rows, err := s.db.QueryContext(context.Background(), q)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			seen := 0
			var missing []string
			for rows.Next() {
				var table, column string
				if err := rows.Scan(&table, &column); err != nil {
					t.Fatal(err)
				}
				seen++
				cols, ok := known[table]
				if !ok || (cols != nil && !cols[column] && !derivedColumns[table+"."+column]) {
					missing = append(missing, table+"."+column)
				}
			}
			sort.Strings(missing)
			if len(missing) > 0 || seen < 60 {
				t.Fatalf("%d columns seen, not covered: %v", seen, missing)
			}
		})
	}
}

// Every copied ledger row has its tags and budgets projected, and each of
// those looks the ledger row up by key.
func TestMigrateStoreLedgerCopyReadsRowsByKey(t *testing.T) {
	const rows = 4000
	from := mustAddress(t, filepath.Join(t.TempDir(), "source.db"))
	src, err := Open(t.Context(), from.Dialect, from.dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.db.ExecContext(t.Context(), `
WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
INSERT INTO usage_ledger_records (tenant_id, id, started_at_ns, expires_at_ns, record_json)
SELECT CASE WHEN i % 2 = 0 THEN 'acme' ELSE 'zeta' END, 'r' || i, i, 9000000000000000000, '{"budget_ids":["b1","b2"],"tags":{"team":"core"}}' FROM n`, rows); err != nil {
		t.Fatal(err)
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}

	to := mustAddress(t, postgresTestDSN(t))
	if _, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: to, Scope: MigrateScopeAll}); err != nil {
		t.Fatal(err)
	}
	dst, err := openReadOnly(t.Context(), to)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dst.Close() }()
	var fetched, analyzed int64
	if err := dst.db.QueryRowContext(t.Context(), `SELECT idx_tup_fetch, analyze_count FROM pg_stat_user_tables WHERE schemaname = current_schema() AND relname = 'usage_ledger_records'`).Scan(&fetched, &analyzed); err != nil {
		t.Fatal(err)
	}
	// Until the early statistics each of the three lookups per row may read
	// all rows before it: 1.5 million for the first 1,000 rows.
	if fetched > 2_000_000 {
		t.Errorf("copying %d rows fetched %d rows by index", rows, fetched)
	}
	if analyzed != 2 {
		t.Errorf("the ledger was analyzed %d times, want once early and once at the end", analyzed)
	}
}

// with adds connection parameters to a PostgreSQL address.
func (a Address) with(t testing.TB, params string) Address {
	t.Helper()
	return mustAddress(t, a.dsn+"&"+params)
}

func postgresExec(t testing.TB, addr Address, query string) {
	t.Helper()
	db, err := sql.Open("pgx", addr.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

// The text of the server's start time depends on the session's time zone, and
// --overwrite on the source itself would rewrite it.
func TestMigrateStoreRecognisesOnePostgresDatabaseByTwoAddresses(t *testing.T) {
	addr := freshAddress(t, DialectPostgres)
	seedStore(t, addr, "keep", 2)
	want := contents(t, addr)
	for _, params := range []string{"application_name=copy", "timezone=Asia/Tokyo", "datestyle=German"} {
		for _, dry := range []bool{true, false} {
			if _, err := MigrateStore(t.Context(), MigrateOptions{From: addr, To: addr.with(t, params), Overwrite: true, DryRun: dry}); !errors.Is(err, ErrSameDatabase) {
				t.Errorf("%s, dry=%v: %v", params, dry, err)
			}
		}
	}
	if got := contents(t, addr); got != want {
		t.Fatalf("the source changed: %s, want %s", got, want)
	}
	other := freshAddress(t, DialectPostgres)
	if _, err := MigrateStore(t.Context(), MigrateOptions{From: addr, To: other}); err != nil {
		t.Errorf("another schema of the same database: %v", err)
	}
}

// Each side of a copy is idle in its transaction while the other one works.
func TestMigrateStoreLiftsTheServersTimeLimits(t *testing.T) {
	from, to := freshAddress(t, DialectPostgres), freshAddress(t, DialectPostgres)
	seedStore(t, from, "new", 1)
	seedStore(t, to, "old", 1)
	limits := "statement_timeout=60000&idle_in_transaction_session_timeout=60000"
	db, err := sql.Open("pgx", to.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var known int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM pg_settings WHERE name = 'transaction_timeout'`).Scan(&known); err != nil {
		t.Fatal(err)
	}
	if known > 0 {
		limits += "&transaction_timeout=60000"
	}
	const lifted = `current_setting('statement_timeout') = '0' AND current_setting('idle_in_transaction_session_timeout') = '0' AND COALESCE(current_setting('transaction_timeout', true), '0') = '0'`
	postgresExec(t, to, `CREATE FUNCTION no_limits() RETURNS trigger AS $$ BEGIN IF NOT (`+lifted+`) THEN RAISE 'a time limit applies'; END IF; RETURN NEW; END; $$ LANGUAGE plpgsql;
		CREATE TRIGGER no_limits BEFORE INSERT ON module_resources FOR EACH ROW EXECUTE FUNCTION no_limits()`)
	if _, err := MigrateStore(t.Context(), MigrateOptions{From: from.with(t, limits), To: to.with(t, limits), Overwrite: true}); err != nil {
		t.Errorf("the target's transaction: %v", err)
	}

	s, err := openReadOnly(t.Context(), from.with(t, limits))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	snap, err := s.snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snap.Rollback() }()
	var ok bool
	if err := snap.QueryRowContext(t.Context(), `SELECT `+lifted).Scan(&ok); err != nil || !ok {
		t.Errorf("the source's transaction has a time limit, %v", err)
	}
}

// A target that goes away before the commit holds what it held before. Only
// after a failed commit is that unknown.
func TestMigrateStoreTargetLostBeforeTheCommit(t *testing.T) {
	from, to := freshAddress(t, DialectSQLite), freshAddress(t, DialectPostgres)
	seedStore(t, from, "new", 3)
	seedStore(t, to, "old", 2)
	want := contents(t, to)
	_, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: to, Overwrite: true, Progress: func(line string) {
		if strings.Contains(line, "again") {
			postgresExec(t, to, `SELECT pg_terminate_backend(pid, 5000) FROM pg_locks JOIN pg_database d ON d.oid = database
				WHERE datname = current_database() AND relation = 'module_resources'::regclass AND mode = 'ShareRowExclusiveLock'`)
		}
	}})
	if err == nil || errors.Is(err, ErrCommitUnconfirmed) {
		t.Fatalf("lost target: %v", err)
	}
	if got := contents(t, to); got != want {
		t.Fatalf("the target holds %s, want %s", got, want)
	}
}

// What would stop the copy at the target stops the dry run too.
func TestMigrateStoreDryRunAsksWhetherTheTargetCanBeWritten(t *testing.T) {
	from, empty, filled := freshAddress(t, DialectSQLite), freshAddress(t, DialectPostgres), freshAddress(t, DialectPostgres)
	seedStore(t, from, "new", 1)
	seedStore(t, filled, "old", 1)
	want := contents(t, filled)
	missing := empty.with(t, "search_path=aiplex_no_such_schema")
	for _, tc := range []struct {
		name string
		to   Address
		says string
	}{
		{"no schema", missing, "names no schema"},
		{"read-only server", empty.with(t, "default_transaction_read_only=on"), "accepts only reads"},
		{"no right to create tables", empty.with(t, "role=pg_read_all_data"), "may not create tables"},
		{"no right to write", filled.with(t, "role=pg_read_all_data"), "delete rows of module_resources, "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, dry := range []bool{true, false} {
				_, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: tc.to, Overwrite: true, DryRun: dry})
				if !errors.Is(err, ErrTargetNotWritable) || !strings.Contains(err.Error(), tc.says) {
					t.Errorf("dry=%v: %v", dry, err)
				}
			}
		})
	}
	if contents(t, empty) != "" || contents(t, filled) != want {
		t.Fatalf("the targets now hold %q and %q", contents(t, empty), contents(t, filled))
	}
}

func TestMigrateStoreAsksOnceBeforeItReplacesRows(t *testing.T) {
	from, to := freshAddress(t, DialectSQLite), freshAddress(t, DialectSQLite)
	seedStore(t, from, "new", 2)
	declined := errors.New("no")
	var asked []MigrateReport
	opts := MigrateOptions{From: from, To: to, Overwrite: true, Confirm: func(r MigrateReport) error {
		asked = append(asked, r)
		return declined
	}}
	if _, err := MigrateStore(t.Context(), opts); err != nil || len(asked) != 0 {
		t.Fatalf("a new target: asked %d times, %v", len(asked), err)
	}
	seedStore(t, from, "newer", 1)
	want := contents(t, to)
	if _, err := MigrateStore(t.Context(), opts); !errors.Is(err, declined) || len(asked) != 1 || asked[0].Tables[0].TargetExistingRows != 2 || asked[0].Tables[0].SourceRows != 3 {
		t.Fatalf("a filled target: asked %+v, %v", asked, err)
	}
	if got := contents(t, to); got != want {
		t.Fatalf("the target changed after a no: %s, want %s", got, want)
	}
}
