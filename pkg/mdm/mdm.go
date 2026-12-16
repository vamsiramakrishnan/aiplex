// Package mdm renders zero-secret enterprise workstation configuration bundles
// for Mobile Device Management (MDM) platforms (Jamf Pro, Kandji, Microsoft
// Intune, FleetDM, and direct system policy files) across macOS, Windows, and
// Linux. Generated artifacts never embed raw tokens or secrets.
package mdm

import (
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"regexp"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/harnessfragment"
)

const (
	TargetJamf   = "jamf"
	TargetKandji = "kandji"
	TargetIntune = "intune"
	TargetFleet  = "fleet"
	TargetFiles  = "files"

	OSMacOS   = "macos"
	OSWindows = "windows"
	OSLinux   = "linux"

	ClientClaudeCode       = "claude-code"
	ClientCodex            = "codex"
	ClientGeminiCLI        = "gemini-cli"
	ClientAntigravity      = "antigravity"
	ClientAntigravityACP   = "antigravity-acp"
	ClientAntigravityWeb   = "antigravity-web"
	ClientChromeEnterprise = "chrome-enterprise"
	ClientEdgeEnterprise   = "edge-enterprise"
	ClientBranchyard       = "branchyard"

	// DefaultTokenProxyAddr is the canonical loopback listen address used by
	// `aiplex auth token-proxy` and MDM daemon artifacts.
	DefaultTokenProxyAddr = "127.0.0.1:8787"

	// POSIXManagedCLIPath is the canonical root-owned CLI path deployed by MDM
	// on macOS and Linux workstations.
	POSIXManagedCLIPath = "/opt/aiplex/bin/aiplex"

	// ModelDiscoveryStatic emits a static models.list allowlist in Antigravity
	// managed settings when AllowedModels or PinnedClientModels is non-empty.
	ModelDiscoveryStatic = "static"
	// ModelDiscoveryDynamic omits models.list in Antigravity managed settings so
	// the client discovers caller-permitted models dynamically via /v1beta/models.
	ModelDiscoveryDynamic = "dynamic"
)

