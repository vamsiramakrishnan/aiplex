package sqlstore

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestMigrateStoreFullAndConfigScope(t *testing.T) {
	ctx := t.Context()
	fixedNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	srcPath := filepath.Join(t.TempDir(), "src.db")
	src, err := Open(ctx, DialectSQLite, srcPath)
	if err != nil {
		t.Fatalf("open src: %v", err)
	}
	res := src.ModuleResources()
	// Active resource at revision 2.
	if _, err := res.Put(ctx, resources.Record{
		TenantID: "acme", Kind: "access-point", ID: "ide", Spec: json.RawMessage(`{"id":"ide","v":1}`),
	}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := res.Put(ctx, resources.Record{
		TenantID: "acme", Kind: "access-point", ID: "ide", Spec: json.RawMessage(`{"id":"ide","v":2}`),
	}, 1); err != nil {
		t.Fatal(err)
	}
	// Tombstoned resource (deleted = 1) must also survive migration.
	if _, err := res.Put(ctx, resources.Record{
		TenantID: "acme", Kind: "access-point", ID: "retired", Spec: json.RawMessage(`{"id":"retired"}`),
	}, 0); err != nil {
		t.Fatal(err)
	}
	if err := res.Delete(ctx, "acme", "access-point", "retired", 1); err != nil {
		t.Fatal(err)
	}
	// Ephemeral PKCE pending state MUST be excluded from migration.
	if _, err := res.Put(ctx, resources.Record{
		TenantID: "_platform", Kind: excludedPendingStateKind, ID: "pkce-1",
		Spec: json.RawMessage(`{"state":"s","code_verifier":"top-secret-pkce"}`),
	}, 0); err != nil {
		t.Fatal(err)
	}
	// Bump configuration_head generation.
	if _, err := src.db.ExecContext(ctx, `UPDATE configuration_head SET generation = 7 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	// Quota record.
	if err := src.QuotaStore().Update(ctx, "acme", func(tx quotaplex.Tx) error {
		return tx.Put("budget", "b1", map[string]any{"spent": 42})
	}); err != nil {
		t.Fatal(err)
	}
	// Usage ledger record with tags and budgets so derived tables are exercised.
	ul := src.UsageLedger(24 * time.Hour)
	if err := ul.Append(ctx, usageledger.Record{
		ID:            "rec-1",
		TenantID:      "acme",
		StartedAt:     fixedNow.Add(-5 * time.Minute),
		FinishedAt:    fixedNow.Add(-4 * time.Minute),
		Plane:         usageledger.PlaneLLM,
		Provider:      "google",
		ModelID:       "gemini-2.5-flash",
		AccessPointID: "ide",
		PrincipalID:   "alice",
		Status:        usageledger.StatusOK,
		Source:        usageledger.SourceManaged,
		Cost:          usageledger.Cost{Basis: usageledger.BasisUnknown},
		BudgetIDs:     []string{"team-daily", "seat-daily"},
		Tags:          map[string]string{"env": "prod", "team": "core"},
	}); err != nil {
		t.Fatal(err)
	}
	// Hash-chained audit events.
	aud := src.AuditStore()
	for i := 0; i < 3; i++ {
		if err := aud.Append(ctx, audit.Event{
			ID:           "aud-" + string(rune('1'+i)),
			TenantID:     "acme",
			Timestamp:    fixedNow.Add(time.Duration(i) * time.Second),
			PrincipalID:  "admin",
			Method:       "PUT",
			Path:         "/api/v1/access-points/ide",
			Action:       "write",
			ResourceKind: "access-point",
			ResourceID:   "ide",
			StatusCode:   200,
			DurationMS:   12,
		}); err != nil {
			t.Fatal(err)
		}
	}
	srcHead, err := aud.(audit.ChainHeadStore).ChainHead(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	// Unexpired and expired replay nonces.
	if _, err := src.db.ExecContext(ctx, `INSERT INTO aiplex_nonces (id, expires_at_us) VALUES (?, ?), (?, ?)`,
		"nonce-live", fixedNow.Add(10*time.Minute).UnixMicro(),
		"nonce-expired", fixedNow.Add(-10*time.Minute).UnixMicro(),
	); err != nil {
		t.Fatal(err)
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}

	dstPath := filepath.Join(t.TempDir(), "dst.db")

	// Dry-run does not copy rows.
	dryReport, err := MigrateStore(ctx, MigrateOptions{
		FromDialect: DialectSQLite, FromDSN: srcPath,
		ToDialect: DialectSQLite, ToDSN: dstPath,
		Scope: MigrateScopeAll, DryRun: true, Now: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("dry-run migrate: %v", err)
	}
	if !dryReport.DryRun || dryReport.TargetNonEmpty {
		t.Fatalf("unexpected dry-run report: %+v", dryReport)
	}

	// Execute full migration.
	report, err := MigrateStore(ctx, MigrateOptions{
		FromDialect: DialectSQLite, FromDSN: srcPath,
		ToDialect: DialectSQLite, ToDSN: dstPath,
		Scope: MigrateScopeAll, Now: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("full migrate: %v", err)
	}
	if !report.Verified {
		t.Fatalf("expected verified migration report: %+v", report)
	}

	// Verify target contents.
	dst, err := Open(ctx, DialectSQLite, dstPath)
	if err != nil {
		t.Fatalf("open dst: %v", err)
	}
	defer func() { _ = dst.Close() }()

	gotRec, err := dst.ModuleResources().Get(ctx, "acme", "access-point", "ide")
	if err != nil || gotRec.Revision != 2 {
		t.Fatalf("expected ide at revision 2, got %+v err=%v", gotRec, err)
	}
	// Tombstone preserved: row exists with deleted=1, revision=1 and re-create advances monotonically to revision 2.
	var tombRev, tombDel int64
	if err := dst.db.QueryRowContext(ctx, `SELECT revision, deleted FROM module_resources WHERE tenant_id='acme' AND kind='access-point' AND id='retired'`).Scan(&tombRev, &tombDel); err != nil {
		t.Fatalf("query tombstone row: %v", err)
	}
	if tombRev != 1 || tombDel != 1 {
		t.Fatalf("expected tombstone (rev=1, del=1), got (rev=%d, del=%d)", tombRev, tombDel)
	}
	recreated, err := dst.ModuleResources().Put(ctx, resources.Record{
		TenantID: "acme", Kind: "access-point", ID: "retired", Spec: json.RawMessage(`{"id":"retired"}`),
	}, 0)
	if err != nil || recreated.Revision != 2 {
		t.Fatalf("expected monotonic revision 2 recreating tombstoned record, got rev=%d err=%v", recreated.Revision, err)
	}
	// PKCE pending state excluded!
	pending, err := dst.ModuleResources().List(ctx, "_platform", excludedPendingStateKind)
	if err != nil || len(pending) != 0 {
		t.Fatalf("expected 0 pending states migrated, got %d err=%v", len(pending), err)
	}
	// configuration_head generation preserved!
	var gen int64
	if err := dst.db.QueryRowContext(ctx, `SELECT generation FROM configuration_head WHERE id = 1`).Scan(&gen); err != nil || gen != 7 {
		t.Fatalf("expected configuration_head generation=7, got %d err=%v", gen, err)
	}
	// Audit chain head preserved bit-for-bit!
	dstHead, err := dst.AuditStore().(audit.ChainHeadStore).ChainHead(ctx, "acme")
	if err != nil || dstHead.HeadHash != srcHead.HeadHash || dstHead.ChainSeq != srcHead.ChainSeq || dstHead.EventCount != 3 {
		t.Fatalf("audit chain head mismatch: src=%+v dst=%+v err=%v", srcHead, dstHead, err)
	}
	// Nonces: only live nonce migrated.
	var nonceCount int64
	if err := dst.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM aiplex_nonces`).Scan(&nonceCount); err != nil || nonceCount != 1 {
		t.Fatalf("expected 1 unexpired nonce migrated, got %d err=%v", nonceCount, err)
	}
	// Derived usage tables populated by target triggers and verified!
	if len(report.DerivedTables) != 2 || report.DerivedTables[0].CopiedRows != 2 || report.DerivedTables[1].CopiedRows != 2 {
		t.Fatalf("expected 2 tags and 2 budgets verified in derived tables, got %+v", report.DerivedTables)
	}
	_ = dst.Close()

	// Re-running without --overwrite must fail closed with ErrTargetNotEmpty.
	if _, err := MigrateStore(ctx, MigrateOptions{
		FromDialect: DialectSQLite, FromDSN: srcPath,
		ToDialect: DialectSQLite, ToDSN: dstPath,
		Scope: MigrateScopeAll, Now: func() time.Time { return fixedNow },
	}); !errors.Is(err, ErrTargetNotEmpty) {
		t.Fatalf("expected ErrTargetNotEmpty on non-empty target, got %v", err)
	}

	// Re-running with --overwrite and config scope succeeds cleanly.
	cfgReport, err := MigrateStore(ctx, MigrateOptions{
		FromDialect: DialectSQLite, FromDSN: srcPath,
		ToDialect: DialectSQLite, ToDSN: dstPath,
		Scope: MigrateScopeConfig, Overwrite: true, Now: func() time.Time { return fixedNow },
	})
	if err != nil || !cfgReport.Verified || len(cfgReport.Tables) != 4 {
		t.Fatalf("config overwrite migrate: report=%+v err=%v", cfgReport, err)
	}
}

// A table that MigrateStore leaves behind needs a reason here.
func TestMigrateStoreAccountsForEveryTable(t *testing.T) {
	accounted := map[string]string{
		"aiplex_schema_versions":       "each database records its own migrations",
		"aiplex_caller_windows":        "rate limit counts of the current minute",
		"module_resource_fingerprints": "written by the triggers of the target",
	}
	for _, spec := range append(slices.Clone(migrateTables), derivedUsageTables...) {
		accounted[spec.name] = "copied"
	}
	rows, err := contractStore(t).db.QueryContext(t.Context(), `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		if accounted[name] == "" {
			t.Errorf("aiplex db migrate silently leaves table %s behind", name)
		}
		delete(accounted, name)
	}
	if err := rows.Err(); err != nil || len(accounted) != 0 {
		t.Fatalf("tables that do not exist: %v, err=%v", accounted, err)
	}
}

func TestParseAndRedactDatabaseURI(t *testing.T) {
	d, dsn, err := ParseDatabaseURI("postgres://aiplex:super-secret-pw@db.internal:5432/aiplex?sslmode=require&password=leak")
	if err != nil || d != DialectPostgres {
		t.Fatalf("parse postgres URI: d=%q err=%v", d, err)
	}
	redacted := RedactDSN(d, dsn)
	if strings.Contains(redacted, "super-secret-pw") || strings.Contains(redacted, "leak") {
		t.Fatalf("RedactDSN leaked credentials: %s", redacted)
	}
	if !strings.Contains(redacted, "REDACTED") {
		t.Fatalf("expected REDACTED marker in %s", redacted)
	}
	d2, p2, err := ParseDatabaseURI("sqlite:///tmp/aiplex.db")
	if err != nil || d2 != DialectSQLite || p2 != "/tmp/aiplex.db" {
		t.Fatalf("parse sqlite URI: d=%q p=%q err=%v", d2, p2, err)
	}
	if _, _, err := ParseDatabaseURI("mysql://user:pw@host/db"); err == nil {
		t.Fatal("expected unsupported scheme to fail closed")
	}
}
