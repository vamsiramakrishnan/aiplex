package quotaplex

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestBudgetBalanceRollingTenantDrawPrunesAndDoesNotCollideWithPolicyRuleID verifies S4-11:
//  1. Engine.BudgetBalance prunes rolling windows using record.RollingDuration and
//     record.RollingGranularity so rolling tenant BudgetDraws prune accurately once
//     their rolling window elapses (matching Engine.DrawBalance).
//  2. An unrelated rolling policy BudgetRule with the same ID and a different
//     duration does not collide with a tenant BudgetDraw in Engine.BudgetBalance.
func TestBudgetBalanceRollingTenantDrawPrunesAndDoesNotCollideWithPolicyRuleID(t *testing.T) {
	base := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())

	var failures []string

	// Sub-vector A: Rolling tenant BudgetDraw with no matching policy BudgetRule prunes in BudgetBalance.
	{
		e := drawEngine(t, &now, drawPolicy(base))
		rollingDraw := BudgetDraw{
			ID:     "team-rolling",
			Unit:   DrawTokens,
			Limit:  100,
			Period: Period{Kind: "rolling", Duration: 5 * time.Minute},
		}
		d := engineFixtureDemand(base, "roll-draw-1", 80)
		d.Budgets = []BudgetDraw{rollingDraw}
		if dec := engineAdmit(t, e, d); !dec.Allowed {
			t.Fatalf("admit failed: %+v", dec)
		}
		drawSettle(t, e, d, Vector{"requests": 1, "tokens": 80}, "ev-roll-1")

		// Advance clock 10 minutes (> 5m rolling window).
		after := base.Add(10 * time.Minute)
		now.Store(after.UnixNano())

		drawBal, err := e.DrawBalance(context.Background(), "tenant", rollingDraw, after)
		if err != nil {
			t.Fatalf("DrawBalance: %v", err)
		}
		rawBal, err := e.BudgetBalance(context.Background(), "tenant", drawBal.Key)
		if err != nil {
			t.Fatalf("BudgetBalance: %v", err)
		}
		if rawBal.Consumed != 0 || rawBal.Available != 100 {
			failures = append(failures, fmt.Sprintf(
				"BudgetBalance on expired 5m rolling tenant draw returned stale Consumed=%d Available=%d (DrawBalance returned Consumed=%d Available=%d)",
				rawBal.Consumed, rawBal.Available, drawBal.Consumed, drawBal.Available))
		}
	}

	// Sub-vector B: Unrelated rolling policy BudgetRule with same ID ("shared-id", 1h) does not collide
	// with 5m tenant BudgetDraw ("shared-id").
	{
		now.Store(base.UnixNano())
		p := drawPolicy(base)
		p.Budgets = []BudgetRule{{
			ID:      "shared-id",
			Scope:   Scope{Kind: "tenant"},
			MeterID: "tokens",
			Limit:   1000,
			Period:  Period{Kind: "rolling", Duration: time.Hour},
		}}
		e := drawEngine(t, &now, p)
		tenantDraw := BudgetDraw{
			ID:     "shared-id",
			Unit:   DrawTokens,
			Limit:  100,
			Period: Period{Kind: "rolling", Duration: 5 * time.Minute},
		}
		d := engineFixtureDemand(base, "roll-collide-1", 50)
		d.Budgets = []BudgetDraw{tenantDraw}
		if dec := engineAdmit(t, e, d); !dec.Allowed {
			t.Fatalf("admit failed: %+v", dec)
		}
		drawSettle(t, e, d, Vector{"requests": 1, "tokens": 50}, "ev-collide-1")

		w, err := tenantDraw.Period.Resolve(base)
		if err != nil {
			t.Fatal(err)
		}
		key := DrawKey(e.PolicyID(), tenantDraw, w)
		bal, err := e.BudgetBalance(context.Background(), "tenant", key)
		if err != nil {
			failures = append(failures, fmt.Sprintf(
				"BudgetBalance on 5m tenant BudgetDraw(ID=%q) falsely matched 1h policy BudgetRule(ID=%q) and failed with: %v",
				tenantDraw.ID, p.Budgets[0].ID, err))
		} else if bal.Consumed != 50 || bal.Available != 50 {
			failures = append(failures, fmt.Sprintf("unexpected balance: %+v", bal))
		}
	}

	if len(failures) > 0 {
		t.Fatalf("Engine.BudgetBalance rolling tenant draw failures:\n- %s", strings.Join(failures, "\n- "))
	}
}

