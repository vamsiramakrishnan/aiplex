package bridge_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
)

func assertJSONGolden(t *testing.T, fixture string, gotRaw []byte) {
	t.Helper()
	wantRaw, err := os.ReadFile(filepath.Join("testdata", fixture))
	if err != nil {
		t.Fatalf("read golden fixture %s: %v", fixture, err)
	}
	var gotAny, wantAny any
	if err := json.Unmarshal(gotRaw, &gotAny); err != nil {
		t.Fatalf("unmarshal got JSON: %v\n%s", err, gotRaw)
	}
	if err := json.Unmarshal(wantRaw, &wantAny); err != nil {
		t.Fatalf("unmarshal golden JSON %s: %v", fixture, err)
	}
	if !reflect.DeepEqual(gotAny, wantAny) {
		gotPretty, _ := json.MarshalIndent(gotAny, "", "  ")
		wantPretty, _ := json.MarshalIndent(wantAny, "", "  ")
		t.Fatalf("golden mismatch for %s:\ngot:\n%s\nwant:\n%s", fixture, gotPretty, wantPretty)
	}
}

func TestAnthropicPromptCacheGoldenFixtures(t *testing.T) {
	t.Run("GenAIToAnthropic", func(t *testing.T) {
		inRaw, err := os.ReadFile(filepath.Join("testdata", "genai_to_anthropic_cached.input.json"))
		if err != nil {
			t.Fatal(err)
		}
		got, stream, err := bridge.TranslateRequest(bridge.GenAIToAnthropic, "claude-sonnet-4-6", false, inRaw)
		if err != nil {
			t.Fatalf("TranslateRequest: %v", err)
		}
		if stream {
			t.Fatal("expected stream=false")
		}
		assertJSONGolden(t, "genai_to_anthropic_cached.golden.json", got)
	})

	t.Run("OpenAIChatToAnthropic", func(t *testing.T) {
		inRaw, err := os.ReadFile(filepath.Join("testdata", "openai_to_anthropic_cached.input.json"))
		if err != nil {
			t.Fatal(err)
		}
		got, stream, err := bridge.TranslateRequest(bridge.OpenAIChatToAnthropic, "claude-opus-4-6", false, inRaw)
		if err != nil {
			t.Fatalf("TranslateRequest: %v", err)
		}
		if stream {
			t.Fatal("expected stream=false")
		}
		assertJSONGolden(t, "openai_to_anthropic_cached.golden.json", got)
	})
}

