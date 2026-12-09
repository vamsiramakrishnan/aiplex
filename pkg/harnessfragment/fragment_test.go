package harnessfragment

import (
	"os/exec"
	"strings"
	"testing"
)

func TestClaudeCodeSettingsKeyOrderAndHelper(t *testing.T) {
	got := string(ClaudeCodeSettings("https://gw.example/ap/x", "m", "/bin/aiplex auth print-token"))
	want := "{\n  \"env\": {\n    \"ANTHROPIC_BASE_URL\": \"https://gw.example/ap/x\",\n    \"ANTHROPIC_MODEL\": \"m\"\n  },\n  \"apiKeyHelper\": \"/bin/aiplex auth print-token\"\n}\n"
	if got != want {
		t.Fatalf("got %q", got)
	}
	bare := string(ClaudeCodeSettings("https://gw.example", "", ""))
	if strings.Contains(bare, "ANTHROPIC_MODEL") || strings.Contains(bare, "apiKeyHelper") {
		t.Fatal("empty model or helper must be omitted")
	}
}

func TestGeminiCLISettings(t *testing.T) {
	got := string(GeminiCLISettings("g"))
	for _, want := range []string{`"selectedType": "gemini-api-key"`, `"name": "g"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s:\n%s", want, got)
		}
	}
	root := Obj("model", "not an object")
	if err := SetGeminiCLIModel(root, "g"); err == nil {
		t.Fatal("a non-object model key must be refused, not replaced")
	}
}

func TestShellCommandQuoting(t *testing.T) {
	if got := ShellCommand([]string{"/bin/a", "x y", "it's", "$HOME"}); got != `/bin/a 'x y' 'it'\''s' '$HOME'` {
		t.Fatalf("got %s", got)
	}
}

func TestExportLinePreservesLiteralValues(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("POSIX shell required")
	}
	for _, value := range []string{"", "/Library/Application Support/GeminiCli/settings.json", "https://example.invalid/ap/team", "$(printf injected); $AIPLEX_OTHER", "it's quoted\nand multiline"} {
		cmd := exec.Command("sh", "-c", ExportLine("AIPLEX_LITERAL", value)+"\nprintf '%s' \"$AIPLEX_LITERAL\"")
		got, err := cmd.CombinedOutput()
		if err != nil || string(got) != value {
			t.Errorf("literal export %q became %q: %v", value, got, err)
		}
	}
	cmd := exec.Command("sh", "-c", ExportLine("AIPLEX_SOURCE", "fixture with spaces")+"\n"+CopyLine("AIPLEX_COPY", "AIPLEX_SOURCE")+"\nprintf '%s' \"$AIPLEX_COPY\"")
	if got, err := cmd.CombinedOutput(); err != nil || string(got) != "fixture with spaces" {
		t.Fatalf("variable copy became literal syntax: %q %v", got, err)
	}
}
