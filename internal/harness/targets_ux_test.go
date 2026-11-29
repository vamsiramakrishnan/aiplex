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
