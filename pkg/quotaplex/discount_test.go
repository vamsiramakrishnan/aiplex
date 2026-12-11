package quotaplex

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestContractDiscountEffectiveWindowHoldAndSettlement(t *testing.T) {
	from := time.Date(2026, 12, 10, 0, 0, 0, 0, time.FixedZone("PST", -8*3600))
	until := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

	makePolicy := func() Policy {
		p := engineFixturePolicy(from.UTC())
		p.ExpiresAt = until.Add(48 * time.Hour)
		p.Budgets[0].Period = Period{Kind: "fixed", Start: from.UTC().Add(-time.Hour), End: until.Add(48 * time.Hour)}
		p.Budgets[1].Period = Period{Kind: "fixed", Start: from.UTC().Add(-time.Hour), End: until.Add(48 * time.Hour)}
		p.Rates[0].Burst, p.Rates[0].Rate = 100, 100
		p.Concurrency[0].Limit = 10
		p.PriceBooks[0].Prices = []UnitPrice{{MeterID: "tokens", MoneyMeterID: "usd", Numerator: 10, Denominator: 1}}
		p.PriceBooks[0].Discounts = []ContractDiscount{
			{
				ID:                 "enterprise-q4",
				PercentBasisPoints: 2500, // 25% off
				EffectiveFrom:      from,
				EffectiveUntil:     &until,
			},
		}
		return p
	}

	compiled, err := Compile(makePolicy())
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if compiled.Policy().PriceBooks[0].Discounts[0].EffectiveFrom.Location() != time.UTC {
		t.Fatalf("expected UTC normalized discount EffectiveFrom, got %v", compiled.Policy().PriceBooks[0].Discounts[0].EffectiveFrom.Location())
	}

	// Overlapping windows fail closed at Compile time.
	overlap := makePolicy()
	overlapUntil := until.Add(24 * time.Hour)
	overlap.PriceBooks[0].Discounts = append(overlap.PriceBooks[0].Discounts, ContractDiscount{
		ID:                 "overlap-promo",
		PercentBasisPoints: 1000,
		EffectiveFrom:      from.Add(time.Hour),
		EffectiveUntil:     &overlapUntil,
	})
	if _, err := Compile(overlap); err == nil {
		t.Fatal("expected overlapping ContractDiscount windows to fail closed")
	}

	now := from.UTC().Add(time.Hour)
	store := NewMemoryStore()
	engine := engineFixture(t, makePolicy(), func() time.Time { return now }, store)
	engineActivate(t, engine, "")

	demand := func(id string, tokens int64) Demand {
		d := engineFixtureDemand(now, id, tokens)
		d.LogicalOperationID = id
		return d
	}

	// 1. Inside effective window: admission hold & settled consumption reflect 25% discount.
	// 100 tokens * 10 = 1000 gross; 25% off => 750 net.
	d1 := demand("att-active", 100)
	dec := engineAdmit(t, engine, d1)
	if !dec.Allowed {
		t.Fatalf("Admit inside discount window denied: %+v", dec)
	}
	info, err := engine.GetAttempt(context.Background(), "tenant", "att-active")
	if err != nil {
		t.Fatalf("GetAttempt: %v", err)
	}
	if info.Plan.Bounds["usd"] != 750 || info.Plan.Discount == nil || info.Plan.Discount.ID != "enterprise-q4" {
		t.Fatalf("expected discounted bound 750 and pinned discount, got bounds=%v discount=%+v", info.Plan.Bounds, info.Plan.Discount)
	}
	claim1, err := engine.ClaimDispatch(context.Background(), "tenant", "att-active")
	if err != nil {
		t.Fatalf("ClaimDispatch: %v", err)
	}

	// Advance clock past EffectiveUntil before settling: pinned discount STILL settles at net (40*10=400 gross, 300 net)!
	spendKey := engineBudgetKey(t, engine, d1, "spend-budget")
	now = until.Add(time.Minute)
	if _, err := engine.Settle(context.Background(), Settlement{
		TenantID:           "tenant",
		AttemptID:          "att-active",
		EventID:            "evt-1",
		Claim:              claim1,
		ProviderResourceID: "msg-1",
		Usage:              Vector{"requests": 1, "tokens": 40},
	}); err != nil {
		t.Fatalf("Settle: %v", err)
	}
	settled, err := engine.GetAttempt(context.Background(), "tenant", "att-active")
	if err != nil {
		t.Fatalf("GetAttempt after settle: %v", err)
	}
	if settled.Actual["usd"] != 300 || settled.GrossActual["usd"] != 400 {
		t.Fatalf("expected Actual[usd]=300 and GrossActual[usd]=400, got actual=%v gross=%v", settled.Actual, settled.GrossActual)
	}
	bal, err := engine.BudgetBalance(context.Background(), "tenant", spendKey)
	if err != nil || bal.Consumed != 300 {
		t.Fatalf("expected discounted spend balance Consumed=300, got bal=%+v err=%v", bal, err)
	}

	// 2. Unpriced settlement omits GrossActual even when Plan had a discount.
	now = from.UTC().Add(2 * time.Hour)
	d2 := demand("att-unpriced", 20)
	decUnpriced := engineAdmit(t, engine, d2)
	if !decUnpriced.Allowed {
		t.Fatalf("Admit unpriced: %+v", decUnpriced)
	}
	claim2, err := engine.ClaimDispatch(context.Background(), "tenant", "att-unpriced")
	if err != nil {
		t.Fatalf("ClaimDispatch unpriced: %v", err)
	}
	if _, err := engine.Settle(context.Background(), Settlement{
		TenantID:           "tenant",
		AttemptID:          "att-unpriced",
		EventID:            "evt-unpriced",
		Claim:              claim2,
		ProviderResourceID: "cache-hit",
		Unpriced:           true,
		Usage:              Vector{"requests": 1, "tokens": 0},
	}); err != nil {
		t.Fatalf("Settle unpriced: %v", err)
	}
	settledUnpriced, _ := engine.GetAttempt(context.Background(), "tenant", "att-unpriced")
	if len(settledUnpriced.GrossActual) != 0 || settledUnpriced.Actual["usd"] != 0 {
		t.Fatalf("expected unpriced settlement to omit GrossActual, got actual=%v gross=%v", settledUnpriced.Actual, settledUnpriced.GrossActual)
	}

	// 3. New admission after EffectiveUntil charges full gross rate (60 tokens * 10 = 600).
	now = until.Add(2 * time.Hour)
	d3 := demand("att-expired", 60)
	decExpired := engineAdmit(t, engine, d3)
	if !decExpired.Allowed {
		t.Fatalf("Admit expired: %+v", decExpired)
	}
	infoExpired, _ := engine.GetAttempt(context.Background(), "tenant", "att-expired")
	if infoExpired.Plan.Bounds["usd"] != 600 || infoExpired.Plan.Discount != nil {
		t.Fatalf("expected undiscounted bound 600 after expiry, got bounds=%v discount=%+v", infoExpired.Plan.Bounds, infoExpired.Plan.Discount)
	}

	// 4. QuotaPlex supports up to 64 non-overlapping ContractDiscounts (matching usageledger.Price), failing closed on 65.
	var many []ContractDiscount
	base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 64; i++ {
		s := base.Add(time.Duration(i*2) * time.Hour)
		u := s.Add(time.Hour)
		many = append(many, ContractDiscount{
			ID:                 fmt.Sprintf("disc-%02d", i),
			PercentBasisPoints: 100,
			EffectiveFrom:      s,
			EffectiveUntil:     &u,
		})
	}
	p64 := makePolicy()
	p64.PriceBooks[0].Discounts = many
	if _, err := Compile(p64); err != nil {
		t.Fatalf("expected 64 non-overlapping contract discounts to compile, got %v", err)
	}
	p65 := makePolicy()
	s65 := base.Add(64 * 2 * time.Hour)
	u65 := s65.Add(time.Hour)
	p65.PriceBooks[0].Discounts = append(many, ContractDiscount{
		ID:                 "disc-65",
		PercentBasisPoints: 100,
		EffectiveFrom:      s65,
		EffectiveUntil:     &u65,
	})
	if _, err := Compile(p65); err == nil {
		t.Fatal("expected 65 contract discounts to fail closed")
	}
}

