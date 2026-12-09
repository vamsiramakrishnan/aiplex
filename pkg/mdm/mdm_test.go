package mdm

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestRenderJamfAndIntuneAndFleet(t *testing.T) {
	// Jamf macOS bundle with all clients + guardrails + token-proxy daemon.
	jamf, err := Render(Request{
		AccessPointID: "eng-prod",
		BaseURL:       "https://aiplex.example.com",
		ContextName:   "prod",
		Organization:  "Acme Corp",
		MDMTarget:     TargetJamf,
		OS:            OSMacOS,
		Clients:       []string{ClientClaudeCode, ClientCodex, ClientGeminiCLI, ClientAntigravity, ClientAntigravityACP, ClientBranchyard},
		DefaultModel:  "claude-sonnet-4-5",
		Guardrails: Guardrails{
			DisableBypassPermissions: true,
			ManagedPermissionsOnly:   true,
			ManagedHooksOnly:         true,
			ManagedMCPServersOnly:    true,
			EnableTelemetry:          true,
			IncludeTokenProxyDaemon:  true,
		},
	})
	if err != nil {
		t.Fatalf("render jamf: %v", err)
	}
	var foundMobileConfig, foundLaunchAgent, foundClaude, foundCodex bool
	for _, a := range jamf.Artifacts {
		if strings.Contains(a.Content, "sk-ant-") || strings.Contains(a.Content, "eyJhbGci") {
			t.Fatalf("artifact %s leaked secret-like string", a.Path)
		}
		if strings.HasSuffix(a.Path, ".mobileconfig") {
			foundMobileConfig = true
			var parsed any
			if err := xml.Unmarshal([]byte(a.Content), &parsed); err != nil {
				t.Fatalf("invalid mobileconfig XML: %v", err)
			}
		}
		if strings.HasSuffix(a.Path, ".plist") {
			foundLaunchAgent = true
			var parsed any
			if err := xml.Unmarshal([]byte(a.Content), &parsed); err != nil {
				t.Fatalf("invalid launchagent plist XML: %v", err)
			}
		}
		if a.Path == "managed/claude-code-managed-settings.json" {
			foundClaude = true
			for _, want := range []string{"disableBypassPermissionsMode", "allowManagedMcpServersOnly", `"OTEL_LOG_TOOL_DETAILS": "1"`, `"CLAUDE_CODE_PROPAGATE_TRACEPARENT": "1"`, `"CLAUDE_CODE_ENHANCED_TELEMETRY_BETA": "1"`} {
				if !strings.Contains(a.Content, want) {
					t.Fatalf("claude managed settings missing %s:\n%s", want, a.Content)
				}
			}
			if strings.Contains(a.Content, "OTEL_LOG_USER_PROMPTS") {
				t.Fatalf("claude managed settings must never enable prompt logging: %s", a.Content)
			}
		}
		if a.Path == "managed/codex-managed-config.toml" {
			foundCodex = true
			for _, want := range []string{"[otel.exporter.otlp-http]", "[otel.metrics_exporter.otlp-http]", "/v1/metrics", `protocol = "binary"`} {
				if !strings.Contains(a.Content, want) {
					t.Fatalf("codex managed config missing %s:\n%s", want, a.Content)
				}
			}
		}
	}
	if !foundMobileConfig || !foundLaunchAgent || !foundClaude || !foundCodex {
		t.Fatalf("missing expected artifacts: mobileconfig=%v launchagent=%v claude=%v codex=%v", foundMobileConfig, foundLaunchAgent, foundClaude, foundCodex)
	}

	// Intune Windows bundle.
	intune, err := Render(Request{
		AccessPointID: "eng-prod",
		BaseURL:       "https://aiplex.example.com",
		MDMTarget:     TargetIntune,
		OS:            OSWindows,
		Clients:       []string{ClientClaudeCode, ClientCodex},
		Guardrails:    Guardrails{IncludeTokenProxyDaemon: true},
	})
	if err != nil {
		t.Fatalf("render intune: %v", err)
	}
	var foundPSRemediate, foundPSDetect bool
	for _, a := range intune.Artifacts {
		if strings.Contains(a.Path, "intune-remediate") {
			foundPSRemediate = true
		}
		if strings.Contains(a.Path, "intune-detect") {
			foundPSDetect = true
		}
	}
	if !foundPSRemediate || !foundPSDetect {
		t.Fatalf("expected intune powershell scripts")
	}

	// FleetDM Linux bundle.
	fleet, err := Render(Request{
		AccessPointID: "eng-prod",
		BaseURL:       "https://aiplex.example.com",
		MDMTarget:     TargetFleet,
		OS:            OSLinux,
		Clients:       []string{ClientClaudeCode, ClientGeminiCLI},
		Guardrails:    Guardrails{IncludeTokenProxyDaemon: true, EnableTelemetry: true},
	})
	if err != nil {
		t.Fatalf("render fleet: %v", err)
	}
	var foundFleetYAML, foundSystemd bool
	for _, a := range fleet.Artifacts {
		if strings.Contains(a.Path, "fleet-policy") && strings.Contains(a.Content, "SELECT 1 WHERE") {
			foundFleetYAML = true
		}
		if strings.HasSuffix(a.Path, ".service") {
			foundSystemd = true
		}
	}
	if !foundFleetYAML || !foundSystemd {
		t.Fatalf("expected fleet policy and systemd unit")
	}

	// Jamf on Windows must fail closed.
	if _, err := Render(Request{AccessPointID: "eng", BaseURL: "https://aiplex.example.com", MDMTarget: TargetJamf, OS: OSWindows, Clients: []string{ClientClaudeCode}}); err == nil {
		t.Fatalf("expected error for Jamf on Windows")
	}
}

