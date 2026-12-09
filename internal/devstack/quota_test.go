package devstack

import (
	"encoding/json"
	"testing"
)

func TestQuotaFileTariffCoversAllSeededSurfacesAndTools(t *testing.T) {
	doc, err := quotaFile(DevTenant, false, true)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Host struct {
			Tenants []struct {
				Policy struct {
					PriceBooks []struct {
						ID    string `json:"id"`
						Match struct {
							Plane      string `json:"plane"`
							ResourceID string `json:"resource_id"`
						} `json:"match"`
						Prices []struct {
							Numerator int64 `json:"numerator"`
						} `json:"prices"`
					} `json:"price_books"`
				} `json:"policy"`
			} `json:"tenants"`
		} `json:"host"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Host.Tenants) != 1 {
		t.Fatalf("expected 1 tenant, got %d", len(parsed.Host.Tenants))
	}
	got := map[string]int64{}
	for _, book := range parsed.Host.Tenants[0].Policy.PriceBooks {
		if len(book.Prices) != 1 {
			t.Fatalf("price book %s has %d prices", book.ID, len(book.Prices))
		}
		got[book.Match.Plane+":"+book.Match.ResourceID] = book.Prices[0].Numerator
	}
	want := map[string]int64{
		"llmplex:local-models":     1000,
		"llmplex:local-models-b":   1000,
		"llmplex:local-messages":   1000,
		"llmplex:local-responses":  1000,
		"llmplex:local-gemini":     1000,
		"mcplex:local-tools":       2000,
		"mcplex:local-tools-keyed": 2000,
		"a2aplex:local-agent":      2000,
	}
	for k, price := range want {
		if got[k] != price {
			t.Fatalf("tariff for %s = %d, want %d (all: %+v)", k, got[k], price, got)
		}
	}

	// Optional unpriced exclusion omits only the requested surfaces/resources.
	docExcl, err := quotaFile(DevTenant, false, true, "local-messages", "local-agent")
	if err != nil {
		t.Fatal(err)
	}
	rawExcl, _ := json.Marshal(docExcl)
	parsed.Host.Tenants = nil
	if err := json.Unmarshal(rawExcl, &parsed); err != nil {
		t.Fatal(err)
	}
	for _, book := range parsed.Host.Tenants[0].Policy.PriceBooks {
		if book.Match.ResourceID == "local-messages" || book.Match.ResourceID == "local-agent" {
			t.Fatalf("excluded resource %s still received a price book", book.Match.ResourceID)
		}
	}
}
