// Package sqlstore implements AIPlex persistence on standard SQL databases:
// embedded pure-Go SQLite (WAL mode) and PostgreSQL (Cloud SQL, AlloyDB,
// AWS RDS/Aurora, Azure Database for PostgreSQL, Neon, or self-hosted).
package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"

	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Dialect names the SQL engine in use.
type Dialect string

const (
	DialectSQLite   Dialect = "sqlite"
	DialectPostgres Dialect = "postgres"
)

// Store backs all AIPlex persistence interfaces on SQLite or PostgreSQL.
type Store struct {
	db      *sql.DB
	dialect Dialect
	// sqliteMu serializes SQLite write transactions inside one process so
	// concurrent QuotaPlex/resource mutations never collide with SQLITE_BUSY.
	sqliteMu sync.Mutex
}

var (
	_ registry.Store                       = (*Store)(nil)
	_ registry.VersionedConfigurationStore = (*Store)(nil)
)

// Open connects to SQLite or PostgreSQL, configures connection pooling and
// durability settings, and runs idempotent schema migrations.
func Open(ctx context.Context, dialect Dialect, dsn string) (*Store, error) {
	if dsn == "" {
		return nil, fmt.Errorf("sqlstore %s requires a non-empty DSN or path", dialect)
	}
	var driver string
	switch dialect {
	case DialectSQLite:
		driver = "sqlite"
		if dsn != ":memory:" && !strings.HasPrefix(dsn, "file:") {
			dir := filepath.Dir(dsn)
			if dir != "" && dir != "." {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					return nil, fmt.Errorf("create sqlite directory: %w", err)
				}
			}
		}
	case DialectPostgres:
		driver = "pgx"
	default:
		return nil, fmt.Errorf("unsupported SQL dialect %q", dialect)
	}

	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s store: %w", dialect, err)
	}
	if dialect == DialectSQLite {
		// Single open connection keeps WAL + in-memory :memory: consistent across goroutines.
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	} else {
		db.SetMaxOpenConns(25)
		db.SetMaxIdleConns(10)
		db.SetConnMaxLifetime(30 * time.Minute)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping %s store: %w", dialect, err)
	}

	s := &Store{db: db, dialect: dialect}
	if dialect == DialectSQLite {
		pragmas := []string{
			"PRAGMA journal_mode = WAL;",
			"PRAGMA synchronous = NORMAL;",
			"PRAGMA busy_timeout = 5000;",
			"PRAGMA foreign_keys = ON;",
		}
		for _, p := range pragmas {
			if _, err := db.ExecContext(ctx, p); err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("configure sqlite pragma: %w", err)
			}
		}
	}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate %s schema: %w", dialect, err)
	}
	return s, nil
}

// Dialect returns the active SQL dialect.
func (s *Store) Dialect() Dialect { return s.dialect }

// Ping verifies database connectivity for /readyz.
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("sql store not initialized")
	}
	return s.db.PingContext(ctx)
}

// Close closes the underlying database pool.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// ModuleResources returns the SQL-backed resources.Store adapter.
func (s *Store) ModuleResources() resources.Store { return &resourceAdapter{s: s} }

// QuotaStore returns the SQL-backed ACID quotaplex.Store adapter.
func (s *Store) QuotaStore() quotaplex.Store { return &quotaAdapter{s: s} }

// UsageLedger returns the SQL-backed usageledger.Store (+ CostBackfiller).
func (s *Store) UsageLedger(retention time.Duration) usageledger.Store {
	if retention <= 0 {
		retention = usageledger.DefaultRetention
	}
	return &usageAdapter{s: s, retention: retention}
}

// UsageFeedback returns the SQL-backed usageledger.FeedbackStore.
func (s *Store) UsageFeedback(retention time.Duration) usageledger.FeedbackStore {
	if retention <= 0 {
		retention = usageledger.DefaultRetention
	}
	return &feedbackAdapter{s: s, retention: retention}
}

// AuditStore returns the SQL-backed persistent audit.Store.
func (s *Store) AuditStore() audit.Store { return &auditAdapter{s: s} }

