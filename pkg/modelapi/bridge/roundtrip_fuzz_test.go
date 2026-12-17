package bridge_test

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi/bridge"
)

// semanticChat is the part of an OpenAI chat request that a translation to
// Anthropic and back must preserve.
type semanticChat struct {
	System      string
	Turns       []semanticTurn
	MaxTokens   int64
	Temperature *float64
	TopP        *float64
	Stop        []string
	Stream      bool
	Tools       []string // "name|description|parameters"
	ToolChoice  string
}

type semanticTurn struct {
	Role string
	Text string
}

func textOf(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var b strings.Builder
		for _, part := range c {
			if p, ok := part.(map[string]any); ok && p["type"] == "text" {
				s, _ := p["text"].(string)
				b.WriteString(s)
			}
		}
		return b.String()
	default:
		return ""
	}
}

func floatPtr(v any) *float64 {
	if f, ok := v.(float64); ok {
		return &f
	}
	return nil
}

func decodeSemanticChat(t *testing.T, raw []byte) semanticChat {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("translated request is not JSON: %v\n%s", err, raw)
	}
	var out semanticChat
	msgs, _ := doc["messages"].([]any)
	for _, m := range msgs {
		msg, _ := m.(map[string]any)
		role, _ := msg["role"].(string)
		text := textOf(msg["content"])
		if role == "system" || role == "developer" {
			out.System += text
			continue
		}
		out.Turns = append(out.Turns, semanticTurn{Role: role, Text: text})
	}
	// The outbound leg drops whitespace-only system parts and splits the
	// system prompt into cache blocks at a volatile boundary, trimming the
	// whitespace around the split; the return leg joins the blocks. Only the
	// words of the system prompt are compared.
	out.System = strings.Join(strings.Fields(out.System), " ")
	for _, key := range []string{"max_tokens", "max_completion_tokens"} {
		if v, ok := doc[key].(float64); ok {
			out.MaxTokens = int64(v)
		}
	}
	out.Temperature = floatPtr(doc["temperature"])
	out.TopP = floatPtr(doc["top_p"])
	switch s := doc["stop"].(type) {
	case string:
		out.Stop = []string{s}
	case []any:
		for _, v := range s {
			str, _ := v.(string)
			out.Stop = append(out.Stop, str)
		}
	}
	out.Stream, _ = doc["stream"].(bool)
	tools, _ := doc["tools"].([]any)
	for _, tl := range tools {
		fn, _ := tl.(map[string]any)["function"].(map[string]any)
		params, _ := json.Marshal(fn["parameters"])
		name, _ := fn["name"].(string)
		desc, _ := fn["description"].(string)
		out.Tools = append(out.Tools, name+"|"+desc+"|"+string(params))
	}
	if tc, ok := doc["tool_choice"].(string); ok {
		out.ToolChoice = tc
	}
	return out
}

// FuzzOpenAIAnthropicRequestRoundTrip translates an OpenAI chat request to
// Anthropic Messages and back. Either leg may refuse a request, but the
// return leg must accept whatever the outbound leg produced, and a request
// that survives both legs must keep its system prompt, turns, sampling
// parameters, stop sequences, stream flag and tools.
func FuzzOpenAIAnthropicRequestRoundTrip(f *testing.F) {
	f.Add("be brief", "hi\x00hello\x00how are you", int64(256), 0.5, 0.9, "STOP", false, "lookup", "find a thing", true)
	f.Add("", "only one turn", int64(1), 0.0, 1.0, "", true, "", "", false)
	f.Add("sys", "a\x00b", int64(4096), 1.5, 0.1, "\n\n", false, "t_1", "", true)
	f.Fuzz(func(t *testing.T, system, turns string, maxTokens int64, temperature, topP float64, stop string, stream bool, toolName, toolDesc string, sampling bool) {
		if math.IsNaN(temperature) || math.IsInf(temperature, 0) || math.IsNaN(topP) || math.IsInf(topP, 0) {
			return // not representable in JSON
		}
		req := map[string]any{"model": "gpt-client", "max_tokens": maxTokens, "stream": stream}
		var msgs []map[string]any
		if system != "" {
			msgs = append(msgs, map[string]any{"role": "system", "content": system})
		}
		for i, text := range strings.Split(turns, "\x00") {
			role := "user"
			if i%2 == 1 {
				role = "assistant"
			}
			msgs = append(msgs, map[string]any{"role": role, "content": text})
		}
		req["messages"] = msgs
		if sampling {
			req["temperature"] = temperature
			req["top_p"] = topP
		}
		if stop != "" {
			req["stop"] = []string{stop}
		}
		if toolName != "" {
			req["tools"] = []any{map[string]any{"type": "function", "function": map[string]any{
				"name": toolName, "description": toolDesc,
				"parameters": map[string]any{"type": "object", "properties": map[string]any{}},
			}}}
			req["tool_choice"] = "auto"
		}
		in, err := json.Marshal(req)
		if err != nil {
			return
		}

		opts := bridge.TranslateOptions{}
		anthropic, s1, err := bridge.TranslateRequestWithOptions(bridge.OpenAIChatToAnthropic, "claude-target", stream, in, opts)
		if err != nil {
			return // refusing a request is allowed
		}
		back, s2, err := bridge.TranslateRequestWithOptions(bridge.AnthropicToOpenAIChat, "gpt-client", s1, anthropic, opts)
		if err != nil {
			t.Fatalf("the return leg refused what the outbound leg produced: %v\nopenai: %s\nanthropic: %s", err, in, anthropic)
		}
		if s1 != stream || s2 != stream {
			t.Fatalf("stream flag changed: %v -> %v -> %v", stream, s1, s2)
		}
		want, got := decodeSemanticChat(t, in), decodeSemanticChat(t, back)
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("round trip changed the request\n want %+v\n  got %+v\nopenai: %s\nanthropic: %s\nback: %s", want, got, in, anthropic, back)
		}
	})
}
