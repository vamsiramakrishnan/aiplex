package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const (
	exportBundleSchemaV2 = "aiplex.export/v2"
	exportBundleSchemaV1 = "aiplex.export/v1"
	maxExportPages       = 1000
	exportPageSize       = 500
	maxImportBytes       = 32 << 20
)

// tenantConfigBundle is the deterministic, zero-secret declarative snapshot
// produced by `aiplex export` and restored by `aiplex import`.
type tenantConfigBundle struct {
	Schema              string                            `json:"schema"`
	SkippedSections     []string                          `json:"skipped_sections,omitempty"`
	NetworkProfiles     []resources.Record                `json:"network_profiles,omitempty"`
	OAuthProfiles       []aiplex.OAuthProfileRecord       `json:"oauth_profiles,omitempty"`
	ModelSurfaces       []resources.Record                `json:"model_surfaces,omitempty"`
	ToolConnections     []resources.Record                `json:"tool_connections,omitempty"`
	AgentConnections    []resources.Record                `json:"agent_connections,omitempty"`
	ClientDestinations  []resources.Record                `json:"client_destinations,omitempty"`
	AgentBindings       []resources.Record                `json:"agent_bindings,omitempty"`
	ClientRegistrations []aiplex.ClientRegistrationRecord `json:"client_registrations,omitempty"`
	DeploymentIntents   []resources.Record                `json:"deployment_intents,omitempty"`
	AccessPoints        []aiplex.AccessPointRecord        `json:"access_points,omitempty"`
	Budgets             []aiplex.BudgetRecord             `json:"budgets,omitempty"`
	ModelPrices         []aiplex.ModelPriceResource       `json:"model_prices,omitempty"`
	ContractDiscounts   []aiplex.ContractDiscountRecord   `json:"contract_discounts,omitempty"`
	LicensedSeats       []aiplex.LicensedSeatRecord       `json:"licensed_seats,omitempty"`
	AccessPolicies      []aiplex.AccessPolicyResource     `json:"access_policies,omitempty"`
	HookPolicies        []aiplex.HookPolicyResource       `json:"hook_policies,omitempty"`
	AlertWebhooks       []aiplex.AlertWebhookRecord       `json:"alert_webhooks,omitempty"`
	RoleBindings        []aiplex.RoleBinding              `json:"role_bindings,omitempty"`
}

type exportFlags struct {
	outFile           string
	includeDeployment bool
	skipUnavailable   bool
}