// TestAdmitMaxDrawsPerDemandWithActivePolicyLoansFitsMaxTransactionRecords verifies S4-11:
// a maximal 31-rule compiled Policy with 8 active loans per borrower (153 records)
// plus MaxDrawsPerDemand (256) valid draws (409 total records) admits atomically
// within MaxTransactionRecords (448 < 500 Firestore limit).
func TestAdmitMaxDrawsPerDemandWithActivePolicyLoansFitsMaxTransactionRecords(t *testing.T) {
	base := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())

	win := Period{Kind: "fixed", Start: base.Add(-time.Hour), End: base.Add(23 * time.Hour)}
	p := Policy{
		Version:     Version,
		TenantID:    "tenant",
		ID:          "loan-and-draws",
		Revision:    1,
		EffectiveAt: base.Add(-time.Hour),
		Meters: map[string]Meter{
			"requests": {ID: "requests", Unit: "requests"},
			"tokens":   {ID: "tokens", Unit: "tokens"},
		},
		Accounts: []Account{
			{ID: "lender-acct", Priority: 1, TenantWide: true},
			{ID: "borrower-acct", Priority: 10, TenantWide: true},
		},
		Budgets: []BudgetRule{
			{ID: "lender", Scope: Scope{Kind: "account", ID: "lender-acct"}, MeterID: "tokens", Limit: 1_000_000, Period: win},
		},
	}
	for i := 0; i < 15; i++ {
		bID := fmt.Sprintf("borrower-%02d", i)
		lID := fmt.Sprintf("loan-rule-%02d", i)
		p.Budgets = append(p.Budgets, BudgetRule{
			ID:      bID,
			Scope:   Scope{Kind: "account", ID: "borrower-acct"},
			MeterID: "tokens",
			Limit:   10_000,
			Period:  win,
		})
		p.Sharing = append(p.Sharing, LoanRule{
			ID:             lID,
			LenderRuleID:   "lender",
			BorrowerRuleID: bID,
			MaxAmount:      1_000,
			ProtectedFloor: 0,
			MaxDuration:    2 * time.Hour,
		})
	}
	// Total rules: 1 + 15 + 15 = 31 <= maxPolicyRules (32).
	e := drawEngine(t, &now, p)

	for i := 0; i < 15; i++ {
		lID := fmt.Sprintf("loan-rule-%02d", i)
		for j := 0; j < maxBudgetLoans; j++ {
			_, err := e.GrantLoan(context.Background(), LoanRequest{
				TenantID:  "tenant",
				ID:        fmt.Sprintf("loan-%02d-%d", i, j),
				RuleID:    lID,
				Amount:    10,
				ExpiresAt: base.Add(time.Hour),
			})
			if err != nil {
				t.Fatalf("GrantLoan(%d,%d): %v", i, j, err)
			}
		}
	}

	draws := make([]BudgetDraw, MaxDrawsPerDemand)
	for i := range draws {
		draws[i] = BudgetDraw{
			ID:       fmt.Sprintf("tb-%02d", i/8),
			WindowID: fmt.Sprintf("w-%d", i%8),
			Unit:     DrawTokens,
			Limit:    10_000,
			Period:   win,
		}
	}
	demand := engineFixtureDemand(base, "admit-max-draws-with-loans", 10)
	demand.FundingAccountID = "borrower-acct"
	demand.Budgets = draws
	if err := ValidateDemand(demand); err != nil {
		t.Fatalf("ValidateDemand unexpectedly rejected valid demand: %v", err)
	}

	dec, err := e.Admit(context.Background(), demand)
	if err != nil || !dec.Allowed {
		t.Fatalf("expected valid 31-rule policy + MaxDrawsPerDemand (%d) draws to admit within MaxTransactionRecords (%d), got dec=%+v err=%v",
			MaxDrawsPerDemand, MaxTransactionRecords, dec, err)
	}
}

