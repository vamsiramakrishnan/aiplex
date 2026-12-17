package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/envoylite"
	"github.com/vamsiramakrishnan/aiplex/pkg/mdm"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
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
	cmd.AddCommand(mdmVerifyUserCmd(), mdmExportCmd(), mdmHubEnterpriseCmd(), mdmEnrollmentCmd("plan", "Preview system file changes and conflicting existing policy"), mdmEnrollmentCmd("apply", "Apply an approved system-file enrollment"), mdmEnrollmentCmd("verify", "Verify system files against an approved enrollment"))
	return cmd
}

type mdmExportOpts struct {
	vendor                    string
	osTarget                  string
	accessPoint               string
	baseURL                   string
	contextName               string
	org                       string
	defaultModel              string
	group                     string
	groupProvider             string
	modelDiscovery            string
	pinnedClientModels        []string
	tokenAddr                 string
	clients                   []string
	previousBundle            string
	outDir                    string
	noBypass                  bool
	managedOnly               bool
	telemetryOn               bool
	tokenProxy                bool
	allowedWorkspaceDomains   []string
	proxyPacURL               string
	blockUnmanagedAntigravity bool
	extensionID               string
	extensionUpdateURL        string
	egressCalloutURL          string
	managedOrigins            []string
	flashLiteModel            string
}

func mdmExportCmd() *cobra.Command {
	var opts mdmExportOpts
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export a zero-secret MDM fleet bundle",
		Example: `  aiplex mdm export --target jamf --os macos --access-point eng --base-url https://ai.example.com --clients claude-code,codex
  aiplex mdm export --target intune --os windows --access-point eng --base-url https://ai.example.com --clients antigravity-web --allowed-workspace-domains corp.example.com --out-dir ./mdm-intune`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runMDMExport(cmd, opts)
		},
	}
	registerMDMExportFlags(cmd, &opts)
	return cmd
}

func registerMDMExportFlags(cmd *cobra.Command, opts *mdmExportOpts) {
	cmd.Flags().StringVar(&opts.vendor, "target", mdm.TargetJamf, "MDM platform: jamf, kandji, intune, fleet, or files")
	cmd.Flags().StringVar(&opts.osTarget, "os", mdm.OSMacOS, "Target OS: macos, windows, or linux")
	cmd.Flags().StringVar(&opts.accessPoint, "access-point", "default", "AIPlex access point ID")
	cmd.Flags().StringVar(&opts.baseURL, "base-url", "", "AIPlex public HTTPS URL (defaults to current CLI context)")
	cmd.Flags().StringVar(&opts.contextName, "context-name", "enterprise", "Managed CLI context name")
	cmd.Flags().StringVar(&opts.org, "organization", "AIPlex Enterprise", "Organization name placed in MDM profiles")
	cmd.Flags().StringVar(&opts.defaultModel, "default-model", "", "Optional default model ID")
	cmd.Flags().StringVar(&opts.flashLiteModel, "flash-lite-model", "", "Optional Flash Lite tier model ID")
	cmd.Flags().StringVar(&opts.group, "group", "", "Project policy-allowed models for a verified caller group")
	cmd.Flags().StringVar(&opts.groupProvider, "group-provider", "", groupProviderHelp)
	cmd.Flags().StringVar(&opts.modelDiscovery, "model-discovery", "", "Antigravity model discovery mode: static (emit models.list) or dynamic (omit models.list for /v1beta/models discovery)")
	cmd.Flags().StringSliceVar(&opts.pinnedClientModels, "pinned-client-model", nil, "Lightweight/fast-tier models pinned by the client that must remain permitted by access policy")
	cmd.Flags().StringVar(&opts.tokenAddr, "token-proxy-addr", mdm.DefaultTokenProxyAddr, "Loopback listen address for aiplex auth token-proxy")
	cmd.Flags().StringSliceVar(&opts.clients, "clients", nil, "Clients to include (claude-code,codex,gemini-cli,antigravity,antigravity-acp,antigravity-web,chrome-enterprise,edge-enterprise,branchyard)")
	cmd.Flags().StringVar(&opts.previousBundle, "previous", "", "Previous enrollment.json to embed in installers and drift checks")
	cmd.Flags().StringVar(&opts.outDir, "out-dir", "", "Write rendered artifacts under this directory")
	cmd.Flags().BoolVar(&opts.noBypass, "disable-bypass-permissions", true, "Lock out dangerous permission bypass modes")
	cmd.Flags().BoolVar(&opts.managedOnly, "managed-only", true, "Enforce managed-only hooks, MCP servers, and permissions")
	cmd.Flags().BoolVar(&opts.telemetryOn, "telemetry", true, "Point client OTel export at AIPlex /otlp")
	cmd.Flags().BoolVar(&opts.tokenProxy, "token-proxy", true, "Include launchd/systemd/Task Scheduler token-proxy daemon")
	cmd.Flags().StringSliceVar(&opts.allowedWorkspaceDomains, "allowed-workspace-domains", nil, "Workspace domains permitted for hosted browser sign-in (Chrome/Edge AllowedDomainsForApps)")
	cmd.Flags().StringVar(&opts.proxyPacURL, "proxy-pac-url", "", "Corporate forward-proxy / SWP PAC URL for managed Chrome/Edge")
	cmd.Flags().BoolVar(&opts.blockUnmanagedAntigravity, "block-unmanaged-antigravity-web", false, "Disable guest/incognito profiles and restrict unmanaged antigravity.google browser access")
	cmd.Flags().StringVar(&opts.extensionID, "extension-id", "", "32-character Chrome/Edge companion extension ID to force-install")
	cmd.Flags().StringVar(&opts.extensionUpdateURL, "extension-update-url", "", "HTTPS update URL for force-installed companion extension (requires --extension-id)")
	cmd.Flags().StringVar(&opts.egressCalloutURL, "egress-callout-url", "", "AIPlex egress callout base URL for companion extension managed storage")
	cmd.Flags().StringSliceVar(&opts.managedOrigins, "managed-origins", nil, "Exact canonical HTTPS/loopback origins allowed for browser companion extension runtime_allowed_hosts")
}

