package api

import (
	"context"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// readCountingStore counts Get calls by record kind.
type readCountingStore struct {
	resources.Store
	mu     sync.Mutex
	reads  map[string]int
	traces []string
}

func (s *readCountingStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	pcs := make([]uintptr, 12)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	var trace strings.Builder
	trace.WriteString(kind + "/" + id + ":")
	for {
		f, more := frames.Next()
		if strings.Contains(f.File, "/internal/api/") {
			trace.WriteString(" " + f.File[strings.LastIndex(f.File, "/")+1:] + ":" + strconv.Itoa(f.Line))
		}
		if !more {
			break
		}
	}
	s.mu.Lock()
	s.reads[kind]++
	s.traces = append(s.traces, trace.String())
	s.mu.Unlock()
	return s.Store.Get(ctx, tenant, kind, id)
}

// The optional store capabilities are forwarded, or the caches that depend on
// them would be off and the count would not be the one production has.
type versionedCountingStore struct {
	*readCountingStore
	resources.VersionedStore
}

func (s versionedCountingStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	return s.readCountingStore.Get(ctx, tenant, kind, id)
}

type fingerprintCountingStore struct {
	versionedCountingStore
	resources.KindFingerprinter
}

func wrapReadCounting(inner resources.Store) (resources.Store, *readCountingStore) {
	counting := &readCountingStore{Store: inner, reads: map[string]int{}}
	versioned, ok := inner.(resources.VersionedStore)
	if !ok {
		return counting, counting
	}
	wrapped := versionedCountingStore{counting, versioned}
	if fp, ok := inner.(resources.KindFingerprinter); ok {
		return fingerprintCountingStore{wrapped, fp}, counting
	}
	return wrapped, counting
}

// TestModelCallStoreReads pins how often one non-streaming model call reads
// the access point and the model surface. Each read is a database round trip.
func TestModelCallStoreReads(t *testing.T) {
	f := newRouteFixture(t)
	f.model(AccessPointModel{Name: "m", SurfaceRef: "a", NativeModel: "m"})
	// One call first, so that the reads of cold caches are not counted.
	const body = `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	if w := f.chat(body); w.Code != http.StatusOK {
		t.Fatalf("warm-up call = %d %s", w.Code, w.Body)
	}
	f.h.Ledger.Flush() // the ledger writer reads the store too
	store, counting := wrapReadCounting(f.h.Store)
	f.h.Store = store
	const calls = 10
	for range calls {
		if w := f.chat(body); w.Code != http.StatusOK {
			t.Fatalf("call = %d %s", w.Code, w.Body)
		}
	}
	f.h.Ledger.Flush()
	counting.mu.Lock()
	defer counting.mu.Unlock()
	t.Logf("reads in %d calls: %v", calls, counting.reads)
	for _, trace := range counting.traces[len(counting.traces)-len(counting.traces)/calls:] {
		t.Log(trace)
	}
	for kind, want := range map[string]int{AccessPointKind: 5, "model-surface": 1} {
		if got := counting.reads[kind]; got != want*calls {
			t.Errorf("%s reads per call = %v, want %d", kind, float64(got)/calls, want)
		}
	}
}

// BenchmarkPlainModelCall is one non-streaming chat completion of a model with
// one surface (surface_ref), which takes the unrouted path. The store-1ms case
// adds 1ms to each read, to stand for a database round trip.
func BenchmarkPlainModelCall(b *testing.B) {
	for _, delay := range []time.Duration{0, time.Millisecond} {
		b.Run("store-"+delay.String(), func(b *testing.B) {
			f := newRouteFixture(b)
			f.model(AccessPointModel{Name: "m", SurfaceRef: "a", NativeModel: "m"})
			if delay > 0 {
				f.h.Store, _ = wrapReadCounting(slowReadStore{f.h.Store, delay})
			}
			if w := f.chat(boundedHello); w.Code != http.StatusOK {
				b.Fatalf("warm-up call: %d %s", w.Code, w.Body)
			}
			b.ReportAllocs()
			for b.Loop() {
				if w := f.chat(boundedHello); w.Code != http.StatusOK {
					b.Fatalf("call: %d %s", w.Code, w.Body)
				}
			}
			b.StopTimer()
			f.h.Ledger.Flush()
		})
	}
}

// slowReadStore delays every Get. It has the capabilities of the memory store.
type slowReadStore struct {
	resources.Store
	delay time.Duration
}

func (s slowReadStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	time.Sleep(s.delay)
	return s.Store.Get(ctx, tenant, kind, id)
}

func (s slowReadStore) KindVersion(tenant, kind string) uint64 {
	return s.Store.(resources.VersionedStore).KindVersion(tenant, kind)
}

// A surface read handed down the call is used for the same tenant and surface
// only, and by one NativeModel only: after that the store is read, so an edit
// is seen.
func TestSurfaceReadIsHandedDownOnce(t *testing.T) {
	f := newRouteFixture(t)
	ctx := context.Background()
	_, read, err := f.h.backendSurface(ctx, "tenant", "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	edited := read.record
	if _, err := f.store.Put(ctx, edited, edited.Revision); err != nil {
		t.Fatal(err)
	}
	handed := withSurfaceRead(ctx, read)
	revision := func(get func(context.Context, string, string) (resources.Record, error), tenant, id string) uint64 {
		record, err := get(handed, tenant, id)
		if err != nil {
			return 0
		}
		return record.Revision
	}
	old := read.record.Revision
	if got := revision(f.h.handedModelSurface, "other", "a"); got != 0 {
		t.Errorf("another tenant got revision %d", got)
	}
	for _, get := range []func(context.Context, string, string) (resources.Record, error){f.h.handedModelSurface, f.h.takeModelSurface} {
		if record, err := get(handed, "tenant", "b"); err != nil || record.ID != "b" {
			t.Errorf("surface b = record %q, %v; want b from the store", record.ID, err)
		}
	}
	if got := revision(f.h.handedModelSurface, "tenant", "a"); got != old {
		t.Errorf("first step = revision %d, want the handed %d", got, old)
	}
	if got := revision(f.h.takeModelSurface, "tenant", "a"); got != old {
		t.Errorf("NativeModel = revision %d, want the handed %d", got, old)
	}
	for _, get := range []func(context.Context, string, string) (resources.Record, error){f.h.handedModelSurface, f.h.takeModelSurface} {
		if got := revision(get, "tenant", "a"); got <= old {
			t.Errorf("after the take = revision %d, want the stored one", got)
		}
	}
}
