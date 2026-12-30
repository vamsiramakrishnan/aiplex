package sqlstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// MigrateScopeAll copies configuration, quota state, usage ledger, audit
	// chain, execution runs, and unexpired replay nonces.
	MigrateScopeAll = "all"
	// MigrateScopeConfig copies only configuration: the resources with their
	// revisions, the registry, and the decisions among the quota records.
	MigrateScopeConfig = "config"

	excludedPendingStateKind = "identity-oauth-pending-state"
)

// What MigrateStore refuses. In every case except ErrCommitUnconfirmed the
// target holds what it held before.
var (
	ErrStoreMissing      = errors.New("no such database file")
	ErrStoreUnknown      = errors.New("not an AIPlex database")
	ErrStoreVersion      = errors.New("database schema version differs")
	ErrStoreBusy         = errors.New("database is in use")
	ErrSourceEmpty       = errors.New("source database holds nothing to copy")
	ErrSourceChanged     = errors.New("source database changed during the copy")
	ErrUnstorableText    = errors.New("source database holds text that PostgreSQL cannot store")
	ErrSameDatabase      = errors.New("source and target are the same database")
	ErrTargetNotWritable = errors.New("target database cannot be written")
	ErrTargetNotEmpty    = errors.New("target database is not empty")
	ErrCommitUnconfirmed = errors.New("target database did not confirm the copy")
)

// MigrateOptions configures a direct SQLite <-> PostgreSQL store migration.
type MigrateOptions struct {
	From      Address
	To        Address
	Scope     string
	DryRun    bool
	Overwrite bool
	// EscapeText copies rows with text that PostgreSQL cannot store and writes
	// each such byte as \x and two hex digits. Without it they stop the copy.
	EscapeText bool
	// Confirm is asked before the first write if the copy replaces rows of the
	// target. An error ends the copy.
	Confirm func(MigrateReport) error
	// Progress gets a line before each step that reads or writes whole tables.
	Progress func(line string)
	Now      func() time.Time
}

func (o MigrateOptions) progress(format string, args ...any) {
	if o.Progress != nil {
		o.Progress(fmt.Sprintf(format, args...))
	}
}

// MigrateTableReport summarizes one table in a MigrateStore run.
type MigrateTableReport struct {
	Table              string `json:"table"`
	SourceRows         int64  `json:"source_rows"`
	SkippedRows        int64  `json:"skipped_rows,omitempty"`
	CopiedRows         int64  `json:"copied_rows"`
	TargetExistingRows int64  `json:"target_existing_rows,omitempty"`
	Digest             string `json:"digest,omitempty"`
	Verified           bool   `json:"verified"`
}

// MigrateReport describes the result of a dry-run or executed store migration.
type MigrateReport struct {
	Scope          string               `json:"scope"`
	FromDialect    Dialect              `json:"from_dialect"`
	From           string               `json:"from"`
	ToDialect      Dialect              `json:"to_dialect"`
	To             string               `json:"to"`
	DryRun         bool                 `json:"dry_run"`
	Overwrite      bool                 `json:"overwrite"`
	TargetNonEmpty bool                 `json:"target_non_empty"`
	Verified       bool                 `json:"verified"`
	Tables         []MigrateTableReport `json:"tables"`
	DerivedTables  []MigrateTableReport `json:"derived_tables,omitempty"`
	NotCopied      []MigrateExclusion   `json:"not_copied"`
	// UnstorableRows counts the source rows with text that PostgreSQL cannot
	// store, and Unstorable names the first of them. A copy into SQLite keeps
	// every byte and does not look for them.
	UnstorableRows int64           `json:"unstorable_rows,omitempty"`
	Unstorable     []UnstorableRow `json:"unstorable,omitempty"`
	EscapeText     bool            `json:"escape_text"`
	// Refusal is the error that would end the copy of this plan before it writes.
	Refusal error `json:"-"`
}

// MigrateExclusion names state a copy leaves behind and says why.
type MigrateExclusion struct {
	What   string `json:"what"`
	Reason string `json:"reason"`
}

// notCopied lists the state no copy carries. The coverage test fails when a
// table is neither copied, nor derived from a copied one, nor listed here.
var notCopied = []MigrateExclusion{
	{What: "module_resources of kind " + excludedPendingStateKind, Reason: "sign-ins in progress. The person starts again"},
	{What: "aiplex_nonces already expired", Reason: "no longer checked"},
	{What: "aiplex_caller_windows", Reason: "one-minute request counters. They restart from zero"},
	{What: "aiplex_breaker_states", Reason: "open circuit breakers. Replicas find outages again"},
	{What: "module_resource_fingerprints", Reason: "the target writes its own"},
	{What: "aiplex_schema_versions", Reason: "each database keeps its own"},
}

type migrateCol struct {
	name  string
	isInt bool
}

func (c migrateCol) isJSON() bool { return strings.HasSuffix(c.name, "_json") }

