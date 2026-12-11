package bridge

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

func assertValidAnthropicCacheRequest(t *testing.T, payload []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(payload, &doc); err != nil {
		t.Fatalf("unmarshal anthropic payload: %v\n%s", err, payload)
	}
	totalBreakpoints := 0
	if sys, ok := doc["system"]; ok && sys != nil {
		switch s := sys.(type) {
		case string:
			if strings.TrimSpace(s) == "" {
				t.Fatalf("unexpected empty system string")
			}
		case []any:
			for i, raw := range s {
				b, ok := raw.(map[string]any)
				if !ok {
					t.Fatalf("system[%d] must be object, got %T", i, raw)
				}
				if b["type"] != "text" {
					t.Fatalf("system[%d] type must be text, got %v", i, b["type"])
				}
				if cc, ok := b["cache_control"]; ok && cc != nil {
					text, _ := b["text"].(string)
					if strings.TrimSpace(text) == "" {
						t.Fatalf("cache_control attached to empty system[%d]", i)
					}
					assertEphemeralCacheControl(t, cc, "system")
					totalBreakpoints++
				}
			}
		default:
			t.Fatalf("unsupported system type %T", sys)
		}
	}
	if tools, ok := doc["tools"].([]any); ok {
		for i, raw := range tools {
			tool, ok := raw.(map[string]any)
			if !ok {
				t.Fatalf("tools[%d] must be object", i)
			}
			if cc, ok := tool["cache_control"]; ok && cc != nil {
				assertEphemeralCacheControl(t, cc, "tool")
				totalBreakpoints++
			}
		}
	}
	if msgs, ok := doc["messages"].([]any); ok {
		for mi, rawMsg := range msgs {
			msg, ok := rawMsg.(map[string]any)
			if !ok {
				t.Fatalf("messages[%d] must be object", mi)
			}
			blocks, ok := msg["content"].([]any)
			if !ok {
				continue
			}
			for bi, rawBlock := range blocks {
				b, ok := rawBlock.(map[string]any)
				if !ok {
					t.Fatalf("messages[%d].content[%d] must be object", mi, bi)
				}
				typ, _ := b["type"].(string)
				if cc, ok := b["cache_control"]; ok && cc != nil {
					switch typ {
					case "text":
						text, _ := b["text"].(string)
						if strings.TrimSpace(text) == "" {
							t.Fatalf("cache_control attached to empty text block at messages[%d].content[%d]", mi, bi)
						}
					case "tool_use", "tool_result", "image":
					default:
						t.Fatalf("cache_control attached to disallowed %q block at messages[%d].content[%d]", typ, mi, bi)
					}
					assertEphemeralCacheControl(t, cc, "message block")
					totalBreakpoints++
				}
			}
		}
	}
	if totalBreakpoints > maxAnthropicCacheBreakpoints {
		t.Fatalf("total cache_control breakpoints = %d, want <= %d", totalBreakpoints, maxAnthropicCacheBreakpoints)
	}
	return doc
}

func assertEphemeralCacheControl(t *testing.T, cc any, loc string) {
	t.Helper()
	m, ok := cc.(map[string]any)
	if !ok {
		t.Fatalf("%s cache_control must be object, got %T", loc, cc)
	}
	if m["type"] != "ephemeral" {
		t.Fatalf("%s cache_control.type = %v, want ephemeral", loc, m["type"])
	}
}

