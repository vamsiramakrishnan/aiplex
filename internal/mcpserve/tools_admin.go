package mcpserve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// Administrator tools for setup and billing. Each one reads or computes; none
// writes. Applying a price plan, writing the quota file and fixing setup
// findings stay with an administrator in the CLI or the Console.

const (
	codeBillingNotConfigured    = "BILLING_NOT_CONFIGURED"
	codeBillingPermissionDenied = "BILLING_PERMISSION_DENIED"
	codeUpstreamUnavailable     = "UPSTREAM_UNAVAILABLE"
	maxQuotaPlanConcurrency     = 100000
	maxReconcileArgLen          = 64
)

const unknownCostNote = "A cost AIPlex does not know is unknown, never zero: report it as unknown."

var adminTools = []tool{
	{
		name:  "setup_checks",
		title: "Check setup (admin)",
		description: "Run the API's setup checks for the caller's tenant (admin role): role bindings that match nobody, operations without a quota binding, budgets QuotaPlex cannot enforce or that match no call, models without a price (their cost is unknown, never zero) and missing identity sources. " +
			"Each finding names the command that fixes it; this tool changes nothing. Same report as `aiplex doctor --setup`.",
		schema: objectSchema(nil, map[string]any{}),
		run:    runSetupChecks,
	},
	{
		name:  "quota_deployment_plan",
		title: "Plan the quota deployment (admin)",
		description: "Render and validate the tenant's next quota deployment (admin role): policy revision, a request-count binding per operation of the saved model surfaces, tool and agent connections, and price books from saved model prices. " +
			"Returns a summary and the full plan. Models the price books cannot price are listed as unpriced; their cost stays unknown, never zero. Nothing is activated: `aiplex quota deployment-file` writes the file an operator mounts.",
		schema: objectSchema(nil, map[string]any{
			"concurrency": intProp(1, maxQuotaPlanConcurrency, "In a first policy, the most concurrent calls across the tenant (server default 64)."),
		}),
		run: runQuotaDeploymentPlan,
	},
	{
		name:  "billing_config",
		title: "Show billing configuration (admin)",
		description: "Show whether the server is configured to read Google Cloud billing (admin role): billing account, Cloud Billing export table, billing service, the Google identity the server uses (workload, adc or unavailable) and the settings that are missing. " +
			"Settings live in the server configuration; no key is part of it.",
		schema: objectSchema(nil, map[string]any{}),
		run:    runBillingConfig,
	},
	{
		name:  "price_sync_plan",
		title: "Plan a price sync from Google Cloud (admin)",
		description: "Compute which model prices a sync from the configured Google Cloud billing account would write (admin role). The server reads the Cloud Billing Pricing API with its own identity and applies only accepted mapping entries. " +
			"This tool writes nothing: an administrator reviews the plan and applies it in the Console (Sync from Google Cloud) or with `aiplex usage prices sync --apply`. Models left unpriced keep an unknown cost, never zero.",
		schema: objectSchema(nil, map[string]any{
			"replace": boolProp("Plan to replace existing prices that did not come from a sync (default false: they are kept as kept_manual)."),
		}),
		run: runPriceSyncPlan,
	},
	{
		name:  "billing_reconcile",
		title: "Reconcile usage with the billing export (admin)",
		description: "Compare AIPlex's cost with the Cloud Billing export in BigQuery per UTC day, access point and surface (admin role). The server runs the query with its own identity against the configured export table; the query bills BigQuery bytes to the server's job project. " +
			"AIPlex records with unknown cost are counted, never added as zero; a total that includes them is a lower bound. Days the export has not finished (24 to 48 hours) are incomplete and never fail. Same report as `aiplex usage reconcile -o json`.",
		schema: objectSchema(nil, map[string]any{
			"since":     str("Start of the window: a duration such as 72h or 7d, or an RFC 3339 time (server default 72h)."),
			"tolerance": str("Allowed difference: a percentage of the billed amount (2%) or an amount in the row's currency (0.50). Server default 2%."),
			"compare":   strEnum("Billed amount compared: gross (cost before credits, default) or net (cost plus credits).", "gross", "net"),
		}),
		run: runBillingReconcile,
	},
}

