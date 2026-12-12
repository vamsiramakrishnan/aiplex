package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"
)

func sqliteTestFileURI(filename string) *url.URL {
	path := filepath.ToSlash(filename)
	if filepath.IsAbs(filename) && !strings.HasPrefix(path, "/") {
		path = "/" + path // SQLite URI drive paths use /C:/ on Windows.
	}
	return &url.URL{Scheme: "file", Path: path}
}

func TestSQLiteStartupLockPrecedesDatabaseCreation(t *testing.T) {
	for _, uri := range []bool{false, true} {
		name := "path"
		if uri {
			name = "file URI"
		}
		t.Run(name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "new database.db")
			dsn := filename
			if uri {
				dsn = sqliteTestFileURI(filename).String()
			}
			lock := flock.New(filename + ".migration.lock")
			if err := lock.Lock(); err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			if s, err := Open(ctx, DialectSQLite, dsn); !errors.Is(err, context.DeadlineExceeded) {
				if s != nil {
					s.Close()
				}
				t.Fatalf("startup did not wait for migration lock: %v", err)
			}
			if _, err := os.Stat(filename); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("database was opened before migration lock ownership: %v", err)
			}
		})
	}
}

func TestSQLiteStartupLockPrecedesConnectionPragmas(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "initialized.db")
	db, err := sql.Open("sqlite", filename)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA user_version = 17`); err != nil {
		t.Fatal(err)
	}
	lock := flock.New(filename + ".migration.lock")
	if err := lock.Lock(); err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	u := sqliteTestFileURI(filename)
	u.RawQuery = url.Values{"_pragma": {"user_version(42)"}}.Encode()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if s, err := Open(ctx, DialectSQLite, u.String()); !errors.Is(err, context.DeadlineExceeded) {
		if s != nil {
			s.Close()
		}
		t.Fatalf("startup did not wait for migration lock: %v", err)
	}
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 17 {
		t.Fatalf("driver connection pragma ran before lock ownership: user_version=%d", version)
	}
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), DialectSQLite, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 42 {
		t.Fatalf("startup did not recover after lock release: version=%d err=%v", version, err)
	}
}

// A previous Store can release the migration lock, then close its last WAL
// connection while the next Store starts. WAL cleanup holds an exclusive
// database lock; hold the same SQLite lock explicitly so this regression does
// not depend on winning the small process-shutdown race.
func holdSQLiteStartupDatabaseLock(t *testing.T) (string, *sql.DB) {
	t.Helper()
	filename := filepath.Join(t.TempDir(), "wal-close.db")
	db, err := sql.Open("sqlite", filename)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode = WAL;
		PRAGMA locking_mode = EXCLUSIVE;
		CREATE TABLE startup_lock_probe (id INTEGER);`); err != nil {
		t.Fatal(err)
	}
	return filename, db
}

