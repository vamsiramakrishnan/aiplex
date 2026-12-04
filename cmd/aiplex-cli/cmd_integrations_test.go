package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMDMExportOfflineWritesZeroSecretBundle(t *testing.T) {
	outDir := t.TempDir()
	cmd := mdmExportCmd()
	cmd.SetArgs([]string{
		"--target", "jamf",
		"--os", "macos",
		"--access-point", "eng",
		"--base-url", "https://ai.example.com",
		"--clients", "claude-code,codex",
		"--out-dir", outDir,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("mdm export failed: %v", err)
	}
	entries, err := os.ReadDir(outDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected files in %s, err=%v", outDir, err)
	}
}

func TestEnvoyLiteRenderOfflineWritesManifests(t *testing.T) {
	outDir := t.TempDir()
	cmd := envoyliteRenderCmd()
	cmd.SetArgs([]string{
		"--mode", "docker-compose",
		"--upstream", "http://aiplex-api:8081",
		"--iap",
		"--iap-audience", "/projects/123/global/backendServices/456",
		"--out-dir", outDir,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("envoylite render failed: %v", err)
	}
	envoyPath := filepath.Join(outDir, "envoy.yaml")
	raw, err := os.ReadFile(envoyPath)
	if err != nil {
		t.Fatalf("missing envoy.yaml: %v", err)
	}
	if !strings.Contains(string(raw), "https://cloud.google.com/iap") {
		t.Fatalf("envoy.yaml missing IAP issuer")
	}
}

func TestEnvoyLiteEnforcedInspectionFlags(t *testing.T) {
	outDir := t.TempDir()
	cmd := envoyliteRenderCmd()
	cmd.SetArgs([]string{
		"--authz-mode", "aiplex-api", "--upstream", "https://api.example.com",
		"--require-access-point", "--access-point", "engineering",
		"--ext-proc-upstream", "https://inspector.example.com:8443",
		"--ext-proc-timeout-ms", "1500", "--ext-proc-response-mode", "passthrough_uninspected",
		"--out-dir", outDir,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(outDir, "envoy.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"envoy.filters.http.ext_proc", "message_timeout: 1.500s", "response_body_mode: NONE", "uri: \"https://api.example.com\"", "status: 403"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("rendered config missing %q", want)
		}
	}
	if strings.Contains(string(raw), "max_request_bytes: 65536") {
		t.Fatal("unified API authorization must not buffer prompts")
	}
}

func TestEnvoyLiteRejectsInspectionFlagsWithoutProcessor(t *testing.T) {
	cmd := envoyliteRenderCmd()
	cmd.SetArgs([]string{"--ext-proc-response-mode", "buffer"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("inspection options must not silently render no inspection")
	}
}
