package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/internal/gcpsetup"
)

var gcpRegions = []string{
	"us-central1", "us-east1", "us-east4", "us-west1", "us-west2",
	"europe-west1", "europe-west2", "europe-west4", "europe-north1",
	"asia-southeast1", "asia-northeast1", "asia-east1",
	"australia-southeast1", "southamerica-east1",
}

func initCmd() *cobra.Command {
	var (
		project string
		region  string
		domain  string
		dryRun  bool
		force   bool
	)

	var (
		// Advanced configuration
		orgID           string
		workspaceDomain string
		workspaceClient string
		alloydbCPU      string
	)

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Set up AIPlex on a GCP project",
		Long: `Interactive setup that detects your GCP environment, validates
prerequisites, generates Terraform variables, and configures the CLI.

What it does:
  1. Detects gcloud auth and active account
  2. Validates GCP project, billing, required APIs and the IAM permissions
     the Terraform needs (the same check as aiplex platform preflight)
  3. Validates prerequisites (terraform, helm, kubectl)
  4. Generates terraform.tfvars for your environment
  5. Configures CLI context and credentials
  6. Tells you the exact next command to run

Examples:
  aiplex init                                            # interactive
  aiplex init --project my-project --region us-central1  # non-interactive
  aiplex init --dry-run                                  # validate only`,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Styled header
			titleStyle := lipgloss.NewStyle().
				Bold(true).
				Foreground(lipgloss.Color("12")).
				Padding(0, 1).
				Border(lipgloss.RoundedBorder()).
				BorderForeground(lipgloss.Color("12"))

			fmt.Println()
			fmt.Println(titleStyle.Render("AIPlex Setup"))
			fmt.Println()

			// ── Step 0: Ensure tools are installed ───────────────

			fmt.Println("[0/6] Checking developer tools...")
			if err := ensureTools(); err != nil {
				fmt.Printf("  [WARN] %v\n", err)
			}
			fmt.Println()

			// ── Step 1: gcloud auth ──────────────────────────────

			fmt.Println("[1/6] Checking GCP authentication...")
			fmt.Println()

			gcpAccount := detectGCPAccount()
			gcpProject := detectGCPProject()

			if gcpAccount == "" {
				fmt.Println("  [FAIL] Not authenticated with gcloud")
				fmt.Println()
				fmt.Println("  Fix: Run these commands first:")
				fmt.Println("    gcloud auth login")
				fmt.Println("    gcloud auth application-default login")
				fmt.Println()
				fmt.Println("  Then re-run: aiplex init")
				return fmt.Errorf("gcloud not authenticated")
			}

			fmt.Printf("  Account:     %s\n", gcpAccount)
			if gcpProject != "" {
				fmt.Printf("  Project:     %s\n", gcpProject)
			}

			// Check application-default credentials (needed for Terraform)
			hasADC := checkApplicationDefaultCredentials()
			if hasADC {
				fmt.Println("  App Default: configured")
			} else {
				fmt.Println("  App Default: [WARN] not configured")
				fmt.Println("    Terraform needs this. Run: gcloud auth application-default login")
			}
			fmt.Println()

			// ── Step 2: Collect project info ─────────────────────

			fmt.Println("[2/6] Project Configuration")
			fmt.Println()

			// Auto-derive domain and email when not provided
			if domain == "" && project != "" {
				domain = fmt.Sprintf("aiplex.%s.nip.io", project)
			}

			// Collect inputs interactively (if not provided via flags)
			var adminEmail string
			needsInteractiveInput := project == "" || region == ""

			if needsInteractiveInput {
				// Set defaults before form
				if project == "" {
					project = gcpProject
				}
				if region == "" {
					region = "us-central1"
				}
				if domain == "" {
					domain = fmt.Sprintf("aiplex.%s.nip.io", project)
				}
				adminEmail = gcpAccount

				// Build Huh form
				form := huh.NewForm(
					huh.NewGroup(
						huh.NewInput().
							Title("GCP Project ID").
							Value(&project).
							Placeholder(gcpProject).
							Validate(func(s string) error {
								if s == "" {
									return fmt.Errorf("project ID is required")
								}
								return nil
							}),

						huh.NewSelect[string]().
							Title("Region").
							Options(
								huh.NewOption("us-central1  (Iowa)", "us-central1"),
								huh.NewOption("us-east1  (South Carolina)", "us-east1"),
								huh.NewOption("us-east4  (Virginia)", "us-east4"),
								huh.NewOption("us-west1  (Oregon)", "us-west1"),
								huh.NewOption("us-west2  (Los Angeles)", "us-west2"),
								huh.NewOption("europe-west1  (Belgium)", "europe-west1"),
								huh.NewOption("europe-west2  (London)", "europe-west2"),
								huh.NewOption("europe-west4  (Netherlands)", "europe-west4"),
								huh.NewOption("europe-north1  (Finland)", "europe-north1"),
								huh.NewOption("asia-southeast1  (Singapore)", "asia-southeast1"),
								huh.NewOption("asia-northeast1  (Tokyo)", "asia-northeast1"),
								huh.NewOption("asia-east1  (Taiwan)", "asia-east1"),
								huh.NewOption("australia-southeast1  (Sydney)", "australia-southeast1"),
								huh.NewOption("southamerica-east1  (São Paulo)", "southamerica-east1"),
							).
							Value(&region),

						huh.NewInput().
							Title("Domain").
							Description("Your domain, or use .nip.io for testing").
							Value(&domain).
							Placeholder(fmt.Sprintf("aiplex.%s.nip.io", project)),

						huh.NewInput().
							Title("Admin email").
							Value(&adminEmail).
							Placeholder(gcpAccount),
					),
				)

				err := form.Run()
				if err != nil {
					return err
				}

				// Fix domain default if project changed
				if domain == "" || domain == fmt.Sprintf("aiplex.%s.nip.io", gcpProject) {
					domain = fmt.Sprintf("aiplex.%s.nip.io", project)
				}
				if adminEmail == "" {
					adminEmail = gcpAccount
				}

				fmt.Println()
			} else {
				// Non-interactive: use flag values or defaults
				if project == "" {
					return fmt.Errorf("project ID is required")
				}
				if domain == "" {
					domain = fmt.Sprintf("aiplex.%s.nip.io", project)
				}
				adminEmail = gcpAccount
			}

			// Validate domain
			if ok, warning := validateDomain(domain); !ok {
				fmt.Printf("  [WARN] %s\n", warning)
				fmt.Println("  Continuing with this domain — you can update later with:")
				fmt.Println("    aiplex config set-context --domain <your-domain>")
				fmt.Println()
			}

			// ── Step 2b: Advanced Configuration (optional) ──────
			if needsInteractiveInput {
				fmt.Println("[2b/6] Advanced Configuration (all optional — press Enter to skip)")
				fmt.Println()

				// Default values
				if alloydbCPU == "" {
					alloydbCPU = "2"
				}

				advancedForm := huh.NewForm(
					huh.NewGroup(
						huh.NewInput().
							Title("Organization ID").
							Description("GCP org ID for workforce identity pools (leave empty to skip)").
							Value(&orgID).
							Placeholder(""),

						huh.NewInput().
							Title("Google Workspace Domain").
							Description("e.g. school.edu — for workforce identity (leave empty to skip)").
							Value(&workspaceDomain).
							Placeholder(""),

						huh.NewInput().
							Title("Google Workspace OAuth Client ID").
							Description("For workforce OIDC (leave empty to skip)").
							Value(&workspaceClient).
							Placeholder(""),

						huh.NewSelect[string]().
							Title("AlloyDB CPU Count").
							Description("vCPUs for PostgreSQL (Hydra + Kratos)").
							Options(
								huh.NewOption("2 vCPUs (Dev)", "2"),
								huh.NewOption("4 vCPUs (Staging)", "4"),
								huh.NewOption("8 vCPUs (Production)", "8"),
							).
							Value(&alloydbCPU),
					),
				)

				if err := advancedForm.Run(); err != nil {
					// User cancelled — use defaults, continue
					fmt.Println("  Using defaults for advanced configuration.")
				}
				fmt.Println()
			} else {
				// Non-interactive: set defaults
				if alloydbCPU == "" {
					alloydbCPU = "2"
				}
			}

			// ── Step 3: Validate GCP project ─────────────────────

			fmt.Println("[3/6] Validating GCP project...")

			// Project exists and accessible
			if err := validateGCPProject(project); err != nil {
				fmt.Printf("  [FAIL] %v\n", err)
				return fmt.Errorf("cannot access project %q — is gcloud authenticated?", project)
			}
			fmt.Println("  [pass] Project accessible")

			// Billing enabled
			billingOK := checkBillingEnabled(project)
			if billingOK {
				fmt.Println("  [pass] Billing enabled")
			} else {
				fmt.Println("  [WARN] Cannot verify billing — Terraform requires an active billing account")
				fmt.Println("    Check: https://console.cloud.google.com/billing/projects")
			}

			// Permissions, APIs and billing: the same check aiplex platform
			// apply runs (internal/gcpsetup). It names the exact permissions
			// the Terraform needs, not Owner or Editor.
			toggles := gcpsetup.DefaultToggles()
			toggles.OrganizationID = orgID
			report, account, perr := runGCPPreflight(cmd.Context(), preflightInput{project: project, toggles: toggles})
			switch {
			case perr != nil:
				fmt.Printf("  [WARN] Permission preflight could not run: %v\n", perr)
				fmt.Println("    aiplex platform apply runs it again and stops if it fails")
			case report.OK:
				fmt.Println("  [pass] Deployer permissions, APIs and billing (aiplex platform preflight)")
				for _, w := range report.Warnings {
					fmt.Printf("  [WARN] %s\n", w)
				}
			default:
				fmt.Println("  [WARN] Preflight found problems; aiplex platform apply will refuse until they are fixed:")
				printPreflightReport(os.Stdout, report, account)
			}
			fmt.Println()

			// ── Step 4: Verify tools ─────────────────────────────

			fmt.Println("[4/6] Verifying tools...")
			toolChecks := []preflightCheck{
				checkBinaryVersion("gcloud", "--version", "Google Cloud SDK"),
				checkBinaryVersion("terraform", "version", "Terraform"),
				checkBinaryVersion("helm", "version --short", "Helm"),
				checkBinaryVersion("kubectl", "version --client --short", "kubectl"),
			}
			for _, c := range toolChecks {
				if c.passed {
					fmt.Printf("  [pass] %s\n", c.name)
				} else {
					fmt.Printf("  [FAIL] %s — %s\n", c.name, c.fix)
				}
			}
			fmt.Println()

			// ── Step 5: Check for existing config ────────────────

			cfg, err := cliconfig.Load()
			if err != nil {
				return fmt.Errorf("load config: %w", err)
			}

			ctxName := sanitizeContextName(project)
			if existing, ok := cfg.Contexts[ctxName]; ok && !force && !dryRun {
				fmt.Printf("[5/6] Context %q already exists:\n", ctxName)
				fmt.Printf("  URL:     %s\n", existing.URL)
				fmt.Printf("  Project: %s\n", existing.Project)
				fmt.Printf("  Region:  %s\n", existing.Region)
				fmt.Println()
				var overwrite bool
				err := huh.NewConfirm().
					Title(fmt.Sprintf("Context %q already exists. Overwrite?", ctxName)).
					Value(&overwrite).
					Run()
				if err != nil {
					return err
				}
				if !overwrite {
					fmt.Println("  Keeping existing config. Use --force to overwrite.")
					fmt.Println()
					goto nextsteps
				}
			}

			// Generate terraform.tfvars
			fmt.Println("[5/6] Generating configuration...")
			{
				tfvarsPath := filepath.Join("deploy", "terraform", "terraform.tfvars")
				content := renderTFVars(project, region, domain, adminEmail, orgID, workspaceDomain, workspaceClient, alloydbCPU, tfvarsExtrasFor(tfvarsPath))

				if dryRun {
					fmt.Println("  [dry-run] Would generate:")
					fmt.Printf("    %s\n", tfvarsPath)
					fmt.Println()
					fmt.Println(content)
				} else {
					if err := os.MkdirAll(filepath.Dir(tfvarsPath), 0755); err == nil {
						os.WriteFile(tfvarsPath, []byte(content), 0644)
						fmt.Printf("  Generated %s\n", tfvarsPath)
					}

					// Also generate .env for local dev
					envContent := renderDotEnv(project)
					if _, err := os.Stat(".env"); os.IsNotExist(err) {
						os.WriteFile(".env", []byte(envContent), 0644)
						fmt.Println("  Generated .env (local development)")
					}
				}
			}

			// Configure CLI context
			fmt.Println("[6/6] Configuring CLI...")
			{
				apiURL := fmt.Sprintf("https://%s", domain)
				cfg.SetContext(ctxName, apiURL, project, region, domain)
				if !dryRun {
					if err := cfg.Save(); err != nil {
						return fmt.Errorf("save config: %w", err)
					}
					dir, _ := cliconfig.Dir()
					fmt.Printf("  Context:  %q → %s\n", ctxName, apiURL)
					fmt.Printf("  Config:   %s/config.json\n", dir)
				} else {
					fmt.Printf("  [dry-run] Would create context %q\n", ctxName)
				}
			}
			fmt.Println()

		nextsteps:
			// ── Summary & Next Steps ─────────────────────────────

			fmt.Println("  ┌──────────────────────────────────────┐")
			fmt.Println("  │          Setup Complete               │")
			fmt.Println("  └──────────────────────────────────────┘")
			fmt.Println()
			fmt.Printf("  Project:  %s\n", project)
			fmt.Printf("  Region:   %s\n", region)
			fmt.Printf("  Domain:   %s\n", domain)
			fmt.Printf("  Account:  %s\n", gcpAccount)
			fmt.Println()
			fmt.Println("  Next: deploy everything with a single command:")
			fmt.Println()
			fmt.Println("    aiplex platform apply")
			fmt.Println()
			fmt.Println("  This will:")
			fmt.Println("    1. Create Terraform state bucket")
			fmt.Println("    2. Provision GKE, AlloyDB, Firestore, certs, DNS")
			fmt.Println("    3. Configure kubectl")
			fmt.Println("    4. Deploy AIPlex via Helm")
			fmt.Println("    5. Wait for SSL certificate provisioning")
			fmt.Println("    6. Run health check")
			fmt.Println()
			fmt.Println("  After deploy:")
			fmt.Println("    aiplex login                         # authenticate")
			fmt.Println("    aiplex apply -f examples/quickstart.json  # deploy first workload")
			fmt.Println("    aiplex status                        # see it running")
			fmt.Println()
			fmt.Println("  If anything goes wrong:")
			fmt.Println("    aiplex doctor                        # full diagnostic")

			return nil
		},
	}

	cmd.Flags().StringVar(&project, "project", "", "GCP project ID")
	cmd.Flags().StringVar(&region, "region", "", "GCP region")
	cmd.Flags().StringVar(&domain, "domain", "", "Custom domain for HTTPS")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Validate and show plan without writing files")
	cmd.Flags().BoolVar(&force, "force", false, "Overwrite existing context without asking")
	return cmd
}

