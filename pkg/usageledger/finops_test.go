package usageledger

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestFinOpsDimensionsAndProductivityValidation(t *testing.T) {
	good := record("t", "finops-ok", base)
	good.BillingTier = BillingTier1PPAYG
	good.WorkflowLoop = WorkflowLoopInner
	good.ActorOrigin = ActorOriginHuman
	good.GrossCostUSD = "0.001250"
	good.NetCostUSD = "0.001000"
	good.DiscountID = "ent-20"
	good.DiscountPct = "20"
	good.Productivity = &ProductivityMetrics{
		ToolCallsAccepted: Int64(3),
		ToolCallsModified: Int64(1),
		ToolCallsRejected: Int64(0),
		PRCorrelationID:   "org/repo#42",
		PRState:           PRStateMerged,
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("expected valid FinOps record, got %v", err)
	}

	invalidCases := map[string]func(*Record){
		"bad billing_tier":  func(r *Record) { r.BillingTier = "free_tier" },
		"bad workflow_loop": func(r *Record) { r.WorkflowLoop = "middle_loop" },
		"bad actor_origin":  func(r *Record) { r.ActorOrigin = "robot" },
		"bad gross neg":     func(r *Record) { r.GrossCostUSD = "-1.00" },
		"bad gross lead0":   func(r *Record) { r.GrossCostUSD = "01.00" },
		"bad net dot":       func(r *Record) { r.NetCostUSD = "1." },
		"bad discount sci":  func(r *Record) { r.DiscountPct = "1e2" },
		"discount > 100":    func(r *Record) { r.DiscountPct = "100.01" },
		"discount id long":  func(r *Record) { r.DiscountID = strings.Repeat("a", MaxFinOpsIDLength+1) },
		"discount id ctrl":  func(r *Record) { r.DiscountID = "d\n1" },
		"neg accepted":      func(r *Record) { r.Productivity = &ProductivityMetrics{ToolCallsAccepted: Int64(-1)} },
		"neg modified":      func(r *Record) { r.Productivity = &ProductivityMetrics{ToolCallsModified: Int64(-2)} },
		"neg rejected":      func(r *Record) { r.Productivity = &ProductivityMetrics{ToolCallsRejected: Int64(-3)} },
		"pr id long":        func(r *Record) { r.Productivity = &ProductivityMetrics{PRCorrelationID: strings.Repeat("x", 129)} },
		"pr id ctrl":        func(r *Record) { r.Productivity = &ProductivityMetrics{PRCorrelationID: "pr\t1"} },
		"bad pr_state":      func(r *Record) { r.Productivity = &ProductivityMetrics{PRState: "draft"} },
	}
	for name, mutate := range invalidCases {
		r := record("t", "bad", base)
		mutate(&r)
		if err := r.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: expected ErrInvalid, got %v", name, err)
		}
	}

	// Verify Clone deep-copies Productivity pointers.
	cloned := good.Clone()
	*good.Productivity.ToolCallsAccepted = 99
	if *cloned.Productivity.ToolCallsAccepted != 3 {
		t.Fatalf("Clone aliased Productivity.ToolCallsAccepted: got %d", *cloned.Productivity.ToolCallsAccepted)
	}
}