// adminToolError turns the refusals of the admin routes into messages that say
// what to do. Other errors are returned unchanged, so formatToolError can add
// its sign-in and connectivity hints.
func adminToolError(err error, what, cli string) error {
	var apiErr *aiplex.Error
	if !errors.As(err, &apiErr) {
		return err
	}
	switch {
	case apiErr.Code == codeBillingNotConfigured:
		return fmt.Errorf("billing is not configured on this server: %s\nHint: call billing_config to see the missing settings. An operator sets them in the server configuration (AIPLEX_BILLING_ACCOUNT, AIPLEX_BILLING_EXPORT_TABLE) and restarts the API; no key is needed, the server uses its own Google identity", apiErr.Message)
	case apiErr.Code == codeBillingPermissionDenied:
		return fmt.Errorf("Google refused the server's identity: %s\nHint: grant the server's Google identity the permission named above (on the billing account, or on the export dataset and job project), then call %s again", apiErr.Message, what)
	case apiErr.Code == codeUpstreamUnavailable:
		return fmt.Errorf("Google could not be reached, so nothing was computed: %s\nHint: try again later; nothing was written", apiErr.Message)
	case apiErr.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%s needs the admin role in your tenant: %s\nHint: call whoami to see your roles, then ask a tenant administrator to grant admin or to run `%s`", what, apiErr.Message, cli)
	case apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusMethodNotAllowed:
		return fmt.Errorf("this AIPlex API does not serve %s (it may be an earlier release): %s\nHint: upgrade the API, or run `%s`", what, apiErr.Message, cli)
	}
	return err
}

type setupChecksResult struct {
	Summary    string              `json:"summary"`
	BySeverity map[string]int      `json:"by_severity"`
	Next       string              `json:"next"`
	Report     *aiplex.SetupReport `json:"report"`
}

func runSetupChecks(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var empty struct{}
	if err := decodeArgs(args, &empty); err != nil {
		return nil, err
	}
	report, err := s.Client.GetSetupChecks(ctx)
	if err != nil {
		return nil, adminToolError(err, "setup_checks", "aiplex doctor --setup")
	}
	by := map[string]int{}
	for _, c := range report.Checks {
		by[c.Severity]++
	}
	summary := fmt.Sprintf("%d error(s), %d warning(s) in %d finding(s)", report.Errors, report.Warnings, len(report.Checks))
	if report.TenantID != "" {
		summary += " for tenant " + report.TenantID
	}
	next := "No setup problems found by the checks the API runs. That covers only those checks, not every possible mistake."
	if len(report.Checks) > 0 {
		next = "Each finding's fix names the command that resolves it. Those commands change AIPlex: run them in the CLI or Console after review, then call setup_checks (or `aiplex doctor --setup`) again."
	}
	return setupChecksResult{Summary: summary + ".", BySeverity: by, Next: next, Report: report}, nil
}

type quotaPlanSummary struct {
	TenantID          string               `json:"tenant_id"`
	Valid             bool                 `json:"valid"`
	Validator         string               `json:"validator,omitempty"`
	ValidationError   string               `json:"validation_error,omitempty"`
	Policy            *quotaplex.PolicyRef `json:"policy,omitempty"`
	BindingsGenerated int                  `json:"bindings_generated"`
	BindingsKept      int                  `json:"bindings_kept"`
	BindingsDropped   []string             `json:"bindings_dropped"`
	PriceBooks        int                  `json:"price_books"`
	UnpricedModels    int                  `json:"unpriced_models"`
	Warnings          int                  `json:"warnings"`
	Note              string               `json:"note"`
	Next              string               `json:"next"`
}

