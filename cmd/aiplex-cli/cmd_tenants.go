package main

import (
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func tenantsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "tenants",
		Aliases: []string{"tenant"},
		Short:   "Manage tenants in a single- or multi-tenant deployment",
		Example: "  aiplex tenants list\n  aiplex tenants create acme --display-name \"Acme\" --domain acme.example.com",
		Long: `Inspect, register, update, suspend, activate and remove tenants in the
deployment tenant directory (/api/v1/tenants).

Multi-tenant deployments derive every request's tenant strictly from verified
identity (explicit aiplex:tenant:<id> grants, configured workforce domains, or
federated agent/user bindings). Use 'aiplex org' to declare and render a full
multi-tenant AIPlex + Branchyard topology from one manifest.`,
	}
	cmd.AddCommand(
		tenantsCurrentCmd(),
		tenantsListCmd(),
		tenantsGetCmd(),
		tenantsCreateCmd(),
		tenantsSuspendCmd(tenants.StatusSuspended, "suspend", "Suspend a tenant (blocks new calls immediately)"),
		tenantsSuspendCmd(tenants.StatusActive, "activate", "Re-activate a suspended tenant"),
		tenantsDeleteCmd(),
	)
	return cmd
}

func tenantsCurrentCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "current",
		Short:   "Show the caller's verified tenant and tenancy posture",
		Example: "  aiplex tenants current",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := newClient().CurrentTenant(cmd.Context())
			if err != nil {
				return err
			}
			if printStructured(cmd, resp) {
				return nil
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Tenant:       %s\n", resp.Tenant.ID)
			fmt.Fprintf(out, "Status:       %s\n", resp.Tenant.Spec.Status)
			fmt.Fprintf(out, "Tenancy mode: %s\n", resp.TenancyMode)
			if resp.HomeTenant != "" {
				fmt.Fprintf(out, "Home tenant:  %s\n", resp.HomeTenant)
			}
			fmt.Fprintf(out, "Registered:   %v\n", resp.Tenant.Registered)
			return nil
		},
	}
}

func tenantsListCmd() *cobra.Command {
	var query string
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List registered tenants",
		Example: "  aiplex tenants list",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := newClient().ListTenants(cmd.Context(), query)
			if err != nil {
				return err
			}
			if printStructured(cmd, resp) {
				return nil
			}
			out := cmd.OutOrStdout()
			if len(resp.Tenants) == 0 {
				fmt.Fprintln(out, "No tenants registered. Create one with 'aiplex tenants create <id>' or 'aiplex org apply -f org.yaml'.")
				return nil
			}
			w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tDISPLAY NAME\tSTATUS\tISOLATION\tDOMAINS\tACCESS POINTS\tBUDGETS\tREV")
			for _, t := range resp.Tenants {
				domains := dash(strings.Join(t.Spec.AllowedDomains, ","))
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%d\t%d\t%d\n",
					t.ID, dash(t.Spec.DisplayName), dash(t.Spec.Status), dash(t.Spec.IsolationTier),
					domains, t.Counts.AccessPoints, t.Counts.Budgets, t.Revision)
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVarP(&query, "query", "q", "", "Filter tenants by ID, display name or description")
	return cmd
}

func tenantsGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <id>",
		Short:   "Inspect one tenant",
		Example: "  aiplex tenants get acme",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			view, err := newClient().GetTenant(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if printStructured(cmd, view) {
				return nil
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "ID:             %s\n", view.ID)
			fmt.Fprintf(out, "Display name:   %s\n", dash(view.Spec.DisplayName))
			fmt.Fprintf(out, "Status:         %s\n", dash(view.Spec.Status))
			fmt.Fprintf(out, "Isolation:      %s\n", dash(view.Spec.IsolationTier))
			fmt.Fprintf(out, "Revision:       %d\n", view.Revision)
			fmt.Fprintf(out, "Domains:        %s\n", dash(strings.Join(view.Spec.AllowedDomains, ", ")))
			fmt.Fprintf(out, "Default budget: %s\n", dash(view.Spec.DefaultBudgetUSD))
			fmt.Fprintf(out, "Access points:  %d  Budgets: %d  Model surfaces: %d  Tools: %d  Agents: %d\n",
				view.Counts.AccessPoints, view.Counts.Budgets, view.Counts.ModelSurfaces, view.Counts.ToolConnections, view.Counts.AgentConnections)
			return nil
		},
	}
}

func tenantsCreateCmd() *cobra.Command {
	var (
		displayName   string
		description   string
		isolation     string
		domains       []string
		defaultBudget string
		contactEmail  string
		revision      uint64
	)
	cmd := &cobra.Command{
		Use:     "create <id>",
		Short:   "Register or update a tenant",
		Example: "  aiplex tenants create acme --display-name \"Acme\" --domain acme.example.com",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			spec := aiplex.TenantSpec{
				ID:               args[0],
				DisplayName:      displayName,
				Description:      description,
				Status:           tenants.StatusActive,
				IsolationTier:    isolation,
				AllowedDomains:   domains,
				DefaultBudgetUSD: defaultBudget,
				ContactEmail:     contactEmail,
			}
			if err := spec.Validate(); err != nil {
				return usageError(err.Error())
			}
			view, err := newClient().PutTenant(cmd.Context(), spec, revision)
			if err != nil {
				return err
			}
			if printStructured(cmd, view) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Saved tenant %s (status=%s, revision=%d)\n", view.ID, view.Spec.Status, view.Revision)
			return nil
		},
	}
	cmd.Flags().StringVar(&displayName, "display-name", "", "Human-readable tenant name")
	cmd.Flags().StringVar(&description, "description", "", "Short description of the tenant")
	cmd.Flags().StringVar(&isolation, "isolation", tenants.IsolationShared, "Isolation tier: shared, dedicated-schema, or dedicated-db")
	cmd.Flags().StringSliceVar(&domains, "domain", nil, "Workforce email domain assigned to this tenant (repeatable)")
	cmd.Flags().StringVar(&defaultBudget, "default-budget-usd", "", "Informational default USD budget for the tenant")
	cmd.Flags().StringVar(&contactEmail, "contact-email", "", "Tenant owner contact email")
	cmd.Flags().Uint64Var(&revision, "expected-revision", 0, "Expected revision for updates (0 to create)")
	return cmd
}

func tenantsSuspendCmd(status, use, short string) *cobra.Command {
	return &cobra.Command{
		Use:     use + " <id>",
		Short:   short,
		Example: "  aiplex tenants " + use + " acme",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client := newClient()
			cur, err := client.GetTenant(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			spec := cur.Spec
			spec.ID = args[0]
			spec.Status = status
			updated, err := client.PutTenant(cmd.Context(), spec, cur.Revision)
			if err != nil {
				return err
			}
			if printStructured(cmd, updated) {
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Tenant %s is now %s (revision=%d)\n", updated.ID, updated.Spec.Status, updated.Revision)
			return nil
		},
	}
}

func tenantsDeleteCmd() *cobra.Command {
	var revision uint64
	cmd := &cobra.Command{
		Use:     "delete <id>",
		Short:   "Delete a tenant directory entry",
		Example: "  aiplex tenants delete acme",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client := newClient()
			rev := revision
			if rev == 0 {
				cur, err := client.GetTenant(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				rev = cur.Revision
			}
			if err := client.DeleteTenant(cmd.Context(), args[0], rev); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted tenant %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().Uint64Var(&revision, "expected-revision", 0, "Expected revision (defaults to current)")
	return cmd
}
