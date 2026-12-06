package catalog

import (
	"context"
	"math"
	"strconv"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
)

// BuiltInProviders returns a Source that serves built-in LLM provider templates
// whose list prices are populated from the pinned price catalog (or declared
// unknown when no catalog entry exists; unknown is never zero).
type BuiltInProviders struct {
	priceCatalog *pricecatalog.Catalog
}

func NewBuiltInProviders() *BuiltInProviders { return &BuiltInProviders{} }

// NewBuiltInProvidersWithCatalog creates a BuiltInProviders source backed by
// an explicit price catalog (primarily for hermetic testing).
func NewBuiltInProvidersWithCatalog(cat *pricecatalog.Catalog) *BuiltInProviders {
	return &BuiltInProviders{priceCatalog: cat}
}

func (b *BuiltInProviders) Name() string        { return "builtin-llm-providers" }
func (b *BuiltInProviders) Plane() models.Plane { return models.PlaneLLMPlex }

func (b *BuiltInProviders) loadPriceCatalog() (*pricecatalog.Catalog, error) {
	if b.priceCatalog != nil {
		return b.priceCatalog, nil
	}
	return pricecatalog.Embedded()
}

func (b *BuiltInProviders) Fetch(_ context.Context) ([]models.Template, error) {
	cat, err := b.loadPriceCatalog()
	if err != nil {
		return nil, err
	}

	templates := []models.Template{
		{
			ID: "gemini-2.5-flash", Source: "builtin", Plane: models.PlaneLLMPlex,
			Name: "Gemini 2.5 Flash", Description: "Google's fast multimodal model",
			ModelID: "gemini-2.5-flash", Provider: "google",
			Capabilities: []string{"text", "vision", "code"},
			Category:     "llm", Verified: true,
		},
		{
			ID: "gemini-2.5-pro", Source: "builtin", Plane: models.PlaneLLMPlex,
			Name: "Gemini 2.5 Pro", Description: "Google's most capable model",
			ModelID: "gemini-2.5-pro", Provider: "google",
			Capabilities: []string{"text", "vision", "code", "reasoning"},
			Category:     "llm", Verified: true,
		},
		{
			ID: "claude-opus-4", Source: "builtin", Plane: models.PlaneLLMPlex,
			Name: "Claude Opus 4", Description: "Anthropic's most capable model",
			ModelID: "claude-opus-4", Provider: "anthropic",
			Capabilities: []string{"text", "vision", "code", "reasoning"},
			Category:     "llm", Verified: true,
		},
		{
			ID: "claude-sonnet-4", Source: "builtin", Plane: models.PlaneLLMPlex,
			Name: "Claude Sonnet 4", Description: "Anthropic's balanced model",
			ModelID: "claude-sonnet-4", Provider: "anthropic",
			Capabilities: []string{"text", "vision", "code"},
			Category:     "llm", Verified: true,
		},
		{
			ID: "gpt-4.1", Source: "builtin", Plane: models.PlaneLLMPlex,
			Name: "GPT-4.1", Description: "OpenAI's flagship model",
			ModelID: "gpt-4.1", Provider: "openai",
			Capabilities: []string{"text", "vision", "code"},
			Category:     "llm", Verified: true,
		},
		{
			ID: "gpt-4.1-mini", Source: "builtin", Plane: models.PlaneLLMPlex,
			Name: "GPT-4.1 Mini", Description: "OpenAI's fast model",
			ModelID: "gpt-4.1-mini", Provider: "openai",
			Capabilities: []string{"text", "vision", "code"},
			Category:     "llm", Verified: true,
		},
	}

	for i := range templates {
		pricing, status := resolveCatalogPricing(cat, templates[i].Provider, templates[i].ModelID)
		templates[i].Pricing = pricing
		templates[i].PricingStatus = status
	}
	return templates, nil
}

// resolveCatalogPricing looks up provider/modelID in cat and returns a sourced
// Pricing record when both input and output per-million-token rates are stated.
// Any missing entry or unstated rate returns (nil, models.PricingStatusUnknown),
// never 0.
func resolveCatalogPricing(cat *pricecatalog.Catalog, provider, modelID string) (*models.Pricing, string) {
	if cat == nil || strings.TrimSpace(provider) == "" || strings.TrimSpace(modelID) == "" {
		return nil, models.PricingStatusUnknown
	}
	entry, ok := cat.Lookup(provider, modelID)
	if !ok {
		return nil, models.PricingStatusUnknown
	}
	// Empty strings in pricecatalog.Rates mean unstated/unknown, never zero.
	rawIn := strings.TrimSpace(entry.Rates.Input)
	rawOut := strings.TrimSpace(entry.Rates.Output)
	if rawIn == "" || rawOut == "" {
		return nil, models.PricingStatusUnknown
	}
	in, errIn := strconv.ParseFloat(rawIn, 64)
	out, errOut := strconv.ParseFloat(rawOut, 64)
	if errIn != nil || errOut != nil || in < 0 || out < 0 || math.IsNaN(in) || math.IsNaN(out) || math.IsInf(in, 0) || math.IsInf(out, 0) {
		return nil, models.PricingStatusUnknown
	}
	source := strings.TrimSpace(cat.Meta.Catalog)
	if source == "" {
		return nil, models.PricingStatusUnknown
	}
	sourceURL := strings.TrimSpace(entry.Source)
	if sourceURL == "" {
		sourceURL = strings.TrimSpace(cat.Meta.SourceURL)
	}
	return &models.Pricing{
		Input:       in,
		Output:      out,
		Status:      models.PricingStatusCatalog,
		Source:      source,
		RetrievedAt: strings.TrimSpace(cat.Meta.RetrievedAt),
		CatalogID:   entry.ID(),
		SourceURL:   sourceURL,
	}, models.PricingStatusCatalog
}
