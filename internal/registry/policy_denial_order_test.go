package registry

import (
	"context"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

// The memory store lists denials as the SQL and Firestore stores do: newest
// timestamp first, ties broken by descending id, and the limit applied after
// ordering, whatever order the reporters delivered them in.
func TestMemoryStoreListsPolicyDenialsNewestFirstRegardlessOfArrival(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for _, d := range []models.PolicyDenial{
		{ID: "b", Timestamp: base},
		{ID: "late", Timestamp: base.Add(2 * time.Minute)},
		{ID: "a", Timestamp: base},
		{ID: "early", Timestamp: base.Add(-time.Minute)},
		{ID: "c", Timestamp: base},
	} {
		if err := s.AppendPolicyDenial(ctx, &d); err != nil {
			t.Fatal(err)
		}
	}

	ids := func(limit int) []string {
		t.Helper()
		got, err := s.ListPolicyDenials(ctx, limit)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(got))
		for i, d := range got {
			out[i] = d.ID
		}
		return out
	}
	assertIDs := func(got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("got %v, want %v", got, want)
			}
		}
	}
	assertIDs(ids(0), "late", "c", "b", "a", "early")
	assertIDs(ids(2), "late", "c")
	assertIDs(ids(10), "late", "c", "b", "a", "early")
}
