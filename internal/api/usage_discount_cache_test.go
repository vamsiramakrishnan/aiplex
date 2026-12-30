package api

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// countingDiscountStore counts List calls for the contract-discount kind and
// can be told to fail them. It keeps KindVersion from the embedded store, so
// the handler's version check still applies.
type countingDiscountStore struct {
	*resources.MemoryStore
	lists   int
	listErr error
}

func (s *countingDiscountStore) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	if kind == pricecatalog.KindContractDiscount {
		s.lists++
		if s.listErr != nil {
			return nil, s.listErr
		}
	}
	return s.MemoryStore.List(ctx, tenant, kind)
}

func discountTestHandler(tb testing.TB) (*ConnectedHandler, *countingDiscountStore) {
	tb.Helper()
	st := &countingDiscountStore{MemoryStore: resources.NewMemoryStore()}
	return &ConnectedHandler{Store: st}, st
}

// putDiscountTestRecord writes a discount with a compare-and-swap revision, so
// a second write to the same id is an update.
func putDiscountTestRecord(tb testing.TB, store *resources.MemoryStore, tenant string, d pricecatalog.ContractDiscount) {
	tb.Helper()
	raw, err := json.Marshal(d)
	if err != nil {
		tb.Fatal(err)
	}
	var rev uint64
	if existing, err := store.Get(context.Background(), tenant, pricecatalog.KindContractDiscount, d.ID); err == nil {
		rev = existing.Revision
	}
	if _, err := store.Put(context.Background(), resources.Record{
		TenantID: tenant,
		Kind:     pricecatalog.KindContractDiscount,
		ID:       d.ID,
		Spec:     raw,
	}, rev); err != nil {
		tb.Fatal(err)
	}
}

func discountTestRecord() usageledger.Record {
	return usageledger.Record{
		TenantID:   "tenant",
		Provider:   "provider",
		ResourceID: "surface",
		ModelID:    "model",
		StartedAt:  time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC),
	}
}

func discountTestGlobal(id, pct string) pricecatalog.ContractDiscount {
	return pricecatalog.ContractDiscount{
		ID:            id,
		EffectiveFrom: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		DiscountPct:   pct,
	}
}

func TestResolveRecordDiscountListsOncePerVersion(t *testing.T) {
	h, st := discountTestHandler(t)
	putDiscountTestRecord(t, st.MemoryStore, "tenant", discountTestGlobal("d1", "10"))
	rec := discountTestRecord()
	for i := range 10 {
		d, err := h.resolveRecordDiscount(context.Background(), nil, rec)
		if err != nil || d == nil || d.ID != "d1" {
			t.Fatalf("call %d: discount %+v err %v", i, d, err)
		}
	}
	if st.lists != 1 {
		t.Fatalf("contract-discount List calls for 10 unchanged calls: got %d want 1", st.lists)
	}
}

func TestResolveRecordDiscountSeesChangedDiscountOnNextCall(t *testing.T) {
	h, st := discountTestHandler(t)
	putDiscountTestRecord(t, st.MemoryStore, "tenant", discountTestGlobal("d1", "10"))
	rec := discountTestRecord()
	if d, err := h.resolveRecordDiscount(context.Background(), nil, rec); err != nil || d == nil || d.DiscountPct != "10" {
		t.Fatalf("first call: %+v err %v", d, err)
	}
	putDiscountTestRecord(t, st.MemoryStore, "tenant", discountTestGlobal("d1", "30"))
	d, err := h.resolveRecordDiscount(context.Background(), nil, rec)
	if err != nil || d == nil || d.DiscountPct != "30" {
		t.Fatalf("after update: %+v err %v; want pct 30", d, err)
	}
}

func TestResolveRecordDiscountSeesAddedDiscountOnNextCall(t *testing.T) {
	h, st := discountTestHandler(t)
	putDiscountTestRecord(t, st.MemoryStore, "tenant", discountTestGlobal("d1", "10"))
	rec := discountTestRecord()
	if d, err := h.resolveRecordDiscount(context.Background(), nil, rec); err != nil || d == nil || d.ID != "d1" {
		t.Fatalf("first call: %+v err %v", d, err)
	}
	specific := discountTestGlobal("d2", "25")
	specific.Provider = "provider"
	specific.SurfaceID = "surface"
	specific.ModelPrefix = "model"
	putDiscountTestRecord(t, st.MemoryStore, "tenant", specific)
	d, err := h.resolveRecordDiscount(context.Background(), nil, rec)
	if err != nil || d == nil || d.ID != "d2" {
		t.Fatalf("after add: %+v err %v; want d2 (the more specific discount)", d, err)
	}
}

