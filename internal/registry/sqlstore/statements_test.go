package sqlstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func openStatementStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), DialectSQLite, filepath.Join(t.TempDir(), "statements.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func cachedStatements(s *Store) int {
	s.statements.mu.RLock()
	defer s.statements.mu.RUnlock()
	return len(s.statements.bySQL)
}

// modelCallQueries runs each query of a model call once.
func modelCallQueries(ctx context.Context, s *Store, usageID string) error {
	store := s.ModuleResources()
	if _, err := store.Get(ctx, "acme", "model-surface", "a"); err != nil {
		return fmt.Errorf("get: %w", err)
	}
	if _, err := store.(resources.PagedStore).ListPage(ctx, "acme", "model-surface", resources.Query{}); err != nil {
		return fmt.Errorf("list: %w", err)
	}
	if _, err := store.(resources.KindFingerprinter).KindFingerprints(ctx, "acme"); err != nil {
		return fmt.Errorf("fingerprints: %w", err)
	}
	return s.UsageLedger(time.Hour).Append(ctx, contractUsage(usageID, time.Now().UTC()))
}

func TestSQLiteStatementsArePreparedOnceAndSeeWrites(t *testing.T) {
	ctx := context.Background()
	s := openStatementStore(t)
	store := s.ModuleResources()
	rec := resources.Record{TenantID: "acme", Kind: "model-surface", ID: "a", Spec: json.RawMessage(`{"n":1}`)}
	saved, err := store.Put(ctx, rec, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Concurrent first use: several callers may prepare the same text at once.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if err := modelCallQueries(ctx, s, fmt.Sprintf("first-%d", i)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := cachedStatements(s); got != 4 {
		t.Fatalf("cached statements = %d, want 4", got)
	}
	// A replaced connection gets the statements prepared again.
	s.db.SetMaxIdleConns(0)
	s.db.SetMaxIdleConns(1)
	rec.Spec = json.RawMessage(`{"n":2}`)
	if _, err := store.Put(ctx, rec, saved.Revision); err != nil {
		t.Fatal(err)
	}
	if err := modelCallQueries(ctx, s, "second"); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, "acme", "model-surface", "a")
	if err != nil || got.Revision != 2 || string(got.Spec) != `{"n":2}` {
		t.Fatalf("after update: %+v %v", got, err)
	}
	if err := modelCallQueries(ctx, s, "second"); !errors.Is(err, usageledger.ErrConflict) {
		t.Fatalf("repeated usage id: %v, want ErrConflict", err)
	}
	if err := modelCallQueries(ctx, s, "third"); err != nil {
		t.Fatalf("after a refused insert: %v", err)
	}
	if got := cachedStatements(s); got != 4 {
		t.Fatalf("cached statements = %d, want 4", got)
	}
}

func TestSQLiteStatementCacheBoundFailureAndClose(t *testing.T) {
	ctx := context.Background()
	s := openStatementStore(t)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if stmt := s.statement(cancelled, "SELECT 1"); stmt != nil || cachedStatements(s) != 0 {
		t.Fatal("a failed prepare was kept")
	}
	first := s.statement(ctx, "SELECT 0")
	if first == nil || s.statement(ctx, "SELECT 0") != first {
		t.Fatal("the statement was not reused")
	}
	for i := 1; i < maxCachedStatements+5; i++ {
		var got int
		if err := (preparedDB{s}).QueryRowContext(ctx, fmt.Sprintf("SELECT %d", i)).Scan(&got); err != nil || got != i {
			t.Fatalf("query %d: %d %v", i, got, err)
		}
	}
	if got := cachedStatements(s); got != maxCachedStatements {
		t.Fatalf("cached statements = %d, want %d", got, maxCachedStatements)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := first.QueryContext(ctx); err == nil {
		t.Fatal("Close left the statement open")
	}
	if s.statement(ctx, "SELECT 0") != nil || cachedStatements(s) != 0 {
		t.Fatal("a closed store prepared a statement")
	}
}