func TestFinOpsFilterGroupingCostAndProductivitySummary(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore(WithClock(func() time.Time { return base.Add(time.Hour) }))

	// Legacy record with empty FinOps dimensions and unknown gross/net cost.
	legacy := record("t", "legacy", base)
	// Explicit unknown dimensions + PR correlation only (no tool acceptance rate denominator).
	explicitUnknown := record("t", "exp-unk", base.Add(time.Second))
	explicitUnknown.BillingTier = BillingTierUnknown
	explicitUnknown.WorkflowLoop = WorkflowLoopUnknown
	explicitUnknown.ActorOrigin = ActorOriginUnknown
	explicitUnknown.Productivity = &ProductivityMetrics{
		PRCorrelationID: "org/repo#9",
		PRState:         PRStateOpen,
	}
	// Known FinOps dimensions + known gross/net + tool productivity.
	r1 := record("t", "r1", base.Add(2*time.Second))
	r1.BillingTier = BillingTier1PPAYG
	r1.WorkflowLoop = WorkflowLoopInner
	r1.ActorOrigin = ActorOriginHuman
	r1.GrossCostUSD = "0.100000"
	r1.NetCostUSD = "0.080000"
	r1.Productivity = &ProductivityMetrics{
		ToolCallsAccepted: Int64(3),
		ToolCallsModified: Int64(1),
		ToolCallsRejected: Int64(1),
	}
	r2 := record("t", "r2", base.Add(3*time.Second))
	r2.BillingTier = BillingTier1PPAYG
	r2.WorkflowLoop = WorkflowLoopInner
	r2.ActorOrigin = ActorOriginHuman
	r2.GrossCostUSD = "0.200000"
	r2.NetCostUSD = "0.160000"
	r2.Productivity = &ProductivityMetrics{
		ToolCallsAccepted: Int64(1),
		PRCorrelationID:   "org/repo#10",
		PRState:           PRStateMerged,
	}

	for _, r := range []Record{legacy, explicitUnknown, r1, r2} {
		if err := store.Append(ctx, r); err != nil {
			t.Fatalf("append %s: %v", r.ID, err)
		}
	}

	// Filtering by "unknown" matches both empty legacy and explicit "unknown".
	page, err := store.List(ctx, "t", Query{Filter: Filter{BillingTier: BillingTierUnknown}})
	if err != nil || len(page.Records) != 2 {
		t.Fatalf("unknown billing_tier filter = %+v, err=%v", page.Records, err)
	}
	page, err = store.List(ctx, "t", Query{Filter: Filter{BillingTier: BillingTier1PPAYG, WorkflowLoop: WorkflowLoopInner, ActorOrigin: ActorOriginHuman}})
	if err != nil || len(page.Records) != 2 {
		t.Fatalf("1p_payg filter = %+v, err=%v", page.Records, err)
	}

	by, err := ParseGroupBy("billing_tier,workflow_loop,actor_origin")
	if err != nil {
		t.Fatalf("ParseGroupBy: %v", err)
	}
	sum, err := Summarize(ctx, store, "t", SummaryQuery{GroupBy: by})
	if err != nil || len(sum.Groups) != 2 {
		t.Fatalf("Summarize = %+v, err=%v", sum, err)
	}

	// Sorted alphabetically: 1p_payg (index 0), unknown (index 1).
	g1 := sum.Groups[0]
	if g1.Key["billing_tier"] != BillingTier1PPAYG || g1.GrossCostUSD != "0.300000" || g1.NetCostUSD != "0.240000" {
		t.Fatalf("1p_payg group mismatch: %+v", g1)
	}
	if g1.UnknownGrossCostRecords != 0 || g1.UnknownNetCostRecords != 0 {
		t.Fatalf("unexpected unknown cost counts: %+v", g1)
	}
	if g1.Productivity == nil || g1.Productivity.ToolCallsAccepted != 4 || g1.Productivity.ToolCallsModified != 1 || g1.Productivity.ToolCallsRejected != 1 || g1.Productivity.PRCorrelatedEvents != 1 {
		t.Fatalf("1p_payg productivity mismatch: %+v", g1.Productivity)
	}
	if g1.Productivity.ToolAcceptanceRate == nil || math.Abs(*g1.Productivity.ToolAcceptanceRate-(4.0/6.0)) > 1e-9 {
		t.Fatalf("expected 4/6 acceptance rate, got %v", g1.Productivity.ToolAcceptanceRate)
	}

	g2 := sum.Groups[1]
	if g2.Key["billing_tier"] != BillingTierUnknown || g2.Key["workflow_loop"] != WorkflowLoopUnknown || g2.Key["actor_origin"] != ActorOriginUnknown {
		t.Fatalf("unknown group key mismatch: %+v", g2.Key)
	}
	if g2.GrossCostUSD != "" || g2.NetCostUSD != "" || g2.UnknownGrossCostRecords != 2 || g2.UnknownNetCostRecords != 2 {
		t.Fatalf("unknown cost must never collapse to zero: %+v", g2)
	}
	if g2.Productivity == nil || g2.Productivity.PRCorrelatedEvents != 1 || g2.Productivity.ToolAcceptanceRate != nil {
		t.Fatalf("PR-only productivity should have nil acceptance rate: %+v", g2.Productivity)
	}

	// Group with zero productivity signals leaves Productivity nil.
	sNoProd := NewMemoryStore(WithClock(func() time.Time { return base.Add(time.Hour) }))
	if err := sNoProd.Append(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	sumNoProd, err := Summarize(ctx, sNoProd, "t", SummaryQuery{})
	if err != nil || len(sumNoProd.Groups) != 1 || sumNoProd.Groups[0].Productivity != nil {
		t.Fatalf("expected nil Productivity when no productivity signals exist: %+v, err=%v", sumNoProd, err)
	}
}

func TestEstimateWithDiscountExactSingleCeiling(t *testing.T) {
	p := Price{
		ID:       "p1",
		ModelID:  "gemini-2.5-flash",
		Currency: "USD",
		Scale:    6,
		Meters: map[string]Rational{
			MeterInput:  {Numerator: 1, Denominator: 4},
			MeterOutput: {Numerator: 1, Denominator: 1},
		},
	}
	r := record("t", "r1", base)
	// 33*1/4 + 0 = 33/4 = 8.25 micro-USD.
	r.Usage = &Usage{InputTokens: Int64(33), OutputTokens: Int64(0)}

	// 20% discount (Num=4, Den=5): 33/4 * 4/5 = 33/5 = 6.6 -> single ceil = 7 (NOT ceil(9*4/5)=8).
	disc := &DiscountAdjustment{ID: "ent-20", DiscountPct: "20", Num: 4, Den: 5}
	cost, grossUSD, netUSD := EstimateWithDiscount([]Price{p}, r, disc)
	if cost.Basis != BasisEstimated || cost.Amount != "7" || cost.Exact != "33/5" || grossUSD != "0.000009" || netUSD != "0.000007" {
		t.Fatalf("EstimateWithDiscount = cost:%+v gross:%q net:%q", cost, grossUSD, netUSD)
	}
	if err := cost.Validate(); err != nil {
		t.Fatalf("returned discounted cost failed Validate(): %v", err)
	}

	// Nil discount returns identical gross and net USD.
	costNil, grossNil, netNil := EstimateWithDiscount([]Price{p}, r, nil)
	if costNil.Amount != "9" || grossNil != "0.000009" || netNil != "0.000009" {
		t.Fatalf("nil discount = cost:%+v gross:%q net:%q", costNil, grossNil, netNil)
	}

	// Unknown price or invalid discount stays unknown with empty gross/net.
	unk := r
	unk.ModelID = "missing"
	cUnk, gUnk, nUnk := EstimateWithDiscount([]Price{p}, unk, disc)
	if cUnk.Basis != BasisUnknown || gUnk != "" || nUnk != "" {
		t.Fatalf("expected unknown cost and empty USD strings, got %+v %q %q", cUnk, gUnk, nUnk)
	}
	cBad, gBad, nBad := EstimateWithDiscount([]Price{p}, r, &DiscountAdjustment{Num: 6, Den: 5})
	if cBad.Basis != BasisUnknown || gBad != "" || nBad != "" {
		t.Fatalf("expected fail-closed on Num > Den, got %+v %q %q", cBad, gBad, nBad)
	}

	// Non-USD price leaves gross/net USD empty.
	eur := p
	eur.Currency = "EUR"
	cEur, gEur, nEur := EstimateWithDiscount([]Price{eur}, r, disc)
	if cEur.Basis != BasisEstimated || cEur.Currency != "EUR" || gEur != "" || nEur != "" {
		t.Fatalf("expected EUR cost with empty USD strings, got %+v %q %q", cEur, gEur, nEur)
	}
}

func TestLicensedSeatValidationAndDecode(t *testing.T) {
	id := SeatResourceID("alice@acme.com")
	if id == "" || strings.Contains(id, "alice@acme.com") || !strings.HasPrefix(id, "seat_") {
		t.Fatalf("unexpected SeatResourceID: %q", id)
	}
	if SeatResourceID("   ") != "" {
		t.Fatal("blank principal must yield empty SeatResourceID")
	}

	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	seat := LicensedSeat{
		PrincipalID: "alice@acme.com",
		DisplayName: "Alice",
		Groups:      []string{"eng", "platform"},
		LicenseTier: "enterprise",
		Active:      true,
		UpdatedAt:   now,
	}
	raw, _ := json.Marshal(seat)
	got, err := DecodeLicensedSeat(id, raw)
	if err != nil || got.PrincipalID != "alice@acme.com" || !got.Active || got.LicenseTier != "enterprise" {
		t.Fatalf("DecodeLicensedSeat = %+v, err=%v", got, err)
	}

	for name, tc := range map[string]struct {
		id  string
		raw string
	}{
		"id mismatch":   {id: "wrong-id", raw: string(raw)},
		"unknown field": {id: id, raw: `{"principal_id":"alice@acme.com","active":true,"extra":1}`},
		"trailing json": {id: id, raw: string(raw) + `{}`},
		"bad principal": {id: SeatResourceID("a\nb"), raw: `{"principal_id":"a\nb","active":true}`},
		"bad group":     {id: id, raw: `{"principal_id":"alice@acme.com","groups":["  bad  "],"active":true}`},
		"tier too long": {id: id, raw: `{"principal_id":"alice@acme.com","license_tier":"` + strings.Repeat("x", 129) + `","active":true}`},
	} {
		if _, err := DecodeLicensedSeat(tc.id, []byte(tc.raw)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: expected ErrInvalid, got %v", name, err)
		}
	}
}

func TestBigQuerySinkExportMetricsDropAndTeeStore(t *testing.T) {
	ctx := context.Background()

	// Disabled sink returns (nil, nil).
	disabled, err := NewBigQuerySink(ctx, BigQuerySinkConfig{Enabled: false})
	if err != nil || disabled != nil {
		t.Fatalf("disabled sink = %v, %v", disabled, err)
	}

	// Enabled without identifiers or non-loopback http fails closed.
	if _, err := NewBigQuerySink(ctx, BigQuerySinkConfig{Enabled: true}); err == nil {
		t.Fatal("expected error for missing bigquery identifiers")
	}
	if _, err := NewBigQuerySink(ctx, BigQuerySinkConfig{
		Enabled:          true,
		ProjectID:        "proj",
		DatasetID:        "ds",
		TableID:          "tbl",
		EndpointOverride: "http://bigquery.example.com",
		TokenSource:      oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "tok"}),
	}); err == nil {
		t.Fatal("expected error for non-loopback plain http endpoint")
	}

	var mu sync.Mutex
	var authHeaders []string
	var paths []string
	var postedRows []bqInsertAllEntry
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req bqInsertAllRequest
		_ = json.Unmarshal(body, &req)
		mu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		paths = append(paths, r.URL.Path)
		postedRows = append(postedRows, req.Rows...)
		mu.Unlock()
		// Mark second row in batch as having an insert error to test partial failure accounting.
		if len(req.Rows) == 2 {
			_, _ = w.Write([]byte(`{"kind":"bigquery#tableDataInsertAllResponse","insertErrors":[{"index":1}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"kind":"bigquery#tableDataInsertAllResponse"}`))
	}))
	defer srv.Close()

	sink, err := NewBigQuerySink(ctx, BigQuerySinkConfig{
		Enabled:          true,
		ProjectID:        "proj-1",
		DatasetID:        "ds_1",
		TableID:          "usage_tbl",
		EndpointOverride: srv.URL,
		QueueCapacity:    8,
		BatchSize:        2,
		FlushInterval:    20 * time.Millisecond,
		RequestTimeout:   2 * time.Second,
		TokenSource:      oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-secret-token"}),
	})
	if err != nil {
		t.Fatalf("NewBigQuerySink: %v", err)
	}

	inner := NewMemoryStore(WithClock(func() time.Time { return base }))
	tee := NewBigQueryTeeStore(inner, sink)

	r1 := record("t", "rec-1", base)
	r1.BillingTier = BillingTier3PPAYG
	r1.WorkflowLoop = WorkflowLoopOuter
	r1.ActorOrigin = ActorOriginAgent
	r1.GrossCostUSD = "1.50"
	r1.NetCostUSD = "1.20"
	r1.Usage = &Usage{InputTokens: Int64(100)}
	r1.ReportedAttributes = map[string]string{"should_not_export": "secret_attr"}
	r1.Productivity = &ProductivityMetrics{ToolCallsAccepted: Int64(2), PRCorrelationID: "pr-1", PRState: PRStateOpen}

	r2 := record("t", "rec-2", base.Add(time.Second))

	if err := tee.Append(ctx, r1); err != nil {
		t.Fatalf("tee append r1: %v", err)
	}
	if err := tee.Append(ctx, r2); err != nil {
		t.Fatalf("tee append r2: %v", err)
	}
	// Duplicate r1 fails inner.Append and must NOT be enqueued to BigQuery.
	if err := tee.Append(ctx, r1); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected conflict on duplicate append, got %v", err)
	}
	// BackfillCost forwards to inner MemoryStore.
	ok, err := tee.BackfillCost(ctx, "t", "rec-2", Cost{Basis: BasisEstimated, Currency: "USD", Amount: "10", Scale: 6})
	if err != nil || !ok {
		t.Fatalf("tee BackfillCost: ok=%v err=%v", ok, err)
	}

	if err := sink.Close(ctx); err != nil {
		t.Fatalf("sink Close: %v", err)
	}
	metrics := sink.Metrics()
	if metrics.Queued != 2 || metrics.Exported != 1 || metrics.Failed != 1 || metrics.Dropped != 0 || metrics.BatchesSent != 1 {
		t.Fatalf("metrics mismatch: %+v", metrics)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 1 || paths[0] != "/bigquery/v2/projects/proj-1/datasets/ds_1/tables/usage_tbl/insertAll" {
		t.Fatalf("unexpected insertAll path: %v", paths)
	}
	if len(authHeaders) != 1 || authHeaders[0] != "Bearer test-secret-token" {
		t.Fatalf("unexpected auth headers: %v", authHeaders)
	}
	if len(postedRows) != 2 || postedRows[0].InsertID != "rec-1" || postedRows[0].JSON.BillingTier != BillingTier3PPAYG ||
		postedRows[0].JSON.OutputTokens != nil || postedRows[1].JSON.BillingTier != BillingTierUnknown {
		t.Fatalf("unexpected posted rows: %+v", postedRows)
	}
	rawRow, _ := json.Marshal(postedRows[0].JSON)
	if strings.Contains(string(rawRow), "secret_attr") || strings.Contains(string(rawRow), "output_tokens") {
		t.Fatalf("metadata-only or unknown-not-zero violated in BigQueryRow: %s", rawRow)
	}
}