func TestAdmissionUsesDiscountInEffectInsideTransaction(t *testing.T) {
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	until := base.Add(time.Minute)
	for _, tc := range []struct {
		name       string
		before, at time.Time
		allowed    bool
	}{
		{"start", base.Add(-time.Nanosecond), base, true},
		{"end", until.Add(-time.Nanosecond), until, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := engineFixturePolicy(base)
			policy.Budgets[1].Limit = 10 // 10 tokens cost 15 undiscounted or 8 with discount.
			policy.PriceBooks[0].Discounts = []ContractDiscount{{ID: "offer", PercentBasisPoints: 5000, EffectiveFrom: base, EffectiveUntil: &until}}
			instant := tc.before
			clock := func() time.Time { now := instant; instant = tc.at; return now }
			engine := engineFixture(t, policy, clock, NewMemoryStore())
			engineActivate(t, engine, "")
			instant = tc.before
			decision := engineAdmit(t, engine, engineFixtureDemand(base, "delayed", 10))
			if decision.Allowed != tc.allowed || (!tc.allowed && decision.Reason != ReasonBudgetExhausted) {
				t.Fatal(decision)
			}
		})
	}
}

func TestDiscountSnapshotsAreIndependent(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	until := now.Add(time.Hour)
	policy := engineFixturePolicy(now)
	policy.PriceBooks[0].Discounts = []ContractDiscount{{ID: "offer", PercentBasisPoints: 5000, EffectiveFrom: now, EffectiveUntil: &until}}
	engine := engineFixture(t, policy, func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	if decision := engineAdmit(t, engine, engineFixtureDemand(now, "a", 10)); !decision.Allowed {
		t.Fatal(decision)
	}
	info, err := engine.GetAttempt(t.Context(), "tenant", "a")
	if err != nil || info.Plan.Discount == nil {
		t.Fatal(info, err)
	}
	info.Plan.Discount.ID = "edited"
	*info.Plan.Discount.EffectiveUntil = now
	fresh, err := engine.GetAttempt(t.Context(), "tenant", "a")
	if err != nil || fresh.Plan.Discount.ID != "offer" || !fresh.Plan.Discount.EffectiveUntil.Equal(until) {
		t.Fatal(fresh.Plan.Discount, err)
	}
}
