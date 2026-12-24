package sqlstore

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

var windowsTestTime = time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)

func TestSQLiteCallerWindows(t *testing.T) {
	testCallerWindows(t, DialectSQLite, filepath.Join(t.TempDir(), "windows.db"))
}

func TestPostgresCallerWindows(t *testing.T) {
	testCallerWindows(t, DialectPostgres, postgresTestDSN(t))
}

func testCallerWindows(t *testing.T, dialect Dialect, dsn string) {
	stores := openReplicas(t, dialect, dsn, 3)
	a, b := stores[0].CallerWindows(), stores[1].CallerWindows()

	t.Run("replicas with clocks a little apart share a window", func(t *testing.T) {
		for i, step := range []struct {
			replica  *CallerWindows
			at       time.Duration
			requests int64
			opened   time.Duration
		}{
			{a, 0, 1, 0},
			{b, 2 * time.Second, 2, 0},
			{a, -3 * time.Second, 3, 0},
			{b, time.Minute - time.Microsecond, 4, 0},
			{a, time.Minute, 1, time.Minute},
			{b, 59 * time.Second, 2, time.Minute},
			// A clock set back by an hour starts over instead of keeping the
			// window open for that hour.
			{b, -time.Hour, 1, -time.Hour},
		} {
			requests, opened, err := step.replica.CountRequest(t.Context(), "clocks", windowsTestTime.Add(step.at), time.Minute)
			if err != nil || requests != step.requests || !opened.Equal(windowsTestTime.Add(step.opened)) {
				t.Errorf("step %d: %d requests since %s, %v; want %d since %s", i, requests, opened, err, step.requests, windowsTestTime.Add(step.opened))
			}
		}
	})

	t.Run("simultaneous requests are each counted once", func(t *testing.T) {
		const requests = 240
		counted := make([]int64, requests)
		var wg sync.WaitGroup
		for i := range counted {
			wg.Go(func() {
				n, _, err := stores[i%len(stores)].CallerWindows().CountRequest(t.Context(), "simultaneous", windowsTestTime, time.Minute)
				if err != nil {
					t.Error(err)
				}
				counted[i] = n
			})
		}
		wg.Wait()
		seen := map[int64]bool{}
		for _, n := range counted {
			seen[n] = true
		}
		if len(seen) != requests || !seen[1] || !seen[requests] {
			t.Fatalf("%d different counts for %d requests", len(seen), requests)
		}
	})

	t.Run("replicas sweep finished windows together", func(t *testing.T) {
		if _, err := stores[0].db.ExecContext(t.Context(), `WITH RECURSIVE i(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM i WHERE n < 2000)
			INSERT INTO aiplex_caller_windows (caller_key, opened_at_us, requests) SELECT 'finished-'||n, 1, 9 FROM i`); err != nil {
			t.Fatal(err)
		}
		// Not yet two windows old, so a replica whose clock is behind may
		// still count in it.
		if _, _, err := a.CountRequest(t.Context(), "recent", windowsTestTime.Add(-90*time.Second), time.Minute); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for _, s := range stores[:2] {
			windows := s.CallerWindows()
			wg.Go(func() {
				for i := range 3 * 256 {
					if _, _, err := windows.CountRequest(t.Context(), "live-"+strconv.Itoa(i%50), windowsTestTime, time.Minute); err != nil {
						t.Error(err)
						return
					}
				}
			})
		}
		wg.Wait()
		var finished, recent int
		if err := stores[0].db.QueryRowContext(t.Context(), `SELECT
			COALESCE(SUM(CASE WHEN caller_key LIKE 'finished-%' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN caller_key = 'recent' THEN 1 ELSE 0 END), 0) FROM aiplex_caller_windows`).Scan(&finished, &recent); err != nil {
			t.Fatal(err)
		}
		if finished != 0 || recent != 1 {
			t.Fatalf("%d finished and %d recent windows left, want 0 and 1", finished, recent)
		}
	})
}

func TestSQLiteCallerRateLimitHoldsAcrossReplicas(t *testing.T) {
	testCallerRateLimitAcrossReplicas(t, DialectSQLite, filepath.Join(t.TempDir(), "windows.db"))
}

func TestPostgresCallerRateLimitHoldsAcrossReplicas(t *testing.T) {
	testCallerRateLimitAcrossReplicas(t, DialectPostgres, postgresTestDSN(t))
}

// subjectVerifier accepts any token as the subject it names.
type subjectVerifier struct{}

