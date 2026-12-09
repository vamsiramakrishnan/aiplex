package quotaplex

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestRollingGranularityAndWindowResolution(t *testing.T) {
	gran, n, err := rollingGranularity(Period{Kind: "rolling", Duration: 5 * time.Hour})
	if err != nil || gran != 10*time.Minute || n != 30 {
		t.Fatalf("5h default granularity = (%v, %d, %v), want (10m, 30, nil)", gran, n, err)
	}
	gran, n, err = rollingGranularity(Period{Kind: "rolling", Duration: 61 * time.Second})
	if err != nil || gran*time.Duration(n) != 61*time.Second || n != 32 {
		t.Fatalf("61s granularity = (%v, %d, %v), want (1.90625s, 32, nil)", gran, n, err)
	}
	gran, n, err = rollingGranularity(Period{Kind: "rolling", Duration: time.Minute})
	if err != nil || gran != 2*time.Second || n != 30 {
		t.Fatalf("1m granularity = (%v, %d, %v), want (2s, 30, nil)", gran, n, err)
	}
	gran, n, err = rollingGranularity(Period{Kind: "rolling", Duration: 24 * time.Hour, Granularity: time.Hour})
	if err != nil || gran != time.Hour || n != 24 {
		t.Fatalf("24h/1h explicit granularity = (%v, %d, %v), want (1h, 24, nil)", gran, n, err)
	}

	p := Period{Kind: "rolling", Duration: 5 * time.Hour}
	at := time.Date(2026, 3, 1, 10, 13, 25, 0, time.UTC)
	w, err := p.Resolve(at)
	if err != nil {
		t.Fatal(err)
	}
	wantEnd := time.Date(2026, 3, 1, 10, 20, 0, 0, time.UTC)
	wantStart := wantEnd.Add(-5 * time.Hour)
	if !w.Start.Equal(wantStart) || !w.End.Equal(wantEnd) {
		t.Fatalf("rolling window = %+v, want [%v, %v)", w, wantStart, wantEnd)
	}

	// Exact boundary aligns to next bucket end so [start, end) is always 5h wide.
	exact := time.Date(2026, 3, 1, 10, 20, 0, 0, time.UTC)
	wExact, err := p.Resolve(exact)
	if err != nil {
		t.Fatal(err)
	}
	wantExactEnd := time.Date(2026, 3, 1, 10, 30, 0, 0, time.UTC)
	if !wExact.End.Equal(wantExactEnd) || wExact.End.Sub(wExact.Start) != 5*time.Hour {
		t.Fatalf("rolling window at bucket boundary = %+v", wExact)
	}
}

