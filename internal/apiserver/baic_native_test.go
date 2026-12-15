package apiserver

import (
	"context"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestBAICNativeTariffExampleLoadsAndActivates(t *testing.T) {
	spec, err := loadQuotaFile("../../examples/baic-native/quota.json")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	host, err := api.NewQuotaHost(ctx, spec.Host, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	tenant := spec.Host.Tenants[0]
	p := tenant.BusinessAICode
	if p == nil || p.BudgetID != "paid" || p.PrincipalBudgetID != "person" || len(p.NativeTariffs) != 1 {
		t.Fatal("example must require shared and per-principal BAIC budgets")
	}
	cost, err := quotaplex.PriceUsage(p.NativeTariffs[0].Bounds, tenant.Policy.PriceBooks[0].Prices, tenant.Policy.Meters)
	if err != nil || cost["usd"] != 1000 || tenant.Policy.Meters["usd"].Scale != 6 {
		t.Fatalf("expected a synthetic USD 0.001 hold, got %v, %v", cost, err)
	}
}