var (
	validTargets = map[string]bool{TargetJamf: true, TargetKandji: true, TargetIntune: true, TargetFleet: true, TargetFiles: true}
	validOS      = map[string]bool{OSMacOS: true, OSWindows: true, OSLinux: true}
	validClients = map[string]bool{
		ClientClaudeCode: true, ClientCodex: true, ClientGeminiCLI: true,
		ClientAntigravity: true, ClientAntigravityACP: true, ClientAntigravityWeb: true,
		ClientChromeEnterprise: true, ClientEdgeEnterprise: true, ClientBranchyard: true,
	}
	idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// CatalogInfo describes supported MDM platforms, OSes, clients, and guardrails.
type CatalogInfo struct {
	MDMTargets []Option `json:"mdm_targets"`
	OSes       []Option `json:"oses"`
	Clients    []Option `json:"clients"`
}

// Option is one selectable catalog value.
type Option struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

// Catalog returns the supported MDM options for CLI and Console discovery.
func Catalog() CatalogInfo {
	return CatalogInfo{
		MDMTargets: []Option{
			{ID: TargetJamf, Label: "Jamf Pro", Description: "Apple .mobileconfig XML profile + macOS deployment script"},
			{ID: TargetKandji, Label: "Kandji", Description: "Apple .mobileconfig Custom Profile + audit/remediation script"},
			{ID: TargetIntune, Label: "Microsoft Intune", Description: "OMA-URI JSON + PowerShell / macOS shell remediation scripts"},
			{ID: TargetFleet, Label: "FleetDM / osquery", Description: "Fleet YAML policy + osquery compliance drift query + system files"},
			{ID: TargetFiles, Label: "System policy files", Description: "Raw OS-managed policy files for Ansible, Chef, Puppet, or Nix"},
		},
		OSes: []Option{
			{ID: OSMacOS, Label: "macOS", Description: "/Library/Application Support & LaunchAgent daemon"},
			{ID: OSLinux, Label: "Linux", Description: "/etc/ system policy paths & systemd --user daemon"},
			{ID: OSWindows, Label: "Windows", Description: "Windows known-folder policies & Task Scheduler XML"},
		},
		Clients: []Option{
			{ID: ClientClaudeCode, Label: "Claude Code", Description: "managed-settings.json (Anthropic base URL, apiKeyHelper, guardrails, OTLP)"},
			{ID: ClientCodex, Label: "Codex", Description: "requirements.toml + managed_config.toml (Responses wire, approval locks, OTLP)"},
			{ID: ClientGeminiCLI, Label: "Gemini CLI", Description: "System settings.json and aiplex-gemini launcher (model URL, local credential resolution, MCP, optional OTLP)"},
			{ID: ClientAntigravity, Label: "Antigravity", Description: "admin_settings.json (Enterprise Gateway URL, wire protocol, default model)"},
			{ID: ClientAntigravityACP, Label: "Antigravity ACP (JetBrains / Zed)", Description: "admin_settings.json + per-user ACP settings; loopback only with the optional token-proxy daemon"},
			{ID: ClientAntigravityWeb, Label: "Antigravity Web", Description: "Chrome/Edge Enterprise policies (PAC egress proxy, domain restrictions, companion extension storage) for hosted antigravity.google"},
			{ID: ClientChromeEnterprise, Label: "Chrome Enterprise", Description: "Managed Chrome browser policy JSON / .mobileconfig / Intune OMA-URI & Windows registry policy"},
			{ID: ClientEdgeEnterprise, Label: "Edge Enterprise", Description: "Managed Microsoft Edge browser policy JSON / .mobileconfig / Intune OMA-URI & Windows registry policy"},
			{ID: ClientBranchyard, Label: "Branchyard", Description: "Managed branchyard.toml backend snippet with token-proxy & OTLP"},
		},
	}
}

// Guardrails controls enterprise lockdown flags written into managed policies.
type Guardrails struct {
	DisableBypassPermissions bool `json:"disable_bypass_permissions"`
	ManagedPermissionsOnly   bool `json:"managed_permissions_only"`
	ManagedHooksOnly         bool `json:"managed_hooks_only"`
	ManagedMCPServersOnly    bool `json:"managed_mcp_servers_only"`
	EnableTelemetry          bool `json:"enable_telemetry"`
	IncludeTokenProxyDaemon  bool `json:"include_token_proxy_daemon"`
}

// ModelTiers configures optional model tier pinning rendered into Antigravity settings.
type ModelTiers struct {
	FlashLite string `json:"flash_lite,omitempty"`
}

// Request specifies an MDM fleet distribution bundle to render.
type Request struct {
	PreviousEnrollment *Enrollment       `json:"previous_enrollment,omitempty"`
	BrowserPolicy      *BrowserMDMPolicy `json:"browser_policy,omitempty"`
	ModelTiers         *ModelTiers       `json:"model_tiers,omitempty"`
	AccessPointID      string            `json:"access_point_id"`
	BaseURL            string            `json:"base_url"`
	ContextName        string            `json:"context_name,omitempty"`
	Organization       string            `json:"organization,omitempty"`
	MDMTarget          string            `json:"mdm_target"`
	OS                 string            `json:"os"`
	Clients            []string          `json:"clients"`
	DefaultModel       string            `json:"default_model,omitempty"`
	Group              string            `json:"group,omitempty"`
	GroupSource        string            `json:"group_source,omitempty"`
	AllowedModels      []string          `json:"allowed_models,omitempty"`
	ModelDiscovery     string            `json:"model_discovery,omitempty"`
	PinnedClientModels []string          `json:"pinned_client_models,omitempty"`
	TokenProxyAddr     string            `json:"token_proxy_addr,omitempty"`
	Guardrails         Guardrails        `json:"guardrails"`
}

// Artifact is one generated, reviewable file in the MDM bundle.
type Artifact struct {
	Path        string `json:"path"`
	TargetPath  string `json:"target_path,omitempty"`
	Format      string `json:"format"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

// Bundle is the complete zero-secret MDM distribution package.
type Bundle struct {
	AccessPointID string     `json:"access_point_id"`
	MDMTarget     string     `json:"mdm_target"`
	OS            string     `json:"os"`
	Clients       []string   `json:"clients"`
	Artifacts     []Artifact `json:"artifacts"`
	Warnings      []string   `json:"warnings"`
	NextSteps     []string   `json:"next_steps"`
}

func validatePinnedClientModels(models []string) ([]string, error) {
	if len(models) > 32 {
		return nil, fmt.Errorf("pinned_client_models is bounded to 32 entries")
	}
	if len(models) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(models))
	seen := make(map[string]bool, len(models))
	for _, raw := range models {
		m := strings.TrimSpace(raw)
		if m == "" || len(m) > 256 {
			return nil, fmt.Errorf("pinned_client_models entries must be non-empty strings up to 256 bytes")
		}
		for _, r := range m {
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0xFFFD {
				return nil, fmt.Errorf("pinned_client_models entry %q contains invalid characters", m)
			}
		}
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out, nil
}

// Render validates req and returns a deterministic, zero-secret MDM bundle.
func Render(req Request) (Bundle, error) {
	req.AccessPointID = strings.TrimSpace(req.AccessPointID)
	if !idRe.MatchString(req.AccessPointID) {
		return Bundle{}, fmt.Errorf("valid access_point_id is required")
	}
	req.BaseURL = strings.TrimRight(strings.TrimSpace(req.BaseURL), "/")
	if err := validateBaseURL(req.BaseURL); err != nil {
		return Bundle{}, err
	}
	if !validTargets[req.MDMTarget] {
		return Bundle{}, fmt.Errorf("unsupported mdm_target %q", req.MDMTarget)
	}
	if !validOS[req.OS] {
		return Bundle{}, fmt.Errorf("unsupported os %q", req.OS)
	}
	if (req.MDMTarget == TargetJamf || req.MDMTarget == TargetKandji) && req.OS != OSMacOS {
		return Bundle{}, fmt.Errorf("%s profiles target macOS; choose os=macos or mdm_target=intune|fleet|files", req.MDMTarget)
	}
	if len(req.Clients) == 0 {
		return Bundle{}, fmt.Errorf("at least one client must be selected")
	}
	req.ModelDiscovery = strings.TrimSpace(req.ModelDiscovery)
	switch req.ModelDiscovery {
	case "", ModelDiscoveryStatic, ModelDiscoveryDynamic:
	default:
		return Bundle{}, fmt.Errorf("unsupported model_discovery %q (allowed: static, dynamic)", req.ModelDiscovery)
	}
	pinnedModels, err := validatePinnedClientModels(req.PinnedClientModels)
	if err != nil {
		return Bundle{}, err
	}
	req.PinnedClientModels = pinnedModels
	seen := make(map[string]bool, len(req.Clients))
	cleanClients := make([]string, 0, len(req.Clients))
	for _, c := range req.Clients {
		if !validClients[c] {
			return Bundle{}, fmt.Errorf("unsupported client %q", c)
		}
		if !seen[c] {
			seen[c] = true
			cleanClients = append(cleanClients, c)
		}
	}
	if req.ContextName == "" {
		req.ContextName = "enterprise"
	}
	if !idRe.MatchString(req.ContextName) {
		return Bundle{}, fmt.Errorf("invalid context_name %q", req.ContextName)
	}
	if req.Organization == "" {
		req.Organization = "AIPlex Enterprise"
	}
	if req.TokenProxyAddr == "" {
		req.TokenProxyAddr = DefaultTokenProxyAddr
	}
	if err := validateTokenProxyAddr(req.TokenProxyAddr); err != nil {
		return Bundle{}, err
	}
	if req.BrowserPolicy != nil {
		if err := req.BrowserPolicy.Validate(); err != nil {
			return Bundle{}, err
		}
	}
	if err := validateModelTiers(req.ModelTiers); err != nil {
		return Bundle{}, err
	}
	wantChrome, wantEdge := browserSelection(req, seen)

	apURL := req.BaseURL + "/ap/" + req.AccessPointID
	otlpURL := req.BaseURL + "/otlp"
	proxyAPURL := "http://" + req.TokenProxyAddr + "/ap/" + req.AccessPointID

	bundle := Bundle{
		AccessPointID: req.AccessPointID,
		MDMTarget:     req.MDMTarget,
		OS:            req.OS,
		Clients:       cleanClients,
		Warnings: []string{
			"No bearer tokens, API keys, or client secrets are embedded. Credentials must be resolved on the workstation from the selected AIPlex login or an approved identity integration.",
			"Generated settings leave prompt logging disabled (`log_user_prompt = false`, `logPrompts = false`). The Gemini launcher also pins its telemetry environment when export is enabled; qualify other client environment overrides separately.",
			"This bundle contains configuration artifacts, not a client connection or enforcement attestation. Installing files or connecting MCP does not prove model routing, inspection, or prevention of direct-provider bypass.",
			"A gateway API key or local token proxy is not an IAP credential. An IAP-protected deployment needs a separately supported edge identity arrangement; these artifacts do not obtain a Google identity token for IAP.",
		},
		NextSteps: []string{fmt.Sprintf("Deploy the reviewed management CLI first at %s on POSIX or Program Files\\AIPlex\\bin\\aiplex.exe on Windows. Provide the CLI on each developer’s PATH. Install the managed system files. In each developer session run `aiplex mdm verify-user --bundle enrollment.json`, then `aiplex --context %[2]s login`.", POSIXManagedCLIPath, req.ContextName)},
	}

	// 1. Enterprise AIPlex CLI system context pre-seeding (read as fallback by cliconfig).
	aiplexContext := mustJSON(cliconfig.Config{CurrentContext: req.ContextName, Contexts: map[string]*cliconfig.Context{req.ContextName: {Name: req.ContextName, URL: req.BaseURL}}})
	bundle.Artifacts = append(bundle.Artifacts, Artifact{
		Path:        "managed/aiplex-config.json",
		TargetPath:  systemPath(req.OS, "aiplex"),
		Format:      "json",
		Description: "Enterprise system-level AIPlex CLI context (zero secrets; developers run `aiplex login` once).",
		Content:     aiplexContext,
	})

	// 2. Per-client managed policy files.
	for _, client := range cleanClients {
		switch client {
		case ClientClaudeCode:
			cfg := buildClaudeManaged(req, apURL, otlpURL)
			bundle.Artifacts = append(bundle.Artifacts, Artifact{
				Path:        "managed/claude-code-managed-settings.json",
				TargetPath:  systemPath(req.OS, ClientClaudeCode),
				Format:      "json",
				Description: "Claude Code system-enforced managed-settings.json (overrides user/project/CLI settings).",
				Content:     mustJSON(cfg),
			})
			if req.Guardrails.ManagedMCPServersOnly {
				bundle.Artifacts = append(bundle.Artifacts, Artifact{
					Path: "managed/claude-code-managed-mcp.json", TargetPath: systemPath(req.OS, "claude-mcp"), Format: "json",
					Description: "Claude Code exclusive managed MCP server configuration.",
					Content:     mustJSON(map[string]any{"mcpServers": claudeMCPServers(apURL)}),
				})
			} else if !strings.HasPrefix(apURL, "https://") {
				bundle.Warnings = append(bundle.Warnings, "Claude additive managed MCP requires HTTPS. This loopback HTTP bundle configures the model endpoint only.")
			}
			bundle.NextSteps = append(bundle.NextSteps, "Check the enterprise settings source in Claude /status. For managed MCP, configure access-point OAuth discovery, then authenticate through Claude /mcp and check claude mcp list.")
		case ClientCodex:
			reqToml, cfgToml := buildCodexManaged(req, apURL, otlpURL)
			bundle.Artifacts = append(bundle.Artifacts,
				Artifact{
					Path:        "managed/codex-requirements.toml",
					TargetPath:  systemPath(req.OS, "codex-requirements"),
					Format:      "toml",
					Description: "Codex administrator requirements.toml (locks approval mode and sandbox constraints).",
					Content:     reqToml,
				},
				Artifact{
					Path:        "managed/codex-managed-config.toml",
					TargetPath:  systemPath(req.OS, ClientCodex),
					Format:      "toml",
					Description: "Codex managed provider & MCP configuration using `aiplex auth print-token`.",
					Content:     cfgToml,
				},
			)
			if req.OS == OSWindows {
				bundle.NextSteps = append(bundle.NextSteps, "Distribute managed/codex-managed-config.toml in each developer's ~/.codex/managed_config.toml through user-context deployment. Machine enrollment verifies only the Codex requirements file. Preserve existing user configuration and verify the active provider inside Codex.")
			}
		case ClientGeminiCLI:
			endpoint := apURL
			if req.Guardrails.IncludeTokenProxyDaemon {
				endpoint = proxyAPURL
			}
			cfg := buildGeminiManaged(req, endpoint, geminiOTLPEndpoint(req))
			bundle.Artifacts = append(bundle.Artifacts, Artifact{
				Path:        "managed/gemini-cli-settings.json",
				TargetPath:  systemPath(req.OS, ClientGeminiCLI),
				Format:      "json",
				Description: "Gemini CLI system settings selecting API-key authentication, AIPlex MCP, and optional OTLP; use the companion launcher for model routing and credentials.",
				Content:     mustJSON(cfg),
			})
			launcher := buildGeminiLauncher(req, endpoint)
			bundle.Artifacts = append(bundle.Artifacts, launcher)
			bundle.NextSteps = append(bundle.NextSteps, "Start Gemini CLI with "+launcher.TargetPath+" (pass normal Gemini arguments). The launcher sets the model URL and credentials for that process; invoking another Gemini binary can bypass the launcher. Enforce network egress separately.")
		case ClientAntigravity, ClientAntigravityACP:
			endpoint := apURL
			if req.Guardrails.IncludeTokenProxyDaemon {
				endpoint = proxyAPURL
			}
			adminCfg := map[string]any{
				"gateway": map[string]any{
					"enabled":      true,
					"url":          endpoint,
					"wireProtocol": "genai",
				},
			}
			if modelsCfg := buildAntigravityModelsConfig(req); modelsCfg != nil {
				adminCfg["models"] = modelsCfg
			}
			bundle.Artifacts = append(bundle.Artifacts, Artifact{
				Path:        "managed/" + client + "-admin-settings.json",
				TargetPath:  systemPath(req.OS, ClientAntigravity),
				Format:      "json",
				Description: "Antigravity Enterprise Gateway settings for AIPlex model routing; requires process credentials, client restart and a verified model request.",
				Content:     mustJSON(adminCfg),
			})
			if client == ClientAntigravityACP {
				acpCfg := map[string]any{"auth": map[string]any{"type": "gateway"}}
				bundle.Artifacts = append(bundle.Artifacts, Artifact{
					Path:        "managed/antigravity-acp-settings.json",
					TargetPath:  "~/.gemini/antigravity-acp/settings.json",
					Format:      "json",
					Description: "Per-user JetBrains/Zed ACP gateway authentication settings; deploy in each developer's home and supply the gateway environment in the IDE agent configuration.",
					Content:     mustJSON(acpCfg),
				})
			}
			bundle.NextSteps = append(bundle.NextSteps, antigravityNextStep(req, client, endpoint))
		case ClientAntigravityWeb, ClientChromeEnterprise, ClientEdgeEnterprise:
			// Rendered once below so Chrome/Edge/Antigravity Web do not emit duplicate browser policy artifacts.
		case ClientBranchyard:
			byToml := buildBranchyardManaged(req, apURL)
			bundle.Artifacts = append(bundle.Artifacts, Artifact{
				Path:        "managed/branchyard-aiplex.toml",
				TargetPath:  "branchyard.toml",
				Format:      "toml",
				Description: "Branchyard model gateway snippet referencing AIPlex with token-proxy authentication.",
				Content:     byToml,
			})
		}
	}
	if wantChrome || wantEdge {
		if err := appendBrowserArtifacts(&bundle, req, wantChrome, wantEdge); err != nil {
			return Bundle{}, err
		}
	}

	// 3. Optional token-proxy OS background daemon for zero-touch rotating WIF/OIDC tokens.
	if req.Guardrails.IncludeTokenProxyDaemon {
		bundle.Artifacts = append(bundle.Artifacts, buildTokenProxyDaemon(req))
		bundle.NextSteps = append(bundle.NextSteps, tokenProxyActivation(req))
	}
	if seen[ClientAntigravity] || seen[ClientAntigravityACP] {
		bundle.Warnings = append(bundle.Warnings,
			harnessfragment.AntigravityGatewayVoiceWarning,
			"Antigravity Enterprise Gateway replaces normal Google sign-in. Google's documented centralized-service-account deployment uses PAYG, not included seat quota. A custom AIPlex Business AI Code upstream does not prove seat entitlement or billing preservation; live qualification is required.",
			"Antigravity App >=2.15.0, agy CLI >=1.2.15 and ACP >=1.3.0 are the documented gateway minimums. ACP supports GenAI only. App/IDE loading and live BAIC model turns have not been qualified by this exporter.")
		if req.ModelDiscovery == ModelDiscoveryDynamic {
			bundle.Warnings = append(bundle.Warnings,
				"Dynamic model discovery (model_discovery=dynamic) omits models.list from Antigravity admin_settings.json so the client discovers models via /v1beta/models. Client-side Tier 1 vs. Tier 3 precedence is an external client contract that must be verified empirically against the installed Antigravity build, and any client-pinned lightweight/fast-tier models (e.g. Flash-Lite) must remain permitted in every caller's access policy so background operations do not 403.")
			if len(req.PinnedClientModels) > 0 {
				bundle.Warnings = append(bundle.Warnings,
					fmt.Sprintf("Because model_discovery=dynamic omits models.list, pinned_client_models (%s) are not statically listed in admin_settings.json; confirm they are advertised by /v1beta/models and permitted by caller ACLs.", strings.Join(req.PinnedClientModels, ", ")))
			}
		}
	}
	bundle.NextSteps = append(bundle.NextSteps, "Restart the intended client, make an authorized test model request, and match its managed AIPlex usage record. Separately test denial of direct-provider egress and the required inspection failure path; an MCP tool call or reported telemetry record is not model-path evidence.")
	enrollment := enrollmentFor(req, bundle.Artifacts)
	bundle.Artifacts = append(bundle.Artifacts, Artifact{Path: "enrollment.json", Format: "json", Description: "Approved system-file payload for mdm plan, apply and verify", Content: mustJSON(enrollment)})
	bundle.NextSteps = append(bundle.NextSteps, "Run aiplex mdm plan --bundle enrollment.json on a workstation. Install system files with aiplex mdm apply --bundle enrollment.json, then run aiplex mdm verify --bundle enrollment.json. For an upgrade, supply --previous with the previous approved enrollment.json. Resolve conflicting files with their owner.")

	if req.PreviousEnrollment != nil {
		payload := devicePayload(req, bundle.Artifacts)
		if _, _, err := DecodeDevicePayload(strings.NewReader(payload)); err != nil {
			return Bundle{}, err
		}
		bundle.NextSteps = append(bundle.NextSteps, "For this rollout run mdm plan, apply and verify using --bundle transition.json. The installer embeds the approved baseline for upgrades and removals.")
		bundle.Artifacts = append(bundle.Artifacts, Artifact{Path: "transition.json", Format: "json", Description: "Approved upgrade or rollback including retired system files", Content: payload})
	}
	bundle.Artifacts = append(bundle.Artifacts, buildOnboardingReadme(bundle))
	// 4. MDM-specific delivery envelope.
	switch req.MDMTarget {
	case TargetJamf, TargetKandji:
		bundle.Artifacts = append(bundle.Artifacts,
			buildAppleMobileConfig(req, bundle.Artifacts),
			buildPOSIXInstallScript(req, bundle.Artifacts),
		)
	case TargetIntune:
		bundle.Artifacts = append(bundle.Artifacts, buildIntuneProfileJSON(req, bundle.Artifacts))
		if req.OS == OSWindows {
			if wantChrome || wantEdge {
				resolved, err := resolveRequestBrowserPolicy(req)
				if err != nil {
					return Bundle{}, err
				}
				bundle.Artifacts = append(bundle.Artifacts, buildIntuneBrowserOMAUri(req, resolved, wantChrome, wantEdge))
			}
			bundle.Artifacts = append(bundle.Artifacts,
				buildIntunePowerShellRemediation(req, bundle.Artifacts),
				buildIntunePowerShellDetection(req, bundle.Artifacts),
			)
		} else {
			bundle.Artifacts = append(bundle.Artifacts, buildPOSIXInstallScript(req, bundle.Artifacts))
		}
	case TargetFleet:
		bundle.Artifacts = append(bundle.Artifacts,
			buildFleetPolicyYAML(req, bundle.Artifacts))
		if req.OS == OSWindows {
			bundle.Artifacts = append(bundle.Artifacts, buildIntunePowerShellRemediation(req, bundle.Artifacts))
		} else {
			bundle.Artifacts = append(bundle.Artifacts, buildPOSIXInstallScript(req, bundle.Artifacts))
		}
	case TargetFiles:
		if req.OS == OSWindows {
			bundle.Artifacts = append(bundle.Artifacts, buildIntunePowerShellRemediation(req, bundle.Artifacts))
		} else {
			bundle.Artifacts = append(bundle.Artifacts, buildPOSIXInstallScript(req, bundle.Artifacts))
		}
	}

	return bundle, nil
}

func systemPath(osName, key string) string {
	if key == "claude-mcp" {
		return strings.TrimSuffix(systemPath(osName, ClientClaudeCode), "managed-settings.json") + "managed-mcp.json"
	}
	switch osName {
	case OSMacOS:
		switch key {
		case "aiplex":
			return "/Library/Application Support/aiplex/config.json"
		case ClientClaudeCode:
			return "/Library/Application Support/ClaudeCode/managed-settings.json"
		case "codex-requirements":
			return "/etc/codex/requirements.toml"
		case ClientCodex:
			return "/etc/codex/managed_config.toml"
		case ClientGeminiCLI:
			return "/Library/Application Support/GeminiCli/settings.json"
		case ClientAntigravity:
			return "/Library/Application Support/Antigravity/admin_settings.json"
		}
	case OSWindows:
		switch key {
		case "aiplex":
			return `C:\ProgramData\aiplex\config.json`
		case ClientClaudeCode:
			return `C:\Program Files\ClaudeCode\managed-settings.json`
		case "codex-requirements":
			return `C:\ProgramData\OpenAI\Codex\requirements.toml`
		case ClientCodex:
			return "~/.codex/managed_config.toml"
		case ClientGeminiCLI:
			return `C:\ProgramData\gemini-cli\settings.json`
		case ClientAntigravity:
			return `C:\ProgramData\Antigravity\admin_settings.json`
		}
	default: // linux
		switch key {
		case "aiplex":
			return "/etc/aiplex/config.json"
		case ClientClaudeCode:
			return "/etc/claude-code/managed-settings.json"
		case "codex-requirements":
			return "/etc/codex/requirements.toml"
		case ClientCodex:
			return "/etc/codex/managed_config.toml"
		case ClientGeminiCLI:
			return "/etc/gemini-cli/settings.json"
		case ClientAntigravity:
			return "/etc/antigravity/admin_settings.json"
		}
	}
	return "/etc/aiplex/" + key
}

func claudeMCPServers(apURL string) map[string]any {
	return map[string]any{"aiplex": map[string]string{"type": "http", "url": apURL + "/mcp"}}
}

func buildClaudeManaged(req Request, apURL, otlpURL string) map[string]any {
	env := map[string]string{
		"ANTHROPIC_BASE_URL": apURL,
	}
	if req.DefaultModel != "" {
		env["ANTHROPIC_MODEL"] = req.DefaultModel
	}
	if req.Guardrails.EnableTelemetry {
		env["CLAUDE_CODE_ENABLE_TELEMETRY"] = "1"
		env["OTEL_LOGS_EXPORTER"] = "otlp"
		env["OTEL_METRICS_EXPORTER"] = "otlp"
		env["OTEL_EXPORTER_OTLP_PROTOCOL"] = "http/protobuf"
		env["OTEL_EXPORTER_OTLP_ENDPOINT"] = otlpURL
		env["OTEL_LOG_TOOL_DETAILS"] = "1"
		env["CLAUDE_CODE_PROPAGATE_TRACEPARENT"] = "1"
		env["CLAUDE_CODE_ENHANCED_TELEMETRY_BETA"] = "1"
	}
	cfg := map[string]any{
		"apiKeyHelper": fmt.Sprintf("aiplex --context %s auth print-token", req.ContextName),
		"env":          env,
	}
	if req.Guardrails.DisableBypassPermissions {
		cfg["permissions"] = map[string]string{"disableBypassPermissionsMode": "disable"}
	}
	if req.Guardrails.ManagedPermissionsOnly {
		cfg["allowManagedPermissionRulesOnly"] = true
	}
	if req.Guardrails.ManagedHooksOnly {
		cfg["allowManagedHooksOnly"] = true
	}
	if req.Guardrails.ManagedMCPServersOnly {
		cfg["allowManagedMcpServersOnly"] = true
		cfg["allowedMcpServers"] = []map[string]string{{"serverUrl": apURL + "/mcp"}}
	} else if strings.HasPrefix(apURL, "https://") {
		// Claude only accepts literal HTTPS entries here; the MCP client
		// authenticates using the access point's OAuth discovery metadata.
		cfg["managedMcpServers"] = claudeMCPServers(apURL)
	}
	return cfg
}

func buildCodexManaged(req Request, apURL, otlpURL string) (requirements, config string) {
	var rb strings.Builder
	rb.WriteString("# Managed by AIPlex MDM — administrator constraints\n")
	if req.Guardrails.DisableBypassPermissions {
		rb.WriteString("allowed_approval_policies = [\"on-request\", \"untrusted\"]\n")
		rb.WriteString("allowed_sandbox_modes = [\"read-only\", \"workspace-write\"]\n")
	} else {
		rb.WriteString("allowed_sandbox_modes = [\"read-only\", \"workspace-write\"]\n")
	}

	var cb strings.Builder
	cb.WriteString("# Managed by AIPlex MDM — zero-secret configuration\n")
	if req.DefaultModel != "" {
		fmt.Fprintf(&cb, "model = %q\n", req.DefaultModel)
	}
	cb.WriteString("model_provider = \"aiplex\"\n\n")
	cb.WriteString("[model_providers.aiplex]\n")
	cb.WriteString("name = \"AIPlex\"\n")
	fmt.Fprintf(&cb, "base_url = %q\n", apURL+"/v1")
	cb.WriteString("wire_api = \"responses\"\n\n")
	cb.WriteString("[model_providers.aiplex.auth]\n")
	cb.WriteString("command = \"aiplex\"\n")
	fmt.Fprintf(&cb, "args = [\"--context\", %q, \"auth\", \"print-token\"]\n", req.ContextName)
	cb.WriteString("timeout_ms = 5000\n\n")
	fmt.Fprintf(&cb, "[mcp_servers.%q]\n", "aiplex-"+req.AccessPointID)
	fmt.Fprintf(&cb, "url = %q\n", apURL+"/mcp")
	cb.WriteString("bearer_token_env_var = \"AIPLEX_TOKEN\"\n")
	if req.Guardrails.EnableTelemetry {
		cb.WriteString("\n[otel]\nlog_user_prompt = false\n\n[otel.exporter.otlp-http]\n")
		fmt.Fprintf(&cb, "endpoint = %q\n", otlpURL+"/v1/logs")
		cb.WriteString("protocol = \"binary\"\n")
		cb.WriteString("headers = { \"Authorization\" = \"Bearer ${AIPLEX_TOKEN}\" }\n")
		cb.WriteString("\n[otel.metrics_exporter.otlp-http]\n")
		fmt.Fprintf(&cb, "endpoint = %q\n", otlpURL+"/v1/metrics")
		cb.WriteString("protocol = \"binary\"\n")
		cb.WriteString("headers = { \"Authorization\" = \"Bearer ${AIPLEX_TOKEN}\" }\n")
	}
	return rb.String(), cb.String()
}

func buildGeminiManaged(req Request, endpoint, otlpURL string) map[string]any {
	cfg := map[string]any{
		"security": map[string]any{
			"auth": map[string]any{"selectedType": "gemini-api-key", "enforcedType": "gemini-api-key"},
		},
		"mcpServers": map[string]any{
			"aiplex-" + req.AccessPointID: map[string]any{
				"httpUrl": endpoint + "/mcp",
				"headers": map[string]string{
					"Authorization": "Bearer ${AIPLEX_TOKEN}",
				},
			},
		},
	}
	if req.DefaultModel != "" {
		cfg["model"] = map[string]any{"name": req.DefaultModel}
	}
	if req.Guardrails.DisableBypassPermissions || req.Guardrails.ManagedPermissionsOnly {
		cfg["admin"] = map[string]any{"secureModeEnabled": true}
	}
	if req.Guardrails.EnableTelemetry {
		cfg["telemetry"] = map[string]any{
			"enabled":      true,
			"otlpEndpoint": otlpURL,
			"otlpProtocol": "http",
			"logPrompts":   false,
		}
	}
	return cfg
}

func buildBranchyardManaged(req Request, apURL string) string {
	var b strings.Builder
	b.WriteString("# Managed by AIPlex MDM — Branchyard model gateway configuration\n")
	b.WriteString("[models]\n")
	if len(req.AllowedModels) > 0 {
		quoted := make([]string, 0, len(req.AllowedModels))
		seenModels := make(map[string]bool, len(req.AllowedModels))
		for _, m := range req.AllowedModels {
			m = strings.TrimSpace(m)
			if m == "" || seenModels[m] {
				continue
			}
			seenModels[m] = true
			quoted = append(quoted, fmt.Sprintf("%q", m))
		}
		if len(quoted) > 0 {
			fmt.Fprintf(&b, "allow = [%s]\n\n", strings.Join(quoted, ", "))
		} else {
			b.WriteString("allow = [\"*\"]\n\n")
		}
	} else {
		b.WriteString("allow = [\"*\"]\n\n")
	}
	wires := []struct {
		api    string
		models []string
	}{
		{"anthropic", []string{"claude-*"}},
		{"openai", []string{"gpt-*", "o1-*", "o3-*", "o4-*"}},
		{"genai", []string{"gemini-*"}},
	}
	firstBackend := "aiplex-" + req.AccessPointID + "-anthropic"
	for _, w := range wires {
		name := "aiplex-" + req.AccessPointID + "-" + w.api
		fmt.Fprintf(&b, "[models.backends.%q]\n", name)
		fmt.Fprintf(&b, "api = %q\n", w.api)
		fmt.Fprintf(&b, "url = %q\n", apURL)
		b.WriteString("auth = \"token-proxy\"\n")
		fmt.Fprintf(&b, "token_proxy = { access_point = %q, context = %q }\n", req.AccessPointID, req.ContextName)
		b.WriteString("control_plane = \"aiplex\"\n\n")
	}
	for _, w := range wires {
		name := "aiplex-" + req.AccessPointID + "-" + w.api
		for _, pattern := range w.models {
			b.WriteString("[[models.routes]]\n")
			fmt.Fprintf(&b, "model = %q\n", pattern)
			fmt.Fprintf(&b, "backends = [%q]\n\n", name)
		}
	}
	if req.Guardrails.EnableTelemetry {
		b.WriteString("[models.telemetry]\n")
		fmt.Fprintf(&b, "backend = %q\n", firstBackend)
		b.WriteString("protocol = \"http/protobuf\"\n\n")
	}
	b.WriteString("[skills]\n")
	fmt.Fprintf(&b, "backend = %q\n", firstBackend)
	return b.String()
}

func buildTokenProxyDaemon(req Request) Artifact {
	switch req.OS {
	case OSMacOS:
		plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>com.aiplex.token-proxy.%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>--context</string>
    <string>%s</string>
    <string>auth</string>
    <string>token-proxy</string>
    <string>%s</string>
    <string>--listen</string>
    <string>%s</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
</dict>
</plist>
`, xmlEscape(req.AccessPointID), xmlEscape(POSIXManagedCLIPath), xmlEscape(req.ContextName), xmlEscape(req.AccessPointID), xmlEscape(req.TokenProxyAddr))
		return Artifact{
			Path:        "daemon/com.aiplex.token-proxy.plist",
			TargetPath:  "/Library/LaunchAgents/com.aiplex.token-proxy.plist",
			Format:      "xml",
			Description: "macOS LaunchAgent keeping loopback `aiplex auth token-proxy` running for rotating WIF/OIDC tokens.",
			Content:     plist,
		}
	case OSWindows:
		taskXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<Task version="1.4" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>AIPlex loopback token proxy for %s</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger><Enabled>true</Enabled></LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author"><LogonType>InteractiveToken</LogonType><RunLevel>LeastPrivilege</RunLevel></Principal>
  </Principals>
  <Settings>
    <RestartOnFailure><Interval>PT1M</Interval><Count>3</Count></RestartOnFailure>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>aiplex.exe</Command>
      <Arguments>--context %s auth token-proxy %s --listen %s</Arguments>
    </Exec>
  </Actions>
</Task>
`, xmlEscape(req.AccessPointID), xmlEscape(req.ContextName), xmlEscape(req.AccessPointID), xmlEscape(req.TokenProxyAddr))
		return Artifact{
			Path:        "daemon/aiplex-token-proxy-task.xml",
			TargetPath:  `C:\ProgramData\aiplex\aiplex-token-proxy-task.xml`,
			Format:      "xml",
			Description: "Windows Task Scheduler definition running loopback `aiplex auth token-proxy` at user logon.",
			Content:     taskXML,
		}
	default:
		unit := fmt.Sprintf(`[Unit]
Description=AIPlex loopback token proxy (%s)
After=network-online.target

[Service]
Type=simple
ExecStart=%s --context %s auth token-proxy %s --listen %s
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
`, req.AccessPointID, POSIXManagedCLIPath, req.ContextName, req.AccessPointID, req.TokenProxyAddr)
		return Artifact{
			Path:        "daemon/aiplex-token-proxy.service",
			TargetPath:  "/etc/systemd/user/aiplex-token-proxy.service",
			Format:      "ini",
			Description: "Linux systemd --user unit keeping loopback `aiplex auth token-proxy` alive across sessions.",
			Content:     unit,
		}
	}
}

func buildAppleMobileConfig(req Request, artifacts []Artifact) Artifact {
	rootUUID := deterministicUUID("root:" + req.MDMTarget + ":" + req.AccessPointID)
	payloadUUID := deterministicUUID("pref:" + req.MDMTarget + ":" + req.AccessPointID)
	apURL := req.BaseURL + "/ap/" + req.AccessPointID
	seen := make(map[string]bool, len(req.Clients))
	for _, c := range req.Clients {
		seen[c] = true
	}
	wantChrome, wantEdge := browserSelection(req, seen)
	browserPayloads := buildAppleBrowserPayloads(req, wantChrome, wantEdge)
	content := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>PayloadContent</key>
  <array>
    <dict>
      <key>PayloadDisplayName</key>
      <string>AIPlex Managed AI Gateway (%s)</string>
      <key>PayloadIdentifier</key>
      <string>com.aiplex.managed.%s</string>
      <key>PayloadType</key>
      <string>com.apple.ManagedClient.preferences</string>
      <key>PayloadUUID</key>
      <string>%s</string>
      <key>PayloadVersion</key>
      <integer>1</integer>
      <key>PayloadContent</key>
      <dict>
        <key>com.aiplex.cli</key>
        <dict>
          <key>Forced</key>
          <array>
            <dict>
              <key>mcx_preference_settings</key>
              <dict>
                <key>DefaultContext</key>
                <string>%s</string>
                <key>AIPlexURL</key>
                <string>%s</string>
                <key>AccessPointID</key>
                <string>%s</string>
                <key>AccessPointURL</key>
                <string>%s</string>
              </dict>
            </dict>
          </array>
        </dict>
      </dict>
    </dict>
%s  </array>
  <key>PayloadDisplayName</key>
  <string>AIPlex AI Control Plane — %s</string>
  <key>PayloadIdentifier</key>
  <string>com.aiplex.profile.%s</string>
  <key>PayloadOrganization</key>
  <string>%s</string>
  <key>PayloadScope</key>
  <string>System</string>
  <key>PayloadType</key>
  <string>Configuration</string>
  <key>PayloadUUID</key>
  <string>%s</string>
  <key>PayloadVersion</key>
  <integer>1</integer>
</dict>
</plist>
`, xmlEscape(req.AccessPointID), xmlEscape(req.AccessPointID), payloadUUID,
		xmlEscape(req.ContextName), xmlEscape(req.BaseURL), xmlEscape(req.AccessPointID), xmlEscape(apURL),
		browserPayloads,
		xmlEscape(req.AccessPointID), xmlEscape(req.AccessPointID), xmlEscape(req.Organization), rootUUID)
	_ = artifacts
	return Artifact{
		Path:        fmt.Sprintf("mdm/%s-aiplex-%s.mobileconfig", req.MDMTarget, req.AccessPointID),
		Format:      "xml",
		Description: fmt.Sprintf("Apple Configuration Profile ready to upload to %s (sign with your org MDM certificate before pushing).", strings.ToUpper(req.MDMTarget)),
		Content:     content,
	}
}

