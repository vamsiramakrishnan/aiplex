package mdm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestVendorEnrollmentPaths(t *testing.T) {
	for _, tc := range []struct {
		system, claude, gemini, requirements, defaults string
	}{
		{OSWindows, `C:\Program Files\ClaudeCode\managed-settings.json`, `C:\ProgramData\gemini-cli\settings.json`, `C:\ProgramData\OpenAI\Codex\requirements.toml`, "~/.codex/managed_config.toml"},
		{OSMacOS, "/Library/Application Support/ClaudeCode/managed-settings.json", "/Library/Application Support/GeminiCli/settings.json", "/etc/codex/requirements.toml", "/etc/codex/managed_config.toml"},
		{OSLinux, "/etc/claude-code/managed-settings.json", "/etc/gemini-cli/settings.json", "/etc/codex/requirements.toml", "/etc/codex/managed_config.toml"},
	} {
		t.Run(tc.system, func(t *testing.T) {
			req := Request{AccessPointID: "eng.prod", BaseURL: "https://example.test", MDMTarget: TargetFiles, OS: tc.system, Clients: []string{ClientClaudeCode, ClientCodex, ClientGeminiCLI},
				Guardrails: Guardrails{DisableBypassPermissions: true, ManagedMCPServersOnly: true}}
			b, err := Render(req)
			if err != nil {
				t.Fatal(err)
			}
			rendered := make(map[string]string)
			for _, a := range b.Artifacts {
				rendered[a.TargetPath] = a.Content
			}
			enrolled := make(map[string]bool)
			for _, f := range enrollmentFor(req, b.Artifacts).Files {
				enrolled[f.Path] = true
			}
			mcp := strings.TrimSuffix(tc.claude, "managed-settings.json") + "managed-mcp.json"
			for _, path := range []string{tc.claude, tc.gemini, tc.requirements, mcp} {
				if !enrolled[path] {
					t.Errorf("missing approved system path %s", path)
				}
			}
			if rendered[tc.defaults] == "" || enrolled[tc.defaults] != (tc.system != OSWindows) {
				t.Errorf("incorrect Codex managed defaults deployment for %s", tc.defaults)
			}
			var cfg struct {
				Permissions struct {
					Bypass string `json:"disableBypassPermissionsMode"`
				} `json:"permissions"`
				Managed map[string]any `json:"managedMcpServers"`
			}
			if err := json.Unmarshal([]byte(rendered[tc.claude]), &cfg); err != nil || cfg.Permissions.Bypass != "disable" || len(cfg.Managed) > 0 {
				t.Errorf("bad exclusive Claude config: %s", rendered[tc.claude])
			}
			if !strings.Contains(rendered[mcp], "https://example.test/ap/eng.prod/mcp") {
				t.Fatal("missing exclusive managed MCP server")
			}
			if tc.system == OSWindows && !strings.Contains(rendered[`C:\ProgramData\aiplex\bin\aiplex-gemini.ps1`], "GetFolderPath('CommonApplicationData')") {
				t.Error("Windows launcher must use the machine's known-folder path")
			}
		})
	}
}

func TestAdditiveClaudeMCPUsesOAuthCompatibleLiteral(t *testing.T) {
	req := Request{AccessPointID: "a.b", BaseURL: "https://example.test"}
	cfg := buildClaudeManaged(req, req.BaseURL+"/ap/a.b", "")
	data, _ := json.Marshal(cfg["managedMcpServers"])
	if string(data) != `{"aiplex":{"type":"http","url":"https://example.test/ap/a.b/mcp"}}` {
		t.Fatalf("invalid additive MCP definition: %s", data)
	}
	if _, ok := cfg["mcpServers"]; ok {
		t.Fatal("mcpServers is not a Claude managed settings key")
	}
	if _, ok := buildClaudeManaged(req, "http://localhost:8080/ap/a.b", "")["managedMcpServers"]; ok {
		t.Fatal("Claude rejects additive HTTP servers")
	}
}

func TestMacCodexAliasAndLegacyTransition(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix symlink behavior")
	}
	root := t.TempDir()
	mkdir := func(s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, s), 0755); err != nil {
			t.Fatal(err)
		}
	}
	mkdir("/private/etc")
	mkdir("/Library/Application Support/Codex")
	etc := filepath.Join(root, "etc")
	if err := os.Symlink("private/etc", etc); err != nil {
		t.Fatal(err)
	}
	old := Enrollment{Version: "v1", OS: OSMacOS, Files: []ManagedFile{{Path: "/Library/Application Support/Codex/requirements.toml", Content: "old"}}}
	prior := filepath.Join(root, old.Files[0].Path)
	if err := os.WriteFile(prior, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	now := Enrollment{Version: "v1", OS: OSMacOS, Files: []ManagedFile{{Path: "/etc/codex/requirements.toml", Content: "new"}}}
	if _, err := reconcile(t.Context(), old, nil, true, OSMacOS, root); err == nil {
		t.Fatal("accepted obsolete destination in new deployment")
	}
	if _, err := reconcile(t.Context(), now, &old, true, OSMacOS, root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(prior); !os.IsNotExist(err) {
		t.Fatal("retired file was not removed")
	}
	got, err := os.ReadFile(filepath.Join(root, "private/etc/codex/requirements.toml"))
	if err != nil || string(got) != "new" {
		t.Fatalf("wrong canonical location: %s %v", got, err)
	}
	if err := os.Remove(etc); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", etc); err != nil {
		t.Fatal(err)
	}
	if _, err := reconcile(t.Context(), now, nil, false, OSMacOS, root); err == nil {
		t.Fatal("accepted unsafe /etc alias")
	}
}