type migrateTableSpec struct {
	name        string
	configScope bool
	// configRows limits scope config to a part of the table on both sides. The
	// target keeps its other rows.
	configRows string
	cols       []migrateCol
	orderBy    string
	whereSQL   string // rows of the source that are copied. The target loses all of its own.
	usesNowUS  bool
	upsertHead bool
	escapeText bool
}

// rows returns the FROM clause that selects the rows a copy reads.
func (t migrateTableSpec) rows(nowUS int64) (string, []any) {
	var args []any
	if t.usesNowUS {
		args = append(args, nowUS)
	}
	clause, sep := " FROM "+t.name, " WHERE "
	for _, condition := range []string{t.configRows, t.whereSQL} {
		if condition != "" {
			clause, sep = clause+sep+condition, " AND "
		}
	}
	return clause, args
}

// inTarget selects the rows that a copy replaces.
func (t migrateTableSpec) inTarget() migrateTableSpec {
	t.whereSQL, t.usesNowUS = "", false
	return t
}

var migrateTables = []migrateTableSpec{
	{
		name:        "module_resources",
		configScope: true,
		cols: []migrateCol{
			{name: "tenant_id"}, {name: "kind"}, {name: "id"},
			{name: "revision", isInt: true}, {name: "deleted", isInt: true},
			{name: "spec_json"}, {name: "updated_at_ns", isInt: true},
		},
		orderBy:  "tenant_id, kind, id",
		whereSQL: "kind != '" + excludedPendingStateKind + "'",
	},
	{
		name:        "configuration_revisions",
		configScope: true,
		cols: []migrateCol{
			{name: "config_key"}, {name: "revision", isInt: true}, {name: "deleted", isInt: true},
		},
		orderBy: "config_key",
	},
	{
		name:        "configuration_head",
		configScope: true,
		cols: []migrateCol{
			{name: "id", isInt: true}, {name: "generation", isInt: true},
		},
		orderBy:    "id",
		upsertHead: true,
	},
	{
		name:        "legacy_entities",
		configScope: true,
		cols: []migrateCol{
			{name: "kind"}, {name: "id"}, {name: "group_key"},
			{name: "payload_json"}, {name: "updated_at_ns", isInt: true},
		},
		orderBy: "kind, id",
	},
	{
		name:        quotaTable,
		configScope: true,
		configRows:  quotaDecisions,
		cols: []migrateCol{
			{name: "tenant_id"}, {name: "kind"}, {name: "id"}, {name: "value_json"},
		},
		orderBy: "tenant_id, kind, id",
	},
	{
		name: "usage_ledger_records",
		cols: []migrateCol{
			{name: "tenant_id"}, {name: "id"},
			{name: "started_at_ns", isInt: true}, {name: "expires_at_ns", isInt: true},
			{name: "plane"}, {name: "provider"}, {name: "model_id"}, {name: "tool_name"},
			{name: "access_point_id"}, {name: "caller_kind"}, {name: "principal_id"},
			{name: "actor_id"}, {name: "client_id"}, {name: "request_id"},
			{name: "client_request_id"}, {name: "trace_id"}, {name: "status"},
			{name: "source"}, {name: "error_class"}, {name: "cost_basis"},
			{name: "harness"}, {name: "record_json"},
		},
		orderBy: "tenant_id, id",
	},
	{
		name: "usage_feedback",
		cols: []migrateCol{
			{name: "tenant_id"}, {name: "record_id"}, {name: "id"},
			{name: "created_at_ns", isInt: true}, {name: "expires_at_ns", isInt: true},
			{name: "feedback_json"},
		},
		orderBy: "tenant_id, record_id, id",
	},
	{
		name: "audit_events",
		cols: []migrateCol{
			{name: "tenant_id"}, {name: "id"}, {name: "timestamp_ns", isInt: true},
			{name: "principal_id"}, {name: "actor_id"}, {name: "method"}, {name: "path"},
			{name: "action"}, {name: "resource_kind"}, {name: "resource_id"},
			{name: "status_code", isInt: true}, {name: "duration_ms", isInt: true},
			{name: "request_id"}, {name: "trace_id"}, {name: "summary"},
			{name: "chain_seq", isInt: true}, {name: "prev_hash"}, {name: "entry_hash"},
			{name: "canonical_uri"},
		},
		orderBy: "tenant_id, chain_seq, id",
	},
	{
		name: "legacy_events",
		cols: []migrateCol{
			{name: "kind"}, {name: "id"}, {name: "scope_key"}, {name: "secondary_key"},
			{name: "timestamp_ns", isInt: true}, {name: "payload_json"},
		},
		orderBy: "kind, id",
	},
	{
		name: "execution_runs",
		cols: []migrateCol{
			{name: "run_id"}, {name: "tenant_id"}, {name: "agent_id"},
			{name: "updated_at_ns", isInt: true}, {name: "payload_json"},
		},
		orderBy: "run_id",
	},
	{
		name: "execution_events",
		cols: []migrateCol{
			{name: "run_id"}, {name: "seq", isInt: true},
			{name: "received_at_ns", isInt: true}, {name: "payload_json"},
		},
		orderBy: "run_id, seq",
	},
	{
		name: "aiplex_nonces",
		cols: []migrateCol{
			{name: "id"}, {name: "expires_at_us", isInt: true},
		},
		orderBy:   "id",
		whereSQL:  "expires_at_us > ?",
		usesNowUS: true,
	},
}