func TestTranslateRequestWithOptionsOffSuppressesCacheControl(t *testing.T) {
	genaiBody := []byte(`{
		"systemInstruction": {"parts": [{"text": "You are concise."}]},
		"contents": [{"role": "user", "parts": [{"text": "hello"}]}],
		"tools": [{"functionDeclarations": [{"name": "lookup", "description": "Look up item", "parameters": {"type": "object"}}]}]
	}`)
	baseGenAI, baseStream, err := TranslateRequest(GenAIToAnthropic, "claude-sonnet-4-5", false, genaiBody)
	if err != nil {
		t.Fatalf("TranslateRequest(GenAIToAnthropic) error = %v", err)
	}
	if baseStream {
		t.Fatalf("expected non-streaming")
	}
	if !strings.Contains(string(baseGenAI), `"cache_control"`) {
		t.Fatalf("expected default TranslateRequest to inject cache_control per WS3.1: %s", baseGenAI)
	}
	offGenAI, offStream, err := TranslateRequestWithOptions(GenAIToAnthropic, "claude-sonnet-4-5", false, genaiBody, TranslateOptions{
		PromptCacheInjection: modelapi.PromptCacheInjectionOff,
	})
	if err != nil {
		t.Fatalf("TranslateRequestWithOptions(off) error = %v", err)
	}
	if baseStream != offStream || strings.Contains(string(offGenAI), `"cache_control"`) {
		t.Fatalf("GenAIToAnthropic off should suppress cache_control: off=%s", offGenAI)
	}
	var gDoc map[string]any
	if err := json.Unmarshal(offGenAI, &gDoc); err != nil {
		t.Fatal(err)
	}
	if sysBlocks, ok := gDoc["system"].([]any); !ok || len(sysBlocks) != 1 {
		t.Fatalf("expected structured system array when off per WS3.1, got %T (%#v)", gDoc["system"], gDoc["system"])
	}

	openaiBody := []byte(`{
		"messages": [
			{"role": "system", "content": "Be terse."},
			{"role": "user", "content": "hi"}
		],
		"tools": [{"type": "function", "function": {"name": "ping", "description": "Ping", "parameters": {"type": "object"}}}]
	}`)
	offOpenAI, _, err := TranslateRequestWithOptions(OpenAIChatToAnthropic, "claude-sonnet-4-5", false, openaiBody, TranslateOptions{
		PromptCacheInjection: modelapi.PromptCacheInjectionOff,
	})
	if err != nil {
		t.Fatalf("TranslateRequestWithOptions(OpenAIChatToAnthropic, off) error = %v", err)
	}
	if strings.Contains(string(offOpenAI), `"cache_control"`) {
		t.Fatalf("OpenAIChatToAnthropic off should suppress cache_control: %s", offOpenAI)
	}
}

func TestTranslateRequestWithOptionsRejectsInvalidOrNonAnthropicTarget(t *testing.T) {
	validBody := []byte(`{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`)
	if _, _, err := TranslateRequestWithOptions(AnthropicToOpenAIChat, "gpt-4o", false, validBody, TranslateOptions{
		PromptCacheInjection: modelapi.PromptCacheInjectionAuto,
	}); err == nil {
		t.Fatal("expected error enabling auto prompt cache injection on non-Anthropic target wire")
	}
	if _, _, err := TranslateRequestWithOptions(GenAIToAnthropic, "claude-sonnet-4-5", false, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), TranslateOptions{
		PromptCacheInjection: "bogus",
	}); err == nil {
		t.Fatal("expected error for invalid prompt_cache_injection mode")
	}
}

