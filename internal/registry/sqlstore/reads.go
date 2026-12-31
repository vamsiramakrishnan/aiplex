package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// maxReadConns bounds the connections a SQLite file database keeps for reads,
// beside the one that writes.
const maxReadConns = 4

// sqliteReadDSN returns the DSN of the read connections for the writer's dsn,
// or "" when reads have to share the writer's connection: an in-memory or
// temporary database, a shared cache (its readers would be refused while a
// write runs), or a name the driver takes no options for.
//
// The caller's options are kept, except those that set the wait for a lock or
// change the database. query_only is the driver's own option, which it applies
// after every _pragma.
func sqliteReadDSN(dsn string) (string, error) {
	name, err := sqliteFilename(dsn)
	if err != nil || name == "" {
		return "", err
	}
	base, query, _ := strings.Cut(dsn, "?")
	if base == "" {
		return "", nil // a leading '?' is part of the file name
	}
	params, err := url.ParseQuery(query)
	if err != nil {
		return "", fmt.Errorf("invalid sqlite options")
	}
	if strings.HasPrefix(dsn, "file:") && params.Get("cache") == "shared" {
		return "", nil
	}
	var kept []string
	for _, option := range strings.Split(query, "&") {
		if option != "" && !replacedForReads(option) {
			kept = append(kept, option)
		}
	}
	kept = append(kept, "_busy_timeout=5000", "_query_only=1")
	return base + "?" + strings.Join(kept, "&"), nil
}

// replacedForReads reports whether a DSN option must not reach a read
// connection.
func replacedForReads(option string) bool {
	key, value, _ := strings.Cut(option, "=")
	key, keyErr := url.QueryUnescape(key)
	value, valueErr := url.QueryUnescape(value)
	if keyErr != nil || valueErr != nil {
		return false // ParseQuery accepted the whole query before
	}
	switch key {
	case "_busy_timeout", "_timeout", "_journal_mode", "_journal", "_auto_vacuum", "_vacuum", "_query_only":
		return true
	case "_pragma":
		value = strings.ToLower(strings.TrimSpace(value))
		return strings.HasPrefix(value, "busy_timeout") || strings.HasPrefix(value, "journal_mode")
	}
	return false
}

// openReader opens the read connections of a SQLite file database in WAL mode,
// where a reader runs while the writer commits. It runs after the migrations.
// Any other database keeps reading on s.db. A failure to open them is
// returned: the store does not fall back.
func (s *Store) openReader(ctx context.Context, dsn string) error {
	if s.dialect != DialectSQLite {
		return nil
	}
	readDSN, err := sqliteReadDSN(dsn)
	if err != nil || readDSN == "" {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var mode string
	if err := s.db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		return fmt.Errorf("read sqlite journal mode: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		return nil // without WAL a reader and the writer block each other
	}
	var locking string
	if err := s.db.QueryRowContext(ctx, `PRAGMA locking_mode`).Scan(&locking); err != nil {
		return fmt.Errorf("read sqlite locking mode: %w", err)
	}
	if !strings.EqualFold(locking, "normal") {
		return nil // the writer keeps the file to itself: no other connection may read
	}
	reader, err := sql.Open("sqlite", readDSN)
	if err != nil {
		return err
	}
	reader.SetMaxOpenConns(maxReadConns)
	reader.SetMaxIdleConns(maxReadConns)
	// A ping does not read the file; this does.
	var tables int
	if err := reader.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema`).Scan(&tables); err != nil {
		_ = reader.Close()
		return err
	}
	s.reader = reader
	return nil
}

// reads is the database for plain autocommit reads. Everything else, and every
// read that decides a write, uses s.db.
func (s *Store) reads() *sql.DB {
	if s.reader != nil {
		return s.reader
	}
	return s.db
}