func TestBigQuerySinkNonBlockingDropWhenQueueFull(t *testing.T) {
	ctx := context.Background()
	release := make(chan struct{})
	firstEntered := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(firstEntered) })
		<-release
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	sink, err := NewBigQuerySink(ctx, BigQuerySinkConfig{
		Enabled:          true,
		ProjectID:        "proj-1",
		DatasetID:        "ds_1",
		TableID:          "usage_tbl",
		EndpointOverride: srv.URL,
		QueueCapacity:    1,
		BatchSize:        1,
		FlushInterval:    5 * time.Millisecond,
		RequestTimeout:   2 * time.Second,
		// Without a token source the sink looks up Application Default
		// Credentials, which probes the GCE metadata server over the network
		// and leaves its keep-alive connection behind.
		TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "tok"}),
	})
	if err != nil {
		t.Fatalf("NewBigQuerySink: %v", err)
	}

	// Send first item and wait until worker picks it up and blocks inside HTTP handler.
	if !sink.Enqueue(record("t", "first", base)) {
		t.Fatal("expected first enqueue to succeed")
	}
	<-firstEntered

	// Fill capacity=1 queue while worker is blocked, then verify next Enqueue drops without blocking.
	if !sink.Enqueue(record("t", "buffered", base)) {
		t.Fatal("expected buffered enqueue to succeed")
	}
	if sink.Enqueue(record("t", "dropped", base)) {
		t.Fatal("expected Enqueue on full queue to return false and drop")
	}
	if got := sink.DroppedTotal.Load(); got != 1 {
		t.Fatalf("DroppedTotal = %d, want 1", got)
	}

	close(release)
	if err := sink.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	m := sink.Metrics()
	if m.Queued != 2 || m.Dropped != 1 || m.Exported != 2 || m.Failed != 0 {
		t.Fatalf("metrics mismatch: %+v", m)
	}
}