func runQuotaDeploymentPlan(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		Concurrency int `json:"concurrency"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.Concurrency < 0 || a.Concurrency > maxQuotaPlanConcurrency {
		return nil, fmt.Errorf("concurrency must be between 1 and %d", maxQuotaPlanConcurrency)
	}
	plan, err := s.Client.GetQuotaDeploymentPlan(ctx, a.Concurrency)
	if err != nil {
		return nil, adminToolError(err, "quota_deployment_plan", "aiplex quota deployment-file")
	}
	return map[string]any{"summary": summarizeQuotaPlan(plan), "plan": plan}, nil
}

func summarizeQuotaPlan(plan *aiplex.QuotaDeploymentPlan) quotaPlanSummary {
	sum := quotaPlanSummary{
		TenantID: plan.TenantID, Valid: plan.Validation.Valid, Validator: plan.Validation.Validator,
		ValidationError: plan.Validation.Error, BindingsGenerated: plan.Generated, BindingsKept: plan.Kept,
		BindingsDropped: plan.Dropped, PriceBooks: len(plan.PriceBooks), UnpricedModels: len(plan.Unpriced),
		Warnings: len(plan.Warnings),
		Note:     "Nothing is activated by this plan. Unpriced models (see plan.unpriced) have unknown cost, never zero; price them with a model price, or a price sync, and plan again.",
	}
	if sum.BindingsDropped == nil {
		sum.BindingsDropped = []string{}
	}
	sum.Policy = plan.Validation.Reference
	if sum.Valid {
		sum.Next = "`aiplex quota deployment-file --out quota.yaml` writes the file (add --from <current file> to keep its other sections). Mount it as AIPLEX_QUOTA_FILE on every replica, with quotaplex in AIPLEX_MODULES, and restart them."
	} else {
		sum.Next = "The plan does not validate, so `aiplex quota deployment-file` would write nothing. Fix the validation error first."
	}
	return sum
}

type billingConfigResult struct {
	Summary string                      `json:"summary"`
	Next    string                      `json:"next"`
	Config  *aiplex.BillingConfigStatus `json:"config"`
}

func runBillingConfig(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var empty struct{}
	if err := decodeArgs(args, &empty); err != nil {
		return nil, err
	}
	cfg, err := s.Client.FetchBillingConfig(ctx)
	if err != nil {
		return nil, adminToolError(err, "billing_config", "aiplex usage reconcile --bigquery-table <project.dataset.table>")
	}
	out := billingConfigResult{Config: cfg}
	switch {
	case !cfg.Configured:
		out.Summary = "Billing is not configured. Missing: " + listOrUnknown(cfg.Missing) + "."
		out.Next = "An operator sets the missing settings in the server configuration (AIPLEX_BILLING_ACCOUNT, AIPLEX_BILLING_EXPORT_TABLE; optional AIPLEX_BILLING_SERVICE, AIPLEX_BILLING_JOB_PROJECT) and restarts the API. No key is configured: the server uses its own Google identity."
	case cfg.Identity == "unavailable" || cfg.Identity == "":
		out.Summary = "Billing settings are present, but the server has no usable Google identity, so price_sync_plan and billing_reconcile will fail."
		out.Next = "Give the API workload a Google identity (workload identity, or Application Default Credentials) with read access to the billing account and the export table."
	default:
		out.Summary = fmt.Sprintf("Billing is configured: account %s, export table %s, service %s, identity %s.", orDash(cfg.BillingAccount), orDash(cfg.ExportTable), orDash(cfg.Service), cfg.Identity)
		out.Next = "Call price_sync_plan to see what a price sync would write, or billing_reconcile to compare the ledger with the export. Neither writes anything."
	}
	return out, nil
}

type pricePlanSummary struct {
	PlanDigest string         `json:"plan_digest"`
	FetchedAt  string         `json:"fetched_at"`
	Written    bool           `json:"written"`
	ByStatus   map[string]int `json:"by_status"`
	Unpriced   int            `json:"unpriced_models"`
	Skipped    int            `json:"skipped_skus"`
	Warnings   int            `json:"warnings"`
	Note       string         `json:"note"`
	Next       string         `json:"next"`
}

func runPriceSyncPlan(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a struct {
		Replace bool `json:"replace"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	plan, err := s.Client.PlanBillingPrices(ctx, a.Replace)
	if err != nil {
		return nil, adminToolError(err, "price_sync_plan", "aiplex usage prices sync --billing-account <id> --mapping <file>")
	}
	by := map[string]int{}
	for _, p := range plan.Prices {
		by[p.Status]++
	}
	sum := pricePlanSummary{
		PlanDigest: plan.PlanDigest, FetchedAt: plan.FetchedAt, Written: false, ByStatus: by,
		Unpriced: len(plan.Unpriced), Skipped: len(plan.Skipped), Warnings: len(plan.Warnings),
		Note: "This plan wrote nothing. Unpriced models keep an unknown cost, never zero; skipped SKUs had no accepted mapping entry or failed a check. " + unknownCostNote,
		Next: "An administrator reviews the plan and applies it: in the Console with Sync from Google Cloud, or with `aiplex usage prices sync --billing-account <id> --mapping <file>` and then `--apply`. Applying is refused if the plan changed since it was reviewed (plan_digest).",
	}
	return map[string]any{"summary": sum, "plan": plan}, nil
}

