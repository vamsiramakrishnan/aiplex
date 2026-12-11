package mdm

import (
	"encoding/json"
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

func TestRenderAntigravityDynamicVsStaticDiscovery(t *testing.T) {
	// 1. Dynamic mode suppresses models.list for Antigravity & Antigravity ACP
	//    while preserving gateway + defaultModelId and Branchyard allow=[...].
	dynBundle, err := Render(Request{
		AccessPointID:      "ide",
		BaseURL:            "https://aiplex.example.com",
		MDMTarget:          TargetFiles,
		OS:                 OSMacOS,
		Clients:            []string{ClientAntigravity, ClientAntigravityACP, ClientBranchyard},
		DefaultModel:       "gemini-2.5-flash-lite",
		AllowedModels:      []string{"gemini-2.5-flash", "gemini-2.5-pro"},
		ModelDiscovery:     ModelDiscoveryDynamic,
		PinnedClientModels: []string{"gemini-2.5-flash-lite"},
	})
	if err != nil {
		t.Fatalf("Render dynamic failed: %v", err)
	}
	var checkedAgy, checkedACP, checkedBY bool
	for _, a := range dynBundle.Artifacts {
		switch a.Path {
		case "managed/antigravity-admin-settings.json", "managed/antigravity-acp-admin-settings.json":
			var cfg map[string]any
			if err := json.Unmarshal([]byte(a.Content), &cfg); err != nil {
				t.Fatal(err)
			}
			gw, _ := cfg["gateway"].(map[string]any)
			if gw["enabled"] != true || gw["wireProtocol"] != "genai" {
				t.Fatalf("%s missing gateway config: %s", a.Path, a.Content)
			}
			modelsCfg, _ := cfg["models"].(map[string]any)
			if modelsCfg["defaultModelId"] != "gemini-2.5-flash-lite" {
				t.Fatalf("%s expected defaultModelId, got %s", a.Path, a.Content)
			}
			if _, hasList := modelsCfg["list"]; hasList {
				t.Fatalf("%s dynamic mode must omit models.list, got %s", a.Path, a.Content)
			}
			if a.Path == "managed/antigravity-admin-settings.json" {
				checkedAgy = true
			} else {
				checkedACP = true
			}
		case "managed/branchyard-aiplex.toml":
			checkedBY = true
			if !strings.Contains(a.Content, `allow = ["gemini-2.5-flash", "gemini-2.5-pro"]`) {
				t.Fatalf("branchyard config lost allowlist in dynamic mode:\n%s", a.Content)
			}
		}
	}
	if !checkedAgy || !checkedACP || !checkedBY {
		t.Fatalf("missing artifacts: agy=%v acp=%v by=%v", checkedAgy, checkedACP, checkedBY)
	}
	joinedWarnings := strings.Join(dynBundle.Warnings, "\n")
	if !strings.Contains(joinedWarnings, "Tier 1 vs. Tier 3") {
		t.Fatalf("expected external Tier 1 vs Tier 3 precedence warning, got %v", dynBundle.Warnings)
	}

	// Dynamic mode without DefaultModel omits models block altogether.
	noDef, err := Render(Request{
		AccessPointID:  "ide",
		BaseURL:        "https://aiplex.example.com",
		MDMTarget:      TargetFiles,
		OS:             OSLinux,
		Clients:        []string{ClientAntigravity},
		AllowedModels:  []string{"gemini-2.5-flash"},
		ModelDiscovery: ModelDiscoveryDynamic,
	})
	if err != nil {
		t.Fatalf("Render dynamic without default failed: %v", err)
	}
	for _, a := range noDef.Artifacts {
		if a.Path == "managed/antigravity-admin-settings.json" {
			var cfg map[string]any
			if err := json.Unmarshal([]byte(a.Content), &cfg); err != nil {
				t.Fatal(err)
			}
			if _, hasModels := cfg["models"]; hasModels {
				t.Fatalf("dynamic mode without defaultModelId must omit models block, got %s", a.Content)
			}
		}
	}

	// 2. Static mode includes PinnedClientModels even if AllowedModels is empty.
	staticPinned, err := Render(Request{
		AccessPointID:      "ide",
		BaseURL:            "https://aiplex.example.com",
		MDMTarget:          TargetFiles,
		OS:                 OSMacOS,
		Clients:            []string{ClientAntigravity},
		ModelDiscovery:     ModelDiscoveryStatic,
		PinnedClientModels: []string{"gemini-2.5-flash-lite"},
	})
	if err != nil {
		t.Fatalf("Render static with pinned failed: %v", err)
	}
	for _, a := range staticPinned.Artifacts {
		if a.Path == "managed/antigravity-admin-settings.json" && !strings.Contains(a.Content, `"modelId": "gemini-2.5-flash-lite"`) {
			t.Fatalf("expected pinned_client_models in static models.list, got %s", a.Content)
		}
	}

	// 3. Invalid model_discovery fails closed.
	if _, err := Render(Request{
		AccessPointID:  "ide",
		BaseURL:        "https://aiplex.example.com",
		MDMTarget:      TargetFiles,
		OS:             OSMacOS,
		Clients:        []string{ClientAntigravity},
		ModelDiscovery: "bogus",
	}); err == nil {
		t.Fatal("expected error for invalid model_discovery")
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

func TestRenderAntigravityModelTiers(t *testing.T) {
	for _, tc := range []struct {
		name          string
		clients       []string
		defaultModel  string
		allowedModels []string
		flashLite     string
		wantList      []string
	}{
		{
			name:          "antigravity_appends_flash_lite_to_list",
			clients:       []string{ClientAntigravity, ClientAntigravityACP},
			defaultModel:  "gemini-2.5-pro",
			allowedModels: []string{"gemini-2.5-pro", "claude-sonnet-4-5"},
			flashLite:     "gemini-2.5-flash-lite",
			wantList:      []string{"gemini-2.5-pro", "claude-sonnet-4-5", "gemini-2.5-flash-lite"},
		},
		{
			name:          "antigravity_deduplicates_flash_lite_in_list",
			clients:       []string{ClientAntigravity},
			defaultModel:  "gemini-2.5-pro",
			allowedModels: []string{"gemini-2.5-pro", "gemini-2.5-flash-lite"},
			flashLite:     "gemini-2.5-flash-lite",
			wantList:      []string{"gemini-2.5-pro", "gemini-2.5-flash-lite"},
		},
		{
			name:         "antigravity_only_flash_lite_and_default",
			clients:      []string{ClientAntigravityACP},
			defaultModel: "gemini-2.5-pro",
			flashLite:    "gemini-2.5-flash-lite",
			wantList:     []string{"gemini-2.5-pro", "gemini-2.5-flash-lite"},
		},
		{
			name:      "antigravity_only_flash_lite",
			clients:   []string{ClientAntigravity},
			flashLite: "gemini-2.5-flash-lite",
			wantList:  []string{"gemini-2.5-flash-lite"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundle, err := Render(Request{
				AccessPointID: "eng-prod",
				BaseURL:       "https://aiplex.example.com",
				MDMTarget:     TargetFiles,
				OS:            OSMacOS,
				Clients:       tc.clients,
				DefaultModel:  tc.defaultModel,
				AllowedModels: tc.allowedModels,
				ModelTiers:    &ModelTiers{FlashLite: tc.flashLite},
			})
			if err != nil {
				t.Fatalf("Render error = %v", err)
			}
			for _, client := range tc.clients {
				art := findArtifact(t, bundle, "managed/"+client+"-admin-settings.json")
				var doc map[string]any
				if err := json.Unmarshal([]byte(art.Content), &doc); err != nil {
					t.Fatalf("unmarshal %s: %v", art.Path, err)
				}
				models, ok := doc["models"].(map[string]any)
				if !ok {
					t.Fatalf("%s missing models object: %s", art.Path, art.Content)
				}
				tiers, ok := models["tiers"].(map[string]any)
				if !ok || tiers["flashLite"] != tc.flashLite {
					t.Fatalf("%s models.tiers = %#v, want flashLite=%q", art.Path, models["tiers"], tc.flashLite)
				}
				rawList, ok := models["list"].([]any)
				if !ok || len(rawList) != len(tc.wantList) {
					t.Fatalf("%s models.list = %#v, want %v", art.Path, models["list"], tc.wantList)
				}
				for i, wantID := range tc.wantList {
					gotID := rawList[i].(map[string]any)["modelId"]
					if gotID != wantID {
						t.Fatalf("%s models.list[%d] = %v, want %q", art.Path, i, gotID, wantID)
					}
				}
			}
		})
	}

	for _, bad := range []string{" ", "gemini 2.5", "gemini\n2.5", "../bad", strings.Repeat("a", 257)} {
		if _, err := Render(Request{
			AccessPointID: "eng-prod",
			BaseURL:       "https://aiplex.example.com",
			MDMTarget:     TargetFiles,
			OS:            OSMacOS,
			Clients:       []string{ClientAntigravity},
			ModelTiers:    &ModelTiers{FlashLite: bad},
		}); err == nil {
			t.Fatalf("expected Render error for invalid model_tiers.flash_lite %q", bad)
		}
	}
}