func buildIntuneProfileJSON(req Request, artifacts []Artifact) Artifact {
	paths := make([]string, 0, len(artifacts))
	for _, a := range artifacts {
		if a.TargetPath != "" {
			paths = append(paths, a.TargetPath)
		}
	}
	payload := map[string]any{
		"@odata.type":  "#microsoft.graph.deviceManagementConfigurationPolicy",
		"name":         fmt.Sprintf("AIPlex Managed AI Harnesses (%s)", req.AccessPointID),
		"description":  fmt.Sprintf("Zero-secret AIPlex enterprise gateway routing for access point %s (%s).", req.AccessPointID, req.OS),
		"platforms":    map[string]string{OSWindows: "windows10", OSMacOS: "macOS", OSLinux: "linux"}[req.OS],
		"technologies": "mdm",
		"metadata": map[string]any{
			"aiplex_url":      req.BaseURL,
			"access_point_id": req.AccessPointID,
			"context_name":    req.ContextName,
			"managed_paths":   paths,
		},
	}
	return Artifact{
		Path:        fmt.Sprintf("mdm/intune-policy-%s-%s.json", req.AccessPointID, req.OS),
		Format:      "json",
		Description: "Microsoft Intune policy metadata & deployment descriptor (pair with remediation script).",
		Content:     mustJSON(payload),
	}
}

