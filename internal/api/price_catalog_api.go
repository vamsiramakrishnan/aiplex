package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// PriceCatalogHandler exposes the pinned bundled price catalogues (LiteLLM and
// models.dev) for searching and importing directly from the Admin Console.
type PriceCatalogHandler struct {
	Store  resources.Store
	Tenant TenantResolver
}

// Mount attaches price-catalog browse and import routes under /api/v1/usage.
func (h *PriceCatalogHandler) Mount(r chi.Router) {
	r.Get("/price-catalog", h.Search)
	r.Post("/price-catalog/import", h.Import)
}

// Search searches the embedded LiteLLM or models.dev price catalogue.
// GET /api/v1/usage/price-catalog?q=&provider=&source=&limit= (operator/tenant)
func (h *PriceCatalogHandler) Search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	source := strings.TrimSpace(q.Get("source"))
	if source == "" {
		source = pricecatalog.SourceLiteLLM
	}
	cat, err := pricecatalog.EmbeddedSource(source)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SOURCE", err.Error())
		return
	}
	limit := 50
	if raw := q.Get("limit"); raw != "" {
		n, perr := strconv.Atoi(raw)
		if perr != nil || n < 1 || n > 200 {
			Error(w, r, http.StatusBadRequest, "INVALID_LIMIT", "limit must be between 1 and 200")
			return
		}
		limit = n
	}
	matches := cat.Search(q.Get("q"), strings.TrimSpace(q.Get("provider")))
	total := len(matches)
	if len(matches) > limit {
		matches = matches[:limit]
	}
	JSON(w, http.StatusOK, map[string]any{
		"source":    source,
		"sources":   pricecatalog.SourceNames,
		"providers": pricecatalog.ProviderNames(),
		"meta":      cat.Meta,
		"total":     total,
		"entries":   matches,
	})
}

func cloneLedgerDiscounts(in []usageledger.ContractDiscount) []usageledger.ContractDiscount {
	if len(in) == 0 {
		return nil
	}
	out := make([]usageledger.ContractDiscount, len(in))
	for i, d := range in {
		out[i] = d
		out[i].EffectiveFrom = d.EffectiveFrom.UTC()
		if d.EffectiveUntil != nil {
			u := d.EffectiveUntil.UTC()
			out[i].EffectiveUntil = &u
		}
	}
	return out
}

// Import converts selected catalogue entries into tenant model-price resources.
// POST /api/v1/usage/price-catalog/import (admin/tenant)
func (h *PriceCatalogHandler) Import(w http.ResponseWriter, r *http.Request) {
	tenantID, err := h.Tenant(r)
	if err != nil {
		Error(w, r, http.StatusForbidden, "TENANT_REQUIRED", err.Error())
		return
	}
	var req struct {
		Source            string                         `json:"source,omitempty"`
		IDs               []string                       `json:"ids"`
		Replace           bool                           `json:"replace,omitempty"`
		AcceptPartial     bool                           `json:"accept_partial,omitempty"`
		ReasoningIncluded bool                           `json:"reasoning_included,omitempty"`
		DryRun            bool                           `json:"dry_run,omitempty"`
		Discounts         []usageledger.ContractDiscount `json:"discounts,omitempty"`
	}
	if err := decodeStrictJSON(r, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if len(req.IDs) == 0 || len(req.IDs) > 100 {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "ids must contain between 1 and 100 <provider>/<model> entries")
		return
	}
	if len(req.Discounts) > 0 {
		probe := usageledger.Price{
			ID: "probe", ModelID: "probe", Currency: "USD", Scale: 6,
			Meters:    map[string]usageledger.Rational{usageledger.MeterRequests: {Numerator: 0, Denominator: 1}},
			Discounts: cloneLedgerDiscounts(req.Discounts),
		}
		if err := probe.Validate(); err != nil {
			Error(w, r, http.StatusBadRequest, "INVALID_DISCOUNT", err.Error())
			return
		}
	}
	source := strings.TrimSpace(req.Source)
	if source == "" {
		source = pricecatalog.SourceLiteLLM
	}
	cat, err := pricecatalog.EmbeddedSource(source)
	if err != nil {
		Error(w, r, http.StatusBadRequest, "INVALID_SOURCE", err.Error())
		return
	}
	type itemResult struct {
		CatalogID string   `json:"catalog_id"`
		PriceID   string   `json:"price_id,omitempty"`
		Action    string   `json:"action"` // created | updated | skipped | dry_run | error
		Warnings  []string `json:"warnings,omitempty"`
		Error     string   `json:"error,omitempty"`
	}
	results := make([]itemResult, 0, len(req.IDs))
	importedCount := 0
	for _, cid := range req.IDs {
		entry, ok := cat.Get(cid)
		if !ok {
			results = append(results, itemResult{CatalogID: cid, Action: "error", Error: "entry not found in catalogue"})
			continue
		}
		plan, err := cat.Convert(entry, pricecatalog.Options{ReasoningIncluded: req.ReasoningIncluded})
		if err != nil {
			results = append(results, itemResult{CatalogID: cid, Action: "error", Error: err.Error()})
			continue
		}
		warnings := append(append([]string{}, plan.Blocking...), plan.LeftOut...)
		if len(plan.Blocking) > 0 && !req.AcceptPartial {
			results = append(results, itemResult{CatalogID: cid, Action: "skipped", Warnings: warnings, Error: "blocking catalogue notes require accept_partial=true"})
			continue
		}
		for _, price := range plan.Prices {
			if len(req.Discounts) > 0 {
				price.Discounts = cloneLedgerDiscounts(req.Discounts)
				if verr := price.Validate(); verr != nil {
					results = append(results, itemResult{CatalogID: cid, PriceID: price.ID, Action: "error", Error: verr.Error()})
					continue
				}
			}
			if req.DryRun {
				results = append(results, itemResult{CatalogID: cid, PriceID: price.ID, Action: "dry_run", Warnings: warnings})
				importedCount++
				continue
			}
			var expected uint64
			existing, gerr := h.Store.Get(r.Context(), tenantID, usageledger.PriceKind, price.ID)
			action := "created"
			if gerr == nil {
				if !req.Replace {
					results = append(results, itemResult{CatalogID: cid, PriceID: price.ID, Action: "skipped", Error: "price already exists (set replace=true to overwrite)"})
					continue
				}
				expected = existing.Revision
				action = "updated"
			} else if !errors.Is(gerr, resources.ErrNotFound) {
				results = append(results, itemResult{CatalogID: cid, PriceID: price.ID, Action: "error", Error: "store unavailable"})
				continue
			}
			raw, merr := json.Marshal(price)
			if merr != nil {
				results = append(results, itemResult{CatalogID: cid, PriceID: price.ID, Action: "error", Error: merr.Error()})
				continue
			}
			if _, perr := h.Store.Put(r.Context(), resources.Record{
				TenantID: tenantID,
				Kind:     usageledger.PriceKind,
				ID:       price.ID,
				Spec:     raw,
			}, expected); perr != nil {
				results = append(results, itemResult{CatalogID: cid, PriceID: price.ID, Action: "error", Error: perr.Error()})
				continue
			}
			importedCount++
			results = append(results, itemResult{CatalogID: cid, PriceID: price.ID, Action: action, Warnings: warnings})
		}
	}
	JSON(w, http.StatusOK, map[string]any{
		"source":   source,
		"dry_run":  req.DryRun,
		"imported": importedCount,
		"results":  results,
	})
}