func TestRollingBudgetNoBoundaryBurstPartialExpiryRetryAfterAndPartialSettle(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 5, 0, 0, time.UTC) // bucket [10:00, 10:10)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))

	draw := BudgetDraw{
		ID:     "rolling-5h",
		Unit:   DrawTokens,
		Limit:  100,
		Period: Period{Kind: "rolling", Duration: 5 * time.Hour},
	}
	mkDemand := func(at time.Time, attempt string, tokens int64) Demand {
		d := engineFixtureDemand(at, attempt, tokens)
		d.Budgets = []BudgetDraw{draw}
		return d
	}

	// Step 1: Consume 60 in bucket [10:00, 10:10).
	d1 := mkDemand(base, "r1", 60)
	if dec := engineAdmit(t, e, d1); !dec.Allowed {
		t.Fatalf("r1 denied: %+v", dec)
	}
	drawSettle(t, e, d1, Vector{"requests": 1, "tokens": 60}, "ev-r1")

	// Step 2: Advance 15 minutes to 10:20 (bucket [10:20, 10:30)), consume 40 -> total 100.
	t2 := base.Add(15 * time.Minute)
	now.Store(t2.UnixNano())
	d2 := mkDemand(t2, "r2", 40)
	if dec := engineAdmit(t, e, d2); !dec.Allowed {
		t.Fatalf("r2 denied: %+v", dec)
	}
	drawSettle(t, e, d2, Vector{"requests": 1, "tokens": 40}, "ev-r2")

	// Step 3: Advance to 14:55 (still within 5h of 10:00; 10:00 bucket expires at 15:00).
	// Unlike tumbling windows, burst across boundary does NOT reset to 2x.
	t3 := time.Date(2026, 3, 1, 14, 55, 0, 0, time.UTC)
	now.Store(t3.UnixNano())
	d3 := mkDemand(t3, "r3", 10)
	dec := engineAdmit(t, e, d3)
	if dec.Allowed || dec.Reason != "budget_exhausted" || dec.BudgetID != "rolling-5h" {
		t.Fatalf("expected budget_exhausted across rolling window, got %+v", dec)
	}
	// Bucket [10:00, 10:10) has 60 tokens and expires at 10:00 + 5h = 15:00 -> 5m from 14:55.
	if dec.RetryAfter != 5*time.Minute {
		t.Fatalf("RetryAfter = %v, want 5m", dec.RetryAfter)
	}

	// Step 4: Advance to 15:00 -> bucket [10:00, 10:10) expires, freeing 60 tokens!
	// Bucket [10:20, 10:30) with 40 tokens remains active until 15:20.
	t4 := time.Date(2026, 3, 1, 15, 0, 0, 0, time.UTC)
	now.Store(t4.UnixNano())
	bal, err := e.DrawBalance(context.Background(), "tenant", draw, t4)
	if err != nil {
		t.Fatal(err)
	}
	if bal.Consumed != 40 || bal.Available != 60 {
		t.Fatalf("partial expiry balance = %+v, want Consumed=40 Available=60", bal)
	}

	// Step 5: Admit with upper bound 50, settle with actual 25 -> 25 hold released, 65 consumed, 35 available.
	d4 := mkDemand(t4, "r4", 50)
	if dec := engineAdmit(t, e, d4); !dec.Allowed {
		t.Fatalf("r4 denied after partial expiry: %+v", dec)
	}
	bal, _ = e.DrawBalance(context.Background(), "tenant", draw, t4)
	if bal.Held != 50 || bal.Consumed != 40 || bal.Available != 10 {
		t.Fatalf("during hold balance = %+v", bal)
	}
	drawSettle(t, e, d4, Vector{"requests": 1, "tokens": 25}, "ev-r4")
	bal, _ = e.DrawBalance(context.Background(), "tenant", draw, t4)
	if bal.Held != 0 || bal.Consumed != 65 || bal.Available != 35 {
		t.Fatalf("after settle balance = %+v, want Held=0 Consumed=65 Available=35", bal)
	}

	// Trying to consume 40 fails; freeing 40 from [10:20, 10:30) happens at 15:20 -> 20m from 15:00.
	d5 := mkDemand(t4, "r5", 40)
	dec5 := engineAdmit(t, e, d5)
	if dec5.Allowed || dec5.RetryAfter != 20*time.Minute {
		t.Fatalf("expected RetryAfter=20m for remaining deficit 5, got %+v", dec5)
	}
}

