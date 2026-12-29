package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricecatalog"
	"github.com/vamsiramakrishnan/aiplex/pkg/pricesync"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// vertexAIServiceID is the Google billing service id of Vertex AI, the
// default --service.
const vertexAIServiceID = "C7E2-9256-1C43"

// newPricingClient builds the Pricing API client; tests replace it.
var newPricingClient = func(ctx context.Context, endpoint, quotaProject string) (*pricesync.Client, error) {
	c, err := pricesync.NewADCClient(ctx)
	if err != nil {
		return nil, err
	}
	c.Endpoint = endpoint
	if quotaProject != "" {
		c.QuotaProject = quotaProject
	}
	return c, nil
}

type priceSyncFlags struct {
	account, service, mappingPath, draftWith, endpoint, quotaProject string
	accept                                                           []string
	apply, yes, replace                                              bool
}

func usagePricesSyncCmd() *cobra.Command {
	var f priceSyncFlags
	cmd := &cobra.Command{
		Use:   "sync --billing-account <id> --mapping <file>",
		Short: "Sync model prices from a Google Cloud billing account (Cloud Billing Pricing API)",
		Long: `Reads the prices your Google Cloud billing account pays (contract prices where
the account has them, list prices otherwise) for every SKU of one service
(Vertex AI by default), and turns them into model-price resources.

Which SKU is which model and meter comes only from the mapping file, which you
review and keep in your own repository. Only entries with status: accepted are
applied. --draft-with asks a model, through one of your access points, to
propose entries for SKUs the file does not name yet; only the SKU id, its text,
its unit and the service id are sent. Drafts are written to the file as
status: proposed and are never applied until a person changes them to
accepted (or names them with --accept).

Before anything is written every accepted entry is checked: the SKU text must
still match what was reviewed, the unit must be tokens, the price must have one
tier, a meter must come from one SKU, and a model is priced only when both
input_tokens and output_tokens are. Rates are converted exactly. Anything that
fails stays unpriced and is listed. Without --apply nothing is written to
AIPlex. Uses Application Default Credentials for Google.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runPriceSync(cmd, f) },
	}
	fl := cmd.Flags()
	fl.StringVar(&f.account, "billing-account", "", "Google Cloud billing account id (XXXXXX-XXXXXX-XXXXXX)")
	fl.StringVar(&f.service, "service", vertexAIServiceID, "Google billing service id whose SKUs are read (default: Vertex AI)")
	fl.StringVar(&f.mappingPath, "mapping", "prices-mapping.yaml", "Mapping file (created when missing)")
	fl.StringVar(&f.draftWith, "draft-with", "", "Draft entries for unmapped SKUs with <access-point>/<model>; drafts are written as status: proposed")
	fl.StringArrayVar(&f.accept, "accept", nil, "Mark the proposed entry of this SKU id accepted, in the file and for this run (repeatable)")
	fl.BoolVar(&f.apply, "apply", false, "Write the planned prices to AIPlex (default: show the plan only)")
	fl.BoolVar(&f.replace, "replace", false, "Replace an existing price with the same id that did not come from this sync")
	addYesFlag(cmd, &f.yes)
	fl.StringVar(&f.quotaProject, "quota-project", "", "Google project to bill the API calls to (x-goog-user-project); defaults to the credentials' quota project")
	fl.StringVar(&f.endpoint, "pricing-endpoint", "", "Cloud Billing API endpoint (for tests)")
	_ = fl.MarkHidden("pricing-endpoint")
	_ = cmd.MarkFlagRequired("billing-account")
	return cmd
}

func runPriceSync(cmd *cobra.Command, f priceSyncFlags) error {
	ctx := cmd.Context()
	out := cmd.OutOrStdout()
	account, err := pricesync.NormalizeBillingAccount(f.account)
	if err != nil {
		return usageError(err.Error())
	}
	service, err := pricesync.NormalizeService(f.service)
	if err != nil {
		return usageError(err.Error(), "List services with: gcloud billing services list")
	}
	apID, draftModel, err := parseDraftWith(f.draftWith)
	if err != nil {
		return err
	}
	mapping, err := pricesync.LoadMapping(f.mappingPath)
	if err != nil {
		return usageError(err.Error(), "Fix the file, or move it away to start a new one")
	}
	changed := false
	if len(f.accept) > 0 {
		if missing := mapping.Accept(f.accept); len(missing) > 0 {
			return usageError("no proposed entry for SKU "+strings.Join(missing, ", "), "Only status: proposed entries can be accepted with --accept")
		}
		changed = true
	}
	gc, err := newPricingClient(ctx, f.endpoint, f.quotaProject)
	if err != nil {
		return newCLIError(exitError, err.Error())
	}
	fetchedAt := time.Now().UTC()
	skus, err := gc.ListSKUs(ctx, account, service)
	if err != nil {
		return fmt.Errorf("list SKUs of billing account %s: %w", account, err)
	}
	prices, priceErrs, err := gc.ListPrices(ctx, account)
	if err != nil {
		return fmt.Errorf("list prices of billing account %s: %w", account, err)
	}
	var draftNote []string
	if apID != "" {
		n, notes := draftMissing(ctx, &mapping, skus, prices, apID, draftModel)
		draftNote = notes
		changed = changed || n > 0
	}
	if changed {
		if err := pricesync.SaveMapping(f.mappingPath, mapping); err != nil {
			return fmt.Errorf("write mapping file: %w", err)
		}
	}
	in := pricesync.Input{BillingAccount: account, FetchedAt: fetchedAt, SKUs: skus, Prices: prices, PriceErrors: priceErrs, Mapping: mapping}
	if c, err := pricecatalog.EmbeddedSource(pricecatalog.SourceLiteLLM); err == nil {
		in.Catalog = c
	}
	plan := pricesync.Build(in)
	if in.Catalog == nil {
		plan.Warnings = append(plan.Warnings, "the bundled catalogue could not be loaded, so no rate was cross-checked")
	}
	if !f.apply {
		if usageMachineOutput() {
			usagePrint(map[string]any{"dry_run": true, "plan": plan, "drafting": draftNote, "mapping_written": changed})
			return nil
		}
		printSyncPlan(out, plan, draftNote, changed, f.mappingPath)
		_, _ = fmt.Fprintf(out, "\nPlan only: nothing was written to AIPlex. %d price(s) would be written; apply with --apply.\n", len(plan.Prices))
		return nil
	}
	if !usageMachineOutput() {
		printSyncPlan(out, plan, draftNote, changed, f.mappingPath)
	}
	f.account = account
	return applySyncPlan(cmd, plan, f)
}

func parseDraftWith(v string) (string, string, error) {
	if v == "" {
		return "", "", nil
	}
	ap, model, ok := strings.Cut(v, "/")
	if !ok || ap == "" || model == "" || strings.ContainsAny(ap, " ?#%") {
		return "", "", usageError(fmt.Sprintf("--draft-with %q is not <access-point>/<model>", v), "For example: --draft-with team/<model>")
	}
	return ap, model, nil
}

// draftMissing asks the model for entries for SKUs the mapping does not name.
func draftMissing(ctx context.Context, m *pricesync.Mapping, skus []pricesync.SKU, prices map[string]pricesync.SKUPrice, apID, model string) (int, []string) {
	byID := map[string]pricesync.SKU{}
	var ask []pricesync.DraftSKU
	for _, s := range skus {
		if m.Has(s.ID) {
			continue
		}
		if _, dup := byID[s.ID]; dup {
			continue
		}
		byID[s.ID] = s
		ask = append(ask, pricesync.DraftSKU{SKUID: s.ID, Description: s.Description, Unit: prices[s.ID].Unit, Service: s.Service})
	}
	if len(ask) == 0 {
		return 0, []string{"every SKU already has a mapping entry; nothing to draft"}
	}
	t := resolveTarget()
	hc := http.DefaultClient
	if c := clientForTarget(t); c.HTTPClient != nil {
		hc = c.HTTPClient
	}
	d := pricesync.Drafter{HTTP: hc, BaseURL: t.URL, Token: t.Token, AccessPoint: apID, Model: model}
	res := d.Draft(ctx, ask)
	n := m.AddProposals(res.Proposals, byID, apID+"/"+model)
	notes := []string{fmt.Sprintf("asked %s/%s about %d unmapped SKU(s): %d proposed, %d dropped", apID, model, len(ask), n, len(res.Dropped))}
	for _, id := range slices.Sorted(maps.Keys(res.Dropped)) {
		notes = append(notes, fmt.Sprintf("dropped %s: %s", id, res.Dropped[id]))
	}
	for _, fail := range res.Failed {
		notes = append(notes, "drafting failed for "+fail)
	}
	return n, notes
}

func printSyncPlan(w io.Writer, plan pricesync.Plan, draftNote []string, mappingWritten bool, mappingPath string) {
	for _, n := range draftNote {
		_, _ = fmt.Fprintln(w, n)
	}
	if mappingWritten {
		_, _ = fmt.Fprintf(w, "Updated %s. Review every status: proposed entry before accepting it.\n\n", mappingPath)
	}
	if len(plan.Prices) == 0 {
		_, _ = fmt.Fprintln(w, "No price passes the checks.")
	}
	for _, pp := range plan.Prices {
		p := pp.Price
		kind := ""
		if p.Batch != nil && *p.Batch {
			kind = ", batch exchanges only"
		}
		_, _ = fmt.Fprintf(w, "price %q: provider %q, model_id %q%s\n", p.ID, p.Provider, p.ModelID, kind)
		for _, m := range pp.Meters {
			_, _ = fmt.Fprintf(w, "  %-20s %s %s per 1M tokens (%s price, SKU %s; stored %d/%d at scale %d)\n", m.Meter, p.Currency, m.PerMtok, m.Basis, m.SKU, m.Rate.Numerator, m.Rate.Denominator, p.Scale)
		}
	}
	if len(plan.Unpriced) > 0 {
		_, _ = fmt.Fprintln(w, "\nLeft unpriced (cost stays unknown):")
		t := newTable(col("STATUS"), keyCol("SKU"), col("MODEL"), col("DESCRIPTION"), col("REASON").trunc(truncNever))
		for _, u := range plan.Unpriced {
			t.add(u.Status, u.SKU, u.Model, u.Description, u.Reason)
		}
		t.render(w)
	}
	if len(plan.Warnings) > 0 {
		_, _ = fmt.Fprintln(w, "\nWarnings:")
		for _, x := range plan.Warnings {
			_, _ = fmt.Fprintln(w, "  "+x)
		}
	}
}

type syncResult struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Revision uint64 `json:"revision,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// classifySync decides per planned price whether it is written. A price this
// sync wrote before is replaced; any other price with the same id only with
// --replace; a price that already covers the same provider, model and batch
// selector is never added beside it (the tie would make cost unknown).
func classifySync(p usageledger.Price, existing []aiplex.ModelPriceResource, replace bool) (string, uint64, string) {
	for _, ex := range existing {
		if ex.ID != p.ID {
			continue
		}
		q := ex.Price
		if q.Currency == p.Currency && q.Scale == p.Scale && maps.Equal(q.Meters, p.Meters) && q.ModelID == p.ModelID && q.Provider == p.Provider && sameBatch(q.Batch, p.Batch) && len(q.Tiers) == 0 && len(q.Discounts) == 0 {
			return "unchanged", 0, ""
		}
		if replace {
			return "replace", ex.Revision, ""
		}
		if q.Source != nil && q.Source.Catalog == pricesync.SourceCatalog {
			if len(q.Discounts) > 0 || len(q.Tiers) > 0 || q.EffectiveFrom != nil || q.EffectiveUntil != nil {
				return "exists", 0, fmt.Sprintf("price %s was edited after it was synced (discounts, tiers or an effective window); use --replace", p.ID)
			}
			return "replace", ex.Revision, ""
		}
		return "exists", 0, fmt.Sprintf("price %s exists and did not come from this sync; use --replace", p.ID)
	}
	for _, ex := range existing {
		q := ex.Price
		if q.ModelID == p.ModelID && q.Provider == p.Provider && sameBatch(q.Batch, p.Batch) && q.ServiceTier == p.ServiceTier && q.ImageSize == "" && q.ImageQuality == "" {
			return "conflict", 0, fmt.Sprintf("price %q already covers %s/%s; delete it first", ex.ID, p.Provider, p.ModelID)
		}
	}
	return "new", 0, ""
}

func applySyncPlan(cmd *cobra.Command, plan pricesync.Plan, f priceSyncFlags) error {
	ctx := cmd.Context()
	out := cmd.OutOrStdout()
	client := newClient()
	existing, err := client.ListModelPrices(ctx)
	if err != nil {
		return fmt.Errorf("read existing prices (needed so nothing is overwritten): %w", err)
	}
	type item struct {
		price    usageledger.Price
		status   string
		revision uint64
		detail   string
	}
	var items []item
	writes := 0
	for _, pp := range plan.Prices {
		st, rev, detail := classifySync(pp.Price, existing, f.replace)
		items = append(items, item{pp.Price, st, rev, detail})
		if st == "new" || st == "replace" {
			writes++
		}
	}
	results := []syncResult{}
	if writes > 0 {
		if err := confirmImport(cmd, f.yes, fmt.Sprintf("Write %d price(s) from billing account %s?", writes, f.account)); err != nil {
			return err
		}
	}
	failed := false
	for _, it := range items {
		if it.status != "new" && it.status != "replace" {
			results = append(results, syncResult{ID: it.price.ID, Status: it.status, Detail: it.detail})
			continue
		}
		saved, err := client.PutModelPrice(ctx, it.price, it.revision)
		if err != nil {
			failed = true
			results = append(results, syncResult{ID: it.price.ID, Status: "failed", Detail: err.Error()})
			continue
		}
		status := map[string]string{"new": "created", "replace": "replaced"}[it.status]
		results = append(results, syncResult{ID: it.price.ID, Status: status, Revision: saved.Revision})
	}
	if usageMachineOutput() {
		usagePrint(map[string]any{"plan": plan, "results": results})
	} else {
		_, _ = fmt.Fprintln(out)
		for _, r := range results {
			line := fmt.Sprintf("%-9s price %s", r.Status, r.ID)
			if r.Revision > 0 {
				line += fmt.Sprintf(" (revision %d)", r.Revision)
			}
			if r.Detail != "" {
				line += ": " + r.Detail
			}
			_, _ = fmt.Fprintln(out, line)
		}
		if writes > 0 {
			_, _ = fmt.Fprintln(out, "Cost of new records of these models is now estimated from the account's prices; existing records are not recalculated.")
		}
	}
	if failed {
		return fmt.Errorf("some prices were not written")
	}
	return nil
}