// MDM deploys the reviewed CLI here before scheduling system-context scripts.
//
//go:embed bootstrap/windows.ps1
var windowsManagementCLI string

//go:embed bootstrap/macos-acl.sh
var macosReadOnlyACL string

func buildIntunePowerShellRemediation(req Request, artifacts []Artifact) Artifact {
	payload := base64.StdEncoding.EncodeToString([]byte(devicePayload(req, artifacts)))
	content := fmt.Sprintf(`#Requires -RunAsAdministrator
$ErrorActionPreference = 'Stop'
%s
$payload = [System.Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('%s'))
$OutputEncoding = [Text.UTF8Encoding]::new($false)
$payload | & $cli mdm apply --bundle -
exit $LASTEXITCODE
`, windowsManagementCLI, payload)
	return Artifact{
		Path:        fmt.Sprintf("mdm/intune-remediate-%s.ps1", req.AccessPointID),
		Format:      "powershell",
		Description: "Intune Proactive Remediation PowerShell script installing system-owned managed settings.",
		Content:     content,
	}
}

func buildIntunePowerShellDetection(req Request, artifacts []Artifact) Artifact {
	payload := base64.StdEncoding.EncodeToString([]byte(devicePayload(req, artifacts)))
	content := fmt.Sprintf(`$ErrorActionPreference = 'Stop'
%s
$payload = [System.Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('%s'))
$OutputEncoding = [Text.UTF8Encoding]::new($false)
$payload | & $cli mdm verify --bundle -
if ($LASTEXITCODE -eq 0) { exit 0 }
exit 1
`, windowsManagementCLI, payload)
	return Artifact{
		Path:        fmt.Sprintf("mdm/intune-detect-%s.ps1", req.AccessPointID),
		Format:      "powershell",
		Description: "Intune Proactive Remediation detection script checking managed file contents.",
		Content:     content,
	}
}