func TestExtendedCalendarHourlyAndCustomAnchorWindows(t *testing.T) {
	zone, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// Hourly calendar window
	hourly := Period{Kind: "calendar", Anchor: time.Date(2026, 1, 1, 0, 0, 0, 0, zone), CalendarUnit: "hour", TimeZone: zone.String()}
	wH, err := hourly.Resolve(time.Date(2026, 6, 15, 14, 37, 12, 0, zone))
	if err != nil {
		t.Fatal(err)
	}
	wantHS := time.Date(2026, 6, 15, 14, 0, 0, 0, zone).UTC()
	wantHE := time.Date(2026, 6, 15, 15, 0, 0, 0, zone).UTC()
	if !wH.Start.Equal(wantHS) || !wH.End.Equal(wantHE) {
		t.Fatalf("hourly calendar = %+v, want [%v, %v)", wH, wantHS, wantHE)
	}

	// Custom monthly day_of_month=15, reset_hour=9
	monthly15 := Period{Kind: "calendar", Anchor: time.Date(2026, 1, 15, 9, 0, 0, 0, zone), CalendarUnit: "month", TimeZone: zone.String()}
	// Before 09:00 on Jan 15 -> outside period (before anchor)
	if _, err := monthly15.Resolve(time.Date(2026, 1, 15, 8, 59, 0, 0, zone)); err == nil {
		t.Fatal("expected ErrOutsidePeriod before anchor")
	}
	// At Feb 15 08:59 -> still in Jan 15 09:00 .. Feb 15 09:00 window
	wBefore, err := monthly15.Resolve(time.Date(2026, 2, 15, 8, 59, 0, 0, zone))
	if err != nil {
		t.Fatal(err)
	}
	if !wBefore.Start.Equal(time.Date(2026, 1, 15, 9, 0, 0, 0, zone).UTC()) ||
		!wBefore.End.Equal(time.Date(2026, 2, 15, 9, 0, 0, 0, zone).UTC()) {
		t.Fatalf("custom monthly before reset = %+v", wBefore)
	}
	// At Feb 15 09:00 -> Feb 15 09:00 .. Mar 15 09:00 window
	wAfter, err := monthly15.Resolve(time.Date(2026, 2, 15, 9, 0, 0, 0, zone))
	if err != nil {
		t.Fatal(err)
	}
	if !wAfter.Start.Equal(time.Date(2026, 2, 15, 9, 0, 0, 0, zone).UTC()) ||
		!wAfter.End.Equal(time.Date(2026, 3, 15, 9, 0, 0, 0, zone).UTC()) {
		t.Fatalf("custom monthly at reset = %+v", wAfter)
	}

	// Day 29..31 still rejected for monthly
	bad := Period{Kind: "calendar", Anchor: time.Date(2026, 1, 29, 0, 0, 0, 0, time.UTC), CalendarUnit: "month", TimeZone: "UTC"}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected monthly day 29 to fail validation")
	}
}

func TestMultiWindowAndLongestRetryAfterAcrossExhaustedBudgets(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 5, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))

	anchor := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	d5h := BudgetDraw{
		ID: "multi", WindowID: "w5h", Unit: DrawTokens, Limit: 50,
		Period: Period{Kind: "rolling", Duration: 5 * time.Hour},
	}
	dDay := BudgetDraw{
		ID: "multi", WindowID: "day", Unit: DrawTokens, Limit: 50,
		Period: Period{Kind: "calendar", Anchor: anchor, CalendarUnit: "day", TimeZone: "UTC"},
	}
	dMonth := BudgetDraw{
		ID: "multi", WindowID: "month", Unit: DrawTokens, Limit: 50,
		Period: Period{Kind: "calendar", Anchor: anchor, CalendarUnit: "month", TimeZone: "UTC"},
	}

	// Exhaust all three windows at once (50 tokens).
	d1 := engineFixtureDemand(base, "m1", 50)
	d1.Budgets = []BudgetDraw{d5h, dDay, dMonth}
	if dec := engineAdmit(t, e, d1); !dec.Allowed {
		t.Fatalf("m1 denied: %+v", dec)
	}
	drawSettle(t, e, d1, Vector{"requests": 1, "tokens": 50}, "ev-m1")

	// Next request exhausts all 3; RetryAfter MUST be the longest (monthly = ~30d23h55m, not 5h!).
	d2 := engineFixtureDemand(base, "m2", 10)
	d2.Budgets = []BudgetDraw{d5h, dDay, dMonth}
	dec := engineAdmit(t, e, d2)
	if dec.Allowed || dec.Reason != "budget_exhausted" || dec.BudgetID != "multi" {
		t.Fatalf("expected budget_exhausted, got %+v", dec)
	}
	wantMonthEnd := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	if want := wantMonthEnd.Sub(base); dec.RetryAfter != want {
		t.Fatalf("RetryAfter = %v, want longest (month) %v", dec.RetryAfter, want)
	}
}

