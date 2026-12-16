package clientplex

import (
	"fmt"
	"net/url"
	"strings"

	fragment "github.com/vamsiramakrishnan/aiplex/pkg/harnessfragment"
)

func renderCodex(p *Plan, r Registration, d Destination) error {
	var b strings.Builder
	if r.Mode == "direct" {
		if r.ModelID != "" {
			fmt.Fprintf(&b, "model = %s\n", q(r.ModelID))
		}
		fmt.Fprintf(&b, "model_provider = \"gcp\"\n\n[model_providers.gcp]\nproject_id = %s\nlocation = %s\n", q(r.ProjectID), q(r.Location))
		if r.CredentialFile != "" {
			fmt.Fprintf(&b, "credential_file = %s\n", q(r.CredentialFile))
		}
		p.Services = append(p.Services, ServiceEndpoint{googleModelHost(r.Location), "model inference", true})
		p.Warnings = append(p.Warnings, "Codex's Google Cloud provider obtains ADC tokens using gcloud; configure workforce/workload federation in ADC where appropriate.")
	} else {
		config := fragment.CodexGateway{Model: r.ModelID, Name: "AIPlex gateway", BaseURL: d.Endpoint, DisableWebSearch: true}
		if r.AuthMode == "gateway-key" {
			config.CredentialEnv = r.CredentialEnv
			p.CredentialBindings = append(p.CredentialBindings, CredentialBinding{r.CredentialRef, r.CredentialEnv})
		} else {
			helper := r.TokenHelper
			config.Helper = &fragment.CodexTokenHelper{Command: helper.Command, Args: helper.Args, TimeoutMS: helper.TimeoutMS, RefreshIntervalMS: helper.RefreshIntervalMS}
			p.Warnings = append(p.Warnings, "Configured token helper must print only the short-lived bearer token. AIPlex did not execute it or inspect credentials.", fmt.Sprintf("Registration field credential_ref (%q) names the credential the helper is expected to obtain; the reference is not resolved here.", r.CredentialRef))
		}
		gateway, err := fragment.RenderCodexGateway(config)
		if err != nil {
			return err
		}
		b.WriteString(gateway.String())
		p.Warnings = append(p.Warnings, "Codex requires Responses-compatible semantics; a Chat Completions endpoint alone is insufficient.")
	}
	p.Artifacts = append(p.Artifacts, Artifact{"~/.codex/config.toml", "toml", "reviewed-fragment", b.String()})
	return nil
}
func renderAntigravity(p *Plan, r Registration, d Destination) {
	if r.Mode == "direct" {
		p.Services = append(p.Services, ServiceEndpoint{"businessaicode.googleapis.com", "global license discovery and model catalog", true}, ServiceEndpoint{"cloudcode-pa.googleapis.com", "global client services and telemetry", true}, ServiceEndpoint{"discoveryengine.googleapis.com", "enterprise license discovery", true}, ServiceEndpoint{googleModelHost(r.Location), "model inference when using project/ADC", true})
		if r.Location == "us" || r.Location == "eu" {
			p.Services = append(p.Services, ServiceEndpoint{"businessaicode." + r.Location + ".rep.googleapis.com", "regional developer-tools orchestration", true})
			p.Warnings = append(p.Warnings, "Regional multi-level *.rep.googleapis.com hostnames need matching regional PSC/DNS; global *.googleapis.com private VIP TLS is insufficient.")
		}
		if r.AuthMode == "adc" {
			p.Artifacts = append(p.Artifacts, Artifact{"workstation environment", "environment", "reviewed-fragment", "AGY_ADC_AUTH=true\nGOOGLE_CLOUD_PROJECT=" + r.ProjectID + "\nGOOGLE_CLOUD_LOCATION=" + r.Location + "\n"})
		} else {
			p.Warnings = append(p.Warnings, "Use Antigravity Business account > Advanced WIF Configuration for workforce sign-in; deploy the organization's workforce provider configuration through its managed identity workflow.")
		}
		p.Warnings = append(p.Warnings, "This direct plan leaves native Google authentication and provider requests outside AIPlex. It emits no native Business AI Code endpoint override. A corporate proxy and trusted CA can be configured separately; proxy environment variables alone do not prevent direct egress, and support must be checked for the installed client and IDE.")
		return
	}
	p.VersionRequirements = append(p.VersionRequirements, "Antigravity App >=2.15.0; agy CLI >=1.2.15; ACP >=1.3.0")
	protocol := "genai"
	if r.Protocol == OpenAIChat {
		protocol = "openai"
	}
	gateway := map[string]any{"enabled": true, "url": d.Endpoint, "wireProtocol": protocol}
	// Omit a plaintext key: AGY_LLM_GATEWAY_API_KEY is populated separately from
	// the opaque credential_ref by the organization's credential distribution.
	target := "~/" + fragment.AntigravityUserConfig
	if r.Managed || r.ProfileID == "antigravity-acp" {
		target = "Antigravity admin_settings.json (MDM)"
	}
	modelsCfg := map[string]any{"defaultModelId": r.ModelID, "list": modelList(r)}
	if r.FlashLiteModel != "" {
		modelsCfg["tiers"] = map[string]any{"flashLite": r.FlashLiteModel}
	}
	addJSON(p, target, map[string]any{"gateway": gateway, "models": modelsCfg})
	if r.ProfileID == "antigravity-acp" {
		addJSON(p, "~/.gemini/antigravity-acp/settings.json", map[string]any{"auth": map[string]any{"type": "gateway"}})
		p.Artifacts = append(p.Artifacts, Artifact{"workstation environment", "environment", "reviewed-fragment", "AGY_LLM_GATEWAY_URL=" + d.Endpoint + "\n"})
	}
	if r.AuthMode == "delegated-oauth" {
		p.CredentialBindings = append(p.CredentialBindings, CredentialBinding{r.CredentialRef, "AIPLEX_OAUTH_PROFILE"})
		p.Commands = append(p.Commands, []string{"aiplex", "identity", "connect", r.CredentialRef})
		p.Warnings = append(p.Warnings, fmt.Sprintf("Delegated OAuth uses `aiplex identity connect <profile>` (profile reference %q) without requiring WIF; obtain and refresh short-lived delegated OAuth tokens via that identity flow rather than configuring Workforce Identity Federation.", r.CredentialRef))
	} else {
		bindEnv, line := credentialTarget(r, "AGY_LLM_GATEWAY_API_KEY")
		p.CredentialBindings = append(p.CredentialBindings, CredentialBinding{r.CredentialRef, bindEnv})
		if line != "" {
			p.Artifacts = append(p.Artifacts, Artifact{"workstation shell", "shell", "reviewed-fragment", line})
		}
	}
	if r.Protocol == CloudCodePA {
		p.Services = append(p.Services, ServiceEndpoint{"cloudcode-pa.googleapis.com", "CloudCode PA client services and telemetry", true})
		p.Warnings = append(p.Warnings, "Protocol google-cloudcode-pa maps to Antigravity wireProtocol \"genai\" in gateway settings; verify that the destination supports required CloudCode PA / Business AI Code operations and qualify live client turns separately.")
	}
	p.PreserveHeaders = []string{"User-Agent", "X-Goog-Api-Client"}
	p.Warnings = append(p.Warnings,
		fragment.AntigravityGatewayVoiceWarning,
		"Antigravity Enterprise Gateway replaces normal Google Account sign-in; the gateway credential is not the developer's Google sign-in token. Google's documented centralized-service-account deployment uses PAYG, not included seat quota. A custom AIPlex Business AI Code upstream does not establish seat entitlement or billing preservation; qualify those with the provider and account before relying on them.",
		"Gateway must preserve attribution headers, optionally inject trusted X-Goog-User-Project, and flush SSE. Only configured control and telemetry operations are served; this is not a wildcard proxy for every native Google client request.",
		"Antigravity web does not support enterprise gateway routing; ACP supports only the genai protocol. Login, license, catalog, update, tool and subprocess traffic are outside this plan's model-route verification.",
		"Client-provided cost-center headers are attribution hints, not trusted user/group identity.",
		"A gateway API key or AIPlex loopback token proxy is not an IAP credential. An IAP-protected endpoint requires a separately supported edge identity arrangement; this plan does not obtain a Google identity token for IAP.",
		"After applying the settings to the actual App, CLI or IDE process, restart it and match an authorized model request to managed AIPlex usage. An MCP tools/list result or reported telemetry record is insufficient. Test direct-provider bypass denial separately.")
	if r.ProfileID == "antigravity-acp" {
		p.Warnings = append(p.Warnings, `JetBrains IDEs and Zed require {"auth": {"type": "gateway"}} in ~/.gemini/antigravity-acp/settings.json and AGY_LLM_GATEWAY_URL / AGY_LLM_GATEWAY_API_KEY in the IDE agent environment (genai only). A shell profile may not reach that process. Choosing an AIPlex upstream at aiplatform.googleapis.com or businessaicode.googleapis.com does not prove included-seat billing. Live ACP model routing and subscription billing have not been qualified.`)
	}
}

