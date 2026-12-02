package harness

import (
	"strings"
	"testing"
)

func TestRepro_Redact_LeaksPlaintextFallbackSecretInBashParameterExpansion(t *testing.T) {
	before := []byte(`{
  "mcpServers": {
    "existing": {
      "type": "http",
      "url": "https://mcp.example.com",
      "headers": {
        "Authorization": "Bearer ${AIPLEX_TOKEN:-sk-ant-api03-SUPER_SECRET_FALLBACK_KEY_123456}"
      }
    }
  }
}`)
	after := []byte(`{
  "mcpServers": {
    "existing": {
      "type": "http",
      "url": "https://mcp.example.com",
      "headers": {
        "Authorization": "Bearer ${AIPLEX_TOKEN:-sk-ant-api03-SUPER_SECRET_FALLBACK_KEY_123456}"
      }
    },
    "aiplex-ide": {
      "type": "http",
      "url": "https://aiplex.example.com/ap/ide/mcp",
      "headers": {
        "Authorization": "Bearer ${AIPLEX_TOKEN}"
      }
    },
    "empty-fallback": {
      "type": "http",
      "url": "https://aiplex.example.com/ap/empty/mcp",
      "apiKey": "${CUSTOM_VAR:-plain-api-key-fallback}",
      "headers": {
        "Authorization": "Bearer ${AIPLEX_TOKEN:-}",
        "X-Api-Key": "${AIPLEX_KEY:-}",
        "X-Leak-Key": "${AIPLEX_KEY:-plain-fallback-secret-xyz}"
      }
    }
  }
}`)
	path := "/home/dev/.mcp.json"
	diff := (Change{Path: path, Before: before, After: after, Existed: true}).Diff()
	redactedAfter, ok := Redact(path, after)
	if !ok ||
		strings.Contains(diff, "SUPER_SECRET_FALLBACK_KEY_123456") ||
		strings.Contains(redactedAfter, "SUPER_SECRET_FALLBACK_KEY_123456") ||
		strings.Contains(diff, "plain-api-key-fallback") ||
		strings.Contains(redactedAfter, "plain-api-key-fallback") ||
		strings.Contains(diff, "plain-fallback-secret-xyz") ||
		strings.Contains(redactedAfter, "plain-fallback-secret-xyz") {
		t.Fatalf("Change.Diff() / Redact leaked plaintext fallback secret inside ${VAR:-SECRET}:\ndiff:\n%s\nredacted:\n%s", diff, redactedAfter)
	}
	for _, keep := range []string{"Bearer ${AIPLEX_TOKEN}", "Bearer ${AIPLEX_TOKEN:-}", "${AIPLEX_KEY:-}"} {
		if !strings.Contains(redactedAfter, keep) {
			t.Fatalf("Redact unexpectedly stripped safe env reference %q:\n%s", keep, redactedAfter)
		}
	}
}
