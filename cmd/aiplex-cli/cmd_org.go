package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/vamsiramakrishnan/aiplex/internal/orgconfig"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func orgCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "org",
		Short:   "Configure multi-tenant AIPlex organizations and Branchyard topologies",
		Example: "  aiplex org init --out org.yaml\n  aiplex org validate -f org.yaml\n  aiplex org render-branchyard -f org.yaml --out ./deploy/branchyard",
		Long: `Declare a multi-tenant organization in one reviewed manifest (version: aiplex.org/v1)
and converge AIPlex tenants alongside multi-tenant Branchyard server and project
configurations.

Typical flow:
  aiplex org init --out org.yaml
  aiplex org validate -f org.yaml
  aiplex org apply -f org.yaml --dry-run
  aiplex org apply -f org.yaml
  aiplex org render-branchyard -f org.yaml --out ./deploy/branchyard`,
	}
	cmd.AddCommand(
		orgInitCmd(),
		orgValidateCmd(),
		orgApplyCmd(),
		orgRenderBranchyardCmd(),
	)
	return cmd
}

func loadOrgManifest(path string) (*orgconfig.Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m orgconfig.Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return &m, nil
}

func orgInitCmd() *cobra.Command {
	var outPath, name, aiplexURL, branchyardURL string
	var force bool
	cmd := &cobra.Command{
		Use:     "init",
		Short:   "Generate a starter multi-tenant organization manifest (org.yaml)",
		Example: "  aiplex org init --out org.yaml --name acme",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			body := orgconfig.StarterYAML(name, aiplexURL, branchyardURL)
			if outPath == "" || outPath == "-" {
				_, err := fmt.Fprint(cmd.OutOrStdout(), body)
				return err
			}
			if !force {
				if _, err := os.Stat(outPath); err == nil {
					return usageError(fmt.Sprintf("%s already exists", outPath), "Pass --force to overwrite or choose another --out path")
				}
			}
			if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(outPath, []byte(body), 0o644); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Wrote %s\nNext:\n  aiplex org validate -f %s\n  aiplex org apply -f %s --dry-run\n  aiplex org render-branchyard -f %s --out ./deploy/branchyard\n", outPath, outPath, outPath, outPath)
			return nil
		},
	}
	cmd.Flags().StringVar(&outPath, "out", "org.yaml", "Output file path ('-' for stdout)")
	cmd.Flags().StringVar(&name, "name", "acme", "Organization slug")
	cmd.Flags().StringVar(&aiplexURL, "aiplex-url", "https://aiplex.example.com", "Public AIPlex base URL")
	cmd.Flags().StringVar(&branchyardURL, "branchyard-url", "https://branchyard.example.com", "Public Branchyard server issuer URL")
	cmd.Flags().BoolVar(&force, "force", false, "Overwrite an existing output file")
	return cmd
}

func orgValidateCmd() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:     "validate -f <file>",
		Short:   "Validate a multi-tenant organization manifest offline",
		Example: "  aiplex org validate -f org.yaml",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" {
				return usageError("specify a manifest file with -f")
			}
			m, err := loadOrgManifest(file)
			if err != nil {
				return err
			}
			if problems := orgconfig.Validate(m); len(problems) > 0 {
				for _, p := range problems {
					fmt.Fprintf(cmd.ErrOrStderr(), "  - %s\n", p)
				}
				return fmt.Errorf("%s failed validation with %d error(s)", file, len(problems))
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is valid (%d tenant(s), org=%s, audience=%s)\n", file, len(m.Tenants), m.Organization.Name, m.EffectiveAudience())
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Organization manifest YAML/JSON file")
	return cmd
}