// ─── GCP Detection Helpers ──────────────────────────────────

func detectGCPAccount() string {
	out, err := exec.Command("gcloud", "config", "get-value", "account", "--quiet").Output()
	if err != nil {
		return ""
	}
	account := strings.TrimSpace(string(out))
	if account == "(unset)" || account == "" {
		return ""
	}
	return account
}

func detectGCPProject() string {
	out, err := exec.Command("gcloud", "config", "get-value", "project", "--quiet").Output()
	if err != nil {
		return ""
	}
	project := strings.TrimSpace(string(out))
	if project == "(unset)" || project == "" {
		return ""
	}
	return project
}

func checkApplicationDefaultCredentials() bool {
	err := exec.Command("gcloud", "auth", "application-default", "print-access-token", "--quiet").Run()
	return err == nil
}

func validateGCPProject(project string) error {
	cmd := exec.Command("gcloud", "projects", "describe", project, "--quiet", "--format=value(projectId)")
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("cannot access project %q — check gcloud auth and permissions", project)
	}
	if strings.TrimSpace(string(out)) != project {
		return fmt.Errorf("unexpected project response")
	}
	return nil
}

func checkBillingEnabled(project string) bool {
	out, err := exec.Command("gcloud", "billing", "projects", "describe", project,
		"--format=value(billingEnabled)", "--quiet").Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == "True"
}