func exportCmd() *cobra.Command {
	var f exportFlags
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export tenant configuration as declarative JSON or YAML for GitOps",
		Long: `Snapshot the active tenant's declarative configuration (network profiles,
OAuth profiles, model surfaces, tool and agent connections, client registrations,
access points, budgets, model prices, discounts, licensed seats, access and hook
policies, alert webhooks, and role bindings) into a deterministic, zero-secret
bundle that can be restored with "aiplex import".

Export fails closed on any API error so a partial snapshot is never mistaken for
a complete backup. Pass --skip-unavailable only when targeting a deployment with
optional modules intentionally disabled; skipped sections are recorded in the
bundle's skipped_sections field.`,
		Example: `  aiplex export
  aiplex export --out ./tenant-snapshot.json
  aiplex export -o yaml --out ./tenant-snapshot.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runExport(cmd, f)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.outFile, "out", "", "Write exported snapshot to file (defaults to stdout)")
	fl.BoolVar(&f.includeDeployment, "include-deployment", false, "Also export deployment intents")
	fl.BoolVar(&f.skipUnavailable, "skip-unavailable", false, "Record and skip optional endpoints returning HTTP 404 (disabled modules)")
	return cmd
}

func runExport(cmd *cobra.Command, f exportFlags) error {
	c := newClient()
	bundle, err := collectTenantConfigBundle(cmd.Context(), c, f)
	if err != nil {
		return fmt.Errorf("export tenant configuration: %w", err)
	}
	encoded, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		return err
	}
	if err := assertNoExportSecrets(encoded); err != nil {
		return fmt.Errorf("export refused (fail closed): %w", err)
	}
	var outBytes []byte
	if output == "yaml" {
		var buf bytes.Buffer
		if err := writeYAMLViaJSON(&buf, bundle); err != nil {
			return err
		}
		outBytes = buf.Bytes()
	} else {
		outBytes = append(encoded, '\n')
	}
	if f.outFile != "" {
		if err := os.WriteFile(f.outFile, outBytes, 0o600); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Exported tenant configuration to %s\n", f.outFile)
		return nil
	}
	_, err = cmd.OutOrStdout().Write(outBytes)
	return err
}

func collectTenantConfigBundle(ctx context.Context, c *aiplex.Client, f exportFlags) (tenantConfigBundle, error) {
	b := tenantConfigBundle{Schema: exportBundleSchemaV2}
	handleErr := func(section string, err error) error {
		if err == nil {
			return nil
		}
		if f.skipUnavailable && isExportSectionUnavailable(err) {
			b.SkippedSections = append(b.SkippedSections, section)
			return nil
		}
		return fmt.Errorf("%s: %w", section, err)
	}

	var err error
	if b.NetworkProfiles, err = listAllResourcesPaged(ctx, c, aiplex.NetworkProfiles); err != nil {
		if herr := handleErr("network_profiles", err); herr != nil {
			return b, herr
		}
	}
	if b.OAuthProfiles, err = c.ListOAuthProfiles(ctx); err != nil {
		if herr := handleErr("oauth_profiles", err); herr != nil {
			return b, herr
		}
	}
	if b.ModelSurfaces, err = listAllResourcesPaged(ctx, c, aiplex.ModelSurfaces); err != nil {
		if herr := handleErr("model_surfaces", err); herr != nil {
			return b, herr
		}
	}
	if b.ToolConnections, err = listAllResourcesPaged(ctx, c, aiplex.ToolConnections); err != nil {
		if herr := handleErr("tool_connections", err); herr != nil {
			return b, herr
		}
	}
	if b.AgentConnections, err = listAllResourcesPaged(ctx, c, aiplex.AgentConnections); err != nil {
		if herr := handleErr("agent_connections", err); herr != nil {
			return b, herr
		}
	}
	if b.ClientDestinations, err = listAllResourcesPaged(ctx, c, aiplex.ClientDestinations); err != nil {
		if herr := handleErr("client_destinations", err); herr != nil {
			return b, herr
		}
	}
	if b.AgentBindings, err = listAllResourcesPaged(ctx, c, aiplex.AgentBindings); err != nil {
		if herr := handleErr("agent_bindings", err); herr != nil {
			return b, herr
		}
	}
	if b.ClientRegistrations, err = c.ListClientRegistrations(ctx); err != nil {
		if herr := handleErr("client_registrations", err); herr != nil {
			return b, herr
		}
	}
	if f.includeDeployment {
		if b.DeploymentIntents, err = listAllResourcesPaged(ctx, c, aiplex.DeploymentIntents); err != nil {
			if herr := handleErr("deployment_intents", err); herr != nil {
				return b, herr
			}
		}
	}
	if err := collectPolicyAndUsageBundle(ctx, c, &b, handleErr); err != nil {
		return b, err
	}
	sortTenantConfigBundle(&b)
	return b, nil
}

func collectPolicyAndUsageBundle(ctx context.Context, c *aiplex.Client, b *tenantConfigBundle, handleErr func(string, error) error) error {
	var err error
	if b.AccessPoints, err = listAllAccessPointsPaged(ctx, c); err != nil {
		if herr := handleErr("access_points", err); herr != nil {
			return herr
		}
	}
	if b.Budgets, err = listAllBudgetsPaged(ctx, c); err != nil {
		if herr := handleErr("budgets", err); herr != nil {
			return herr
		}
	}
	if b.ModelPrices, err = c.ListModelPrices(ctx); err != nil {
		if herr := handleErr("model_prices", err); herr != nil {
			return herr
		}
	}
	if b.ContractDiscounts, err = c.ListContractDiscounts(ctx); err != nil {
		if herr := handleErr("contract_discounts", err); herr != nil {
			return herr
		}
	}
	if b.LicensedSeats, err = c.ListLicensedSeats(ctx, nil); err != nil {
		if herr := handleErr("licensed_seats", err); herr != nil {
			return herr
		}
	}
	if b.AccessPolicies, err = c.ListPolicies(ctx); err != nil {
		if herr := handleErr("access_policies", err); herr != nil {
			return herr
		}
	}
	if b.HookPolicies, err = c.ListHookPolicies(ctx); err != nil {
		if herr := handleErr("hook_policies", err); herr != nil {
			return herr
		}
	}
	if b.AlertWebhooks, err = c.ListAlertWebhooks(ctx); err != nil {
		if herr := handleErr("alert_webhooks", err); herr != nil {
			return herr
		}
	}
	if b.RoleBindings, err = c.ListRoleBindings(ctx, ""); err != nil {
		if herr := handleErr("role_bindings", err); herr != nil {
			return herr
		}
	}
	return nil
}

func isExportSectionUnavailable(err error) bool {
	var apiErr *aiplex.Error
	return errors.As(err, &apiErr) && (apiErr.StatusCode == 404 || apiErr.StatusCode == 501)
}

func listAllResourcesPaged(ctx context.Context, c *aiplex.Client, kind aiplex.ResourceKind) ([]resources.Record, error) {
	var out []resources.Record
	cursor := ""
	for page := 0; page < maxExportPages; page++ {
		p, err := c.ListResourcesPage(ctx, kind, aiplex.ResourcePageOptions{Limit: exportPageSize, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		out = append(out, p.Records...)
		if p.NextCursor == "" {
			return out, nil
		}
		if p.NextCursor == cursor {
			return nil, fmt.Errorf("pagination cursor did not advance for %s", kind)
		}
		cursor = p.NextCursor
	}
	return nil, fmt.Errorf("%s exceeded maximum export pages (%d)", kind, maxExportPages)
}

func listAllAccessPointsPaged(ctx context.Context, c *aiplex.Client) ([]aiplex.AccessPointRecord, error) {
	var out []aiplex.AccessPointRecord
	cursor := ""
	for page := 0; page < maxExportPages; page++ {
		p, err := c.ListAccessPointsPage(ctx, aiplex.ResourcePageOptions{Limit: exportPageSize, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		out = append(out, p.Records...)
		if p.NextCursor == "" {
			return out, nil
		}
		if p.NextCursor == cursor {
			return nil, fmt.Errorf("pagination cursor did not advance for access points")
		}
		cursor = p.NextCursor
	}
	return nil, fmt.Errorf("access points exceeded maximum export pages (%d)", maxExportPages)
}

func listAllBudgetsPaged(ctx context.Context, c *aiplex.Client) ([]aiplex.BudgetRecord, error) {
	var out []aiplex.BudgetRecord
	cursor := ""
	for page := 0; page < maxExportPages; page++ {
		p, err := c.ListBudgetsPage(ctx, aiplex.ResourcePageOptions{Limit: exportPageSize, Cursor: cursor})
		if err != nil {
			return nil, err
		}
		out = append(out, p.Records...)
		if p.NextCursor == "" {
			return out, nil
		}
		if p.NextCursor == cursor {
			return nil, fmt.Errorf("pagination cursor did not advance for budgets")
		}
		cursor = p.NextCursor
	}
	return nil, fmt.Errorf("budgets exceeded maximum export pages (%d)", maxExportPages)
}

func sortTenantConfigBundle(b *tenantConfigBundle) {
	slices.Sort(b.SkippedSections)
	sortResourceSlice := func(s []resources.Record) {
		slices.SortFunc(s, func(a, b resources.Record) int { return strings.Compare(a.ID, b.ID) })
	}
	sortResourceSlice(b.NetworkProfiles)
	sortResourceSlice(b.ModelSurfaces)
	sortResourceSlice(b.ToolConnections)
	sortResourceSlice(b.AgentConnections)
	sortResourceSlice(b.ClientDestinations)
	sortResourceSlice(b.AgentBindings)
	sortResourceSlice(b.DeploymentIntents)
	slices.SortFunc(b.OAuthProfiles, func(a, b aiplex.OAuthProfileRecord) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(b.ClientRegistrations, func(a, b aiplex.ClientRegistrationRecord) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(b.AccessPoints, func(a, b aiplex.AccessPointRecord) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(b.Budgets, func(a, b aiplex.BudgetRecord) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(b.ModelPrices, func(a, b aiplex.ModelPriceResource) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(b.ContractDiscounts, func(a, b aiplex.ContractDiscountRecord) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(b.LicensedSeats, func(a, b aiplex.LicensedSeatRecord) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(b.AccessPolicies, func(a, b aiplex.AccessPolicyResource) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(b.HookPolicies, func(a, b aiplex.HookPolicyResource) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(b.AlertWebhooks, func(a, b aiplex.AlertWebhookRecord) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(b.RoleBindings, func(a, b aiplex.RoleBinding) int { return strings.Compare(a.ID, b.ID) })
}

var forbiddenExportSecretKeys = map[string]struct{}{
	"client_secret":  {},
	"api_key":        {},
	"access_token":   {},
	"refresh_token":  {},
	"id_token":       {},
	"private_key":    {},
	"pkce_verifier":  {},
	"code_verifier":  {},
	"webhook_secret": {},
	"signing_secret": {},
	"password":       {},
	"bearer_token":   {},
}

func assertNoExportSecrets(raw []byte) error {
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return fmt.Errorf("validate export JSON: %w", err)
	}
	return walkNoExportSecrets(parsed, "")
}

func walkNoExportSecrets(v any, path string) error {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			lk := strings.ToLower(k)
			nextPath := k
			if path != "" {
				nextPath = path + "." + k
			}
			if _, banned := forbiddenExportSecretKeys[lk]; banned {
				if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
					return fmt.Errorf("raw secret field %q must never appear in an export bundle", nextPath)
				}
			}
			if err := walkNoExportSecrets(val, nextPath); err != nil {
				return err
			}
		}
	case []any:
		for i, item := range x {
			if err := walkNoExportSecrets(item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

type bundleImportFlags struct {
	file       string
	dryRun     bool
	onConflict string
	yes        bool
}

type importItemResult struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Action string `json:"action"` // created, updated, unchanged, skipped, conflict, failed
	Detail string `json:"detail,omitempty"`
}

type importReport struct {
	Schema     string             `json:"schema"`
	DryRun     bool               `json:"dry_run"`
	OnConflict string             `json:"on_conflict"`
	Created    int                `json:"created"`
	Updated    int                `json:"updated"`
	Unchanged  int                `json:"unchanged"`
	Skipped    int                `json:"skipped"`
	Failed     int                `json:"failed"`
	Items      []importItemResult `json:"items"`
}

func importCmd() *cobra.Command {
	var f bundleImportFlags
	cmd := &cobra.Command{
		Use:   "import -f <bundle.json>",
		Short: "Import a declarative tenant configuration bundle in dependency order",
		Long: `Restore a tenant configuration bundle produced by "aiplex export" (JSON or
YAML) into the active tenant in topological dependency order:
  1. network_profiles, oauth_profiles
  2. model_surfaces, tool_connections, agent_connections, client_destinations,
     agent_bindings, client_registrations, deployment_intents
  3. access_points
  4. budgets, model_prices, contract_discounts, licensed_seats
  5. access_policies, hook_policies, alert_webhooks, role_bindings

Every write uses If-Match optimistic concurrency against the target tenant's
current revision. Identical existing resources are reported unchanged. Existing
resources that differ are handled according to --on-conflict (fail, skip, or
update).`,
		Example: `  aiplex import -f ./tenant-snapshot.json --dry-run
  aiplex import -f ./tenant-snapshot.json
  aiplex import -f ./tenant-snapshot.yaml --on-conflict update --yes`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runImport(cmd, f)
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&f.file, "file", "f", "", "Export bundle file (JSON or YAML, or '-' for stdin)")
	fl.BoolVar(&f.dryRun, "dry-run", false, "Plan changes without writing to the API")
	fl.StringVar(&f.onConflict, "on-conflict", "fail", "How to handle existing differing resources: fail, skip, or update")
	addYesFlag(cmd, &f.yes)
	return cmd
}

func runImport(cmd *cobra.Command, f bundleImportFlags) error {
	if strings.TrimSpace(f.file) == "" {
		return usageError("missing -f <bundle.json>", "Example: aiplex import -f ./tenant-snapshot.json --dry-run")
	}
	conflictMode := strings.ToLower(strings.TrimSpace(f.onConflict))
	switch conflictMode {
	case "fail", "skip", "update":
	default:
		return usageError(fmt.Sprintf("--on-conflict must be fail, skip, or update (got %q)", f.onConflict))
	}
	raw, err := spReadSpecMax(f.file, cmd.InOrStdin(), maxImportBytes)
	if err != nil {
		return usageError("read import bundle: " + err.Error())
	}
	if err := assertNoExportSecrets(raw); err != nil {
		return usageError("import bundle rejected: " + err.Error())
	}
	var bundle tenantConfigBundle
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&bundle); err != nil {
		return usageError("invalid import bundle: " + err.Error())
	}
	if bundle.Schema != exportBundleSchemaV2 && bundle.Schema != exportBundleSchemaV1 {
		return usageError(fmt.Sprintf("unsupported export bundle schema %q (expected %q)", bundle.Schema, exportBundleSchemaV2))
	}
	if conflictMode == "update" && !f.dryRun {
		if err := confirm(cmd, f.yes, "Import bundle and update any differing existing resources in the active tenant?"); err != nil {
			return err
		}
	}

	report := executeImportBundle(cmd.Context(), newClient(), bundle, f.dryRun, conflictMode)
	if spStructured(cmd, report) {
		if report.Failed > 0 {
			return fmt.Errorf("%d resource(s) failed during import", report.Failed)
		}
		return nil
	}
	printImportReport(cmd, report)
	if report.Failed > 0 {
		return fmt.Errorf("%d resource(s) failed during import", report.Failed)
	}
	return nil
}

type importRunner struct {
	ctx        context.Context
	client     *aiplex.Client
	dryRun     bool
	onConflict string
	report     importReport
}

func (r *importRunner) record(kind, id, action, detail string) {
	r.report.Items = append(r.report.Items, importItemResult{Kind: kind, ID: id, Action: action, Detail: detail})
	switch action {
	case "created":
		r.report.Created++
	case "updated":
		r.report.Updated++
	case "unchanged":
		r.report.Unchanged++
	case "skipped":
		r.report.Skipped++
	default:
		r.report.Failed++
	}
}

func (r *importRunner) applyOne(kind, id string, desired any, get func() (any, uint64, error), put func(rev uint64) error) {
	existing, rev, err := get()
	switch {
	case spIsNotFound(err):
		if r.dryRun {
			r.record(kind, id, "created", "would create")
			return
		}
		if perr := put(0); perr != nil {
			r.record(kind, id, "failed", perr.Error())
			return
		}
		r.record(kind, id, "created", "")
	case err != nil:
		r.record(kind, id, "failed", "read existing: "+err.Error())
	default:
		same, cmpErr := canonicalJSONEqual(existing, desired)
		if cmpErr != nil {
			r.record(kind, id, "failed", cmpErr.Error())
			return
		}
		if same {
			r.record(kind, id, "unchanged", "")
			return
		}
		switch r.onConflict {
		case "skip":
			r.record(kind, id, "skipped", "exists and differs")
		case "fail":
			r.record(kind, id, "conflict", fmt.Sprintf("already exists at revision %d with different spec (use --on-conflict skip or update)", rev))
		case "update":
			if r.dryRun {
				r.record(kind, id, "updated", fmt.Sprintf("would update revision %d", rev))
				return
			}
			if perr := put(rev); perr != nil {
				r.record(kind, id, "failed", perr.Error())
				return
			}
			r.record(kind, id, "updated", "")
		}
	}
}

func (r *importRunner) applyResources(kind aiplex.ResourceKind, recs []resources.Record) {
	for _, rec := range recs {
		rec := rec
		r.applyOne(string(kind), rec.ID, rec.Spec,
			func() (any, uint64, error) {
				cur, err := r.client.GetResource(r.ctx, kind, rec.ID)
				if err != nil {
					return nil, 0, err
				}
				return cur.Spec, cur.Revision, nil
			},
			func(rev uint64) error {
				_, err := r.client.PutResource(r.ctx, kind, rec.ID, rec.Spec, rev)
				return err
			},
		)
	}
}

func executeImportBundle(ctx context.Context, c *aiplex.Client, b tenantConfigBundle, dryRun bool, onConflict string) importReport {
	r := &importRunner{
		ctx:        ctx,
		client:     c,
		dryRun:     dryRun,
		onConflict: onConflict,
		report: importReport{
			Schema:     b.Schema,
			DryRun:     dryRun,
			OnConflict: onConflict,
			Items:      []importItemResult{},
		},
	}

	// 1. Network and OAuth profiles.
	r.applyResources(aiplex.NetworkProfiles, b.NetworkProfiles)
	for _, item := range b.OAuthProfiles {
		item := item
		if item.Spec.ID == "" {
			item.Spec.ID = item.ID
		}
		r.applyOne("oauth-profile", item.Spec.ID, item.Spec,
			func() (any, uint64, error) {
				cur, err := c.GetOAuthProfile(ctx, item.Spec.ID)
				if err != nil {
					return nil, 0, err
				}
				return cur.Spec, cur.Revision, nil
			},
			func(rev uint64) error {
				_, err := c.PutOAuthProfile(ctx, item.Spec, rev)
				return err
			},
		)
	}

	// 2. Surfaces, connections, destinations, bindings, clients, intents.
	r.applyResources(aiplex.ModelSurfaces, b.ModelSurfaces)
	r.applyResources(aiplex.ToolConnections, b.ToolConnections)
	r.applyResources(aiplex.AgentConnections, b.AgentConnections)
	r.applyResources(aiplex.ClientDestinations, b.ClientDestinations)
	r.applyResources(aiplex.AgentBindings, b.AgentBindings)
	for _, item := range b.ClientRegistrations {
		item := item
		var spec aiplex.ClientRegistration
		if err := json.Unmarshal(item.Spec, &spec); err != nil {
			r.record("client-registration", item.ID, "failed", "decode client registration: "+err.Error())
			continue
		}
		if spec.ID == "" {
			spec.ID = item.ID
		}
		r.applyOne("client-registration", spec.ID, spec,
			func() (any, uint64, error) {
				cur, err := c.GetClientRegistration(ctx, spec.ID)
				if err != nil {
					return nil, 0, err
				}
				var curSpec aiplex.ClientRegistration
				if err := json.Unmarshal(cur.Spec, &curSpec); err != nil {
					return nil, 0, err
				}
				return curSpec, cur.Revision, nil
			},
			func(rev uint64) error {
				_, err := c.PutClientRegistration(ctx, spec, rev)
				return err
			},
		)
	}
	r.applyResources(aiplex.DeploymentIntents, b.DeploymentIntents)

	// 3. Access points and 4-5. Budgets, FinOps, policies, webhooks, IAM.
	applyImportGovernance(r, b)
	return r.report
}

func applyImportGovernance(r *importRunner, b tenantConfigBundle) {
	ctx, c := r.ctx, r.client
	for _, item := range b.AccessPoints {
		item := item
		if item.Spec.ID == "" {
			item.Spec.ID = item.ID
		}
		r.applyOne("access-point", item.Spec.ID, item.Spec,
			func() (any, uint64, error) {
				cur, err := c.GetAccessPoint(ctx, item.Spec.ID)
				if err != nil {
					return nil, 0, err
				}
				return cur.Spec, cur.Revision, nil
			},
			func(rev uint64) error {
				_, err := c.PutAccessPoint(ctx, item.Spec, rev)
				return err
			},
		)
	}
	for _, item := range b.Budgets {
		item := item
		if item.Spec.ID == "" {
			item.Spec.ID = item.ID
		}
		r.applyOne("budget", item.Spec.ID, item.Spec,
			func() (any, uint64, error) {
				cur, err := c.GetBudget(ctx, item.Spec.ID)
				if err != nil {
					return nil, 0, err
				}
				return cur.Spec, cur.Revision, nil
			},
			func(rev uint64) error {
				_, err := c.PutBudget(ctx, item.Spec, rev)
				return err
			},
		)
	}
	for _, item := range b.ModelPrices {
		item := item
		if item.Price.ID == "" {
			item.Price.ID = item.ID
		}
		r.applyOne("model-price", item.Price.ID, item.Price,
			func() (any, uint64, error) {
				cur, err := c.GetModelPrice(ctx, item.Price.ID)
				if err != nil {
					return nil, 0, err
				}
				return cur.Price, cur.Revision, nil
			},
			func(rev uint64) error {
				_, err := c.PutModelPrice(ctx, item.Price, rev)
				return err
			},
		)
	}
	for _, item := range b.ContractDiscounts {
		item := item
		if item.Spec.ID == "" {
			item.Spec.ID = item.ID
		}
		r.applyOne("contract-discount", item.Spec.ID, item.Spec,
			func() (any, uint64, error) {
				cur, err := c.GetContractDiscount(ctx, item.Spec.ID)
				if err != nil {
					return nil, 0, err
				}
				return cur.Spec, cur.Revision, nil
			},
			func(rev uint64) error {
				_, err := c.PutContractDiscount(ctx, item.Spec, rev)
				return err
			},
		)
	}
	for _, item := range b.LicensedSeats {
		item := item
		r.applyOne("licensed-seat", item.ID, item.Spec,
			func() (any, uint64, error) {
				cur, err := c.GetLicensedSeat(ctx, item.ID)
				if err != nil {
					return nil, 0, err
				}
				return cur.Spec, cur.Revision, nil
			},
			func(rev uint64) error {
				_, err := c.PutLicensedSeat(ctx, item.ID, item.Spec, rev)
				return err
			},
		)
	}
	applyImportPoliciesAndIAM(r, b)
}

func applyImportPoliciesAndIAM(r *importRunner, b tenantConfigBundle) {
	ctx, c := r.ctx, r.client
	for _, item := range b.AccessPolicies {
		item := item
		if item.Policy.ID == "" {
			item.Policy.ID = item.ID
		}
		r.applyOne("access-policy", item.Policy.ID, item.Policy,
			func() (any, uint64, error) {
				cur, err := c.GetPolicy(ctx, item.Policy.ID)
				if err != nil {
					return nil, 0, err
				}
				return cur.Policy, cur.Revision, nil
			},
			func(rev uint64) error {
				_, err := c.PutPolicy(ctx, item.Policy, rev)
				return err
			},
		)
	}
	for _, item := range b.HookPolicies {
		item := item
		if item.Policy.ID == "" {
			item.Policy.ID = item.ID
		}
		r.applyOne("hook-policy", item.Policy.ID, item.Policy,
			func() (any, uint64, error) {
				cur, err := c.GetHookPolicy(ctx, item.Policy.ID)
				if err != nil {
					return nil, 0, err
				}
				return cur.Policy, cur.Revision, nil
			},
			func(rev uint64) error {
				_, err := c.PutHookPolicy(ctx, item.Policy, rev)
				return err
			},
		)
	}
	for _, item := range b.AlertWebhooks {
		item := item
		if item.Spec.ID == "" {
			item.Spec.ID = item.ID
		}
		r.applyOne("alert-webhook", item.Spec.ID, item.Spec,
			func() (any, uint64, error) {
				cur, err := c.GetAlertWebhook(ctx, item.Spec.ID)
				if err != nil {
					return nil, 0, err
				}
				return cur.Spec, cur.Revision, nil
			},
			func(rev uint64) error {
				_, err := c.PutAlertWebhook(ctx, item.Spec, rev)
				return err
			},
		)
	}
	for _, item := range b.RoleBindings {
		item := item
		desired := aiplex.RoleBindingInput{
			ID:          item.ID,
			Group:       item.Group,
			Role:        item.Role,
			Provider:    item.Provider,
			PoolID:      item.PoolID,
			Scopes:      item.Scopes,
			Description: item.Description,
		}
		r.applyOne("role-binding", item.ID, desired,
			func() (any, uint64, error) {
				cur, err := c.GetRoleBinding(ctx, item.ID)
				if err != nil {
					return nil, 0, err
				}
				curIn := aiplex.RoleBindingInput{
					ID:          cur.ID,
					Group:       cur.Group,
					Role:        cur.Role,
					Provider:    cur.Provider,
					PoolID:      cur.PoolID,
					Scopes:      cur.Scopes,
					Description: cur.Description,
				}
				var rev uint64
				if cur.Revision > 0 {
					rev = uint64(cur.Revision)
				}
				return curIn, rev, nil
			},
			func(rev uint64) error {
				if rev == 0 {
					_, err := c.CreateRoleBinding(ctx, desired)
					return err
				}
				_, err := c.UpdateRoleBinding(ctx, item.ID, desired, int64(rev))
				return err
			},
		)
	}
}

func canonicalJSONEqual(a, b any) (bool, error) {
	ab, err := canonicalJSON(a)
	if err != nil {
		return false, err
	}
	bb, err := canonicalJSON(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(ab, bb), nil
}

func canonicalJSON(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return nil, err
	}
	return json.Marshal(normalized)
}

func printImportReport(cmd *cobra.Command, r importReport) {
	out := cmd.OutOrStdout()
	t := newTable(keyCol("KIND"), col("ID"), col("ACTION"), col("DETAIL"))
	for _, item := range r.Items {
		t.add(item.Kind, item.ID, item.Action, item.Detail)
	}
	if len(r.Items) > 0 {
		t.render(out)
	}
	prefix := "Import complete"
	if r.DryRun {
		prefix = "Dry-run plan"
	}
	_, _ = fmt.Fprintf(out, "%s: created=%d updated=%d unchanged=%d skipped=%d failed=%d\n",
		prefix, r.Created, r.Updated, r.Unchanged, r.Skipped, r.Failed)
}
