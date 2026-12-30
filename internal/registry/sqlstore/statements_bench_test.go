package sqlstore

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// BenchmarkSQLiteModelCallStatements measures each query a model call runs
// against a SQLite file.
func BenchmarkSQLiteModelCallStatements(b *testing.B) {
	ctx := context.Background()
	s, err := Open(ctx, DialectSQLite, filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close() })
	store := s.ModuleResources()
	rec := resources.Record{TenantID: "acme", Kind: "model-surface", ID: "a", Spec: json.RawMessage(`{"a":1}`)}
	if _, err := store.Put(ctx, rec, 0); err != nil {
		b.Fatal(err)
	}
	b.Run("Get", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := store.Get(ctx, "acme", "model-surface", "a"); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("ListPage", func(b *testing.B) {
		paged := store.(resources.PagedStore)
		b.ReportAllocs()
		for b.Loop() {
			if _, err := paged.ListPage(ctx, "acme", "model-surface", resources.Query{Limit: 100}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("KindFingerprints", func(b *testing.B) {
		reader := store.(resources.KindFingerprinter)
		b.ReportAllocs()
		for b.Loop() {
			if _, err := reader.KindFingerprints(ctx, "acme"); err != nil {
				b.Fatal(err)
			}
		}
	})
	appended := 0 // across -count runs, which share the database
	b.Run("UsageAppend", func(b *testing.B) {
		ledger := s.UsageLedger(time.Hour)
		at := time.Now().UTC()
		b.ReportAllocs()
		for b.Loop() {
			appended++
			if err := ledger.Append(ctx, contractUsage(fmt.Sprintf("row-%d", appended), at)); err != nil {
				b.Fatal(err)
			}
		}
	})
}
