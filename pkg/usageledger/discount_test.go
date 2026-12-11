package usageledger

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestEstimateAndSummaryContractDiscountsAcrossEffectiveBoundaries(t *testing.T) {
	from := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

	p := Price{
		ID:       "p-claude",
		ModelID:  "claude-sonnet-4-6",
		Currency: "USD",
		Scale:    6,
		Meters: map[string]Rational{
			MeterInput:  {Numerator: 3, Denominator: 1},  // $3 / 1M
			MeterOutput: {Numerator: 15, Denominator: 1}, // $15 / 1M
		},
		Discounts: []ContractDiscount{
			{
				ID:                 "q4-20pct",
				PercentBasisPoints: 2000,
				EffectiveFrom:      from,
				EffectiveUntil:     &until,
			},
		},
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("Price.Validate: %v", err)
	}

	// Overlapping discount windows fail closed.
	bad := p
	overlapEnd := until.Add(time.Hour)
	bad.Discounts = append(append([]ContractDiscount(nil), p.Discounts...), ContractDiscount{
		ID:                 "overlap",
		PercentBasisPoints: 500,
		EffectiveFrom:      from.Add(time.Minute),
		EffectiveUntil:     &overlapEnd,
	})
	if err := bad.Validate(); err == nil {
		t.Fatal("expected overlapping discount windows to fail validation")
	}

	recIn := Record{
		ID:         "r-disc",
		TenantID:   "t1",
		StartedAt:  from.Add(time.Hour),
		FinishedAt: from.Add(time.Hour + time.Second),
		Plane:      PlaneLLM,
		Provider:   "anthropic",
		ModelID:    "claude-sonnet-4-6",
		Status:     StatusOK,
		Source:     SourceManaged,
		Requests:   1,
		Usage:      &Usage{InputTokens: Int64(10), OutputTokens: Int64(1)}, // gross = 45; net 20% off = 36
	}
	costIn := Estimate([]Price{p}, recIn)
	if costIn.Amount != "36" || costIn.GrossAmount != "45" || costIn.DiscountBasisPoints != 2000 || costIn.DiscountID != "q4-20pct" {
		t.Fatalf("unexpected discounted cost: %+v", costIn)
	}
	if err := costIn.Validate(); err != nil {
		t.Fatalf("costIn.Validate: %v", err)
	}
	rawCost, err := json.Marshal(costIn)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawCost), `"gross_amount_decimal":"0.000045"`) {
		t.Fatalf("expected gross_amount_decimal in JSON, got %s", rawCost)
	}

	// At exact EffectiveUntil boundary (half-open [from, until)), discount is inactive.
	recOut := recIn
	recOut.ID = "r-full"
	recOut.StartedAt = until
	recOut.FinishedAt = until.Add(time.Second)
	costOut := Estimate([]Price{p}, recOut)
	if costOut.Amount != "45" || costOut.GrossAmount != "" || costOut.DiscountBasisPoints != 0 || costOut.DiscountID != "" {
		t.Fatalf("expected full undiscounted cost at boundary, got %+v", costOut)
	}

	// Summary mixing discounted + undiscounted records preserves gross >= net accurately (45 + 45 = 90 gross, 36 + 45 = 81 net).
	store := NewMemoryStore()
	recIn.Cost = costIn
	recOut.Cost = costOut
	if err := store.Append(context.Background(), recIn); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(context.Background(), recOut); err != nil {
		t.Fatal(err)
	}
	sum, err := Summarize(context.Background(), store, "t1", SummaryQuery{MergeSources: true})
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if len(sum.Groups) != 1 || len(sum.Groups[0].Cost) != 1 {
		t.Fatalf("unexpected summary groups: %+v", sum.Groups)
	}
	ct := sum.Groups[0].Cost[0]
	if ct.Amount != "81" || ct.GrossAmount != "90" {
		t.Fatalf("expected net Amount=81 and GrossAmount=90, got %+v", ct)
	}

	// Backfill computes discounted cost + SumCostTotals combines pages cleanly.
	recBackfill := recIn
	recBackfill.ID = "r-bf"
	recBackfill.Cost = UnknownCost()
	if err := store.Append(context.Background(), recBackfill); err != nil {
		t.Fatal(err)
	}
	bfRes, err := Backfill(context.Background(), store, "t1", []Price{p}, BackfillQuery{}, from.Add(2*time.Hour))
	if err != nil || bfRes.Updated != 1 || len(bfRes.Totals) != 1 {
		t.Fatalf("Backfill unexpected: res=%+v err=%v", bfRes, err)
	}
	if bfRes.Totals[0].Amount != "36" || bfRes.Totals[0].GrossAmount != "45" {
		t.Fatalf("unexpected backfill totals: %+v", bfRes.Totals)
	}
	combined := SumCostTotals([]CostTotal{ct}, bfRes.Totals)
	if len(combined) != 1 || combined[0].Amount != "117" || combined[0].GrossAmount != "135" || combined[0].Records != 3 {
		t.Fatalf("unexpected combined SumCostTotals: %+v", combined)
	}

	// Reject corrupted Cost invariants.
	badCost := costIn
	badCost.GrossAmount = "10" // gross < net
	if err := badCost.Validate(); err == nil {
		t.Fatal("expected Cost.Validate to reject gross_amount < amount")
	}
	unknownBad := UnknownCost()
	unknownBad.GrossAmount = "10"
	if err := unknownBad.Validate(); err == nil {
		t.Fatal("expected UnknownCost with GrossAmount to fail validation")
	}
}
