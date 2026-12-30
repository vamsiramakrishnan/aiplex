package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"sync"
)

// maxCachedStatements bounds the statement cache. Its keys are constant SQL
// texts of this package, far fewer than this; a statement past the bound runs
// unprepared.
const maxCachedStatements = 64

// statementCache keeps one prepared statement per SQL text, for the queries
// every model call runs. SQLite parses the text on every unprepared call.
// database/sql prepares a statement again on a new connection by itself.
//
// Only constant SQL may go in: text with values in it, or with a variable
// number of placeholders, stays unprepared.
type statementCache struct {
	mu     sync.RWMutex
	bySQL  map[string]*sql.Stmt
	closed bool
}

func (c *statementCache) lookup(query string) (stmt *sql.Stmt, prepare bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	stmt = c.bySQL[query]
	return stmt, stmt == nil && !c.closed && len(c.bySQL) < maxCachedStatements
}

// get returns the statement for query, or nil when the caller has to run the
// text itself; a failure to prepare then shows there and is not kept.
func (c *statementCache) get(ctx context.Context, db *sql.DB, query string) *sql.Stmt {
	stmt, prepare := c.lookup(query)
	if !prepare {
		return stmt
	}
	// Not under the lock: preparing waits for a connection, and SQLite has one.
	stmt, err := db.PrepareContext(ctx, query)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if kept := c.bySQL[query]; kept != nil || c.closed || len(c.bySQL) >= maxCachedStatements {
		_ = stmt.Close() // another caller was first, or there is no room
		return kept
	}
	if c.bySQL == nil {
		c.bySQL = make(map[string]*sql.Stmt)
	}
	c.bySQL[query] = stmt
	return stmt
}

func (c *statementCache) close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	var errs []error
	for _, stmt := range c.bySQL {
		errs = append(errs, stmt.Close())
	}
	c.bySQL = nil
	return errors.Join(errs...)
}

// statement returns the cached statement for a constant query, or nil to run
// the text. PostgreSQL always runs the text: pgx caches statements itself, in
// the mode the DSN chooses, which a pooler may depend on.
//
// It takes a connection, so call it before beginning a transaction: SQLite has
// only the one the transaction would hold.
func (s *Store) statement(ctx context.Context, query string) *sql.Stmt {
	if s.dialect != DialectSQLite {
		return nil
	}
	return s.statements.get(ctx, s.db, query)
}

// preparedDB is the database as the generated queries see it, with their reads
// going through the statement cache.
type preparedDB struct{ s *Store }

func (p preparedDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if stmt := p.s.statement(ctx, query); stmt != nil {
		return stmt.QueryContext(ctx, args...)
	}
	return p.s.db.QueryContext(ctx, query, args...)
}

func (p preparedDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if stmt := p.s.statement(ctx, query); stmt != nil {
		return stmt.QueryRowContext(ctx, args...)
	}
	return p.s.db.QueryRowContext(ctx, query, args...)
}

func (p preparedDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return p.s.db.ExecContext(ctx, query, args...)
}

func (p preparedDB) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return p.s.db.PrepareContext(ctx, query)
}
