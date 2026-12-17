package harness

import (
	"strings"
	"testing"
)

func TestTokenStepUsesActualAccessPointID(t *testing.T) {
	home := isolate(t)
	c := connectFixture()
	c.AccessPointID = "eng-team"
	opts := Options{Home: home, Cwd: t.TempDir()}

	for _, tc := range []struct {
		name string
		fn   func() (*Plan, error)
	}{
		{"claude-code", func() (*Plan, error) { return PlanClaudeCode(c, opts) }},
		{"gemini-cli", func() (*Plan, error) { return PlanGeminiCLI(c, opts) }},
		{"codex", func() (*Plan, error) { return PlanCodex(c, opts) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := tc.fn()
			if err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(p.Remaining, "\n")
			if strings.Contains(joined, "<access-point>") {
				t.Errorf("%s remaining steps still contain literal <access-point>:\n%s", tc.name, joined)
			}
			if !strings.Contains(joined, "aiplex connect eng-team") {
				t.Errorf("%s remaining steps missing real access point id:\n%s", tc.name, joined)
			}
		})
	}
}

func TestAntigravityWriteReportsMCPOnlyBeforeAnyDiff(t *testing.T) {
	p, err := PlanAntigravity(connectFixture(), Options{Home: isolate(t)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Preamble, "\n"), "does not change Antigravity model routing, Google sign-in, or network enforcement") {
		t.Fatal("MCP-only scope is not visible before confirming the write")
	}
	remaining := strings.Join(p.Remaining, "\n")
	for _, want := range []string{"replaces normal Google sign-in", "aiplex doctor --voice", "does not supply an IAP credential", "MCP entry", "managed AIPlex usage"} {
		if !strings.Contains(remaining, want) {
			t.Errorf("missing follow-up %q", want)
		}
	}
	for _, change := range p.Changes {
		if strings.Contains(string(change.After), "gateway") || strings.Contains(string(change.After), "modelProvider") {
			t.Fatal("MCP writer changed model authentication")
		}
	}
}

func TestGeminiWriteReportsPendingModelEnvironment(t *testing.T) {
	p, err := PlanGeminiCLI(connectFixture(), Options{Home: isolate(t)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Preamble, "\n"), "routing remains pending") {
		t.Fatal("written settings presented as complete model routing")
	}
	remaining := strings.Join(p.Remaining, "\n")
	for _, want := range []string{"GOOGLE_GEMINI_BASE_URL", "managed AIPlex usage", "MCP connectivity"} {
		if !strings.Contains(remaining, want) {
			t.Errorf("missing routing/verification step %q", want)
		}
	}
}