func orgApplyCmd() *cobra.Command {
	var file string
	var dryRun bool
	cmd := &cobra.Command{
		Use:     "apply -f <file>",
		Short:   "Converge tenant directory records from an organization manifest",
		Example: "  aiplex org apply -f org.yaml --dry-run",
		Long: `Validates the organization manifest and converges each tenant in /api/v1/tenants
using optimistic concurrency (If-Match). Also prints the non-secret multi-tenant
environment variables and per-tenant Branchyard federation commands so operators
can keep deployment policy and tenant bindings aligned.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" {
				return usageError("specify a manifest file with -f")
			}
			m, err := loadOrgManifest(file)
			if err != nil {
				return err
			}
			if problems := orgconfig.Validate(m); len(problems) > 0 {
				for _, p := range problems {
					fmt.Fprintf(cmd.ErrOrStderr(), "  - %s\n", p)
				}
				return fmt.Errorf("nothing applied: %d validation error(s)", len(problems))
			}
			client := newClient()
			out := cmd.OutOrStdout()
			failed := 0
			for _, t := range m.Tenants {
				desired := t.ToTenantSpec()
				_ = desired.Validate()
				cur, err := client.GetTenant(cmd.Context(), desired.ID)
				var rev uint64
				action := "create"
				if err == nil && cur != nil && cur.Registered {
					rev = cur.Revision
					if tenantSpecEqual(cur.Spec, desired) {
						fmt.Fprintf(out, "tenant/%s: unchanged (revision=%d)\n", desired.ID, cur.Revision)
						continue
					}
					action = "update"
				} else if err != nil && !isNotFoundErr(err) {
					fmt.Fprintf(cmd.ErrOrStderr(), "tenant/%s: read failed: %v\n", desired.ID, err)
					failed++
					continue
				}
				if dryRun {
					fmt.Fprintf(out, "tenant/%s: would %s (status=%s, domains=%s)\n",
						desired.ID, action, desired.Status, dash(strings.Join(desired.AllowedDomains, ",")))
					continue
				}
				saved, err := client.PutTenant(cmd.Context(), desired, rev)
				if err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "tenant/%s: %s failed: %v\n", desired.ID, action, err)
					failed++
					continue
				}
				fmt.Fprintf(out, "tenant/%s: %sd (revision=%d)\n", saved.ID, action, saved.Revision)
			}
			if failed > 0 {
				return fmt.Errorf("%d tenant(s) failed to converge", failed)
			}
			hasPolicies := false
			for _, t := range m.Tenants {
				if len(t.AccessPolicies) > 0 {
					hasPolicies = true
					break
				}
			}
			if hasPolicies {
				curTenant, err := client.CurrentTenant(cmd.Context())
				if err != nil {
					return fmt.Errorf("resolve current tenant for access_policies: %w", err)
				}
				polFailed := 0
				for _, t := range m.Tenants {
					if len(t.AccessPolicies) == 0 {
						continue
					}
					if t.ID != curTenant.Tenant.ID {
						fmt.Fprintf(out, "tenant/%s: skipped %d access policy(s) — policies are tenant-scoped (current tenant is %q); switch context to apply\n", t.ID, len(t.AccessPolicies), curTenant.Tenant.ID)
						continue
					}
					for _, desired := range t.AccessPolicies {
						cur, err := client.GetPolicy(cmd.Context(), desired.ID)
						var rev uint64
						action := "create"
						if err == nil && cur != nil {
							rev = cur.Revision
							curJSON, _ := json.Marshal(cur.Policy)
							desJSON, _ := json.Marshal(desired)
							if bytes.Equal(curJSON, desJSON) {
								fmt.Fprintf(out, "policy/%s: unchanged (revision=%d)\n", desired.ID, cur.Revision)
								continue
							}
							action = "update"
						} else if err != nil && !isNotFoundErr(err) {
							fmt.Fprintf(cmd.ErrOrStderr(), "policy/%s: read failed: %v\n", desired.ID, err)
							polFailed++
							continue
						}
						if dryRun {
							fmt.Fprintf(out, "policy/%s: would %s (scope=%s, mode=%s)\n", desired.ID, action, policyScopeLabel(desired.Scope), policyMode(desired))
							continue
						}
						saved, err := client.PutPolicy(cmd.Context(), desired, rev)
						if err != nil {
							fmt.Fprintf(cmd.ErrOrStderr(), "policy/%s: %s failed: %v\n", desired.ID, action, err)
							polFailed++
							continue
						}
						fmt.Fprintf(out, "policy/%s: %sd (revision=%d)\n", saved.ID, action, saved.Revision)
					}
				}
				if polFailed > 0 {
					return fmt.Errorf("%d access policy(s) failed to converge", polFailed)
				}
			}
			if rendered, err := orgconfig.RenderBranchyard(m); err == nil {
				fmt.Fprintf(out, "\nMulti-tenant AIPlex server environment:\n%s", rendered.AIPlexEnvSH)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Organization manifest YAML/JSON file")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Print planned tenant changes without writing")
	return cmd
}

func tenantSpecEqual(a, b aiplex.TenantSpec) bool {
	a.CreatedAt, b.CreatedAt = a.CreatedAt.Truncate(0), b.CreatedAt.Truncate(0)
	return a.ID == b.ID &&
		a.DisplayName == b.DisplayName &&
		a.Description == b.Description &&
		a.Status == b.Status &&
		a.IsolationTier == b.IsolationTier &&
		a.DefaultBudgetUSD == b.DefaultBudgetUSD &&
		a.ContactEmail == b.ContactEmail &&
		reflect.DeepEqual(a.AllowedDomains, b.AllowedDomains) &&
		reflect.DeepEqual(a.Tags, b.Tags)
}

func isNotFoundErr(err error) bool {
	return aiplex.IsNotFound(err) || strings.Contains(strings.ToLower(err.Error()), "not found")
}

func orgRenderBranchyardCmd() *cobra.Command {
	var file, outDir string
	cmd := &cobra.Command{
		Use:     "render-branchyard -f <file>",
		Short:   "Render multi-tenant Branchyard server.json, per-tenant branchyard.toml and AIPlex federation bootstrap",
		Example: "  aiplex org render-branchyard -f org.yaml --out ./deploy/branchyard",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if file == "" {
				return usageError("specify a manifest file with -f")
			}
			m, err := loadOrgManifest(file)
			if err != nil {
				return err
			}
			rendered, err := orgconfig.RenderBranchyard(m)
			if err != nil {
				return err
			}
			if outDir == "" {
				fmt.Fprintf(cmd.OutOrStdout(), "# server.json\n%s\n# aiplex-env.sh\n%s\n# bootstrap-federation.sh\n%s",
					string(rendered.ServerJSON), rendered.AIPlexEnvSH, rendered.SetupScript)
				return nil
			}
			if err := os.MkdirAll(outDir, 0o755); err != nil {
				return err
			}
			files := []string{}
			serverPath := filepath.Join(outDir, "server.json")
			if err := os.WriteFile(serverPath, rendered.ServerJSON, 0o644); err != nil {
				return err
			}
			files = append(files, serverPath)
			envPath := filepath.Join(outDir, "aiplex-env.sh")
			if err := os.WriteFile(envPath, []byte(rendered.AIPlexEnvSH), 0o644); err != nil {
				return err
			}
			files = append(files, envPath)
			setupPath := filepath.Join(outDir, "bootstrap-federation.sh")
			if err := os.WriteFile(setupPath, []byte(rendered.SetupScript), 0o755); err != nil {
				return err
			}
			files = append(files, setupPath)

			tenantIDs := make([]string, 0, len(rendered.TenantTOMLs))
			for id := range rendered.TenantTOMLs {
				tenantIDs = append(tenantIDs, id)
			}
			sort.Strings(tenantIDs)
			for _, id := range tenantIDs {
				dir := filepath.Join(outDir, "tenants", id)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return err
				}
				p := filepath.Join(dir, "branchyard.toml")
				if err := os.WriteFile(p, []byte(rendered.TenantTOMLs[id]), 0o644); err != nil {
					return err
				}
				files = append(files, p)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Rendered %d file(s) to %s:\n", len(files), outDir)
			for _, f := range files {
				fmt.Fprintf(out, "  - %s\n", f)
			}
			fmt.Fprintf(out, "\nNext:\n  by serve --config %s\n  by config validate\n", serverPath)
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Organization manifest YAML/JSON file")
	cmd.Flags().StringVar(&outDir, "out", "", "Directory to write rendered files (prints to stdout when omitted)")
	return cmd
}