// TestValidateDrawAndCrossThresholdsPartitionScopeKeyAndDuplicateThresholds verifies S4-11:
//  1. ValidateDraw requires ScopeKey != "" when Partition is "per_principal" or "per_actor",
//     and requires ScopeKey == "" when Partition is "" or "shared".
//  2. ValidateDraw rejects duplicate Thresholds, and crossThresholds marks crossed
//     thresholds in `have` so duplicate entries can never be recorded.
func TestValidateDrawAndCrossThresholdsPartitionScopeKeyAndDuplicateThresholds(t *testing.T) {
	base := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	p := drawPeriod(base)
	var failures []string

	for _, bad := range []struct {
		name string
		draw BudgetDraw
	}{
		{"per_principal with empty ScopeKey", BudgetDraw{ID: "b1", Partition: "per_principal", ScopeKey: "", Unit: DrawTokens, Limit: 100, Period: p}},
		{"per_actor with empty ScopeKey", BudgetDraw{ID: "b2", Partition: "per_actor", ScopeKey: "", Unit: DrawTokens, Limit: 100, Period: p}},
		{"shared with non-empty ScopeKey", BudgetDraw{ID: "b3", Partition: "shared", ScopeKey: "principal:alice", Unit: DrawTokens, Limit: 100, Period: p}},
		{"default shared with non-empty ScopeKey", BudgetDraw{ID: "b3b", Partition: "", ScopeKey: "principal:alice", Unit: DrawTokens, Limit: 100, Period: p}},
		{"duplicate thresholds [50, 50]", BudgetDraw{ID: "b4", Unit: DrawTokens, Limit: 100, Period: p, Thresholds: []int{50, 50}}},
	} {
		if err := ValidateDraw(bad.draw); err == nil {
			failures = append(failures, fmt.Sprintf("ValidateDraw accepted %s: %+v", bad.name, bad.draw))
		}
	}

	for _, good := range []BudgetDraw{
		{ID: "ok-shared", Partition: "shared", ScopeKey: "", Unit: DrawTokens, Limit: 100, Period: p, Thresholds: []int{50, 80, 100}},
		{ID: "ok-principal", Partition: "per_principal", ScopeKey: "principal:alice", Unit: DrawTokens, Limit: 100, Period: p},
		{ID: "ok-actor", Partition: "per_actor", ScopeKey: "actor:agent-1", Unit: DrawTokens, Limit: 100, Period: p},
	} {
		if err := ValidateDraw(good); err != nil {
			failures = append(failures, fmt.Sprintf("ValidateDraw rejected valid draw %+v: %v", good, err))
		}
	}

	// Verify Engine.Admit fails closed on duplicate thresholds and crossThresholds deduplicates directly.
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))
	dupDraw := BudgetDraw{ID: "dup-thresh", Unit: DrawTokens, Limit: 100, Period: p, Thresholds: []int{50, 50}}
	d := engineFixtureDemand(base, "dup-thresh-1", 60)
	d.Budgets = []BudgetDraw{dupDraw}
	if _, err := e.Admit(context.Background(), d); err == nil {
		failures = append(failures, "Engine.Admit accepted demand with duplicate thresholds [50, 50]")
	}

	crossed := crossThresholds(&budgetRecord{Consumed: 60}, BudgetLimit{Limit: 100, Thresholds: []int{50, 50}}, base)
	if len(crossed) != 1 || crossed[0].Percent != 50 {
		failures = append(failures, fmt.Sprintf("crossThresholds failed to deduplicate [50, 50]: %+v", crossed))
	}

	if len(failures) > 0 {
		t.Fatalf("BudgetDraw partition/threshold validation & crossing bugs:\n- %s", strings.Join(failures, "\n- "))
	}
}

