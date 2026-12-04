package aiplex

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// schemas/control-plane/testdata/price_full.json sets every price field; the
// Python and TypeScript SDK tests check that writing it back keeps them. This
// keeps the fixture honest: the API's strict decoder accepts every name in it.
func TestPriceFixtureUsesOnlyFieldsTheAPIAccepts(t *testing.T) {
	data, err := os.ReadFile("../../schemas/control-plane/testdata/price_full.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Price json.RawMessage `json:"price"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	price, err := usageledger.DecodePrice("gpt-4o-batch-priority-2026", fixture.Price)
	if err != nil {
		t.Fatal(err)
	}
	if price.Provider == "" || price.EffectiveFrom == nil || price.EffectiveUntil == nil || price.Batch == nil ||
		price.ImageSize == "" || price.ImageQuality == "" || price.ServiceTier == "" || len(price.Tiers) == 0 || price.Source == nil {
		t.Fatalf("fixture no longer sets every price field: %+v", price)
	}
}
