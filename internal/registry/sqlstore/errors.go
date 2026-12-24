package sqlstore

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func isRetryablePGError(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "40001" || pg.Code == "40P01")
}

func isLockTimeout(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "55P03"
}

func isUniqueViolation(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code == "23505"
	}
	var sq *sqlite.Error
	if errors.As(err, &sq) {
		return sq.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE || sq.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY
	}
	return false
}

// isRejected reports that the database refused a value, so that repeating the
// statement with it fails again. A key that exists already is not such a value: an
// earlier try or another transaction has stored it, and callers handle that.
func isRejected(err error) bool {
	if isUniqueViolation(err) {
		return false
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		// Errors about data, a constraint or a size limit.
		return strings.HasPrefix(pg.Code, "22") || strings.HasPrefix(pg.Code, "23") || strings.HasPrefix(pg.Code, "54")
	}
	var sq *sqlite.Error
	return errors.As(err, &sq) && (sq.Code()&0xff == sqlite3.SQLITE_CONSTRAINT || sq.Code()&0xff == sqlite3.SQLITE_TOOBIG)
}

// isUnstorableText reports that PostgreSQL refused a parameter with NUL or
// invalid UTF-8. No row can have such a key, so a lookup by it found nothing,
// which is what SQLite answers.
func isUnstorableText(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "22021"
}

// busyError marks an error that means another session holds the database.
func busyError(err error) error {
	var sq *sqlite.Error
	if isLockTimeout(err) || (errors.As(err, &sq) && sq.Code()&0xff == sqlite3.SQLITE_BUSY) {
		return fmt.Errorf("%w: %w", ErrStoreBusy, err)
	}
	return err
}

// readOnlyError explains why an existing SQLite file could not be read.
func readOnlyError(err error) error {
	var sq *sqlite.Error
	if !errors.As(err, &sq) {
		return err
	}
	switch sq.Code() & 0xff {
	case sqlite3.SQLITE_NOTADB:
		return fmt.Errorf("%w: %w", ErrStoreUnknown, err)
	case sqlite3.SQLITE_READONLY, sqlite3.SQLITE_CANTOPEN:
		return fmt.Errorf("%w. SQLite keeps a -shm file beside the database. If this directory is read-only, copy the database and its -wal file to one you can write to", err)
	}
	return err
}
