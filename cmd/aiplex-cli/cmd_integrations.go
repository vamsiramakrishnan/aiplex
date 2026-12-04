package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/pkg/envoylite"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
)

func mdmCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mdm",
		Short: "Render zero-secret enterprise MDM bundles for developer fleets",
		Long: `Render deterministic, zero-secret enterprise MDM packages (Jamf Pro,
Kandji, Microsoft Intune, FleetDM/osquery, or raw OS system policy files)
for coding harnesses and the loopback aiplex auth token-proxy daemon.`,
		Example: `  aiplex mdm export --target jamf --os macos --access-point eng --base-url https://ai.example.com`,
	}
	cmd.AddCommand(mdmVerifyUserCmd(), mdmExportCmd(), mdmEnrollmentCmd("plan", "Preview system file changes and conflicting existing policy"), mdmEnrollmentCmd("apply", "Apply an approved system-file enrollment"), mdmEnrollmentCmd("verify", "Verify system files against an approved enrollment"))
	return cmd
}

func mdmExportCmd() *cobra.Command {
	var (
		vendor         string
		osTarget       string
		accessPoint    string
		baseURL        string
		contextName    string
		org            string
		defaultModel   string
		tokenAddr      string
		clients        []string
		previousBundle string
		outDir         string
		noBypass       bool
		managedOnly    bool
		telemetryOn    bool
		tokenProxy     bool
	)
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export a zero-secret MDM fleet bundle",
		Example: `  aiplex mdm export --target jamf --os macos --access-point eng --base-url https://ai.example.com --clients claude-code,codex
  aiplex mdm export --target intune --os windows --access-point eng --base-url https://ai.example.com --out-dir ./mdm-intune`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(baseURL) == "" {
				t := resolveTarget()
				baseURL = t.URL
			}
			if strings.TrimSpace(baseURL) == "" {
				return usageError("--base-url is required (or configure a CLI context)", "Pass --base-url https://aiplex.example.com")
			}
			if len(clients) == 0 {
				clients = []string{mdm.ClientClaudeCode, mdm.ClientCodex, mdm.ClientGeminiCLI}
			}
			var previous *mdm.Enrollment
			if previousBundle != "" {
				e, prior, err := readEnrollment(cmd, previousBundle)
				if err != nil {
					return err
				}
				if prior != nil {
					return usageError("export --previous needs the previous enrollment.json")
				}
				previous = &e
			}
			bundle, err := mdm.Render(mdm.Request{
				PreviousEnrollment: previous,
				AccessPointID:      accessPoint,
				BaseURL:            baseURL,
				ContextName:        contextName,
				Organization:       org,
				MDMTarget:          vendor,
				OS:                 osTarget,
				Clients:            clients,
				DefaultModel:       defaultModel,
				TokenProxyAddr:     tokenAddr,
				Guardrails: mdm.Guardrails{
					DisableBypassPermissions: noBypass,
					ManagedPermissionsOnly:   managedOnly,
					ManagedHooksOnly:         managedOnly,
					ManagedMCPServersOnly:    managedOnly,
					EnableTelemetry:          telemetryOn,
					IncludeTokenProxyDaemon:  tokenProxy,
				},
			})
			if err != nil {
				return usageError(err.Error(), "Check --target (jamf|kandji|intune|fleet|files), --os (macos|windows|linux), and --clients")
			}
			if outDir != "" {
				if err := writeArtifactsToDir(outDir, func() []struct{ Path, Content string } {
					out := make([]struct{ Path, Content string }, len(bundle.Artifacts))
					for i, a := range bundle.Artifacts {
						out[i] = struct{ Path, Content string }{Path: a.Path, Content: a.Content}
					}
					return out
				}()); err != nil {
					return err
				}
			}
			if printStructured(cmd, bundle) {
				return nil
			}
			fmt.Printf("Rendered %d MDM artifact(s) for %s (%s) — access point %s\n", len(bundle.Artifacts), bundle.MDMTarget, bundle.OS, bundle.AccessPointID)
			for _, a := range bundle.Artifacts {
				if outDir != "" {
					fmt.Printf("  wrote %s (%s)\n", filepath.Join(outDir, a.Path), a.Format)
				} else {
					fmt.Printf("  %s (%s) — %s\n", a.Path, a.Format, a.Description)
				}
			}
			if outDir == "" {
				fmt.Println("\nPass --out-dir ./mdm-bundle to write files to disk, or -o json to inspect contents.")
			}
			for _, warning := range bundle.Warnings {
				fmt.Fprintf(cmd.OutOrStdout(), "\nNote: %s\n", warning)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "\nRequired activation and verification:")
			for i, step := range bundle.NextSteps {
				fmt.Fprintf(cmd.OutOrStdout(), "  %d. %s\n", i+1, step)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&vendor, "target", mdm.TargetJamf, "MDM platform: jamf, kandji, intune, fleet, or files")
	cmd.Flags().StringVar(&osTarget, "os", mdm.OSMacOS, "Target OS: macos, windows, or linux")
	cmd.Flags().StringVar(&accessPoint, "access-point", "default", "AIPlex access point ID")
	cmd.Flags().StringVar(&baseURL, "base-url", "", "AIPlex public HTTPS URL (defaults to current CLI context)")
	cmd.Flags().StringVar(&contextName, "context-name", "enterprise", "Managed CLI context name")
	cmd.Flags().StringVar(&org, "organization", "AIPlex Enterprise", "Organization name placed in MDM profiles")
	cmd.Flags().StringVar(&defaultModel, "default-model", "", "Optional default model ID")
	cmd.Flags().StringVar(&tokenAddr, "token-proxy-addr", "127.0.0.1:18443", "Loopback listen address for aiplex auth token-proxy")
	cmd.Flags().StringSliceVar(&clients, "clients", nil, "Clients to include (claude-code,codex,gemini-cli,antigravity,antigravity-acp,branchyard)")
	cmd.Flags().StringVar(&previousBundle, "previous", "", "Previous enrollment.json to embed in installers and drift checks")
	cmd.Flags().StringVar(&outDir, "out-dir", "", "Write rendered artifacts under this directory")
	cmd.Flags().BoolVar(&noBypass, "disable-bypass-permissions", true, "Lock out dangerous permission bypass modes")
	cmd.Flags().BoolVar(&managedOnly, "managed-only", true, "Enforce managed-only hooks, MCP servers, and permissions")
	cmd.Flags().BoolVar(&telemetryOn, "telemetry", true, "Point client OTel export at AIPlex /otlp")
	cmd.Flags().BoolVar(&tokenProxy, "token-proxy", true, "Include launchd/systemd/Task Scheduler token-proxy daemon")
	return cmd
}

func envoyliteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "envoylite",
		Short: "Render standalone EnvoyLite or Envoy Gateway edge bundles",
		Long: `Generate fail-closed Envoy v3 bootstrap configs, Docker Compose sidecar
stacks, or Envoy Gateway manifests tuned for AI SSE/WebSocket streaming,
Google Cloud IAP JWT verification, and OpenTelemetry tracing.`,
		Example: `  aiplex envoylite render --mode standalone --upstream http://aiplex-api:8081`,
	}
	cmd.AddCommand(envoyliteRenderCmd())
	return cmd
}

func envoyliteRenderCmd() *cobra.Command {
	var (
		name        string
		mode        string
		listenPort  int
		adminPort   int
		upstream    string
		authzMode   string
		authzUp     string
		enableIAP   bool
		iapAudience string
		enableOTLP  bool
		otlpUp      string
		accessPoint string
		namespace   string
		outDir      string
		requireAP   bool
		extProcUp   string
		extProcMS   int
		extProcMax  int
		extProcResp string
	)
	cmd := &cobra.Command{
		Use:   "render",
		Short: "Render EnvoyLite configuration artifacts",
		Example: `  aiplex envoylite render --mode standalone --upstream http://aiplex-api:8081 --out-dir ./envoy
  aiplex envoylite render --mode docker-compose --upstream http://aiplex-api:8081 --iap --iap-audience /projects/123/global/backendServices/456`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var externalProcessing *envoylite.ExternalProcessing
			if extProcUp != "" {
				externalProcessing = &envoylite.ExternalProcessing{Upstream: extProcUp, TimeoutMS: extProcMS, MaxBodyBytes: extProcMax, ResponseMode: extProcResp}
			} else if cmd.Flags().Changed("ext-proc-timeout-ms") || cmd.Flags().Changed("ext-proc-max-body-bytes") || cmd.Flags().Changed("ext-proc-response-mode") {
				return usageError("external processing options require --ext-proc-upstream", "Set an operator-managed gRPC ext_proc endpoint; this is not a Model Armor REST URL")
			}
			bundle, err := envoylite.Render(envoylite.Request{
				Name:               name,
				Mode:               mode,
				ListenPort:         listenPort,
				AdminPort:          adminPort,
				AIPlexUpstream:     upstream,
				AuthzMode:          authzMode,
				AuthzUpstream:      authzUp,
				EnableIAP:          enableIAP,
				IAPAudience:        iapAudience,
				EnableOTLP:         enableOTLP,
				OTLPEndpoint:       otlpUp,
				AccessPointID:      accessPoint,
				Namespace:          namespace,
				RequireAccessPoint: requireAP,
				ExternalProcessing: externalProcessing,
			})
			if err != nil {
				return usageError(err.Error(), "Check --mode (standalone|docker-compose|envoy-gateway) and --upstream")
			}
			if outDir != "" {
				if err := writeArtifactsToDir(outDir, func() []struct{ Path, Content string } {
					out := make([]struct{ Path, Content string }, len(bundle.Artifacts))
					for i, a := range bundle.Artifacts {
						out[i] = struct{ Path, Content string }{Path: a.Path, Content: a.Content}
					}
					return out
				}()); err != nil {
					return err
				}
			}
			if printStructured(cmd, bundle) {
				return nil
			}
			fmt.Printf("Rendered %d EnvoyLite artifact(s) for mode %s (%s)\n", len(bundle.Artifacts), bundle.Mode, bundle.Name)
			for _, a := range bundle.Artifacts {
				if outDir != "" {
					fmt.Printf("  wrote %s (%s)\n", filepath.Join(outDir, a.Path), a.Format)
				} else {
					fmt.Printf("  %s (%s) — %s\n", a.Path, a.Format, a.Description)
				}
			}
			if outDir == "" {
				fmt.Println("\nPass --out-dir ./envoylite to write files to disk, or -o json to inspect contents.")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "aiplex-edge", "Deployment or Gateway name")
	cmd.Flags().StringVar(&mode, "mode", envoylite.ModeStandalone, "Output mode: standalone, docker-compose, or envoy-gateway")
	cmd.Flags().IntVar(&listenPort, "listen-port", 8080, "Envoy listener port")
	cmd.Flags().IntVar(&adminPort, "admin-port", 9901, "Envoy loopback admin port")
	cmd.Flags().StringVar(&upstream, "upstream", "", "Upstream aiplex-api origin (defaults to localhost:8080, or aiplex-api:8080 in Compose)")
	cmd.Flags().StringVar(&authzMode, "authz-mode", "aiplex-authz", "ext_authz target: aiplex-authz, aiplex-api, or none")
	cmd.Flags().StringVar(&authzUp, "authz-upstream", "", "Upstream ext_authz origin (defaults to API upstream for aiplex-api, localhost:9191 for Rust)")
	cmd.Flags().BoolVar(&enableIAP, "iap", false, "Enable Google Cloud IAP JWT verification filter")
	cmd.Flags().StringVar(&iapAudience, "iap-audience", "", "Required Google Cloud IAP audience when --iap is set")
	cmd.Flags().BoolVar(&enableOTLP, "otlp", false, "Enable Envoy OpenTelemetry tracing export")
	cmd.Flags().StringVar(&otlpUp, "otlp-endpoint", "http://otel-collector:4317", "OTLP gRPC collector address")
	cmd.Flags().StringVar(&accessPoint, "access-point", "", "Optional access point ID for route annotations")
	cmd.Flags().StringVar(&namespace, "namespace", "aiplex-system", "Kubernetes namespace (envoy-gateway mode)")
	cmd.Flags().StringVar(&outDir, "out-dir", "", "Write rendered artifacts under this directory")
	cmd.Flags().BoolVar(&requireAP, "require-access-point", false, "Expose only access-point paths and exact health probes; also requires API-side enforcement")
	cmd.Flags().StringVar(&extProcUp, "ext-proc-upstream", "", "Operator-managed gRPC ext_proc HTTPS origin (HTTP allowed on loopback); requires --require-access-point")
	cmd.Flags().IntVar(&extProcMS, "ext-proc-timeout-ms", 2000, "Deadline for each external processing decision (1..30000 ms)")
	cmd.Flags().IntVar(&extProcMax, "ext-proc-max-body-bytes", 8<<20, "External processing connection buffer limit in bytes (1024..67108864)")
	cmd.Flags().StringVar(&extProcResp, "ext-proc-response-mode", envoylite.ResponseBuffer, "Response inspection: buffer or explicit passthrough_uninspected")
	return cmd
}

func exportCmd() *cobra.Command {
	var outFile string
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export tenant configuration as declarative JSON for GitOps",
		Long: `Snapshot the active tenant's control-plane resources (access points,
budgets, model surfaces, tool connections, agent connections, hook policies,
and alert webhooks) into a deterministic JSON bundle suitable for GitOps diffs.`,
		Example: `  aiplex export
  aiplex export --out ./tenant-snapshot.json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			t := resolveTarget()
			if t.URL == "" {
				return usageError("no AIPlex API URL configured", "Set --url or run: aiplex config set-context")
			}
			hc := &http.Client{Timeout: 20 * time.Second}
			endpoints := map[string]string{
				"access_points":     "/api/v1/access-points",
				"budgets":           "/api/v1/budgets",
				"model_surfaces":    "/api/v1/llm/surfaces",
				"tool_connections":  "/api/v1/mcp/connections",
				"agent_connections": "/api/v1/a2a/connections",
				"hook_policies":     "/api/v1/hooks/policies",
				"alert_webhooks":    "/api/v1/alerts/webhooks",
			}
			bundle := map[string]any{"schema": "aiplex.export/v1"}
			base := strings.TrimRight(t.URL, "/")
			for key, ep := range endpoints {
				req, err := http.NewRequestWithContext(cmd.Context(), http.MethodGet, base+ep, nil)
				if err != nil {
					continue
				}
				if t.Token != "" {
					req.Header.Set("Authorization", "Bearer "+t.Token)
				}
				resp, err := hc.Do(req)
				if err != nil {
					continue
				}
				body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
				resp.Body.Close()
				if readErr == nil && resp.StatusCode == http.StatusOK && json.Valid(body) {
					bundle[key] = json.RawMessage(body)
				}
			}
			encoded, err := json.MarshalIndent(bundle, "", "  ")
			if err != nil {
				return err
			}
			if outFile != "" {
				if err := os.WriteFile(outFile, append(encoded, '\n'), 0o600); err != nil {
					return err
				}
				fmt.Printf("Exported tenant configuration to %s\n", outFile)
				return nil
			}
			fmt.Println(string(encoded))
			return nil
		},
	}
	cmd.Flags().StringVar(&outFile, "out", "", "Write exported JSON snapshot to file (defaults to stdout)")
	return cmd
}

func writeArtifactsToDir(dir string, items []struct{ Path, Content string }) error {
	cleanRoot := filepath.Clean(dir)
	for _, item := range items {
		rel := filepath.Clean(item.Path)
		if filepath.IsAbs(rel) || strings.HasPrefix(rel, "..") {
			return fmt.Errorf("refusing unsafe artifact path %q", item.Path)
		}
		full := filepath.Join(cleanRoot, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(rel, ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(full, []byte(item.Content), mode); err != nil {
			return err
		}
	}
	return nil
}
