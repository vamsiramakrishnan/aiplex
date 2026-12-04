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

	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/internal/gcpsetup"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func doctorCmd() *cobra.Command {
	return &cobra.Command{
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
  - Common permission and networking issues`,
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Println("AIPlex Doctor")
			fmt.Println("════════════════════════════════════════")
			fmt.Println()

			issues := 0
			warnings := 0

			// The API this CLI talks to: --url, AIPLEX_URL, the context, then
			// the default. A loopback API (aiplex dev, make run-local) has no
			// cloud project, cluster, DNS or Hydra to check. Resolved without
			// refreshing the stored token, so the credentials check reports the
			// token as stored; the identity check in [5/7] goes through
			// newClient, which refreshes it once, as every other command does.
			target := resolveTargetOpts(false).URL
			local := isLoopbackURL(target)
			tokenSource := ""
			switch {
			case token != "":
				tokenSource = "--token"
			case os.Getenv("AIPLEX_TOKEN") != "":
				tokenSource = "AIPLEX_TOKEN"
			}

			// 1. CLI config
			fmt.Println("[1/7] CLI Configuration")
			cfg, err := cliconfig.Load()
			switch {
			case err != nil:
				fmt.Println("  [FAIL] Cannot load config — run: aiplex init")
				issues++
			case cfg.CurrentContext == "" && (apiURL != "" || os.Getenv("AIPLEX_URL") != ""):
				fmt.Printf("  [pass] API URL from flag/environment: %s\n", target)
			case cfg.CurrentContext == "" && local:
				fmt.Printf("  [WARN] No active context; using %s. Start a local API with: aiplex dev\n", target)
				warnings++
			case cfg.CurrentContext == "":
				fmt.Println("  [FAIL] No active context — run: aiplex dev (local) or aiplex init (cloud)")
				issues++
			case cfg.Contexts[cfg.CurrentContext] == nil:
				fmt.Printf("  [FAIL] The current context %q is not defined in config.json — run: aiplex config use-context <name> (aiplex config show lists them)\n", cfg.CurrentContext)
				issues++
			default:
				ctx := cfg.Contexts[cfg.CurrentContext]
				fmt.Printf("  [pass] Context: %s → %s\n", cfg.CurrentContext, ctx.URL)
				if ctx.Project == "" && !local {
					fmt.Println("  [WARN] No GCP project set — run: aiplex config set-context <name> --project <id>")
					warnings++
				}
			}

			// Credentials: where the token comes from and what the credentials
			// file records about it. Nothing here asks the API, so nothing here
			// says "Authenticated"; the identity check in [5/7] does.
			out := cmd.OutOrStdout()
			creds, err := cliconfig.LoadCredentials()
			var stored *cliconfig.TokenEntry
			if err == nil && cfg != nil {
				stored = creds.GetToken(cfg.CurrentContext)
			}
			switch {
			case tokenSource != "":
				fmt.Fprintf(out, "  [pass] Token from %s, %s\n", tokenSource, tokenNotYetVerified)
			case err != nil || cfg == nil:
				fmt.Fprintln(out, "  [WARN] No credentials file")
				warnings++
			case (stored == nil || stored.AccessToken == "") && local:
				fmt.Fprintln(out, "  [WARN] No token for this context; `aiplex dev` stores one while it runs")
				warnings++
			case stored == nil || stored.AccessToken == "":
				fmt.Fprintln(out, "  [WARN] Not authenticated — run: aiplex login")
				warnings++
			default:
				// The CLI refreshes a stored token when a refresh token is
				// stored and the context has a URL (resolveTargetOpts).
				refreshable := false
				if ctx, cerr := cfg.Current(); cerr == nil {
					refreshable = stored.RefreshToken != "" && ctx.URL != ""
				}
				line, warn := storedTokenCheck(cfg.CurrentContext, stored, refreshable, local, time.Now())
				fmt.Fprintln(out, line)
				if warn {
					warnings++
				}
			}
			fmt.Println()
			if local {
				fmt.Println("[2-4/7] Tools, GCP project, Kubernetes")
				fmt.Println("  [SKIP] Local API: cloud tooling, project and cluster checks do not apply")
				fmt.Println()
			}

			if !local {
				// 2. Tool dependencies
				fmt.Println("[2/7] Required Tools")
				tools := map[string]string{
					"gcloud":    "GCP CLI",
					"terraform": "Infrastructure",
					"helm":      "Deployment",
					"kubectl":   "Cluster management",
					"docker":    "Local development",
				}
				for tool, purpose := range tools {
					if _, err := exec.LookPath(tool); err != nil {
						fmt.Printf("  [WARN] %s (%s) — not installed\n", tool, purpose)
						warnings++
					} else {
						fmt.Printf("  [pass] %s\n", tool)
					}
				}
				fmt.Println()

				// 3. GCP project
				fmt.Println("[3/7] GCP Project")
				if cfg != nil && cfg.Contexts[cfg.CurrentContext] != nil {
					ctx := cfg.Contexts[cfg.CurrentContext]
					if ctx.Project != "" {
						out, err := exec.Command("gcloud", "projects", "describe", ctx.Project,
							"--format=value(projectId)", "--quiet").Output()
						if err != nil {
							fmt.Printf("  [FAIL] Cannot access project %s\n", ctx.Project)
							fmt.Println("    Fix: gcloud auth login && gcloud config set project " + ctx.Project)
							issues++
						} else {
							fmt.Printf("  [pass] Project: %s\n", strings.TrimSpace(string(out)))
						}

						// Deployer permissions, APIs and billing: the same table and
						// check as aiplex platform preflight. Advisory here: the
						// platform may have been deployed by someone else.
						toggles, terr := gcpsetup.ReadToggles(filepath.Join(findTerraformDir(), "terraform.tfvars"))
						if terr != nil {
							toggles = gcpsetup.DefaultToggles()
						}
						report, _, perr := runGCPPreflight(cmd.Context(), preflightInput{project: ctx.Project, toggles: toggles})
						switch {
						case perr != nil:
							fmt.Printf("  [WARN] Permission preflight could not run: %v\n", perr)
							warnings++
						case report.OK:
							fmt.Println("  [pass] Deployer permissions, APIs and billing")
						default:
							for _, f := range report.Failures {
								fmt.Printf("  [WARN] %s\n", f)
							}
							fmt.Println("    Details and the roles to grant: aiplex platform preflight")
							warnings++
						}
					} else {
						fmt.Println("  [SKIP] No project configured")
					}
				}
				fmt.Println()

				// 4. Kubernetes
				fmt.Println("[4/7] Kubernetes Cluster")
				out, err := exec.Command("kubectl", "cluster-info", "--request-timeout=5s").Output()
				if err != nil {
					fmt.Println("  [FAIL] Cannot connect to cluster")
					fmt.Println("    Fix: aiplex platform apply (or: gcloud container clusters get-credentials aiplex)")
					issues++
				} else {
					firstLine := strings.Split(string(out), "\n")[0]
					fmt.Printf("  [pass] %s\n", firstLine)

					// Check aiplex namespace
					nsOut, _ := exec.Command("kubectl", "get", "ns", "aiplex-system",
						"--no-headers", "-o=custom-columns=:.status.phase").Output()
					if strings.TrimSpace(string(nsOut)) == "Active" {
						fmt.Println("  [pass] aiplex-system namespace exists")
					} else {
						fmt.Println("  [WARN] aiplex-system namespace not found — run: aiplex platform apply")
						warnings++
					}
				}
				fmt.Println()

			}

			// 5. API connectivity
			fmt.Println("[5/7] API Server")
			{
				url := target

				client := &http.Client{Timeout: 5 * time.Second}
				resp, err := client.Get(url + "/healthz")
				if err != nil {
					fmt.Printf("  [FAIL] Cannot reach %s\n", url)
					if local {
						fmt.Println("    Fix: start the local API with: aiplex dev")
					} else {
						fmt.Println("    Fix: Is the API deployed? Check: aiplex platform status")
					}
					issues++
				} else {
					resp.Body.Close()
					fmt.Printf("  [pass] API healthy (%s)\n", url)
				}

				// Try an authenticated request. whoami answers for any signed-in
				// identity; the dashboard is admin-only and says nothing about
				// whether the token works.
				c := withoutRedirects(newClient())
				identity, err := c.GetIdentity(context.Background())
				var apiErr *aiplex.Error
				switch {
				case err == nil:
					name := identity.Identity.Email
					if name == "" {
						name = identity.Identity.Subject
					}
					if name == "" {
						name = "(anonymous: this API admits unauthenticated requests)"
					}
					roles := "none"
					if len(identity.Roles) > 0 {
						roles = strings.Join(identity.Roles, ", ")
					}
					fmt.Printf("  [pass] Authenticated as %s (roles: %s)\n", name, roles)
					if !slices.Contains(identity.Roles, "admin") {
						fmt.Println("  [INFO] Admin role not held: admin-only checks (such as the dashboard) are unavailable to this identity")
					}
				case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized:
					fmt.Println("  [WARN] Token rejected or not signed in — run: aiplex login")
					warnings++
				case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden:
					fmt.Println("  [INFO] Signed in, but this identity lacks the role for the identity lookup")
				default:
					// A 5xx, a connection error or any other answer: the API is not
					// giving a usable identity answer, which is a failure.
					fmt.Printf("  [FAIL] Identity check failed (%s)\n", simplifyError(err))
					issues++
				}
			}
			fmt.Println()

			// 6. Cert/DNS
			fmt.Println("[6/7] Certificate & DNS")
			if local {
				fmt.Println("  [SKIP] Local API")
			} else if cfg != nil && cfg.Contexts[cfg.CurrentContext] != nil {
				ctx := cfg.Contexts[cfg.CurrentContext]
				if ctx.Domain != "" {
					// Try HTTPS
					client := &http.Client{Timeout: 5 * time.Second}
					httpsURL := fmt.Sprintf("https://%s/healthz", ctx.Domain)
					resp, err := client.Get(httpsURL)
					if err != nil {
						errStr := err.Error()
						if strings.Contains(errStr, "certificate") || strings.Contains(errStr, "x509") {
							fmt.Println("  [FAIL] SSL certificate invalid or not provisioned")
							fmt.Println("    Fix: Certificate auto-provisions after DNS propagates.")
							fmt.Println("    Check: aiplex platform status")
							issues++
						} else if strings.Contains(errStr, "no such host") {
							fmt.Println("  [FAIL] DNS not resolving for " + ctx.Domain)
							fmt.Println("    Fix: Point domain NS records to Cloud DNS nameservers")
							fmt.Println("    Check: aiplex platform status (shows nameservers)")
							issues++
						} else {
							fmt.Printf("  [WARN] HTTPS check failed: %s\n", simplifyError(err))
							warnings++
						}
					} else {
						resp.Body.Close()
						fmt.Printf("  [pass] HTTPS working at %s\n", ctx.Domain)
					}
				} else {
					fmt.Println("  [SKIP] No domain configured")
				}
			}
			fmt.Println()

			// 7. Common issues
			fmt.Println("[7/7] Common Issues Check")
			if local {
				fmt.Println("  [SKIP] Local API: Hydra and Kratos are not used by aiplex dev")
			} else {
				// Check if Hydra pods are running
				hydraOut, _ := exec.Command("kubectl", "get", "pods", "-n", "aiplex-system",
					"-l", "app.kubernetes.io/name=hydra", "--no-headers",
					"-o=custom-columns=:.status.phase").Output()
				if strings.TrimSpace(string(hydraOut)) == "Running" {
					fmt.Println("  [pass] Hydra (OAuth) running")
				} else if len(hydraOut) > 0 {
					fmt.Printf("  [WARN] Hydra status: %s\n", strings.TrimSpace(string(hydraOut)))
					warnings++
				}

				kratosOut, _ := exec.Command("kubectl", "get", "pods", "-n", "aiplex-system",
					"-l", "app.kubernetes.io/name=kratos", "--no-headers",
					"-o=custom-columns=:.status.phase").Output()
				if strings.TrimSpace(string(kratosOut)) == "Running" {
					fmt.Println("  [pass] Kratos (Identity) running")
				} else if len(kratosOut) > 0 {
					fmt.Printf("  [WARN] Kratos status: %s\n", strings.TrimSpace(string(kratosOut)))
					warnings++
				}
			}
			fmt.Println()

			// Summary
			fmt.Println("════════════════════════════════════════")
			if issues == 0 && warnings == 0 {
				fmt.Println("All checks passed. Your AIPlex setup looks healthy.")
			} else if issues == 0 {
				fmt.Printf("%d warning(s), no critical issues.\n", warnings)
			} else {
				fmt.Printf("%d issue(s), %d warning(s) found.\n", issues, warnings)
				fmt.Println()
				if local {
					fmt.Println("For a local API, run: aiplex dev")
				} else {
					fmt.Println("Common fix sequence:")
					fmt.Println("  1. aiplex init                 # configure project")
					fmt.Println("  2. aiplex platform apply       # deploy everything")
					fmt.Println("  3. aiplex login                # authenticate")
					fmt.Println("  4. aiplex health               # verify connectivity")
				}
				return fmt.Errorf("%d issue(s) found", issues)
			}

			return nil
		},
	}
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
