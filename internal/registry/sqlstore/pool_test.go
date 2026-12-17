package sqlstore

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestPoolConfigValidate(t *testing.T) {
	if err := DefaultPoolConfig().Validate(); err != nil {
		t.Fatalf("default pool invalid: %v", err)
	}
	for name, tc := range map[string]struct {
		pool PoolConfig
		want string
	}{
		"no connections":   {PoolConfig{MaxOpenConns: 0}, "at least 1"},
		"idle above open":  {PoolConfig{MaxOpenConns: 2, MaxIdleConns: 3}, "between 0 and max open"},
		"negative idle":    {PoolConfig{MaxOpenConns: 2, MaxIdleConns: -1}, "between 0 and max open"},
		"negative timeout": {PoolConfig{MaxOpenConns: 2, ConnMaxIdleTime: -time.Second}, "must not be negative"},
	} {
		if err := tc.pool.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Validate() = %v, want %q", name, err, tc.want)
		}
	}
}

// An invalid pool is refused before any connection is attempted; SQLite
// ignores the pool because it always serializes on one connection.
func TestOpenRejectsInvalidPostgresPool(t *testing.T) {
	_, err := Open(context.Background(), DialectPostgres, "postgres://unused.invalid/db", WithPool(PoolConfig{}))
	if err == nil || !strings.Contains(err.Error(), "database pool") {
		t.Fatalf("Open() error = %v, want pool validation", err)
	}
	store, err := Open(context.Background(), DialectSQLite, t.TempDir()+"/pool.db", WithPool(PoolConfig{}))
	if err != nil {
		t.Fatalf("sqlite Open() with an empty pool: %v", err)
	}
	_ = store.Close()
}
