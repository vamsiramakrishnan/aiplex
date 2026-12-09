package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func skillsOnlyConnectFixture() *aiplex.AccessPointConnect {
	return &aiplex.AccessPointConnect{
		AccessPointID: "skills-only",
		BaseURLs:      map[string]string{},
		Models:        []aiplex.ConnectModel{},
		MCPURL:        "https://gateway.example/ap/skills-only/mcp",
		SkillsURL:     "https://gateway.example/ap/skills-only/skills",
	}
}

func TestSEP2640SkillsOnlyAPClaudeCodeAndUndo(t *testing.T) {
	home := isolate(t)
	cwd := t.TempDir()

	// User scope: writes ~/.claude.json MCP server without touching ~/.claude/settings.json.
	p, err := PlanClaudeCode(skillsOnlyConnectFixture(), Options{Home: home, Cwd: cwd})
	if err != nil {
		t.Fatalf("PlanClaudeCode skills-only failed: %v", err)
	}
	if len(p.Changes) != 1 || p.Changes[0].Path != filepath.Join(home, ".claude.json") {
		t.Fatalf("expected only ~/.claude.json changed, got %+v", p.Changes)
	}
	apply(t, home, p)
	if _, err := os.Stat(filepath.Join(home, ".claude", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("settings.json should not be created for skills-only AP without telemetry")
	}
	got := read(t, filepath.Join(home, ".claude.json"))
	for _, want := range []string{`"aiplex-skills-only"`, `"https://gateway.example/ap/skills-only/mcp"`, `"Bearer ${AIPLEX_TOKEN}"`} {
		if !strings.Contains(got, want) {
			t.Errorf("~/.claude.json missing %s:\n%s", want, got)
		}
	}
	notes := strings.Join(p.Notes, "\n")
	if !strings.Contains(notes, "SEP-2640") || !strings.Contains(notes, "https://gateway.example/ap/skills-only/skills") {
		t.Errorf("expected SEP-2640 skills note, got %v", p.Notes)
	}
	if rem := strings.Join(p.Remaining, "\n"); strings.Contains(rem, "ANTHROPIC_AUTH_TOKEN") || !strings.Contains(rem, "AIPLEX_TOKEN") {
		t.Errorf("unexpected remaining steps for skills-only Claude Code: %v", p.Remaining)
	}

	// Idempotent second run.
	p2, err := PlanClaudeCode(skillsOnlyConnectFixture(), Options{Home: home, Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	if p2.Changes[0].Changed() {
		t.Errorf("second run not idempotent:\n%s", p2.Changes[0].Diff())
	}

	// Refuses --model and --token-helper when there is no Anthropic model endpoint.
	if _, err := PlanClaudeCode(skillsOnlyConnectFixture(), Options{Home: home, Model: "claude-sonnet"}); err == nil {
		t.Error("expected --model refused on skills-only AP")
	}
	if _, err := PlanClaudeCode(skillsOnlyConnectFixture(), Options{Home: home, TokenHelper: true}); err == nil {
		t.Error("expected --token-helper refused on skills-only AP")
	}

	// Negative control: empty AP with neither Anthropic endpoint nor MCPURL still refuses.
	emptyAP := &aiplex.AccessPointConnect{AccessPointID: "empty", BaseURLs: map[string]string{}}
	if _, err := PlanClaudeCode(emptyAP, Options{Home: home}); err == nil {
		t.Error("empty AP must still be refused")
	}
	assertNoToken(t, home)
}

func TestSEP2640SkillsOnlyAPCodexPreservesExistingModels(t *testing.T) {
	home := isolate(t)
	cfg := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "# keep my model\nmodel = \"gpt-5\"\nmodel_provider = \"openai\"\n"
	if err := os.WriteFile(cfg, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}

	p, err := PlanCodex(skillsOnlyConnectFixture(), Options{Home: home})
	if err != nil {
		t.Fatalf("PlanCodex skills-only failed: %v", err)
	}
	apply(t, home, p)
	got := read(t, cfg)
	for _, want := range []string{
		`model = "gpt-5"`,
		`model_provider = "openai"`,
		`[mcp_servers.aiplex-skills-only]`,
		`url = "https://gateway.example/ap/skills-only/mcp"`,
		`bearer_token_env_var = "AIPLEX_TOKEN"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("codex config.toml missing %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, "aiplex disabled") || strings.Contains(got, "[model_providers.aiplex]") {
		t.Errorf("skills-only Codex plan must not touch user model/provider:\n%s", got)
	}

	// Idempotent second run.
	p2, err := PlanCodex(skillsOnlyConnectFixture(), Options{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	if p2.Changes[0].Changed() {
		t.Errorf("second Codex run not idempotent:\n%s", p2.Changes[0].Diff())
	}

	// Undo restores original byte-for-byte.
	d, m, err := LatestBackup(BackupRoot(home), "codex")
	if err != nil {
		t.Fatal(err)
	}
	ch, err := PlanUndo(d, m)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyUndo(d, m, ch); err != nil {
		t.Fatal(err)
	}
	if read(t, cfg) != orig {
		t.Errorf("undo did not restore original config.toml:\n%s", read(t, cfg))
	}

	// Refuses --model and --token-helper when there is no OpenAI model endpoint.
	if _, err := PlanCodex(skillsOnlyConnectFixture(), Options{Home: home, Model: "gpt-5"}); err == nil {
		t.Error("expected --model refused on skills-only Codex AP")
	}
	if _, err := PlanCodex(skillsOnlyConnectFixture(), Options{Home: home, TokenHelper: true}); err == nil {
		t.Error("expected --token-helper refused on skills-only Codex AP")
	}
	assertNoToken(t, home)
}

func TestSEP2640SkillsOnlyAPGeminiAntigravityAndBranchyard(t *testing.T) {
	home := isolate(t)
	ap := skillsOnlyConnectFixture()

	// Gemini CLI writes mcpServers entry and notes SEP-2640 skills without setting model.
	gp, err := PlanGeminiCLI(ap, Options{Home: home})
	if err != nil {
		t.Fatalf("PlanGeminiCLI skills-only failed: %v", err)
	}
	apply(t, home, gp)
	gs := read(t, filepath.Join(home, ".gemini", "settings.json"))
	if !strings.Contains(gs, `"httpUrl": "https://gateway.example/ap/skills-only/mcp"`) || strings.Contains(gs, `"selectedType"`) {
		t.Errorf("unexpected gemini settings for skills-only AP:\n%s", gs)
	}
	if !strings.Contains(strings.Join(gp.Notes, "\n"), "SEP-2640") {
		t.Errorf("gemini notes missing SEP-2640: %v", gp.Notes)
	}

	// Antigravity writes stdio aiplex mcp serve and documents MCP/SEP-2640 manual step.
	agp, err := PlanAntigravity(ap, Options{Home: home})
	if err != nil {
		t.Fatalf("PlanAntigravity skills-only failed: %v", err)
	}
	if !strings.Contains(strings.Join(agp.Notes, "\n"), "SEP-2640") || !strings.Contains(strings.Join(agp.Remaining, "\n"), ap.MCPURL) {
		t.Errorf("antigravity skills-only plan missing MCP/SEP-2640 guidance: notes=%v remaining=%v", agp.Notes, agp.Remaining)
	}

	// Branchyard writes [models.backends.aiplex-skills-only-skills] + [skills] with no routes and is idempotent.
	cfgPath := filepath.Join(home, "branchyard.toml")
	bp, err := PlanBranchyard(ap, Options{Home: home, Cwd: home, Scope: "project", File: cfgPath, TokenHelper: true})
	if err != nil {
		t.Fatalf("PlanBranchyard skills-only failed: %v", err)
	}
	apply(t, home, bp)
	byGot := read(t, cfgPath)
	if _, err := parseTOML(byGot); err != nil {
		t.Fatalf("skills-only branchyard.toml invalid TOML: %v\n%s", err, byGot)
	}
	for _, want := range []string{
		`[models.backends.aiplex-skills-only-skills]`,
		`url = "https://gateway.example/ap/skills-only"`,
		`auth = "token-proxy"`,
		`control_plane = "aiplex"`,
		"[skills]\nbackend = \"aiplex-skills-only-skills\"",
	} {
		if !strings.Contains(byGot, want) {
			t.Errorf("skills-only branchyard.toml missing %q:\n%s", want, byGot)
		}
	}
	if strings.Contains(byGot, "[[models.routes]]") {
		t.Errorf("skills-only branchyard.toml must not write model routes:\n%s", byGot)
	}
	bp2, err := PlanBranchyard(ap, Options{Home: home, Cwd: home, Scope: "project", File: cfgPath, TokenHelper: true})
	if err != nil {
		t.Fatal(err)
	}
	if bp2.Changes[0].Changed() {
		t.Errorf("skills-only Branchyard plan not idempotent:\n%s", bp2.Changes[0].Diff())
	}
	assertNoToken(t, home)
}
