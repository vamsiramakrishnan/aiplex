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

// statementKey names a statement by the pool it was prepared on as well as its
// text, so a reader's statement never runs on the writer or the reverse.
type statementKey struct {
	db    *sql.DB
	query string
}

// statementCache keeps one prepared statement per pool and SQL text, for the
// queries every model call runs. SQLite parses the text on every unprepared call.
// database/sql prepares a statement again on a new connection by itself.
//
// Only constant SQL may go in: text with values in it, or with a variable
// number of placeholders, stays unprepared.
type statementCache struct {
	mu     sync.RWMutex
	bySQL  map[statementKey]*sql.Stmt
	closed bool
}

func (c *statementCache) lookup(key statementKey) (stmt *sql.Stmt, prepare bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	stmt = c.bySQL[key]
	return stmt, stmt == nil && !c.closed && len(c.bySQL) < maxCachedStatements
}

// get returns the statement for query, or nil when the caller has to run the
// text itself; a failure to prepare then shows there and is not kept.
func (c *statementCache) get(ctx context.Context, db *sql.DB, query string) *sql.Stmt {
	key := statementKey{db, query}
	stmt, prepare := c.lookup(key)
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
	if kept := c.bySQL[key]; kept != nil || c.closed || len(c.bySQL) >= maxCachedStatements {
		_ = stmt.Close() // another caller was first, or there is no room
		return kept
	}
	if c.bySQL == nil {
		c.bySQL = make(map[statementKey]*sql.Stmt)
	}
	c.bySQL[key] = stmt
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

// statement returns the writer's cached statement for a constant query, or nil
// to run the text. PostgreSQL always runs the text: pgx caches statements itself, in
// the mode the DSN chooses, which a pooler may depend on.
//
// It takes a connection, so call it before beginning a transaction: SQLite
// writes on only the one the transaction would hold.
func (s *Store) statement(ctx context.Context, query string) *sql.Stmt {
	return s.statementOn(ctx, s.db, query)
}

// statementOn is statement for one of the store's pools.
func (s *Store) statementOn(ctx context.Context, db *sql.DB, query string) *sql.Stmt {
	if s.dialect != DialectSQLite {
		return nil
	}
	return s.statements.get(ctx, db, query)
}

// preparedDB is the database as the generated read queries see it: queries run
// on the read pool, through the statement cache. Use it only for plain
// autocommit reads. Anything else goes to the writer.
type preparedDB struct{ s *Store }

func (p preparedDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	db := p.s.reads()
	if stmt := p.s.statementOn(ctx, db, query); stmt != nil {
		return stmt.QueryContext(ctx, args...)
	}
	return db.QueryContext(ctx, query, args...)
}

func (p preparedDB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	db := p.s.reads()
	if stmt := p.s.statementOn(ctx, db, query); stmt != nil {
		return stmt.QueryRowContext(ctx, args...)
	}
	return db.QueryRowContext(ctx, query, args...)
}

func (p preparedDB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return p.s.db.ExecContext(ctx, query, args...)
}

func (p preparedDB) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	return p.s.db.PrepareContext(ctx, query)
}
