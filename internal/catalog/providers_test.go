package catalog

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
)

func TestBuiltInProvidersPricingMatchesCatalogOrUnknown(t *testing.T) {
	t.Parallel()

	cat, err := pricecatalog.Embedded()
	if err != nil {
		t.Fatalf("load embedded price catalog: %v", err)
	}
	templates, err := NewBuiltInProviders().Fetch(context.Background())
	if err != nil {
		t.Fatalf("fetch built-in providers: %v", err)
	}
	if len(templates) == 0 {
		t.Fatal("expected built-in LLM templates")
	}

	catalogCount := 0
	unknownCount := 0
	byID := make(map[string]models.Template, len(templates))

	for _, tmpl := range templates {
		byID[tmpl.ID] = tmpl
		entry, ok := cat.Lookup(tmpl.Provider, tmpl.ModelID)
		hasBothRates := ok && strings.TrimSpace(entry.Rates.Input) != "" && strings.TrimSpace(entry.Rates.Output) != ""

		if hasBothRates {
			catalogCount++
			if tmpl.Pricing == nil {
				t.Fatalf("template %s (%s/%s) exists in pricecatalog but Pricing is nil", tmpl.ID, tmpl.Provider, tmpl.ModelID)
			}
			if tmpl.PricingStatus != models.PricingStatusCatalog || tmpl.Pricing.Status != models.PricingStatusCatalog {
				t.Errorf("template %s status mismatch: template=%q pricing=%q", tmpl.ID, tmpl.PricingStatus, tmpl.Pricing.Status)
			}
			if tmpl.Pricing.Source != cat.Meta.Catalog {
				t.Errorf("template %s source=%q want %q", tmpl.ID, tmpl.Pricing.Source, cat.Meta.Catalog)
			}
			if tmpl.Pricing.RetrievedAt != cat.Meta.RetrievedAt || tmpl.Pricing.RetrievedAt == "" {
				t.Errorf("template %s retrieved_at=%q want %q", tmpl.ID, tmpl.Pricing.RetrievedAt, cat.Meta.RetrievedAt)
			}
			if tmpl.Pricing.CatalogID != entry.ID() {
				t.Errorf("template %s catalog_id=%q want %q", tmpl.ID, tmpl.Pricing.CatalogID, entry.ID())
			}
			wantIn, err := strconv.ParseFloat(entry.Rates.Input, 64)
			if err != nil {
				t.Fatalf("parse catalog input rate %q: %v", entry.Rates.Input, err)
			}
			wantOut, err := strconv.ParseFloat(entry.Rates.Output, 64)
			if err != nil {
				t.Fatalf("parse catalog output rate %q: %v", entry.Rates.Output, err)
			}
			if tmpl.Pricing.Input != wantIn || tmpl.Pricing.Output != wantOut {
				t.Errorf("template %s rates=(%v, %v) want catalog (%v, %v)",
					tmpl.ID, tmpl.Pricing.Input, tmpl.Pricing.Output, wantIn, wantOut)
			}
			continue
		}

		unknownCount++
		if tmpl.Pricing != nil {
			t.Errorf("uncatalogued template %s (%s/%s) must have nil Pricing (never zero), got %+v",
				tmpl.ID, tmpl.Provider, tmpl.ModelID, tmpl.Pricing)
		}
		if tmpl.PricingStatus != models.PricingStatusUnknown {
			t.Errorf("uncatalogued template %s pricing_status=%q want %q",
				tmpl.ID, tmpl.PricingStatus, models.PricingStatusUnknown)
		}
		raw, err := json.Marshal(tmpl)
		if err != nil {
			t.Fatalf("marshal %s: %v", tmpl.ID, err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal %s: %v", tmpl.ID, err)
		}
		if _, hasPricing := decoded["pricing"]; hasPricing {
			t.Errorf("uncatalogued template %s JSON must omit pricing, got %s", tmpl.ID, string(raw))
		}
		if decoded["pricing_status"] != models.PricingStatusUnknown {
			t.Errorf("uncatalogued template %s JSON pricing_status=%v want %q",
				tmpl.ID, decoded["pricing_status"], models.PricingStatusUnknown)
		}
	}

	if catalogCount == 0 {
		t.Error("expected at least one built-in template to resolve from pricecatalog")
	}
	if unknownCount == 0 {
		t.Error("expected uncatalogued built-in templates (e.g. claude-opus-4) to declare unknown")
	}

	// Regression: gemini-2.5-flash previously carried stale hand-typed 0.15/0.60.
	flash, ok := byID["gemini-2.5-flash"]
	if !ok || flash.Pricing == nil {
		t.Fatalf("expected gemini-2.5-flash with catalog pricing, got %+v", flash)
	}
	if flash.Pricing.Input == 0.15 && flash.Pricing.Output == 0.60 {
		t.Errorf("gemini-2.5-flash still carries retired hand-typed pricing: %+v", flash.Pricing)
	}
}

func TestBuiltInProvidersCatalogEdgeCases(t *testing.T) {
	t.Parallel()

	rawSnapshot := `{
		"meta": {
			"catalog": "test-catalog",
			"commit": "0123456789abcdef0123456789abcdef01234567",
			"retrieved_at": "2026-11-15",
			"source_url": "https://example.test/prices"
		},
		"entries": [
			{
				"provider": "google",
				"model": "gemini-2.5-flash",
				"mode": "chat",
				"upstream": "gemini-2.5-flash",
				"per_mtok": { "input": "0", "output": "0" }
			},
			{
				"provider": "openai",
				"model": "gpt-4.1",
				"mode": "chat",
				"upstream": "gpt-4.1",
				"per_mtok": { "input": "2.0" }
			}
		]
	}`
	cat, err := pricecatalog.Parse([]byte(rawSnapshot))
	if err != nil {
		t.Fatalf("parse synthetic catalog: %v", err)
	}

	templates, err := NewBuiltInProvidersWithCatalog(cat).Fetch(context.Background())
	if err != nil {
		t.Fatalf("fetch with synthetic catalog: %v", err)
	}
	byID := make(map[string]models.Template, len(templates))
	for _, tmpl := range templates {
		byID[tmpl.ID] = tmpl
	}

	// Explicit "0" / "0" is a genuinely free catalogued model, not unknown.
	free := byID["gemini-2.5-flash"]
	if free.Pricing == nil || free.PricingStatus != models.PricingStatusCatalog {
		t.Fatalf("explicit zero price should be catalogued, got status=%q pricing=%+v", free.PricingStatus, free.Pricing)
	}
	if free.Pricing.Input != 0 || free.Pricing.Output != 0 || free.Pricing.Source != "test-catalog" || free.Pricing.RetrievedAt != "2026-11-15" {
		t.Errorf("unexpected free catalog pricing: %+v", free.Pricing)
	}

	// Missing output rate in catalog must become unknown, never 0.
	partial := byID["gpt-4.1"]
	if partial.Pricing != nil || partial.PricingStatus != models.PricingStatusUnknown {
		t.Errorf("missing output rate must declare unknown with nil Pricing, got status=%q pricing=%+v", partial.PricingStatus, partial.Pricing)
	}
}

func TestLegacyUnsourcedTemplateRowsFlagged(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	seedPath := filepath.Join(dir, "seed.json")
	seed := `[
		{
			"id": "legacy-model",
			"source": "seed",
			"plane": "llmplex",
			"name": "Legacy Model",
			"description": "Pre-catalog template with hand-typed rates",
			"model_id": "legacy-model",
			"provider": "openai",
			"category": "llm",
			"pricing": { "input": 1.25, "output": 5.0 }
		},
		{
			"id": "unpriced-model",
			"source": "seed",
			"plane": "llmplex",
			"name": "Unpriced Model",
			"description": "Template with no pricing",
			"model_id": "unpriced-model",
			"provider": "anthropic",
			"category": "llm"
		}
	]`
	if err := os.WriteFile(seedPath, []byte(seed), 0o600); err != nil {
		t.Fatalf("write seed file: %v", err)
	}

	templates, err := LoadTemplatesFile(seedPath)
	if err != nil {
		t.Fatalf("LoadTemplatesFile: %v", err)
	}
	if len(templates) != 2 {
		t.Fatalf("expected 2 templates, got %d", len(templates))
	}

	legacy := templates[0]
	if legacy.Pricing == nil {
		t.Fatal("legacy row pricing unexpectedly nil")
	}
	if legacy.PricingStatus != models.PricingStatusLegacyUnsourced || legacy.Pricing.Status != models.PricingStatusLegacyUnsourced {
		t.Errorf("legacy row not flagged legacy_unsourced: template=%q pricing=%q", legacy.PricingStatus, legacy.Pricing.Status)
	}

	unpriced := templates[1]
	if unpriced.Pricing != nil || unpriced.PricingStatus != models.PricingStatusUnknown {
		t.Errorf("unpriced LLM row should be unknown with nil Pricing, got status=%q pricing=%+v", unpriced.PricingStatus, unpriced.Pricing)
	}

	// Explicit unknown Pricing struct must normalize to nil Pricing so zero fields never escape.
	explicitUnknown := models.Template{
		ID:      "explicit-unknown",
		Plane:   models.PlaneLLMPlex,
		Pricing: &models.Pricing{Status: models.PricingStatusUnknown},
	}
	explicitUnknown.NormalizePricing()
	if explicitUnknown.Pricing != nil || explicitUnknown.PricingStatus != models.PricingStatusUnknown {
		t.Errorf("explicit unknown pricing must clear numeric struct: status=%q pricing=%+v", explicitUnknown.PricingStatus, explicitUnknown.Pricing)
	}
}