func renderAntigravityWeb(p *Plan, r Registration, d Destination) {
	base := strings.TrimRight(d.Endpoint, "/")
	egressBase := egressCalloutFromEndpoint(base)
	installMode := "allowed"
	if r.Managed {
		installMode = "force_installed"
	}
	extEntry := map[string]any{
		"installation_mode":     installMode,
		"runtime_allowed_hosts": []string{"https://antigravity.google"},
		"managed_storage": map[string]any{
			"aiplex_base_url":    base,
			"access_point_id":    d.ID,
			"egress_callout_url": egressBase,
			"mode":               r.Mode,
		},
	}
	if r.Managed {
		extEntry["update_url"] = "https://clients2.google.com/service/update2/crx"
	}
	policyDoc := map[string]any{
		"_comment_antigravity_web":          "Hosted antigravity.google uses interactive Google Workspace sign-in and has no native gateway.enabled setting; deploy Chrome/Edge Enterprise policies via `aiplex mdm export`.",
		"_comment_allowed_domains_for_apps": "AllowedDomainsForApps placeholder: configure browser_policy.allowed_workspace_domains in `pkg/mdm` to enforce Google Workspace domain restrictions.",
		"_comment_url_blocklist":            "URLBlocklist note: configure browser_policy.block_unmanaged_antigravity_web in `pkg/mdm` if blocking unmanaged antigravity.google access.",
		"AllowedDomainsForApps":             "<workspace-domain.example>",
		"URLBlocklist":                      []string{},
		"ExtensionSettings": map[string]any{
			"<chrome-extension-id>": extEntry,
		},
	}
	if r.Mode == "managed-egress" {
		policyDoc["ProxyMode"] = "pac_script"
		policyDoc["ProxyPacUrl"] = egressBase + "/proxy.pac"
		policyDoc["_comment_proxy_pac"] = "Replace ProxyPacUrl with your corporate forward proxy / Secure Web Proxy (SWP) PAC URL routing antigravity.google traffic through an egress proxy calling " + egressBase + "/evaluate."
	} else {
		policyDoc["_comment_gateway_bridge"] = "gateway-bridge configures the managed companion extension to call the CORS-enabled AIPlex web access point at " + base + " without altering native Google Workspace sign-in."
	}
	addJSON(p, "chrome/managed-policy.json", policyDoc)

	if r.Mode == "gateway-bridge" && r.AuthMode == "gateway-key" {
		p.CredentialBindings = append(p.CredentialBindings, CredentialBinding{r.CredentialRef, r.CredentialEnv})
		p.Warnings = append(p.Warnings, "Gateway-bridge with auth_mode \"gateway-key\" does not embed credentials in chrome/managed-policy.json or ExtensionSettings; supply short-lived bearer tokens at runtime via the managed browser session.")
	}

	p.Services = append(p.Services,
		ServiceEndpoint{"antigravity.google", "hosted Antigravity Web application (interactive Google Workspace sign-in)", true},
		ServiceEndpoint{"businessaicode.googleapis.com", "global license discovery and model catalog", true},
		ServiceEndpoint{"cloudcode-pa.googleapis.com", "global client services and telemetry", true},
		ServiceEndpoint{"discoveryengine.googleapis.com", "enterprise license discovery", true},
	)
	p.Warnings = append(p.Warnings,
		"Hosted antigravity.google uses interactive Google Workspace sign-in and has no native gateway URL setting (`gateway.enabled` does NOT apply to Antigravity Web).",
		"Zero tokens, API keys, or secrets are embedded in chrome/managed-policy.json or ExtensionSettings managed storage; replace `<chrome-extension-id>`, `<workspace-domain.example>`, and placeholder PAC URLs via `pkg/mdm` browser_policy.",
	)
	if r.Mode == "managed-egress" {
		p.Warnings = append(p.Warnings, "Mode managed-egress preserves Google Workspace sign-in and Workspace connectors on antigravity.google via Chrome/Edge enterprise proxy policy pointing at a corporate forward proxy / Secure Web Proxy (SWP) calling /api/v1/egress/evaluate. Unlike gateway-bridge, it relies on SWP/network proxy enforcement; Chrome/Edge policy files alone do not inspect payloads or stop unproxied OS egress.")
	} else {
		p.Warnings = append(p.Warnings, "Mode gateway-bridge configures the managed MV3 companion extension (`integrations/chrome-enterprise`) for a CORS-enabled AIPlex web access point (/ap/{id}). Unlike managed-egress, gateway-bridge does not proxy native antigravity.google backend traffic or block unmanaged network egress without a corporate forward proxy / SWP.")
	}
	if !r.Managed {
		p.Warnings = append(p.Warnings, "Set managed=true to emit force_installed ExtensionSettings policy for enterprise MDM deployment.")
	}
}

