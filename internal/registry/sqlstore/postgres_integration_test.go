package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Each opt-in local integration test owns a fresh schema, never user tables.
func postgresTestDSN(t testing.TB) string {
	t.Helper()
	raw := os.Getenv("AIPLEX_TEST_POSTGRES_DSN")
	if raw == "" {
		t.Skip("set AIPLEX_TEST_POSTGRES_DSN to a disposable local PostgreSQL database")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		t.Fatal("test DSN must be a postgres URL")
	}
	db, err := sql.Open("pgx", raw)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("aiplex_test_%d", time.Now().UnixNano())
	if _, err = db.Exec(`CREATE SCHEMA ` + schema); err != nil {
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, err := db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		if err != nil {
			t.Error(err)
		}
		db.Close()
	})
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	return u.String()
}

func TestPostgresConcurrentMigrationsAndProjectionContracts(t *testing.T) {
	dsn := postgresTestDSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var wg sync.WaitGroup
	stores := make([]*Store, 4)
	for i := range stores {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s, err := Open(ctx, DialectPostgres, dsn)
			if err != nil {
				t.Error(err)
				return
			}
			stores[i] = s
		}(i)
	}
	wg.Wait()
	for _, s := range stores {
		if s != nil {
			defer s.Close()
		}
	}
	if t.Failed() {
		return
	}
	s := stores[0]
	assertUsageProjectionFilters(t, s)
	assertConfigurationContract(t, s)
	res := s.ModuleResources()
	first, err := res.Put(ctx, resources.Record{TenantID: "acme", Kind: "test", ID: "one", Spec: json.RawMessage(`{}`)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = res.Put(ctx, first, 0); !errors.Is(err, resources.ErrConflict) {
		t.Fatal("create conflict", err)
	}
	if err = res.Delete(ctx, "acme", "test", "one", first.Revision); err != nil {
		t.Fatal(err)
	}
	recreated, err := res.Put(ctx, first, 0)
	if err != nil || recreated.Revision <= first.Revision {
		t.Fatal("tombstone", recreated, err)
	}
	page, err := resources.ListPage(ctx, res, "acme", "test", resources.Query{Limit: 1})
	if err != nil || len(page.Records) != 1 {
		t.Fatal("resource page", page, err)
	}
}

func TestPostgresLegacyBaselineUpgrade(t *testing.T) {
	dsn := postgresTestDSN(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	baseline, _ := migrationFiles.ReadFile("migrations/postgres/00001_baseline.sql")
	if _, err = db.Exec(string(baseline)); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY, applied_at_ns BIGINT NOT NULL); INSERT INTO schema_migrations VALUES (1,123)`); err != nil {
		t.Fatal(err)
	}
	r := contractUsage("legacy", time.Now().UTC().Add(-time.Minute))
	r.ResourceID = "old"
	r.Tags = map[string]string{"workflow": "old"}
	r.BudgetIDs = []string{"old-budget"}
	raw, _ := json.Marshal(r)
	if _, err = db.Exec(`INSERT INTO usage_ledger_records(tenant_id,id,started_at_ns,expires_at_ns,principal_id,record_json) VALUES ($1,$2,$3,$4,$5,$6)`, r.TenantID, r.ID, r.StartedAt.UnixNano(), r.StartedAt.Add(time.Hour).UnixNano(), r.PrincipalID, string(raw)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(context.Background(), DialectPostgres, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	page, err := s.UsageLedger(time.Hour).List(context.Background(), "acme", usageledger.Query{Filter: usageledger.Filter{ResourceID: "old", Tags: r.Tags, BudgetID: "old-budget", Visibility: []string{"alice"}}})
	if err != nil || len(page.Records) != 1 {
		t.Fatal(page, err)
	}
}

func TestPostgresMigrationLockCancellation(t *testing.T) {
	dsn := postgresTestDSN(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(context.Background(), `SELECT pg_advisory_lock($1)`, int64(0x4149504c4558)); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, int64(0x4149504c4558))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err = Open(ctx, DialectPostgres, dsn); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lock ignored cancellation: %v", err)
	}
}

// Replicas that start together wait for each other's migrations. One that was
// too late once must not lose five seconds, the pause that goose has by default.
func TestPostgresMigrationLockIsTakenSoon(t *testing.T) {
	dsn := postgresTestDSN(t)
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	first, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err = first.ExecContext(t.Context(), `SELECT pg_advisory_lock($1)`, int64(0x4149504c4558)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	opened := make(chan error, 1)
	go func() {
		second, err := Open(ctx, DialectPostgres, dsn+"&application_name="+t.Name())
		if err == nil {
			err = second.Close()
		}
		opened <- err
	}()
	wait.UntilErr(t, 4*time.Second, "the second replica to be refused once", func() error {
		return db.QueryRowContext(ctx, `SELECT 1 FROM pg_stat_activity
			WHERE application_name = $1 AND state = 'idle' AND query LIKE '%pg_try_advisory_lock%'`, t.Name()).Scan(new(int))
	})
	if _, err = first.ExecContext(t.Context(), `SELECT pg_advisory_unlock($1)`, int64(0x4149504c4558)); err != nil {
		t.Fatal(err)
	}
	if err := <-opened; err != nil {
		t.Fatalf("the second replica did not start in time: %v", err)
	}
}

// The other stores find nothing under a key that PostgreSQL cannot store. It
// must not look like a failing database here.
func TestPostgresLookupByUnstorableKeyFindsNothing(t *testing.T) {
	s, err := Open(t.Context(), DialectPostgres, postgresTestDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"a\x00b", "a\xff"} {
		if _, err := s.ModuleResources().Get(t.Context(), "acme", "access-point", id); !errors.Is(err, resources.ErrNotFound) {
			t.Errorf("resource %q: %v", id, err)
		}
		if _, err := s.GetAgent(t.Context(), id); !errors.Is(err, registry.ErrNotFound) {
			t.Errorf("agent %q: %v", id, err)
		}
		if _, err := s.ModuleResources().Put(t.Context(), resources.Record{TenantID: "acme", Kind: "access-point", ID: id, Spec: []byte("{}")}, 0); err == nil {
			t.Errorf("resource %q was stored", id)
		}
	}
}