// TestDrawBalanceAvailableUnderflowReturnsQuantityOverflow verifies S4-11:
// Engine.DrawBalance uses budgetAvailable(record, d.Limit) and returns
// ErrQuantityOverflow when Limit - Held - Consumed < math.MinInt64.
func TestDrawBalanceAvailableUnderflowReturnsQuantityOverflow(t *testing.T) {
	base := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())

	p := drawPolicy(base)
	p.PriceBooks = nil
	e := drawEngine(t, &now, p)
	win := drawPeriod(base)

	highDraw := BudgetDraw{ID: "underflow-draw", Unit: DrawTokens, Limit: math.MaxInt64, Period: win}
	d1 := engineFixtureDemand(base, "uf-1", 100)
	d1.Budgets = []BudgetDraw{highDraw}
	if dec := engineAdmit(t, e, d1); !dec.Allowed {
		t.Fatalf("d1 admit: %+v", dec)
	}
	d2 := engineFixtureDemand(base, "uf-2", 100)
	d2.Budgets = []BudgetDraw{highDraw}
	if dec := engineAdmit(t, e, d2); !dec.Allowed {
		t.Fatalf("d2 admit: %+v", dec)
	}
	// d1 settles with massive overrun Consumed=MaxInt64 while d2 still holds Held=100.
	drawSettle(t, e, d1, Vector{"requests": 1, "tokens": math.MaxInt64}, "ev-uf-1")

	// Operator lowers budget limit to 0 (same DrawShape/DrawKey since Limit is not in DrawShape).
	zeroDraw := highDraw
	zeroDraw.Limit = 0

	// Engine.Admit (via budgetAvailable) fails closed with ErrQuantityOverflow on zeroDraw:
	d3 := engineFixtureDemand(base, "uf-3", 1)
	d3.Budgets = []BudgetDraw{zeroDraw}
	_, admitErr := e.Admit(context.Background(), d3)
	if !errors.Is(admitErr, ErrQuantityOverflow) {
		t.Fatalf("expected Engine.Admit to return ErrQuantityOverflow, got %v", admitErr)
	}

	// Engine.DrawBalance must ALSO return ErrQuantityOverflow, never Available=0, err=nil!
	drawBal, drawBalErr := e.DrawBalance(context.Background(), "tenant", zeroDraw, base)
	if !errors.Is(drawBalErr, ErrQuantityOverflow) {
		t.Fatalf("expected Engine.DrawBalance to return ErrQuantityOverflow when Limit-Held-Consumed < MinInt64, got err=%v Available=%d (Held=%d Consumed=%d)",
			drawBalErr, drawBal.Available, drawBal.Held, drawBal.Consumed)
	}
}

