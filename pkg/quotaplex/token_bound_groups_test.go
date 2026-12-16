package quotaplex

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

func groupedTokenFixture() (Policy, Demand, time.Time) {
	p, d, now := quotaPolicyFixture()
	d.RequireModelVersion = true
	d.Bounds = Vector{"requests": 1, "input": 5, "cache": 5, "output": 3, "reason": 3}
	d.TokenBoundGroups = map[string]string{"input": "in", "cache": "in", "output": "out", "reason": "out"}
	d.DiscountNum, d.DiscountDen = 1, 2
	for _, id := range []string{"cache", "reason"} {
		p.Meters[id] = Meter{ID: id, Unit: "tokens", Billable: true}
	}
	p.Meters["eur"] = Meter{ID: "eur", Unit: "money", Currency: "EUR", Scale: 6}
	// Opposite maxima in the two currencies, plus an independent request fee.
	p.PriceBooks[0].Prices = []UnitPrice{
		{"input", "usd", 1, 3}, {"cache", "usd", 1, 5}, {"output", "usd", 3, 5}, {"reason", "usd", 2, 3}, {"requests", "usd", 1, 7},
		{"input", "eur", 1, 4}, {"cache", "eur", 5, 3}, {"output", "eur", 3, 2}, {"reason", "eur", 2, 7},
	}
	d.Budgets = []BudgetDraw{
		{ID: "team", Unit: DrawCost, Currency: "USD", Scale: 6, MeteringBasis: MeteringBasisGross, Limit: 4, Period: drawPeriod(now)},
		{ID: "user", Unit: DrawCost, Currency: "USD", Scale: 6, MeteringBasis: MeteringBasisGross, Partition: "per_principal", ScopeKey: "principal:human", Limit: 4, Period: drawPeriod(now)},
		{ID: "contract", Unit: DrawCost, Currency: "EUR", Scale: 6, Limit: 7, Period: drawPeriod(now)},
		{ID: "tokens", Unit: DrawTokens, Limit: 8, Period: drawPeriod(now)},
	}
	return p, d, now
}

func TestTokenBoundGroupsMaximizeEachCurrencyAndSettleActualUsage(t *testing.T) {
	p, d, now := groupedTokenFixture()
	ctx := context.Background()
	engine := engineFixture(t, p, func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	claim := lifecycleClaim(t, engine, d)
	check := func(held, spent []int64) {
		t.Helper()
		for i, draw := range d.Budgets {
			b, err := engine.DrawBalance(ctx, "tenant", draw, now)
			if err != nil || b.Held != held[i] || b.Consumed != spent[i] {
				t.Fatalf("%s held=%d spent=%d, want %d/%d: %v", draw.ID, b.Held, b.Consumed, held[i], spent[i], err)
			}
		}
	}
	zero := []int64{0, 0, 0, 0}
	check([]int64{4, 4, 7, 8}, zero)
	// A retry must bind the same attested limits, and concurrent calls
	// cannot spend a hold already claimed by this attempt.
	other := d
	other.TokenBoundGroups = nil
	if _, err := engine.Admit(ctx, other); !errors.Is(err, ErrConflict) {
		t.Fatalf("grouping omitted on replay: %v", err)
	}
	other = d
	other.AttemptID = "parallel"
	if got := engineAdmit(t, engine, other); got.Allowed || got.Reason != ReasonBudgetExhausted {
		t.Fatalf("parallel debit escaped active hold: %+v", got)
	}
	// Both members contribute to actual charges, including the cheaper one.
	// USD gross = ceil(1/3 + 3/5 + 3/5 + 2/3 + 1/7) = 3.
	// EUR net = ceil((1/4 + 5 + 3/2 + 2/7) / 2) = 4.
	s := Settlement{TenantID: "tenant", AttemptID: d.AttemptID, Claim: claim, EventID: "actual", ModelVersion: d.Target.ModelVersion,
		Usage: Vector{"requests": 1, "input": 1, "cache": 3, "output": 1, "reason": 1}}
	if got, err := engine.Settle(ctx, s); err != nil || got.Overrun {
		t.Fatalf("settlement %+v: %v", got, err)
	}
	check(zero, []int64{3, 3, 4, 6})
}

func TestTokenBoundGroupsDominateAllFeasibleSplits(t *testing.T) {
	p, d, now := groupedTokenFixture()
	plan, err := quotaPolicyCompile(t, p).Resolve(d, now)
	if err != nil {
		t.Fatal(err)
	}
	// Compare the rational maximum with every full-ceiling split. Partial
	// splits cannot cost more because all valid prices are nonnegative.
	var grossUSD, netUSD, netEUR int64
	for fresh := int64(0); fresh <= 5; fresh++ {
		for text := int64(0); text <= 3; text++ {
			usage := Vector{"requests": 1, "input": fresh, "cache": 5 - fresh, "output": text, "reason": 3 - text}
			g, err := PriceUsage(usage, plan.Prices, plan.Meters)
			if err != nil {
				t.Fatal(err)
			}
			n, err := PriceUsageWithDiscount(usage, plan.Prices, plan.Meters, &ContractDiscount{PercentBasisPoints: 5000})
			if err != nil {
				t.Fatal(err)
			}
			grossUSD, netUSD, netEUR = max(grossUSD, g["usd"]), max(netUSD, n["usd"]), max(netEUR, n["eur"])
		}
	}
	if quotaBudgetByRule(t, plan, "budget:team").Demand != grossUSD || plan.Bounds["usd"] != netUSD || plan.Bounds["eur"] != netEUR {
		t.Fatalf("admitted bounds disagree with feasible maxima %d/%d/%d: %+v", grossUSD, netUSD, netEUR, plan)
	}
	for meter, bound := range d.Bounds {
		if plan.Bounds[meter] != bound {
			t.Fatalf("lost independent bound on %s", meter)
		}
	}
}

func TestTokenBoundGroupsRejectUnsupportedEvidence(t *testing.T) {
	for name, mutate := range map[string]func(*Policy, *Demand){
		"missing price":  func(p *Policy, d *Demand) { p.PriceBooks[0].Prices = p.PriceBooks[0].Prices[1:] },
		"unpriced meter": func(p *Policy, d *Demand) { p.Meters["cache"] = Meter{ID: "cache", Unit: "tokens"} },
		"unversioned":    func(p *Policy, d *Demand) { d.RequireModelVersion = false },
		"unequal":        func(p *Policy, d *Demand) { d.Bounds["cache"]++ },
		"unknown":        func(p *Policy, d *Demand) { d.TokenBoundGroups["unknown"] = "in" },
		"non-token":      func(p *Policy, d *Demand) { d.TokenBoundGroups["requests"] = "request" },
		"empty group":    func(p *Policy, d *Demand) { d.TokenBoundGroups["cache"] = "" },
		"overflow":       func(p *Policy, d *Demand) { p.PriceBooks[0].Prices[0].Numerator = math.MaxInt64 },
	} {
		t.Run(name, func(t *testing.T) {
			p, d, now := groupedTokenFixture()
			mutate(&p, &d)
			if _, err := quotaPolicyCompile(t, p).Resolve(d, now); err == nil {
				t.Fatal("unsafe admission")
			}
		})
	}
}