type reconcileSummary struct {
	OK                       bool           `json:"ok"`
	Failures                 int            `json:"failures"`
	Rows                     int            `json:"rows"`
	ByStatus                 map[string]int `json:"by_status"`
	IncompleteFrom           string         `json:"incomplete_from,omitempty"`
	AIPlexUnknownCostRecords int64          `json:"aiplex_unknown_cost_records"`
	LowerBoundCurrencies     []string       `json:"lower_bound_currencies"`
	Note                     string         `json:"note"`
	Next                     string         `json:"next"`
}

func runBillingReconcile(ctx context.Context, s *Server, args json.RawMessage) (any, error) {
	var a aiplex.BillingReconcileRequest
	if err := decodeArgsNamed(args, map[string]*string{"since": &a.Since, "tolerance": &a.Tolerance, "compare": &a.Compare}); err != nil {
		return nil, err
	}
	a.Since, a.Tolerance, a.Compare = strings.TrimSpace(a.Since), strings.TrimSpace(a.Tolerance), strings.TrimSpace(a.Compare)
	if a.Compare != "" && a.Compare != "gross" && a.Compare != "net" {
		return nil, fmt.Errorf("compare must be gross or net")
	}
	if len(a.Since) > maxReconcileArgLen || len(a.Tolerance) > maxReconcileArgLen {
		return nil, fmt.Errorf("since and tolerance must be at most %d characters", maxReconcileArgLen)
	}
	rep, err := s.Client.ReconcileBillingExport(ctx, a)
	if err != nil {
		return nil, adminToolError(err, "billing_reconcile", "aiplex usage reconcile --bigquery-table <project.dataset.table>")
	}
	return map[string]any{"summary": summarizeReconcile(rep), "report": rep}, nil
}

func summarizeReconcile(rep *aiplex.BillingReconcileResult) reconcileSummary {
	sum := reconcileSummary{
		OK: rep.OK, Failures: rep.Failures, Rows: len(rep.Rows), ByStatus: map[string]int{},
		IncompleteFrom: rep.IncompleteFrom, AIPlexUnknownCostRecords: rep.AIPlexUnknownCostRecords,
		LowerBoundCurrencies: []string{},
		Note: "AIPlex records with unknown cost are counted in aiplex_unknown_cost_records and are in no AIPlex amount; a total in lower_bound_currencies is a lower bound. " +
			"Rows on or after incomplete_from are incomplete (the export lags 24 to 48 hours) and never fail. Amounts in different currencies are never converted. " + unknownCostNote,
	}
	for _, row := range rep.Rows {
		sum.ByStatus[row.Status]++
	}
	for _, t := range rep.Totals {
		if t.IncludesUnknown {
			sum.LowerBoundCurrencies = append(sum.LowerBoundCurrencies, t.Currency)
		}
	}
	sort.Strings(sum.LowerBoundCurrencies)
	if rep.OK {
		sum.Next = "Every complete row reconciles within the tolerance."
	} else {
		sum.Next = "Look at the complete rows marked outside_tolerance, unverified or currency_mismatch and their note. Unverified rows need prices for the unknown-cost records (setup_checks lists models without a price)."
	}
	return sum
}

func listOrUnknown(v []string) string {
	if len(v) == 0 {
		return "not reported by the server"
	}
	return strings.Join(v, ", ")
}

func orDash(v string) string {
	if v == "" {
		return "-"
	}
	return v
}