var derivedUsageTables = []migrateTableSpec{
	{
		name: "usage_ledger_tags",
		cols: []migrateCol{
			{name: "tenant_id"}, {name: "record_id"}, {name: "tag_key"}, {name: "tag_value"},
		},
		orderBy: "tenant_id, record_id, tag_key",
	},
	{
		name: "usage_ledger_budgets",
		cols: []migrateCol{
			{name: "tenant_id"}, {name: "record_id"}, {name: "budget_id"},
		},
		orderBy: "tenant_id, record_id, budget_id",
	},
}

// MigrateStore copies one AIPlex database into another: SQLite or PostgreSQL
// on either side.
//
// The source is only read. It must exist, be at this binary's schema version
// and hold data. Every source read of the copy comes from one transaction. The
// target is replaced in one transaction that also compares what it now holds
// with the source, and commits only if a second look at the source shows the
// same content. A dry run changes and creates nothing on either side. Its report
// says in Refusal whether the copy would be refused.
func MigrateStore(ctx context.Context, opts MigrateOptions) (MigrateReport, error) {
	scope := strings.ToLower(strings.TrimSpace(opts.Scope))
	if scope == "" {
		scope = MigrateScopeAll
	}
	if scope != MigrateScopeAll && scope != MigrateScopeConfig {
		return MigrateReport{}, fmt.Errorf("invalid migration scope %q (must be %q or %q)", opts.Scope, MigrateScopeAll, MigrateScopeConfig)
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	nowUS := nowFn().UTC().UnixMicro()
	tables := selectMigrateTables(scope)
	report := MigrateReport{
		Scope:       scope,
		FromDialect: opts.From.Dialect,
		From:        opts.From.String(),
		ToDialect:   opts.To.Dialect,
		To:          opts.To.String(),
		DryRun:      opts.DryRun,
		Overwrite:   opts.Overwrite,
		EscapeText:  opts.EscapeText,
		NotCopied:   excludedFrom(scope),
	}

	src, err := openReadOnly(ctx, opts.From)
	if err != nil {
		return report, fmt.Errorf("source %s: %w", opts.From, err)
	}
	defer func() { _ = src.Close() }()
	snap, err := src.snapshot(ctx)
	if err != nil {
		return report, fmt.Errorf("source %s: %w", opts.From, err)
	}
	defer func() { _ = snap.Rollback() }()
	if err := requireCurrentSchema(ctx, src, snap); err != nil {
		return report, fmt.Errorf("source %s: %w", opts.From, err)
	}
	if report.Tables, err = countSource(ctx, src, snap, tables, nowUS); err != nil {
		return report, fmt.Errorf("source %s: %w", opts.From, err)
	}
	tables, occupied, err := inspectTarget(ctx, src, snap, opts, tables, &report)
	if err != nil {
		return report, fmt.Errorf("target %s: %w", opts.To, err)
	}
	report.TargetNonEmpty = len(occupied) > 0
	filled, _, err := occupiedTables(ctx, src, snap, tables)
	if err != nil {
		return report, fmt.Errorf("source %s: %w", opts.From, err)
	}
	if len(filled) == 0 {
		return report, fmt.Errorf("source %s: %w (scope %s)", opts.From, ErrSourceEmpty, scope)
	}
	if report.TargetNonEmpty && !opts.Overwrite {
		report.Refusal = notEmpty(occupied)
	}
	// A dry run looks for every obstacle. A copy does not read all rows to find a
	// second one.
	if opts.From.Dialect == DialectSQLite && opts.To.Dialect == DialectPostgres && (opts.DryRun || report.Refusal == nil) {
		opts.progress("checking the text of every source row")
		if report.Unstorable, report.UnstorableRows, err = unstorableRows(ctx, src, snap, tables, nowUS); err != nil {
			return report, fmt.Errorf("source %s: %w", opts.From, err)
		}
		if report.UnstorableRows > 0 && !opts.EscapeText && report.Refusal == nil {
			report.Refusal = fmt.Errorf("source %s: %w: %d row(s)", opts.From, ErrUnstorableText, report.UnstorableRows)
		}
	}
	if opts.DryRun {
		return report, nil
	}
	if report.Refusal != nil {
		return report, report.Refusal
	}
	if report.UnstorableRows > 0 {
		for i := range tables {
			tables[i].escapeText = true
		}
	}
	if report.TargetNonEmpty && opts.Confirm != nil {
		if err := opts.Confirm(report); err != nil {
			return report, err
		}
	}

	dst, err := openTarget(ctx, opts.To)
	if err != nil {
		return report, fmt.Errorf("target %s: %w", opts.To, err)
	}
	defer func() { _ = dst.Close() }()
	if err := replaceTarget(ctx, src, snap, dst, tables, opts, nowUS, &report); err != nil {
		return report, err
	}
	report.Verified = true
	return report, nil
}

func notEmpty(tables []string) error {
	return fmt.Errorf("%w: non-empty table(s): %s (use --overwrite to replace)", ErrTargetNotEmpty, strings.Join(tables, ", "))
}

func excludedFrom(scope string) []MigrateExclusion {
	out := append([]MigrateExclusion(nil), notCopied...)
	if scope == MigrateScopeConfig {
		for _, t := range migrateTables {
			if !t.configScope {
				out = append(out, MigrateExclusion{What: t.name, Reason: "not configuration. Use --scope all"})
			}
		}
		out = append(out, notConfiguredQuota...)
	}
	return out
}

// querier is the read side of *sql.DB and *sql.Tx.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// openReadOnly opens an existing database without creating, migrating or
// locking it. SQLite may still add its empty -wal and -shm files beside it.
func openReadOnly(ctx context.Context, addr Address) (*Store, error) {
	driver, dsn := "pgx", addr.dsn
	if addr.Dialect == DialectSQLite {
		file, err := existingFile(addr.dsn)
		if err != nil {
			return nil, err
		}
		driver, dsn = "sqlite", (&url.URL{Scheme: "file", Path: file, RawQuery: "mode=ro"}).String()
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if addr.Dialect == DialectSQLite {
		err = pingSQLiteStartup(ctx, db)
		if err == nil {
			// Unlike SELECT 1, this reads the file.
			err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master`).Scan(new(int64))
		}
	} else {
		err = db.PingContext(ctx)
	}
	if err != nil {
		_ = db.Close()
		return nil, readOnlyError(err)
	}
	return &Store{db: db, dialect: addr.Dialect}, nil
}

// existingFile resolves name to the slash-separated path of an existing file.
func existingFile(name string) (string, error) {
	resolved, err := filepath.EvalSymlinks(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrStoreMissing
	}
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: not a file", ErrStoreUnknown)
	}
	if resolved, err = filepath.Abs(resolved); err != nil {
		return "", err
	}
	return path.Join("/", filepath.ToSlash(resolved)), nil
}

// snapshot starts a read transaction whose reads all see one state.
func (s *Store) snapshot(ctx context.Context) (*sql.Tx, error) {
	opts := &sql.TxOptions{ReadOnly: true}
	if s.dialect == DialectPostgres {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	if err := s.liftTimeLimits(ctx, tx); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

// liftTimeLimits switches off the limits that a server or role sets for tx. A
// copy is one long transaction on either side, and each side is idle while the
// other one works. PostgreSQL 17 added transaction_timeout.
func (s *Store) liftTimeLimits(ctx context.Context, tx *sql.Tx) error {
	if s.dialect != DialectPostgres {
		return nil
	}
	_, err := tx.ExecContext(ctx, `SELECT set_config(name, '0', true) FROM pg_settings WHERE name IN ('statement_timeout', 'idle_in_transaction_session_timeout', 'transaction_timeout')`)
	return err
}

func (s *Store) hasTable(ctx context.Context, q querier, name string) (bool, error) {
	query := `SELECT to_regclass(?) IS NOT NULL`
	if s.dialect == DialectSQLite {
		query = `SELECT COUNT(*) > 0 FROM sqlite_master WHERE type = 'table' AND name = ?`
	}
	var ok bool
	err := q.QueryRowContext(ctx, s.rebind(query), name).Scan(&ok)
	return ok, err
}

// schemaVersion returns the applied schema version, 0 without AIPlex schema.
func (s *Store) schemaVersion(ctx context.Context, q querier) (int64, error) {
	ok, err := s.hasTable(ctx, q, migrationTable)
	if err != nil || !ok {
		return 0, err
	}
	var v int64
	err = q.QueryRowContext(ctx, `SELECT COALESCE(MAX(version_id), 0) FROM `+migrationTable+` WHERE is_applied`).Scan(&v)
	return v, err
}

// latestSchemaVersion is the newest migration this binary carries.
func latestSchemaVersion(d Dialect) (int64, error) {
	entries, err := migrationFiles.ReadDir("migrations/" + string(d))
	if err != nil {
		return 0, err
	}
	var latest int64
	for _, e := range entries {
		n, _, _ := strings.Cut(e.Name(), "_")
		v, err := strconv.ParseInt(n, 10, 64)
		if err != nil {
			return 0, err
		}
		latest = max(latest, v)
	}
	return latest, nil
}

func requireCurrentSchema(ctx context.Context, s *Store, q querier) error {
	have, err := s.schemaVersion(ctx, q)
	if err != nil {
		return err
	}
	want, err := latestSchemaVersion(s.dialect)
	if err != nil {
		return err
	}
	switch {
	case have == want:
		return nil
	case have > want:
		return fmt.Errorf("%w: it is at %d and this aiplex knows %d. Use the aiplex binary of the release that runs on it", ErrStoreVersion, have, want)
	case have > 0:
		return fmt.Errorf("%w: it is at %d and this aiplex needs %d. Start this version of AIPlex on it once, stop it, then copy", ErrStoreVersion, have, want)
	}
	old, err := s.hasTable(ctx, q, "module_resources")
	if err != nil {
		return err
	}
	if old {
		return fmt.Errorf("%w: it predates versioned schemas. Start this version of AIPlex on it once, stop it, then copy", ErrStoreVersion)
	}
	return ErrStoreUnknown
}

func countSource(ctx context.Context, src *Store, q querier, tables []migrateTableSpec, nowUS int64) ([]MigrateTableReport, error) {
	reports := make([]MigrateTableReport, len(tables))
	for i, spec := range tables {
		rows, err := countTableRows(ctx, src, q, spec, nowUS)
		if err != nil {
			return nil, fmt.Errorf("count %s: %w", spec.name, err)
		}
		all, err := countTableRows(ctx, src, q, migrateTableSpec{name: spec.name}, 0)
		if err != nil {
			return nil, fmt.Errorf("count %s: %w", spec.name, err)
		}
		reports[i] = MigrateTableReport{Table: spec.name, SourceRows: rows, SkippedRows: all - rows}
	}
	return reports, nil
}

// inspectTarget reads the target without changing it. It records the target's
// row counts and returns the tables to copy and those of them that hold data.
// A SQLite file that does not exist yet is an empty target. One of another
// program is refused, because opening it would add AIPlex's tables.
func inspectTarget(ctx context.Context, src *Store, snap querier, opts MigrateOptions, tables []migrateTableSpec, report *MigrateReport) ([]migrateTableSpec, []string, error) {
	dst, err := openReadOnly(ctx, opts.To)
	if errors.Is(err, ErrStoreMissing) {
		return tables, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = dst.Close() }()
	view, err := dst.snapshot(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = view.Rollback() }()
	same, err := sameDatabase(ctx, src, snap, dst, view, opts)
	if err != nil {
		return nil, nil, err
	}
	if same {
		return nil, nil, ErrSameDatabase
	}
	version, err := dst.schemaVersion(ctx, view)
	if err != nil {
		return nil, nil, err
	}
	latest, err := latestSchemaVersion(dst.dialect)
	if err != nil {
		return nil, nil, err
	}
	if version > latest {
		return nil, nil, fmt.Errorf("%w: it is at %d and this aiplex knows %d. Use the aiplex binary of the release that runs on it", ErrStoreVersion, version, latest)
	}
	if version == 0 && dst.dialect == DialectSQLite {
		// Tables but none of AIPlex: the file belongs to another program.
		var all, known int
		if err := view.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(CASE WHEN name IN ('module_resources', '`+migrationTable+`') THEN 1 END) FROM sqlite_master WHERE type = 'table'`).Scan(&all, &known); err != nil {
			return nil, nil, err
		}
		if all > 0 && known == 0 {
			return nil, nil, ErrStoreUnknown
		}
	}
	if dst.dialect == DialectPostgres {
		if err := requireWritable(ctx, view, tables, version == latest); err != nil {
			return nil, nil, err
		}
	}
	if report.Scope == MigrateScopeConfig {
		own, err := ownQuotaConfiguration(ctx, snap, dst, view)
		if err != nil {
			return nil, nil, err
		}
		if own {
			i := slices.IndexFunc(tables, func(t migrateTableSpec) bool { return t.name == quotaTable })
			tables = slices.Delete(tables, i, i+1)
			report.Tables = slices.Delete(report.Tables, i, i+1)
			report.NotCopied = append(report.NotCopied, targetQuotaKept)
		}
	}
	occupied, rows, err := occupiedTables(ctx, dst, view, tables)
	for i := range rows {
		report.Tables[i].TargetExistingRows = rows[i]
	}
	return tables, occupied, err
}

func sameDatabase(ctx context.Context, src *Store, snap querier, dst *Store, view querier, opts MigrateOptions) (bool, error) {
	if src.dialect != dst.dialect {
		return false, nil
	}
	if src.dialect == DialectSQLite {
		a, err := os.Stat(opts.From.dsn)
		if err != nil {
			return false, err
		}
		b, err := os.Stat(opts.To.dsn)
		if err != nil {
			return false, err
		}
		return os.SameFile(a, b), nil
	}
	// Numbers, because the text of a timestamp depends on the session's time
	// zone and date style. The table tells schemas of one database apart.
	const identity = `SELECT (extract(epoch FROM pg_postmaster_start_time()) * 1000000)::bigint,
		(SELECT oid::bigint FROM pg_database WHERE datname = current_database()),
		COALESCE(to_regclass('module_resources')::oid::bigint, 0)`
	var a, b [3]int64
	if err := snap.QueryRowContext(ctx, identity).Scan(&a[0], &a[1], &a[2]); err != nil {
		return false, err
	}
	err := view.QueryRowContext(ctx, identity).Scan(&b[0], &b[1], &b[2])
	return a == b, err
}

// requireWritable asks a PostgreSQL target whether a copy may write to it. A
// dry run must not try. current says that no table is missing or outdated.
func requireWritable(ctx context.Context, view querier, tables []migrateTableSpec, current bool) error {
	names := tableNames(append(slices.Clone(tables), derivedFor(tables)...))
	var schema sql.NullString
	var readOnly, mayCreate bool
	var denied string
	if err := view.QueryRowContext(ctx, `SELECT current_schema(),
		pg_is_in_recovery() OR current_setting('default_transaction_read_only')::boolean,
		COALESCE(has_schema_privilege(current_schema(), 'CREATE'), false),
		(SELECT COALESCE(string_agg(name, ', '), '') FROM unnest(ARRAY['`+strings.Join(names, "', '")+`']) AS name
			WHERE NOT (has_table_privilege(to_regclass(name), 'SELECT') AND has_table_privilege(to_regclass(name), 'INSERT')
				AND has_table_privilege(to_regclass(name), 'UPDATE') AND has_table_privilege(to_regclass(name), 'DELETE')))`).
		Scan(&schema, &readOnly, &mayCreate, &denied); err != nil {
		return err
	}
	switch {
	case !schema.Valid:
		return fmt.Errorf("%w: its search_path names no schema that exists and that this role may use", ErrTargetNotWritable)
	case readOnly:
		return fmt.Errorf("%w: it accepts only reads", ErrTargetNotWritable)
	case !current && !mayCreate:
		return fmt.Errorf("%w: this role may not create tables in schema %s", ErrTargetNotWritable, schema.String)
	case denied != "":
		return fmt.Errorf("%w: this role may not read, insert, update and delete rows of %s", ErrTargetNotWritable, denied)
	}
	return nil
}

// openTarget creates the target if needed and brings it to the current schema.
func openTarget(ctx context.Context, addr Address) (*Store, error) {
	dsn := addr.dsn
	if addr.Dialect == DialectSQLite {
		name, err := sqliteMigrationFilename(dsn)
		if err != nil {
			return nil, err
		}
		// The copy holds everything the source holds. SQLite would create it
		// readable by every local user.
		f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			err = f.Close()
		}
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		dsn = name
	}
	s, err := Open(ctx, addr.Dialect, dsn)
	return s, busyError(err)
}

// replaceTarget copies the snapshot into dst and proves the result before it
// commits. Any error leaves dst as it was.
func replaceTarget(ctx context.Context, src *Store, snap *sql.Tx, dst *Store, tables []migrateTableSpec, opts MigrateOptions, nowUS int64, report *MigrateReport) error {
	tx, err := dst.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("target %s: %w", report.To, busyError(err))
	}
	defer func() { _ = tx.Rollback() }()
	if err := dst.liftTimeLimits(ctx, tx); err != nil {
		return fmt.Errorf("target %s: %w", report.To, err)
	}
	derived := derivedFor(tables)
	if err := lockTables(ctx, dst, tx, append(slices.Clone(tables), derived...)); err != nil {
		return fmt.Errorf("target %s: %w", report.To, busyError(err))
	}
	// Nothing can write to these tables now, so this answer stays true.
	occupied, _, err := occupiedTables(ctx, dst, tx, tables)
	if err != nil {
		return fmt.Errorf("target %s: %w", report.To, err)
	}
	if len(occupied) > 0 {
		if !opts.Overwrite {
			return notEmpty(occupied)
		}
		if err := clearTargetTablesTx(ctx, tx, tables); err != nil {
			return err
		}
	}

	for i, spec := range tables {
		opts.progress("%s: copying %d row(s)", spec.name, report.Tables[i].SourceRows)
		n, digest, err := copyTableToTx(ctx, src, snap, dst, tx, spec, nowUS)
		if err != nil {
			return fmt.Errorf("copy %s: %w", spec.name, err)
		}
		report.Tables[i].CopiedRows, report.Tables[i].Digest = n, digest
		if err := sameContent(ctx, dst, tx, spec, n, digest); err != nil {
			return fmt.Errorf("verify %s: %w", spec.name, err)
		}
		report.Tables[i].Verified = true
	}
	for _, spec := range derived {
		opts.progress("%s: comparing with the source", spec.name)
		n, digest, err := readTable(ctx, src, snap, spec, nowUS, nil)
		if err != nil {
			return fmt.Errorf("read source %s: %w", spec.name, err)
		}
		if err := sameContent(ctx, dst, tx, spec, n, digest); err != nil {
			return fmt.Errorf("verify %s: %w", spec.name, err)
		}
		report.DerivedTables = append(report.DerivedTables, MigrateTableReport{Table: spec.name, SourceRows: n, CopiedRows: n, Digest: digest, Verified: true})
	}

	opts.progress("reading the source again to see whether it changed")
	if err := unchangedSource(ctx, src, snap, tables, nowUS, report); err != nil {
		return fmt.Errorf("source %s: %w", report.From, err)
	}
	// The target was idle meanwhile. If that ended its session, this fails, and
	// it is certain that nothing was committed. After a failed commit it is not.
	if _, err := tx.ExecContext(ctx, `SELECT 1`); err != nil {
		return fmt.Errorf("target %s: %w", report.To, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("target %s: %w: %w", report.To, ErrCommitUnconfirmed, err)
	}
	return nil
}

// unchangedSource ends the snapshot and compares a fresh one with it. It
// notices every change committed while the copy ran. It cannot notice a
// server that is running but wrote nothing, or one that writes afterwards.
func unchangedSource(ctx context.Context, src *Store, snap *sql.Tx, tables []migrateTableSpec, nowUS int64, report *MigrateReport) error {
	if err := snap.Rollback(); err != nil {
		return err
	}
	again, err := src.snapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = again.Rollback() }()
	for i, spec := range tables {
		n, digest, err := readTable(ctx, src, again, spec, nowUS, nil)
		if err != nil {
			return fmt.Errorf("read %s again: %w", spec.name, err)
		}
		if n != report.Tables[i].CopiedRows || digest != report.Tables[i].Digest {
			return fmt.Errorf("%w: %s", ErrSourceChanged, spec.name)
		}
	}
	return nil
}

