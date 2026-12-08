package bridge_test

import (
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
)

func TestInterrogate_BridgeThinkingAndEffortSmugglingRejected(t *testing.T) {
	badGenAI := map[string]string{
		"both_budget_and_level":           `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":256,"thinkingLevel":"HIGH"}}}`,
		"mixed_camel_and_snake_tc":        `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":256},"thinking_config":{"thinkingBudget":999999}}}`,
		"mixed_camel_and_snake_budget":    `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"LOW","thinking_budget":512}}}`,
		"mixed_camel_and_snake_level":     `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":256,"thinking_level":"HIGH"}}}`,
		"unicode_escaped_dup_budget":      `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":100,"\u0074hinkingBudget":999999}}}`,
		"unicode_escaped_dup_level":       `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"LOW","\u0074hinkingLevel":"HIGH"}}}`,
		"unicode_escaped_mixed_conflict":  `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"\u0074hinkingBudget":100,"\u0074hinkingLevel":"HIGH"}}}`,
		"case_trick_whitespace_level":     `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH "}}}`,
		"case_trick_lowercase_level":      `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"high"}}}`,
		"bogus_ultra_level":               `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingLevel":"ULTRA"}}}`,
		"negative_thinking_budget":        `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":-1}}}`,
		"float_thinking_budget":           `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":100.5}}}`,
		"huge_thinking_budget":            `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":4096,"thinkingConfig":{"thinkingBudget":9223372036854775808}}}`,
		"budget_exceeds_max_output":       `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":1000,"thinkingConfig":{"thinkingBudget":1001}}}`,
		"case_spelling_thinking_budget":   `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"ThinkingBudget":100}}}`,
	}
	for name, raw := range badGenAI {
		t.Run("genai_"+name, func(t *testing.T) {
			if _, _, err := bridge.TranslateRequest(bridge.GenAIToAnthropic, "claude-opus-4-6", false, []byte(raw)); err == nil {
				t.Fatalf("GenAIToAnthropic unexpectedly accepted %s", name)
			}
		})
	}

	badOpenAI := map[string]string{
		"unicode_dup_reasoning_effort":   `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"low","\u0072easoning_effort":"xhigh"}`,
		"reasoning_effort_whitespace":    `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"high "}`,
		"reasoning_effort_uppercase":     `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"HIGH"}`,
		"reasoning_effort_ultra":         `{"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"ultra"}`,
		"nested_reasoning_object":        `{"messages":[{"role":"user","content":"hi"}],"reasoning":{"effort":"high"}}`,
		"reasoning_object_plus_effort":   `{"messages":[{"role":"user","content":"hi"}],"reasoning":{"effort":"low"},"reasoning_effort":"xhigh"}`,
		"unicode_escaped_mixed_max_toks": `{"messages":[{"role":"user","content":"hi"}],"max_tokens":10,"\u006dax_completion_tokens":999999}`,
	}
	for name, raw := range badOpenAI {
		t.Run("openai_"+name, func(t *testing.T) {
			if _, _, err := bridge.TranslateRequest(bridge.OpenAIChatToAnthropic, "claude-opus-4-6", false, []byte(raw)); err == nil {
				t.Fatalf("OpenAIChatToAnthropic unexpectedly accepted %s", name)
			}
		})
	}
}
