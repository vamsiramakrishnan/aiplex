package sqlstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

const (
	// MigrateScopeAll copies configuration, quota state, usage ledger, audit
	// chain, execution runs, and unexpired replay nonces.
	MigrateScopeAll = "all"
	// MigrateScopeConfig copies only declarative configuration tables
	// (module_resources, configuration_revisions, configuration_head, and
	// legacy_entities).
	MigrateScopeConfig = "config"

	excludedPendingStateKind = "identity-oauth-pending-state"
)

// ErrTargetNotEmpty is returned when MigrateStore targets a database that
// already holds data and Overwrite is false.
var ErrTargetNotEmpty = errors.New("target database is not empty")

// MigrateOptions configures a direct SQLite <-> PostgreSQL store migration.
type MigrateOptions struct {
	FromDialect Dialect
	FromDSN     string
	ToDialect   Dialect
	ToDSN       string
	Scope       string
	DryRun      bool
	Overwrite   bool
	Now         func() time.Time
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
}

type migrateCol struct {
	name  string
	isInt bool
}

type migrateTableSpec struct {
	name        string
	configScope bool
	cols        []migrateCol
	orderBy     string
	whereSQL    string
	skipSQL     string
	usesNowUS   bool
	upsertHead  bool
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
		skipSQL:  "kind = '" + excludedPendingStateKind + "'",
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
		name: "quota_records",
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
		skipSQL:   "expires_at_us <= ?",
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

// ParseDatabaseURI parses a SQLite path/URI or PostgreSQL connection URI into
// its dialect and sqlstore DSN. Unknown URI schemes fail closed.
func ParseDatabaseURI(raw string) (Dialect, string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", "", fmt.Errorf("database URI or path is required")
	}
	lower := strings.ToLower(v)
	switch {
	case strings.HasPrefix(lower, "postgres://"), strings.HasPrefix(lower, "postgresql://"):
		return DialectPostgres, v, nil
	case strings.HasPrefix(lower, "sqlite://"):
		rest := v[len("sqlite://"):]
		if rest == "" {
			return "", "", fmt.Errorf("sqlite URI requires a file path")
		}
		return DialectSQLite, rest, nil
	case strings.HasPrefix(lower, "sqlite:"):
		rest := v[len("sqlite:"):]
		if rest == "" {
			return "", "", fmt.Errorf("sqlite URI requires a file path")
		}
		return DialectSQLite, rest, nil
	case strings.Contains(v, "://"):
		scheme, _, _ := strings.Cut(v, "://")
		return "", "", fmt.Errorf("unsupported database URI scheme %q (use sqlite:// or postgres://)", scheme)
	default:
		return DialectSQLite, v, nil
	}
}

// RedactDSN removes passwords and query-string credentials from a DSN so it is
// safe to emit in logs, reports, and error messages.
func RedactDSN(dialect Dialect, dsn string) string {
	v := strings.TrimSpace(dsn)
	if v == "" {
		return ""
	}
	if dialect == DialectPostgres || strings.Contains(v, "://") {
		if u, err := url.Parse(v); err == nil && u.Scheme != "" {
			if u.User != nil {
				user := u.User.Username()
				if _, hasPass := u.User.Password(); hasPass {
					u.User = url.UserPassword(user, "REDACTED")
				}
			}
			q := u.Query()
			for key := range q {
				lk := strings.ToLower(key)
				if strings.Contains(lk, "pass") || strings.Contains(lk, "secret") || strings.Contains(lk, "token") {
					q.Set(key, "REDACTED")
				}
			}
			u.RawQuery = q.Encode()
			return u.String()
		}
		return redactKeywordDSN(v)
	}
	return v
}

func redactKeywordDSN(dsn string) string {
	parts := strings.Fields(dsn)
	for i, part := range parts {
		k, _, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		lk := strings.ToLower(k)
		if lk == "password" || strings.Contains(lk, "secret") || strings.Contains(lk, "token") {
			parts[i] = k + "=REDACTED"
		}
	}
	return strings.Join(parts, " ")
}

