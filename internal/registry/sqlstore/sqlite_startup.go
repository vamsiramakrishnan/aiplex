package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Reserve the writer before reading a snapshot. Otherwise a commit by
// another pool between read and write causes SQLITE_BUSY_SNAPSHOT even
// with a busy timeout. modernc keeps read-only transactions deferred.
func sqliteRuntimeDSN(dsn string) string {
	// Match the driver's interpretation of paths and file: URIs without
	// re-encoding the filename or overriding a caller's transaction mode.
	q := strings.IndexByte(dsn, '?')
	if q < 0 {
		return dsn + "?_txlock=immediate"
	}
	if q == 0 {
		return dsn // A leading '?' is part of a literal filename.
	}
	params, err := url.ParseQuery(dsn[q+1:])
	if err != nil || params.Has("_txlock") {
		return dsn // Leave malformed options for the driver to reject.
	}
	return dsn + "&_txlock=immediate"
}

// pingSQLiteStartup installs a busy handler before the first database read. A
// preceding Store may have released the migration lock but still be closing its
// last WAL connection, which briefly takes an exclusive database lock.
func pingSQLiteStartup(ctx context.Context, db *sql.DB) error {
	// Establish the connection before entering our retry loop. In particular,
	// DSN pragmas and other connection-setup failures must not be replayed here.
	// The pinned driver cannot interrupt statement preparation/native busy
	// sleeps, so use short waits and check cancellation between read attempts.
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout = 50;"); err != nil {
		return fmt.Errorf("configure sqlite startup busy timeout: %w", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		err := db.PingContext(waitCtx) // The pinned driver executes only SELECT 1.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err == nil {
			// Preserve the existing runtime contention policy before any other
			// PRAGMA or schema migration is executed.
			if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout = 5000;"); err != nil {
				return fmt.Errorf("configure sqlite busy timeout: %w", err)
			}
			return nil
		}
		var sqliteErr *sqlite.Error
		if !errors.As(err, &sqliteErr) || sqliteErr.Code()&0xff != sqlite3.SQLITE_BUSY {
			return err
		}
		// A busy callback can decline to wait. Keep even that case bounded
		// without spinning; never retry writes, migrations or untyped errors.
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-waitCtx.Done():
			timer.Stop()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return err
		case <-timer.C:
		}
	}
}
