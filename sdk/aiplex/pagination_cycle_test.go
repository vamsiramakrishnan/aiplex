package aiplex_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestUsagePagerRejectsCursorCycles(t *testing.T) {
	for _, start := range []string{"", "resume"} {
		t.Run("initial="+start, func(t *testing.T) {
			var calls atomic.Int32
			final := "a"
			if start != "" {
				final = start
			}
			cursors := []string{"a", "b", final, ""}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := int(calls.Add(1))
				cursor := ""
				if n <= len(cursors) {
					cursor = cursors[n-1]
				}
				fmt.Fprintf(w, `{"records":[{"id":"record-%d"}],"next_cursor":%q}`, n, cursor)
			}))
			defer srv.Close()
			pager := aiplex.NewClient(srv.URL).PageUsageRecords(aiplex.UsageRecordsQuery{Cursor: start})
			for i := 0; i < 4 && pager.Next(context.Background()); i++ {
			}
			if pager.Err() == nil || !strings.Contains(pager.Err().Error(), "pagination did not advance") {
				t.Fatalf("cursor cycle was not rejected: %v", pager.Err())
			}
			if calls.Load() != 3 {
				t.Fatalf("got %d calls, want 3 without refetching a visited cursor", calls.Load())
			}
		})
	}
}

func TestUsagePagerFollowsEmptyPagesWithCursors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `{"records":[],"next_cursor":"after-scan"}`)
			return
		}
		if r.URL.Query().Get("cursor") != "after-scan" {
			t.Errorf("lost the empty page's continuation cursor")
		}
		fmt.Fprint(w, `{"records":[{"id":"visible"}]}`)
	}))
	defer srv.Close()
	records, truncated, err := aiplex.NewClient(srv.URL).CollectUsageRecords(context.Background(), aiplex.UsageRecordsQuery{}, 0)
	if err != nil || truncated || len(records) != 1 || records[0].ID != "visible" || calls.Load() != 2 {
		t.Fatalf("records=%v truncated=%v err=%v calls=%d", records, truncated, err, calls.Load())
	}
}