func sameDatabaseTarget(d1 Dialect, dsn1 string, d2 Dialect, dsn2 string) bool {
	if d1 != d2 {
		return false
	}
	if d1 == DialectSQLite {
		p1, err1 := filepath.Abs(strings.TrimPrefix(strings.TrimPrefix(dsn1, "file:"), "//"))
		p2, err2 := filepath.Abs(strings.TrimPrefix(strings.TrimPrefix(dsn2, "file:"), "//"))
		if err1 == nil && err2 == nil {
			return p1 == p2
		}
	}
	return strings.TrimSpace(dsn1) == strings.TrimSpace(dsn2)
}

// MigrateStore copies persisted AIPlex state directly between SQLite and
// PostgreSQL databases while enforcing schema parity, excluding ephemeral PKCE
// pending states and expired nonces, preserving revisions/tombstones and audit
// hash chains, and verifying post-copy row counts and content digests.
func MigrateStore(ctx context.Context, opts MigrateOptions) (MigrateReport, error) {
	scope := strings.ToLower(strings.TrimSpace(opts.Scope))
	if scope == "" {
		scope = MigrateScopeAll
	}
	if scope != MigrateScopeAll && scope != MigrateScopeConfig {
		return MigrateReport{}, fmt.Errorf("invalid migration scope %q (must be %q or %q)", opts.Scope, MigrateScopeAll, MigrateScopeConfig)
	}
	if opts.FromDialect == "" || opts.ToDialect == "" {
		return MigrateReport{}, fmt.Errorf("both source and target SQL dialects are required")
	}
	if sameDatabaseTarget(opts.FromDialect, opts.FromDSN, opts.ToDialect, opts.ToDSN) {
		return MigrateReport{}, fmt.Errorf("source and target databases must be different")
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	nowUS := nowFn().UTC().UnixMicro()

	report := MigrateReport{
		Scope:       scope,
		FromDialect: opts.FromDialect,
		From:        RedactDSN(opts.FromDialect, opts.FromDSN),
		ToDialect:   opts.ToDialect,
		To:          RedactDSN(opts.ToDialect, opts.ToDSN),
		DryRun:      opts.DryRun,
		Overwrite:   opts.Overwrite,
	}

	src, err := Open(ctx, opts.FromDialect, opts.FromDSN)
	if err != nil {
		return report, fmt.Errorf("open source (%s): %w", report.From, sanitizeStoreErr(err, opts.FromDSN, report.From))
	}
	defer func() { _ = src.Close() }()

	dst, err := Open(ctx, opts.ToDialect, opts.ToDSN)
	if err != nil {
		return report, fmt.Errorf("open target (%s): %w", report.To, sanitizeStoreErr(err, opts.ToDSN, report.To))
	}
	defer func() { _ = dst.Close() }()

	selected := selectMigrateTables(scope)
	nonEmptyTables, tableReports, err := inspectMigrationPlan(ctx, src, dst, selected, nowUS)
	if err != nil {
		return report, err
	}
	report.Tables = tableReports
	report.TargetNonEmpty = len(nonEmptyTables) > 0

	if opts.DryRun {
		return report, nil
	}
	if report.TargetNonEmpty && !opts.Overwrite {
		return report, fmt.Errorf("%w: non-empty table(s): %s (use --overwrite to replace)", ErrTargetNotEmpty, strings.Join(nonEmptyTables, ", "))
	}

	digests, copiedCounts, err := executeMigrationTx(ctx, src, dst, selected, opts.Overwrite, nowUS)
	if err != nil {
		return report, err
	}
	for i := range report.Tables {
		report.Tables[i].CopiedRows = copiedCounts[i]
		report.Tables[i].Digest = digests[i]
	}

	if err := verifyMigrationTarget(ctx, src, dst, selected, &report, nowUS); err != nil {
		return report, err
	}
	report.Verified = true
	return report, nil
}

func sanitizeStoreErr(err error, rawDSN, redacted string) error {
	if err == nil || rawDSN == "" || rawDSN == redacted {
		return err
	}
	msg := err.Error()
	if !strings.Contains(msg, rawDSN) {
		return err
	}
	return errors.New(strings.ReplaceAll(msg, rawDSN, redacted))
}

func selectMigrateTables(scope string) []migrateTableSpec {
	out := make([]migrateTableSpec, 0, len(migrateTables))
	for _, t := range migrateTables {
		if scope == MigrateScopeConfig && !t.configScope {
			continue
		}
		out = append(out, t)
	}
	return out
}

func inspectMigrationPlan(ctx context.Context, src, dst *Store, tables []migrateTableSpec, nowUS int64) ([]string, []MigrateTableReport, error) {
	reports := make([]MigrateTableReport, 0, len(tables))
	var nonEmpty []string
	for _, spec := range tables {
		srcCount, err := countTableRows(ctx, src, spec.name, spec.whereSQL, spec.usesNowUS, nowUS)
		if err != nil {
			return nil, nil, fmt.Errorf("count source %s: %w", spec.name, err)
		}
		var skipped int64
		if spec.skipSQL != "" {
			skipped, err = countTableRows(ctx, src, spec.name, spec.skipSQL, spec.usesNowUS, nowUS)
			if err != nil {
				return nil, nil, fmt.Errorf("count skipped source %s: %w", spec.name, err)
			}
		}
		dstOccupied, dstCount, err := inspectTargetOccupancy(ctx, dst, spec)
		if err != nil {
			return nil, nil, fmt.Errorf("inspect target %s: %w", spec.name, err)
		}
		if dstOccupied {
			nonEmpty = append(nonEmpty, spec.name)
		}
		reports = append(reports, MigrateTableReport{
			Table:              spec.name,
			SourceRows:         srcCount,
			SkippedRows:        skipped,
			TargetExistingRows: dstCount,
		})
	}
	return nonEmpty, reports, nil
}

func inspectTargetOccupancy(ctx context.Context, dst *Store, spec migrateTableSpec) (bool, int64, error) {
	if spec.upsertHead {
		var gen int64
		err := dst.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(generation), 0) FROM configuration_head`).Scan(&gen)
		if err != nil {
			return false, 0, err
		}
		var rows int64
		if err := dst.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM configuration_head`).Scan(&rows); err != nil {
			return false, 0, err
		}
		return gen > 0 || rows > 1, rows, nil
	}
	cnt, err := countTableRows(ctx, dst, spec.name, "", false, 0)
	return cnt > 0, cnt, err
}