// sameContent fails unless the target table holds exactly the copied rows.
func sameContent(ctx context.Context, dst *Store, tx querier, spec migrateTableSpec, rows int64, digest string) error {
	n, got, err := readTable(ctx, dst, tx, spec.inTarget(), 0, nil)
	if err != nil {
		return err
	}
	if n != rows || got != digest {
		return fmt.Errorf("target holds %d rows (digest %s), source %d (digest %s)", n, got, rows, digest)
	}
	return nil
}

// lockTables keeps other sessions from writing to the target until the copy
// commits. A SQLite write transaction already does that for the whole file.
func lockTables(ctx context.Context, dst *Store, tx *sql.Tx, tables []migrateTableSpec) error {
	if dst.dialect != DialectPostgres {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '10s'`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `LOCK TABLE `+strings.Join(tableNames(tables), ", ")+` IN SHARE ROW EXCLUSIVE MODE`)
	return err
}

func tableNames(tables []migrateTableSpec) []string {
	names := make([]string, len(tables))
	for i, t := range tables {
		names[i] = t.name
	}
	return names
}

func derivedFor(tables []migrateTableSpec) []migrateTableSpec {
	for _, t := range tables {
		if t.name == "usage_ledger_records" {
			return derivedUsageTables
		}
	}
	return nil
}

func selectMigrateTables(scope string) []migrateTableSpec {
	out := make([]migrateTableSpec, 0, len(migrateTables))
	for _, t := range migrateTables {
		if scope == MigrateScopeAll {
			t.configRows = ""
		} else if !t.configScope {
			continue
		}
		out = append(out, t)
	}
	return out
}

// occupiedTables returns the tables that hold data, and every row count.
// Tables an older schema does not have yet count as empty.
func occupiedTables(ctx context.Context, s *Store, q querier, tables []migrateTableSpec) ([]string, []int64, error) {
	counts := make([]int64, len(tables))
	var occupied []string
	for i, spec := range tables {
		ok, err := s.hasTable(ctx, q, spec.name)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		if counts[i], err = countTableRows(ctx, s, q, spec.inTarget(), 0); err != nil {
			return nil, nil, fmt.Errorf("count %s: %w", spec.name, err)
		}
		filled := counts[i] > 0
		if spec.upsertHead {
			// Every migrated database has one head row at generation zero.
			var generation int64
			if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(generation), 0) FROM configuration_head`).Scan(&generation); err != nil {
				return nil, nil, err
			}
			filled = generation > 0 || counts[i] > 1
		}
		if filled {
			occupied = append(occupied, spec.name)
		}
	}
	return occupied, counts, nil
}