func TestDrawKeyBackwardCompatibilityWhenScopeAndWindowEmpty(t *testing.T) {
	w := Window{
		Start: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
	}
	d := BudgetDraw{
		ID:            "team",
		Unit:          DrawCost,
		Currency:      "USD",
		Scale:         6,
		Limit:         1000,
		Period:        Period{Kind: "fixed", Start: w.Start, End: w.End},
		OnUnknownCost: UnknownCostDeny,
	}
	legacyShape := policyDigest(struct {
		Unit, Currency string
		Scale          uint8
		Period         Period
	}{d.Unit, d.Currency, d.Scale, d.Period})
	if got := DrawShape(d); got != legacyShape {
		t.Fatalf("DrawShape changed: got %s want %s", got, legacyShape)
	}
	legacyKey := policyKey(d.lineage("pol-1"), "budget", w.Start.UTC().Format(time.RFC3339Nano), w.End.UTC().Format(time.RFC3339Nano))
	if got := DrawKey("pol-1", d, w); got != legacyKey {
		t.Fatalf("DrawKey changed: got %s want %s", got, legacyKey)
	}
	// Partitioned ScopeKey produces distinct key
	dUserA := d
	dUserA.ScopeKey = "principal:alice"
	dUserB := d
	dUserB.ScopeKey = "principal:bob"
	if DrawKey("pol-1", dUserA, w) == DrawKey("pol-1", dUserB, w) || DrawKey("pol-1", dUserA, w) == legacyKey {
		t.Fatal("partitioned ScopeKey did not isolate DrawKey")
	}
}