func countTableRows(ctx context.Context, s *Store, table, whereSQL string, usesNow bool, nowUS int64) (int64, error) {
	q := "SELECT COUNT(*) FROM " + table
	var args []any
	if whereSQL != "" {
		q += " WHERE " + whereSQL
		if usesNow {
			args = append(args, nowUS)
		}
	}
	var count int64
	if err := s.db.QueryRowContext(ctx, s.rebind(q), args...).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

func executeMigrationTx(ctx context.Context, src, dst *Store, tables []migrateTableSpec, overwrite bool, nowUS int64) ([]string, []int64, error) {
	tx, err := dst.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("begin target migration transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if overwrite {
		if err := clearTargetTablesTx(ctx, tx, tables); err != nil {
			return nil, nil, err
		}
	}

	digests := make([]string, len(tables))
	counts := make([]int64, len(tables))
	for i, spec := range tables {
		n, digest, err := copyTableToTx(ctx, src, dst, tx, spec, nowUS)
		if err != nil {
			return nil, nil, fmt.Errorf("migrate table %s: %w", spec.name, err)
		}
		counts[i] = n
		digests[i] = digest
	}

	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("commit target migration transaction: %w", err)
	}
	return digests, counts, nil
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
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+name); err != nil {
			return fmt.Errorf("clear target %s: %w", name, err)
		}
	}
	return nil
}

func buildSelectSQL(spec migrateTableSpec) string {
	cols := make([]string, len(spec.cols))
	for i, c := range spec.cols {
		cols[i] = c.name
	}
	q := "SELECT " + strings.Join(cols, ", ") + " FROM " + spec.name
	if spec.whereSQL != "" {
		q += " WHERE " + spec.whereSQL
	}
	if spec.orderBy != "" {
		q += " ORDER BY " + spec.orderBy
	}
	return q
}