// ─── Preflight Checks ──────────────────────────────────────

type preflightCheck struct {
	name   string
	passed bool
	fix    string
}

func checkBinaryVersion(name, versionFlag, displayName string) preflightCheck {
	path, err := exec.LookPath(name)
	if err != nil {
		return preflightCheck{
			name:   displayName + " — not found",
			passed: false,
			fix:    fmt.Sprintf("Install %s", displayName),
		}
	}

	// Get version
	versionArgs := strings.Fields(versionFlag)
	out, err := exec.Command(path, versionArgs...).Output()
	if err != nil {
		return preflightCheck{
			name:   displayName + " — installed",
			passed: true,
		}
	}
	version := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	if len(version) > 60 {
		version = version[:60]
	}
	return preflightCheck{
		name:   fmt.Sprintf("%s (%s)", displayName, version),
		passed: true,
	}
}

// ─── Template Rendering ─────────────────────────────────────

const tfvarsTmpl = `# Generated by: aiplex init
# Modify as needed, then deploy with: aiplex platform apply

project_id = "{{.Project}}"
region     = "{{.Region}}"
domain     = "{{.Domain}}"

# Alert e-mail (optional). Uncomment to create a Cloud Monitoring e-mail
# notification channel for the platform's alert policies.
# alert_email = "{{.AdminEmail}}"

# Organization (optional — for workforce identity)
organization_id = "{{.OrgID}}"
google_workspace_domain = "{{.WorkspaceDomain}}"
google_workspace_client_id = "{{.WorkspaceClient}}"

# AlloyDB (vCPUs — min 2)
# Dev: 2, Staging: 4, Production: 8+
alloydb_cpu_count = {{.AlloyDBCPU}}

# DNS (set to false if you manage DNS externally)
manage_dns = true

# GKE network. "aiplex" runs the cluster on the dedicated VPC (firewall rules
# apply, Private Google Access, Cloud NAT) and is what new installs get.
# "default" is the project's default network, the original behaviour.
# Changing this on an EXISTING cluster REPLACES the cluster.
cluster_network = "{{.ClusterNetwork}}"

# External agents on AWS or Azure (optional). An identity provider is created
# only when its variable is set; unset, none exists.
{{.AWSLine}}
{{.AzureLine}}

# Every name set here must be a variable declared in deploy/terraform
# (TestInitTFVarsAreDeclared). GKE Autopilot needs no node sizing; the
# Artifact Registry repository is always "aiplex"; Hydra's URL comes from Helm.
`

