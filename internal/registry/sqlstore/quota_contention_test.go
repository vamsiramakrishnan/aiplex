package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func sharedQuotaEngines(t testing.TB, limit int64) ([]*quotaplex.Engine, time.Time) {
	t.Helper()
	dsn := postgresTestDSN(t)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	p := sqliteLinPolicy(now)
	p.Budgets[0].Limit = limit
	policy, err := quotaplex.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	engines := make([]*quotaplex.Engine, 2)
	for i := range engines {
		s, err := Open(t.Context(), DialectPostgres, dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		engines[i], err = quotaplex.NewEngine(policy, s.QuotaStore(), func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := engines[0].Activate(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	return engines, now
}

// Measure successful reservations separately so immediate errors cannot improve throughput.
func BenchmarkPostgresSharedQuotaAdmission(b *testing.B) {
	engines, now := sharedQuotaEngines(b, 1<<40)
	var next, failed atomic.Int64
	b.SetParallelism(4)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			n := next.Add(1)
			d := sqliteLinDemand(now, fmt.Sprintf("attempt-%d", n), "lender", 1)
			decision, err := engines[n%2].Admit(b.Context(), d)
			if isRetryablePGError(err) {
				failed.Add(1)
				continue
			}
			if err != nil || !decision.Allowed {
				b.Errorf("unexpected admission: %+v %v", decision, err)
				return
			}
		}
	})
	b.StopTimer()
	b.ReportMetric(float64(int64(b.N)-failed.Load())/b.Elapsed().Seconds(), "admitted/s")
	b.ReportMetric(float64(failed.Load())/float64(b.N), "conflicts/op")
}

func TestPostgresQuotaSharedBudget(t *testing.T) {
	const limit = 10
	engines, now := sharedQuotaEngines(t, limit)
	var decisions [16]bool
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range decisions {
		wg.Go(func() {
			<-start
			d := sqliteLinDemand(now, fmt.Sprintf("concurrent-%d", i), "lender", 1)
			decision, err := engines[i%2].Admit(t.Context(), d)
			if err != nil {
				t.Error(err)
				return
			}
			if decision.Allowed {
				decisions[i] = true
			} else if decision.Reason != quotaplex.ReasonBudgetExhausted {
				t.Errorf("unexpected denial: %+v", decision)
			}
		})
	}
	close(start)
	wg.Wait()
	var admitted int
	for i, allowed := range decisions {
		// Replay through the other pool. No grant may be lost or charged twice.
		d := sqliteLinDemand(now, fmt.Sprintf("concurrent-%d", i), "lender", 1)
		decision, err := engines[1-i%2].Admit(t.Context(), d)
		if err != nil || decision.Allowed != allowed {
			t.Fatalf("replay %d: %+v %v", i, decision, err)
		}
		if allowed {
			admitted++
		}
	}
	if admitted != limit {
		t.Errorf("admitted %d, want %d", admitted, limit)
	}
}

func TestSQLQuotaAdmissionIsolation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q quotaAdmissions
		take := func(tenant, key string) func() {
			release, err := q.acquire(t.Context(), tenant, []string{key})
			if err != nil {
				t.Fatal(err)
			}
			return release
		}
		release := take("tenant", "shared")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			unlock, err := q.acquire(ctx, "tenant", []string{"personal", "shared"})
			if unlock != nil {
				unlock()
			}
			done <- err
		}()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("overlapping admission did not wait: %v", err)
		default:
		}
		// No tenant-wide lock, cross-tenant lock, or partial lock held by a waiter.
		take("other", "shared")()
		take("tenant", "personal")()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		// Reversed lock sets must make progress without retaining a key per waiter.
		const waiters = 64
		for i := range waiters {
			keys := []string{"personal", "shared", "shared"}
			if i%2 == 0 {
				keys[0], keys[1] = keys[1], keys[0]
			}
			go func() {
				unlock, err := q.acquire(t.Context(), "tenant", keys)
				if unlock != nil {
					unlock()
				}
				done <- err
			}()
		}
		synctest.Wait()
		if len(q.busy) != 2 || q.busy[budgetCoordinate{"tenant", "shared"}].refs != waiters+1 {
			t.Fatalf("blocked requests retained %d coordinates", len(q.busy))
		}
		release()
		for range waiters {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		for i := range 1000 {
			take("tenant", fmt.Sprint(i))()
		}
		if len(q.busy) != 0 {
			t.Fatal("retained an idle budget coordinate")
		}
		if err := waitQuotaRetry(ctx, 1); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled backoff: %v", err)
		}
	})
}

func TestSQLQuotaAlternatingContentionYieldsToDatabase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q quotaAdmissions
		take := func(key string) func() {
			release, err := q.acquire(t.Context(), "tenant", []string{key})
			if err != nil || release == nil {
				t.Fatalf("single budget: %v", err)
			}
			return release
		}
		keys := []string{"a", "b"}
		held := []func(){take("a"), take("b")}
		done := make(chan bool, 1)
		go func() {
			release, err := q.acquire(t.Context(), "tenant", []string{"a", "b"})
			if release != nil {
				release()
			}
			done <- err == nil && release == nil
		}()
		synctest.Wait()
		for n := range maxBudgetWakeups {
			i := n % 2
			held[i]()
			synctest.Wait()
			held[i] = take(keys[i])
		}
		if !<-done {
			t.Fatal("alternating contention did not yield to the database")
		}
		held[0]()
		held[1]()
		if len(q.busy) != 0 {
			t.Fatal("fallback retained a budget slot")
		}
	})
}