func TestSQLiteStartupWaitsForDatabaseLock(t *testing.T) {
	filename, blocker := holdSQLiteStartupDatabaseLock(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	type openResult struct {
		store *Store
		err   error
	}
	opened := make(chan openResult, 1)
	go func() {
		store, err := Open(ctx, DialectSQLite, filename)
		opened <- openResult{store, err}
	}()
	select {
	case result := <-opened:
		if result.store != nil {
			_ = result.store.Close()
		}
		t.Fatalf("startup returned before the database lock was released: %v", result.err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := blocker.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-opened:
		if result.err != nil {
			t.Fatalf("startup failed after the database lock was released: %v", result.err)
		}
		defer result.store.Close()
		var count int
		if err := result.store.db.QueryRow(`SELECT count(*) FROM aiplex_schema_versions`).Scan(&count); err != nil || count == 0 {
			t.Fatalf("startup did not finish migrations: count=%d err=%v", count, err)
		}
		var busyTimeout int
		if err := result.store.db.QueryRow(`PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil || busyTimeout != 5000 {
			t.Fatalf("runtime busy timeout was not restored: timeout=%d err=%v", busyTimeout, err)
		}
	case <-ctx.Done():
		t.Fatal("startup did not resume after the database lock was released")
	}
}

func TestSQLiteStartupDatabaseLockCancellation(t *testing.T) {
	for _, deadline := range []bool{true, false} {
		name := "deadline"
		if !deadline {
			name = "explicit cancel"
		}
		t.Run(name, func(t *testing.T) {
			filename, blocker := holdSQLiteStartupDatabaseLock(t)
			var ctx context.Context
			var cancel context.CancelFunc
			wantErr := context.DeadlineExceeded
			if deadline {
				ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
			} else {
				ctx, cancel = context.WithCancel(context.Background())
				timer := time.AfterFunc(100*time.Millisecond, cancel)
				defer timer.Stop()
				wantErr = context.Canceled
			}
			defer cancel()
			started := time.Now()
			store, err := Open(ctx, DialectSQLite, filename)
			if store != nil {
				_ = store.Close()
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("startup did not preserve database-lock cancellation: %v", err)
			}
			if elapsed := time.Since(started); elapsed > 2*time.Second {
				t.Fatalf("startup waited for the busy timeout after cancellation: %s", elapsed)
			}
			if err := blocker.Close(); err != nil {
				t.Fatal(err)
			}
			store, err = Open(context.Background(), DialectSQLite, filename)
			if err != nil {
				t.Fatalf("cancelled startup did not release its resources: %v", err)
			}
			_ = store.Close()
		})
	}
}

func TestSQLiteMigrationFilenameMatchesDriver(t *testing.T) {
	t.Chdir(t.TempDir())
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	localURI := sqliteTestFileURI(filepath.Join(root, "local URI.db"))
	localURI.Host = "localhost"
	cases := []struct{ name, dsn string }{
		{"relative path", "relative.db"},
		{"new nested path", filepath.Join("nested", "directory", "database.db")},
		{"absolute path", filepath.Join(root, "absolute.db")},
		{"plain query is disk", "plain.db?mode=memory&_pragma=foreign_keys(1)"},
		{"absolute file URI", sqliteTestFileURI(filepath.Join(root, "uri.db")).String()},
		{"relative file URI", "file:relative-uri.db?mode=rwc"},
		{"escaped URI path", sqliteTestFileURI(filepath.Join(root, "data +#%.db")).String()},
		{"URI localhost", localURI.String()},
		{"URI fragment before query", "file:fragment.db#ignored?mode=memory"},
		{"caller transaction mode", "explicit.db?_txlock=deferred"},
		{"memory", ":memory:"},
		{"memory query", ":memory:?_pragma=foreign_keys(1)"},
		{"memory URI", "file::memory:?cache=shared"},
		{"escaped memory URI", "file:%3Amemory%3A"},
		{"named memory URI", "file:named?mode=memory&cache=shared"},
		{"temporary URI", "file:#ignored"},
	}
	if runtime.GOOS != "windows" {
		cases = append(cases, struct{ name, dsn string }{"leading question mark is a filename", "?literal.db"})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertSQLiteMigrationFilename(t, tc.dsn)
		})
	}
}

// Compare the pre-connection identity with SQLite itself, rather than duplicating
// the parser's expected output in a test. Each database is isolated and disposable.
func assertSQLiteMigrationFilename(t *testing.T, dsn string) {
	t.Helper()
	derived, err := sqliteMigrationFilename(dsn)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteRuntimeDSN(dsn))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var actual string
	if err := db.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&actual); err != nil {
		t.Fatal(err)
	}
	if actual != "" {
		actual, err = filepath.EvalSymlinks(actual)
		if err != nil {
			t.Fatal(err)
		}
		actual, err = filepath.Abs(actual)
		if err != nil {
			t.Fatal(err)
		}
	}
	if derived != actual {
		t.Fatalf("lock and driver name different databases: lock=%q driver=%q", derived, actual)
	}
}

func TestSQLiteMigrationFilenameResolvesSymlinkParentsBeforeDotDot(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(filepath.Join(real, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.MkdirAll(alias, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(alias, "link")
	if err := os.Symlink(filepath.Join(real, "child"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	for _, name := range []string{"parent", "unclean parent"} {
		t.Run(name, func(t *testing.T) {
			filename := link + string(os.PathSeparator) + "database.db"
			if name == "unclean parent" {
				filename = link + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "database.db"
			}
			assertSQLiteMigrationFilename(t, filename) // new leaf
			assertSQLiteMigrationFilename(t, filename) // existing leaf
		})
	}
	leaf := filepath.Join(alias, "existing.db")
	if err := os.Symlink(filepath.Join(real, "database.db"), leaf); err != nil {
		t.Fatal(err)
	}
	assertSQLiteMigrationFilename(t, leaf)
}

func TestSQLiteMigrationFilenameRejectsAmbiguousDSNs(t *testing.T) {
	root := t.TempDir()
	base := sqliteTestFileURI(filepath.Join(root, "refused.db")).String()
	for _, tc := range []struct{ name, dsn, want string }{
		{"duplicate mode", base + "?mode=memory&mode=rwc", "repeat mode"},
		{"encoded duplicate mode", base + "?mode=memory&%6dode=rwc", "repeat mode"},
		{"NUL path", filepath.Join(root, "database\x00suffix"), "NUL"},
		{"escaped NUL path", base + "%00suffix", "NUL"},
		{"escaped NUL query value", base + "?mode=memory%00", "NUL"},
		{"escaped NUL query key", base + "?mode%00=memory", "NUL"},
		{"remote authority", "file://remote.invalid/database.db", "local path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := sqliteMigrationFilename(tc.dsn); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ambiguous DSN not refused: %v", err)
			}
		})
	}
	t.Run("dangling final symlink", func(t *testing.T) {
		target := filepath.Join(root, "missing.db")
		link := filepath.Join(root, "dangling.db")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := sqliteMigrationFilename(link); err == nil || !strings.Contains(err.Error(), "dangling symlink") {
			t.Fatalf("dangling symlink not refused: %v", err)
		}
		if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("rejected identity created its target: %v", err)
		}
	})
}