func buildFleetPolicyYAML(req Request, artifacts []Artifact) Artifact {
	var checks []string
	wanted := map[string]bool{}
	for _, f := range enrollmentFor(req, artifacts).Files {
		wanted[f.Path] = true
		digest := sha256.Sum256([]byte(f.Content))
		checks = append(checks, fmt.Sprintf("EXISTS (SELECT 1 FROM hash WHERE path = '%s' AND sha256 = '%x')", strings.ReplaceAll(f.Path, "'", "''"), digest))
	}
	if req.PreviousEnrollment != nil {
		for _, f := range req.PreviousEnrollment.Files {
			if !wanted[f.Path] {
				checks = append(checks, fmt.Sprintf("NOT EXISTS (SELECT 1 FROM file WHERE path = '%s')", strings.ReplaceAll(f.Path, "'", "''")))
			}
		}
	}
	query := "SELECT 1 WHERE " + strings.Join(checks, " AND ") + ";"
	yaml := fmt.Sprintf(`apiVersion: v1
kind: policy
spec:
  name: AIPlex Managed AI Harnesses (%s / %s)
  platform: %s
  description: Compares SHA-256 of each managed system file to the approved enrollment.
  resolution: Run the bundled AIPlex MDM deployment script or push the Jamf/Intune profile.
  query: >
    %s
`, req.AccessPointID, req.OS, map[string]string{OSMacOS: "darwin", OSLinux: "linux", OSWindows: "windows"}[req.OS], query)
	return Artifact{
		Path:        fmt.Sprintf("mdm/fleet-policy-%s-%s.yaml", req.AccessPointID, req.OS),
		Format:      "yaml",
		Description: "FleetDM + osquery policy checking managed system file content digests.",
		Content:     yaml,
	}
}

