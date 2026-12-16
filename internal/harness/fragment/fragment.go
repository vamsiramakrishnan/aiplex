// Package fragment re-exports pkg/harnessfragment for existing internal/ and
// cmd/ callers. New code should import pkg/harnessfragment directly.
package fragment

import "github.com/vamsiramakrishnan/aiplex/pkg/harnessfragment"

// Environment variable names that Gemini CLI reads.
const (
	GeminiBaseURLEnv   = harnessfragment.GeminiBaseURLEnv
	GeminiKeyEnv       = harnessfragment.GeminiKeyEnv
	ClaudeCodeTokenEnv = harnessfragment.ClaudeCodeTokenEnv
)

const AntigravityGatewayVoiceWarning = harnessfragment.AntigravityGatewayVoiceWarning

// SetClaudeCodeEnv writes the model-routing keys Claude Code reads from "env".
func SetClaudeCodeEnv(env *Object, baseURL, model string) {
	harnessfragment.SetClaudeCodeEnv(env, baseURL, model)
}

// SetClaudeCodeHelper writes Claude Code's credential helper setting.
func SetClaudeCodeHelper(root *Object, command string) {
	harnessfragment.SetClaudeCodeHelper(root, command)
}

// ClaudeCodeSettings renders the Claude Code settings.json fragment.
func ClaudeCodeSettings(baseURL, model, helper string) []byte {
	return harnessfragment.ClaudeCodeSettings(baseURL, model, helper)
}

// SetGeminiCLIModel writes the Gemini CLI API-key auth and model settings.
func SetGeminiCLIModel(root *Object, model string) error {
	return harnessfragment.SetGeminiCLIModel(root, model)
}

// GeminiCLISettings renders the Gemini CLI settings.json fragment.
func GeminiCLISettings(model string) []byte {
	return harnessfragment.GeminiCLISettings(model)
}

// ShellCommand joins argv into one command line quoted for a POSIX shell.
func ShellCommand(argv []string) string {
	return harnessfragment.ShellCommand(argv)
}

// ExportLine renders a POSIX shell export of a literal value.
func ExportLine(name, value string) string {
	return harnessfragment.ExportLine(name, value)
}

// CopyLine renders a POSIX shell export copying from one variable to another.
func CopyLine(name, from string) string {
	return harnessfragment.CopyLine(name, from)
}
