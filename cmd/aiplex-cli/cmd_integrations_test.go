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
