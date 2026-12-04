package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func contractStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), DialectSQLite, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func contractUsage(id string, at time.Time) usageledger.Record {
	return usageledger.Record{
		ID: id, TenantID: "acme", Plane: "llmplex", Operation: "chat.completions",
		Provider: "openai", ModelID: "test-model", PrincipalID: "alice",
		StartedAt: at, FinishedAt: at.Add(time.Millisecond),
		Status: usageledger.StatusOK, Source: usageledger.SourceManaged,
		Cost: usageledger.UnknownCost(),
	}
}

func TestSQLiteUsageSparseFiltersSeekPastFormerScanBound(t *testing.T) {
	ctx := context.Background()
	ledger := contractStore(t).UsageLedger(time.Hour)
	at := time.Now().UTC().Add(-time.Minute)
	// Equal timestamps also exercise the ID tie-breaker at the scan boundary.
	for i := 0; i < 10_003; i++ {
		r := contractUsage(fmt.Sprintf("rec-%05d", i), at)
		if i < 2 {
			r.Tags = map[string]string{"workflow": "needle"}
		}
		if err := ledger.Append(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	foreign := contractUsage("foreign", at.Add(time.Second))
	foreign.TenantID = "other"
	foreign.Tags = map[string]string{"workflow": "needle"}
	if err := ledger.Append(ctx, foreign); err != nil {
		t.Fatal(err)
	}
	q := usageledger.Query{Limit: 1, Filter: usageledger.Filter{Tags: map[string]string{"workflow": "needle"}, Visibility: []string{"alice"}}}
	first, err := ledger.List(ctx, "acme", q)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Records) != 1 || first.NextCursor == "" || first.Scanned != 2 {
		t.Fatalf("indexed sparse filter must decode only matches plus lookahead, got %+v", first)
	}
	q.Cursor = first.NextCursor
	ids := []string{first.Records[0].ID}
	for pages := 0; ; pages++ {
		if pages > 4 {
			t.Fatal("pagination did not terminate")
		}
		page, err := ledger.List(ctx, "acme", q)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range page.Records {
			ids = append(ids, r.ID)
		}
		if page.NextCursor == "" {
			break
		}
		if page.NextCursor == q.Cursor {
			t.Fatal("cursor did not advance")
		}
		q.Cursor = page.NextCursor
	}
	if fmt.Sprint(ids) != "[rec-00001 rec-00000]" {
		t.Fatalf("sparse matches lost, duplicated, or crossed tenants: %v", ids)
	}
}

func TestSQLiteAuditSparseSearchContinuesPastScanBound(t *testing.T) {
	ctx := context.Background()
	store := contractStore(t).AuditStore()
	at := time.Now().UTC()
	for i := 0; i < 5_003; i++ {
		ev := audit.Event{ID: fmt.Sprintf("event-%05d", i), TenantID: "acme", Timestamp: at, ResourceKind: "budget", ResourceID: "ordinary"}
		if i < 2 {
			ev.ResourceID = "needle"
		}
		if err := store.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	f := audit.Filter{Query: "needle", Limit: 1}
	first, err := store.List(ctx, "acme", f)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Events) != 0 || first.NextCursor == "" {
		t.Fatalf("scan boundary must return an empty resumable audit page, got %+v", first)
	}
	f.Cursor = first.NextCursor
	var ids []string
	for pages := 0; ; pages++ {
		if pages > 4 {
			t.Fatal("audit pagination did not terminate")
		}
		page, err := store.List(ctx, "acme", f)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range page.Events {
			ids = append(ids, ev.ID)
		}
		if page.NextCursor == "" {
			break
		}
		if page.NextCursor == f.Cursor {
			t.Fatal("audit cursor did not advance")
		}
		f.Cursor = page.NextCursor
	}
	if fmt.Sprint(ids) != "[event-00001 event-00000]" {
		t.Fatalf("sparse audit matches lost or duplicated: %v", ids)
	}
}

func TestSQLiteUsageRetentionAppliesToReadsAndBackfill(t *testing.T) {
	ctx := context.Background()
	ledger := contractStore(t).UsageLedger(time.Hour)
	now := time.Now().UTC()
	for _, r := range []usageledger.Record{contractUsage("expired", now.Add(-2*time.Hour)), contractUsage("recent", now.Add(-time.Minute))} {
		if err := ledger.Append(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ledger.Get(ctx, "acme", "expired"); !errors.Is(err, usageledger.ErrNotFound) {
		t.Errorf("expired record remains readable: %v", err)
	}
	page, err := ledger.List(ctx, "acme", usageledger.Query{Filter: usageledger.Filter{Since: now.Add(-24 * time.Hour)}})
	if err != nil || len(page.Records) != 1 || page.Records[0].ID != "recent" {
		t.Errorf("retention not enforced on listing: %+v, %v", page, err)
	}
	backfill := ledger.(usageledger.CostBackfiller)
	known := usageledger.Cost{Basis: usageledger.BasisEstimated, Currency: "USD", Amount: "1", Scale: 6}
	if changed, err := backfill.BackfillCost(ctx, "acme", "expired", known); changed || !errors.Is(err, usageledger.ErrNotFound) {
		t.Errorf("expired record backfilled: changed=%v err=%v", changed, err)
	}
	if changed, err := backfill.BackfillCost(ctx, "acme", "recent", known); !changed || err != nil {
		t.Errorf("recent record cannot be backfilled: changed=%v err=%v", changed, err)
	}
}

func TestSQLiteBackfillRejectsUnknownCost(t *testing.T) {
	ctx := context.Background()
	ledger := contractStore(t).UsageLedger(time.Hour)
	if err := ledger.Append(ctx, contractUsage("recent", time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	if changed, err := ledger.(usageledger.CostBackfiller).BackfillCost(ctx, "acme", "recent", usageledger.UnknownCost()); changed || err == nil {
		t.Fatalf("unknown cost accepted as a successful backfill: changed=%v err=%v", changed, err)
	}
}

func TestSQLiteFeedbackRetentionAppliesToLatestAndHistory(t *testing.T) {
	ctx := context.Background()
	store := contractStore(t).UsageFeedback(time.Hour)
	now := time.Now().UTC()
	for _, f := range []usageledger.Feedback{
		{ID: "expired", TenantID: "acme", RecordID: "old-record", By: "alice", CreatedAt: now.Add(-2 * time.Hour), Score: 1},
		{ID: "old", TenantID: "acme", RecordID: "recent-record", By: "alice", CreatedAt: now.Add(-2 * time.Hour), Score: -1},
		{ID: "recent", TenantID: "acme", RecordID: "recent-record", By: "alice", CreatedAt: now.Add(-time.Minute), Score: 1},
	} {
		if err := store.Append(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	latest, err := store.Latest(ctx, "acme", []string{"old-record", "recent-record"})
	if err != nil || len(latest) != 1 || latest["recent-record"].ID != "recent" {
		t.Errorf("expired feedback returned as latest: %+v, %v", latest, err)
	}
	history, err := store.History(ctx, "acme", "recent-record", 10)
	if err != nil || len(history) != 1 || history[0].ID != "recent" {
		t.Errorf("expired feedback returned in history: %+v, %v", history, err)
	}
}
