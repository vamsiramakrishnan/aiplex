package usageledger

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/pagination"
)

type pageOnlyStore struct {
	Store
	list func(context.Context, string, Query) (Page, error)
}

func (s pageOnlyStore) List(ctx context.Context, tenant string, q Query) (Page, error) {
	return s.list(ctx, tenant, q)
}

func TestSummaryBoundsSparseBackendWork(t *testing.T) {
	calls := 0
	s := pageOnlyStore{list: func(context.Context, string, Query) (Page, error) {
		calls++
		return Page{Scanned: 5000, NextCursor: strconv.Itoa(calls)}, nil
	}}
	summary, err := Summarize(context.Background(), s, "tenant", SummaryQuery{Filter: Filter{Source: SourceManaged}})
	if err != nil || !summary.Truncated || summary.RecordsExamined != MaxSummaryScanned || summary.ScanLimitReason != "scan_limit" || calls != 50 {
		t.Fatalf("summary=%+v calls=%d err=%v", summary, calls, err)
	}
	if len(summary.Groups) != 0 || summary.RecordsScanned != 0 {
		t.Fatalf("invented records: %+v", summary)
	}
}

func TestSummaryRejectsRepeatedCursor(t *testing.T) {
	s := pageOnlyStore{list: func(context.Context, string, Query) (Page, error) { return Page{NextCursor: "stuck"}, nil }}
	if _, err := Summarize(context.Background(), s, "tenant", SummaryQuery{Filter: Filter{Source: SourceManaged}}); !errors.Is(err, pagination.ErrCursorCycle) {
		t.Fatal(err)
	}
}
