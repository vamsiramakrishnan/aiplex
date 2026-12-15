package api

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// Synthetic rates in micro-USD per token. Full exposure costs 1,000 micro-USD.
func baicNativeTariffConfig() QuotaHostConfig {
	cfg := quotaHostTestConfig(apQuotaNow)
	tenant := &cfg.Tenants[0]
	bounds := quotaplex.Vector{"uncached_input_tokens": 100, "cached_tokens": 100, "output_tokens": 100, "thought_tokens": 100}
	tenant.BusinessAICode = &BAICSpendPolicy{
		Mode: "budgeted", BudgetID: "paid", PrincipalBudgetID: "person",
		NativeTariffs: []BAICNativeTariff{{Model: "gemini-2.5-pro", ModelVersion: "local-v1", Bounds: bounds}},
	}
	for id := range bounds {
		tenant.Policy.Meters[id] = quotaplex.Meter{ID: id, Unit: "tokens", Billable: true}
	}
	tenant.Policy.Meters["usd"] = quotaplex.Meter{ID: "usd", Unit: "money", Currency: "USD", Scale: 6}
	tenant.Policy.PriceBooks = []quotaplex.PriceBook{{
		ID: "native", Revision: 1, Match: quotaplex.Match{Provider: modelapi.ProviderBusinessAICode, ModelVersion: "local-v1"},
		Prices: []quotaplex.UnitPrice{
			{MeterID: "uncached_input_tokens", MoneyMeterID: "usd", Numerator: 4, Denominator: 1},
			{MeterID: "cached_tokens", MoneyMeterID: "usd", Numerator: 1, Denominator: 1},
			{MeterID: "output_tokens", MoneyMeterID: "usd", Numerator: 3, Denominator: 1},
			{MeterID: "thought_tokens", MoneyMeterID: "usd", Numerator: 2, Denominator: 1},
		},
	}}
	return cfg
}

func TestBAICNativeTariffPinnedToHost(t *testing.T) {
	cfg := baicNativeTariffConfig()
	store := quotaplex.NewMemoryStore()
	open := func() (*QuotaHost, error) {
		return NewQuotaHost(context.Background(), cfg, store, func() time.Time { return apQuotaNow }, nil, nil)
	}
	host, err := open()
	if err != nil {
		t.Fatal(err)
	}
	active := host.tenants["tenant"].baic
	tariff := &cfg.Tenants[0].BusinessAICode.NativeTariffs[0]
	tariff.Bounds["thought_tokens"]++
	if _, err := open(); err == nil {
		t.Fatal("same revision accepted different tariff bounds")
	}
	tariff.Model = "changed"
	if _, ok := active.nativeTariff("GEMINI-2.5-PRO"); ok {
		t.Fatal("matched an unconfigured experience")
	}
	for range 2 {
		got, ok := active.nativeTariff("gemini-2.5-pro")
		if !ok || got.ModelVersion != "local-v1" || got.Bounds["thought_tokens"] != 100 {
			t.Fatalf("operator or request mutation changed active tariff %+v", got)
		}
		got.Bounds["thought_tokens"] = 0
	}
}

func TestBAICNativeTariffScopedBook(t *testing.T) {
	cfg := baicNativeTariffConfig()
	q := &cfg.Tenants[0].Policy
	q.Meters["requests"] = quotaplex.Meter{ID: "requests", Unit: "requests", Billable: true}
	book := &q.PriceBooks[0]
	book.Match.ResourceID, book.Match.AccessPointID = "team", "team"
	book.Match.CallerKind, book.Match.ClientID = "client", "registered"
	book.Match.Operation = modelapi.BusinessAICodeStreamGenerateOperation
	book.Prices = append(book.Prices, quotaplex.UnitPrice{MeterID: "requests", MoneyMeterID: "usd", Denominator: 1})
	if _, err := NewQuotaHost(context.Background(), cfg, quotaplex.NewMemoryStore(), func() time.Time { return apQuotaNow }, nil, nil); err != nil {
		t.Fatal(err)
	}
	book.Prices[len(book.Prices)-1].Numerator = 1
	if _, err := NewQuotaHost(context.Background(), cfg, quotaplex.NewMemoryStore(), func() time.Time { return apQuotaNow }, nil, nil); err == nil || !strings.Contains(err.Error(), "request charge") {
		t.Fatalf("unexpected request charge validation result: %v", err)
	}
}

