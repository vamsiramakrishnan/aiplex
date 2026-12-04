// Package pagination defines bounded traversal without treating an empty filtered
// page as exhaustion. Fetchers own cursor formats and tenant authorization.
package pagination

import (
	"context"
	"errors"
	"fmt"
)

var ErrCursorCycle = errors.New("pagination cursor did not advance")
var ErrInvalidPage = errors.New("invalid pagination page")

type Page[T any] struct {
	Records    []T    `json:"records"`
	NextCursor string `json:"next_cursor,omitempty"`
	// Scanned is adapter work, including lookahead, rather than a matching total.
	// Older adapters may omit it; the walker then counts returned records.
	Scanned int `json:"scanned,omitempty"`
}

type Limits struct {
	PageSize   int
	MaxPages   int
	MaxRecords int
	MaxScanned int
}

type Result struct {
	Pages      int
	Records    int
	Scanned    int
	NextCursor string
	Complete   bool
	// Reason is page_limit, record_limit, or scan_limit on a bounded stop.
	Reason string
}

// Walk visits complete pages until exhausted or a budget is reached. Every budget
// is required and positive. Scan work may exceed MaxScanned by at most one bounded
// backend page because a fetcher's filtering work is known only after it returns.
// A truncated result is resumable at NextCursor. Cursor cycles and malformed pages
// are errors, never successful partial results. Each fetch uses its own snapshot.
func Walk[T any](ctx context.Context, cursor string, limits Limits, fetch func(context.Context, string, int) (Page[T], error), visit func(context.Context, []T) error) (Result, error) {
	var result Result
	if limits.PageSize <= 0 || limits.MaxPages <= 0 || limits.MaxRecords <= 0 || limits.MaxScanned <= 0 || fetch == nil || visit == nil {
		return result, fmt.Errorf("positive pagination budgets and callbacks required")
	}
	seen := map[string]bool{cursor: true}
	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		limit := min(limits.PageSize, limits.MaxRecords-result.Records)
		page, err := fetch(ctx, cursor, limit)
		if err != nil {
			return result, err
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if len(page.Records) > limit || page.Scanned < 0 || (page.Scanned > 0 && page.Scanned < len(page.Records)) {
			return result, ErrInvalidPage
		}
		if page.NextCursor != "" && seen[page.NextCursor] {
			return result, ErrCursorCycle
		}
		if err := visit(ctx, page.Records); err != nil {
			return result, err
		}
		result.Pages++
		result.Records += len(page.Records)
		result.Scanned += max(len(page.Records), page.Scanned)
		result.NextCursor = page.NextCursor
		if page.NextCursor == "" {
			result.Complete = true
			return result, nil
		}
		switch {
		case result.Records >= limits.MaxRecords:
			result.Reason = "record_limit"
		case result.Scanned >= limits.MaxScanned:
			result.Reason = "scan_limit"
		case result.Pages >= limits.MaxPages:
			result.Reason = "page_limit"
		}
		if result.Reason != "" {
			return result, nil
		}
		seen[page.NextCursor] = true
		cursor = page.NextCursor
	}
}
