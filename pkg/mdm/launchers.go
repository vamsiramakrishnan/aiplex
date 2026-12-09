package mdm

import (
	"fmt"
	"net"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	fragment "github.com/vamsiramakrishnan/aiplex/pkg/harnessfragment"
)

var hostnameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)

func validateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || strings.ContainsAny(raw, "?#\\\x00\r\n\t") ||
		(u.Scheme != "https" && u.Scheme != "http") ||
		(u.Path != "" && (path.Clean(u.Path) != u.Path || u.EscapedPath() != u.Path)) {
		return fmt.Errorf("base_url must be a canonical HTTPS URL without credentials, query, fragment or encoded path (HTTP is allowed only on loopback)")
	}
	if !hostnameRE.MatchString(u.Hostname()) && net.ParseIP(u.Hostname()) == nil {
		return fmt.Errorf("base_url has an invalid host")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("base_url has an invalid port")
		}
	}
	if u.Scheme == "http" && !loopbackHost(u.Hostname()) {
		return fmt.Errorf("base_url requires HTTPS except for loopback development")
	}
	return nil
}

func loopbackHost(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

func validateTokenProxyAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || !loopbackHost(host) {
		return fmt.Errorf("token_proxy_addr must name a loopback host and a fixed port, for example %s", DefaultTokenProxyAddr)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("token_proxy_addr requires a fixed port between 1 and 65535")
	}
	return nil
}

// buildGeminiLauncher sets the process environment that settings.json cannot
// carry. The wrapper has a distinct name so it never recursively executes itself
// or claims that users cannot invoke another installed Gemini binary.
const macGeminiLauncher = "/Library/Application Support/aiplex/bin/aiplex-gemini"