func egressCalloutFromEndpoint(base string) string {
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return base + "/api/v1/egress"
	}
	p := strings.TrimRight(u.Path, "/")
	if idx := strings.Index(p, "/ap/"); idx >= 0 {
		p = p[:idx]
	} else {
		p = strings.TrimSuffix(p, "/ap")
	}
	u.Path = p + "/api/v1/egress"
	u.RawPath = ""
	return u.String()
}
func renderClaudeCode(p *Plan, r Registration, d Destination) {
	if r.Mode == "claude-apps-gateway" {
		if r.Managed {
			addJSON(p, "Claude Code managed-settings.json (MDM)", map[string]any{"forceLoginMethod": "gateway", "forceLoginGatewayUrl": d.Endpoint, "parentSettingsBehavior": "merge"})
		} else {
			addJSON(p, "~/.claude/settings.json", map[string]any{"forceLoginMethod": "gateway", "forceLoginGatewayUrl": d.Endpoint})
			p.VersionRequirements = append(p.VersionRequirements, "Claude Code >=2.1.295 for gateway login settings in the user file")
		}
		p.Warnings = append(p.Warnings, "Claude apps gateway sign-in requires a human browser device flow; unattended CI must use provider authentication directly.", "Gateway-native managed settings require the deployed Claude apps gateway protocol and supported client version, not a generic Messages proxy.")
		return
	}
	target := "~/.claude/settings.json"
	if r.Managed {
		target = "Claude Code managed-settings.json (MDM)"
	}
	env := map[string]string{}
	if r.Mode == "direct" {
		env["CLAUDE_CODE_USE_VERTEX"] = "1"
		env["ANTHROPIC_VERTEX_PROJECT_ID"] = r.ProjectID
		env["CLOUD_ML_REGION"] = r.Location
		p.Services = append(p.Services, ServiceEndpoint{googleModelHost(r.Location), "Claude Vertex rawPredict inference", true})
	} else {
		if r.Protocol == VertexAnthropic {
			env["CLAUDE_CODE_USE_VERTEX"] = "1"
			env["CLAUDE_CODE_SKIP_VERTEX_AUTH"] = "1"
			env["ANTHROPIC_VERTEX_BASE_URL"] = d.Endpoint
			project, location := r.ProjectID, r.Location
			if project == "" {
				project = d.ProjectID
			}
			if location == "" {
				location = d.Location
			}
			env["ANTHROPIC_VERTEX_PROJECT_ID"] = project
			env["CLOUD_ML_REGION"] = location
		}
		if r.Protocol == Messages {
			// The same fragment `aiplex connect --write` renders for Claude Code.
			helper := ""
			if r.AuthMode == "token-helper" {
				helper = fragment.ShellCommand(append([]string{r.TokenHelper.Command}, r.TokenHelper.Args...))
				p.Warnings = append(p.Warnings, "Claude Code runs the apiKeyHelper command for the gateway credential; it must print only the short-lived token. AIPlex did not execute it or inspect credentials. An ANTHROPIC_AUTH_TOKEN set in the workstation environment takes precedence over apiKeyHelper.")
			} else {
				bindClaudeToken(p, r)
			}
			p.Artifacts = append(p.Artifacts, Artifact{target, "json", "reviewed-fragment", string(fragment.ClaudeCodeSettings(d.Endpoint, r.ModelID, helper))})
			addClaudeCopyLine(p, r)
			p.PreserveHeaders = []string{"anthropic-beta", "anthropic-version"}
			p.Warnings = append(p.Warnings, "Forward unknown provider-native fields and streaming events unchanged; preserve final message_delta/message_stop events and upstream error headers.")
			return
		}
		bindClaudeToken(p, r)
	}
	if r.ModelID != "" {
		env["ANTHROPIC_MODEL"] = r.ModelID
	}
	addJSON(p, target, map[string]any{"env": env})
	addClaudeCopyLine(p, r)
	p.PreserveHeaders = []string{"anthropic-beta", "anthropic-version"}
	p.Warnings = append(p.Warnings, "Forward unknown provider-native fields and streaming events unchanged; preserve final message_delta/message_stop events and upstream error headers.")
}
func renderClaudeDesktop(p *Plan, r Registration, d Destination) {
	addJSON(p, "Claude Desktop managed configuration (MDM)", map[string]any{"bootstrapUrl": strings.TrimSuffix(d.Endpoint, "/") + "/user/bootstrap"})
	p.Warnings = append(p.Warnings, "The Claude apps gateway must opt this user/group policy into desktop and provide /user/bootstrap; generic ANTHROPIC_BASE_URL does not configure Claude Desktop.", "CLI and Desktop sign in separately; deploy parentSettingsBehavior=merge on embedded Claude Code hosts to apply gateway egress policy.")
}
func renderGeminiCLI(p *Plan, r Registration, d Destination) {
	// The same settings fragment `aiplex connect --write` renders; the base URL
	// and key have no settings-file key, so they are environment variables.
	p.Artifacts = append(p.Artifacts, Artifact{"~/.gemini/settings.json", "json", "reviewed-fragment", string(fragment.GeminiCLISettings(r.ModelID))})
	p.Artifacts = append(p.Artifacts, Artifact{"workstation environment", "environment", "reviewed-fragment", fragment.GeminiBaseURLEnv + "=" + d.Endpoint + "\n"})
	bindEnv, line := credentialTarget(r, fragment.GeminiKeyEnv)
	p.CredentialBindings = append(p.CredentialBindings, CredentialBinding{r.CredentialRef, bindEnv})
	if line != "" {
		p.Artifacts = append(p.Artifacts, Artifact{"workstation shell", "shell", "reviewed-fragment", line})
	}
	p.Warnings = append(p.Warnings, "Gemini CLI sends "+fragment.GeminiKeyEnv+" as the API key; resolve credential_ref at the workstation or trusted launcher, the token is not stored in this plan.", "Gemini CLI has no credential helper setting, so a short-lived token must be placed in "+fragment.GeminiKeyEnv+" by the launcher.", "This selects Gemini API-key authentication. GOOGLE_GEMINI_BASE_URL applies to that flow; it does not reroute normal Google OAuth / Code Assist sign-in or native Antigravity Business AI Code traffic.", "The settings fragment is the one `aiplex connect --write` writes, which was observed with Gemini CLI 0.67 (2026-11-10); this plan itself has not been validated against a running client.")
}

