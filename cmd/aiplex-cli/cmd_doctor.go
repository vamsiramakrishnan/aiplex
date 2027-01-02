package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/vamsiramakrishnan/aiplex/internal/gcpsetup"
	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func doctorCmd() *cobra.Command {
	var clientOnly, voice, setup bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Diagnose common issues and suggest fixes",
		Long: `Runs a comprehensive diagnostic of your AIPlex setup:
  - CLI configuration and credentials
  - GCP project access, and the deployer permissions, APIs and billing
    the Terraform needs (same check as aiplex platform preflight)
  - Kubernetes cluster connectivity
  - API server health
  - Auth services (Hydra/Kratos)
  - Certificate and DNS status
  - Common permission and networking issues

Use --client on a workstation to check the CLI, API health and identity
without cloud tooling or operator access. Use config check to work offline.

Use --voice to inspect Antigravity Hub gateway settings offline. This checks
the administrator file, this process's environment and the user file. No
microphone, sign-in or network access is needed. A successful command means
the report was produced. Only a native pilot can verify voice access.

Use --setup (admin role) to ask the API for setup mistakes that otherwise
fail silently: role bindings that match nobody, operations without a quota
binding, budgets QuotaPlex cannot enforce or that match no call, models
without a price, and missing identity sources. Each finding names the command
that fixes it. The command exits non-zero when any finding is an error.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if voice {
				report := mdm.InspectHubVoice()
				if printStructured(cmd, report) {
					return nil
				}
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "Antigravity Hub · offline settings\nMode  %s (%s)\nEnterprise licence pinned  %t\nNative voice  %s\n%s\n",
					report.Mode, report.Source, report.EnterprisePinned, report.NativeVoice, report.Next)
				return err
			}
			if setup {
				return executeDoctorSetup(cmd)
			}
			return executeDoctor(cmd, clientOnly)
		},
	}
	cmd.Flags().BoolVar(&clientOnly, "client", false, "Check only CLI settings, API health and identity")
	cmd.Flags().BoolVar(&voice, "voice", false, "Inspect Antigravity Hub settings for native voice conflicts offline")
	cmd.Flags().BoolVar(&setup, "setup", false, "Ask the API for setup mistakes and the commands that fix them (admin role)")
	cmd.MarkFlagsMutuallyExclusive("client", "voice", "setup")
	return cmd
}

type doctorCounts struct {
	issues   int
	warnings int
}

func executeDoctor(cmd *cobra.Command, clientOnly bool) error {
	fmt.Println("AIPlex Doctor")
	fmt.Println("════════════════════════════════════════")
	fmt.Println()

	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}

	var counts doctorCounts
	selected, err := onboardingConfig()
	if err != nil {
		fmt.Printf("  [FAIL] %s\n", err)
		return err
	}
	current, _ := selected.Current()
	base, _ := targetURL(current, selected.CurrentContext)
	local := isLoopbackURL(base)

	cfg := doctorCheckConfig(cmd, selected, base, local, clientOnly, &counts)
	if clientOnly {
		fmt.Println("[2-4/7] Tools, GCP project, Kubernetes: skipped (--client)")
	} else if local {
		fmt.Println("[2-4/7] Tools, GCP project, Kubernetes")
		fmt.Println("  [SKIP] Local API: cloud tooling, project and cluster checks do not apply")
		fmt.Println()
	} else {
		doctorCheckCloud(ctx, cfg, &counts)
	}
	// Keep the API and context from the initial check. A credential read
	// failure was reported above; an anonymous probe can still be useful.
	t, _ := resolveConfigTarget(selected, true)
	if err := doctorCheckAPI(ctx, t, local, clientOnly, &counts); err != nil {
		return err
	}
	if clientOnly {
		fmt.Println("[6-7/7] Domain and cluster services: skipped (--client)")
	} else {
		doctorCheckCertDNS(cfg, local, &counts)
		doctorCheckAuthPods(local, &counts)
	}
	return doctorPrintSummary(local, clientOnly, counts)
}

func doctorCheckConfig(cmd *cobra.Command, cfg *cliconfig.Config, target string, local, clientOnly bool, counts *doctorCounts) *cliconfig.Config {
	tokenSource := ""
	switch {
	case token != "":
		tokenSource = "--token"
	case os.Getenv("AIPLEX_TOKEN") != "":
		tokenSource = "AIPLEX_TOKEN"
	}

	fmt.Println("[1/7] CLI Configuration")
	switch {
	case cfg.CurrentContext == "" && (apiURL != "" || os.Getenv("AIPLEX_URL") != ""):
		fmt.Printf("  [pass] API URL from flag/environment: %s\n", target)
	case cfg.CurrentContext == "" && local:
		fmt.Printf("  [WARN] No active context; using %s. Start a local API with: aiplex dev\n", target)
		counts.warnings++
	case cfg.CurrentContext == "":
		fmt.Println("  [FAIL] No active context — run: aiplex dev (local) or aiplex init (cloud)")
		counts.issues++
	default:
		ctx := cfg.Contexts[cfg.CurrentContext]
		if !matchesContextURL(ctx, target) {
			fmt.Printf("  [WARN] The selected API %s overrides context %q. Check with: aiplex config check\n", target, cfg.CurrentContext)
			counts.warnings++
			// The project's tools and DNS refer to a different deployment.
			cfg = nil
			break
		}
		fmt.Printf("  [pass] Context: %s → %s\n", cfg.CurrentContext, ctx.URL)
		if ctx.Project == "" && !local && !clientOnly {
			fmt.Println("  [WARN] No GCP project set — run: aiplex config set-context <name> --project <id>")
			counts.warnings++
		}
	}

	out := cmd.OutOrStdout()
	creds, credErr := cliconfig.LoadCredentials()
	var stored *cliconfig.TokenEntry
	if credErr == nil && cfg != nil {
		stored = creds.GetToken(cfg.CurrentContext)
	}
	switch {
	case tokenSource != "":
		_, _ = fmt.Fprintf(out, "  [pass] Token from %s, %s\n", tokenSource, tokenNotYetVerified)
	case cfg == nil:
		_, _ = fmt.Fprintln(out, "  [WARN] Stored credentials unavailable for this API")
		counts.warnings++
	case credErr != nil:
		_, _ = fmt.Fprintln(out, "  [WARN] Cannot read credentials file")
		counts.warnings++
	case (stored == nil || stored.AccessToken == "") && local:
		_, _ = fmt.Fprintln(out, "  [WARN] No token for this context; `aiplex dev` stores one while it runs")
		counts.warnings++
	case stored == nil || stored.AccessToken == "":
		_, _ = fmt.Fprintln(out, "  [WARN] Not authenticated — run: aiplex login")
		counts.warnings++
	default:
		refreshable := false
		if ctx, cerr := cfg.Current(); cerr == nil {
			refreshable = stored.RefreshToken != "" && ctx.URL != ""
		}
		line, warn := storedTokenCheck(cfg.CurrentContext, stored, refreshable, local, time.Now())
		_, _ = fmt.Fprintln(out, line)
		if warn {
			counts.warnings++
		}
	}
	fmt.Println()
	return cfg
}

// commandOnPath detects a local tool without running it.
func commandOnPath(name string) bool {
	_, err := commandPath(name)
	return err == nil
}

func commandPath(name string) (string, error) { return exec.LookPath(name) }

func doctorCheckCloud(ctx context.Context, cfg *cliconfig.Config, counts *doctorCounts) {
	fmt.Println("[2/7] Required Tools")
	tools := map[string]string{
		"gcloud":    "GCP CLI",
		"terraform": "Infrastructure",
		"helm":      "Deployment",
		"kubectl":   "Cluster management",
		"docker":    "Local development",
	}
	for tool, purpose := range tools {
		if !commandOnPath(tool) {
			fmt.Printf("  [WARN] %s (%s) — not installed\n", tool, purpose)
			counts.warnings++
		} else {
			fmt.Printf("  [pass] %s\n", tool)
		}
	}
	fmt.Println()

	fmt.Println("[3/7] GCP Project")
	if cfg != nil && cfg.Contexts[cfg.CurrentContext] != nil {
		cc := cfg.Contexts[cfg.CurrentContext]
		if cc.Project != "" {
			out, err := exec.Command("gcloud", "projects", "describe", cc.Project,
				"--format=value(projectId)", "--quiet").Output()
			if err != nil {
				fmt.Printf("  [FAIL] Cannot access project %s\n", cc.Project)
				fmt.Println("    Fix: gcloud auth login && gcloud config set project " + cc.Project)
				counts.issues++
			} else {
				fmt.Printf("  [pass] Project: %s\n", strings.TrimSpace(string(out)))
			}
			toggles, terr := gcpsetup.ReadToggles(filepath.Join(findTerraformDir(), "terraform.tfvars"))
			if terr != nil {
				toggles = gcpsetup.DefaultToggles()
			}
			report, _, perr := runGCPPreflight(ctx, preflightInput{project: cc.Project, toggles: toggles})
			switch {
			case perr != nil:
				fmt.Printf("  [WARN] Permission preflight could not run: %v\n", perr)
				counts.warnings++
			case report.OK:
				fmt.Println("  [pass] Deployer permissions, APIs and billing")
			default:
				for _, f := range report.Failures {
					fmt.Printf("  [WARN] %s\n", f)
				}
				fmt.Println("    Details and the roles to grant: aiplex platform preflight")
				counts.warnings++
			}
		} else {
			fmt.Println("  [SKIP] No project configured")
		}
	}
	fmt.Println()

	fmt.Println("[4/7] Kubernetes Cluster")
	out, err := exec.Command("kubectl", "cluster-info", "--request-timeout=5s").Output()
	if err != nil {
		fmt.Println("  [FAIL] Cannot connect to cluster")
		fmt.Println("    Fix: aiplex platform apply (or: gcloud container clusters get-credentials aiplex)")
		counts.issues++
	} else {
		firstLine := strings.Split(string(out), "\n")[0]
		fmt.Printf("  [pass] %s\n", firstLine)
		nsOut, _ := exec.Command("kubectl", "get", "ns", "aiplex-system",
			"--no-headers", "-o=custom-columns=:.status.phase").Output()
		if strings.TrimSpace(string(nsOut)) == "Active" {
			fmt.Println("  [pass] aiplex-system namespace exists")
		} else {
			fmt.Println("  [WARN] aiplex-system namespace not found — run: aiplex platform apply")
			counts.warnings++
		}
	}
	fmt.Println()
}

func doctorCheckAPI(ctx context.Context, selected target, local, clientOnly bool, counts *doctorCounts) error {
	fmt.Println("[5/7] API Server")
	target := selected.URL
	result := runHealthCheck(newHealthHTTPClient(), strings.TrimRight(target, "/")+"/healthz", "", false, false)
	switch {
	case result.healthy:
		fmt.Printf("  [pass] API healthy (%s)\n", target)
	case result.status != 0:
		fmt.Printf("  [FAIL] API health check failed (%s)\n", result.error)
		counts.issues++
	default:
		fmt.Printf("  [FAIL] Cannot reach %s\n", target)
		if local {
			fmt.Println("    Fix: start the local API with: aiplex dev")
		} else if clientOnly {
			fmt.Println("    Inspect the selected URL with: aiplex config check")
		} else {
			fmt.Println("    Fix: Is the API deployed? Check: aiplex platform status")
		}
		counts.issues++
	}

	c := withoutRedirects(clientForTarget(selected))
	identity, err := c.GetIdentity(ctx)
	var apiErr *aiplex.Error
	switch {
	case err == nil:
		doctorReportIdentity(identity, time.Now(), counts)
		if !clientOnly {
			doctorCheckOperatorDiagnostics(ctx, c, identity, counts)
		}
	case clientOnly && errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden):
		return newCLIError(exitAuth, "identity check failed: "+httpStatusMessage(apiErr.StatusCode), "Check the URL and token source with: aiplex config check")
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized:
		_, _ = fmt.Fprintln(os.Stdout, "  [WARN] Token rejected or not signed in — run: aiplex login")
		counts.warnings++
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden:
		_, _ = fmt.Fprintln(os.Stdout, "  [INFO] Signed in, but this identity lacks the role for the identity lookup")
	default:
		_, _ = fmt.Fprintf(os.Stdout, "  [FAIL] Identity check failed (%s)\n", simplifyError(err))
		counts.issues++
	}
	_, _ = fmt.Fprintln(os.Stdout)
	return nil
}

func doctorCheckOperatorDiagnostics(ctx context.Context, c *aiplex.Client, identity aiplex.IdentityAccess, counts *doctorCounts) {
	if c == nil || counts == nil {
		return
	}
	if !slices.Contains(identity.Roles, "admin") && !slices.Contains(identity.Roles, "deployer") {
		return
	}
	diag, err := c.GetOverviewDiagnostics(ctx)
	if err != nil {
		var apiErr *aiplex.Error
		if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusNotImplemented) {
			return
		}
		_, _ = fmt.Fprintf(os.Stdout, "  [WARN] Operator diagnostics unavailable (%s)\n", simplifyError(err))
		counts.warnings++
		return
	}
	for _, w := range diag.Warnings {
		if w.Remediation != "" {
			_, _ = fmt.Fprintf(os.Stdout, "  [WARN] %s: %s (%s)\n", w.Code, w.Message, w.Remediation)
		} else {
			_, _ = fmt.Fprintf(os.Stdout, "  [WARN] %s: %s\n", w.Code, w.Message)
		}
		counts.warnings++
	}
}

func formatDoctorAuthenticatedLine(identity aiplex.IdentityAccess) string {
	id := identity.Identity
	name := firstNonEmpty(id.Email, id.Subject, id.PrincipalID)
	if name == "" {
		name = "(anonymous: this API admits unauthenticated requests)"
	}
	roles := "none"
	if len(identity.Roles) > 0 {
		roles = strings.Join(identity.Roles, ", ")
	}
	delegated := id.ActorID != "" || id.ActorSubject != ""
	if !delegated && id.AuthorizedParty == "" {
		return fmt.Sprintf("  [pass] Authenticated as %s (roles: %s)", name, roles)
	}
	details := make([]string, 0, 4)
	if id.PrincipalID != "" {
		details = append(details, "principal_id: "+id.PrincipalID)
	}
	if delegated {
		actor := id.ActorID
		if actor == "" {
			actor = "unknown"
		}
		if id.ActorSubject != "" {
			details = append(details, "actor_id: "+actor+" [subject: "+id.ActorSubject+"]")
		} else {
			details = append(details, "actor_id: "+actor)
		}
	}
	if id.AuthorizedParty != "" {
		details = append(details, "oauth_client_id: "+id.AuthorizedParty)
	}
	details = append(details, "roles: "+roles)
	return fmt.Sprintf("  [pass] Authenticated as %s (%s)", name, strings.Join(details, ", "))
}

func doctorReportIdentity(identity aiplex.IdentityAccess, now time.Time, counts *doctorCounts) {
	fmt.Println(formatDoctorAuthenticatedLine(identity))
	if identity.TenantID == "" && identity.TenantUnresolvedReason != "" {
		fmt.Printf("  [WARN] Tenant unresolved: %s\n", formatTenantUnresolvedReason(identity.TenantUnresolvedReason))
		counts.warnings++
	}
	if identity.Identity.GroupsKnown != nil && !*identity.Identity.GroupsKnown {
		fmt.Println("  [WARN] Groups unknown: group membership was not verified for this token")
		counts.warnings++
	}
	if identity.TokenExpiresAt != nil && !identity.TokenExpiresAt.IsZero() {
		exp := identity.TokenExpiresAt.UTC()
		if now.After(exp) {
			fmt.Printf("  [WARN] Verified token expiry: %s\n", formatVerifiedTokenExpiry(exp, now))
			counts.warnings++
		} else {
			fmt.Printf("  [pass] Verified token expiry: %s\n", formatVerifiedTokenExpiry(exp, now))
		}
	}
	if !slices.Contains(identity.Roles, "admin") {
		fmt.Println("  [INFO] Admin role not held: admin-only checks (such as the dashboard) are unavailable to this identity")
	}
}

func doctorCheckCertDNS(cfg *cliconfig.Config, local bool, counts *doctorCounts) {
	fmt.Println("[6/7] Certificate & DNS")
	if local {
		fmt.Println("  [SKIP] Local API")
		fmt.Println()
		return
	}
	if cfg != nil && cfg.Contexts[cfg.CurrentContext] != nil {
		cc := cfg.Contexts[cfg.CurrentContext]
		if cc.Domain != "" {
			client := &http.Client{Timeout: 5 * time.Second}
			httpsURL := fmt.Sprintf("https://%s/healthz", cc.Domain)
			resp, err := client.Get(httpsURL)
			if err != nil {
				errStr := err.Error()
				switch {
				case strings.Contains(errStr, "certificate") || strings.Contains(errStr, "x509"):
					fmt.Println("  [FAIL] SSL certificate invalid or not provisioned")
					fmt.Println("    Fix: Certificate auto-provisions after DNS propagates.")
					fmt.Println("    Check: aiplex platform status")
					counts.issues++
				case strings.Contains(errStr, "no such host"):
					fmt.Println("  [FAIL] DNS not resolving for " + cc.Domain)
					fmt.Println("    Fix: Point domain NS records to Cloud DNS nameservers")
					fmt.Println("    Check: aiplex platform status (shows nameservers)")
					counts.issues++
				default:
					fmt.Printf("  [WARN] HTTPS check failed: %s\n", simplifyError(err))
					counts.warnings++
				}
			} else {
				_ = resp.Body.Close()
				fmt.Printf("  [pass] HTTPS working at %s\n", cc.Domain)
			}
		} else {
			fmt.Println("  [SKIP] No domain configured")
		}
	}
	fmt.Println()
}

func doctorCheckAuthPods(local bool, counts *doctorCounts) {
	fmt.Println("[7/7] Common Issues Check")
	if local {
		fmt.Println("  [SKIP] Local API: Hydra and Kratos are not used by aiplex dev")
		fmt.Println()
		return
	}
	for _, svc := range []struct{ label, name string }{
		{"app.kubernetes.io/name=hydra", "Hydra (OAuth)"},
		{"app.kubernetes.io/name=kratos", "Kratos (Identity)"},
	} {
		out, _ := exec.Command("kubectl", "get", "pods", "-n", "aiplex-system",
			"-l", svc.label, "--no-headers",
			"-o=custom-columns=:.status.phase").Output()
		if strings.TrimSpace(string(out)) == "Running" {
			fmt.Printf("  [pass] %s running\n", svc.name)
		} else if len(out) > 0 {
			fmt.Printf("  [WARN] %s status: %s\n", svc.name, strings.TrimSpace(string(out)))
			counts.warnings++
		}
	}
	fmt.Println()
}

func doctorPrintSummary(local, clientOnly bool, counts doctorCounts) error {
	fmt.Println("════════════════════════════════════════")
	if counts.issues == 0 && counts.warnings == 0 {
		fmt.Println("All checks passed. Your AIPlex setup looks healthy.")
		return nil
	}
	if counts.issues == 0 {
		fmt.Printf("%d warning(s), no critical issues.\n", counts.warnings)
		return nil
	}
	fmt.Printf("%d issue(s), %d warning(s) found.\n", counts.issues, counts.warnings)
	fmt.Println()
	if local {
		fmt.Println("For a local API, run: aiplex dev")
	} else if clientOnly {
		fmt.Println("Check the URL and token source with: aiplex config check")
	} else {
		fmt.Println("Common fix sequence:")
		fmt.Println("  1. aiplex init                 # configure project")
		fmt.Println("  2. aiplex platform apply       # deploy everything")
		fmt.Println("  3. aiplex login                # authenticate")
		fmt.Println("  4. aiplex health               # verify connectivity")
	}
	return fmt.Errorf("%d issue(s) found", counts.issues)
}

// tokenNotYetVerified ends the credentials check's line for a token that is
// present: that check reads the token's source and recorded expiry, and only
// the identity check in [5/7] asks the API whether the token is accepted.
const tokenNotYetVerified = "not yet verified ([5/7] checks it with the API)"

// storedTokenCheck is doctor's line for the token stored for a context, from
// what the credentials file records and without asking the API. It never
// includes any part of the token. refreshable says whether the CLI will try
// to refresh the token on its next request. warn reports a warning.
//
// The recorded expiry is what the CLI wrote when it stored the token, not
// the token's own lifetime, so the line says "recorded expiry". When the
// token is a JWT whose own exp claim (read without verifying it) has passed
// while the recorded expiry has not, the CLI will not refresh it yet, so that
// is a warning too.
func storedTokenCheck(contextName string, entry *cliconfig.TokenEntry, refreshable, local bool, now time.Time) (line string, warn bool) {
	what := "Token stored for context " + contextName
	fix := " — run: aiplex login --context " + contextName
	if local {
		fix = " — restart `aiplex dev`, which stores a new one"
	}
	at := func(t time.Time) string {
		when := t.UTC().Format(time.RFC3339)
		if rel := relTimeFrom(t, now); rel == "just now" || strings.HasPrefix(rel, "in ") || strings.HasSuffix(rel, " ago") {
			when += " (" + rel + ")"
		}
		return when
	}
	recorded, unknown := time.Time{}, ""
	switch exp, err := time.Parse(time.RFC3339, entry.ExpiresAt); {
	case strings.TrimSpace(entry.ExpiresAt) == "":
		unknown = "expiry unknown (none recorded)"
	case err != nil:
		unknown = "expiry unknown (the recorded expiry is not an RFC 3339 time)"
	default:
		recorded = exp
	}
	// The CLI refreshes a stored token only from five minutes before its
	// recorded expiry (resolveTargetOpts).
	if own, ok := jwtExpiry(entry.AccessToken); ok && now.After(own) {
		switch {
		case unknown != "":
			return "  [WARN] " + what + ": the token's own expiry " + at(own) + " has passed (read without verifying it), and the CLI does not refresh a token with no readable recorded expiry" + fix, true
		case now.Before(recorded.Add(-5 * time.Minute)):
			return "  [WARN] " + what + ": the token's own expiry " + at(own) + " has passed (read without verifying it), and the CLI will not refresh it before its recorded expiry " + at(recorded) + fix, true
		}
	}
	switch {
	case unknown != "":
		return "  [pass] " + what + ", " + unknown + ", " + tokenNotYetVerified, false
	case !now.After(recorded):
		return "  [pass] " + what + ", recorded expiry " + at(recorded) + ", " + tokenNotYetVerified, false
	case refreshable:
		return "  [INFO] " + what + ": its recorded expiry " + at(recorded) + " has passed; a refresh token is stored, so the CLI will try to refresh it on its next request (the identity check in [5/7])", false
	default:
		return "  [WARN] " + what + ": its recorded expiry " + at(recorded) + " has passed" + fix, true
	}
}

// isLoopbackURL reports whether raw names a loopback host (a local API).
func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
