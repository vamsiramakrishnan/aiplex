package quotaplex

import (
	"errors"
	"math"
	"math/big"
	"testing"
	"time"
)

// 31 * wrapQuantity / 2 has a quotient of MaxUint64 and a remainder of
// one. A ceiling increment in uint64 would silently turn the charge into zero.
const wrapQuantity int64 = (1<<65 - 1) / 31

func FuzzQuotaPriceParity(f *testing.F) {
	f.Add(wrapQuantity, int64(31), int64(2), uint16(0))
	f.Add(int64(math.MaxInt64), int64(1), int64(1), uint16(10000))
	f.Add(int64(math.MaxInt64), int64(math.MaxInt64), int64(math.MaxInt64), uint16(9999))
	f.Add(int64(13), int64(2), int64(3), uint16(1234))
	meters := map[string]Meter{
		"tokens": {ID: "tokens", Unit: "tokens", Billable: true},
		"usd":    {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
	}
	f.Fuzz(func(t *testing.T, qty, num, den int64, discount uint16) {
		if qty < 0 || num < 0 || den <= 0 {
			t.Skip()
		}
		// Independent integer oracle computes ceil(x/y) as (x+y-1)/y
		// with no machine-width intermediate results or intermediate rounding.
		ceiling := func(mult, div int64) *big.Int {
			x := new(big.Int).Mul(big.NewInt(qty), big.NewInt(num))
			x.Mul(x, big.NewInt(mult))
			y := new(big.Int).Mul(big.NewInt(den), big.NewInt(div))
			x.Add(x, y)
			x.Sub(x, big.NewInt(1))
			return x.Quo(x, y)
		}
		mult := 10000 - int64(discount%10001)
		wantGross, wantNet := ceiling(1, 1), ceiling(mult, 10000)
		prices := []UnitPrice{{MeterID: "tokens", MoneyMeterID: "usd", Numerator: num, Denominator: den}}
		var n, d int64
		if mult != 10000 {
			n, d = mult, 10000
		}
		net, gross, err := priceUsageGrossAndNet(Vector{"tokens": qty}, prices, meters, n, d, nil)
		if !wantGross.IsInt64() {
			if !errors.Is(err, ErrQuantityOverflow) {
				t.Fatalf("gross %s overflows, got net %v gross %v error %v", wantGross, net, gross, err)
			}
			return
		}
		if err != nil || len(gross) != 1 || len(net) != 1 || gross["usd"] != wantGross.Int64() || net["usd"] != wantNet.Int64() {
			t.Fatalf("wanted gross %s net %s, got gross %v net %v error %v", wantGross, wantNet, gross, net, err)
		}
	})
}

func TestOverflowingTerminalChargeRetainsHold(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	policy := engineFixturePolicy(now)
	policy.PriceBooks[0].Prices[0].Numerator = 31
	engine := engineFixture(t, policy, func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	evidence := terminalEvidenceFixture(t, engine, now, "attempt", "event", wrapQuantity)
	if _, err := engine.Settle(ctx, evidence.Settlement); !errors.Is(err, ErrQuantityOverflow) {
		t.Fatalf("overflow settlement: %v", err)
	}
	info, err := engine.GetAttempt(ctx, "tenant", "attempt")
	if err != nil || info.Decision.State != "dispatching" {
		t.Fatal(info, err)
	}
	for _, limit := range info.Plan.Budgets {
		bal, err := engine.BudgetBalance(ctx, "tenant", limit.Key)
		if err != nil || bal.Held != limit.Demand || bal.Consumed != 0 {
			t.Fatal(bal, err)
		}
	}
}

func TestKnownPriceOverflowCannotUseUnknownCostException(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	policy := costPolicy(now)
	policy.PriceBooks[0].Prices[0].Numerator = 31
	engine := engineFixture(t, policy, func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	draw := flagDraw(now)
	d := engineFixtureDemand(now, "attempt", wrapQuantity)
	d.Budgets = []BudgetDraw{draw}
	if decision := engineAdmit(t, engine, d); decision.Allowed || decision.Reason != ReasonQuantityOverflow {
		t.Fatal(decision)
	}
	bal, err := engine.DrawBalance(t.Context(), "tenant", draw, now)
	if err != nil || bal.UnknownCost != 0 || bal.Held != 0 {
		t.Fatal(bal, err)
	}
}
