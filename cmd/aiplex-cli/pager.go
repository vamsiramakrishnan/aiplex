package main

import (
	"errors"
	"fmt"
)

// defaultPagerMaxPages bounds cursor-following loops (--all, backfill) so a
// misbehaving server cannot spin indefinitely even if it invents fresh cursors.
const defaultPagerMaxPages = 1000

// pagerMaxPages is the effective default cap; tests may lower it temporarily.
var pagerMaxPages = defaultPagerMaxPages

var (
	errPagerCursorCycle = errors.New("the server returned a cursor it already returned; stopping")
	errPagerMaxPages    = errors.New("maximum page limit reached before the server finished")
)

// pagerOptions configures one cursor-paginated walk.
type pagerOptions struct {
	InitialCursor string
	MaxPages      int // <= 0 uses pagerMaxPages
}

// pagerState records how far paginateCursor got before finishing or stopping.
// NextCursor is the cursor a caller can pass to resume from where paging stopped
// (empty when the walk finished cleanly).
type pagerState struct {
	Pages        int
	LastCursor   string
	NextCursor   string
	StoppedEarly bool
	Reason       string
}

// paginateCursor follows cursor-paginated pages starting from opts.InitialCursor.
// It detects repeated cursors (cycles), enforces a maximum page cap, and preserves
// the resume cursor in pagerState whenever paging stops early due to an error,
// cycle, or page cap so callers can report partial totals honestly.
func paginateCursor[P any](
	opts pagerOptions,
	fetch func(cursor string) (page P, nextCursor string, err error),
	consume func(page P) error,
) (pagerState, error) {
	maxPages := opts.MaxPages
	if maxPages <= 0 {
		maxPages = pagerMaxPages
	}
	cursor := opts.InitialCursor
	seen := map[string]struct{}{}
	if cursor != "" {
		seen[cursor] = struct{}{}
	}
	state := pagerState{NextCursor: cursor}
	for pageNum := 1; ; pageNum++ {
		state.LastCursor = cursor
		page, next, err := fetch(cursor)
		if err != nil {
			state.NextCursor = cursor
			state.StoppedEarly = state.Pages > 0 || cursor != ""
			state.Reason = "error"
			return state, err
		}
		if consume != nil {
			if err := consume(page); err != nil {
				state.NextCursor = cursor
				state.StoppedEarly = true
				state.Reason = "consume_error"
				return state, err
			}
		}
		state.Pages = pageNum
		if next == "" {
			state.NextCursor = ""
			return state, nil
		}
		if _, repeated := seen[next]; repeated {
			state.NextCursor = next
			state.StoppedEarly = true
			state.Reason = "repeated_cursor"
			return state, errPagerCursorCycle
		}
		if pageNum >= maxPages {
			state.NextCursor = next
			state.StoppedEarly = true
			state.Reason = "max_pages"
			return state, fmt.Errorf("%w (%d pages); resume with --cursor %s", errPagerMaxPages, maxPages, next)
		}
		seen[next] = struct{}{}
		cursor = next
		state.NextCursor = next
	}
}
