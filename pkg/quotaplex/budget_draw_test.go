package quotaplex

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func drawPolicy(now time.Time) Policy {
	p := engineFixturePolicy(now)
	p.Budgets, p.Rates, p.Concurrency = nil, nil, nil
	// A control the draws do not depend on, so the policy compiles.
	p.Concurrency = []ConcurrencyRule{{ID: "active", Scope: Scope{Kind: "tenant"}, Limit: 1000}}
	return p
}

func drawPeriod(now time.Time) Period {
	return Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(23 * time.Hour)}
}

func drawEngine(t *testing.T, now *atomic.Int64, policy Policy) *Engine {
	t.Helper()
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	engine := engineFixture(t, policy, clock, NewMemoryStore())
	engineActivate(t, engine, "")
	return engine
}

func drawSettle(t *testing.T, e *Engine, d Demand, usage Vector, event string) {
	t.Helper()
	claim, err := e.ClaimDispatch(context.Background(), d.Context.TenantID, d.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Settle(context.Background(), Settlement{TenantID: d.Context.TenantID, AttemptID: d.AttemptID, EventID: event, Claim: claim, Usage: usage}); err != nil {
		t.Fatal(err)
	}
}

func TestDrawTokensSumMetersAndDenyNamesBudget(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))
	draw := BudgetDraw{ID: "team", Unit: DrawTokens, Limit: 100, Period: drawPeriod(base), Thresholds: []int{50, 100}}
	d1 := engineFixtureDemand(base, "a1", 60)
	d1.Budgets = []BudgetDraw{draw}
	if dec := engineAdmit(t, e, d1); !dec.Allowed {
		t.Fatal(dec)
	}
	d2 := engineFixtureDemand(base, "a2", 50)
	d2.Budgets = []BudgetDraw{draw}
	dec := engineAdmit(t, e, d2)
	if dec.Allowed || dec.Reason != "budget_exhausted" || dec.BudgetID != "team" {
		t.Fatalf("reservation must count held tokens and name the budget: %+v", dec)
	}
	bal, err := e.DrawBalance(context.Background(), "tenant", draw, base)
	if err != nil || bal.Held != 60 || bal.Consumed != 0 || bal.Available != 40 {
		t.Fatalf("%+v %v", bal, err)
	}
	// Settle with less than reserved: the hold is released, only usage counts.
	drawSettle(t, e, d1, Vector{"requests": 1, "tokens": 55}, "e1")
	bal, _ = e.DrawBalance(context.Background(), "tenant", draw, base)
	if bal.Held != 0 || bal.Consumed != 55 || bal.Available != 45 || len(bal.Crossed) != 1 || bal.Crossed[0].Percent != 50 {
		t.Fatalf("settlement/threshold: %+v", bal)
	}
	// The same denial replays the original shortfall even though the live
	// balance changed after settlement of the first request.
	replay := engineAdmit(t, e, d2)
	if replay != dec || replay.Shortfall != (BudgetShortfall{Available: 40, Reservation: 50, Held: 60}) {
		t.Fatalf("denial replay lost admission snapshot: %+v vs %+v", replay, dec)
	}
}

func TestDrawRequestsAndAbortReleases(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))
	draw := BudgetDraw{ID: "reqs", Unit: DrawRequests, Limit: 2, Period: drawPeriod(base)}
	admit := func(id string) Decision {
		d := engineFixtureDemand(base, id, 1)
		d.Budgets = []BudgetDraw{draw}
		return engineAdmit(t, e, d)
	}
	if !admit("r1").Allowed || !admit("r2").Allowed {
		t.Fatal("first two requests fit")
	}
	if dec := admit("r3"); dec.Allowed || dec.BudgetID != "reqs" {
		t.Fatal(dec)
	}
	// A known-undispatched attempt (hook denial, cache hit) draws nothing.
	if err := e.Abort(context.Background(), "tenant", "r2"); err != nil {
		t.Fatal(err)
	}
	if !admit("r4").Allowed {
		t.Fatal("aborted attempt must release its request")
	}
	bal, _ := e.DrawBalance(context.Background(), "tenant", draw, base)
	if bal.Consumed != 0 || bal.Held != 2 {
		t.Fatalf("%+v", bal)
	}
}

func costPolicy(now time.Time) Policy {
	p := drawPolicy(now)
	// tokens priced at 3/2 micro-dollars; tokens are Billable in the fixture.
	return p
}