func countTableRows(ctx context.Context, s *Store, q querier, spec migrateTableSpec, nowUS int64) (int64, error) {
	rows, args := spec.rows(nowUS)
	var count int64
	err := q.QueryRowContext(ctx, s.rebind("SELECT COUNT(*)"+rows), args...).Scan(&count)
	return count, err
}

func clearTargetTablesTx(ctx context.Context, tx *sql.Tx, tables []migrateTableSpec) error {
	// Clear in reverse order so usage_feedback / usage_ledger children clear before parents.
	for i := len(tables) - 1; i >= 0; i-- {
		name := tables[i].name
		if name == "usage_ledger_records" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM usage_ledger_tags`); err != nil {
				return fmt.Errorf("clear target usage_ledger_tags: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM usage_ledger_budgets`); err != nil {
				return fmt.Errorf("clear target usage_ledger_budgets: %w", err)
			}
		}
		rows, _ := tables[i].inTarget().rows(0)
		if _, err := tx.ExecContext(ctx, "DELETE"+rows); err != nil {
			return fmt.Errorf("clear target %s: %w", name, err)
		}
	}
	return nil
}

func columnNames(cols []migrateCol) string {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.name
	}
	return strings.Join(names, ", ")
}

func buildInsertSQL(spec migrateTableSpec) string {
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(spec.cols)), ", ")
	q := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", spec.name, columnNames(spec.cols), marks)
	if spec.upsertHead {
		q += " ON CONFLICT (id) DO UPDATE SET generation = EXCLUDED.generation"
	}
	return q
}