func runMDMExport(cmd *cobra.Command, opts mdmExportOpts) error {
	if opts.groupProvider != "" && opts.group == "" {
		return usageError("--group-provider applies to --group", "Pass --group <name> or omit --group-provider")
	}
	if strings.TrimSpace(opts.baseURL) == "" {
		opts.baseURL = resolveTarget().URL
	}
	if strings.TrimSpace(opts.baseURL) == "" {
		return usageError("--base-url is required (or configure a CLI context)", "Pass --base-url https://aiplex.example.com")
	}
	if len(opts.clients) == 0 {
		opts.clients = []string{mdm.ClientClaudeCode, mdm.ClientCodex, mdm.ClientGeminiCLI}
	}
	allowedModels, groupSource, policyWarnings, groupNote, err := resolveMDMGroupPolicy(cmd, &opts)
	if err != nil {
		return err
	}
	previous, err := loadPreviousMDMEnrollment(cmd, opts.previousBundle)
	if err != nil {
		return err
	}
	var modelTiers *mdm.ModelTiers
	if v := strings.TrimSpace(opts.flashLiteModel); v != "" {
		modelTiers = &mdm.ModelTiers{FlashLite: v}
	}
	bundle, err := mdm.Render(mdm.Request{
		PreviousEnrollment: previous,
		AccessPointID:      opts.accessPoint,
		BaseURL:            opts.baseURL,
		ContextName:        opts.contextName,
		Organization:       opts.org,
		MDMTarget:          opts.vendor,
		OS:                 opts.osTarget,
		Clients:            opts.clients,
		DefaultModel:       opts.defaultModel,
		ModelTiers:         modelTiers,
		Group:              strings.TrimSpace(opts.group),
		GroupSource:        groupSource,
		AllowedModels:      allowedModels,
		ModelDiscovery:     strings.TrimSpace(opts.modelDiscovery),
		PinnedClientModels: opts.pinnedClientModels,
		TokenProxyAddr:     opts.tokenAddr,
		BrowserPolicy:      buildMDMBrowserPolicy(cmd, opts),
		Guardrails: mdm.Guardrails{
			DisableBypassPermissions: opts.noBypass,
			ManagedPermissionsOnly:   opts.managedOnly,
			ManagedHooksOnly:         opts.managedOnly,
			ManagedMCPServersOnly:    opts.managedOnly,
			EnableTelemetry:          opts.telemetryOn,
			IncludeTokenProxyDaemon:  opts.tokenProxy,
		},
	})
	if err != nil {
		return usageError(err.Error(), "Check --target (jamf|kandji|intune|fleet|files), --os (macos|windows|linux), --clients, and --model-discovery (static|dynamic)")
	}
	bundle.Warnings = append(bundle.Warnings, policyWarnings...)
	if opts.outDir != "" {
		if err := writeMDMArtifacts(opts.outDir, bundle.Artifacts); err != nil {
			return err
		}
	}
	if printStructured(cmd, bundle) {
		return nil
	}
	printMDMExportSummary(cmd, opts.outDir, groupNote, bundle)
	return nil
}