func TestTranslateRequestGenAIToAnthropicAutoCacheInjection(t *testing.T) {
	genaiBody := []byte(`{
		"systemInstruction": {"parts": [{"text": "Follow policy A."}, {"text": "Follow policy B."}]},
		"tools": [{
			"functionDeclarations": [
				{"name": "tool_a", "description": "Tool A", "parameters": {"type": "object"}},
				{"name": "tool_b", "description": "Tool B", "parameters": {"type": "object"}}
			]
		}],
		"contents": [
			{"role": "user", "parts": [{"text": "Find status"}]},
			{"role": "model", "parts": [
				{"thought": true, "text": "internal thought", "thoughtSignature": "sig-1"},
				{"functionCall": {"name": "tool_a", "args": {"id": "1"}}}
			]},
			{"role": "user", "parts": [
				{"functionResponse": {"name": "tool_a", "response": {"ok": true}}},
				{"text": "   "}
			]}
		]
	}`)

	out, _, err := TranslateRequestWithOptions(GenAIToAnthropic, "claude-sonnet-4-5", false, genaiBody, TranslateOptions{
		PromptCacheInjection: modelapi.PromptCacheInjectionAuto,
	})
	if err != nil {
		t.Fatalf("TranslateRequestWithOptions(auto) error = %v", err)
	}
	doc := assertValidAnthropicCacheRequest(t, out)

	sysBlocks, ok := doc["system"].([]any)
	if !ok || len(sysBlocks) != 2 {
		t.Fatalf("expected converted system slice of len 2, got %#v", doc["system"])
	}
	assertEphemeralCacheControl(t, sysBlocks[1].(map[string]any)["cache_control"], "system[1]")

	tools := doc["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("expected 2 tools, got %d", len(tools))
	}
	if _, exists := tools[0].(map[string]any)["cache_control"]; exists {
		t.Fatalf("expected only last tool to be cached, got cache_control on tools[0]")
	}
	assertEphemeralCacheControl(t, tools[1].(map[string]any)["cache_control"], "tools[1]")

	msgs := doc["messages"].([]any)
	// Penultimate cacheable block sits on msgs[1] tool_use (skipping thinking block & trailing whitespace text block).
	penultBlocks := msgs[1].(map[string]any)["content"].([]any)
	var toolUseCached bool
	for _, raw := range penultBlocks {
		b := raw.(map[string]any)
		if b["type"] == "tool_use" {
			assertEphemeralCacheControl(t, b["cache_control"], "penultimate tool_use")
			toolUseCached = true
		}
		if b["type"] == "thinking" {
			if _, exists := b["cache_control"]; exists {
				t.Fatalf("unexpected cache_control on thinking block")
			}
		}
	}
	if !toolUseCached {
		t.Fatalf("expected cache_control on penultimate tool_use block, got %#v", penultBlocks)
	}
}

func TestTranslateRequestOpenAIChatToAnthropicAutoCacheSkipsThinkingAndEmpty(t *testing.T) {
	openaiBody := []byte(`{
		"messages": [
			{"role": "developer", "content": "Developer rules."},
			{"role": "system", "content": "System rules."},
			{"role": "user", "content": "Summarize"},
			{"role": "assistant", "content": "Done", "reasoning_content": "Internal reasoning"}
		],
		"tools": [
			{"type": "function", "function": {"name": "first", "description": "First", "parameters": {"type": "object"}}},
			{"type": "function", "function": {"name": "last", "description": "Last", "parameters": {"type": "object"}}}
		]
	}`)

	out, _, err := TranslateRequestWithOptions(OpenAIChatToAnthropic, "claude-sonnet-4-5", false, openaiBody, TranslateOptions{
		PromptCacheInjection: modelapi.PromptCacheInjectionAuto,
	})
	if err != nil {
		t.Fatalf("TranslateRequestWithOptions(OpenAIChatToAnthropic, auto) error = %v", err)
	}
	doc := assertValidAnthropicCacheRequest(t, out)

	sysBlocks := doc["system"].([]any)
	if len(sysBlocks) != 2 || !strings.Contains(sysBlocks[0].(map[string]any)["text"].(string), "Developer rules.") {
		t.Fatalf("expected developer+system structured blocks, got %#v", sysBlocks)
	}
	assertEphemeralCacheControl(t, sysBlocks[1].(map[string]any)["cache_control"], "system[1]")

	tools := doc["tools"].([]any)
	assertEphemeralCacheControl(t, tools[1].(map[string]any)["cache_control"], "last tool")

	msgs := doc["messages"].([]any)
	penultBlocks := msgs[0].(map[string]any)["content"].([]any)
	if penultBlocks[0].(map[string]any)["type"] != "text" {
		t.Fatalf("expected user text block, got %#v", penultBlocks)
	}
	assertEphemeralCacheControl(t, penultBlocks[0].(map[string]any)["cache_control"], "penultimate message block")
}

