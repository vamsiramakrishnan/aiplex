package resources

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestResourcePagesAreScopedOrderedAndTombstoneSafe(t *testing.T) {
	s := NewMemoryStore()
	ctx := context.Background()
	for _, id := range []string{"c", "a", "b", "e", "d"} {
		if _, err := s.Put(ctx, Record{TenantID: "one", Kind: "thing", ID: id, Spec: json.RawMessage(`{}`)}, 0); err != nil {
			t.Fatal(err)
		}
	}
	s.Delete(ctx, "one", "thing", "b", 1)
	s.Put(ctx, Record{TenantID: "two", Kind: "thing", ID: "foreign", Spec: json.RawMessage(`{}`)}, 0)
	var ids []string
	q := Query{Limit: 2}
	for {
		page, err := ListPage(ctx, s, "one", "thing", q)
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range page.Records {
			ids = append(ids, record.ID)
		}
		if page.NextCursor == "" {
			break
		}
		if _, err := ListPage(ctx, s, "two", "thing", Query{Cursor: page.NextCursor}); !errors.Is(err, ErrInvalidQuery) {
			t.Fatalf("cross-tenant cursor accepted: %v", err)
		}
		q.Cursor = page.NextCursor
	}
	if !reflect.DeepEqual(ids, []string{"a", "c", "d", "e"}) {
		t.Fatal(ids)
	}
}

func TestMutationPreconditionsRejectAmbiguousTags(t *testing.T) {
	for _, values := range [][]string{{""}, {"01"}, {"+1"}, {"-1"}, {"*"}, {"W/\"1\""}, {"1,2"}, {"1", "2"}, {"9223372036854775808"}, {"\"1"}, {"1\""}} {
		if _, err := ParseIfMatch(values); !errors.Is(err, ErrInvalidPrecondition) {
			t.Fatalf("accepted %q: %v", values, err)
		}
	}
	for _, values := range [][]string{nil, {"0"}, {"\"0\""}} {
		p, err := ParseIfMatch(values)
		if err != nil || !p.IsCreateOnly() || !p.Matches(0) {
			t.Fatalf("create %q: %+v %v", values, p, err)
		}
	}
	p, err := ParseIfMatch([]string{"\"12\""})
	if err != nil || !p.Matches(12) || p.Matches(11) {
		t.Fatal(p, err)
	}
	fence, err := MatchGeneration(7)
	if err != nil || !fence.Matches(7) || fence.Matches(8) {
		t.Fatal(fence, err)
	}
	if _, err := ParseGeneration(-2); err == nil {
		t.Fatal("invalid negative generation accepted")
	}
	if !BootstrapGeneration().Matches(9) {
		t.Fatal("explicit bootstrap fence rejected")
	}
}