func copyTableToTx(ctx context.Context, src *Store, snap querier, dst *Store, tx *sql.Tx, spec migrateTableSpec, nowUS int64) (int64, string, error) {
	stmt, err := tx.PrepareContext(ctx, dst.rebind(buildInsertSQL(spec)))
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = stmt.Close() }()

	var written int64
	n, digest, err := readTable(ctx, src, snap, spec, nowUS, func(vals []any) error {
		if _, err := stmt.ExecContext(ctx, vals...); err != nil {
			return err
		}
		if written++; written == statisticsAfterRows {
			return updateStatistics(ctx, dst, tx, spec)
		}
		return nil
	})
	if err != nil {
		return 0, "", err
	}
	return n, digest, updateStatistics(ctx, dst, tx, spec)
}

// statisticsAfterRows is when a copy first has PostgreSQL look at the rows.
// Until then it plans with an empty table or the replaced data in mind, and a
// lookup by key, such as the one behind every foreign key, may read all rows
// of the tenant. 1,000 rows keep that part of the copy well under a second.
const statisticsAfterRows = 1000

// updateStatistics has PostgreSQL sample the copied rows, so that this copy
// and the first AIPlex process on the target do not plan with stale statistics.
func updateStatistics(ctx context.Context, dst *Store, tx *sql.Tx, spec migrateTableSpec) error {
	if dst.dialect != DialectPostgres {
		return nil
	}
	names := []string{spec.name}
	for _, d := range derivedFor([]migrateTableSpec{spec}) {
		names = append(names, d.name)
	}
	_, err := tx.ExecContext(ctx, "ANALYZE "+strings.Join(names, ", "))
	return err
}