// tfvarsExtras are the settings aiplex init must not change on an existing
// deployment: rewriting them would replace the GKE cluster or drop identity
// providers.
type tfvarsExtras struct {
	ClusterNetwork string
	AWSAccountID   string
	AzureTenantID  string
}

// tfvarsExtrasFor chooses the network and identity settings for the tfvars at
// path. With no file this is a new install and gets the dedicated network. With
// an existing file its values are kept, so re-running init never moves a
// cluster that was created on the default network.
func tfvarsExtrasFor(path string) tfvarsExtras {
	existing, err := gcpsetup.ReadToggles(path)
	if err != nil || !existing.Found {
		return tfvarsExtras{ClusterNetwork: "aiplex"}
	}
	return tfvarsExtras{ClusterNetwork: existing.ClusterNetwork, AWSAccountID: existing.AWSAccountID, AzureTenantID: existing.AzureTenantID}
}

func renderTFVars(project, region, domain, adminEmail, orgID, workspaceDomain, workspaceClient, alloydbCPU string, extras tfvarsExtras) string {
	if extras.ClusterNetwork == "" {
		extras.ClusterNetwork = "aiplex"
	}
	line := func(name, value, example string) string {
		if value == "" {
			return "# " + name + " = \"" + example + "\""
		}
		return name + " = \"" + value + "\""
	}
	t := template.Must(template.New("tfvars").Parse(tfvarsTmpl))
	var buf strings.Builder
	t.Execute(&buf, map[string]string{
		"Project":         project,
		"Region":          region,
		"Domain":          domain,
		"AdminEmail":      adminEmail,
		"OrgID":           orgID,
		"WorkspaceDomain": workspaceDomain,
		"WorkspaceClient": workspaceClient,
		"AlloyDBCPU":      alloydbCPU,
		"ClusterNetwork":  extras.ClusterNetwork,
		"AWSLine":         line("aws_account_id", extras.AWSAccountID, "123456789012"),
		"AzureLine":       line("azure_agent_tenant_id", extras.AzureTenantID, "00000000-0000-0000-0000-000000000000"),
	})
	return buf.String()
}

