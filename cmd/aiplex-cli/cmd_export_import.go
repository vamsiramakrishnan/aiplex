package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/exportbundle"
	"github.com/vamsiramakrishnan/aiplex/pkg/alerts"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/pagination"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const (
	exportBundleSchemaV2 = "aiplex.export/v2"
	exportBundleSchemaV1 = "aiplex.export/v1"
	maxExportPages       = 1000
	exportPageSize       = 500
	maxImportBytes       = 32 << 20
)

// tenantConfigBundle is what `aiplex export` writes and `aiplex import` reads.
// It is sorted and holds references to secrets instead of their values. A
// section that was exported is written even when it is empty. SkippedSections
// names what is not in the bundle, with the reason after a colon. Releases up to
// 2.2.0 refuse fields they do not know, so a new one needs a new schema version.
type tenantConfigBundle struct {
	Schema              string                            `json:"schema"`
	SkippedSections     []string                          `json:"skipped_sections,omitempty"`
	NetworkProfiles     []resources.Record                `json:"network_profiles,omitzero"`
	OAuthProfiles       []aiplex.OAuthProfileRecord       `json:"oauth_profiles,omitzero"`
	ModelSurfaces       []resources.Record                `json:"model_surfaces,omitzero"`
	ToolConnections     []resources.Record                `json:"tool_connections,omitzero"`
	AgentConnections    []resources.Record                `json:"agent_connections,omitzero"`
	ClientDestinations  []resources.Record                `json:"client_destinations,omitzero"`
	AgentBindings       []resources.Record                `json:"agent_bindings,omitzero"`
	AccessPoints        []aiplex.AccessPointRecord        `json:"access_points,omitzero"`
	ClientRegistrations []aiplex.ClientRegistrationRecord `json:"client_registrations,omitzero"`
	DeploymentIntents   []resources.Record                `json:"deployment_intents,omitzero"`
	Budgets             []resources.Record                `json:"budgets,omitzero"`
	ModelPrices         []aiplex.ModelPriceResource       `json:"model_prices,omitzero"`
	ContractDiscounts   []aiplex.ContractDiscountRecord   `json:"contract_discounts,omitzero"`
	LicensedSeats       []aiplex.LicensedSeatRecord       `json:"licensed_seats,omitzero"`
	AccessPolicies      []aiplex.AccessPolicyResource     `json:"access_policies,omitzero"`
	HookPolicies        []aiplex.HookPolicyResource       `json:"hook_policies,omitzero"`
	AlertWebhooks       []aiplex.AlertWebhookRecord       `json:"alert_webhooks,omitzero"`
	RoleBindings        []aiplex.RoleBinding              `json:"role_bindings,omitzero"`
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
		Short: "Export the configuration of a tenant as JSON or YAML",
		Long: `Write the configuration of the active tenant to a bundle that "aiplex import"
can restore. This needs the admin role.

A bundle is not a backup. It leaves out budget overrides and top-ups, people's
sign-ins, secret values, settings of the whole deployment, and all usage, quota
and audit records. It also leaves out alert webhooks whose URL can hold a
credential: those for Slack and PagerDuty, and those with a query string. The
command lists what is in the bundle and what is not on stderr, and the bundle
names what it leaves out in skipped_sections. To copy everything, use
"aiplex db migrate".

The command fails if any section cannot be read, so that a partial bundle is
never taken for a complete one. If the API's rate limit is reached, the command
says how long it waits and goes on.`,
		Example: `  aiplex export
  aiplex export --out ./tenant-snapshot.json
  aiplex export -o yaml --out ./tenant-snapshot.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runExport(cmd, f)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.outFile, "out", "", "Write the bundle to a file instead of stdout")
	fl.BoolVar(&f.includeDeployment, "include-deployment", false, "Also export deployment intents")
	fl.BoolVar(&f.skipUnavailable, "skip-unavailable", false, "Leave out sections whose module is switched off on this deployment")
	return cmd
}

func runExport(cmd *cobra.Command, f exportFlags) error {
	bundle, err := collectTenantConfigBundle(cmd.Context(), pacedClient(cmd), f)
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
	printBundleContent(cmd.ErrOrStderr(), &bundle)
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

// printBundleContent says what is in the bundle and what is not. It goes to
// stderr, because stdout can be the bundle.
func printBundleContent(w io.Writer, b *tenantConfigBundle) {
	_, _ = fmt.Fprintln(w, "In the bundle:")
	for _, s := range b.sections() {
		if s.present() {
			_, _ = fmt.Fprintf(w, "  %s: %d\n", s.name, len(s.items()))
		}
	}
	printNotInBundle(w, b.SkippedSections)
}

func printNotInBundle(w io.Writer, skipped []string) {
	_, _ = fmt.Fprintln(w, "Not in the bundle:")
	for _, s := range skipped {
		_, _ = fmt.Fprintln(w, "  "+s)
	}
}

func collectTenantConfigBundle(ctx context.Context, c *aiplex.Client, f exportFlags) (tenantConfigBundle, error) {
	b := tenantConfigBundle{Schema: exportBundleSchemaV2}
	for _, s := range b.sections() {
		if s.name == "deployment_intents" && !f.includeDeployment {
			b.SkippedSections = append(b.SkippedSections, s.name+": exported with --include-deployment")
			continue
		}
		if err := s.collect(ctx, c); err != nil {
			reason, ok := absentSection(err, f.skipUnavailable)
			if !ok {
				return b, fmt.Errorf("%s: %w", s.name, err)
			}
			b.SkippedSections = append(b.SkippedSections, s.name+reason)
		}
	}
	b.AlertWebhooks = slices.DeleteFunc(b.AlertWebhooks, func(w aiplex.AlertWebhookRecord) bool {
		if !urlHoldsCredential(w.Spec) {
			return false
		}
		b.SkippedSections = append(b.SkippedSections, fmt.Sprintf("alert_webhooks/%s: its URL can hold a credential. Create it again with: aiplex alerts apply %[1]s -f <file>", w.ID))
		return true
	})
	for _, o := range exportbundle.Omissions {
		b.SkippedSections = append(b.SkippedSections, o.String())
	}
	slices.Sort(b.SkippedSections)
	return b, nil
}

// urlHoldsCredential tells whether the URL can let whoever reads it send to the
// receiver. Slack and PagerDuty have a key in the path. Others can have one in
// the query string.
func urlHoldsCredential(w aiplex.AlertWebhookSpec) bool {
	return w.Format == alerts.FormatSlack || w.Format == alerts.FormatPagerDuty || strings.Contains(w.URL, "?")
}

// bundleSection is one list of the bundle. Export and import both use it.
type bundleSection struct {
	name    string
	kind    aiplex.ResourceKind // names an entry in the report of an import
	collect func(context.Context, *aiplex.Client) error
	present func() bool
	items   func() []bundleItem
}

// bundleItem is one entry of a section in the form that import needs.
type bundleItem struct {
	id       string
	revision uint64
	spec     any // what is compared
	refs     []reference
	put      func(ctx context.Context, c *aiplex.Client, revision uint64) error
	err      error // why this release cannot use the entry
}

// reference names something that the API looks up when it saves an entry. A
// destination_ref can mean any of several kinds.
type reference struct {
	id    string
	kinds []aiplex.ResourceKind
}

func (r reference) String() string {
	kinds := make([]string, len(r.kinds))
	for i, kind := range r.kinds {
		kinds[i] = string(kind)
	}
	return fmt.Sprintf("%s %q", strings.Join(kinds, " or "), r.id)
}

func newItem[S, R any](id string, revision uint64, spec S, put func(*aiplex.Client, context.Context, S, uint64) (R, error)) bundleItem {
	item := bundleItem{id: id, revision: revision, spec: spec, put: func(ctx context.Context, c *aiplex.Client, expected uint64) error {
		_, err := put(c, ctx, spec, expected)
		return err
	}}
	if id == "" {
		item.err = errors.New("it has no id")
	}
	return item
}

// refersTo adds a reference. An empty one is an optional field that is not set.
func (item *bundleItem) refersTo(id string, kinds ...aiplex.ResourceKind) {
	if id != "" {
		item.refs = append(item.refs, reference{id, kinds})
	}
}

func section[T any](name string, kind aiplex.ResourceKind, into *[]T, list func(*aiplex.Client, context.Context) ([]T, error), item func(T) bundleItem) bundleSection {
	return bundleSection{
		name: name,
		kind: kind,
		collect: func(ctx context.Context, c *aiplex.Client) error {
			found, err := list(c, ctx)
			if err != nil {
				return err
			}
			type row struct {
				id    string
				entry T
			}
			rows := make([]row, len(found))
			for i, entry := range found {
				rows[i] = row{item(entry).id, entry}
			}
			slices.SortFunc(rows, func(a, b row) int { return strings.Compare(a.id, b.id) })
			// An exported section is written even when it is empty.
			*into = make([]T, len(rows))
			for i, r := range rows {
				(*into)[i] = r.entry
			}
			return nil
		},
		present: func() bool { return *into != nil },
		items: func() []bundleItem {
			items := make([]bundleItem, len(*into))
			for i, entry := range *into {
				items[i] = item(entry)
			}
			return items
		},
	}
}

const (
	clientRegistrations aiplex.ResourceKind = clientplex.Kind
	licensedSeats       aiplex.ResourceKind = usageledger.KindLicensedSeat
)

// sections is the table that export and import go by, in the order of the bundle.
// An import saves entries in this order if none waits for another. The API checks
// a client registration against the models of its access point, so the access
// points come first.
func (b *tenantConfigBundle) sections() []bundleSection {
	records := func(kind aiplex.ResourceKind) func(*aiplex.Client, context.Context) ([]resources.Record, error) {
		return allPages(func(c *aiplex.Client, ctx context.Context, page aiplex.ResourcePageOptions) (*resources.Page, error) {
			return c.ListResourcesPage(ctx, kind, page)
		})
	}
	stored := func(name string, into *[]resources.Record, kind aiplex.ResourceKind) bundleSection {
		return section(name, kind, into, records(kind), func(r resources.Record) bundleItem { return storedItem(kind, r) })
	}
	return []bundleSection{
		stored("network_profiles", &b.NetworkProfiles, aiplex.NetworkProfiles),
		section("oauth_profiles", "oauth-profile", &b.OAuthProfiles, (*aiplex.Client).ListOAuthProfiles, func(r aiplex.OAuthProfileRecord) bundleItem {
			r.Spec.ID = cmp.Or(r.Spec.ID, r.ID)
			return newItem(r.Spec.ID, r.Revision, r.Spec, (*aiplex.Client).PutOAuthProfile)
		}),
		stored("model_surfaces", &b.ModelSurfaces, aiplex.ModelSurfaces),
		stored("tool_connections", &b.ToolConnections, aiplex.ToolConnections),
		stored("agent_connections", &b.AgentConnections, aiplex.AgentConnections),
		stored("client_destinations", &b.ClientDestinations, aiplex.ClientDestinations),
		stored("agent_bindings", &b.AgentBindings, aiplex.AgentBindings),
		section("access_points", aiplex.AccessPoints, &b.AccessPoints, allPages((*aiplex.Client).ListAccessPointsPage), accessPointItem),
		section("client_registrations", clientRegistrations, &b.ClientRegistrations, (*aiplex.Client).ListClientRegistrations, registrationItem),
		stored("deployment_intents", &b.DeploymentIntents, aiplex.DeploymentIntents),
		section("budgets", aiplex.Budgets, &b.Budgets, records(aiplex.Budgets), budgetItem),
		section("model_prices", "model-price", &b.ModelPrices, (*aiplex.Client).ListModelPrices, func(r aiplex.ModelPriceResource) bundleItem {
			r.Price.ID = cmp.Or(r.Price.ID, r.ID)
			return newItem(r.Price.ID, r.Revision, r.Price, (*aiplex.Client).PutModelPrice)
		}),
		section("contract_discounts", "contract-discount", &b.ContractDiscounts, (*aiplex.Client).ListContractDiscounts, func(r aiplex.ContractDiscountRecord) bundleItem {
			r.Spec.ID = cmp.Or(r.Spec.ID, r.ID)
			return newItem(r.Spec.ID, r.Revision, r.Spec, (*aiplex.Client).PutContractDiscount)
		}),
		section("licensed_seats", licensedSeats, &b.LicensedSeats, func(c *aiplex.Client, ctx context.Context) ([]aiplex.LicensedSeatRecord, error) {
			return c.ListLicensedSeats(ctx, nil)
		}, func(r aiplex.LicensedSeatRecord) bundleItem {
			// The API derives the ID of a seat from its principal.
			id := usageledger.SeatResourceID(r.Spec.PrincipalID)
			return newItem(id, r.Revision, r.Spec, func(c *aiplex.Client, ctx context.Context, seat aiplex.LicensedSeat, revision uint64) (*aiplex.LicensedSeatRecord, error) {
				return c.PutLicensedSeat(ctx, id, seat, revision)
			})
		}),
		section("access_policies", "access-policy", &b.AccessPolicies, (*aiplex.Client).ListPolicies, func(r aiplex.AccessPolicyResource) bundleItem {
			r.Policy.ID = cmp.Or(r.Policy.ID, r.ID)
			return newItem(r.Policy.ID, r.Revision, r.Policy, (*aiplex.Client).PutPolicy)
		}),
		section("hook_policies", "hook-policy", &b.HookPolicies, (*aiplex.Client).ListHookPolicies, func(r aiplex.HookPolicyResource) bundleItem {
			r.Policy.ID = cmp.Or(r.Policy.ID, r.ID)
			return newItem(r.Policy.ID, r.Revision, r.Policy, (*aiplex.Client).PutHookPolicy)
		}),
		section("alert_webhooks", "alert-webhook", &b.AlertWebhooks, (*aiplex.Client).ListAlertWebhooks, func(r aiplex.AlertWebhookRecord) bundleItem {
			r.Spec.ID = cmp.Or(r.Spec.ID, r.ID)
			return newItem(r.Spec.ID, r.Revision, r.Spec, (*aiplex.Client).PutAlertWebhook)
		}),
		section("role_bindings", "role-binding", &b.RoleBindings, func(c *aiplex.Client, ctx context.Context) ([]aiplex.RoleBinding, error) {
			return c.ListRoleBindings(ctx, "")
		}, roleBindingItem),
	}
}

// storedItem saves the specification as it is, with fields that this release
// does not know. A reference has the same name in all of these kinds.
func storedItem(kind aiplex.ResourceKind, r resources.Record) bundleItem {
	var refs struct {
		NetworkProfile     string `json:"network_profile_ref"`
		ClientRegistration string `json:"client_registration_ref"`
		AgentBinding       string `json:"governance_binding_ref"`
	}
	if err := json.Unmarshal(r.Spec, &refs); err != nil {
		return bundleItem{id: r.ID, err: fmt.Errorf("decode spec: %w", err)}
	}
	item := newItem(r.ID, r.Revision, r.Spec, func(c *aiplex.Client, ctx context.Context, spec json.RawMessage, revision uint64) (*resources.Record, error) {
		return c.PutResource(ctx, kind, r.ID, spec, revision)
	})
	item.refersTo(refs.NetworkProfile, aiplex.NetworkProfiles)
	item.refersTo(refs.ClientRegistration, clientRegistrations)
	item.refersTo(refs.AgentBinding, aiplex.AgentBindings)
	return item
}

func registrationItem(r aiplex.ClientRegistrationRecord) bundleItem {
	var spec aiplex.ClientRegistration
	if err := json.Unmarshal(r.Spec, &spec); err != nil {
		return bundleItem{id: r.ID, err: fmt.Errorf("decode spec: %w", err)}
	}
	spec.ID = cmp.Or(spec.ID, r.ID)
	item := newItem(spec.ID, r.Revision, spec, (*aiplex.Client).PutClientRegistration)
	item.refersTo(spec.NetworkProfileRef, aiplex.NetworkProfiles)
	item.refersTo(spec.DestinationRef, aiplex.ModelSurfaces, aiplex.ClientDestinations, aiplex.AccessPoints)
	return item
}

func accessPointItem(r aiplex.AccessPointRecord) bundleItem {
	r.Spec.ID = cmp.Or(r.Spec.ID, r.ID)
	item := newItem(r.Spec.ID, r.Revision, r.Spec, (*aiplex.Client).PutAccessPoint)
	for _, model := range r.Spec.Models {
		for _, backend := range model.AllBackends() {
			item.refersTo(backend.SurfaceRef, aiplex.ModelSurfaces)
		}
	}
	for _, tool := range r.Spec.Tools {
		item.refersTo(tool.ConnectionRef, aiplex.ToolConnections)
	}
	for _, agent := range r.Spec.Agents {
		item.refersTo(agent.ConnectionRef, aiplex.AgentConnections)
	}
	for _, id := range r.Spec.Subjects.ClientRegistrations {
		item.refersTo(id, clientRegistrations)
	}
	return item
}

func budgetItem(r resources.Record) bundleItem {
	budget, err := typedBudget(&r)
	if err != nil {
		return bundleItem{id: r.ID, err: fmt.Errorf("this release cannot read it in full: %w", err)}
	}
	spec := budget.Spec.Stored()
	spec.ID = cmp.Or(spec.ID, r.ID)
	item := newItem(spec.ID, r.Revision, spec, (*aiplex.Client).PutBudget)
	item.refersTo(spec.Parent, aiplex.Budgets)
	for _, id := range spec.Members.ClientRegistrations {
		item.refersTo(id, clientRegistrations)
	}
	for _, id := range spec.Members.AccessPoints {
		item.refersTo(id, aiplex.AccessPoints)
	}
	return item
}

func roleBindingItem(r aiplex.RoleBinding) bundleItem {
	in := aiplex.RoleBindingInput{ID: r.ID, Group: r.Group, Role: r.Role, Provider: r.Provider, PoolID: r.PoolID, Scopes: r.Scopes, Description: r.Description}
	// The API sorts the scopes of a binding that it saves. Those that a server
	// reads from a file when it starts keep their order.
	if sorted, err := auth.NormalizeScopes(r.Scopes); err == nil && r.Scopes != nil {
		in.Scopes = sorted
	}
	return newItem(r.ID, uint64(r.Revision), in, func(c *aiplex.Client, ctx context.Context, in aiplex.RoleBindingInput, revision uint64) (*aiplex.RoleBinding, error) {
		if revision == 0 {
			return c.CreateRoleBinding(ctx, in)
		}
		return c.UpdateRoleBinding(ctx, in.ID, in, int64(revision))
	})
}

// absentSection tells a section that this tenant does not have from one that
// could not be read.
func absentSection(err error, skipUnavailable bool) (reason string, ok bool) {
	var apiErr *aiplex.Error
	if !errors.As(err, &apiErr) {
		return "", false
	}
	if apiErr.Code == "DEPLOYMENT_SCOPE_REQUIRED" {
		return ": applies to every tenant. Only an administrator of the home tenant can export it", true
	}
	return "", skipUnavailable && (apiErr.StatusCode == 404 || apiErr.StatusCode == 501)
}

// allPages reads a paged list to its end.
func allPages[T any](list func(*aiplex.Client, context.Context, aiplex.ResourcePageOptions) (*pagination.Page[T], error)) func(*aiplex.Client, context.Context) ([]T, error) {
	return func(c *aiplex.Client, ctx context.Context) ([]T, error) {
		var all []T
		limits := pagination.Limits{PageSize: exportPageSize, MaxPages: maxExportPages, MaxRecords: maxExportPages * exportPageSize, MaxScanned: maxExportPages * exportPageSize}
		result, err := pagination.Walk(ctx, "", limits, func(ctx context.Context, cursor string, size int) (pagination.Page[T], error) {
			page, err := list(c, ctx, aiplex.ResourcePageOptions{Limit: size, Cursor: cursor})
			if err != nil {
				return pagination.Page[T]{}, err
			}
			return *page, nil
		}, func(_ context.Context, records []T) error {
			all = append(all, records...)
			return nil
		})
		if err == nil && !result.Complete {
			err = fmt.Errorf("more than %d entries", result.Records)
		}
		return all, err
	}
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

func (r *importReport) add(item importItemResult) {
	r.Items = append(r.Items, item)
	switch item.Action {
	case "created":
		r.Created++
	case "updated":
		r.Updated++
	case "unchanged":
		r.Unchanged++
	case "skipped":
		r.Skipped++
	default:
		r.Failed++
	}
}

func importCmd() *cobra.Command {
	var f bundleImportFlags
	cmd := &cobra.Command{
		Use:   "import -f <bundle.json>",
		Short: "Import a configuration bundle into a tenant",
		Long: `Save the resources of a bundle written by "aiplex export" (JSON or YAML) in the
active tenant.

The command first reads what the tenant holds, and does not write a resource
that is already equal. --on-conflict decides what happens to one that differs.
If a run ends early, run it again: it goes on with what is missing. A write is
refused if someone else changed the resource in the meantime. If the API's rate
limit is reached, the command says how long it waits and goes on.

A resource is saved after those that it refers to. An access point can be there
before the budgets and policies that limit it, so import into a tenant that does
not serve calls yet. An access point and a client registration can refer to each
other. Then the access point is first saved so that it admits nobody, and
completed after the registration.

--dry-run writes nothing. It says what the command would do, and which
references are neither in the bundle nor in the tenant. The command lists on
stderr what the bundle does not hold.`,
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
	bundle, err := decodeImportBundle(raw)
	if err != nil {
		return usageError("invalid import bundle: " + err.Error())
	}
	printNotInBundle(cmd.ErrOrStderr(), bundle.notHeld())
	if conflictMode == "update" && !f.dryRun {
		if err := confirm(cmd, f.yes, "Import bundle and update any differing existing resources in the active tenant?"); err != nil {
			return err
		}
	}

	report := executeImportBundle(cmd.Context(), pacedClient(cmd), bundle, f.dryRun, conflictMode)
	if !spStructured(cmd, report) {
		printImportReport(cmd, report)
	}
	if report.Failed > 0 {
		return fmt.Errorf("%d resource(s) failed during import", report.Failed)
	}
	return nil
}

// decodeImportBundle reads a bundle of any release. It refuses unknown fields.
func decodeImportBundle(raw []byte) (tenantConfigBundle, error) {
	strict := func(into any) error {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		return dec.Decode(into)
	}
	var b tenantConfigBundle
	var head struct {
		Schema string `json:"schema"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return b, err
	}
	switch head.Schema {
	case exportBundleSchemaV2:
		return b, strict(&b)
	case exportBundleSchemaV1:
		// 2.1.0 stored whole API answers, and only this one is not a list.
		var v1 struct {
			tenantConfigBundle
			AlertWebhooks struct {
				Webhooks []aiplex.AlertWebhookRecord `json:"webhooks"`
			} `json:"alert_webhooks"`
		}
		err := strict(&v1)
		b = v1.tenantConfigBundle
		b.AlertWebhooks = v1.AlertWebhooks.Webhooks
		return b, err
	}
	return b, fmt.Errorf("unsupported schema %q (expected %q)", head.Schema, exportBundleSchemaV2)
}

// notHeld lists what this import does not restore. Bundles of releases up to
// 2.2.0 leave the same kinds out without naming them, and also deployment intents
// if the export did not ask for them. Exports up to 2.1.0 passed over every
// section that they did not know or could not read.
func (b *tenantConfigBundle) notHeld() []string {
	out := slices.Clone(b.SkippedSections)
	if b.Schema == exportBundleSchemaV1 {
		for _, s := range b.sections() {
			if !s.present() {
				out = append(out, s.name+": missing. Releases up to 2.1.0 pass over what they do not know or cannot read")
			}
		}
	}
	named := map[string]bool{}
	for _, s := range out {
		name, _, _ := strings.Cut(s, ":")
		named[name] = true
	}
	for _, o := range exportbundle.Omissions {
		if !named[o.Name] {
			out = append(out, o.String())
		}
	}
	if b.DeploymentIntents == nil && !named["deployment_intents"] {
		out = append(out, "deployment_intents: may be missing. 2.2.0 exports them only with --include-deployment and does not say so")
	}
	slices.Sort(out)
	return out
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