func TestInjectAnthropicPromptCacheSkipsThinkingAndEmptyTrailingBlocks(t *testing.T) {
	doc := map[string]any{
		"system": []any{
			map[string]any{"type": "text", "text": "Primary instructions"},
			map[string]any{"type": "text", "text": "   "},
		},
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "Initial prompt"},
				},
			},
			map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "thinking", "thinking": "step 1", "signature": "sig"},
					map[string]any{"type": "redacted_thinking", "data": "abc"},
					map[string]any{"type": "text", "text": ""},
				},
			},
		},
	}

	injected := InjectAnthropicPromptCache(doc)
	if injected != 2 {
		t.Fatalf("InjectAnthropicPromptCache injected = %d, want 2", injected)
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	checked := assertValidAnthropicCacheRequest(t, encoded)
	sys := checked["system"].([]any)
	if _, ok := sys[1].(map[string]any)["cache_control"]; ok {
		t.Fatalf("must not cache empty system block")
	}
	assertEphemeralCacheControl(t, sys[0].(map[string]any)["cache_control"], "system[0]")

	msgs := checked["messages"].([]any)
	assistantBlocks := msgs[1].(map[string]any)["content"].([]any)
	for i, raw := range assistantBlocks {
		if _, ok := raw.(map[string]any)["cache_control"]; ok {
			t.Fatalf("unexpected cache_control on assistant[%d]=%v", i, raw)
		}
	}
	userBlocks := msgs[0].(map[string]any)["content"].([]any)
	assertEphemeralCacheControl(t, userBlocks[0].(map[string]any)["cache_control"], "fallback user text")
}

func TestInjectAnthropicPromptCacheRespectsCallerMarkersAndMaxFour(t *testing.T) {
	twoCallerDoc := map[string]any{
		"system": "System text",
		"tools": []any{
			map[string]any{"name": "t1", "cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"}},
			map[string]any{"name": "t2"},
		},
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "early", "cache_control": map[string]any{"type": "ephemeral"}},
				},
			},
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "latest"},
				},
			},
		},
	}
	injected := InjectAnthropicPromptCache(twoCallerDoc)
	if injected != 2 {
		t.Fatalf("injected = %d, want 2 (2 caller + 2 injected = 4)", injected)
	}
	tools := twoCallerDoc["tools"].([]any)
	if gotTTL := tools[0].(map[string]any)["cache_control"].(map[string]any)["ttl"]; gotTTL != "1h" {
		t.Fatalf("caller cache_control overwritten/modified: ttl=%v", gotTTL)
	}
	assertEphemeralCacheControl(t, tools[1].(map[string]any)["cache_control"], "t2")
	// Only 4 total: caller t1 + caller early + injected system + injected t2 => latest message NOT marked.
	msgs := twoCallerDoc["messages"].([]any)
	if _, ok := msgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)["cache_control"]; ok {
		t.Fatalf("exceeded max 4 breakpoints by injecting into latest message")
	}

	fourCallerDoc := map[string]any{
		"system": "System text",
		"tools": []any{
			map[string]any{"name": "t1", "cache_control": map[string]any{"type": "ephemeral"}},
			map[string]any{"name": "t2", "cache_control": map[string]any{"type": "ephemeral"}},
			map[string]any{"name": "t3", "cache_control": map[string]any{"type": "ephemeral"}},
			map[string]any{"name": "t4", "cache_control": map[string]any{"type": "ephemeral"}},
		},
		"messages": []any{
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "hi"}}},
		},
	}
	if n := InjectAnthropicPromptCache(fourCallerDoc); n != 0 {
		t.Fatalf("expected 0 injections when 4 caller markers already present, got %d", n)
	}
	if _, ok := fourCallerDoc["system"].(string); !ok {
		t.Fatalf("system string should remain unchanged when budget is exhausted")
	}
}

