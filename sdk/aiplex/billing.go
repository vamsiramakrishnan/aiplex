package aiplex

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/billingreconcile"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricesync"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// The /api/v1/billing routes are for administrators. They read the
// deployment's Google Cloud billing account and Cloud Billing export with the
// server's own Google identity; the client sends no Google credential.

// BillingConfig is the server's billing configuration. Missing names the
// settings that are not set; Identity is "workload", "adc" or "unavailable".
type BillingConfig struct {
	Configured     bool     `json:"configured"`
	BillingAccount string   `json:"billing_account"`
	ExportTable    string   `json:"export_table"`
	Service        string   `json:"service"`
	Identity       string   `json:"identity"`
	Missing        []string `json:"missing"`
}

// PriceMapping is the reviewed SKU mapping of price sync (the same document
// as a mapping file), and PriceMappingEntry one of its entries.
type (
	PriceMapping      = pricesync.Mapping
	PriceMappingEntry = pricesync.Entry
)

// PriceMappingDocument is the tenant's stored mapping. Pass Digest back as
// the expected digest of the next PutPriceMapping.
type PriceMappingDocument struct {
	Mapping  PriceMapping `json:"mapping"`
	Revision uint64       `json:"revision"`
	Digest   string       `json:"digest"`
}

// PriceMappingDraft is what a model proposed for SKUs the mapping does not
// name. Nothing is stored; accept entries by saving them with PutPriceMapping.
type PriceMappingDraft struct {
	Proposed []PriceMappingEntry `json:"proposed"`
	Warnings []string            `json:"warnings"`
}

// BillingPlannedPrice is one model-price of a plan. Status is "new",
// "changed", "unchanged" or "kept_manual" (Detail says why it is kept).
type BillingPlannedPrice struct {
	Model    string             `json:"model"`
	Surface  string             `json:"surface"`
	PriceID  string             `json:"price_id"`
	Status   string             `json:"status"`
	Detail   string             `json:"detail,omitempty"`
	Current  *usageledger.Price `json:"current"`
	Proposed usageledger.Price  `json:"proposed"`
	SKUs     []string           `json:"skus"`
}

// BillingUnpriced is a model a plan leaves without a price.
type BillingUnpriced struct {
	Model  string `json:"model"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// BillingSkipped is a SKU a plan does not use.
type BillingSkipped struct {
	SKU    string `json:"sku"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// BillingPricePlan is what applying would write. PlanDigest goes to
// ApplyBillingPrices.
type BillingPricePlan struct {
	PlanDigest string                `json:"plan_digest"`
	FetchedAt  time.Time             `json:"fetched_at"`
	Prices     []BillingPlannedPrice `json:"prices"`
	Unpriced   []BillingUnpriced     `json:"unpriced"`
	Skipped    []BillingSkipped      `json:"skipped"`
	Warnings   []string              `json:"warnings"`
}

// BillingApplyResult says which prices were written.
type BillingApplyResult struct {
	Applied []struct {
		Model    string `json:"model"`
		PriceID  string `json:"price_id"`
		Revision uint64 `json:"revision"`
	} `json:"applied"`
	Unchanged []string `json:"unchanged"`
	Refused   []struct {
		Model   string `json:"model"`
		PriceID string `json:"price_id,omitempty"`
		Reason  string `json:"reason"`
	} `json:"refused"`
}

// BillingReconcileRequest is a reconciliation window and comparison. Every
// field is optional: since 72h, until now, tolerance 2%, compare gross.
type BillingReconcileRequest struct {
	Since     string `json:"since,omitempty"`
	Until     string `json:"until,omitempty"`
	Tolerance string `json:"tolerance,omitempty"`
	Compare   string `json:"compare,omitempty"`
}

// BillingReconcileReport is the report `aiplex usage reconcile -o json` prints.
type BillingReconcileReport = billingreconcile.RunReport

// GetBillingConfig reports the server's billing configuration.
func (c *Client) GetBillingConfig(ctx context.Context) (*BillingConfig, error) {
	var out BillingConfig
	if err := c.do(ctx, http.MethodGet, "/api/v1/billing/config", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetPriceMapping returns the tenant's stored price mapping (an empty one at
// revision 0 when none is saved).
func (c *Client) GetPriceMapping(ctx context.Context) (*PriceMappingDocument, error) {
	var out PriceMappingDocument
	if err := c.do(ctx, http.MethodGet, "/api/v1/billing/price-mapping", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PutPriceMapping replaces the tenant's price mapping. expectedDigest is the
// digest the change was made from ("" when none is saved); a changed mapping
// fails with an *Error whose StatusCode is 409 (PRICE_MAPPING_CONFLICT).
func (c *Client) PutPriceMapping(ctx context.Context, mapping PriceMapping, expectedDigest string) (*PriceMappingDocument, error) {
	if expectedDigest != "" && !strings.HasPrefix(expectedDigest, "sha256:") {
		return nil, inputErr("expected digest must be sha256:<hex> or empty")
	}
	body := map[string]any{"mapping": mapping, "expected_digest": expectedDigest}
	var out PriceMappingDocument
	if err := c.do(ctx, http.MethodPut, "/api/v1/billing/price-mapping", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DraftPriceMapping asks model, through accessPoint, to propose entries for
// SKUs the mapping does not name. Nothing is stored.
func (c *Client) DraftPriceMapping(ctx context.Context, accessPoint, model string) (*PriceMappingDraft, error) {
	if strings.TrimSpace(accessPoint) == "" || strings.TrimSpace(model) == "" {
		return nil, inputErr("access point and model are required")
	}
	var out PriceMappingDraft
	if err := c.do(ctx, http.MethodPost, "/api/v1/billing/price-mapping/draft", map[string]string{"access_point": accessPoint, "model": model}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PlanBillingPrices reads the account's prices and returns what applying
// would write. It writes nothing. replace also replaces prices with the same
// id that a sync did not write.
func (c *Client) PlanBillingPrices(ctx context.Context, replace bool) (*BillingPricePlan, error) {
	var out BillingPricePlan
	if err := c.do(ctx, http.MethodPost, "/api/v1/billing/prices/plan", map[string]bool{"replace": replace}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ApplyBillingPrices writes the listed models' prices of the plan with
// planDigest. replace must be what the plan was made with. A plan whose
// inputs changed fails with an *Error whose StatusCode is 409
// (PRICE_PLAN_STALE).
func (c *Client) ApplyBillingPrices(ctx context.Context, planDigest string, models []string, replace bool) (*BillingApplyResult, error) {
	if !strings.HasPrefix(planDigest, "sha256:") || len(models) == 0 {
		return nil, inputErr("a plan digest and at least one model are required")
	}
	body := map[string]any{"plan_digest": planDigest, "models": models, "replace": replace}
	var out BillingApplyResult
	if err := c.do(ctx, http.MethodPost, "/api/v1/billing/prices/apply", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReconcileBilling compares the usage ledger with the configured Cloud
// Billing export. Rows that do not reconcile are in the report (OK false).
func (c *Client) ReconcileBilling(ctx context.Context, req BillingReconcileRequest) (*BillingReconcileReport, error) {
	var out BillingReconcileReport
	if err := c.do(ctx, http.MethodPost, "/api/v1/billing/reconcile", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
