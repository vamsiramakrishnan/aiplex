// Package sqlstore implements AIPlex persistence on standard SQL databases:
// embedded pure-Go SQLite (WAL mode) and PostgreSQL (Cloud SQL, AlloyDB,
// AWS RDS/Aurora, Azure Database for PostgreSQL, Neon, or self-hosted).
package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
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
	db            *sql.DB
	reader        *sql.DB // SQLite file in WAL: plain reads; else nil
	dialect       Dialect
	nonceAttempts atomic.Uint64
	quotaLanes    quotaLanes
	statements    statementCache
}

var (
	_ registry.Store                       = (*Store)(nil)
	_ registry.DelegationTraceReader       = (*Store)(nil)
	_ registry.VersionedConfigurationStore = (*Store)(nil)
)

// PoolConfig sizes the PostgreSQL connection pool of one API replica. Every
// replica opens its own pool, so MaxOpenConns × replicas (the HPA maximum, not
// the current count) must stay below the server's connection limit.
type PoolConfig struct {
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

// DefaultPoolConfig is the pool used when the deployment sets nothing.
func DefaultPoolConfig() PoolConfig {
	return PoolConfig{MaxOpenConns: 25, MaxIdleConns: 10, ConnMaxLifetime: 30 * time.Minute, ConnMaxIdleTime: 5 * time.Minute}
}

// Validate rejects pools that cannot serve requests or that keep more idle
// connections than they may open.
func (p PoolConfig) Validate() error {
	switch {
	case p.MaxOpenConns < 1:
		return fmt.Errorf("database pool: max open connections must be at least 1")
	case p.MaxIdleConns < 0 || p.MaxIdleConns > p.MaxOpenConns:
		return fmt.Errorf("database pool: max idle connections must be between 0 and max open connections")
	case p.ConnMaxLifetime < 0 || p.ConnMaxIdleTime < 0:
		return fmt.Errorf("database pool: connection lifetimes must not be negative")
	}
	return nil
}

// Option configures Open.
type Option func(*openOptions)

type openOptions struct{ pool PoolConfig }

// WithPool sets the PostgreSQL pool. SQLite always writes on one connection; a
// file database reads resources on up to four more.
func WithPool(p PoolConfig) Option { return func(o *openOptions) { o.pool = p } }

// Open connects to SQLite or PostgreSQL, configures connection pooling and
// durability settings, and applies ordered schema migrations under a startup lock.
func Open(ctx context.Context, dialect Dialect, dsn string, opts ...Option) (*Store, error) {
	options := openOptions{pool: DefaultPoolConfig()}
	for _, opt := range opts {
		if opt != nil {
			opt(&options)
		}
	}
	if dialect == DialectPostgres {
		if err := options.pool.Validate(); err != nil {
			return nil, err
		}
	}
	if dsn == "" {
		return nil, fmt.Errorf("sqlstore %s requires a non-empty DSN or path", dialect)
	}
	var driver string
	switch dialect {
	case DialectSQLite:
		driver = "sqlite"
		if namesPostgres(dsn) {
			return nil, fmt.Errorf("sqlstore sqlite needs a file path, not a PostgreSQL address")
		}
		release, err := lockSQLiteMigrations(ctx, dsn)
		if err != nil {
			return nil, fmt.Errorf("lock sqlite migrations: %w", err)
		}
		defer release()
		dsn = sqliteRuntimeDSN(dsn)
	case DialectPostgres:
		driver = "pgx"
		if cfg, err := pgconn.ParseConfig(dsn); err == nil && strings.Contains(cfg.Host, "@") && cfg.Host[0] != '/' {
			// The driver takes the rest of the password for the host, and its errors
			// name the host.
			return nil, errors.New("the PostgreSQL address has an unescaped @ in the user or password: write it as %40")
		}
	default:
		return nil, fmt.Errorf("unsupported SQL dialect %q", dialect)
	}

	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s store: %w", dialect, err)
	}
	if dialect == DialectSQLite {
		// One connection serializes writes, and all access to :memory:.
		// The pool respects waiting callers' cancellations. An extra mutex
		// would block cancelled operations until the current writer returns.
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	} else {
		db.SetMaxOpenConns(options.pool.MaxOpenConns)
		db.SetMaxIdleConns(options.pool.MaxIdleConns)
		db.SetConnMaxLifetime(options.pool.ConnMaxLifetime)
		// Return idle connections after a burst so scaled-out replicas do not
		// pin server connections they no longer use.
		db.SetConnMaxIdleTime(options.pool.ConnMaxIdleTime)
	}

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if dialect == DialectSQLite {
		err = pingSQLiteStartup(pingCtx, db)
	} else {
		err = db.PingContext(pingCtx)
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping %s store: %w", dialect, err)
	}

	s := &Store{db: db, dialect: dialect}
	if dialect == DialectSQLite {
		pragmas := []string{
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
	if err := s.openReader(ctx, dsn); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open %s read connections: %w", dialect, err)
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

// Close closes the cached statements and the underlying database pools, the
// writer's last so that it checkpoints the WAL.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	err := s.statements.close()
	if s.reader != nil {
		err = errors.Join(err, s.reader.Close())
	}
	return errors.Join(err, s.db.Close())
}

// ModuleResources returns the SQL-backed resources.Store adapter.
func (s *Store) ModuleResources() resources.Store { return &resourceAdapter{s: s} }

// QuotaStore returns the SQL-backed ACID quotaplex.Store. Every adapter of one
// Store shares its transition lanes.
func (s *Store) QuotaStore() quotaplex.Store {
	if s.dialect == DialectPostgres {
		return postgresQuota{db: s.db, lanes: &s.quotaLanes}
	}
	return sqliteQuota{db: s.db}
}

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

// How transactions on PostgreSQL get along, for every table. Their settings end
// with the transaction because a pooler can share the session.
const (
	maxTxAttempts = 12

	// keyLookups is for transactions whose statements find every row by its
	// key. PostgreSQL keeps the plan of a prepared statement, and a plan from
	// the time when the table was small reads all of it, however large it has
	// become since. This leaves only plans that look each key up in the index.
	keyLookups = `SELECT set_config('enable_seqscan', 'off', true),
		set_config('enable_hashjoin', 'off', true), set_config('enable_mergejoin', 'off', true)`

	// keyedWrite is keyLookups for a transaction that locks the rows it changes.
	// The locks of a replica that disappears inside a transaction go with the
	// idle timeout; without it they would stay until TCP notices the loss. A
	// writer that waits for them gives up before its caller does.
	keyedWrite = keyLookups + `, set_config('lock_timeout', '3s', true),
		set_config('idle_in_transaction_session_timeout', '5s', true)`
)

// txRetryBackoff is full jitter over a window that doubles from 2ms to 32ms.
// Transactions that lost to each other and start again at once lose again.
var txRetryBackoff = retry.Backoff{Base: 2 * time.Millisecond, Max: 32 * time.Millisecond}

func (s *Store) withWriteTx(ctx context.Context, serializable bool, fn func(*sql.Tx) error) error {
	opts := &sql.TxOptions{}
	if serializable && s.dialect == DialectPostgres {
		opts.Isolation = sql.LevelSerializable
	}
	for attempt := 1; ; attempt++ {
		tx, err := s.db.BeginTx(ctx, opts)
		if err != nil {
			return err
		}
		err = runWriteTx(tx, fn)
		if attempt == maxTxAttempts || s.dialect != DialectPostgres || !isRetryablePGError(err) {
			return err
		}
		if waitErr := retry.Sleep(ctx, txRetryBackoff.Delay(attempt)); waitErr != nil {
			return fmt.Errorf("%w: %w", waitErr, err)
		}
	}
}

func runWriteTx(tx *sql.Tx, fn func(*sql.Tx) error) error {
	// Release the connection even if a caller's callback panics.
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func scanErrNotFound(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