func resolveMDMGroupPolicy(cmd *cobra.Command, opts *mdmExportOpts) (allowedModels []string, groupSource string, warnings []string, groupNote string, err error) {
	if strings.TrimSpace(opts.group) == "" {
		return nil, "", nil, "", nil
	}
	apiClient := newClient()
	ms, err := resolveMemberSource(cmd.Context(), apiClient, opts.groupProvider, "--group")
	if err != nil {
		return nil, "", nil, "", err
	}
	ref := ms.group(opts.group)
	proj, err := apiClient.ProjectPolicies(cmd.Context(), aiplex.AccessPolicyProjectRequest{
		AccessPointID: opts.accessPoint,
		Group:         accesspolicy.GroupRef{Source: ref.Source, ID: ref.ID},
	})
	if err != nil {
		return nil, "", nil, "", fmt.Errorf("project policies for group %q: %w", opts.group, err)
	}
	agy := clientplex.ProjectAntigravityModels(*proj)
	if opts.defaultModel != "" && !slices.Contains(agy.AllowedModels, opts.defaultModel) {
		return nil, "", nil, "", usageError(fmt.Sprintf("--default-model %q is denied by access policy for group %q", opts.defaultModel, opts.group), "Pick an allowed model or omit --default-model")
	}
	if missing := clientplex.MissingPinnedModels(agy.AllowedModels, opts.pinnedClientModels); len(missing) > 0 {
		return nil, "", nil, "", usageError(
			fmt.Sprintf("--pinned-client-model %s is denied or missing by access policy for group %q", strings.Join(missing, ", "), opts.group),
			"Permit pinned lightweight/fast-tier models in access policy so client background operations do not 403",
		)
	}
	if opts.defaultModel == "" {
		opts.defaultModel = agy.DefaultModel
	}
	return agy.AllowedModels, ref.Source, agy.Warnings, ms.note("Groups"), nil
}

func loadPreviousMDMEnrollment(cmd *cobra.Command, previousBundle string) (*mdm.Enrollment, error) {
	if previousBundle == "" {
		return nil, nil
	}
	e, prior, err := readEnrollment(cmd, previousBundle)
	if err != nil {
		return nil, err
	}
	if prior != nil {
		return nil, usageError("export --previous needs the previous enrollment.json")
	}
	return &e, nil
}

func buildMDMBrowserPolicy(cmd *cobra.Command, opts mdmExportOpts) *mdm.BrowserMDMPolicy {
	if !anyFlagChanged(cmd.Flags(),
		"allowed-workspace-domains",
		"proxy-pac-url",
		"block-unmanaged-antigravity-web",
		"extension-id",
		"extension-update-url",
		"egress-callout-url",
		"managed-origins",
	) {
		return nil
	}
	return &mdm.BrowserMDMPolicy{
		AllowedWorkspaceDomains:      opts.allowedWorkspaceDomains,
		ProxyPacURL:                  opts.proxyPacURL,
		BlockUnmanagedAntigravityWeb: opts.blockUnmanagedAntigravity,
		ExtensionID:                  opts.extensionID,
		ExtensionUpdateURL:           opts.extensionUpdateURL,
		EgressCalloutURL:             opts.egressCalloutURL,
		ManagedOrigins:               opts.managedOrigins,
	}
}

func writeMDMArtifacts(outDir string, artifacts []mdm.Artifact) error {
	out := make([]struct{ Path, Content string }, len(artifacts))
	for i, a := range artifacts {
		out[i] = struct{ Path, Content string }{Path: a.Path, Content: a.Content}
	}
	return writeArtifactsToDir(outDir, out)
}

