package sqlstore

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

//go:embed migrations/*/*.sql
var migrationFiles embed.FS

const migrationTable = "aiplex_schema_versions"

// Shared-memory SQLite databases have no lockable filename. Serialize their
// startup in this process too. File databases additionally use a portable OS
// lock, held before the first connection through the complete migration sequence.
var sqliteMigrationGate = make(chan struct{}, 1)

func lockSQLiteMigrations(ctx context.Context, dsn string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case sqliteMigrationGate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	releaseGate := func() { <-sqliteMigrationGate }
	filename, err := sqliteMigrationFilename(dsn)
	if err != nil {
		releaseGate()
		return nil, err
	}
	if filename == "" {
		return releaseGate, nil
	}
	fileLock := flock.New(filename+".migration.lock", flock.SetPermissions(0o600))
	locked, err := fileLock.TryLockContext(ctx, 25*time.Millisecond)
	if err != nil || !locked {
		_ = fileLock.Close()
		releaseGate()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("migration lock unavailable")
	}
	return func() {
		// Closing releases the OS lock even after cancellation or failed DDL.
		_ = fileLock.Close()
		releaseGate()
	}, nil
}

// sqliteFilename returns the file a SQLite DSN names, without opening or
// creating anything. It is empty for an in-memory database. Match the pinned
// driver's plain-path query handling and SQLite's local file URI paths.
func sqliteFilename(dsn string) (string, error) {
	if !strings.HasPrefix(dsn, "file:") {
		if strings.ContainsRune(dsn, 0) {
			return "", fmt.Errorf("sqlite filename must not contain NUL")
		}
		// modernc treats a leading '?' as part of the filename. Query options
		// on ordinary paths do not activate SQLite URI flags such as mode=memory.
		if i := strings.IndexByte(dsn, '?'); i > 0 {
			dsn = dsn[:i]
		}
		if dsn == ":memory:" {
			return "", nil
		}
		return dsn, nil
	}
	u, err := url.Parse(dsn)
	if err != nil {
		return "", fmt.Errorf("invalid sqlite file URI")
	}
	if u.User != nil || (u.Host != "" && u.Host != "localhost") {
		return "", fmt.Errorf("sqlite file URI must use a local path")
	}
	filename := u.Path
	if u.Opaque != "" {
		filename, err = url.PathUnescape(u.Opaque)
		if err != nil {
			return "", fmt.Errorf("invalid sqlite file URI path")
		}
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", fmt.Errorf("invalid sqlite file URI query")
	}
	if len(query["mode"]) > 1 {
		return "", fmt.Errorf("sqlite file URI must not repeat mode")
	}
	// SQLite's C URI parser can truncate at NUL. Refuse it rather than lock
	// a different filename or mistake a disk database for a memory database.
	for key, values := range query {
		if strings.ContainsRune(key, 0) {
			return "", fmt.Errorf("sqlite file URI must not contain NUL")
		}
		for _, value := range values {
			if strings.ContainsRune(value, 0) {
				return "", fmt.Errorf("sqlite file URI must not contain NUL")
			}
		}
	}
	if strings.ContainsRune(filename, 0) || strings.ContainsRune(dsn, 0) {
		return "", fmt.Errorf("sqlite filename must not contain NUL")
	}
	if query.Get("mode") == "memory" || filename == "" || filename == ":memory:" {
		return "", nil
	}
	// SQLite strips the URI slash before a Windows drive letter.
	if runtime.GOOS == "windows" && len(filename) >= 3 && filename[0] == '/' && filename[2] == ':' {
		filename = filename[1:]
	}
	return filepath.FromSlash(filename), nil
}

// sqliteMigrationFilename resolves the lock identity without opening SQLite:
// even Ping and DSN connection pragmas can read or write the database. It
// creates the parent directory of a plain path.
func sqliteMigrationFilename(dsn string) (string, error) {
	filename, err := sqliteFilename(dsn)
	if err != nil || filename == "" {
		return "", err
	}
	if !strings.HasPrefix(dsn, "file:") {
		if parent, _ := filepath.Split(filename); parent != "" {
			if err := os.MkdirAll(parent, 0o700); err != nil {
				return "", fmt.Errorf("create sqlite directory: %w", err)
			}
		}
	}

	// Resolve before cleaning: link/../db follows the link before '..' in
	// SQLite. filepath.Abs or Dir on the original spelling can name another DB.
	resolved, err := filepath.EvalSymlinks(filename)
	if err == nil {
		return filepath.Abs(resolved)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if info, statErr := os.Lstat(filename); statErr == nil {
		// Another startup may have created the file since EvalSymlinks.
		// Re-resolve it instead of returning that now-stale ENOENT.
		resolved, err = filepath.EvalSymlinks(filename)
		if err == nil {
			return filepath.Abs(resolved)
		}
		if info.Mode()&os.ModeSymlink != 0 && errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("sqlite filename is a dangling symlink")
		}
		return "", err
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return "", statErr
	}
	parent, leaf := filepath.Split(filename) // Split preserves uncleaned parents.
	if parent == "" {
		parent = "."
	}
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	return filepath.Abs(filepath.Join(resolvedParent, leaf))
}

func (s *Store) migrationProvider(source fs.FS) (*goose.Provider, error) {
	opts := []goose.ProviderOption{goose.WithTableName(migrationTable)}
	dialect := goose.DialectSQLite3
	if s.dialect == DialectPostgres {
		dialect = goose.DialectPostgres
		// Replicas that start together take turns. Each asks once a second, for
		// at most five minutes.
		locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(0x4149504c4558), lock.WithLockTimeout(1, 300))
		if err != nil {
			return nil, err
		}
		opts = append(opts, goose.WithSessionLocker(locker))
	}
	return goose.NewProvider(dialect, s.db, source, opts...)
}

func (s *Store) migrate(ctx context.Context) error {
	source, err := fs.Sub(migrationFiles, "migrations/"+string(s.dialect))
	if err != nil {
		return err
	}
	provider, err := s.migrationProvider(source)
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}