func (subjectVerifier) Verify(_ context.Context, token string) (map[string]any, error) {
	return map[string]any{"iss": "https://issuer.test", "sub": token, "exp": windowsTestTime.Add(time.Hour).Unix()}, nil
}

// Real identities, the real middleware and the real table: a key the database
// refuses shows only when all three are together.
func testCallerRateLimitAcrossReplicas(t *testing.T, dialect Dialect, dsn string) {
	const limit = 60
	var replicas []http.Handler
	stores := openReplicas(t, dialect, dsn, 3)
	for _, s := range stores {
		identities := auth.NewWIFValidator(registry.NewMemoryStore(), auth.WIFConfig{
			Verifier: subjectVerifier{}, TrustedIssuers: []string{"https://issuer.test"},
			WorkforcePoolID: "people", IsWorkforce: true, Now: func() time.Time { return windowsTestTime },
		})
		limiter := api.RateLimitWithConfig(api.RateLimitConfig{GatewayRPM: limit, AdminRPM: limit, Shared: s.CallerWindows()})
		replicas = append(replicas, api.WIFAuthMode(identities, false)(limiter(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))))
	}
	passed := map[string]int{}
	send := func(i int, subject, path string) {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		if subject != "" {
			r.Header.Set("Authorization", "Bearer "+subject)
		}
		w := httptest.NewRecorder()
		replicas[i%len(replicas)].ServeHTTP(w, r)
		switch w.Code {
		case http.StatusOK:
			passed[subject+" "+path]++
		case http.StatusTooManyRequests:
		default:
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	const model, control = "/ap/team/v1/chat/completions", "/api/v1/usage/records"
	for i := range 4 * limit {
		send(i, "alice", model)
	}
	if passed["alice "+model] != limit {
		t.Fatalf("%d requests of one caller passed %d replicas, want %d", passed["alice "+model], len(replicas), limit)
	}
	send(0, "bob", model)
	send(1, "alice", control)
	if passed["bob "+model] != 1 || passed["alice "+control] != 1 {
		t.Fatalf("a caller or route class shares alice's window: %v", passed)
	}
	send(2, "", model)
	var rows, requests int
	if err := stores[0].db.QueryRowContext(t.Context(), `SELECT COUNT(*), SUM(requests) FROM aiplex_caller_windows`).Scan(&rows, &requests); err != nil {
		t.Fatal(err)
	}
	// One row for each verified caller and class. A replica that has seen the
	// limit reached refuses from memory, so 180 refusals cost at most one
	// count on each replica.
	if rows != 3 || requests > limit+len(replicas)+2 {
		t.Fatalf("%d rows and %d counts, want 3 and at most %d", rows, requests, limit+len(replicas)+2)
	}
}

// Some managed services do not allow unlogged tables. Requests are counted there too.
func TestPostgresCallerWindowsWithoutUnloggedTables(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		dsn := postgresTestDSN(t)
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if !allowed {
			// The trigger is there for the whole database, and goes with the schema of
			// its function.
			if _, err := db.ExecContext(t.Context(), `
				CREATE FUNCTION refuse_unlogged() RETURNS event_trigger LANGUAGE plpgsql AS $$
				BEGIN
					IF to_regproc('refuse_unlogged') IS NOT NULL AND current_query() ILIKE '%SET UNLOGGED%' THEN
						RAISE EXCEPTION 'unlogged tables are not supported';
					END IF;
				END $$`); err != nil {
				t.Fatal(err)
			}
			var schema string
			if err := db.QueryRowContext(t.Context(), `SELECT current_schema()`).Scan(&schema); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(t.Context(), `CREATE EVENT TRIGGER `+schema+` ON ddl_command_start WHEN TAG IN ('ALTER TABLE') EXECUTE FUNCTION refuse_unlogged()`); err != nil {
				t.Skip("event triggers need a superuser:", err)
			}
		}
		store, err := Open(t.Context(), DialectPostgres, dsn)
		if err != nil {
			t.Fatalf("unlogged tables allowed: %t: %v", allowed, err)
		}
		t.Cleanup(func() { _ = store.Close() })
		if n, _, err := store.CallerWindows().CountRequest(t.Context(), "caller", windowsTestTime, time.Minute); err != nil || n != 1 {
			t.Errorf("first count = %d, %v", n, err)
		}
		var persistence string
		if err := db.QueryRowContext(t.Context(), `SELECT relpersistence FROM pg_class WHERE oid = 'aiplex_caller_windows'::regclass`).Scan(&persistence); err != nil || (persistence == "u") != allowed {
			t.Errorf("unlogged tables allowed: %t, table persistence %q, %v", allowed, persistence, err)
		}
	}
}