func printMDMExportSummary(cmd *cobra.Command, outDir, groupNote string, bundle mdm.Bundle) {
	fmt.Printf("Rendered %d MDM artifact(s) for %s (%s) — access point %s\n", len(bundle.Artifacts), bundle.MDMTarget, bundle.OS, bundle.AccessPointID)
	for _, a := range bundle.Artifacts {
		if outDir != "" {
			fmt.Printf("  wrote %s (%s)\n", filepath.Join(outDir, a.Path), a.Format)
		} else {
			fmt.Printf("  %s (%s) — %s\n", a.Path, a.Format, a.Description)
		}
	}
	if groupNote != "" {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "\n"+groupNote)
	}
	if outDir == "" {
		fmt.Println("\nPass --out-dir ./mdm-bundle to write files to disk, or -o json to inspect contents.")
	}
	for _, warning := range bundle.Warnings {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "\nNote: %s\n", warning)
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), "\nRequired activation and verification:")
	for i, step := range bundle.NextSteps {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "  %d. %s\n", i+1, step)
	}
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

type envoyliteRenderOpts struct {
	name                       string
	mode                       string
	listenPort                 int
	adminPort                  int
	upstream                   string
	authzMode                  string
	authzUp                    string
	enableIAP                  bool
	iapAudience                string
	enableOTLP                 bool
	otlpUp                     string
	accessPoint                string
	namespace                  string
	outDir                     string
	requireAP                  bool
	allowEgressCallout         bool
	browserOrigins             []string
	extProcUp                  string
	extProcMS                  int
	extProcMax                 int
	extProcResp                string
	egressProxyExtProcUp       string
	egressProxyExtAuthzUp      string
	egressProxyDownstreamMTLS  bool
	egressProxyTimeoutMS       int
	egressProxyMaxBodyBytes    int
	egressProxyStreamIdleSec   int
	egressProxyExemptAuthHosts []string
	egressProxyGovernedHosts   []string
	egressProxyIdentityHeader  string
}

func envoyliteRenderCmd() *cobra.Command {
	var opts envoyliteRenderOpts
	cmd := &cobra.Command{
		Use:   "render",
		Short: "Render EnvoyLite configuration artifacts",
		Example: `  aiplex envoylite render --mode standalone --upstream http://aiplex-api:8081 --out-dir ./envoy
  aiplex envoylite render --mode docker-compose --upstream http://aiplex-api:8081 --iap --iap-audience /projects/123/global/backendServices/456
  aiplex envoylite render --mode standalone --egress-proxy-ext-proc-upstream https://egress-extproc.internal:9443 --out-dir ./envoy-egress`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runEnvoyLiteRender(cmd, opts)
		},
	}
	registerEnvoyLiteRenderFlags(cmd, &opts)
	return cmd
}