func TestAnthropicPromptCacheEdgeCasesAndOptOut(t *testing.T) {
	t.Run("SingleCacheableMessageBlockOmitsMessageBreakpoint", func(t *testing.T) {
		in := `{
			"model": "gpt-5",
			"messages": [
				{"role": "system", "content": "Stable rule."},
				{"role": "user", "content": "Only one user block"}
			],
			"tools": [{"type": "function", "function": {"name": "ping", "parameters": {"type": "object"}}}]
		}`
		out, _, err := bridge.TranslateRequest(bridge.OpenAIChatToAnthropic, "claude-sonnet-4-6", false, []byte(in))
		if err != nil {
			t.Fatalf("TranslateRequest: %v", err)
		}
		var doc map[string]any
		_ = json.Unmarshal(out, &doc)
		sys := doc["system"].([]any)[0].(map[string]any)
		if _, ok := sys["cache_control"]; !ok {
			t.Fatalf("expected cache_control on system block: %+v", sys)
		}
		tools := doc["tools"].([]any)[0].(map[string]any)
		if _, ok := tools["cache_control"]; !ok {
			t.Fatalf("expected cache_control on final tool: %+v", tools)
		}
		userBlk := doc["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)
		if _, ok := userBlk["cache_control"]; ok {
			t.Fatalf("did not expect cache_control when <2 cacheable message blocks exist: %+v", userBlk)
		}
	})

	t.Run("SkipsThinkingRedactedThinkingAndEmptyToolResult", func(t *testing.T) {
		in := `{
			"contents": [
				{"role": "user", "parts": [{"text": "Turn 1 prompt"}]},
				{"role": "model", "parts": [
					{"thought": true, "text": "internal thought", "thoughtSignature": "sig-1"},
					{"functionCall": {"name": "check", "args": {"id": "1"}}}
				]},
				{"role": "user", "parts": [
					{"text": "   "}
				]},
				{"role": "user", "parts": [
					{"text": "Turn 2 trailing prompt"}
				]}
			],
			"generationConfig": {"maxOutputTokens": 128}
		}`
		out, _, err := bridge.TranslateRequest(bridge.GenAIToAnthropic, "claude-sonnet-4-6", false, []byte(in))
		if err != nil {
			t.Fatalf("TranslateRequest: %v", err)
		}
		var doc map[string]any
		_ = json.Unmarshal(out, &doc)
		msgs := doc["messages"].([]any)
		// Message 1 is assistant: thinking (non-cacheable) + tool_use (cacheable -> penultimate!).
		m1c := msgs[1].(map[string]any)["content"].([]any)
		if _, ok := m1c[0].(map[string]any)["cache_control"]; ok {
			t.Fatalf("thinking block must never receive cache_control: %+v", m1c[0])
		}
		if cc, _ := m1c[1].(map[string]any)["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
			t.Fatalf("expected penultimate cacheable tool_use block to receive cache_control, got %+v", msgs)
		}
		// Whitespace-only block in msgs[2] must not receive cache_control.
		m2c := msgs[2].(map[string]any)["content"].([]any)
		if _, ok := m2c[0].(map[string]any)["cache_control"]; ok {
			t.Fatalf("empty/whitespace text block must not receive cache_control: %+v", m2c[0])
		}
	})

	t.Run("GenAIToolFilteringBeforeCacheBreakpoint", func(t *testing.T) {
		in := `{
			"contents": [{"role": "user", "parts": [{"text": "hi"}]}],
			"tools": [{
				"functionDeclarations": [
					{"name": "alpha", "parameters": {"type": "object"}},
					{"name": "beta", "parameters": {"type": "object"}}
				]
			}],
			"toolConfig": {
				"functionCallingConfig": {
					"mode": "AUTO",
					"allowedFunctionNames": ["alpha"]
				}
			},
			"generationConfig": {"maxOutputTokens": 64}
		}`
		out, _, err := bridge.TranslateRequest(bridge.GenAIToAnthropic, "claude-sonnet-4-6", false, []byte(in))
		if err != nil {
			t.Fatalf("TranslateRequest: %v", err)
		}
		var doc map[string]any
		_ = json.Unmarshal(out, &doc)
		tools := doc["tools"].([]any)
		if len(tools) != 1 || tools[0].(map[string]any)["name"] != "alpha" {
			t.Fatalf("expected filtered tool alpha, got %+v", tools)
		}
		if cc, _ := tools[0].(map[string]any)["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
			t.Fatalf("expected cache_control on remaining filtered tool alpha, got %+v", tools[0])
		}
	})

	t.Run("InjectPromptCacheFalseOmitsBreakpointsKeepsSystemArray", func(t *testing.T) {
		in := `{
			"model": "gpt-5",
			"messages": [
				{"role": "system", "content": "Stable rule.\n<system-reminder>t=1</system-reminder>"},
				{"role": "user", "content": "first"},
				{"role": "assistant", "content": "second"},
				{"role": "user", "content": "third"}
			],
			"tools": [{"type": "function", "function": {"name": "lookup", "parameters": {"type": "object"}}}]
		}`
		out, _, err := bridge.TranslateRequestWithOptions(bridge.OpenAIChatToAnthropic, "claude-sonnet-4-6", false, []byte(in), bridge.TranslateOptions{InjectPromptCache: false})
		if err != nil {
			t.Fatalf("TranslateRequestWithOptions: %v", err)
		}
		if strings.Contains(string(out), "cache_control") {
			t.Fatalf("expected zero cache_control markers when InjectPromptCache=false, got %s", out)
		}
		var doc map[string]any
		_ = json.Unmarshal(out, &doc)
		sys, ok := doc["system"].([]any)
		if !ok || len(sys) != 2 {
			t.Fatalf("expected 2 structured system blocks (prefix + volatile tail), got %#v", doc["system"])
		}
	})

	t.Run("InboundAnthropicRejectsOnlyThinkingMessages", func(t *testing.T) {
		onlyThinking := `{"max_tokens":32,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"redacted_thinking","data":"enc"}]}]}`
		for _, bName := range []string{bridge.AnthropicToOpenAIChat, bridge.AnthropicToGenAI} {
			if _, _, err := bridge.TranslateRequest(bName, "target-m", false, []byte(onlyThinking)); err == nil {
				t.Fatalf("%s expected fail-closed when assistant has only redacted_thinking", bName)
			}
		}
	})
}