func buildPOSIXInstallScript(req Request, artifacts []Artifact) Artifact {
	// JSON escapes embedded newlines, so a JSON string cannot end the heredoc.
	payload := devicePayload(req, artifacts)
	// Use a fixed management binary. PATH can include developer-controlled
	// package manager directories, especially on previously configured Macs.
	statArgs := "-c '%u %a'"
	aclHelper, checkACL := "", ""
	if req.OS == OSMacOS {
		statArgs = "-f '%u %Lp'"
		aclHelper = macosReadOnlyACL
		checkACL = `aiplex_read_only_acl "$item" || { echo "Untrusted management path ACL: $item" >&2; exit 1; }`
	}
	header := `#!/bin/sh
set -eu
ACL_HELPER
cli=/opt/aiplex/bin/aiplex
for item in / /opt /opt/aiplex /opt/aiplex/bin "$cli"; do
  if [ -L "$item" ]; then echo "Symlink in managed CLI path: $item" >&2; exit 1; fi
  CHECK_ACL
  metadata=$(/usr/bin/stat STAT_ARGS "$item") || exit 1
  owner=${metadata%% *}
  mode=${metadata##* }
  if [ "$owner" != 0 ] || [ $((0$mode & 022)) -ne 0 ]; then
    echo "Install the managed CLI under root-owned, non-writable ancestors: $item" >&2; exit 1
  fi
done
[ -f "$cli" ] && [ -x "$cli" ] || exit 1
exec "$cli" mdm apply --bundle - <<'AIPLEX_ENROLLMENT'
`
	content := strings.NewReplacer("STAT_ARGS", statArgs, "ACL_HELPER", aclHelper, "CHECK_ACL", checkACL).Replace(header) + payload + "AIPLEX_ENROLLMENT\n"
	return Artifact{
		Path:        fmt.Sprintf("mdm/deploy-%s-%s.sh", req.AccessPointID, req.OS),
		Format:      "shell",
		Description: "Root-executed script writing managed files with 0644 permissions and launchers with 0755; per-user files and daemon activation remain explicit next steps.",
		Content:     content,
	}
}

func mustJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b) + "\n"
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func deterministicUUID(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	h := hex.EncodeToString(sum[:16])
	return strings.ToUpper(fmt.Sprintf("%s-%s-4%s-a%s-%s", h[0:8], h[8:12], h[13:16], h[17:20], h[20:32]))
}

func validateModelTiers(tiers *ModelTiers) error {
	if tiers == nil || tiers.FlashLite == "" {
		return nil
	}
	if !isSafeModelID(tiers.FlashLite) {
		return fmt.Errorf("invalid model_tiers.flash_lite identifier")
	}
	return nil
}

func isSafeModelID(id string) bool {
	if id == "" || len(id) > 256 || strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if isAlphaNum {
			continue
		}
		switch c {
		case '.', '_', '-', ':', '/', '@', '+':
		default:
			return false
		}
	}
	return true
}

func buildAntigravityModelsConfig(req Request) map[string]any {
	flashLite := ""
	if req.ModelTiers != nil {
		flashLite = req.ModelTiers.FlashLite
	}
	isDynamic := req.ModelDiscovery == ModelDiscoveryDynamic
	if req.DefaultModel == "" && flashLite == "" && (isDynamic || (len(req.AllowedModels) == 0 && len(req.PinnedClientModels) == 0)) {
		return nil
	}
	modelsCfg := map[string]any{}
	if req.DefaultModel != "" {
		modelsCfg["defaultModelId"] = req.DefaultModel
	}
	if flashLite != "" {
		modelsCfg["tiers"] = map[string]any{"flashLite": flashLite}
	}
	if !isDynamic && (len(req.AllowedModels) > 0 || len(req.PinnedClientModels) > 0 || flashLite != "") {
		list := make([]map[string]string, 0, len(req.AllowedModels)+len(req.PinnedClientModels)+2)
		seenModels := make(map[string]bool, len(req.AllowedModels)+len(req.PinnedClientModels)+2)
		appendModel := func(m string) {
			m = strings.TrimSpace(m)
			if m == "" || seenModels[m] {
				return
			}
			seenModels[m] = true
			list = append(list, map[string]string{"modelId": m})
		}
		for _, m := range req.AllowedModels {
			appendModel(m)
		}
		for _, m := range req.PinnedClientModels {
			appendModel(m)
		}
		appendModel(req.DefaultModel)
		appendModel(flashLite)
		if len(list) > 0 {
			modelsCfg["list"] = list
		}
	}
	if len(modelsCfg) == 0 {
		return nil
	}
	return modelsCfg
}