// readTable passes the values of every row a copy of spec reads to use, which
// may be nil, and returns the number of rows and their digest.
func readTable(ctx context.Context, s *Store, q querier, spec migrateTableSpec, nowUS int64, use func(vals []any) error) (int64, string, error) {
	from, args := spec.rows(nowUS)
	rows, err := q.QueryContext(ctx, s.rebind("SELECT "+columnNames(spec.cols)+from+" ORDER BY "+spec.orderBy), args...)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = rows.Close() }()

	var acc [32]byte
	var count int64
	scanDest, vals := makeScanBuffers(spec.cols)
	for rows.Next() {
		if err := rows.Scan(scanDest...); err != nil {
			return 0, "", err
		}
		extractScanValues(spec, scanDest, vals)
		addRowDigest(&acc, spec.cols, vals)
		if use != nil {
			if err := use(vals); err != nil {
				return 0, "", err
			}
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return 0, "", err
	}
	return count, hex.EncodeToString(acc[:]), nil
}

func makeScanBuffers(cols []migrateCol) ([]any, []any) {
	scanDest := make([]any, len(cols))
	vals := make([]any, len(cols))
	for i, c := range cols {
		if c.isInt {
			var v int64
			scanDest[i] = &v
		} else {
			var v string
			scanDest[i] = &v
		}
	}
	return scanDest, vals
}

