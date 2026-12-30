package usageledger

import (
	"context"
	"strconv"
	"testing"
	"time"
)

func benchRecord(i int, base time.Time) Record {
	at := base.Add(time.Duration(i) * time.Millisecond)
	return Record{ID: "ul_" + strconv.Itoa(i), TenantID: "t", StartedAt: at, FinishedAt: at, Plane: PlaneLLM, ModelID: "m", PrincipalID: "p", Status: StatusOK, Source: SourceManaged, Requests: 1, Cost: UnknownCost()}
}

// seedMemoryStore stores records 0..n-1 directly.
func seedMemoryStore(s *MemoryStore, n int, base time.Time) {
	t, ids := &tenantRecords{}, map[string]bool{}
	for i := range n {
		r := benchRecord(i, base)
		t.managed.insert(r, s.maxPer)
		ids[r.ID] = true
	}
	s.tenants["t"], s.ids["t"] = t, ids
}

// BenchmarkMemoryStoreAppend appends newer records to a tenant already at its
// bound, so every append also evicts the oldest record.
func BenchmarkMemoryStoreAppend(b *testing.B) {
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	for _, n := range []int{1_000, 100_000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			ctx := context.Background()
			s := NewMemoryStore(WithMaxRecordsPerTenant(n), WithClock(func() time.Time { return base }))
			seedMemoryStore(s, n, base)
			i := n
			b.ReportAllocs()
			for b.Loop() {
				if err := s.Append(ctx, benchRecord(i, base)); err != nil {
					b.Fatal(err)
				}
				i++
			}
		})
	}
}
