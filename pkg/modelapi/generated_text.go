package modelapi

import (
	"encoding/json"
	"strings"
)

// generatedText returns the size in bytes of the text that one stream event adds to
// an answer, or of all the text of a complete answer: words, reasoning and the
// arguments of tool calls. It knows the APIs that have a token profile. Events that
// repeat earlier text, such as the closing events of the Responses API, add nothing.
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
	case p.root["content"] != nil: // Messages
		return partsText(p.root["content"])
	case p.root["steps"] != nil: // Interactions
		return partsText(p.root["steps"])
	case p.root["output"] != nil:
		var converse struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(p.root["output"], &converse) == nil {
			return partsText(converse.Message.Content)
		}
		return partsText(p.root["output"]) // Responses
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
	type message struct {
		Content          string `json:"content"`
		Refusal          string `json:"refusal"`
		Reasoning        string `json:"reasoning"`         // vLLM
		ReasoningContent string `json:"reasoning_content"` // most others
		ToolCalls        []struct {
			Function struct {
				Arguments string `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	}
	var choices []struct {
		Text    string  `json:"text"` // legacy completions
		Delta   message `json:"delta"`
		Message message `json:"message"` // of a complete answer
	}
	_ = json.Unmarshal(raw, &choices)
	for _, choice := range choices {
		size += int64(len(choice.Text))
		for _, part := range []message{choice.Delta, choice.Message} {
			size += int64(len(part.Content) + len(part.Refusal) + max(len(part.Reasoning), len(part.ReasoningContent)))
			for _, call := range part.ToolCalls {
				size += int64(len(call.Function.Arguments))
			}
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

// answerPart is an item, a step or a block of a complete answer. Which fields it has
// depends on the API and on what it is.
type answerPart struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Refusal   string          `json:"refusal"`
	Arguments json.RawMessage `json:"arguments"`
	Input     json.RawMessage `json:"input"`
	Content   []answerPart    `json:"content"`
	Summary   []answerPart    `json:"summary"`
	ToolUse   struct {
		Input json.RawMessage `json:"input"`
	} `json:"toolUse"`
	ReasoningContent struct {
		ReasoningText struct {
			Text string `json:"text"`
		} `json:"reasoningText"`
	} `json:"reasoningContent"`
}

func partsText(raw json.RawMessage) int64 {
	var parts []answerPart
	_ = json.Unmarshal(raw, &parts)
	return textOfParts(parts)
}

func textOfParts(parts []answerPart) (size int64) {
	for _, part := range parts {
		if strings.HasSuffix(part.Type, "_result") {
			continue // a tool of the provider wrote it, not the model
		}
		size += int64(len(part.Text) + len(part.Thinking) + len(part.Refusal) + len(part.ReasoningContent.ReasoningText.Text))
		size += argumentText(part.Arguments) + argumentText(part.Input) + argumentText(part.ToolUse.Input)
		size += textOfParts(part.Content) + textOfParts(part.Summary)
	}
	return size
}

// argumentText returns the size of the arguments of a tool call: an object, or a string
// that holds one.
func argumentText(raw json.RawMessage) int64 {
	if len(raw) > 0 && raw[0] == '"' {
		return int64(len(nativeString(raw)))
	}
	return int64(len(raw))
}