func TestAnthropicUsageCacheCreationTTLSumUnaryAndStream(t *testing.T) {
	unaryAnthropicResp := []byte(`{
		"id": "msg_1",
		"type": "message",
		"role": "assistant",
		"model": "claude-sonnet-4-5",
		"content": [{"type": "text", "text": "cached answer"}],
		"stop_reason": "end_turn",
		"usage": {
			"input_tokens": 100,
			"output_tokens": 25,
			"cache_read_input_tokens": 300,
			"cache_creation": {
				"ephemeral_5m_input_tokens": 120,
				"ephemeral_1h_input_tokens": 80
			}
		}
	}`)

	genaiRespBytes, err := TranslateResponse(GenAIToAnthropic, "claude-sonnet-4-5", unaryAnthropicResp)
	if err != nil {
		t.Fatalf("TranslateResponse(GenAIToAnthropic) error = %v", err)
	}
	var genaiResp map[string]any
	if err := json.Unmarshal(genaiRespBytes, &genaiResp); err != nil {
		t.Fatal(err)
	}
	gUsage := genaiResp["usageMetadata"].(map[string]any)
	// promptTokenCount = 100 + 300 + (120 + 80) = 600
	if got := int64(gUsage["promptTokenCount"].(float64)); got != 600 {
		t.Fatalf("GenAI promptTokenCount = %d, want 600", got)
	}
	if got := int64(gUsage["cachedContentTokenCount"].(float64)); got != 300 {
		t.Fatalf("GenAI cachedContentTokenCount = %d, want 300", got)
	}

	openaiRespBytes, err := TranslateResponse(OpenAIChatToAnthropic, "claude-sonnet-4-5", unaryAnthropicResp)
	if err != nil {
		t.Fatalf("TranslateResponse(OpenAIChatToAnthropic) error = %v", err)
	}
	var openaiResp map[string]any
	if err := json.Unmarshal(openaiRespBytes, &openaiResp); err != nil {
		t.Fatal(err)
	}
	oUsage := openaiResp["usage"].(map[string]any)
	if got := int64(oUsage["prompt_tokens"].(float64)); got != 600 {
		t.Fatalf("OpenAI prompt_tokens = %d, want 600", got)
	}
	ptDetails := oUsage["prompt_tokens_details"].(map[string]any)
	if got := int64(ptDetails["cached_tokens"].(float64)); got != 300 {
		t.Fatalf("OpenAI cached_tokens = %d, want 300", got)
	}
	if got := int64(ptDetails["cache_write_tokens"].(float64)); got != 200 {
		t.Fatalf("OpenAI cache_write_tokens = %d, want 200", got)
	}

	// StreamTranslator round-trip across message_start + message_delta
	var streamOut bytes.Buffer
	st, err := NewStreamTranslator(&streamOut, OpenAIChatToAnthropic, "claude-sonnet-4-5")
	if err != nil {
		t.Fatalf("NewStreamTranslator error = %v", err)
	}
	sse := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_s1","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"usage":{"input_tokens":50,"cache_read_input_tokens":400,"cache_creation":{"ephemeral_5m_input_tokens":75,"ephemeral_1h_input_tokens":25}}}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":10}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")
	if _, err := st.Write([]byte(sse)); err != nil {
		t.Fatalf("st.Write error = %v", err)
	}
	if err := st.Finish(); err != nil {
		t.Fatalf("st.Finish error = %v", err)
	}
	rendered := streamOut.String()
	// Final chunk has prompt_tokens = 50 + 400 + 100 = 550 and cache_write_tokens = 100.
	if !strings.Contains(rendered, `"prompt_tokens":550`) {
		t.Fatalf("expected prompt_tokens:550 in stream output:\n%s", rendered)
	}
	if !strings.Contains(rendered, `"cache_write_tokens":100`) {
		t.Fatalf("expected cache_write_tokens:100 in stream output:\n%s", rendered)
	}
	if !strings.Contains(rendered, `"cached_tokens":400`) {
		t.Fatalf("expected cached_tokens:400 in stream output:\n%s", rendered)
	}
}
