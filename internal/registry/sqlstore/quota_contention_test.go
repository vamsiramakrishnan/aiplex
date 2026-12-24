package sqlstore

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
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
