package sqlstore

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/noncetest"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestSQLiteNonceClaims(t *testing.T) {
	testSQLNonceClaims(t, DialectSQLite, filepath.Join(t.TempDir(), "replay.db"))
}

func TestPostgresNonceClaims(t *testing.T) {
	testSQLNonceClaims(t, DialectPostgres, postgresTestDSN(t))
}

func testSQLNonceClaims(t *testing.T, dialect Dialect, dsn string) {
	ctx := t.Context()
	open := func() *Store {
		s, err := Open(ctx, dialect, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	first, second := open(), open()
	noncetest.Check(t, first.ModuleResources(), second.ModuleResources())
	if _, err := first.db.ExecContext(ctx, `INSERT INTO aiplex_nonces (id, expires_at_us) VALUES ('expired', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := open()
	claims := reopened.ModuleResources().(resources.NonceStore)
	if ok, err := claims.ClaimOnce(ctx, "acme", "baic", "same", time.Now().Add(time.Minute)); err != nil || ok {
		t.Fatalf("replay after restart: ok=%t err=%v", ok, err)
	}
	var n int
	if err := reopened.db.QueryRowContext(ctx, `SELECT count(*) FROM aiplex_nonces WHERE id='expired'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired claims after pruning: n=%d err=%v", n, err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	if ok, err := claims.ClaimOnce(ctx, "acme", "baic", "unavailable", time.Now().Add(time.Minute)); err == nil || ok {
		t.Fatalf("store unavailable: ok=%t err=%v", ok, err)
	}
}

func TestSQLiteNonceCleanupBatches(t *testing.T) {
	s := contractStore(t)
	if _, err := s.db.ExecContext(t.Context(), `WITH RECURSIVE expired(i) AS (
		VALUES(1) UNION ALL SELECT i+1 FROM expired WHERE i < 257
	) INSERT INTO aiplex_nonces (id,expires_at_us) SELECT i,1 FROM expired`); err != nil {
		t.Fatal(err)
	}
	claims := s.ModuleResources().(resources.NonceStore)
	for i := 1; i <= 65; i++ {
		if ok, err := claims.ClaimOnce(t.Context(), "acme", "baic", strconv.Itoa(i), time.Now().Add(time.Minute)); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if i == 1 || i == 64 || i == 65 {
			var n int
			want := i
			if i < 65 {
				want++ // The first bounded sweep left one expired row.
			}
			if err := s.db.QueryRowContext(t.Context(), `SELECT count(*) FROM aiplex_nonces`).Scan(&n); err != nil || n != want {
				t.Fatalf("claim %d: rows=%d want=%d err=%v", i, n, want, err)
			}
		}
	}
}

func BenchmarkSQLiteNonceClaims(b *testing.B) {
	s, err := Open(b.Context(), DialectSQLite, filepath.Join(b.TempDir(), "replay.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	claims := s.ModuleResources().(resources.NonceStore)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		ok, err := claims.ClaimOnce(b.Context(), "acme", "baic", strconv.Itoa(i), time.Now().Add(75*time.Second))
		if err != nil || !ok {
			b.Fatal(ok, err)
		}
	}
}