func renderDotEnv(project string) string {
	return fmt.Sprintf(`# Generated by: aiplex init
# Local development environment

HOST=127.0.0.1
PORT=8080
LOG_LEVEL=debug
HYDRA_ADMIN_URL=http://localhost:4445
FIRESTORE_EMULATOR_HOST=localhost:8086
FIRESTORE_PROJECT_ID=%s
TRUST_DOMAIN=%s.svc.id.goog
`, project, project)
}

// validateDomain checks if a domain has valid DNS or is a known test domain.
func validateDomain(domain string) (ok bool, warning string) {
	// nip.io and sslip.io are auto-resolving test domains — always valid
	if strings.HasSuffix(domain, ".nip.io") || strings.HasSuffix(domain, ".sslip.io") {
		return true, ""
	}

	// Check DNS resolution
	out, err := exec.Command("dig", "+short", domain).Output()
	if err != nil {
		// dig not available — skip validation
		return true, ""
	}
	resolved := strings.TrimSpace(string(out))
	if resolved == "" {
		return false, fmt.Sprintf("DNS for %q does not resolve yet. You can configure DNS after deploy.", domain)
	}
	return true, ""
}

func sanitizeContextName(s string) string {
	s = strings.ReplaceAll(s, " ", "-")
	s = strings.ToLower(s)
	return s
}