func buildInsertSQL(spec migrateTableSpec) string {
	cols := make([]string, len(spec.cols))
	marks := make([]string, len(spec.cols))
	for i, c := range spec.cols {
		cols[i] = c.name
		marks[i] = "?"
	}
	q := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", spec.name, strings.Join(cols, ", "), strings.Join(marks, ", "))
	if spec.upsertHead {
		q += " ON CONFLICT (id) DO UPDATE SET generation = EXCLUDED.generation"
	}
	return q
}

func copyTableToTx(ctx context.Context, src, dst *Store, tx *sql.Tx, spec migrateTableSpec, nowUS int64) (int64, string, error) {
	selectQ := src.rebind(buildSelectSQL(spec))
	var selectArgs []any
	if spec.usesNowUS {
		selectArgs = append(selectArgs, nowUS)
	}
	rows, err := src.db.QueryContext(ctx, selectQ, selectArgs...)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = rows.Close() }()

	insertQ := dst.rebind(buildInsertSQL(spec))
	stmt, err := tx.PrepareContext(ctx, insertQ)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = stmt.Close() }()

	var acc [32]byte
	var copied int64
	scanDest, vals := makeScanBuffers(spec.cols)
	for rows.Next() {
		if err := rows.Scan(scanDest...); err != nil {
			return 0, "", err
		}
		extractScanValues(spec.cols, scanDest, vals)
		addRowDigest(&acc, spec.cols, vals)
		if _, err := stmt.ExecContext(ctx, vals...); err != nil {
			return 0, "", err
		}
		copied++
	}
	if err := rows.Err(); err != nil {
		return 0, "", err
	}
	return copied, hex.EncodeToString(acc[:]), nil
}

func verifyMigrationTarget(ctx context.Context, src, dst *Store, tables []migrateTableSpec, report *MigrateReport, nowUS int64) error {
	hasUsageLedger := false
	for i, spec := range tables {
		if spec.name == "usage_ledger_records" {
			hasUsageLedger = true
		}
		gotCount, gotDigest, err := digestTable(ctx, dst, spec, false, nowUS)
		if err != nil {
			return fmt.Errorf("verify target %s: %w", spec.name, err)
		}
		if gotCount != report.Tables[i].CopiedRows {
			return fmt.Errorf("verification mismatch on %s: copied %d rows, target has %d", spec.name, report.Tables[i].CopiedRows, gotCount)
		}
		if gotDigest != report.Tables[i].Digest {
			return fmt.Errorf("verification digest mismatch on %s: source=%s target=%s", spec.name, report.Tables[i].Digest, gotDigest)
		}
		report.Tables[i].Verified = true
	}

	if hasUsageLedger {
		for _, derived := range derivedUsageTables {
			srcCount, srcDigest, err := digestTable(ctx, src, derived, false, 0)
			if err != nil {
				return fmt.Errorf("verify source %s: %w", derived.name, err)
			}
			dstCount, dstDigest, err := digestTable(ctx, dst, derived, false, 0)
			if err != nil {
				return fmt.Errorf("verify target %s: %w", derived.name, err)
			}
			if srcCount != dstCount || srcDigest != dstDigest {
				return fmt.Errorf("derived table %s mismatch after migration: source=(%d,%s) target=(%d,%s)", derived.name, srcCount, srcDigest, dstCount, dstDigest)
			}
			report.DerivedTables = append(report.DerivedTables, MigrateTableReport{
				Table:      derived.name,
				SourceRows: srcCount,
				CopiedRows: dstCount,
				Digest:     dstDigest,
				Verified:   true,
			})
		}
	}
	return nil
}

func digestTable(ctx context.Context, s *Store, spec migrateTableSpec, applyWhere bool, nowUS int64) (int64, string, error) {
	querySpec := spec
	if !applyWhere {
		querySpec.whereSQL = ""
		querySpec.usesNowUS = false
	}
	q := s.rebind(buildSelectSQL(querySpec))
	var args []any
	if querySpec.usesNowUS {
		args = append(args, nowUS)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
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
		extractScanValues(spec.cols, scanDest, vals)
		addRowDigest(&acc, spec.cols, vals)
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

func extractScanValues(cols []migrateCol, scanDest, vals []any) {
	for i, c := range cols {
		if c.isInt {
			vals[i] = *(scanDest[i].(*int64))
		} else {
			vals[i] = *(scanDest[i].(*string))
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
