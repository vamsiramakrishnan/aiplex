package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// countingSQLStore counts the reads the gateway makes against the SQL resources
// store. It forwards the optional capabilities the SQL store has and the request
// path looks for (paging and kind fingerprints), so the handler takes the same
// code paths as with the bare store.
type countingSQLStore struct {
	resources.Store
	paged        resources.PagedStore
	fingerprints resources.KindFingerprinter

	gets, lists, fingerprintReads atomic.Int64
}

func (s *countingSQLStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	s.gets.Add(1)
	return s.Store.Get(ctx, tenant, kind, id)
}

func (s *countingSQLStore) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	s.lists.Add(1)
	return s.Store.List(ctx, tenant, kind)
}

func (s *countingSQLStore) ListPage(ctx context.Context, tenant, kind string, q resources.Query) (resources.Page, error) {
	s.lists.Add(1)
	return s.paged.ListPage(ctx, tenant, kind, q)
}

func (s *countingSQLStore) KindFingerprints(ctx context.Context, tenant string) (map[string]string, error) {
	s.fingerprintReads.Add(1)
	return s.fingerprints.KindFingerprints(ctx, tenant)
}

// BenchmarkGatewayModelCallSQLite is BenchmarkGatewayModelCall with the
// resources store and the usage ledger in one SQLite file, as a server with
// AIPLEX_SQLITE_PATH keeps them. Ledger writes run in the background while the
// next call reads. It also reports resource store reads per call: gets/op,
// lists/op (List and ListPage) and fingerprints/op (KindFingerprints queries).
func BenchmarkGatewayModelCallSQLite(b *testing.B) {
	f, store := newSQLiteGatewayFixture(b)
	b.ReportAllocs()
	for b.Loop() {
		if w := serveSQLiteCall(f); w.Code != http.StatusOK {
			b.Fatalf("call: %d %s", w.Code, w.Body)
		}
	}
	b.StopTimer()
	f.h.Ledger.Flush()
	store.report(b)
}

// BenchmarkGatewayModelCallSQLiteParallel is the same call made from
// GOMAXPROCS goroutines at once.
func BenchmarkGatewayModelCallSQLiteParallel(b *testing.B) {
	f, store := newSQLiteGatewayFixture(b)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if w := serveSQLiteCall(f); w.Code != http.StatusOK {
				b.Errorf("call: %d %s", w.Code, w.Body)
				return
			}
		}
	})
	b.StopTimer()
	f.h.Ledger.Flush()
	store.report(b)
}

func serveSQLiteCall(f *routeFixture) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/ap/r/v1/chat/completions", strings.NewReader(boundedHello))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	return w
}

func (s *countingSQLStore) report(b *testing.B) {
	n := float64(b.N)
	b.ReportMetric(float64(s.gets.Load())/n, "gets/op")
	b.ReportMetric(float64(s.lists.Load())/n, "lists/op")
	b.ReportMetric(float64(s.fingerprintReads.Load())/n, "fingerprints/op")
}

func newSQLiteGatewayFixture(b *testing.B) (*routeFixture, *countingSQLStore) {
	b.Helper()
	db, err := sqlstore.Open(b.Context(), sqlstore.DialectSQLite, filepath.Join(b.TempDir(), "aiplex.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := db.Close(); err != nil {
			b.Errorf("close store: %v", err)
		}
	})
	inner := db.ModuleResources()
	if _, ok := inner.(resources.VersionedStore); ok {
		b.Fatal("the SQL store now implements VersionedStore: forward it in countingSQLStore")
	}
	paged, ok := inner.(resources.PagedStore)
	if !ok {
		b.Fatal("the SQL store does not implement PagedStore")
	}
	fingerprints, ok := inner.(resources.KindFingerprinter)
	if !ok {
		b.Fatal("the SQL store does not implement KindFingerprinter")
	}
	store := &countingSQLStore{Store: inner, paged: paged, fingerprints: fingerprints}

	f := newRouteFixtureWithStores(b, nil, store, db.UsageLedger(24*time.Hour))
	f.model(AccessPointModel{Name: "m", Backends: backends("a/m")})
	if w := f.chat(boundedHello); w.Code != http.StatusOK {
		b.Fatalf("warm-up call: %d %s", w.Code, w.Body)
	}
	f.h.Ledger.Flush()
	store.gets.Store(0)
	store.lists.Store(0)
	store.fingerprintReads.Store(0)
	return f, store
}