func TestBAICNativeTariffRejectsUnsafePolicy(t *testing.T) {
	for _, tc := range []struct {
		name   string
		want   string
		change func(*BAICSpendPolicy, *quotaplex.Policy)
	}{
		{"empty", "native_tariffs", func(p *BAICSpendPolicy, _ *quotaplex.Policy) { p.NativeTariffs = []BAICNativeTariff{} }},
		{"missing principal", "principal_budget_id", func(p *BAICSpendPolicy, _ *quotaplex.Policy) { p.PrincipalBudgetID = "" }},
		{"shared principal", "principal_budget_id", func(p *BAICSpendPolicy, _ *quotaplex.Policy) { p.PrincipalBudgetID = p.BudgetID }},
		{"fallback principal", "principal_budget_id", func(p *BAICSpendPolicy, _ *quotaplex.Policy) { p.FallbackBudgetID = p.PrincipalBudgetID }},
		{"duplicate", "unique", func(p *BAICSpendPolicy, _ *quotaplex.Policy) {
			p.NativeTariffs = append(p.NativeTariffs, p.NativeTariffs[0])
		}},
		{"wildcard", "exact", func(p *BAICSpendPolicy, _ *quotaplex.Policy) { p.NativeTariffs[0].Model = "*" }},
		{"no version", "exact", func(p *BAICSpendPolicy, _ *quotaplex.Policy) { p.NativeTariffs[0].ModelVersion = "" }},
		{"partial", "bounds", func(p *BAICSpendPolicy, _ *quotaplex.Policy) { delete(p.NativeTariffs[0].Bounds, "thought_tokens") }},
		{"extra", "bounds", func(p *BAICSpendPolicy, _ *quotaplex.Policy) { p.NativeTariffs[0].Bounds["requests"] = 1 }},
		{"zero", "positive", func(p *BAICSpendPolicy, _ *quotaplex.Policy) { p.NativeTariffs[0].Bounds["output_tokens"] = 0 }},
		{"raw overflow", "range", func(p *BAICSpendPolicy, _ *quotaplex.Policy) {
			p.NativeTariffs[0].Bounds["output_tokens"] = math.MaxInt64
		}},
		{"cache bound", "full input", func(p *BAICSpendPolicy, _ *quotaplex.Policy) { p.NativeTariffs[0].Bounds["cached_tokens"]++ }},
		{"unbillable", "billable", func(_ *BAICSpendPolicy, q *quotaplex.Policy) {
			q.Meters["cached_tokens"] = quotaplex.Meter{ID: "cached_tokens", Unit: "tokens"}
		}},
		{"wildcard provider", "exact provider", func(_ *BAICSpendPolicy, q *quotaplex.Policy) { q.PriceBooks[0].Match.Provider = "" }},
		{"wildcard version", "model_version", func(_ *BAICSpendPolicy, q *quotaplex.Policy) { q.PriceBooks[0].Match.ModelVersion = "" }},
		{"different version", "no Business", func(_ *BAICSpendPolicy, q *quotaplex.Policy) { q.PriceBooks[0].Match.ModelVersion = "unrelated" }},
		{"control only", "no Business", func(_ *BAICSpendPolicy, q *quotaplex.Policy) {
			q.PriceBooks[0].Match.Operation = modelapi.BusinessAICodeGetQuotaStatusOperation
		}},
		{"managed only", "no Business", func(_ *BAICSpendPolicy, q *quotaplex.Policy) { q.PriceBooks[0].Match.PoolID = "managed" }},
		{"missing price", "thought_tokens", func(_ *BAICSpendPolicy, q *quotaplex.Policy) { q.PriceBooks[0].Prices = q.PriceBooks[0].Prices[:3] }},
		{"free output", "positive USD", func(_ *BAICSpendPolicy, q *quotaplex.Policy) { q.PriceBooks[0].Prices[2].Numerator = 0 }},
		{"cost overflow", "price book", func(_ *BAICSpendPolicy, q *quotaplex.Policy) { q.PriceBooks[0].Prices[2].Numerator = math.MaxInt64 }},
		{"premium cache", "cached_tokens price", func(_ *BAICSpendPolicy, q *quotaplex.Policy) {
			prices := q.PriceBooks[0].Prices
			prices[0].Numerator, prices[0].Denominator = math.MaxInt64-1, math.MaxInt64
		}},
		{"fallback book", "exact provider", func(_ *BAICSpendPolicy, q *quotaplex.Policy) {
			book := q.PriceBooks[0]
			book.ID, book.Match.ModelVersion, book.Match.AccessPointID = "other", "", "team"
			q.PriceBooks = append(q.PriceBooks, book)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baicNativeTariffConfig()
			tc.change(cfg.Tenants[0].BusinessAICode, &cfg.Tenants[0].Policy)
			_, err := NewQuotaHost(context.Background(), cfg, quotaplex.NewMemoryStore(), func() time.Time { return apQuotaNow }, nil, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected diagnostic containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestBAICSpendRequiredPrincipal(t *testing.T) {
	p := BAICSpendPolicy{Mode: "budgeted", BudgetID: "paid", PrincipalBudgetID: "person"}
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	target := quotaplex.Target{Provider: modelapi.ProviderBusinessAICode, Operation: modelapi.BusinessAICodeGenerateOperation}
	shared := quotaplex.BudgetDraw{ID: "paid", Unit: "cost", Currency: "USD", MeteringBasis: "gross"}
	person := shared
	person.ID, person.Partition, person.ScopeKey = "person", budgets.PartitionPerPrincipal, "principal:alice"
	draws := []quotaplex.BudgetDraw{shared, person, person}
	draws[1].WindowID, draws[2].WindowID = "week", "month"
	if err := p.enforce(target, modelapi.BillingTierIncludedPool, draws); err != nil {
		t.Fatal(err)
	}
	for _, d := range draws {
		if !d.RequirePositiveCost {
			t.Fatalf("unguarded window %+v", d)
		}
	}
	if refusal := p.enforce(target, "", []quotaplex.BudgetDraw{shared}); refusal == nil || refusal.Code != "BAIC_BUDGET_REQUIRED" {
		t.Fatalf("principal draw removed during resolution: %v", refusal)
	}
	for _, change := range []func(*quotaplex.BudgetDraw){
		func(d *quotaplex.BudgetDraw) { d.ScopeKey = "" },
		func(d *quotaplex.BudgetDraw) { d.ScopeKey = "principal:" },
		func(d *quotaplex.BudgetDraw) { d.Partition = budgets.PartitionPerActor },
		func(d *quotaplex.BudgetDraw) { d.CounterID = "paid" },
		func(d *quotaplex.BudgetDraw) { d.Currency = "EUR" },
		func(d *quotaplex.BudgetDraw) { d.MeteringBasis = "net" },
		func(d *quotaplex.BudgetDraw) { d.OnUnknownCost = quotaplex.UnknownCostAllowAndFlag },
	} {
		bad := person
		change(&bad)
		if refusal := p.enforce(target, "", []quotaplex.BudgetDraw{shared, person, bad}); refusal == nil || refusal.Code != "BAIC_BUDGET_INVALID" {
			t.Fatalf("invalid window %+v: %v", bad, refusal)
		}
	}
}
