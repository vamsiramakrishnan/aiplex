package aiplex

// Read-only calls for the administrator billing routes under /api/v1/billing,
// used by `aiplex mcp serve`. None of them writes: the price plan is computed
// and returned, and applying it is a separate administrator action.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/billingreconcile"
)

// BillingConfigStatus is GET /api/v1/billing/config: which billing settings
// the server has. The server reads Google with its own identity; no key is
// part of the configuration.
type BillingConfigStatus struct {
	Configured     bool     `json:"configured"`
	BillingAccount string   `json:"billing_account"`
	ExportTable    string   `json:"export_table"`
	Service        string   `json:"service"`
	Identity       string   `json:"identity"` // workload, adc or unavailable
	Missing        []string `json:"missing"`
}

// BillingPricePlanEntry is one model in a price sync plan. Current is null when
// AIPlex has no price for the model yet. Current and Proposed are kept as the
// server sent them.
type BillingPricePlanEntry struct {
	Model    string          `json:"model"`
	Surface  string          `json:"surface,omitempty"`
	Status   string          `json:"status"` // new, changed, unchanged or kept_manual
	Current  json.RawMessage `json:"current"`
	Proposed json.RawMessage `json:"proposed"`
	SKUs     []string        `json:"skus"`
}

// BillingPricePlan is POST /api/v1/billing/prices/plan. Computing it writes
// nothing; the digest names the plan an administrator later applies.
type BillingPricePlan struct {
	PlanDigest string                  `json:"plan_digest"`
	FetchedAt  string                  `json:"fetched_at"`
	Prices     []BillingPricePlanEntry `json:"prices"`
	Unpriced   []struct {
		Model  string `json:"model"`
		Reason string `json:"reason"`
	} `json:"unpriced"`
	Skipped []struct {
		SKU    string `json:"sku"`
		Reason string `json:"reason"`
	} `json:"skipped"`
	Warnings []string `json:"warnings"`
}

// BillingReconcileRequest is the body of POST /api/v1/billing/reconcile. Empty
// fields take the server's defaults.
type BillingReconcileRequest struct {
	Since     string `json:"since,omitempty"`
	Tolerance string `json:"tolerance,omitempty"`
	Compare   string `json:"compare,omitempty"`
}

// BillingReconcileResult is the report `aiplex usage reconcile -o json` prints,
// computed by the server against its configured export table.
type BillingReconcileResult struct {
	Table      string `json:"table"`
	JobProject string `json:"job_project"`
	Service    string `json:"service"`
	Provider   string `json:"provider"`
	Since      string `json:"since"`
	Until      string `json:"until"`
	billingreconcile.Report
	LedgerRecordsScanned int64 `json:"ledger_records_scanned"`
}

// FetchBillingConfig reads the server's billing configuration status (admin).
func (c *Client) FetchBillingConfig(ctx context.Context) (*BillingConfigStatus, error) {
	var out BillingConfigStatus
	if err := c.do(ctx, http.MethodGet, "/api/v1/billing/config", nil, &out); err != nil {
		return nil, err
	}
	if out.Missing == nil {
		out.Missing = []string{}
	}
	return &out, nil
}

// PlanBillingPrices asks the server to compute a price sync plan from the
// billing account's prices and the accepted mapping entries (admin). It writes
// nothing. replace plans to replace prices that did not come from a sync.
func (c *Client) PlanBillingPrices(ctx context.Context, replace bool) (*BillingPricePlan, error) {
	body := map[string]any{}
	if replace {
		body["replace"] = true
	}
	var out BillingPricePlan
	if err := c.do(ctx, http.MethodPost, "/api/v1/billing/prices/plan", body, &out); err != nil {
		return nil, err
	}
	if out.PlanDigest == "" {
		return nil, errors.New("aiplex: the price plan carries no plan_digest, so it cannot be reviewed or applied")
	}
	if out.Prices == nil {
		out.Prices = []BillingPricePlanEntry{}
	}
	return &out, nil
}

// ReconcileBillingExport asks the server to compare the usage ledger with the
// Cloud Billing export (admin). It writes nothing.
func (c *Client) ReconcileBillingExport(ctx context.Context, req BillingReconcileRequest) (*BillingReconcileResult, error) {
	var out BillingReconcileResult
	if err := c.do(ctx, http.MethodPost, "/api/v1/billing/reconcile", req, &out); err != nil {
		return nil, err
	}
	if out.Rows == nil {
		out.Rows = []billingreconcile.Row{}
	}
	return &out, nil
}
