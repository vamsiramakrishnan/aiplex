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
	var foundMobileConfig, foundLaunchAgent, foundClaude bool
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
			if !strings.Contains(a.Content, "disableBypassPermissionsMode") || !strings.Contains(a.Content, "allowManagedMcpServersOnly") {
				t.Fatalf("missing claude guardrails: %s", a.Content)
			}
		}
	}
	if !foundMobileConfig || !foundLaunchAgent || !foundClaude {
		t.Fatalf("missing expected artifacts: mobileconfig=%v launchagent=%v claude=%v", foundMobileConfig, foundLaunchAgent, foundClaude)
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