func TestRollingSettleAfterExpiryUsesAdmittedAtAndExpiresOverrunDebt(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 5, 0, 0, time.UTC) // bucket [10:00, 10:10)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))

	draw := BudgetDraw{
		ID:     "rolling-5h",
		Unit:   DrawTokens,
		Limit:  100,
		Period: Period{Kind: "rolling", Duration: 5 * time.Hour},
	}

	// Normal consumption within bound settling after the 5h admission window expires must NOT pollute current window or create RollingDebt.
	d1 := engineFixtureDemand(base, "delayed-normal", 40)
	d1.Budgets = []BudgetDraw{draw}
	if dec := engineAdmit(t, e, d1); !dec.Allowed {
		t.Fatalf("admit d1 failed: %+v", dec)
	}
	claim1, err := e.ClaimDispatch(context.Background(), "tenant", d1.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	settleAt := base.Add(5*time.Hour + 10*time.Minute) // 15:15; bucket [10:00, 10:10) expired at 15:00
	now.Store(settleAt.UnixNano())
	if _, err := e.Settle(context.Background(), Settlement{
		TenantID: "tenant", AttemptID: d1.AttemptID, EventID: "ev-normal",
		Claim: claim1, Usage: Vector{"requests": 1, "tokens": 40},
	}); err != nil {
		t.Fatalf("settle d1 failed: %v", err)
	}
	bal, err := e.DrawBalance(context.Background(), "tenant", draw, settleAt)
	if err != nil {
		t.Fatal(err)
	}
	if bal.Consumed != 0 || bal.Held != 0 || bal.Available != 100 {
		t.Fatalf("expired normal settlement leaked into current window: %+v", bal)
	}

	// Overrun settling after the admission bucket expired MUST book only the overrun (actual - demand = 120 - 40 = 80) into RollingDebt,
	// block requests exceeding remaining capacity, and expire after RollingDebtUntil (settleAt + 5h).
	t2 := settleAt
	d2 := engineFixtureDemand(t2, "delayed-overrun", 40)
	d2.Budgets = []BudgetDraw{draw}
	if dec := engineAdmit(t, e, d2); !dec.Allowed {
		t.Fatalf("admit d2 failed: %+v", dec)
	}
	claim2, err := e.ClaimDispatch(context.Background(), "tenant", d2.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	overrunSettleAt := t2.Add(5*time.Hour + 10*time.Minute) // 20:25
	now.Store(overrunSettleAt.UnixNano())
	if _, err := e.Settle(context.Background(), Settlement{
		TenantID: "tenant", AttemptID: d2.AttemptID, EventID: "ev-overrun",
		Claim: claim2, Usage: Vector{"requests": 1, "tokens": 120},
	}); err != nil {
		t.Fatalf("settle d2 failed: %v", err)
	}
	bal, err = e.DrawBalance(context.Background(), "tenant", draw, overrunSettleAt)
	if err != nil {
		t.Fatal(err)
	}
	if bal.Consumed != 80 || bal.Available != 20 {
		t.Fatalf("expired overrun settlement debt = %+v, want Consumed=80 Available=20", bal)
	}
	// Requesting 30 should be denied with RetryAfter == 5h (until RollingDebtUntil).
	d3 := engineFixtureDemand(overrunSettleAt, "blocked-by-debt", 30)
	d3.Budgets = []BudgetDraw{draw}
	dec3 := engineAdmit(t, e, d3)
	if dec3.Allowed || dec3.Reason != "budget_exhausted" || dec3.RetryAfter != 5*time.Hour {
		t.Fatalf("expected denial with RetryAfter=5h during debt window, got %+v", dec3)
	}
	// Once 5h elapses from overrunSettleAt, RollingDebt expires cleanly.
	afterDebt := overrunSettleAt.Add(5 * time.Hour)
	now.Store(afterDebt.UnixNano())
	bal, err = e.DrawBalance(context.Background(), "tenant", draw, afterDebt)
	if err != nil {
		t.Fatal(err)
	}
	if bal.Consumed != 0 || bal.Available != 100 {
		t.Fatalf("rolling debt failed to expire at RollingDebtUntil: %+v", bal)
	}
}

func TestRecoverAttemptsPreservesActiveRollingHoldAcrossSubBuckets(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 9, 50, 0, time.UTC) // 10s before [10:00, 10:10) ends
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))

	draw := BudgetDraw{
		ID:     "rolling-5h",
		Unit:   DrawTokens,
		Limit:  100,
		Period: Period{Kind: "rolling", Duration: 5 * time.Hour},
	}
	d1 := engineFixtureDemand(base, "r-subbucket", 40)
	d1.Budgets = []BudgetDraw{draw}
	if dec := engineAdmit(t, e, d1); !dec.Allowed {
		t.Fatalf("admit failed: %+v", dec)
	}

	// Cross sub-bucket boundary (20s after admit): still within 5h rolling duration -> must NOT abort.
	now.Store(base.Add(20 * time.Second).UnixNano())
	rec, err := NewRecovery(e, nil)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := rec.RecoverAttempts(context.Background(), RecoveryPage{TenantID: "tenant", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Aborted != 0 || rep.Pending != 1 {
		t.Fatalf("RecoverAttempts aborted active rolling hold across sub-bucket: %+v", rep)
	}
	if _, err := e.ClaimDispatch(context.Background(), "tenant", d1.AttemptID); err != nil {
		t.Fatalf("ClaimDispatch failed after recovery sweep: %v", err)
	}
}

func TestRollingRetryAfterNoInt64OverflowAndBudgetBalancePrunesRolling(t *testing.T) {
	// C1-P1-1: large int64 overrun + multi-bucket accumulation must not wrap negative.
	state := budgetRecord{
		Rolling: []rollingBucket{
			{Start: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC), Consumed: 20},
			{Start: time.Date(2026, 3, 1, 10, 10, 0, 0, time.UTC), Consumed: (1<<63 - 1) - 10},
		},
	}
	limit := BudgetLimit{Demand: (1<<63 - 1) - 10, Period: &Period{Kind: "rolling", Duration: 5 * time.Hour}}
	retry := rollingRetryAfter(state, limit, -5, time.Date(2026, 3, 1, 14, 0, 0, 0, time.UTC))
	if retry != 70*time.Minute {
		t.Fatalf("rollingRetryAfter = %v, want 1h10m", retry)
	}

	// C1-P1-2: Engine.BudgetBalance prunes expired rolling buckets for policy-level rolling budgets.
	base := time.Date(2026, 3, 1, 10, 5, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	p := drawPolicy(base)
	p.Budgets = []BudgetRule{{
		ID:      "pol-rolling-5h",
		Scope:   Scope{Kind: "tenant"},
		MeterID: "tokens",
		Limit:   100,
		Period:  Period{Kind: "rolling", Duration: 5 * time.Hour},
	}}
	e := drawEngine(t, &now, p)
	d1 := engineFixtureDemand(base, "p1", 60)
	if dec := engineAdmit(t, e, d1); !dec.Allowed {
		t.Fatal(dec)
	}
	drawSettle(t, e, d1, Vector{"requests": 1, "tokens": 60}, "ev-p1")
	plan, err := e.policy.Resolve(d1, base)
	if err != nil {
		t.Fatal(err)
	}
	key := plan.Budgets[0].Key
	now.Store(base.Add(6 * time.Hour).UnixNano())
	bal, err := e.BudgetBalance(context.Background(), "tenant", key)
	if err != nil {
		t.Fatal(err)
	}
	if bal.Consumed != 0 || bal.Available != 100 {
		t.Fatalf("Engine.BudgetBalance returned stale rolling state: %+v", bal)
	}
}

func TestRollingBudgetSharingRulesAreRejected(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	fixedPeriod := Period{Kind: "fixed", Start: base, End: base.Add(24 * time.Hour)}
	rollingPeriod := Period{Kind: "rolling", Duration: 5 * time.Hour}

	for _, tc := range []struct {
		name           string
		lenderPeriod   Period
		borrowerPeriod Period
	}{
		{"rolling_lender", rollingPeriod, fixedPeriod},
		{"rolling_borrower", fixedPeriod, rollingPeriod},
		{"both_rolling", rollingPeriod, rollingPeriod},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := drawPolicy(base)
			p.Accounts = []Account{
				{ID: "acct-a", Priority: 2, TenantWide: true},
				{ID: "acct-b", Priority: 1, TenantWide: true},
			}
			p.Budgets = []BudgetRule{
				{ID: "lender", Scope: Scope{Kind: "account", ID: "acct-a"}, MeterID: "tokens", Limit: 100, Period: tc.lenderPeriod},
				{ID: "borrower", Scope: Scope{Kind: "account", ID: "acct-b"}, MeterID: "tokens", Limit: 10, Period: tc.borrowerPeriod},
			}
			p.Sharing = []LoanRule{
				{ID: "share-ab", LenderRuleID: "lender", BorrowerRuleID: "borrower", MaxAmount: 80, MaxDuration: time.Hour},
			}
			if _, err := Compile(p); err == nil {
				t.Fatalf("expected Compile to reject sharing rule with %s", tc.name)
			}
		})
	}
	if _, err := loanBudgetLimit(&CompiledPolicy{}, BudgetRule{ID: "r", Scope: Scope{Kind: "account", ID: "acct-a"}, MeterID: "tokens", Limit: 100, Period: rollingPeriod}, base); err == nil {
		t.Fatalf("expected loanBudgetLimit to reject rolling budget")
	}
}