func extractScanValues(spec migrateTableSpec, scanDest, vals []any) {
	for i, c := range spec.cols {
		switch v := scanDest[i].(type) {
		case *int64:
			vals[i] = *v
		case *string:
			vals[i] = *v
			if spec.escapeText {
				vals[i] = escapeText(*v, c.isJSON())
			}
		}
	}
}

// addRowDigest hashes one row deterministically and adds the 256-bit digest
// modulo 2^256 into acc so verification is independent of SQL locale collation
// order across SQLite and PostgreSQL while remaining duplicate-sensitive.
func addRowDigest(acc *[32]byte, cols []migrateCol, vals []any) {
	h := sha256.New()
	var buf [8]byte
	for i, c := range cols {
		if c.isInt {
			binary.BigEndian.PutUint64(buf[:], uint64(vals[i].(int64)))
			_, _ = h.Write(buf[:])
		} else {
			s := vals[i].(string)
			binary.BigEndian.PutUint64(buf[:], uint64(len(s)))
			_, _ = h.Write(buf[:])
			_, _ = h.Write([]byte(s))
		}
	}
	sum := h.Sum(nil)
	var carry uint16
	for i := 0; i < 32; i++ {
		v := uint16(acc[i]) + uint16(sum[i]) + carry
		acc[i] = byte(v)
		carry = v >> 8
	}
}
