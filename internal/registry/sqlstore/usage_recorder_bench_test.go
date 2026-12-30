package sqlstore

import (
	"context"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// BenchmarkSQLiteRecorderConcurrentSubmit submits from many goroutines to a
// Recorder over a database file. The time includes the final Flush.
func BenchmarkSQLiteRecorderConcurrentSubmit(b *testing.B) {
	s, err := Open(context.Background(), DialectSQLite, filepath.Join(b.TempDir(), "usage.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var failed, next atomic.Int64
	recorder := usageledger.NewRecorder(s.UsageLedger(usageTestRetention),
		usageledger.WithErrorHandler(func(usageledger.Record, error) { failed.Add(1) }))
	at := usageTestTime
	b.ReportAllocs()
	b.SetParallelism(32)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			id := fmt.Sprintf("rec-%09d", next.Add(1))
			recorder.Submit(context.Background(), func(context.Context) (usageledger.Record, error) {
				return contractUsage(id, at), nil
			})
		}
	})
	recorder.Flush()
	b.StopTimer()
	if n := failed.Load(); n != 0 {
		b.Fatalf("%d writes failed", n)
	}
}

// The Recorder groups writes on SQLite only.
func TestUsageLedgerGroupWritesBySQLDialect(t *testing.T) {
	for dialect, want := range map[Dialect]bool{DialectSQLite: true, DialectPostgres: false} {
		ledger := (&Store{dialect: dialect}).UsageLedger(usageTestRetention)
		if got := ledger.(usageledger.GroupWriteAdvisor).GroupWrites(); got != want {
			t.Errorf("%s: GroupWrites() = %v, want %v", dialect, got, want)
		}
	}
}