func TestClaimDispatchRejectsExpiredRollingReservation(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))

	draw := BudgetDraw{
		ID:     "rolling-1m",
		Unit:   DrawTokens,
		Limit:  100,
		Period: Period{Kind: "rolling", Duration: time.Minute},
	}
	d1 := engineFixtureDemand(base, "stale-rolling-admit", 100)
	d1.Budgets = []BudgetDraw{draw}
	// Extend membership past 2 minutes so only the rolling reservation expiry triggers denial.
	d1.Principal.Membership.ExpiresAt = base.Add(time.Hour)
	if dec := engineAdmit(t, e, d1); !dec.Allowed {
		t.Fatalf("admit failed: %+v", dec)
	}

	// Advance 2 minutes past the 1-minute rolling window without dispatching: ClaimDispatch must refuse with ErrDenied.
	now.Store(base.Add(2 * time.Minute).UnixNano())
	if _, err := e.ClaimDispatch(context.Background(), "tenant", d1.AttemptID); !errors.Is(err, ErrDenied) {
		t.Fatalf("expected ClaimDispatch to reject expired rolling reservation with ErrDenied, got %v", err)
	}

	// Recovery aborts the expired undispatched rolling hold cleanly, freeing capacity.
	rec, err := NewRecovery(e, nil)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := rec.RecoverAttempts(context.Background(), RecoveryPage{TenantID: "tenant", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Aborted != 1 {
		t.Fatalf("expected RecoverAttempts to abort 1 expired rolling admission, got %+v", rep)
	}
}

func TestRollingThresholdCrossingsResetAfterAging(t *testing.T) {
	base := time.Date(2026, 3, 1, 10, 5, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))

	draw := BudgetDraw{
		ID:         "rolling-5h",
		Unit:       DrawTokens,
		Limit:      100,
		Period:     Period{Kind: "rolling", Duration: 5 * time.Hour},
		Thresholds: []int{50, 80, 100},
	}

	// Cross 50% at 10:05 (60/100 consumed).
	d1 := engineFixtureDemand(base, "r-thresh-1", 60)
	d1.Principal.Membership.ExpiresAt = base.Add(24 * time.Hour)
	d1.Budgets = []BudgetDraw{draw}
	if dec := engineAdmit(t, e, d1); !dec.Allowed {
		t.Fatalf("d1 admit failed: %+v", dec)
	}
	drawSettle(t, e, d1, Vector{"requests": 1, "tokens": 60}, "ev-thresh-1")

	// Cross 80% at 10:40 (90/100 consumed).
	t2 := base.Add(35 * time.Minute)
	now.Store(t2.UnixNano())
	d2 := engineFixtureDemand(t2, "r-thresh-2", 30)
	d2.Principal.Membership.ExpiresAt = base.Add(24 * time.Hour)
	d2.Budgets = []BudgetDraw{draw}
	if dec := engineAdmit(t, e, d2); !dec.Allowed {
		t.Fatalf("d2 admit failed: %+v", dec)
	}
	drawSettle(t, e, d2, Vector{"requests": 1, "tokens": 30}, "ev-thresh-2")

	bal, err := e.DrawBalance(context.Background(), "tenant", draw, t2)
	if err != nil {
		t.Fatal(err)
	}
	if len(bal.Crossed) != 2 || bal.Crossed[0].Percent != 50 || bal.Crossed[1].Percent != 80 {
		t.Fatalf("initial crossings = %+v, want [50, 80]", bal.Crossed)
	}

	// Age out the 10:05 bucket (15:25 -> 5h window starts at 10:25): 30/100 remains, so both 50% and 80% must drop.
	t3 := base.Add(5*time.Hour + 20*time.Minute)
	now.Store(t3.UnixNano())
	bal, err = e.DrawBalance(context.Background(), "tenant", draw, t3)
	if err != nil {
		t.Fatal(err)
	}
	if bal.Consumed != 30 {
		t.Fatalf("consumed after partial aging = %d, want 30", bal.Consumed)
	}
	if len(bal.Crossed) != 0 {
		t.Fatalf("expected stale crossings cleared after aging, got %+v", bal.Crossed)
	}

	// New consumption pushing back to 90/100 must re-fire 50% and 80% with updated timestamps.
	d3 := engineFixtureDemand(t3, "r-thresh-3", 60)
	d3.Principal.Membership.ExpiresAt = base.Add(24 * time.Hour)
	d3.Budgets = []BudgetDraw{draw}
	if dec := engineAdmit(t, e, d3); !dec.Allowed {
		t.Fatalf("d3 admit failed: %+v", dec)
	}
	drawSettle(t, e, d3, Vector{"requests": 1, "tokens": 60}, "ev-thresh-3")

	bal, err = e.DrawBalance(context.Background(), "tenant", draw, t3)
	if err != nil {
		t.Fatal(err)
	}
	if len(bal.Crossed) != 2 || !bal.Crossed[0].At.Equal(t3) || !bal.Crossed[1].At.Equal(t3) {
		t.Fatalf("expected re-fired 50%%/80%% crossings at %v, got %+v", t3, bal.Crossed)
	}

	// Age out everything (6h later): 0/100 consumed, then 100/100 fires 50%, 80%, 100%.
	t4 := t3.Add(6 * time.Hour)
	now.Store(t4.UnixNano())
	d4 := engineFixtureDemand(t4, "r-thresh-4", 100)
	d4.Principal.Membership.ExpiresAt = base.Add(24 * time.Hour)
	d4.Budgets = []BudgetDraw{draw}
	if dec := engineAdmit(t, e, d4); !dec.Allowed {
		t.Fatalf("d4 admit failed: %+v", dec)
	}
	drawSettle(t, e, d4, Vector{"requests": 1, "tokens": 100}, "ev-thresh-4")

	bal, err = e.DrawBalance(context.Background(), "tenant", draw, t4)
	if err != nil {
		t.Fatal(err)
	}
	if len(bal.Crossed) != 3 || bal.Crossed[0].Percent != 50 || bal.Crossed[1].Percent != 80 || bal.Crossed[2].Percent != 100 {
		t.Fatalf("expected 50/80/100 crossings after full reset, got %+v", bal.Crossed)
	}
	for _, c := range bal.Crossed {
		if !c.At.Equal(t4) {
			t.Fatalf("crossing %d%% had stale timestamp %v, want %v", c.Percent, c.At, t4)
		}
	}
}
