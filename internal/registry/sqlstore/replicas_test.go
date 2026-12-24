package sqlstore

import (
	"path/filepath"
	"sync"
	"testing"
)

// openReplicas opens stores on one empty database at the same moment, as a
// new deployment does.
func openReplicas(t testing.TB, dialect Dialect, dsn string, n int) []*Store {
	t.Helper()
	stores, errs := make([]*Store, n), make([]error, n)
	var wg sync.WaitGroup
	for i := range stores {
		wg.Go(func() { stores[i], errs[i] = Open(t.Context(), dialect, dsn) })
	}
	wg.Wait()
	for i, s := range stores {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		t.Cleanup(func() { _ = s.Close() })
	}
	return stores
}

// onBothDatabases runs a test for two replicas on SQLite and on PostgreSQL.
func onBothDatabases(t *testing.T, test func(t *testing.T, a, b *Store)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		replicas := openReplicas(t, DialectSQLite, filepath.Join(t.TempDir(), "store.db"), 2)
		test(t, replicas[0], replicas[1])
	})
	t.Run("postgres", func(t *testing.T) {
		replicas := openReplicas(t, DialectPostgres, postgresTestDSN(t), 2)
		test(t, replicas[0], replicas[1])
	})
}