func buildGeminiLauncher(req Request, endpoint string) Artifact {
	if req.OS == OSWindows {
		return buildGeminiPowerShellLauncher(req, endpoint)
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\nset -eu\n# Run this launcher as the developer after aiplex login, never as the MDM installer.\n")
	b.WriteString("# This configures this process; mandatory egress enforcement is separate.\n")
	b.WriteString(fragment.ExportLine(fragment.GeminiBaseURLEnv, endpoint) + "\n")
	b.WriteString(fragment.ExportLine("GEMINI_CLI_SYSTEM_SETTINGS_PATH", systemPath(req.OS, ClientGeminiCLI)) + "\n")
	if req.Guardrails.IncludeTokenProxyDaemon {
		b.WriteString("# Non-secret marker: the separately activated loopback proxy replaces it.\nexport AIPLEX_TOKEN=aiplex-loopback\n")
	} else {
		args := fragment.ShellCommand([]string{"--context", req.ContextName, "auth", "print-token"})
		_, _ = fmt.Fprintf(&b, "AIPLEX_CLI=%s\nif [ ! -x \"$AIPLEX_CLI\" ]; then\n  AIPLEX_CLI=aiplex\nfi\n", POSIXManagedCLIPath)
		_, _ = fmt.Fprintf(&b, "if ! AIPLEX_TOKEN=\"$(unset AIPLEX_TOKEN AIPLEX_URL AIPLEX_CONTEXT; \"$AIPLEX_CLI\" %s)\"; then\n  printf 'AIPlex credential resolution failed; run aiplex --context %s login.\\n' >&2\n  exit 1\nfi\n", args, req.ContextName)
		b.WriteString("case \"$AIPLEX_TOKEN\" in\n  ''|*[[:space:]]*) printf 'AIPlex did not return a nonempty single-line token.\\n' >&2; exit 1 ;;\nesac\nexport AIPLEX_TOKEN\n")
	}
	b.WriteString(fragment.CopyLine(fragment.GeminiKeyEnv, "AIPLEX_TOKEN") + "\n")
	if req.Guardrails.EnableTelemetry {
		b.WriteString(fragment.ExportLine("GEMINI_TELEMETRY_OTLP_ENDPOINT", geminiOTLPEndpoint(req)) + "\n")
		b.WriteString("export GEMINI_TELEMETRY_ENABLED=true\nexport GEMINI_TELEMETRY_OTLP_PROTOCOL=http\nexport GEMINI_TELEMETRY_LOG_PROMPTS=false\n")
		b.WriteString("export GEMINI_TELEMETRY_OTLP_HEADERS=\"Authorization=Bearer $AIPLEX_TOKEN\"\n")
	}
	b.WriteString("exec gemini \"$@\"\n")
	target := "/usr/local/bin/aiplex-gemini"
	if req.OS == OSMacOS {
		target = macGeminiLauncher
	}
	return Artifact{
		Path: "launchers/aiplex-gemini.sh", TargetPath: target, Format: "shell",
		Description: "Developer launcher setting Gemini model routing and resolving the selected AIPlex credential at runtime; no token is stored in this file.",
		Content:     b.String(),
	}
}

func powerShellLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func buildGeminiPowerShellLauncher(req Request, endpoint string) Artifact {
	var b strings.Builder
	b.WriteString("# Run as the developer after aiplex login. Use your organization's script signing policy.\n# This configures this process; mandatory egress enforcement is separate.\n$ErrorActionPreference = 'Stop'\n")
	b.WriteString("$names = @('GOOGLE_GEMINI_BASE_URL', 'GEMINI_CLI_SYSTEM_SETTINGS_PATH', 'AIPLEX_TOKEN', 'AIPLEX_URL', 'AIPLEX_CONTEXT', 'GEMINI_API_KEY', 'GEMINI_TELEMETRY_OTLP_HEADERS', 'GEMINI_TELEMETRY_OTLP_ENDPOINT', 'GEMINI_TELEMETRY_OTLP_PROTOCOL', 'GEMINI_TELEMETRY_LOG_PROMPTS', 'GEMINI_TELEMETRY_ENABLED')\n$previous = @{}\nforeach ($name in $names) { $previous[$name] = [Environment]::GetEnvironmentVariable($name, 'Process') }\ntry {\n")
	fmt.Fprintf(&b, "  $env:GOOGLE_GEMINI_BASE_URL = %s\n  $env:GEMINI_CLI_SYSTEM_SETTINGS_PATH = Join-Path ([Environment]::GetFolderPath('CommonApplicationData')) 'gemini-cli\\settings.json'\n", powerShellLiteral(endpoint))
	if req.Guardrails.IncludeTokenProxyDaemon {
		b.WriteString("  # Non-secret marker: the separately activated loopback proxy replaces it.\n  $env:AIPLEX_TOKEN = 'aiplex-loopback'\n")
	} else {
		b.WriteString("  foreach ($name in @('AIPLEX_TOKEN', 'AIPLEX_URL', 'AIPLEX_CONTEXT')) { [Environment]::SetEnvironmentVariable($name, $null, 'Process') }\n")
		b.WriteString("  $aiplexCli = Join-Path ([Environment]::GetFolderPath('ProgramFiles')) 'AIPlex\\bin\\aiplex.exe'\n  if (-not (Test-Path -LiteralPath $aiplexCli -PathType Leaf)) { $aiplexCli = 'aiplex' }\n")
		_, _ = fmt.Fprintf(&b, "  $token = & $aiplexCli --context %s auth print-token\n  if ($LASTEXITCODE -ne 0) { throw 'AIPlex credential resolution failed; run aiplex login for the configured context.' }\n", powerShellLiteral(req.ContextName))
		b.WriteString("  if ($token -isnot [string] -or [string]::IsNullOrWhiteSpace($token) -or $token -match '\\s') { throw 'AIPlex did not return a nonempty single-line token.' }\n  $env:AIPLEX_TOKEN = $token\n")
	}
	b.WriteString("  $env:GEMINI_API_KEY = $env:AIPLEX_TOKEN\n")
	if req.Guardrails.EnableTelemetry {
		fmt.Fprintf(&b, "  $env:GEMINI_TELEMETRY_OTLP_ENDPOINT = %s\n", powerShellLiteral(geminiOTLPEndpoint(req)))
		b.WriteString("  $env:GEMINI_TELEMETRY_ENABLED = 'true'\n  $env:GEMINI_TELEMETRY_OTLP_PROTOCOL = 'http'\n  $env:GEMINI_TELEMETRY_LOG_PROMPTS = 'false'\n")
		b.WriteString("  $env:GEMINI_TELEMETRY_OTLP_HEADERS = \"Authorization=Bearer $env:AIPLEX_TOKEN\"\n")
	}
	b.WriteString("  & gemini @args\n  $clientExitCode = $LASTEXITCODE\n} finally {\n  foreach ($name in $names) { [Environment]::SetEnvironmentVariable($name, $previous[$name], 'Process') }\n  Remove-Variable token -ErrorAction SilentlyContinue\n}\nexit $clientExitCode\n")
	return Artifact{
		Path: "launchers/aiplex-gemini.ps1", TargetPath: `C:\ProgramData\aiplex\bin\aiplex-gemini.ps1`, Format: "powershell",
		Description: "Developer PowerShell launcher setting Gemini model routing and resolving credentials at runtime; restores the caller's process environment when the client exits.",
		Content:     b.String(),
	}
}

func geminiOTLPEndpoint(req Request) string {
	if req.Guardrails.IncludeTokenProxyDaemon {
		return "http://" + req.TokenProxyAddr + "/otlp"
	}
	return req.BaseURL + "/otlp"
}

func antigravityNextStep(req Request, client, endpoint string) string {
	credential := fmt.Sprintf("resolve AGY_LLM_GATEWAY_API_KEY from `aiplex --context %s auth print-token` in the trusted launcher", req.ContextName)
	if req.Guardrails.IncludeTokenProxyDaemon {
		credential = "set AGY_LLM_GATEWAY_API_KEY to the non-secret marker aiplex-loopback only after activating the loopback token proxy"
	}
	step := fmt.Sprintf("For %s, supply AGY_LLM_GATEWAY_URL=%s and AGY_LLM_GATEWAY_WIRE_PROTOCOL=genai to the actual client process, and %s. The managed file contains no credential.", client, endpoint, credential)
	if client == ClientAntigravityACP {
		step += " Deploy managed/antigravity-acp-settings.json in each developer's ~/.gemini/antigravity-acp/settings.json; system install scripts intentionally skip per-user files. Set the gateway environment in the JetBrains/Zed agent configuration, not only a shell profile."
	} else {
		step += " An App or IDE launched from the desktop may not inherit shell variables; deploy credentials through your approved launcher or device-management identity integration."
	}
	return step
}

func tokenProxyActivation(req Request) string {
	switch req.OS {
	case OSMacOS:
		return "After developer login, load /Library/LaunchAgents/com.aiplex.token-proxy.plist in that user's launchd GUI session and verify the listener. Installing the plist does not start it. Verify " + POSIXManagedCLIPath + " exists before activation."
	case OSWindows:
		return "Register daemon/aiplex-token-proxy-task.xml in Task Scheduler for the signed-in developer with interactive-token logon, start it, and verify the listener. Writing the XML does not register or start the task; aiplex.exe must be available to that user."
	default:
		return "After developer login, run `systemctl --user daemon-reload` and `systemctl --user enable --now aiplex-token-proxy.service`, then verify the listener. Installing the unit does not start it. Verify " + POSIXManagedCLIPath + " exists before activation."
	}
}

func buildOnboardingReadme(bundle Bundle) Artifact {
	var b strings.Builder
	b.WriteString("# Apply and verify the managed client configuration\n\nThese are generated artifacts. No workstation or MDM service has been changed by this export.\n\n## Boundaries\n\n")
	for _, warning := range bundle.Warnings {
		fmt.Fprintf(&b, "- %s\n", warning)
	}
	b.WriteString("\n## Required steps\n\n")
	for i, step := range bundle.NextSteps {
		fmt.Fprintf(&b, "%d. %s\n", i+1, step)
	}
	b.WriteString("\nThe direct Gemini launcher resolves a token once per process; restart it when that token expires. The optional local proxy refreshes the AIPlex token while running and fails closed when it is unavailable or expired. macOS launchd and Windows Task Scheduler activation, PowerShell execution, App/IDE environment inheritance, and live BAIC subscription billing require qualification on your fleet.\n")
	return Artifact{Path: "README.md", Format: "markdown", Description: "Required activation and verification steps, credential and IAP boundaries, and qualification limits.", Content: b.String()}
}
