package pricesync

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Snapshot is what one read of the Pricing API returned.
type Snapshot struct {
	FetchedAt time.Time
	SKUs      []SKU
	Prices    map[string]SKUPrice
	// PriceErrors are SKUs whose price could not be read.
	PriceErrors map[string]string
}

// Fetch reads the SKUs of one service and every price of the account. Both
// the CLI (with the operator's credentials) and the API (with the server's)
// read through it.
func Fetch(ctx context.Context, c *Client, account, service string, now time.Time) (Snapshot, error) {
	snap := Snapshot{FetchedAt: now.UTC()}
	skus, err := c.ListSKUs(ctx, account, service)
	if err != nil {
		return Snapshot{}, fmt.Errorf("list SKUs of billing account %s: %w", account, err)
	}
	prices, priceErrs, err := c.ListPrices(ctx, account)
	if err != nil {
		return Snapshot{}, fmt.Errorf("list prices of billing account %s: %w", account, err)
	}
	snap.SKUs, snap.Prices, snap.PriceErrors = skus, prices, priceErrs
	return snap, nil
}

// BuildChecked builds the plan of a snapshot and a mapping, cross-checked
// against the bundled catalogue when it loads (and saying so when it does not).
func BuildChecked(account string, snap Snapshot, mapping Mapping) Plan {
	in := Input{BillingAccount: account, FetchedAt: snap.FetchedAt, SKUs: snap.SKUs, Prices: snap.Prices, PriceErrors: snap.PriceErrors, Mapping: mapping}
	if c, err := pricecatalog.EmbeddedSource(pricecatalog.SourceLiteLLM); err == nil {
		in.Catalog = c
	}
	plan := Build(in)
	if in.Catalog == nil {
		plan.Warnings = append(plan.Warnings, "the bundled catalogue could not be loaded, so no rate was cross-checked")
	}
	return plan
}

// Existing is a saved model-price record.
type Existing struct {
	ID       string
	Revision uint64
	Price    usageledger.Price
}

// Classification of a planned price against the saved ones.
const (
	ClassNew       = "new"       // no price has its id or covers its model
	ClassReplace   = "replace"   // a price with its id is replaced at Revision
	ClassUnchanged = "unchanged" // the saved price is identical
	ClassExists    = "exists"    // a price with its id is kept: not from a sync, or edited since
	ClassConflict  = "conflict"  // another price already covers the same model
)

// Classify decides whether a planned price is written. A price a sync wrote
// before is replaced; any other price with the same id only with replace; a
// price that already covers the same provider, model and batch selector is
// never added beside it (the tie would make cost unknown). It returns the
// class, the saved revision and, for exists and conflict, why (without the
// remedy, which the caller names: a flag or a request field).
func Classify(p usageledger.Price, existing []Existing, replace bool) (string, uint64, string) {
	for _, ex := range existing {
		if ex.ID != p.ID {
			continue
		}
		q := ex.Price
		if q.Currency == p.Currency && q.Scale == p.Scale && maps.Equal(q.Meters, p.Meters) && q.ModelID == p.ModelID && q.Provider == p.Provider && sameBatch(q.Batch, p.Batch) && len(q.Tiers) == 0 && len(q.Discounts) == 0 {
			return ClassUnchanged, ex.Revision, ""
		}
		if replace {
			return ClassReplace, ex.Revision, ""
		}
		if q.Source != nil && q.Source.Catalog == SourceCatalog {
			if len(q.Discounts) > 0 || len(q.Tiers) > 0 || q.EffectiveFrom != nil || q.EffectiveUntil != nil {
				return ClassExists, ex.Revision, fmt.Sprintf("price %s was edited after it was synced (discounts, tiers or an effective window)", p.ID)
			}
			return ClassReplace, ex.Revision, ""
		}
		return ClassExists, ex.Revision, fmt.Sprintf("price %s exists and did not come from this sync", p.ID)
	}
	for _, ex := range existing {
		q := ex.Price
		if q.ModelID == p.ModelID && q.Provider == p.Provider && sameBatch(q.Batch, p.Batch) && q.ServiceTier == p.ServiceTier && q.ImageSize == "" && q.ImageQuality == "" {
			return ClassConflict, ex.Revision, fmt.Sprintf("price %q already covers %s/%s; delete it first", ex.ID, p.Provider, p.ModelID)
		}
	}
	return ClassNew, 0, ""
}

func sameBatch(a, b *bool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// DraftMissing asks the drafter for entries for the SKUs the mapping does not
// name. It does not change the mapping: it returns the drafted entries
// (status proposed) and notes on what was asked, dropped and failed.
func DraftMissing(ctx context.Context, d Drafter, m Mapping, snap Snapshot) ([]Entry, []string) {
	byID := map[string]SKU{}
	var ask []DraftSKU
	for _, s := range snap.SKUs {
		if m.Has(s.ID) {
			continue
		}
		if _, dup := byID[s.ID]; dup {
			continue
		}
		byID[s.ID] = s
		ask = append(ask, DraftSKU{SKUID: s.ID, Description: s.Description, Unit: snap.Prices[s.ID].Unit, Service: s.Service})
	}
	if len(ask) == 0 {
		return nil, []string{"every SKU already has a mapping entry; nothing to draft"}
	}
	res := d.Draft(ctx, ask)
	scratch := Mapping{Version: MappingVersion, Entries: append([]Entry{}, m.Entries...)}
	n := scratch.AddProposals(res.Proposals, byID, d.AccessPoint+"/"+d.Model)
	added := append([]Entry{}, scratch.Entries[len(m.Entries):]...)
	notes := []string{fmt.Sprintf("asked %s/%s about %d unmapped SKU(s): %d proposed, %d dropped", d.AccessPoint, d.Model, len(ask), n, len(res.Dropped))}
	for _, id := range slices.Sorted(maps.Keys(res.Dropped)) {
		notes = append(notes, fmt.Sprintf("dropped %s: %s", id, res.Dropped[id]))
	}
	for _, fail := range res.Failed {
		notes = append(notes, "drafting failed for "+fail)
	}
	return added, notes
}
