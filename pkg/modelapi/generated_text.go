package modelapi

import (
	"encoding/json"
	"strings"
)

// generatedText returns the size in bytes of the text that one stream event adds
// to an answer: words, reasoning and the arguments of tool calls. It knows the
// events of the APIs that have a token profile. Events that repeat earlier text,
// such as the closing events of the Responses API, add nothing.
func (p nativePayload) generatedText() int64 {
	candidates := p.root["candidates"]
	if raw := p.root["response"]; candidates == nil && raw != nil {
		var envelope struct {
			Candidates json.RawMessage `json:"candidates"`
		}
		_ = json.Unmarshal(raw, &envelope)
		candidates = envelope.Candidates
	}
	// A field of an unexpected type is skipped; the rest is still decoded.
	switch {
	case candidates != nil:
		return geminiText(candidates)
	case p.root["choices"] != nil:
		return chatText(p.root["choices"])
	case p.root["delta"] != nil:
		return deltaText(p.eventType, p.root["delta"])
	}
	return 0
}

func geminiText(raw json.RawMessage) (size int64) {
	var candidates []struct {
		Content struct {
			Parts []struct {
				Text         string `json:"text"`
				FunctionCall struct {
					Args json.RawMessage `json:"args"`
				} `json:"functionCall"`
			} `json:"parts"`
		} `json:"content"`
	}
	_ = json.Unmarshal(raw, &candidates)
	for _, candidate := range candidates {
		for _, part := range candidate.Content.Parts {
			size += int64(len(part.Text) + len(part.FunctionCall.Args))
		}
	}
	return size
}

func chatText(raw json.RawMessage) (size int64) {
	var choices []struct {
		Text  string `json:"text"` // legacy completions
		Delta struct {
			Content          string `json:"content"`
			Refusal          string `json:"refusal"`
			Reasoning        string `json:"reasoning"`         // vLLM
			ReasoningContent string `json:"reasoning_content"` // most others
			ToolCalls        []struct {
				Function struct {
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	}
	_ = json.Unmarshal(raw, &choices)
	for _, choice := range choices {
		delta := choice.Delta
		size += int64(len(choice.Text) + len(delta.Content) + len(delta.Refusal) + max(len(delta.Reasoning), len(delta.ReasoningContent)))
		for _, call := range delta.ToolCalls {
			size += int64(len(call.Function.Arguments))
		}
	}
	return size
}

// deltaText reads the "delta" of the Responses API, which is the text itself, and
// that of the Messages, Interactions and Converse APIs, which is an object.
func deltaText(eventType string, raw json.RawMessage) int64 {
	if text := nativeString(raw); text != "" {
		if strings.HasSuffix(eventType, "audio.delta") {
			return 0 // encoded sound
		}
		return int64(len(text))
	}
	var delta struct {
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		PartialJSON string `json:"partial_json"`
		Arguments   string `json:"arguments"`
		Content     struct {
			Text string `json:"text"`
		} `json:"content"`
		ToolUse struct {
			Input string `json:"input"`
		} `json:"toolUse"`
		ReasoningContent struct {
			Text string `json:"text"`
		} `json:"reasoningContent"`
	}
	_ = json.Unmarshal(raw, &delta)
	return int64(len(delta.Text) + len(delta.Thinking) + len(delta.PartialJSON) + len(delta.Arguments) +
		len(delta.Content.Text) + len(delta.ToolUse.Input) + len(delta.ReasoningContent.Text))
}
