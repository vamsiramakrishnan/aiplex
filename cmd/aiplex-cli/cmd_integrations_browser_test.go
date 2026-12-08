package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMDMExportBrowserPolicyFlags(t *testing.T) {
	outDir := t.TempDir()
	extID := strings.Repeat("b", 32)
	cmd := mdmExportCmd()
	cmd.SetArgs([]string{
		"--target", "files",
		"--os", "linux",
		"--access-point", "eng",
		"--base-url", "https://ai.example.com",
		"--clients", "antigravity-web",
		"--allowed-workspace-domains", "corp.example.com,eng.example.com",
		"--proxy-pac-url", "https://pac.corp.example.com/swp.pac",
		"--block-unmanaged-antigravity-web",
		"--extension-id", extID,
		"--extension-update-url", "https://ext.corp.example.com/updates.xml",
		"--egress-callout-url", "https://callout.example.com/api/v1/egress",
		"--managed-origins", "https://antigravity.google,https://callout.example.com",
		"--out-dir", outDir,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mdm export with browser policy failed: %v", err)
	}

	chromeRaw, err := os.ReadFile(filepath.Join(outDir, "managed", "chrome-enterprise-policy.json"))
	if err != nil {
		t.Fatalf("missing chrome policy: %v", err)
	}
	chrome := string(chromeRaw)
	for _, want := range []string{
		`"AllowedDomainsForApps": "corp.example.com,eng.example.com"`,
		`"ProxyPacUrl": "https://pac.corp.example.com/swp.pac"`,
		`"BrowserGuestModeEnabled": false`,
		`"IncognitoModeAvailability": 1`,
		extID,
		`"https://ext.corp.example.com/updates.xml"`,
		`"https://callout.example.com/api/v1/egress"`,
		`"https://antigravity.google"`,
	} {
		if !strings.Contains(chrome, want) {
			t.Errorf("chrome policy missing %s:\n%s", want, chrome)
		}
	}
	if _, err := os.Stat(filepath.Join(outDir, "managed", "edge-enterprise-policy.json")); err != nil {
		t.Fatalf("missing edge policy: %v", err)
	}
}

func TestMDMExportChromeAndEdgeClientsOnly(t *testing.T) {
	outDir := t.TempDir()
	cmd := mdmExportCmd()
	cmd.SetArgs([]string{
		"--target", "files",
		"--os", "windows",
		"--access-point", "eng",
		"--base-url", "https://ai.example.com",
		"--clients", "chrome-enterprise",
		"--allowed-workspace-domains", "corp.example.com",
		"--out-dir", outDir,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mdm export chrome-enterprise failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "managed", "chrome-enterprise-policy.reg")); err != nil {
		t.Fatalf("missing chrome reg policy: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "managed", "edge-enterprise-policy.reg")); !os.IsNotExist(err) {
		t.Fatalf("expected no edge reg policy when only chrome-enterprise requested, got err=%v", err)
	}
}

func TestEnvoyLiteRenderBrowserOriginsAndEgressCallout(t *testing.T) {
	outDir := t.TempDir()
	cmd := envoyliteRenderCmd()
	cmd.SetArgs([]string{
		"--mode", "standalone",
		"--upstream", "https://aiplex-api.internal:8443",
		"--require-access-point",
		"--allow-egress-callout",
		"--browser-origins", "https://antigravity.google,http://localhost:3000",
		"--out-dir", outDir,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("envoylite render failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(outDir, "envoy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(raw)
	for _, want := range []string{"/api/v1/egress/", "https://antigravity.google", "http://localhost:3000", "envoy.filters.http.cors"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("envoy.yaml missing %q", want)
		}
	}

	// Reject allow-egress-callout in envoy-gateway mode.
	bad := envoyliteRenderCmd()
	bad.SetArgs([]string{
		"--mode", "envoy-gateway",
		"--upstream", "https://aiplex-api.internal:8443",
		"--require-access-point",
		"--allow-egress-callout",
	})
	if err := bad.Execute(); err == nil {
		t.Fatal("expected envoy-gateway with --allow-egress-callout to fail")
	}
}