func registerEnvoyLiteRenderFlags(cmd *cobra.Command, opts *envoyliteRenderOpts) {
	cmd.Flags().StringVar(&opts.name, "name", "aiplex-edge", "Deployment or Gateway name")
	cmd.Flags().StringVar(&opts.mode, "mode", envoylite.ModeStandalone, "Output mode: standalone, docker-compose, or envoy-gateway")
	cmd.Flags().IntVar(&opts.listenPort, "listen-port", 8080, "Envoy listener port")
	cmd.Flags().IntVar(&opts.adminPort, "admin-port", 9901, "Envoy loopback admin port")
	cmd.Flags().StringVar(&opts.upstream, "upstream", "", "Upstream aiplex-api origin (defaults to localhost:8080, or aiplex-api:8080 in Compose)")
	cmd.Flags().StringVar(&opts.authzMode, "authz-mode", "aiplex-authz", "ext_authz target: aiplex-authz, aiplex-api, or none")
	cmd.Flags().StringVar(&opts.authzUp, "authz-upstream", "", "Upstream ext_authz origin (defaults to API upstream for aiplex-api, localhost:9191 for Rust)")
	cmd.Flags().BoolVar(&opts.enableIAP, "iap", false, "Enable Google Cloud IAP JWT verification filter")
	cmd.Flags().StringVar(&opts.iapAudience, "iap-audience", "", "Required Google Cloud IAP audience when --iap is set")
	cmd.Flags().BoolVar(&opts.enableOTLP, "otlp", false, "Enable Envoy OpenTelemetry tracing export")
	cmd.Flags().StringVar(&opts.otlpUp, "otlp-endpoint", "http://otel-collector:4317", "OTLP gRPC collector address")
	cmd.Flags().StringVar(&opts.accessPoint, "access-point", "", "Optional access point ID for route annotations")
	cmd.Flags().StringVar(&opts.namespace, "namespace", "aiplex-system", "Kubernetes namespace (envoy-gateway mode)")
	cmd.Flags().StringVar(&opts.outDir, "out-dir", "", "Write rendered artifacts under this directory")
	cmd.Flags().BoolVar(&opts.requireAP, "require-access-point", false, "Expose only access-point paths and exact health probes; also requires API-side enforcement")
	cmd.Flags().BoolVar(&opts.allowEgressCallout, "allow-egress-callout", false, "Expose /api/v1/egress/ alongside access points when --require-access-point is set (standalone and docker-compose modes)")
	cmd.Flags().StringSliceVar(&opts.browserOrigins, "browser-origins", nil, "Exact canonical browser origins permitted for CORS and OPTIONS preflight (HTTPS, or loopback HTTP)")
	cmd.Flags().StringVar(&opts.extProcUp, "ext-proc-upstream", "", "Operator-managed gRPC ext_proc HTTPS origin (HTTP allowed on loopback); requires --require-access-point")
	cmd.Flags().IntVar(&opts.extProcMS, "ext-proc-timeout-ms", 2000, "Deadline for each external processing decision (1..30000 ms)")
	cmd.Flags().IntVar(&opts.extProcMax, "ext-proc-max-body-bytes", 8<<20, "External processing connection buffer limit in bytes (1024..67108864)")
	cmd.Flags().StringVar(&opts.extProcResp, "ext-proc-response-mode", envoylite.ResponseBuffer, "Response inspection: buffer or explicit passthrough_uninspected")
	cmd.Flags().StringVar(&opts.egressProxyExtProcUp, "egress-proxy-ext-proc-upstream", "", "Operator-managed gRPC aiplex-egress-extproc HTTPS origin (HTTP allowed on loopback) for forward-proxy egress")
	cmd.Flags().BoolVar(&opts.egressProxyDownstreamMTLS, "egress-proxy-downstream-mtls", false, "Require client certificates on the standalone egress listener (mount tls.crt, tls.key and ca.crt under /etc/envoy/mtls)")
	cmd.Flags().StringVar(&opts.egressProxyExtAuthzUp, "egress-proxy-ext-authz-upstream", "", "Trusted gRPC identity service receiving the Authorization header for explicitly governed Business AI Code hosts (HTTPS or loopback)")
	cmd.Flags().IntVar(&opts.egressProxyTimeoutMS, "egress-proxy-timeout-ms", 5000, "Deadline for each egress ext_proc decision in forward-proxy mode (1..30000 ms)")
	cmd.Flags().IntVar(&opts.egressProxyMaxBodyBytes, "egress-proxy-max-request-body-bytes", 8<<20, "Egress forward-proxy connection buffer limit in bytes (1024..67108864)")
	cmd.Flags().IntVar(&opts.egressProxyStreamIdleSec, "egress-proxy-stream-idle-timeout-seconds", 1800, "Egress forward-proxy SSE stream idle timeout in seconds (60..86400)")
	cmd.Flags().StringSliceVar(&opts.egressProxyExemptAuthHosts, "egress-proxy-exempt-auth-hosts", nil, "Auth/token DNS hostnames bypassing ext_proc payload inspection in forward-proxy egress mode")
	cmd.Flags().StringSliceVar(&opts.egressProxyGovernedHosts, "egress-proxy-governed-hosts", nil, "Outbound AI provider DNS hostnames governed by ext_proc in forward-proxy egress mode")
	cmd.Flags().StringVar(&opts.egressProxyIdentityHeader, "egress-proxy-identity-header", "", "Optional non-credential caller identity header forwarded to and stripped by egress ext_proc")
}

func runEnvoyLiteRender(cmd *cobra.Command, opts envoyliteRenderOpts) error {
	req, err := buildEnvoyLiteRequest(cmd, opts)
	if err != nil {
		return err
	}
	bundle, err := envoylite.Render(req)
	if err != nil {
		return usageError(err.Error(), "Check --mode (standalone|docker-compose|envoy-gateway) and --upstream")
	}
	if opts.outDir != "" {
		out := make([]struct{ Path, Content string }, len(bundle.Artifacts))
		for i, a := range bundle.Artifacts {
			out[i] = struct{ Path, Content string }{Path: a.Path, Content: a.Content}
		}
		if err := writeArtifactsToDir(opts.outDir, out); err != nil {
			return err
		}
	}
	if printStructured(cmd, bundle) {
		return nil
	}
	fmt.Printf("Rendered %d EnvoyLite artifact(s) for mode %s (%s)\n", len(bundle.Artifacts), bundle.Mode, bundle.Name)
	for _, a := range bundle.Artifacts {
		if opts.outDir != "" {
			fmt.Printf("  wrote %s (%s)\n", filepath.Join(opts.outDir, a.Path), a.Format)
		} else {
			fmt.Printf("  %s (%s) — %s\n", a.Path, a.Format, a.Description)
		}
	}
	if opts.outDir == "" {
		fmt.Println("\nPass --out-dir ./envoylite to write files to disk, or -o json to inspect contents.")
	}
	return nil
}

