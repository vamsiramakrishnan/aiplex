package sqlstore

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"path/filepath"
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
// lock, held through PRAGMA configuration and the complete migration sequence.
var sqliteMigrationGate = make(chan struct{}, 1)

func lockSQLiteMigrations(ctx context.Context, db *sql.DB) (func(), error) {
	select {
	case sqliteMigrationGate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	releaseGate := func() { <-sqliteMigrationGate }
	var filename string
	if err := db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&filename); err != nil {
		releaseGate()
		return nil, err
	}
	if filename == "" {
		return releaseGate, nil
	}
	filename, err := filepath.EvalSymlinks(filename)
	if err != nil {
		releaseGate()
		return nil, err
	}
	fileLock := flock.New(filename+".migration.lock", flock.SetPermissions(0o600))
	locked, err := fileLock.TryLockContext(ctx, 25*time.Millisecond)
	if err != nil || !locked {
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

func (s *Store) migrationProvider(source fs.FS) (*goose.Provider, error) {
	opts := []goose.ProviderOption{goose.WithTableName(migrationTable)}
	dialect := goose.DialectSQLite3
	if s.dialect == DialectPostgres {
		dialect = goose.DialectPostgres
		locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(0x4149504c4558))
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