// QuotaPriceBookFromModelPrice translates a tenant usageledger.Price (including
// its effective-dated ContractDiscounts) into a QuotaPlex PriceBook using
// meterMap (QuotaPlex meterID -> usageledger meter name, or usageledger meter ->
// QuotaPlex meterID if keys match price.Meters) into moneyMeterID. Callers pass
// meterMap[quotaMeterID] = usageledgerMeterName so multiple QuotaPlex meters
// (for example, uncached_input_tokens and input_tokens) can cleanly share a
// ledger rate and keep QuotaPlex budgets and usageledger settlement aligned.
func QuotaPriceBookFromModelPrice(id string, revision uint64, match quotaplex.Match, price usageledger.Price, moneyMeterID string, meterMap map[string]string) (quotaplex.PriceBook, error) {
	if strings.TrimSpace(id) == "" || revision == 0 || strings.TrimSpace(moneyMeterID) == "" {
		return quotaplex.PriceBook{}, fmt.Errorf("id, positive revision, and moneyMeterID are required")
	}
	if err := price.Validate(); err != nil {
		return quotaplex.PriceBook{}, err
	}
	if len(meterMap) == 0 {
		return quotaplex.PriceBook{}, fmt.Errorf("meterMap is required")
	}
	quotaMeters := make([]string, 0, len(meterMap))
	for qm := range meterMap {
		quotaMeters = append(quotaMeters, qm)
	}
	sort.Strings(quotaMeters)
	unitPrices := make([]quotaplex.UnitPrice, 0, len(quotaMeters))
	for _, qm := range quotaMeters {
		lm := meterMap[qm]
		rate, ok := price.Meters[lm]
		if !ok {
			return quotaplex.PriceBook{}, fmt.Errorf("price %q does not declare meter %q for quota meter %q", price.ID, lm, qm)
		}
		unitPrices = append(unitPrices, quotaplex.UnitPrice{
			MeterID:      qm,
			MoneyMeterID: moneyMeterID,
			Numerator:    rate.Numerator,
			Denominator:  rate.Denominator,
		})
	}
	discounts := make([]quotaplex.ContractDiscount, 0, len(price.Discounts))
	for _, d := range price.Discounts {
		qd := quotaplex.ContractDiscount{
			ID:                 d.ID,
			PercentBasisPoints: d.PercentBasisPoints,
			EffectiveFrom:      d.EffectiveFrom.UTC(),
			Note:               d.Note,
		}
		if d.EffectiveUntil != nil {
			u := d.EffectiveUntil.UTC()
			qd.EffectiveUntil = &u
		}
		discounts = append(discounts, qd)
	}
	return quotaplex.PriceBook{
		ID:        id,
		Revision:  revision,
		Match:     match,
		Prices:    unitPrices,
		Discounts: discounts,
	}, nil
}
