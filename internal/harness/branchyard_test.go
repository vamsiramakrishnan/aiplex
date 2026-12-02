package harness

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestBranchyardGenAIBusinessAICodeTokenHelperAndTelemetry(t *testing.T) {
	home := isolate(t)

	// 1. Access point offering ONLY Business AI Code (with /v1beta or /v1 suffix) resolves base URL cleanly.
	baicOnly := &aiplex.AccessPointConnect{
		AccessPointID: "ge-ap",
		BaseURLs:      map[string]string{"businessaicode": "https://gateway.corp.example/ap/ge-ap/v1"},
		Models: []aiplex.ConnectModel{
			{Name: "gemini-2.5-pro", Protocols: []string{"google-genai", "google-businessaicode"}},
			{Name: "claude-partner", Protocols: []string{"google-businessaicode"}},
		},
	}
	frag, err := BranchyardFragment(baicOnly, Options{Home: home, TokenHelper: true, Telemetry: TelemetryAIPlex})
	if err != nil {
		t.Fatalf("BranchyardFragment failed: %v", err)
	}
	if strings.Contains(frag.Print, "[secrets]") {
		t.Fatalf("TokenHelper must omit [secrets]:\n%s", frag.Print)
	}
	// Deterministic backend order: genai before google-businessaicode; telemetry points to first backend (genai).
	genaiIdx := strings.Index(frag.Print, "[models.backends.aiplex-ge-ap-genai]")
	baicIdx := strings.Index(frag.Print, "[models.backends.aiplex-ge-ap-google-businessaicode]")
	if genaiIdx < 0 || baicIdx < 0 || genaiIdx > baicIdx {
		t.Fatalf("expected genai backend before google-businessaicode:\n%s", frag.Print)
	}
	for _, want := range []string{
		`url = "https://gateway.corp.example/ap/ge-ap"`,
		`auth = "token-proxy"`,
		`token_proxy = { access_point = "ge-ap" }`,
		"[models.telemetry]\nbackend = \"aiplex-ge-ap-genai\"\nprotocol = \"http/protobuf\"\n",
		"model = \"gemini-2.5-pro\"\nbackends = [\"aiplex-ge-ap-genai\"]",
		"model = \"claude-partner\"\nbackends = [\"aiplex-ge-ap-google-businessaicode\"]",
	} {
		if !strings.Contains(frag.Print, want) {
			t.Errorf("fragment missing %q:\n%s", want, frag.Print)
		}
	}
	if strings.Count(frag.Print, `model = "gemini-2.5-pro"`) != 1 {
		t.Errorf("expected deduplicated route preferring genai for dual-protocol model:\n%s", frag.Print)
	}
	if _, err := parseTOML(frag.Print); err != nil {
		t.Fatalf("generated fragment is invalid TOML: %v\n%s", err, frag.Print)
	}

	// 2. PlanBranchyard merge: switch from key="aiplex" to --token-helper + --with-telemetry aiplex, then verify idempotence.
	cfgPath := filepath.Join(home, "branchyard.toml")
	initialPlan, err := PlanBranchyard(baicOnly, Options{Home: home, Cwd: home, Scope: "project", File: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, home, initialPlan)

	upgradePlan, err := PlanBranchyard(baicOnly, Options{Home: home, Cwd: home, Scope: "project", File: cfgPath, TokenHelper: true, Telemetry: TelemetryAIPlex})
	if err != nil {
		t.Fatalf("upgrade to token-helper + telemetry failed: %v", err)
	}
	diff := upgradePlan.Changes[0].Diff()
	if strings.Contains(diff, "[redacted]") {
		t.Errorf("diff unexpectedly redacted non-secret token-proxy fields:\n%s", diff)
	}
	apply(t, home, upgradePlan)

	reRun, err := PlanBranchyard(baicOnly, Options{Home: home, Cwd: home, Scope: "project", File: cfgPath, TokenHelper: true, Telemetry: TelemetryAIPlex})
	if err != nil {
		t.Fatalf("idempotence re-run failed: %v", err)
	}
	if reRun.Changes[0].Changed() {
		t.Errorf("expected second run to be a no-op, got diff:\n%s", reRun.Changes[0].Diff())
	}
}

func TestClaudeConfigDirAndTelemetryProtocolOverride(t *testing.T) {
	home := isolate(t)
	customClaudeDir := filepath.Join(t.TempDir(), "custom-claude")
	t.Setenv("CLAUDE_CONFIG_DIR", customClaudeDir)

	p, err := PlanClaudeCode(connectFixture(), Options{
		Home:              home,
		Telemetry:         "http://localhost:4318",
		TelemetryProtocol: "grpc",
	})
	if err != nil {
		t.Fatalf("PlanClaudeCode with CLAUDE_CONFIG_DIR and TelemetryProtocol=grpc failed: %v", err)
	}
	if len(p.Changes) != 2 {
		t.Fatalf("expected 2 changes, got %d", len(p.Changes))
	}
	if p.Changes[0].Path != filepath.Join(customClaudeDir, "settings.json") {
		t.Errorf("settings path = %q, want under CLAUDE_CONFIG_DIR", p.Changes[0].Path)
	}
	if p.Changes[1].Path != filepath.Join(customClaudeDir, ".claude.json") {
		t.Errorf("mcp path = %q, want under CLAUDE_CONFIG_DIR", p.Changes[1].Path)
	}
	if !strings.Contains(string(p.Changes[0].After), `"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"`) {
		t.Errorf("expected TelemetryProtocol override grpc in settings.json:\n%s", string(p.Changes[0].After))
	}

	// Relative CLAUDE_CONFIG_DIR is refused.
	t.Setenv("CLAUDE_CONFIG_DIR", "relative/dir")
	if _, err := PlanClaudeCode(connectFixture(), Options{Home: home}); err == nil {
		t.Error("expected relative CLAUDE_CONFIG_DIR to be refused")
	}
}