func TestResolveRecordDiscountStoreErrorIsNotCached(t *testing.T) {
	h, st := discountTestHandler(t)
	putDiscountTestRecord(t, st.MemoryStore, "tenant", discountTestGlobal("d1", "10"))
	rec := discountTestRecord()
	st.listErr = errors.New("store down")
	if d, err := h.resolveRecordDiscount(context.Background(), nil, rec); err == nil || d != nil {
		t.Fatalf("store error: discount %+v err %v; want error and no discount", d, err)
	}
	st.listErr = nil
	d, err := h.resolveRecordDiscount(context.Background(), nil, rec)
	if err != nil || d == nil || d.ID != "d1" {
		t.Fatalf("after store recovers: %+v err %v", d, err)
	}
}

func TestResolveRecordDiscountDecodeErrorIsNotCached(t *testing.T) {
	h, st := discountTestHandler(t)
	if _, err := st.MemoryStore.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     pricecatalog.KindContractDiscount,
		ID:       "d1",
		Spec:     []byte(`{"id":"d1","bogus":true}`),
	}, 0); err != nil {
		t.Fatal(err)
	}
	rec := discountTestRecord()
	if d, err := h.resolveRecordDiscount(context.Background(), nil, rec); err == nil || d != nil {
		t.Fatalf("invalid stored spec: discount %+v err %v; want error", d, err)
	}
	putDiscountTestRecord(t, st.MemoryStore, "tenant", discountTestGlobal("d1", "10"))
	d, err := h.resolveRecordDiscount(context.Background(), nil, rec)
	if err != nil || d == nil || d.DiscountPct != "10" {
		t.Fatalf("after fixing the spec: %+v err %v", d, err)
	}
}

func TestResolveRecordDiscountCallerCannotChangeCachedDiscounts(t *testing.T) {
	h, st := discountTestHandler(t)
	putDiscountTestRecord(t, st.MemoryStore, "tenant", discountTestGlobal("d1", "10"))
	rec := discountTestRecord()
	first, err := h.resolveRecordDiscount(context.Background(), nil, rec)
	if err != nil || first == nil {
		t.Fatalf("first call: %+v err %v", first, err)
	}
	end := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	first.DiscountPct = "99"
	first.EffectiveTo = &end
	cached := h.discountCache.entries["tenant"].records
	if len(cached) != 1 || cached[0].DiscountPct != "10" || cached[0].EffectiveTo != nil {
		t.Fatalf("caller change reached the cache: %+v", cached)
	}
	next, err := h.resolveRecordDiscount(context.Background(), nil, rec)
	if err != nil || next == nil || next.DiscountPct != "10" || next.EffectiveTo != nil {
		t.Fatalf("next caller saw a changed discount: %+v err %v", next, err)
	}
}

func TestCachedKindHoldsAtMostMaxTenants(t *testing.T) {
	h, st := discountTestHandler(t)
	ctx := context.Background()
	fill := func(tenant string) {
		t.Helper()
		putDiscountTestRecord(t, st.MemoryStore, tenant, discountTestGlobal("d-"+tenant, "10"))
		got, err := cachedKind(ctx, h, &h.discountCache, tenant, pricecatalog.KindContractDiscount, h.loadContractDiscounts)
		if err != nil || len(got) != 1 || got[0].ID != "d-"+tenant {
			t.Fatalf("tenant %s: discounts %+v err %v", tenant, got, err)
		}
		if n := len(h.discountCache.entries); n > maxKindCacheTenants {
			t.Fatalf("cache holds %d tenants, bound is %d", n, maxKindCacheTenants)
		}
	}
	for i := range maxKindCacheTenants {
		fill("t" + strconv.Itoa(i))
	}
	if n := len(h.discountCache.entries); n != maxKindCacheTenants {
		t.Fatalf("full cache holds %d tenants, want %d", n, maxKindCacheTenants)
	}
	fill("new")
	if n := len(h.discountCache.entries); n != 1 {
		t.Fatalf("after one more tenant the cache holds %d, want 1", n)
	}
	rec := discountTestRecord()
	rec.TenantID = "t0"
	before := st.lists
	d, err := h.resolveRecordDiscount(ctx, nil, rec)
	if err != nil || d == nil || d.ID != "d-t0" || d.DiscountPct != "10" {
		t.Fatalf("dropped tenant: discount %+v err %v", d, err)
	}
	if got := st.lists - before; got != 1 {
		t.Fatalf("List calls for a dropped tenant: got %d want 1", got)
	}
}

func BenchmarkResolveRecordDiscount(b *testing.B) {
	h, st := discountTestHandler(b)
	putDiscountTestRecord(b, st.MemoryStore, "tenant", discountTestGlobal("d1", "10"))
	for _, id := range []string{"d2", "d3", "d4"} {
		other := discountTestGlobal(id, "5")
		other.Provider = "other-provider"
		putDiscountTestRecord(b, st.MemoryStore, "tenant", other)
	}
	rec := discountTestRecord()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := h.resolveRecordDiscount(context.Background(), nil, rec); err != nil {
			b.Fatal(err)
		}
	}
}
