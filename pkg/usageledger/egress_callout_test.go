package usageledger

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestIsAuthoritativeManagedSource(t *testing.T) {
	for src, want := range map[string]bool{
		SourceManaged:       true,
		SourceEgressCallout: true,
		SourceReported:      false,
		"":                  false,
		"unknown":           false,
	} {
		if got := IsAuthoritativeManagedSource(src); got != want {
			t.Errorf("IsAuthoritativeManagedSource(%q) = %v, want %v", src, got, want)
		}
	}
}

func TestEgressCalloutValidationAndLineage(t *testing.T) {
	r := record("t", "ul_egress_1", base)
	r.Source = SourceEgressCallout
	r.Usage = &Usage{InputTokens: Int64(25), OutputTokens: Int64(10)}
	r.Cost = Cost{Basis: BasisSettled, Currency: "USD", Amount: "450", Scale: 6}
	if err := r.Validate(); err != nil {
		t.Fatalf("expected egress_callout record to validate, got %v", err)
	}

	// Delegation lineage stays restricted to SourceManaged; both reported and
	// egress_callout fail closed if delegation fields are supplied.
	for _, src := range []string{SourceReported, SourceEgressCallout} {
		bad := record("t", "ul_lineage_"+src, base)
		bad.Source = src
		bad.RootRequestID = "req-root-1"
		bad.DelegationRunID = "run-1"
		err := bad.Validate()
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "managed delegation lineage requires a root request id and a run id on a managed record") {
			t.Fatalf("source %q with delegation lineage: got %v", src, err)
		}
	}
}

func TestMemoryStoreEgressCalloutPruningIsolationAndFiltering(t *testing.T) {
	ctx := context.Background()
	now := base.Add(time.Hour)
	s := NewMemoryStore(WithRetention(24*time.Hour), WithMaxRecordsPerTenant(2), WithClock(func() time.Time { return now }))

	ec := record("t", "ec_1", base)
	ec.Source = SourceEgressCallout
	if err := s.Append(ctx, ec); err != nil {
		t.Fatal(err)
	}
	mg := record("t", "mg_1", base.Add(time.Second))
	mg.Source = SourceManaged
	if err := s.Append(ctx, mg); err != nil {
		t.Fatal(err)
	}
	// Flood with reported records: reported bucket has its own maxPer quota and
	// must never evict egress_callout or managed records.
	for i, id := range []string{"rep_1", "rep_2", "rep_3", "rep_4"} {
		rep := record("t", id, base.Add(time.Duration(i+2)*time.Second))
		rep.Source = SourceReported
		if err := s.Append(ctx, rep); err != nil {
			t.Fatal(err)
		}
	}

	gotEC, err := s.Get(ctx, "t", "ec_1")
	if err != nil || gotEC.Source != SourceEgressCallout {
		t.Fatalf("egress_callout record was evicted or mutated: %+v err=%v", gotEC, err)
	}
	page, err := s.List(ctx, "t", Query{Filter: Filter{Source: SourceEgressCallout}})
	if err != nil || len(page.Records) != 1 || page.Records[0].ID != "ec_1" || page.Records[0].Source != SourceEgressCallout {
		t.Fatalf("Filter.Source = egress_callout: %+v err=%v", page, err)
	}
	authPage, err := s.List(ctx, "t", Query{Filter: Filter{Sources: []string{SourceManaged, SourceEgressCallout}}})
	if err != nil || len(authPage.Records) != 2 {
		t.Fatalf("Filter.Sources = managed+egress_callout: %+v err=%v", authPage, err)
	}
}

