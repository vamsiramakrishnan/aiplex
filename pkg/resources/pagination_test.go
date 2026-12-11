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

func TestPrefixUpperBoundUTF8AndSurrogates(t *testing.T) {
	cases := []struct {
		prefix string
		want   string
		ok     bool
	}{
		{"", "", false},
		{"\xff", "", false},
		{"budget:b1/", "budget:b10", true},
		{"café", "cafê", true},
		{"\U0010FFFF", "", false},
		{"a\U0010FFFF", "b", true},
		{string(rune(0xD7FF)), string(rune(0xE000)), true},
	}
	for _, tc := range cases {
		got, ok := PrefixUpperBound(tc.prefix)
		if got != tc.want || ok != tc.ok {
			t.Errorf("PrefixUpperBound(%q) = (%q, %v), want (%q, %v)", tc.prefix, got, ok, tc.want, tc.ok)
		}
	}
}

func TestPrefixPaginationIsolatesPrefixesAndRejectsMismatchedCursors(t *testing.T) {
	s := NewMemoryStore()
	ctx := context.Background()
	for _, id := range []string{"budget:a/1", "budget:a/2", "budget:a/3", "budget:ab/1", "budget:b/1", "café/α", "café/β"} {
		if _, err := s.Put(ctx, Record{TenantID: "t1", Kind: "adj", ID: id, Spec: json.RawMessage(`{}`)}, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Delete(ctx, "t1", "adj", "budget:a/2", 1); err != nil {
		t.Fatal(err)
	}

	var got []string
	q := Query{Limit: 1, Prefix: "budget:a/"}
	for {
		page, err := ListPage(ctx, s, "t1", "adj", q)
		if err != nil {
			t.Fatal(err)
		}
		for _, rec := range page.Records {
			got = append(got, rec.ID)
		}
		if page.NextCursor == "" {
			break
		}
		// Cursor from budget:a/ must be rejected for different prefix or empty prefix.
		if _, err := ListPage(ctx, s, "t1", "adj", Query{Cursor: page.NextCursor, Prefix: "budget:b/"}); !errors.Is(err, ErrInvalidQuery) {
			t.Fatalf("expected ErrInvalidQuery for cross-prefix cursor, got %v", err)
		}
		if _, err := ListPage(ctx, s, "t1", "adj", Query{Cursor: page.NextCursor}); !errors.Is(err, ErrInvalidQuery) {
			t.Fatalf("expected ErrInvalidQuery for unprefixed cursor, got %v", err)
		}
		q.Cursor = page.NextCursor
	}
	if !reflect.DeepEqual(got, []string{"budget:a/1", "budget:a/3"}) {
		t.Fatalf("prefix page IDs = %v, want [budget:a/1 budget:a/3]", got)
	}

	utf8Page, err := ListPage(ctx, s, "t1", "adj", Query{Prefix: "café/"})
	if err != nil || len(utf8Page.Records) != 2 || utf8Page.Records[0].ID != "café/α" || utf8Page.Records[1].ID != "café/β" {
		t.Fatalf("UTF-8 prefix page got %+v err=%v", utf8Page, err)
	}
}