// claudeTokenEnv is the variable Claude Code reads for a bearer credential.
const claudeTokenEnv = fragment.ClaudeCodeTokenEnv

// credentialTarget is the variable credential_ref is bound to. Claude Code and
// Gemini CLI each read one fixed variable; when credential_env names another
// one (where the launcher holds the credential), the reference is bound to that
// variable and the plan adds the shell line copying it into the client's own,
// so a launcher that follows the binding and then runs the line ends up with
// the credential, never an empty value.
func credentialTarget(r Registration, clientEnv string) (bindEnv, copyLine string) {
	if r.CredentialEnv != "" && r.CredentialEnv != clientEnv {
		return r.CredentialEnv, fragment.CopyLine(clientEnv, r.CredentialEnv) + "\n"
	}
	return clientEnv, ""
}

// bindClaudeToken binds credential_ref to the variable Claude Code reads (or to
// credential_env, see credentialTarget).
func bindClaudeToken(p *Plan, r Registration) {
	env, _ := credentialTarget(r, claudeTokenEnv)
	p.CredentialBindings = append(p.CredentialBindings, CredentialBinding{r.CredentialRef, env})
	p.Warnings = append(p.Warnings, "Resolve credential_ref at the workstation or trusted launcher; the returned token is not stored in this plan.")
}

// addClaudeCopyLine adds, after the settings fragment, the copy line from
// credentialTarget.
func addClaudeCopyLine(p *Plan, r Registration) {
	if r.AuthMode != "gateway-key" {
		return
	}
	if _, line := credentialTarget(r, claudeTokenEnv); line != "" {
		p.Artifacts = append(p.Artifacts, Artifact{"workstation shell", "shell", "reviewed-fragment", line})
	}
}
