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
// durability settings, and applies ordered schema migrations under a startup lock.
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
		release, err := lockSQLiteMigrations(ctx, db)
		if err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("lock sqlite migrations: %w", err)
		}
		defer release()
		pragmas := []string{
			"PRAGMA busy_timeout = 5000;",
			"PRAGMA journal_mode = WAL;",
			"PRAGMA synchronous = NORMAL;",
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

func scanErrNotFound(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