func TestEgressCalloutCorrelationBudgetAndSummary(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	trace, span := strings.Repeat("a", 32), strings.Repeat("b", 16)

	seed(t, s,
		rec("m-1", SourceManaged, "alice", at, func(r *Record) {
			r.BudgetIDs = []string{"org", "team"}
			r.Cost = Cost{Basis: BasisSettled, Currency: "USD", Amount: "100", Scale: 6}
		}),
		// Egress callout record with sub-millisecond measured duration, shared
		// budget, and caller correlation keys.
		rec("ec-1", SourceEgressCallout, "alice", at.Add(time.Second), func(r *Record) {
			r.FinishedAt = r.StartedAt.Add(500 * time.Microsecond)
			r.LatencyMS = 0
			r.BudgetIDs = []string{"org"}
			r.ClientRequestID = "ec-req-1"
			r.TraceID, r.CallerSpanID = trace, span
			r.RequestID = "caller-ec-req-1"
			r.Cost = Cost{Basis: BasisSettled, Currency: "USD", Amount: "250", Scale: 6}
		}),
		// Reported twins correlated by client_request_id, trace+caller_span_id, and caller request_id.
		rec("rep-dup-client", SourceReported, "alice", at.Add(2*time.Second), func(r *Record) {
			r.Harness, r.ClientRequestID = "claude-code", "ec-req-1"
		}),
		rec("rep-dup-trace", SourceReported, "alice", at.Add(3*time.Second), func(r *Record) {
			r.Harness, r.TraceID, r.SpanID = "claude-code", trace, span
		}),
		rec("rep-dup-req", SourceReported, "alice", at.Add(4*time.Second), func(r *Record) {
			r.Harness, r.RequestID = "claude-code", "caller-ec-req-1"
		}),
		// Uncorrelated reported record.
		rec("rep-other", SourceReported, "alice", at.Add(5*time.Second), func(r *Record) {
			r.Harness = "codex"
		}),
	)

	// 1. --by budget combines managed + egress_callout and excludes reported without source splitting.
	byBudget, err := Summarize(ctx, s, "t", SummaryQuery{GroupBy: []string{"budget"}})
	if err != nil {
		t.Fatal(err)
	}
	if byBudget.SourceSplit {
		t.Fatalf("budget summary must not source-split: %+v", byBudget)
	}
	budgets := map[string]SummaryGroup{}
	for _, g := range byBudget.Groups {
		if _, split := g.Key["source"]; split {
			t.Fatalf("budget summary added source key: %+v", g.Key)
		}
		budgets[g.Key["budget"]] = g
	}
	if len(budgets) != 2 || budgets["org"].Requests != 2 || budgets["team"].Requests != 1 {
		t.Fatalf("unexpected budget groups: %+v", budgets)
	}
	if len(budgets["org"].Cost) != 1 || budgets["org"].Cost[0].Amount != "350" {
		t.Fatalf("org budget cost must combine managed + egress_callout (350): %+v", budgets["org"].Cost)
	}

	// 2. Default summary splits sources and excludes reported records correlated with egress_callout.
	split, err := Summarize(ctx, s, "t", SummaryQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if !split.SourceSplit || split.ExcludedCorrelatedReported != 3 {
		t.Fatalf("expected source split with 3 excluded correlated reported, got %+v", split)
	}
	counts := map[string]int64{}
	for _, g := range split.Groups {
		counts[g.Key["source"]] = g.Records
	}
	if counts[SourceManaged] != 1 || counts[SourceEgressCallout] != 1 || counts[SourceReported] != 1 {
		t.Fatalf("source counts = %v", counts)
	}

	// 3. Explicit Filter.Source = egress_callout returns only egress_callout and preserves measured 0ms latency.
	onlyEC, err := Summarize(ctx, s, "t", SummaryQuery{Filter: Filter{Source: SourceEgressCallout}})
	if err != nil {
		t.Fatal(err)
	}
	if onlyEC.SourceSplit || len(onlyEC.Groups) != 1 || onlyEC.Groups[0].Records != 1 || onlyEC.Groups[0].P50LatencyMS == nil || *onlyEC.Groups[0].P50LatencyMS != 0 || len(onlyEC.Notes) != 0 {
		t.Fatalf("egress_callout explicit filter summary: %+v", onlyEC)
	}
}
