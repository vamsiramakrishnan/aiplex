package roster

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type noListSeatStore struct {
	*resources.MemoryStore
	listCalls atomic.Int64
}

func (s *noListSeatStore) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	s.listCalls.Add(1)
	return nil, errors.New("unexpected Store.List scan")
}

func (s *noListSeatStore) ListPage(ctx context.Context, tenant, kind string, q resources.Query) (resources.Page, error) {
	return s.MemoryStore.ListPage(ctx, tenant, kind, q)
}

func (s *noListSeatStore) ApplyBatch(ctx context.Context, tenant, kind string, ops []resources.BatchOp) ([]resources.Record, error) {
	return s.MemoryStore.ApplyBatch(ctx, tenant, kind, ops)
}

func TestSeatValidationAndActiveWindows(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	from := now.Add(-time.Hour)
	until := now.Add(time.Hour)

	active := Seat{
		RosterID:       "default",
		PrincipalID:    "principal:alice",
		DisplayName:    "Alice",
		Email:          "alice@example.com",
		Department:     "eng",
		Tier:           "enterprise",
		Status:         StatusActive,
		EffectiveFrom:  &from,
		EffectiveUntil: &until,
	}
	if err := active.Validate(); err != nil {
		t.Fatalf("valid active seat: %v", err)
	}
	if !active.ActiveAt(now) {
		t.Fatal("expected seat to be active inside window")
	}
	if active.ActiveAt(from.Add(-time.Second)) {
		t.Fatal("expected seat to be inactive before effective_from")
	}
	if active.ActiveAt(until) {
		t.Fatal("expected seat to be inactive at effective_until boundary")
	}

	inactive := active
	inactive.Status = StatusInactive
	if inactive.ActiveAt(now) {
		t.Fatal("expected inactive status seat not to be active")
	}

	if err := (Seat{RosterID: "../bad", PrincipalID: "alice"}).Validate(); err == nil {
		t.Fatal("expected invalid roster_id rejection")
	}
	if err := (Seat{RosterID: "default", PrincipalID: " alice "}).Validate(); err == nil {
		t.Fatal("expected untrimmed principal_id rejection")
	}
	badUntil := from.Add(-time.Minute)
	if err := (Seat{RosterID: "default", PrincipalID: "alice", EffectiveFrom: &from, EffectiveUntil: &badUntil}).Validate(); err == nil {
		t.Fatal("expected effective_until < effective_from rejection")
	}
}

func TestLoadActiveSeatsPrefixIsolationAndNoFullList(t *testing.T) {
	ctx := context.Background()
	mem := resources.NewMemoryStore()
	spy := &noListSeatStore{MemoryStore: mem}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	seed := func(rosterID string, seats []Seat) {
		var ops []resources.BatchOp
		for _, s := range seats {
			raw, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			ops = append(ops, resources.BatchOp{
				Record: resources.Record{
					TenantID: "acme",
					Kind:     KindSeat,
					ID:       SeatResourceID(rosterID, s.PrincipalID),
					Spec:     raw,
				},
				Unconditional: true,
			})
		}
		if _, err := resources.ApplyChunkedBatch(ctx, spy, "acme", KindSeat, ops); err != nil {
			t.Fatal(err)
		}
	}

	future := now.Add(2 * time.Hour)
	seed("default", []Seat{
		{RosterID: "default", PrincipalID: "principal:charlie", Status: StatusActive},
		{RosterID: "default", PrincipalID: "principal:alice", Status: StatusActive},
		{RosterID: "default", PrincipalID: "principal:inactive", Status: StatusInactive},
		{RosterID: "default", PrincipalID: "principal:future", Status: StatusActive, EffectiveFrom: &future},
	})
	seed("contractors", []Seat{
		{RosterID: "contractors", PrincipalID: "principal:contractor-1", Status: StatusActive},
	})

	got, err := LoadActiveSeats(ctx, spy, "acme", "default", now)
	if err != nil {
		t.Fatalf("LoadActiveSeats: %v", err)
	}
	if len(got) != 2 || got[0].PrincipalID != "principal:alice" || got[1].PrincipalID != "principal:charlie" {
		t.Fatalf("unexpected active default seats: %+v", got)
	}

	// Test pagination across multi-page roster without full-tenant List.
	var bulkSeats []Seat
	for i := 0; i < 5; i++ {
		bulkSeats = append(bulkSeats, Seat{RosterID: "paged", PrincipalID: fmt.Sprintf("principal:u-%02d", i), Status: StatusActive})
	}
	seed("paged", bulkSeats)
	p1, s1, err := ListSeatsPage(ctx, spy, "acme", "paged", resources.Query{Limit: 3})
	if err != nil || len(s1) != 3 || p1.NextCursor == "" {
		t.Fatalf("page 1 = (len=%d, cursor=%q, err=%v)", len(s1), p1.NextCursor, err)
	}
	p2, s2, err := ListSeatsPage(ctx, spy, "acme", "paged", resources.Query{Limit: 3, Cursor: p1.NextCursor})
	if err != nil || len(s2) != 2 || p2.NextCursor != "" {
		t.Fatalf("page 2 = (len=%d, cursor=%q, err=%v)", len(s2), p2.NextCursor, err)
	}
	if calls := spy.listCalls.Load(); calls != 0 {
		t.Fatalf("expected 0 Store.List calls, got %d", calls)
	}
}
