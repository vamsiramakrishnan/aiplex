package pagination

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func testLimits() Limits { return Limits{PageSize: 2, MaxPages: 10, MaxRecords: 20, MaxScanned: 100} }

func TestWalkEmptyPagesAndLookahead(t *testing.T) {
	pages := map[string]Page[int]{"": {NextCursor: "a", Scanned: 4}, "a": {Records: []int{1, 2}, NextCursor: "b", Scanned: 3}, "b": {Records: []int{3}, Scanned: 1}}
	var visited []int
	result, err := Walk(context.Background(), "", testLimits(), func(_ context.Context, cursor string, _ int) (Page[int], error) { return pages[cursor], nil }, func(_ context.Context, records []int) error { visited = append(visited, records...); return nil })
	if err != nil || !result.Complete || result.Pages != 3 || result.Scanned != 8 || !reflect.DeepEqual(visited, []int{1, 2, 3}) {
		t.Fatalf("result=%+v records=%v err=%v", result, visited, err)
	}
}

func TestWalkRejectsCyclesBeforeVisitingDuplicatePage(t *testing.T) {
	for _, cycle := range []map[string]string{{"": "a", "a": "a"}, {"": "a", "a": "b", "b": "a"}} {
		visits := 0
		_, err := Walk(context.Background(), "", testLimits(), func(_ context.Context, cursor string, _ int) (Page[int], error) {
			return Page[int]{NextCursor: cycle[cursor]}, nil
		}, func(context.Context, []int) error { visits++; return nil })
		if !errors.Is(err, ErrCursorCycle) || visits != len(cycle)-1 {
			t.Fatalf("visits=%d err=%v", visits, err)
		}
	}
}

func TestWalkBudgetsAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limits Limits
		page   Page[int]
		reason string
	}{
		{"records", Limits{2, 10, 2, 100}, Page[int]{Records: []int{1, 2}, NextCursor: "next"}, "record_limit"},
		{"scans", Limits{2, 10, 20, 4}, Page[int]{Scanned: 4, NextCursor: "next"}, "scan_limit"},
		{"pages", Limits{2, 1, 20, 100}, Page[int]{NextCursor: "next"}, "page_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Walk(context.Background(), "", tc.limits, func(context.Context, string, int) (Page[int], error) { return tc.page, nil }, func(context.Context, []int) error { return nil })
			if err != nil || result.Complete || result.Reason != tc.reason || result.NextCursor != "next" {
				t.Fatalf("%+v %v", result, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	_, err := Walk(ctx, "", testLimits(), func(context.Context, string, int) (Page[int], error) {
		cancel()
		return Page[int]{Records: []int{1}}, nil
	}, func(context.Context, []int) error { t.Fatal("visited after cancellation"); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestWalkRecordBoundRequestsOnlyRemainingItems(t *testing.T) {
	var sizes []int
	limits := testLimits()
	limits.MaxRecords = 3
	result, err := Walk(context.Background(), "", limits, func(_ context.Context, cursor string, size int) (Page[int], error) {
		sizes = append(sizes, size)
		if cursor == "" {
			return Page[int]{Records: []int{1, 2}, NextCursor: "two"}, nil
		}
		return Page[int]{Records: []int{3}, NextCursor: "three"}, nil
	}, func(context.Context, []int) error { return nil })
	if err != nil || result.Records != 3 || !reflect.DeepEqual(sizes, []int{2, 1}) {
		t.Fatalf("%+v sizes=%v err=%v", result, sizes, err)
	}
}