func TestDrawCostUnknownPriceDenyAndFlag(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	policy := costPolicy(base)
	// A second billable meter that the price book does not price.
	policy.Meters["extra"] = Meter{ID: "extra", Unit: "tokens", Billable: true}
	e := drawEngine(t, &now, policy)
	deny := BudgetDraw{ID: "cost-deny", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 1000, Period: drawPeriod(base)}
	flag := BudgetDraw{ID: "cost-flag", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 1000, Period: drawPeriod(base), OnUnknownCost: UnknownCostAllowAndFlag}

	// Priced request: tokens bound 100 -> 150 micro-USD held.
	ok := engineFixtureDemand(base, "priced", 100)
	ok.Budgets = []BudgetDraw{deny}
	if dec := engineAdmit(t, e, ok); !dec.Allowed {
		t.Fatal(dec)
	}
	bal, _ := e.DrawBalance(context.Background(), "tenant", deny, base)
	if bal.Held != 150 || bal.Available != 850 {
		t.Fatalf("%+v", bal)
	}

	// Unpriced request (billable meter without a price): denied by default.
	unpriced := engineFixtureDemand(base, "unpriced", 10)
	unpriced.Bounds["extra"] = 5
	unpriced.Budgets = []BudgetDraw{deny}
	dec := engineAdmit(t, e, unpriced)
	if dec.Allowed || dec.Reason != "unpriced_meter" || dec.BudgetID != "cost-deny" {
		t.Fatalf("unknown price must deny, not count as zero: %+v", dec)
	}
	// allow_and_flag admits, holds nothing, and counts the unknown.
	unpriced2 := engineFixtureDemand(base, "unpriced2", 10)
	unpriced2.Bounds["extra"] = 5
	unpriced2.Budgets = []BudgetDraw{flag}
	if dec = engineAdmit(t, e, unpriced2); !dec.Allowed {
		t.Fatal(dec)
	}
	drawSettle(t, e, unpriced2, Vector{"requests": 1, "tokens": 10, "extra": 5}, "ev-flag")
	fb, _ := e.DrawBalance(context.Background(), "tenant", flag, base)
	if fb.UnknownCost != 1 || fb.Consumed != 0 || fb.Held != 0 {
		t.Fatalf("flagged request must be counted unknown and not as zero spend: %+v", fb)
	}
	// Settling the priced request consumes its actual cost.
	drawSettle(t, e, ok, Vector{"requests": 1, "tokens": 80}, "ev-ok")
	bal, _ = e.DrawBalance(context.Background(), "tenant", deny, base)
	if bal.Consumed != 120 || bal.Held != 0 {
		t.Fatalf("%+v", bal)
	}
}

func TestDrawCostWithoutMatchingMoneyMeterIsRefused(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))
	d := engineFixtureDemand(base, "eur", 1)
	d.Budgets = []BudgetDraw{{ID: "eur", Unit: DrawCost, Currency: "EUR", Scale: 6, Limit: 5, Period: drawPeriod(base)}}
	if dec := engineAdmit(t, e, d); dec.Allowed || dec.BudgetID != "eur" {
		t.Fatalf("a currency with no money meter cannot be enforced: %+v", dec)
	}
}

func TestDrawTreeParentAndChildAreBothChecked(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))
	parent := BudgetDraw{ID: "org", Unit: DrawTokens, Limit: 100, Period: drawPeriod(base)}
	a := BudgetDraw{ID: "team-a", Unit: DrawTokens, Limit: 80, Period: drawPeriod(base)}
	b := BudgetDraw{ID: "team-b", Unit: DrawTokens, Limit: 80, Period: drawPeriod(base)}
	admit := func(id string, tokens int64, leaf BudgetDraw) Decision {
		d := engineFixtureDemand(base, id, tokens)
		d.Budgets = []BudgetDraw{leaf, parent}
		return engineAdmit(t, e, d)
	}
	if !admit("a1", 70, a).Allowed {
		t.Fatal("a1")
	}
	dec := admit("b1", 40, b)
	if dec.Allowed || dec.BudgetID != "org" {
		t.Fatalf("parent exhaustion must block the sibling and name the parent: %+v", dec)
	}
	// Denial commits nothing to the child.
	bb, _ := e.DrawBalance(context.Background(), "tenant", b, base)
	if bb.Held != 0 {
		t.Fatalf("denied request leaked a hold: %+v", bb)
	}
	if dec = admit("a2", 20, a); dec.Allowed || dec.BudgetID != "team-a" {
		t.Fatalf("child limit: %+v", dec)
	}
}