// ensureTools installs mise and project tools if a .mise.toml exists.
func ensureTools() error {
	// Check for .mise.toml in repo root
	miseConfig := findMiseConfig()
	if miseConfig == "" {
		fmt.Println("  No .mise.toml found — skipping tool install")
		return nil
	}

	// Check if mise is installed
	misePath, err := exec.LookPath("mise")
	if err != nil {
		// Try ~/.local/bin
		home, _ := os.UserHomeDir()
		misePath = filepath.Join(home, ".local", "bin", "mise")
		if _, err := os.Stat(misePath); err != nil {
			fmt.Println("  mise (tool version manager) is not installed.")
			fmt.Println("  Install mise manually via your OS package manager or from https://mise.jdx.dev/getting-started.html, then rerun `aiplex init`.")
			return fmt.Errorf("mise is not installed; refusing to execute unverified remote installer scripts automatically")
		}
	}

	// Trust the config
	trustCmd := exec.Command(misePath, "trust", miseConfig)
	trustCmd.Run() // ignore error if already trusted

	// Install tools
	fmt.Println("  Installing tools from .mise.toml...")
	installCmd := exec.Command(misePath, "install", "--yes")
	installCmd.Dir = filepath.Dir(miseConfig)
	installCmd.Stdout = os.Stdout
	installCmd.Stderr = os.Stderr
	if err := installCmd.Run(); err != nil {
		return fmt.Errorf("mise install failed: %w", err)
	}

	// Add mise shims to PATH so tools are available for the rest of init
	home, _ := os.UserHomeDir()
	shimsDir := filepath.Join(home, ".local", "share", "mise", "shims")
	os.Setenv("PATH", shimsDir+":"+os.Getenv("PATH"))

	fmt.Println("  [pass] All tools installed")
	return nil
}

func findMiseConfig() string {
	candidates := []string{
		".mise.toml",
		"../.mise.toml",
	}
	for _, c := range candidates {
		abs, err := filepath.Abs(c)
		if err == nil {
			if _, err := os.Stat(abs); err == nil {
				return abs
			}
		}
	}
	return ""
}