// TestSafe_QuotaPlex_NegativeQuantitiesPriceOverflowZeroLimitsAndMissingMetersFailClosed verifies
// that negative bounds/usages/limits, rational price & population overflows, zero request bounds,
// unpriced billable meters, and zero-capacity budgets fail closed.
func TestSafe_QuotaPlex_NegativeQuantitiesPriceOverflowZeroLimitsAndMissingMetersFailClosed(t *testing.T) {
	base := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())

	// 1. Negative vector & price overflow checks.
	if err := ValidateVector(Vector{"tokens": -1}); err == nil {
		t.Fatal("expected negative vector quantity to fail closed")
	}
	meters := map[string]Meter{
		"tokens": {ID: "tokens", Unit: "tokens", Billable: true},
		"usd":    {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
	}
	if _, err := PriceUsage(
		Vector{"tokens": math.MaxInt64},
		[]UnitPrice{{MeterID: "tokens", MoneyMeterID: "usd", Numerator: math.MaxInt64, Denominator: 1}},
		meters,
	); !errors.Is(err, ErrQuantityOverflow) {
		t.Fatalf("expected PriceUsage overflow to return ErrQuantityOverflow, got %v", err)
	}
	if err := ValidatePrices(meters, []UnitPrice{{MeterID: "tokens", MoneyMeterID: "usd", Numerator: -1, Denominator: 1}}); err == nil {
		t.Fatal("expected negative UnitPrice.Numerator to fail closed")
	}
	if err := ValidatePrices(meters, []UnitPrice{{MeterID: "tokens", MoneyMeterID: "usd", Numerator: 1, Denominator: 0}}); err == nil {
		t.Fatal("expected zero UnitPrice.Denominator to fail closed")
	}

	// 2. Population count * per_member int64 overflow rejected at Compile.
	popPolicy := drawPolicy(base)
	grp := GroupRef{Source: "dir", ID: "eng"}
	popPolicy.Budgets = []BudgetRule{{
		ID:      "pop-overflow",
		Scope:   Scope{Kind: "group", Group: &grp, SubjectRole: "principal"},
		MeterID: "tokens",
		Period:  drawPeriod(base),
		Population: &PopulationAllocation{
			Ref:        engineFixtureDemand(base, "x", 1).Principal.Membership.Ref,
			Group:      grp,
			Count:      1 << 32,
			PerMember:  1 << 32,
			ObservedAt: base,
		},
	}}
	if _, err := Compile(popPolicy); !errors.Is(err, ErrQuantityOverflow) {
		t.Fatalf("expected population Count*PerMember overflow to return ErrQuantityOverflow, got %v", err)
	}

	// 3. Multi-meter token draw sum overflow denied cleanly with quantity_overflow.
	sumPol := drawPolicy(base)
	sumPol.PriceBooks = nil
	sumPol.Meters["tokens_b"] = Meter{ID: "tokens_b", Unit: "tokens"}
	e := drawEngine(t, &now, sumPol)
	dOverflow := engineFixtureDemand(base, "sum-overflow", math.MaxInt64)
	dOverflow.Bounds["tokens_b"] = 10
	dOverflow.Budgets = []BudgetDraw{{ID: "sum-cap", Unit: DrawTokens, Limit: math.MaxInt64, Period: drawPeriod(base)}}
	dec := engineAdmit(t, e, dOverflow)
	if dec.Allowed || dec.Reason != "quantity_overflow" || dec.BudgetID != "sum-cap" {
		t.Fatalf("expected multi-meter draw sum overflow to deny with quantity_overflow on sum-cap, got %+v", dec)
	}

	// 4. Zero request bound on requests meter denied with unsupported_meter, and Limit=0 denies positive demand.
	dZeroReq := engineFixtureDemand(base, "zero-req", 10)
	dZeroReq.Bounds["requests"] = 0
	if decZero := engineAdmit(t, e, dZeroReq); decZero.Allowed || decZero.Reason != "unsupported_meter" {
		t.Fatalf("expected 0 requests bound to deny with unsupported_meter, got %+v", decZero)
	}
	dZeroLimit := engineFixtureDemand(base, "zero-limit", 1)
	dZeroLimit.Budgets = []BudgetDraw{{ID: "blocked", Unit: DrawTokens, Limit: 0, Period: drawPeriod(base)}}
	if decBlocked := engineAdmit(t, e, dZeroLimit); decBlocked.Allowed || decBlocked.Reason != "budget_exhausted" || decBlocked.BudgetID != "blocked" {
		t.Fatalf("expected Limit=0 draw to deny positive demand with budget_exhausted, got %+v", decBlocked)
	}
}
