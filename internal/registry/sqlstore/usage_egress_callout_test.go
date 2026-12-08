package sqlstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestSQLiteUsageEgressCalloutRoundTripFilterAndBudgetSummary(t *testing.T) {
	ctx := context.Background()
	store := contractStore(t)
	ledger := store.UsageLedger(time.Hour)
	now := time.Now().UTC().Truncate(time.Millisecond)

	managed := contractUsage("m-1", now.Add(-3*time.Minute))
	managed.Source = usageledger.SourceManaged
	managed.Requests = 1
	managed.BudgetIDs = []string{"org", "team"}
	managed.Cost = usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "100", Scale: 6}

	egress := contractUsage("ec-1", now.Add(-2*time.Minute))
	egress.Source = usageledger.SourceEgressCallout
	egress.Requests = 1
	egress.AccessPointID = "ide"
	egress.BudgetIDs = []string{"org"}
	egress.Tags = map[string]string{"channel": "proxy"}
	egress.Usage = &usageledger.Usage{InputTokens: usageledger.Int64(20), OutputTokens: usageledger.Int64(5)}
	egress.Cost = usageledger.UnknownCost()

	reported := contractUsage("rep-1", now.Add(-time.Minute))
	reported.Source = usageledger.SourceReported
	reported.Requests = 1
	reported.BudgetIDs = nil

	expiredEC := contractUsage("ec-expired", now.Add(-2*time.Hour))
	expiredEC.Source = usageledger.SourceEgressCallout
	expiredEC.Requests = 1

	for _, r := range []usageledger.Record{managed, egress, reported, expiredEC} {
		if err := ledger.Append(ctx, r); err != nil {
			t.Fatalf("append %s: %v", r.ID, err)
		}
	}

	got, err := ledger.Get(ctx, "acme", "ec-1")
	if err != nil || got.Source != usageledger.SourceEgressCallout || got.AccessPointID != "ide" || len(got.BudgetIDs) != 1 || got.BudgetIDs[0] != "org" {
		t.Fatalf("Get egress_callout: %+v err=%v", got, err)
	}
	if _, err := ledger.Get(ctx, "acme", "ec-expired"); !errors.Is(err, usageledger.ErrNotFound) {
		t.Fatalf("expected expired egress_callout record to be hidden, got %v", err)
	}

	// Explicit Filter.Source = egress_callout
	page, err := ledger.List(ctx, "acme", usageledger.Query{Filter: usageledger.Filter{Source: usageledger.SourceEgressCallout}})
	if err != nil || len(page.Records) != 1 || page.Records[0].ID != "ec-1" {
		t.Fatalf("List source=egress_callout: %+v err=%v", page, err)
	}

	// Filter.Sources = [managed, egress_callout]
	authPage, err := ledger.List(ctx, "acme", usageledger.Query{Filter: usageledger.Filter{Sources: []string{usageledger.SourceManaged, usageledger.SourceEgressCallout}}})
	if err != nil || len(authPage.Records) != 2 || authPage.Records[0].ID != "ec-1" || authPage.Records[1].ID != "m-1" {
		t.Fatalf("List sources=[managed,egress_callout]: %+v err=%v", authPage, err)
	}

	// Cost backfill works cleanly on egress_callout records.
	backfilledCost := usageledger.Cost{Basis: usageledger.BasisEstimated, Currency: "USD", Amount: "250", Scale: 6}
	changed, err := ledger.(usageledger.CostBackfiller).BackfillCost(ctx, "acme", "ec-1", backfilledCost)
	if err != nil || !changed {
		t.Fatalf("BackfillCost egress_callout: changed=%v err=%v", changed, err)
	}

	// Summarize --by budget over SQLite combines managed + egress_callout and excludes reported.
	sum, err := usageledger.Summarize(ctx, ledger, "acme", usageledger.SummaryQuery{GroupBy: []string{"budget"}})
	if err != nil {
		t.Fatal(err)
	}
	if sum.SourceSplit {
		t.Fatalf("budget summary should not split sources: %+v", sum)
	}
	byBudget := map[string]usageledger.SummaryGroup{}
	for _, g := range sum.Groups {
		byBudget[g.Key["budget"]] = g
	}
	if len(byBudget) != 2 || byBudget["org"].Records != 2 || byBudget["org"].Requests != 2 || byBudget["team"].Records != 1 || byBudget["team"].Requests != 1 {
		t.Fatalf("SQLite budget summary groups: %+v", byBudget)
	}
	if len(byBudget["org"].Cost) != 2 || byBudget["org"].Cost[0].Amount != "250" || byBudget["org"].Cost[1].Amount != "100" {
		t.Fatalf("SQLite org budget cost (estimated 250 + settled 100): %+v", byBudget["org"].Cost)
	}

	// Explicit Filter.Source = egress_callout summary over SQLite.
	ecSum, err := usageledger.Summarize(ctx, ledger, "acme", usageledger.SummaryQuery{Filter: usageledger.Filter{Source: usageledger.SourceEgressCallout}})
	if err != nil || ecSum.SourceSplit || len(ecSum.Groups) != 1 || ecSum.Groups[0].Records != 1 || ecSum.Groups[0].Requests != 1 {
		t.Fatalf("SQLite explicit egress_callout summary: %+v err=%v", ecSum, err)
	}
}