func TestRenderWithPolicyAllowedModels(t *testing.T) {
	b, err := Render(Request{
		AccessPointID: "ide",
		BaseURL:       "https://aiplex.example.com",
		MDMTarget:     TargetFiles,
		OS:            OSMacOS,
		Clients:       []string{ClientAntigravity, ClientBranchyard},
		DefaultModel:  "gemini-2.5-flash",
		AllowedModels: []string{"gemini-2.5-flash", "claude-sonnet-4-5"},
	})
	if err != nil {
		t.Fatalf("Render with AllowedModels failed: %v", err)
	}
	var sawAgy, sawBY bool
	for _, a := range b.Artifacts {
		if a.Path == "managed/antigravity-admin-settings.json" {
			sawAgy = true
			if !strings.Contains(a.Content, `"defaultModelId": "gemini-2.5-flash"`) ||
				!strings.Contains(a.Content, `"modelId": "gemini-2.5-flash"`) ||
				!strings.Contains(a.Content, `"modelId": "claude-sonnet-4-5"`) {
				t.Fatalf("antigravity admin_settings missing projected models:\n%s", a.Content)
			}
		}
		if a.Path == "managed/branchyard-aiplex.toml" {
			sawBY = true
			if !strings.Contains(a.Content, `allow = ["gemini-2.5-flash", "claude-sonnet-4-5"]`) {
				t.Fatalf("branchyard config missing projected allowlist:\n%s", a.Content)
			}
		}
	}
	if !sawAgy || !sawBY {
		t.Fatalf("missing artifacts: agy=%v by=%v", sawAgy, sawBY)
	}
}

func TestMDMCanonicalCLIPathAndDefaultTokenProxyAddr(t *testing.T) {
	if DefaultTokenProxyAddr != "127.0.0.1:8787" {
		t.Fatalf("DefaultTokenProxyAddr = %q, want 127.0.0.1:8787", DefaultTokenProxyAddr)
	}
	if POSIXManagedCLIPath != "/opt/aiplex/bin/aiplex" {
		t.Fatalf("POSIXManagedCLIPath = %q, want /opt/aiplex/bin/aiplex", POSIXManagedCLIPath)
	}

	for _, tc := range []struct {
		osName     string
		daemonPath string
		wantDaemon string
		launcher   string
		wantCLI    string
	}{
		{
			osName:     OSMacOS,
			daemonPath: "daemon/com.aiplex.token-proxy.plist",
			wantDaemon: "<string>/opt/aiplex/bin/aiplex</string>",
			launcher:   "launchers/aiplex-gemini.sh",
			wantCLI:    "AIPLEX_CLI=/opt/aiplex/bin/aiplex",
		},
		{
			osName:     OSLinux,
			daemonPath: "daemon/aiplex-token-proxy.service",
			wantDaemon: "ExecStart=/opt/aiplex/bin/aiplex --context corp auth token-proxy eng-prod --listen 127.0.0.1:8787",
			launcher:   "launchers/aiplex-gemini.sh",
			wantCLI:    "AIPLEX_CLI=/opt/aiplex/bin/aiplex",
		},
		{
			osName:     OSWindows,
			daemonPath: "daemon/aiplex-token-proxy-task.xml",
			wantDaemon: "<Arguments>--context corp auth token-proxy eng-prod --listen 127.0.0.1:8787</Arguments>",
			launcher:   "launchers/aiplex-gemini.ps1",
			wantCLI:    `AIPlex\bin\aiplex.exe`,
		},
	} {
		t.Run(tc.osName, func(t *testing.T) {
			withDaemon, err := Render(Request{
				AccessPointID: "eng-prod",
				BaseURL:       "https://aiplex.example.com",
				ContextName:   "corp",
				MDMTarget:     TargetFiles,
				OS:            tc.osName,
				Clients:       []string{ClientGeminiCLI},
				Guardrails:    Guardrails{IncludeTokenProxyDaemon: true},
			})
			if err != nil {
				t.Fatalf("Render with daemon: %v", err)
			}
			daemon := findArtifact(t, withDaemon, tc.daemonPath)
			if !strings.Contains(daemon.Content, tc.wantDaemon) {
				t.Fatalf("daemon %s missing %q:\n%s", tc.daemonPath, tc.wantDaemon, daemon.Content)
			}
			if strings.Contains(daemon.Content, "/usr/local/bin/aiplex") {
				t.Fatalf("daemon %s still references stale /usr/local/bin/aiplex:\n%s", tc.daemonPath, daemon.Content)
			}
			readme := findArtifact(t, withDaemon, "README.md")
			if strings.Contains(readme.Content, "/usr/local/bin/aiplex ") {
				t.Fatalf("README still references stale /usr/local/bin/aiplex:\n%s", readme.Content)
			}
			if tc.osName != OSWindows && !strings.Contains(readme.Content, "Verify /opt/aiplex/bin/aiplex exists before activation.") {
				t.Fatalf("README missing canonical POSIX CLI verification step:\n%s", readme.Content)
			}

			direct, err := Render(Request{
				AccessPointID: "eng-prod",
				BaseURL:       "https://aiplex.example.com",
				ContextName:   "corp",
				MDMTarget:     TargetFiles,
				OS:            tc.osName,
				Clients:       []string{ClientGeminiCLI},
			})
			if err != nil {
				t.Fatalf("Render direct: %v", err)
			}
			launcher := findArtifact(t, direct, tc.launcher)
			if !strings.Contains(launcher.Content, tc.wantCLI) {
				t.Fatalf("launcher %s missing %q:\n%s", tc.launcher, tc.wantCLI, launcher.Content)
			}
		})
	}
}