func buildEnvoyLiteRequest(cmd *cobra.Command, opts envoyliteRenderOpts) (envoylite.Request, error) {
	var externalProcessing *envoylite.ExternalProcessing
	if opts.extProcUp != "" {
		externalProcessing = &envoylite.ExternalProcessing{
			Upstream:     opts.extProcUp,
			TimeoutMS:    opts.extProcMS,
			MaxBodyBytes: opts.extProcMax,
			ResponseMode: opts.extProcResp,
		}
	} else if anyFlagChanged(cmd.Flags(), "ext-proc-timeout-ms", "ext-proc-max-body-bytes", "ext-proc-response-mode") {
		return envoylite.Request{}, usageError("external processing options require --ext-proc-upstream", "Set an operator-managed gRPC ext_proc endpoint; this is not a Model Armor REST URL")
	}

	var egressProxy *envoylite.EgressProxy
	if cmd.Flags().Changed("egress-proxy-ext-authz-upstream") && opts.egressProxyExtAuthzUp == "" {
		return envoylite.Request{}, usageError("empty --egress-proxy-ext-authz-upstream", "Set the trusted gRPC identity service origin")
	}
	if opts.egressProxyExtProcUp != "" || cmd.Flags().Changed("egress-proxy-ext-proc-upstream") {
		egressProxy = &envoylite.EgressProxy{
			ExtProcUpstream:          opts.egressProxyExtProcUp,
			ExtAuthzUpstream:         opts.egressProxyExtAuthzUp,
			DownstreamMTLS:           opts.egressProxyDownstreamMTLS,
			TimeoutMS:                opts.egressProxyTimeoutMS,
			MaxRequestBodyBytes:      opts.egressProxyMaxBodyBytes,
			StreamIdleTimeoutSeconds: opts.egressProxyStreamIdleSec,
			ExemptAuthHosts:          opts.egressProxyExemptAuthHosts,
			GovernedHosts:            opts.egressProxyGovernedHosts,
			IdentityHeader:           opts.egressProxyIdentityHeader,
		}
	} else if anyFlagChanged(cmd.Flags(),
		"egress-proxy-ext-authz-upstream",
		"egress-proxy-downstream-mtls",
		"egress-proxy-timeout-ms",
		"egress-proxy-max-request-body-bytes",
		"egress-proxy-stream-idle-timeout-seconds",
		"egress-proxy-exempt-auth-hosts",
		"egress-proxy-governed-hosts",
		"egress-proxy-identity-header",
	) {
		return envoylite.Request{}, usageError(
			"egress proxy options require --egress-proxy-ext-proc-upstream",
			"Set --egress-proxy-ext-proc-upstream to an operator-managed gRPC aiplex-egress-extproc endpoint",
		)
	}

	authzMode := opts.authzMode
	if egressProxy != nil && !cmd.Flags().Changed("authz-mode") {
		authzMode = ""
	}
	return envoylite.Request{
		Name:               opts.name,
		Mode:               opts.mode,
		ListenPort:         opts.listenPort,
		AdminPort:          opts.adminPort,
		AIPlexUpstream:     opts.upstream,
		AuthzMode:          authzMode,
		AuthzUpstream:      opts.authzUp,
		EnableIAP:          opts.enableIAP,
		IAPAudience:        opts.iapAudience,
		EnableOTLP:         opts.enableOTLP,
		OTLPEndpoint:       opts.otlpUp,
		AccessPointID:      opts.accessPoint,
		Namespace:          opts.namespace,
		RequireAccessPoint: opts.requireAP,
		AllowEgressCallout: opts.allowEgressCallout,
		BrowserOrigins:     opts.browserOrigins,
		ExternalProcessing: externalProcessing,
		EgressProxy:        egressProxy,
	}, nil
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
