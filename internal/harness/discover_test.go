package harness

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverMatchesWriterScopesAndOverrides(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	onPath := func(command string) bool { return command == "codex" }
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude-alt"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex-alt"))
	t.Setenv("BRANCHYARD_USER_CONFIG", filepath.Join(home, "by-alt.toml"))
	for _, rel := range []string{"claude-alt/.claude.json", "codex-alt/config.toml", ".gemini/settings.json", ".gemini/config/mcp_config.json", "by-alt.toml"} {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("invalid content is never parsed by discovery"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, scope := range []string{"user", "project", ""} {
		found, err := Discover(home, cwd, scope, onPath)
		if err != nil {
			t.Fatal(err)
		}
		count := len(WritableTargets())
		if scope == "project" {
			count--
		}
		if len(found) != count {
			t.Fatalf("%s: %+v", scope, found)
		}
		for _, c := range found {
			wantScope := scope
			if wantScope == "" {
				wantScope = "user"
				if c.ID == "branchyard" {
					wantScope = "project"
				}
			}
			if c.Scope != wantScope || c.ConfigFound != (wantScope == "user") || c.Command == "" || c.OnPath != (c.ID == "codex") {
				t.Errorf("scope %q: %+v", scope, c)
			}
		}
	}
	if err := os.Mkdir(filepath.Join(cwd, BranchyardFile), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Discover(home, cwd, "project", onPath); err == nil {
		t.Error("malformed destination should block automatic selection")
	}
}

func TestVerifyFilesChecksUnchangedAndMissingDestinations(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.toml")
	data := []byte("setting=true")
	plan := []Change{{Path: p, Existed: true, Before: data, After: data}}
	if err := VerifyFiles(plan); err == nil {
		t.Error("missing file verified")
	}
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyFiles(plan); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("setting=false"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyFiles(plan); err == nil {
		t.Error("file modified during apply was verified")
	}
}
