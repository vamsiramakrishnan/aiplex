package usageledger

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

func listAllIDs(t *testing.T, s *MemoryStore, limit int) []string {
	t.Helper()
	var ids []string
	q := Query{Limit: limit}
	for {
		page, err := s.List(context.Background(), "t", q)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Records {
			ids = append(ids, r.ID)
		}
		if page.NextCursor == "" {
			return ids
		}
		q.Cursor = page.NextCursor
	}
}

// Each source class keeps its own newest maxPer records, whatever the arrival
// order, and expired records are dropped on the next append.
func TestMemoryStoreSurvivorsPerSourceClass(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := base
	s := NewMemoryStore(WithMaxRecordsPerTenant(3), WithRetention(time.Hour), WithClock(func() time.Time { return now }))
	add := func(id, source string, offset int) error {
		at := base.Add(time.Duration(offset) * time.Second)
		return s.Append(ctx, Record{ID: id, TenantID: "t", StartedAt: at, FinishedAt: at, Plane: PlaneLLM, ModelID: "m", PrincipalID: "p", Status: StatusOK, Source: source, Requests: 1, Cost: UnknownCost()})
	}
	must := func(id, source string, offset int) {
		t.Helper()
		if err := add(id, source, offset); err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
	}
	// Managed and egress callout share one quota; reported has its own.
	must("m1", SourceManaged, 1)
	must("r1", SourceReported, 2)
	must("e2", SourceEgressCallout, 3)
	for i := 0; i < 5; i++ { // a reported flood, newer than all managed records
		must(fmt.Sprintf("flood%d", i), SourceReported, 10+i)
	}
	must("m3", SourceManaged, 4)
	must("m4", SourceManaged, 20)
	must("late", SourceManaged, 5)   // out of order, evicts e2
	must("tooold", SourceManaged, 0) // older than every survivor of a full class
	must("tie_b", SourceReported, 14)

	want := []string{"m4", "tie_b", "flood4", "flood3", "late", "m3"}
	for _, limit := range []int{1, 2, 100} {
		if got := listAllIDs(t, s, limit); !slices.Equal(got, want) {
			t.Fatalf("limit %d: survivors = %v, want %v", limit, got, want)
		}
	}
	for _, id := range want {
		if r, err := s.Get(ctx, "t", id); err != nil || r.ID != id {
			t.Fatalf("get %s: %v", id, err)
		}
		if err := add(id, SourceManaged, 30); !errors.Is(err, ErrConflict) {
			t.Fatalf("duplicate %s: %v", id, err)
		}
	}
	for _, id := range []string{"m1", "r1", "e2", "tooold", "flood0"} {
		if _, err := s.Get(ctx, "t", id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("evicted %s still readable: %v", id, err)
		}
	}
	must("e2", SourceEgressCallout, 21) // an evicted ID is free again

	// Cutoff moves to offset 14: the record exactly on it survives.
	now = base.Add(time.Hour + 14*time.Second)
	want = []string{"e2", "m4", "tie_b", "flood4"}
	if got := listAllIDs(t, s, 2); !slices.Equal(got, want) {
		t.Fatalf("readers must filter expired: %v, want %v", got, want)
	}
	must("fresh", SourceReported, 3600)
	now = base // rewinding the clock shows what was really pruned
	want = []string{"fresh", "e2", "m4", "tie_b", "flood4"}
	if got := listAllIDs(t, s, 100); !slices.Equal(got, want) {
		t.Fatalf("after pruning: %v, want %v", got, want)
	}
}

// Random arrival order and a moving clock, compared after every append with the
// rule itself: unexpired, newest maxPer per source class, newest first.
func TestMemoryStoreMatchesRetentionModel(t *testing.T) {
	const maxPer, retention = 20, 100 * time.Second
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	now := base
	s := NewMemoryStore(WithMaxRecordsPerTenant(maxPer), WithRetention(retention), WithClock(func() time.Time { return now }))
	rng := rand.New(rand.NewPCG(1, 2))
	var model []Record
	for step := range 3000 {
		now = now.Add(time.Duration(rng.IntN(3)) * time.Second)
		if step%500 == 499 {
			now = now.Add(2 * retention) // everything expires at once
		}
		at := now.Add(-time.Duration(rng.IntN(130)) * time.Second)
		source := []string{SourceManaged, SourceEgressCallout, SourceReported}[rng.IntN(3)]
		r := Record{ID: fmt.Sprintf("r%d", step), TenantID: "t", StartedAt: at, FinishedAt: at, Plane: PlaneLLM, ModelID: "m", PrincipalID: "p", Status: StatusOK, Source: source, Requests: 1, Cost: UnknownCost()}
		if err := s.Append(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		model = append(model, r)
		slices.SortFunc(model, func(a, b Record) int {
			if Less(a, b) {
				return -1
			}
			return 1
		})
		kept := map[bool]int{}
		model = slices.DeleteFunc(model, func(r Record) bool {
			class := IsAuthoritativeManagedSource(r.Source)
			if r.StartedAt.Before(now.Add(-retention)) || kept[class] >= maxPer {
				return true
			}
			kept[class]++
			return false
		})
		want := make([]string, len(model))
		for i := range model {
			want[i] = model[i].ID
		}
		if got := listAllIDs(t, s, 500); !slices.Equal(got, want) {
			t.Fatalf("step %d: got %v, want %v", step, got, want)
		}
	}
}