// Rebind translates '?' placeholders into PostgreSQL '$1, $2, ...' placeholders.
func (s *Store) rebind(query string) string {
	return RebindForDialect(s.dialect, query)
}

// RebindForDialect converts '?' bind markers into PostgreSQL '$N' parameters
// while leaving SQLite queries unchanged.
func RebindForDialect(dialect Dialect, query string) string {
	if dialect != DialectPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	idx := 1
	inSingle := false
	for i := 0; i < len(query); i++ {
		ch := query[i]
		if ch == '\'' {
			inSingle = !inSingle
			b.WriteByte(ch)
			continue
		}
		if ch == '?' && !inSingle {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(idx))
			idx++
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func (s *Store) withWriteTx(ctx context.Context, serializable bool, fn func(*sql.Tx) error) error {
	if s.dialect == DialectSQLite {
		s.sqliteMu.Lock()
		defer s.sqliteMu.Unlock()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err := fn(tx); err != nil {
			_ = tx.Rollback()
			return err
		}
		return tx.Commit()
	}

	opts := &sql.TxOptions{}
	if serializable {
		opts.Isolation = sql.LevelSerializable
	}
	const maxAttempts = 5
	for attempt := 0; attempt < maxAttempts; attempt++ {
		tx, err := s.db.BeginTx(ctx, opts)
		if err != nil {
			return err
		}
		err = fn(tx)
		if err != nil {
			_ = tx.Rollback()
			if isRetryablePGError(err) && attempt+1 < maxAttempts {
				continue
			}
			return err
		}
		if cerr := tx.Commit(); cerr != nil {
			if isRetryablePGError(cerr) && attempt+1 < maxAttempts {
				continue
			}
			return cerr
		}
		return nil
	}
	return fmt.Errorf("sql transaction retries exhausted")
}

func isRetryablePGError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLSTATE 40001") || strings.Contains(msg, "SQLSTATE 40P01")
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "PRIMARY KEY constraint failed") ||
		strings.Contains(msg, "SQLSTATE 23505") ||
		strings.Contains(msg, "duplicate key value violates unique constraint")
}