func TestDrawConcurrentAdmissionsNeverExceedLimit(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))
	draw := BudgetDraw{ID: "race", Unit: DrawTokens, Limit: 500, Period: drawPeriod(base)}
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			d := engineFixtureDemand(base, "c"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+string(rune('A'+i/26)), 100)
			d.Budgets = []BudgetDraw{draw}
			dec, err := e.Admit(context.Background(), d)
			if err == nil && dec.Allowed {
				accepted.Add(1)
			}
		}(i)
	}
	wg.Wait()
	bal, _ := e.DrawBalance(context.Background(), "tenant", draw, base)
	if accepted.Load() != 5 || bal.Held != 500 || bal.Held+bal.Consumed > draw.Limit {
		t.Fatalf("held tokens must never exceed the limit: accepted=%d %+v", accepted.Load(), bal)
	}
}

func TestDrawWindowsResetAtBoundary(t *testing.T) {
	base := time.Date(2026, 1, 31, 23, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	policy := drawPolicy(base)
	e := drawEngine(t, &now, policy)
	anchor := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	draw := BudgetDraw{ID: "monthly", Unit: DrawRequests, Limit: 1, Period: Period{Kind: "calendar", Anchor: anchor, CalendarUnit: "month", TimeZone: "UTC"}}
	d := engineFixtureDemand(base, "jan", 1)
	d.Budgets = []BudgetDraw{draw}
	if !engineAdmit(t, e, d).Allowed {
		t.Fatal("jan")
	}
	d2 := engineFixtureDemand(base, "jan2", 1)
	d2.Budgets = []BudgetDraw{draw}
	if engineAdmit(t, e, d2).Allowed {
		t.Fatal("limit of one per month")
	}
	now.Store(base.Add(2 * time.Hour).UnixNano()) // 01:00 February
	d3 := engineFixtureDemand(base.Add(2*time.Hour), "feb", 1)
	d3.Budgets = []BudgetDraw{draw}
	if dec := engineAdmit(t, e, d3); !dec.Allowed {
		t.Fatalf("a new calendar window starts with a fresh counter: %+v", dec)
	}
}

func TestValidateDrawRejectsBadShapes(t *testing.T) {
	p := Period{Kind: "fixed", Start: time.Unix(0, 0).UTC().Add(time.Hour), End: time.Unix(0, 0).UTC().Add(2 * time.Hour)}
	for name, d := range map[string]BudgetDraw{
		"unit":      {ID: "x", Unit: "bytes", Period: p},
		"currency":  {ID: "x", Unit: DrawCost, Currency: "usd", Period: p},
		"threshold": {ID: "x", Unit: DrawTokens, Period: p, Thresholds: []int{0}},
		"cur-req":   {ID: "x", Unit: DrawRequests, Currency: "USD", Period: p},
		"negative":  {ID: "x", Unit: DrawTokens, Limit: -1, Period: p},
		"unknown":   {ID: "x", Unit: DrawCost, Currency: "USD", OnUnknownCost: "guess", Period: p},
		"rolling":   {ID: "x", Unit: DrawTokens, Period: Period{Kind: "rolling"}},
	} {
		if ValidateDraw(d) == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestMaxDrawsPerDemandSupportsMultiWindowBudgets(t *testing.T) {
	base := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	policy := drawPolicy(base)
	e := drawEngine(t, &now, policy)
	p := Period{Kind: "fixed", Start: base.Add(-time.Hour), End: base.Add(time.Hour)}

	// MaxDrawsPerDemand (32 budgets x 8 windows = 256 draws) must succeed at runtime admission.
	drawsMax := make([]BudgetDraw, MaxDrawsPerDemand)
	for i := range drawsMax {
		drawsMax[i] = BudgetDraw{
			ID:       fmt.Sprintf("budget-%03d", i/8),
			WindowID: fmt.Sprintf("w-%d", i%8),
			Unit:     DrawTokens,
			Limit:    1000,
			Period:   p,
		}
	}
	d := engineFixtureDemand(base, "multi-window-max", 10)
	d.Budgets = drawsMax
	if dec := engineAdmit(t, e, d); !dec.Allowed {
		t.Fatalf("expected %d multi-window draws to be admitted, got %+v", MaxDrawsPerDemand, dec)
	}

	// MaxDrawsPerDemand + 1 draws fails closed.
	drawsOver := append([]BudgetDraw(nil), drawsMax...)
	drawsOver = append(drawsOver, BudgetDraw{ID: "budget-extra", Unit: DrawTokens, Limit: 1000, Period: p})
	dOver := engineFixtureDemand(base, "multi-window-over", 10)
	dOver.Budgets = drawsOver
	if _, err := e.Admit(context.Background(), dOver); err == nil {
		t.Fatalf("expected %d draws to be rejected", MaxDrawsPerDemand+1)
	}
}

func TestDrawMeteringBasisValidationAndShape(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	p := drawPeriod(base)
	for _, basis := range []string{"", MeteringBasisNet, MeteringBasisGross} {
		d := BudgetDraw{ID: "cost", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 1000, Period: p, MeteringBasis: basis}
		if err := ValidateDraw(d); err != nil {
			t.Fatalf("valid cost basis %q rejected: %v", basis, err)
		}
	}
	for _, bad := range []BudgetDraw{
		{ID: "cost-bad", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 1000, Period: p, MeteringBasis: "foo"},
		{ID: "cost-case", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 1000, Period: p, MeteringBasis: "NET"},
		{ID: "req-basis", Unit: DrawRequests, Limit: 10, Period: p, MeteringBasis: MeteringBasisNet},
		{ID: "tok-basis", Unit: DrawTokens, Limit: 10, Period: p, MeteringBasis: MeteringBasisGross},
	} {
		if err := ValidateDraw(bad); err == nil {
			t.Errorf("expected ValidateDraw failure for %+v", bad)
		}
	}

	dDefault := BudgetDraw{ID: "cost", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 1000, Period: p}
	dNet := dDefault
	dNet.MeteringBasis = MeteringBasisNet
	dGross := dDefault
	dGross.MeteringBasis = MeteringBasisGross
	if DrawShape(dDefault) != DrawShape(dNet) {
		t.Fatalf("empty and net MeteringBasis must share DrawShape")
	}
	if DrawShape(dNet) == DrawShape(dGross) {
		t.Fatalf("gross MeteringBasis must isolate DrawShape from net")
	}
}

func TestDemandDiscountValidation(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		id   string
		num  int64
		den  int64
		ok   bool
	}{
		{name: "unset", ok: true},
		{name: "hundred_pct", id: "comp", num: 0, den: 1, ok: true},
		{name: "twenty_pct", id: "ent-20", num: 4, den: 5, ok: true},
		{name: "zero_pct", id: "zero", num: 1, den: 1, ok: true},
		{name: "neg_num", id: "bad", num: -1, den: 5, ok: false},
		{name: "neg_num_zero_den", id: "bad", num: -1, den: 0, ok: false},
		{name: "neg_den", id: "bad", num: 1, den: -5, ok: false},
		{name: "zero_den_pos_num", id: "bad", num: 1, den: 0, ok: false},
		{name: "num_gt_den", id: "bad", num: 6, den: 5, ok: false},
		{name: "bad_id_ctrl", id: "bad\nid", num: 1, den: 2, ok: false},
	} {
		d := engineFixtureDemand(base, "disc-"+tc.name, 10)
		d.DiscountID, d.DiscountNum, d.DiscountDen = tc.id, tc.num, tc.den
		err := ValidateDemand(d)
		if tc.ok && err != nil {
			t.Errorf("%s: unexpected error %v", tc.name, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("%s: expected validation error", tc.name)
		}
	}
}

func TestDualNetAndGrossBudgetDrawsWithExactSingleCeilingDiscount(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	store := NewMemoryStore()
	e := engineFixture(t, drawPolicy(base), func() time.Time { return time.Unix(0, now.Load()).UTC() }, store)
	engineActivate(t, e, "")

	netDraw := BudgetDraw{ID: "team-net", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 100, Period: drawPeriod(base), MeteringBasis: MeteringBasisNet}
	grossDraw := BudgetDraw{ID: "org-gross", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 100, Period: drawPeriod(base), MeteringBasis: MeteringBasisGross}

	// Unit price is 3/2, discount is 20% (num=4, den=5).
	// For 10 tokens: gross = ceil(15) = 15, net = ceil(15 * 4/5) = 12.
	// Settlement with 5 tokens tests exact single ceiling:
	// grossRat = 5 * 3/2 = 15/2 (7.5 -> ceil = 8)
	// netRat   = 15/2 * 4/5 = 6 (ceil = 6; double-rounding ceil(8 * 4/5) would have been 7!).
	d := engineFixtureDemand(base, "dual-1", 10)
	d.Budgets = []BudgetDraw{netDraw, grossDraw}
	d.DiscountID, d.DiscountNum, d.DiscountDen = "enterprise-20", 4, 5
	if dec := engineAdmit(t, e, d); !dec.Allowed {
		t.Fatalf("expected admit: %+v", dec)
	}
	netBal, err := e.DrawBalance(context.Background(), "tenant", netDraw, base)
	if err != nil || netBal.Held != 12 {
		t.Fatalf("net held=%d err=%v (want 12)", netBal.Held, err)
	}
	grossBal, err := e.DrawBalance(context.Background(), "tenant", grossDraw, base)
	if err != nil || grossBal.Held != 15 {
		t.Fatalf("gross held=%d err=%v (want 15)", grossBal.Held, err)
	}

	drawSettle(t, e, d, Vector{"requests": 1, "tokens": 5}, "ev-dual-1")
	netBal, _ = e.DrawBalance(context.Background(), "tenant", netDraw, base)
	grossBal, _ = e.DrawBalance(context.Background(), "tenant", grossDraw, base)
	if netBal.Held != 0 || netBal.Consumed != 6 {
		t.Fatalf("net settle=%+v (want held=0, consumed=6 exact single ceiling)", netBal)
	}
	if grossBal.Held != 0 || grossBal.Consumed != 8 {
		t.Fatalf("gross settle=%+v (want held=0, consumed=8)", grossBal)
	}
	var rec attemptRecord
	if err := store.View(context.Background(), "tenant", func(tx Tx) error {
		return tx.Get(attemptKind, d.AttemptID, &rec)
	}); err != nil {
		t.Fatal(err)
	}
	if rec.Actual["usd"] != 6 {
		t.Fatalf("attempt Actual[usd]=%d want 6", rec.Actual["usd"])
	}
	if rec.Plan.DiscountID != "enterprise-20" || rec.Plan.DiscountNum != 4 || rec.Plan.DiscountDen != 5 {
		t.Fatalf("plan discount not persisted immutably: %+v", rec.Plan)
	}
}

func TestHundredPercentDiscountFailsClosedOnUnpricedAndRespectsUnpricedSettlement(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	p := drawPolicy(base)
	p.Meters["extra"] = Meter{ID: "extra", Unit: "tokens", Billable: true}
	e := drawEngine(t, &now, p)

	denyCost := BudgetDraw{ID: "cost-deny", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 100, Period: drawPeriod(base)}
	unpriced := engineFixtureDemand(base, "free-unpriced", 10)
	unpriced.Bounds["extra"] = 5
	unpriced.DiscountID, unpriced.DiscountNum, unpriced.DiscountDen = "comp-100", 0, 1
	unpriced.Budgets = []BudgetDraw{denyCost}
	if dec := engineAdmit(t, e, unpriced); dec.Allowed || (dec.Reason != ReasonBudgetCostUnknown && dec.Reason != ReasonUnpricedMeter) {
		t.Fatalf("100%% discount must still fail closed on unpriced meter: %+v", dec)
	}

	flagCost := BudgetDraw{ID: "cost-flag", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 100, Period: drawPeriod(base), OnUnknownCost: UnknownCostAllowAndFlag}
	flagged := engineFixtureDemand(base, "free-flagged", 10)
	flagged.Bounds["extra"] = 5
	flagged.DiscountID, flagged.DiscountNum, flagged.DiscountDen = "comp-100", 0, 1
	flagged.Budgets = []BudgetDraw{flagCost}
	if dec := engineAdmit(t, e, flagged); !dec.Allowed {
		t.Fatalf("allow_and_flag with 100%% discount must admit: %+v", dec)
	}
	flagBal, _ := e.DrawBalance(context.Background(), "tenant", flagCost, base)
	if flagBal.UnknownCost != 1 || flagBal.Held != 0 {
		t.Fatalf("expected UnknownCost=1 Held=0, got %+v", flagBal)
	}

	// Priced meters with 100% discount hold and settle at 0; Settlement.Unpriced also settles both net & gross at 0.
	netDraw := BudgetDraw{ID: "net-free", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 100, Period: drawPeriod(base), MeteringBasis: MeteringBasisNet}
	grossDraw := BudgetDraw{ID: "gross-free", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 100, Period: drawPeriod(base), MeteringBasis: MeteringBasisGross}
	priced := engineFixtureDemand(base, "free-priced", 10)
	priced.DiscountID, priced.DiscountNum, priced.DiscountDen = "comp-100", 0, 1
	priced.Budgets = []BudgetDraw{netDraw, grossDraw}
	if dec := engineAdmit(t, e, priced); !dec.Allowed {
		t.Fatalf("priced 100%% discount failed: %+v", dec)
	}
	netBal, _ := e.DrawBalance(context.Background(), "tenant", netDraw, base)
	grossBal, _ := e.DrawBalance(context.Background(), "tenant", grossDraw, base)
	if netBal.Held != 0 || grossBal.Held != 15 {
		t.Fatalf("held mismatch: net=%+v gross=%+v", netBal, grossBal)
	}
	claim, err := e.ClaimDispatch(context.Background(), priced.Context.TenantID, priced.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Settle(context.Background(), Settlement{
		TenantID: priced.Context.TenantID, AttemptID: priced.AttemptID, EventID: "ev-cache", Claim: claim,
		Usage: Vector{"requests": 1, "tokens": 10}, Unpriced: true,
	}); err != nil {
		t.Fatal(err)
	}
	netBal, _ = e.DrawBalance(context.Background(), "tenant", netDraw, base)
	grossBal, _ = e.DrawBalance(context.Background(), "tenant", grossDraw, base)
	if netBal.Held != 0 || netBal.Consumed != 0 || grossBal.Held != 0 || grossBal.Consumed != 0 {
		t.Fatalf("unpriced settlement should consume 0 on both draws: net=%+v gross=%+v", netBal, grossBal)
	}
}

func TestGrossDrawOverrunFlagsDecisionOverrun(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))

	netDraw := BudgetDraw{ID: "net-cap", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 100, Period: drawPeriod(base), MeteringBasis: MeteringBasisNet}
	grossDraw := BudgetDraw{ID: "gross-cap", Unit: DrawCost, Currency: "USD", Scale: 6, Limit: 100, Period: drawPeriod(base), MeteringBasis: MeteringBasisGross}
	d := engineFixtureDemand(base, "overrun-1", 4)
	d.DiscountID, d.DiscountNum, d.DiscountDen = "half", 1, 2
	d.Budgets = []BudgetDraw{netDraw, grossDraw}
	if dec := engineAdmit(t, e, d); !dec.Allowed {
		t.Fatal(dec)
	}
	claim, err := e.ClaimDispatch(context.Background(), d.Context.TenantID, d.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := e.Settle(context.Background(), Settlement{
		TenantID: d.Context.TenantID, AttemptID: d.AttemptID, EventID: "ev-over", Claim: claim,
		Usage: Vector{"requests": 1, "tokens": 6},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !dec.Overrun {
		t.Fatalf("expected Overrun=true, got %+v", dec)
	}
	plan := Plan{
		Bounds: Vector{"tokens": 10, "usd": 10},
		Budgets: []BudgetLimit{
			{Key: "net", MeteringBasis: MeteringBasisNet, Demand: 5},
			{Key: "gross", MeteringBasis: MeteringBasisGross, Demand: 8},
		},
	}
	actual := Vector{"tokens": 10, "usd": 5}
	changes := []budgetMutation{
		{Key: "net", Consumed: 5},
		{Key: "gross", Consumed: 9},
	}
	if !settlementHasOverrun(plan, actual, changes) {
		t.Fatal("settlementHasOverrun must detect gross draw overrun even when actual equals bounds")
	}
	changes[1].Consumed = 8
	if settlementHasOverrun(plan, actual, changes) {
		t.Fatal("settlementHasOverrun falsely reported overrun when gross equals demand")
	}
}

func TestDrawBalancesAndGetAttempts(t *testing.T) {
	base := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))
	ctx := context.Background()

	// Empty and invalid tenant checks.
	if _, err := e.DrawBalances(ctx, "", nil, base); err == nil {
		t.Fatal("expected error for empty tenant in DrawBalances")
	}
	if got, err := e.DrawBalances(ctx, "tenant", nil, base); err != nil || len(got) != 0 {
		t.Fatalf("empty draws: got=%v err=%v", got, err)
	}
	if _, err := e.DrawBalances(ctx, "tenant", []BudgetDraw{{ID: "bad", Unit: "bogus"}}, base); err == nil {
		t.Fatal("expected ValidateDraw error in DrawBalances")
	}
	if _, err := e.GetAttempts(ctx, "", []string{"a1"}); err == nil {
		t.Fatal("expected error for empty tenant in GetAttempts")
	}
	if got, err := e.GetAttempts(ctx, "tenant", nil); err != nil || len(got) != 0 {
		t.Fatalf("empty ids: got=%v err=%v", got, err)
	}
	if got, err := e.GetAttempts(ctx, "tenant", []string{"", ""}); err != nil || len(got) != 0 {
		t.Fatalf("blank ids: got=%v err=%v", got, err)
	}

	fixedDraw := BudgetDraw{ID: "fixed-b", Unit: DrawTokens, Limit: 100, Period: drawPeriod(base)}
	rollingDraw := BudgetDraw{ID: "rolling-b", Unit: DrawTokens, Limit: 200, Period: Period{Kind: "rolling", Duration: time.Hour}}

	d1 := engineFixtureDemand(base, "att-1", 40)
	d1.Budgets = []BudgetDraw{fixedDraw, rollingDraw}
	if dec := engineAdmit(t, e, d1); !dec.Allowed {
		t.Fatalf("admit att-1: %+v", dec)
	}
	drawSettle(t, e, d1, Vector{"requests": 1, "tokens": 30}, "ev-1")

	d2 := engineFixtureDemand(base, "att-2", 25)
	d2.Budgets = []BudgetDraw{fixedDraw}
	if dec := engineAdmit(t, e, d2); !dec.Allowed {
		t.Fatalf("admit att-2: %+v", dec)
	}

	// Read multiple draws including duplicate key and rolling draw in one transaction.
	bals, err := e.DrawBalances(ctx, "tenant", []BudgetDraw{fixedDraw, rollingDraw, fixedDraw}, base)
	if err != nil {
		t.Fatalf("DrawBalances: %v", err)
	}
	if len(bals) != 3 {
		t.Fatalf("expected 3 balances, got %d", len(bals))
	}
	if bals[0].Consumed != 30 || bals[0].Held != 25 || bals[0].Available != 45 {
		t.Fatalf("unexpected fixed balance: %+v", bals[0])
	}
	if bals[1].Consumed != 30 || bals[1].Held != 0 || bals[1].Available != 170 {
		t.Fatalf("unexpected rolling balance: %+v", bals[1])
	}
	if bals[2].Consumed != bals[0].Consumed || bals[2].Held != bals[0].Held {
		t.Fatalf("duplicate draw balance mismatch: %+v vs %+v", bals[2], bals[0])
	}

	// Advance past rolling window duration and verify rolling pruning in DrawBalances.
	balsLater, err := e.DrawBalances(ctx, "tenant", []BudgetDraw{rollingDraw}, base.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("DrawBalances later: %v", err)
	}
	if balsLater[0].Consumed != 0 || balsLater[0].Available != 200 {
		t.Fatalf("expected rolling draw pruned after 2h, got %+v", balsLater[0])
	}

	// Batch read attempts with duplicates, blanks, and missing IDs.
	attempts, err := e.GetAttempts(ctx, "tenant", []string{"", "att-1", "att-2", "att-1", "missing-id"})
	if err != nil {
		t.Fatalf("GetAttempts: %v", err)
	}
	if len(attempts) != 2 {
		t.Fatalf("expected 2 attempts, got %d (%+v)", len(attempts), attempts)
	}
	if attempts["att-1"].Actual["tokens"] != 30 {
		t.Fatalf("unexpected att-1 actual: %+v", attempts["att-1"])
	}
	if attempts["att-2"].Demand.AttemptID != "att-2" {
		t.Fatalf("unexpected att-2: %+v", attempts["att-2"])
	}
}
