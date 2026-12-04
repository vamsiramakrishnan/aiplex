package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMDMExportPreservesActivationStepsAndRoutingBoundary(t *testing.T) {
	outDir := t.TempDir()
	var output bytes.Buffer
	cmd := mdmExportCmd()
	cmd.SetOut(&output)
	cmd.SetArgs([]string{
		"--target", "files", "--os", "linux", "--access-point", "eng",
		"--base-url", "https://ai.example.com", "--context-name", "prod",
		"--clients", "gemini-cli,antigravity-acp", "--token-proxy=false", "--out-dir", outDir,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Required activation and verification", "not an IAP credential", "connecting MCP does not prove model routing", "aiplex-gemini"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("MDM terminal output hides required step/boundary %q", want)
		}
	}
	readme, err := os.ReadFile(filepath.Join(outDir, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(readme), "per-user") || !strings.Contains(string(readme), "IAP") {
		t.Fatal("exported bundle loses the activation/identity instructions")
	}
	acp, err := os.ReadFile(filepath.Join(outDir, "managed", "antigravity-acp-admin-settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(acp), "https://ai.example.com/ap/eng") || strings.Contains(string(acp), "127.0.0.1") {
		t.Fatal("ACP export points to a daemon that was not requested")
	}
	launcher, err := os.ReadFile(filepath.Join(outDir, "launchers", "aiplex-gemini.sh"))
	if err != nil || !strings.Contains(string(launcher), "GOOGLE_GEMINI_BASE_URL=https://ai.example.com/ap/eng") {
		t.Fatalf("Gemini export missing model URL launcher: %v", err)
	}
}
