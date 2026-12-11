package aiplex

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Price catalog wire types alias pkg/pricecatalog. Missing rates stay empty string
// ("unknown", never "0").
type (
	PriceCatalogMeta      = pricecatalog.Meta
	PriceCatalogRates     = pricecatalog.Rates
	PriceCatalogTier      = pricecatalog.Tier
	PriceCatalogEntry     = pricecatalog.Entry
	PriceContractDiscount = usageledger.ContractDiscount
)

// Price catalog source identifiers.
const (
	PriceCatalogSourceLiteLLM   = pricecatalog.SourceLiteLLM
	PriceCatalogSourceModelsDev = pricecatalog.SourceModelsDev
)

// PriceCatalogSearchOptions filters GET /api/v1/usage/price-catalog.
type PriceCatalogSearchOptions struct {
	Query    string
	Provider string
	Source   string
	Limit    int
}

// PriceCatalogSearchResponse is returned by GET /api/v1/usage/price-catalog.
type PriceCatalogSearchResponse struct {
	Source    string              `json:"source"`
	Sources   []string            `json:"sources"`
	Providers []string            `json:"providers"`
	Meta      PriceCatalogMeta    `json:"meta"`
	Total     int                 `json:"total"`
	Entries   []PriceCatalogEntry `json:"entries"`
}

// PriceCatalogImportRequest imports one or more price catalog entries into
// tenant model-price resources (POST /api/v1/usage/price-catalog/import).
type PriceCatalogImportRequest struct {
	Source            string                  `json:"source,omitempty"`
	IDs               []string                `json:"ids"`
	Replace           bool                    `json:"replace,omitempty"`
	AcceptPartial     bool                    `json:"accept_partial,omitempty"`
	ReasoningIncluded bool                    `json:"reasoning_included,omitempty"`
	DryRun            bool                    `json:"dry_run,omitempty"`
	Discounts         []PriceContractDiscount `json:"discounts,omitempty"`
}

// PriceCatalogImportItemResult describes the disposition of one imported entry.
type PriceCatalogImportItemResult struct {
	CatalogID string   `json:"catalog_id"`
	PriceID   string   `json:"price_id,omitempty"`
	Action    string   `json:"action"`
	Error     string   `json:"error,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
}

// PriceCatalogImportResponse is returned by POST /api/v1/usage/price-catalog/import.
type PriceCatalogImportResponse struct {
	Source   string                         `json:"source"`
	DryRun   bool                           `json:"dry_run"`
	Imported int                            `json:"imported"`
	Results  []PriceCatalogImportItemResult `json:"results"`
}

// SearchPriceCatalog searches the server's pinned model price catalogue.
func (c *Client) SearchPriceCatalog(ctx context.Context, opts *PriceCatalogSearchOptions) (*PriceCatalogSearchResponse, error) {
	q := url.Values{}
	if opts != nil {
		if opts.Limit < 0 || opts.Limit > 1000 {
			return nil, inputErr("limit must be between 1 and 1000")
		}
		if v := strings.TrimSpace(opts.Query); v != "" {
			q.Set("q", v)
		}
		if v := strings.TrimSpace(opts.Provider); v != "" {
			q.Set("provider", v)
		}
		if v := strings.TrimSpace(opts.Source); v != "" {
			q.Set("source", v)
		}
		if opts.Limit > 0 {
			q.Set("limit", strconv.Itoa(opts.Limit))
		}
	}
	var out PriceCatalogSearchResponse
	if err := c.do(ctx, http.MethodGet, withQuery("/api/v1/usage/price-catalog", q), nil, &out); err != nil {
		return nil, err
	}
	if out.Entries == nil {
		out.Entries = []PriceCatalogEntry{}
	}
	if out.Sources == nil {
		out.Sources = []string{}
	}
	if out.Providers == nil {
		out.Providers = []string{}
	}
	return &out, nil
}

// GetPriceCatalogEntry resolves one exact <provider>/<model> entry from the
// server's price catalogue, returning a 404 *Error when absent.
func (c *Client) GetPriceCatalogEntry(ctx context.Context, provider, model, source string) (*PriceCatalogEntry, error) {
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	if provider == "" || model == "" {
		return nil, inputErr("provider and model are required")
	}
	resp, err := c.SearchPriceCatalog(ctx, &PriceCatalogSearchOptions{
		Query:    model,
		Provider: provider,
		Source:   source,
		Limit:    100,
	})
	if err != nil {
		return nil, err
	}
	for i := range resp.Entries {
		e := resp.Entries[i]
		if e.Provider == provider && e.Model == model {
			return &e, nil
		}
	}
	return nil, &Error{
		StatusCode: http.StatusNotFound,
		Code:       "NOT_FOUND",
		Message:    "price catalog entry not found: " + provider + "/" + model,
	}
}

// ImportPriceCatalog imports or previews importing price catalog entries into
// tenant model-price resources.
func (c *Client) ImportPriceCatalog(ctx context.Context, req PriceCatalogImportRequest) (*PriceCatalogImportResponse, error) {
	if len(req.IDs) == 0 {
		return nil, inputErr("at least one catalog id is required")
	}
	var out PriceCatalogImportResponse
	if err := c.do(ctx, http.MethodPost, "/api/v1/usage/price-catalog/import", req, &out); err != nil {
		return nil, err
	}
	if out.Results == nil {
		out.Results = []PriceCatalogImportItemResult{}
	}
	return &out, nil
}
