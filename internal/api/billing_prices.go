package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/pricesync"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// Planned price statuses of POST /api/v1/billing/prices/plan.
const (
	BillingPriceNew        = "new"
	BillingPriceChanged    = "changed"
	BillingPriceUnchanged  = "unchanged"
	BillingPriceKeptManual = "kept_manual"
)

const pricingPermission = "read access to the billing account's SKUs and prices (for example the Billing Account Viewer role, which includes billing.billingAccounts.get)"

// BillingPlannedPrice is one model-price the plan would write, or keeps.
type BillingPlannedPrice struct {
	Model    string             `json:"model"`
	Surface  string             `json:"surface"`
	PriceID  string             `json:"price_id"`
	Status   string             `json:"status"`
	Detail   string             `json:"detail,omitempty"`
	Current  *usageledger.Price `json:"current"`
	Proposed usageledger.Price  `json:"proposed"`
	SKUs     []string           `json:"skus"`
	revision uint64             // revision of the saved price with this id, 0 when none
}

// BillingUnpriced is a model the plan leaves without a price.
type BillingUnpriced struct {
	Model  string `json:"model"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// BillingSkipped is a SKU the plan does not use.
type BillingSkipped struct {
	SKU    string `json:"sku"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// BillingPricePlan is POST /api/v1/billing/prices/plan. It writes nothing.
type BillingPricePlan struct {
	PlanDigest string                `json:"plan_digest"`
	FetchedAt  time.Time             `json:"fetched_at"`
	Prices     []BillingPlannedPrice `json:"prices"`
	Unpriced   []BillingUnpriced     `json:"unpriced"`
	Skipped    []BillingSkipped      `json:"skipped"`
	Warnings   []string              `json:"warnings"`
}

// billingFailure is a refusal of a billing route, already worded.
type billingFailure struct {
	status        int
	code, message string
	upstream      error  // when set, answered by billingUpstreamError
	permission    string // the permission an upstream refusal names
}

func (f *billingFailure) Error() string { return f.message }

func (f *billingFailure) write(w http.ResponseWriter, r *http.Request) {
	if f.upstream != nil {
		billingUpstreamError(w, r, f.permission, f.upstream)
		return
	}
	Error(w, r, f.status, f.code, f.message)
}

func writeBillingError(w http.ResponseWriter, r *http.Request, err error) {
	var f *billingFailure
	if errors.As(err, &f) {
		f.write(w, r)
		return
	}
	mappingStoreError(w, r, err)
}

var errNoGoogleIdentity = &billingFailure{status: http.StatusServiceUnavailable, code: "BILLING_NOT_CONFIGURED",
	message: "the server has no Google identity: run it with workload identity or an attached service account (Application Default Credentials); no key is configured in AIPlex"}

// fetchPrices reads the account's SKUs and prices with the server identity.
func (h *BillingHandler) fetchPrices(ctx context.Context) (pricesync.Snapshot, error) {
	if h.Pricing == nil {
		return pricesync.Snapshot{}, errNoGoogleIdentity
	}
	client, err := h.Pricing(ctx)
	if err != nil {
		return pricesync.Snapshot{}, errNoGoogleIdentity
	}
	snap, err := pricesync.Fetch(ctx, client, h.Settings.Account, h.Settings.Service, h.now())
	if err != nil {
		return pricesync.Snapshot{}, &billingFailure{upstream: err, permission: pricingPermission}
	}
	return snap, nil
}

// savedPrices reads the tenant's model-price records. A record that does not
// decode is kept with its id and revision, so a plan never writes over it.
func (h *BillingHandler) savedPrices(ctx context.Context, tenant string) ([]pricesync.Existing, error) {
	records, err := h.Store.List(ctx, tenant, usageledger.PriceKind)
	if err != nil {
		return nil, err
	}
	out := make([]pricesync.Existing, 0, len(records))
	for _, rec := range records {
		ex := pricesync.Existing{ID: rec.ID, Revision: rec.Revision}
		if p, err := usageledger.DecodePrice(rec.ID, rec.Spec); err == nil {
			ex.Price = p
		}
		out = append(out, ex)
	}
	return out, nil
}

// buildPricePlan reads Google, the mapping and the saved prices, and plans.
func (h *BillingHandler) buildPricePlan(ctx context.Context, tenant string, replace bool) (BillingPricePlan, error) {
	if h.Store == nil {
		return BillingPricePlan{}, errors.New("resource store unavailable")
	}
	doc, err := h.loadMapping(ctx, tenant)
	if err != nil {
		return BillingPricePlan{}, err
	}
	existing, err := h.savedPrices(ctx, tenant)
	if err != nil {
		return BillingPricePlan{}, err
	}
	snap, err := h.fetchPrices(ctx)
	if err != nil {
		return BillingPricePlan{}, err
	}
	built := pricesync.BuildChecked(h.Settings.Account, snap, doc.Mapping)
	return planFromBuild(built, snap.FetchedAt, existing, replace)
}

func planFromBuild(built pricesync.Plan, fetchedAt time.Time, existing []pricesync.Existing, replace bool) (BillingPricePlan, error) {
	plan := BillingPricePlan{FetchedAt: fetchedAt.UTC(), Prices: []BillingPlannedPrice{}, Unpriced: []BillingUnpriced{}, Skipped: []BillingSkipped{}, Warnings: append([]string{}, built.Warnings...)}
	byID := map[string]pricesync.Existing{}
	for _, ex := range existing {
		byID[ex.ID] = ex
	}
	for _, pp := range built.Prices {
		item := BillingPlannedPrice{Model: pp.Price.ModelID, PriceID: pp.Price.ID, Proposed: pp.Price, SKUs: []string{}}
		for _, m := range pp.Meters {
			item.SKUs = append(item.SKUs, m.SKU)
		}
		class, rev, detail := pricesync.Classify(pp.Price, existing, replace)
		if ex, ok := byID[pp.Price.ID]; ok {
			current := ex.Price
			item.Current, item.revision = &current, ex.Revision
		}
		switch class {
		case pricesync.ClassNew:
			item.Status = BillingPriceNew
		case pricesync.ClassReplace:
			item.Status = BillingPriceChanged
		case pricesync.ClassUnchanged:
			item.Status = BillingPriceUnchanged
		case pricesync.ClassExists:
			item.Status, item.Detail = BillingPriceKeptManual, detail+"; plan with replace to overwrite it"
		default:
			item.Status, item.Detail = BillingPriceKeptManual, detail
			if conflicting, ok := conflictingPrice(existing, rev, pp.Price); ok {
				item.Current = &conflicting
			}
		}
		plan.Prices = append(plan.Prices, item)
	}
	for _, u := range built.Unpriced {
		if u.Model != "" {
			plan.Unpriced = append(plan.Unpriced, BillingUnpriced{Model: u.Model, Status: u.Status, Reason: u.Reason})
			continue
		}
		plan.Skipped = append(plan.Skipped, BillingSkipped{SKU: u.SKU, Status: u.Status, Reason: u.Reason})
	}
	digest, err := pricePlanDigest(plan.Prices, replace)
	if err != nil {
		return BillingPricePlan{}, err
	}
	plan.PlanDigest = digest
	return plan, nil
}

// conflictingPrice is the saved price, other than the planned id, that
// already covers the planned price's model.
func conflictingPrice(existing []pricesync.Existing, revision uint64, p usageledger.Price) (usageledger.Price, bool) {
	for _, ex := range existing {
		if ex.ID != p.ID && ex.Revision == revision && ex.Price.ModelID == p.ModelID && ex.Price.Provider == p.Provider {
			return ex.Price, true
		}
	}
	return usageledger.Price{}, false
}

// pricePlanDigest covers what apply would write and what it would write over:
// each planned price (without the time it was read), its status and the
// revision of the saved price it replaces, and the replace flag.
func pricePlanDigest(prices []BillingPlannedPrice, replace bool) (string, error) {
	type item struct {
		ID       string            `json:"id"`
		Status   string            `json:"status"`
		Revision uint64            `json:"revision"`
		Proposed usageledger.Price `json:"proposed"`
	}
	items := make([]item, 0, len(prices))
	for _, p := range prices {
		proposed := p.Proposed
		if proposed.Source != nil {
			src := *proposed.Source
			src.RetrievedAt = ""
			proposed.Source = &src
		}
		items = append(items, item{ID: p.PriceID, Status: p.Status, Revision: p.revision, Proposed: proposed})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	raw, err := json.Marshal(struct {
		Replace bool   `json:"replace"`
		Items   []item `json:"items"`
	}{replace, items})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// PlanPrices serves POST /api/v1/billing/prices/plan. It reads the Pricing
// API with the server identity, applies the accepted mapping entries and
// writes nothing.
func (h *BillingHandler) PlanPrices(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.admin(w, r)
	if !ok || !h.require(w, r, BillingAccountSetting) {
		return
	}
	var req struct {
		Replace bool `json:"replace"`
	}
	if err := decodeOptionalJSON(r, &req); err != nil {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", "the body must be empty, {} or {\"replace\": true|false}")
		return
	}
	plan, err := h.buildPricePlan(r.Context(), tenant, req.Replace)
	if err != nil {
		writeBillingError(w, r, err)
		return
	}
	JSON(w, http.StatusOK, plan)
}

// BillingApplied is one written model-price record.
type BillingApplied struct {
	Model    string `json:"model"`
	PriceID  string `json:"price_id"`
	Revision uint64 `json:"revision"`
}

// BillingRefused is a model apply did not write, and why.
type BillingRefused struct {
	Model   string `json:"model"`
	PriceID string `json:"price_id,omitempty"`
	Reason  string `json:"reason"`
}

// BillingApplyResult is POST /api/v1/billing/prices/apply.
type BillingApplyResult struct {
	Applied   []BillingApplied `json:"applied"`
	Unchanged []string         `json:"unchanged"`
	Refused   []BillingRefused `json:"refused"`
}

const maxApplyModels = 200

// ApplyPrices serves POST /api/v1/billing/prices/apply. It recomputes the
// plan and refuses with 409 PRICE_PLAN_STALE when its digest is not the one
// the admin reviewed, then writes only the listed models' prices.
func (h *BillingHandler) ApplyPrices(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.admin(w, r)
	if !ok || !h.require(w, r, BillingAccountSetting) {
		return
	}
	var req struct {
		PlanDigest string   `json:"plan_digest"`
		Models     []string `json:"models"`
		Replace    bool     `json:"replace"`
	}
	if err := decodeStrictJSON(r, &req); err != nil || !strings.HasPrefix(req.PlanDigest, "sha256:") || len(req.Models) == 0 || len(req.Models) > maxApplyModels {
		Error(w, r, http.StatusBadRequest, "BAD_REQUEST", fmt.Sprintf("the body must be {\"plan_digest\": \"sha256:...\", \"models\": [1 to %d model ids]}, with \"replace\" as in the plan", maxApplyModels))
		return
	}
	plan, err := h.buildPricePlan(r.Context(), tenant, req.Replace)
	if err != nil {
		writeBillingError(w, r, err)
		return
	}
	if plan.PlanDigest != req.PlanDigest {
		Error(w, r, http.StatusConflict, "PRICE_PLAN_STALE", "the account's prices, the mapping or the saved prices changed since the plan was made; plan again and review it")
		return
	}
	JSON(w, http.StatusOK, h.applyPlan(r.Context(), tenant, plan, req.Models))
}

func (h *BillingHandler) applyPlan(ctx context.Context, tenant string, plan BillingPricePlan, models []string) BillingApplyResult {
	out := BillingApplyResult{Applied: []BillingApplied{}, Unchanged: []string{}, Refused: []BillingRefused{}}
	seen := map[string]bool{}
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model == "" || seen[model] {
			continue
		}
		seen[model] = true
		found := false
		for _, item := range plan.Prices {
			if item.Model != model {
				continue
			}
			found = true
			h.applyItem(ctx, tenant, item, &out)
		}
		if !found {
			out.Refused = append(out.Refused, BillingRefused{Model: model, Reason: unpricedReason(plan, model)})
		}
	}
	return out
}

func unpricedReason(plan BillingPricePlan, model string) string {
	for _, u := range plan.Unpriced {
		if u.Model == model || u.Model == model+" (batch)" {
			return "the plan leaves it unpriced: " + u.Reason
		}
	}
	return "the plan has no price for this model"
}

func (h *BillingHandler) applyItem(ctx context.Context, tenant string, item BillingPlannedPrice, out *BillingApplyResult) {
	switch item.Status {
	case BillingPriceUnchanged:
		out.Unchanged = append(out.Unchanged, item.Model)
		return
	case BillingPriceKeptManual:
		out.Refused = append(out.Refused, BillingRefused{Model: item.Model, PriceID: item.PriceID, Reason: item.Detail})
		return
	}
	raw, err := json.Marshal(item.Proposed)
	if err != nil {
		out.Refused = append(out.Refused, BillingRefused{Model: item.Model, PriceID: item.PriceID, Reason: "the price could not be encoded"})
		return
	}
	saved, err := h.Store.Put(ctx, resources.Record{TenantID: tenant, Kind: usageledger.PriceKind, ID: item.PriceID, Spec: raw}, item.revision)
	switch {
	case errors.Is(err, resources.ErrConflict):
		out.Refused = append(out.Refused, BillingRefused{Model: item.Model, PriceID: item.PriceID, Reason: "the saved price changed while it was applied; plan again"})
	case err != nil:
		out.Refused = append(out.Refused, BillingRefused{Model: item.Model, PriceID: item.PriceID, Reason: "the resource store is unavailable; nothing was written for this price"})
	default:
		out.Applied = append(out.Applied, BillingApplied{Model: item.Model, PriceID: item.PriceID, Revision: saved.Revision})
	}
}