func (s *Store) migrate(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			applied_at_ns BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS module_resources (
			tenant_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			id TEXT NOT NULL,
			revision BIGINT NOT NULL,
			deleted INTEGER NOT NULL DEFAULT 0,
			spec_json TEXT NOT NULL,
			updated_at_ns BIGINT NOT NULL,
			PRIMARY KEY (tenant_id, kind, id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_module_resources_list ON module_resources (tenant_id, kind, deleted, id)`,
		`CREATE TABLE IF NOT EXISTS quota_records (
			tenant_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			id TEXT NOT NULL,
			value_json TEXT NOT NULL,
			PRIMARY KEY (tenant_id, kind, id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_quota_records_scan ON quota_records (tenant_id, kind, id)`,
		`CREATE TABLE IF NOT EXISTS usage_ledger_records (
			tenant_id TEXT NOT NULL,
			id TEXT NOT NULL,
			started_at_ns BIGINT NOT NULL,
			expires_at_ns BIGINT NOT NULL,
			plane TEXT NOT NULL DEFAULT '',
			provider TEXT NOT NULL DEFAULT '',
			model_id TEXT NOT NULL DEFAULT '',
			tool_name TEXT NOT NULL DEFAULT '',
			access_point_id TEXT NOT NULL DEFAULT '',
			caller_kind TEXT NOT NULL DEFAULT '',
			principal_id TEXT NOT NULL DEFAULT '',
			actor_id TEXT NOT NULL DEFAULT '',
			client_id TEXT NOT NULL DEFAULT '',
			request_id TEXT NOT NULL DEFAULT '',
			client_request_id TEXT NOT NULL DEFAULT '',
			trace_id TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			error_class TEXT NOT NULL DEFAULT '',
			cost_basis TEXT NOT NULL DEFAULT '',
			harness TEXT NOT NULL DEFAULT '',
			record_json TEXT NOT NULL,
			PRIMARY KEY (tenant_id, id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_ledger_order ON usage_ledger_records (tenant_id, started_at_ns DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_ledger_req ON usage_ledger_records (tenant_id, request_id)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_ledger_trace ON usage_ledger_records (tenant_id, trace_id)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_ledger_ap ON usage_ledger_records (tenant_id, access_point_id, started_at_ns DESC)`,
		`CREATE TABLE IF NOT EXISTS usage_feedback (
			tenant_id TEXT NOT NULL,
			record_id TEXT NOT NULL,
			id TEXT NOT NULL,
			created_at_ns BIGINT NOT NULL,
			expires_at_ns BIGINT NOT NULL,
			feedback_json TEXT NOT NULL,
			PRIMARY KEY (tenant_id, record_id, id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_feedback_order ON usage_feedback (tenant_id, record_id, created_at_ns DESC, id DESC)`,
		`CREATE TABLE IF NOT EXISTS audit_events (
			tenant_id TEXT NOT NULL,
			id TEXT NOT NULL,
			timestamp_ns BIGINT NOT NULL,
			principal_id TEXT NOT NULL,
			actor_id TEXT NOT NULL DEFAULT '',
			method TEXT NOT NULL,
			path TEXT NOT NULL,
			action TEXT NOT NULL,
			resource_kind TEXT NOT NULL,
			resource_id TEXT NOT NULL DEFAULT '',
			status_code INTEGER NOT NULL,
			duration_ms BIGINT NOT NULL,
			request_id TEXT NOT NULL DEFAULT '',
			trace_id TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (tenant_id, id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_events_order ON audit_events (tenant_id, timestamp_ns DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_events_kind ON audit_events (tenant_id, resource_kind, timestamp_ns DESC)`,
		`CREATE TABLE IF NOT EXISTS legacy_entities (
			kind TEXT NOT NULL,
			id TEXT NOT NULL,
			group_key TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL,
			updated_at_ns BIGINT NOT NULL,
			PRIMARY KEY (kind, id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_legacy_entities_group ON legacy_entities (kind, group_key)`,
		`CREATE TABLE IF NOT EXISTS legacy_events (
			kind TEXT NOT NULL,
			id TEXT NOT NULL,
			scope_key TEXT NOT NULL DEFAULT '',
			secondary_key TEXT NOT NULL DEFAULT '',
			timestamp_ns BIGINT NOT NULL,
			payload_json TEXT NOT NULL,
			PRIMARY KEY (kind, id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_legacy_events_scope ON legacy_events (kind, scope_key, timestamp_ns DESC)`,
		`CREATE TABLE IF NOT EXISTS configuration_revisions (
			config_key TEXT PRIMARY KEY,
			revision BIGINT NOT NULL,
			deleted INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS configuration_head (
			id INTEGER PRIMARY KEY,
			generation BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS execution_events (
			run_id TEXT NOT NULL,
			seq BIGINT NOT NULL,
			received_at_ns BIGINT NOT NULL,
			payload_json TEXT NOT NULL,
			PRIMARY KEY (run_id, seq)
		)`,
		`CREATE TABLE IF NOT EXISTS execution_runs (
			run_id TEXT PRIMARY KEY,
			tenant_id TEXT NOT NULL DEFAULT '',
			agent_id TEXT NOT NULL DEFAULT '',
			updated_at_ns BIGINT NOT NULL,
			payload_json TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_execution_runs_tenant ON execution_runs (tenant_id, agent_id, updated_at_ns DESC)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec migration: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO configuration_head (id, generation) VALUES (1, 0) ON CONFLICT (id) DO NOTHING`)); err != nil {
		return fmt.Errorf("init configuration_head: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, s.rebind(`INSERT INTO schema_migrations (version, applied_at_ns) VALUES (1, ?) ON CONFLICT (version) DO NOTHING`), time.Now().UTC().UnixNano()); err != nil {
		return fmt.Errorf("record schema migration: %w", err)
	}
	return nil
}

func scanErrNotFound(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