func TestBigQuerySinkMalformedOrTruncated2xxFailsClosed(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"insertErrors":[{"index":0,"errors":[{"reason":"invalid"`))
	}))
	defer srv.Close()

	sink, err := NewBigQuerySink(ctx, BigQuerySinkConfig{
		Enabled:          true,
		ProjectID:        "proj-1",
		DatasetID:        "ds_1",
		TableID:          "usage_tbl",
		EndpointOverride: srv.URL,
		QueueCapacity:    8,
		BatchSize:        10,
		FlushInterval:    5 * time.Millisecond,
		RequestTimeout:   2 * time.Second,
		// Without a token source the sink looks up Application Default
		// Credentials, which probes the GCE metadata server over the network
		// and leaves its keep-alive connection behind.
		TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "tok"}),
	})
	if err != nil {
		t.Fatalf("NewBigQuerySink: %v", err)
	}
	if !sink.Enqueue(record("t", "bad-json-1", base)) || !sink.Enqueue(record("t", "bad-json-2", base)) {
		t.Fatal("expected Enqueue to succeed")
	}
	if err := sink.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	m := sink.Metrics()
	if m.Queued != 2 || m.Failed != 2 || m.Exported != 0 {
		t.Fatalf("expected truncated/malformed 2xx insertAll to fail closed (failed=2, exported=0), got %+v", m)
	}
}
