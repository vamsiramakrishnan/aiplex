package bridge

import (
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

const maxAnthropicCacheBreakpoints = 4

func applyPromptCacheOptions(doc map[string]any, opts TranslateOptions) {
	if opts.PromptCacheInjection == modelapi.PromptCacheInjectionAuto {
		InjectAnthropicPromptCache(doc)
	}
}

func ephemeralCacheControl() map[string]any {
	return map[string]any{"type": "ephemeral"}
}

// InjectAnthropicPromptCache adds up to maxAnthropicCacheBreakpoints Anthropic
// ephemeral cache_control markers to an Anthropic Messages request document in
// deterministic order: system, last tool, and the latest eligible message block.
// Caller-supplied cache_control markers are preserved and counted toward the
// limit; unsupported or non-cacheable blocks (thinking, redacted_thinking,
// empty text) are skipped. Returns the number of markers injected.
func InjectAnthropicPromptCache(doc map[string]any) int {
	if doc == nil {
		return 0
	}
	used := countAnthropicCacheBreakpoints(doc)
	if used >= maxAnthropicCacheBreakpoints {
		return 0
	}
	injected := 0
	if injectSystemCacheControl(doc) {
		used++
		injected++
	}
	if used < maxAnthropicCacheBreakpoints && injectLastToolCacheControl(doc) {
		used++
		injected++
	}
	if used < maxAnthropicCacheBreakpoints && injectLatestMessageCacheControl(doc) {
		injected++
	}
	return injected
}

func countAnthropicCacheBreakpoints(doc map[string]any) int {
	count := 0
	if hasCacheControl(doc) {
		count++
	}
	count += countSliceMapCacheControl(doc["tools"])
	count += countSliceMapCacheControl(doc["system"])
	count += countMessagesCacheControl(doc["messages"])
	return count
}

func hasCacheControl(m map[string]any) bool {
	if m == nil {
		return false
	}
	v, ok := m["cache_control"]
	return ok && v != nil
}

func countSliceMapCacheControl(raw any) int {
	count := 0
	switch items := raw.(type) {
	case []map[string]any:
		for _, item := range items {
			count += countBlockCacheControl(item)
		}
	case []any:
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				count += countBlockCacheControl(m)
			}
		}
	}
	return count
}

func countBlockCacheControl(m map[string]any) int {
	if m == nil {
		return 0
	}
	count := 0
	if hasCacheControl(m) {
		count++
	}
	if nested, ok := m["content"]; ok {
		count += countSliceMapCacheControl(nested)
	}
	return count
}

func countMessagesCacheControl(raw any) int {
	count := 0
	switch msgs := raw.(type) {
	case []anthropicMessage:
		for _, msg := range msgs {
			count += countSliceMapCacheControl(msg.Content)
		}
	case []map[string]any:
		for _, msg := range msgs {
			if msg != nil {
				count += countSliceMapCacheControl(msg["content"])
			}
		}
	case []any:
		for _, item := range msgs {
			if msg, ok := item.(map[string]any); ok {
				count += countSliceMapCacheControl(msg["content"])
			}
		}
	}
	return count
}

func injectSystemCacheControl(doc map[string]any) bool {
	switch sys := doc["system"].(type) {
	case string:
		if strings.TrimSpace(sys) == "" {
			return false
		}
		doc["system"] = []any{map[string]any{
			"type":          "text",
			"text":          sys,
			"cache_control": ephemeralCacheControl(),
		}}
		return true
	case []map[string]any:
		return injectLastEligibleSystemBlock(sys)
	case []any:
		return injectLastEligibleSystemAny(sys)
	default:
		return false
	}
}

func injectLastEligibleSystemBlock(blocks []map[string]any) bool {
	for i := len(blocks) - 1; i >= 0; i-- {
		if !isEligibleSystemTextBlock(blocks[i]) {
			continue
		}
		if hasCacheControl(blocks[i]) {
			return false
		}
		blocks[i]["cache_control"] = ephemeralCacheControl()
		return true
	}
	return false
}

func injectLastEligibleSystemAny(blocks []any) bool {
	for i := len(blocks) - 1; i >= 0; i-- {
		b, ok := blocks[i].(map[string]any)
		if !ok || !isEligibleSystemTextBlock(b) {
			continue
		}
		if hasCacheControl(b) {
			return false
		}
		b["cache_control"] = ephemeralCacheControl()
		return true
	}
	return false
}

func isEligibleSystemTextBlock(b map[string]any) bool {
	if b == nil {
		return false
	}
	typ, _ := b["type"].(string)
	if typ != "text" {
		return false
	}
	text, _ := b["text"].(string)
	return strings.TrimSpace(text) != ""
}

func injectLastToolCacheControl(doc map[string]any) bool {
	switch tools := doc["tools"].(type) {
	case []map[string]any:
		if len(tools) == 0 {
			return false
		}
		last := tools[len(tools)-1]
		if last == nil || hasCacheControl(last) {
			return false
		}
		last["cache_control"] = ephemeralCacheControl()
		return true
	case []any:
		if len(tools) == 0 {
			return false
		}
		last, ok := tools[len(tools)-1].(map[string]any)
		if !ok || last == nil || hasCacheControl(last) {
			return false
		}
		last["cache_control"] = ephemeralCacheControl()
		return true
	default:
		return false
	}
}

func injectLatestMessageCacheControl(doc map[string]any) bool {
	switch msgs := doc["messages"].(type) {
	case []anthropicMessage:
		for i := len(msgs) - 1; i >= 0; i-- {
			if injected, stop := injectContentSliceCacheControl(msgs[i].Content); stop {
				return injected
			}
		}
	case []map[string]any:
		for i := len(msgs) - 1; i >= 0; i-- {
			if injected, stop := injectMessageMapCacheControl(msgs[i]); stop {
				return injected
			}
		}
	case []any:
		for i := len(msgs) - 1; i >= 0; i-- {
			msg, ok := msgs[i].(map[string]any)
			if !ok {
				continue
			}
			if injected, stop := injectMessageMapCacheControl(msg); stop {
				return injected
			}
		}
	}
	return false
}

func injectMessageMapCacheControl(msg map[string]any) (injected bool, stop bool) {
	if msg == nil {
		return false, false
	}
	switch content := msg["content"].(type) {
	case string:
		if strings.TrimSpace(content) == "" {
			return false, false
		}
		msg["content"] = []any{map[string]any{
			"type":          "text",
			"text":          content,
			"cache_control": ephemeralCacheControl(),
		}}
		return true, true
	default:
		return injectContentSliceCacheControl(content)
	}
}

func injectContentSliceCacheControl(raw any) (injected bool, stop bool) {
	switch blocks := raw.(type) {
	case []map[string]any:
		for i := len(blocks) - 1; i >= 0; i-- {
			if isEligibleMessageContentBlock(blocks[i]) {
				if hasCacheControl(blocks[i]) {
					return false, true
				}
				blocks[i]["cache_control"] = ephemeralCacheControl()
				return true, true
			}
		}
	case []any:
		for i := len(blocks) - 1; i >= 0; i-- {
			b, ok := blocks[i].(map[string]any)
			if !ok || !isEligibleMessageContentBlock(b) {
				continue
			}
			if hasCacheControl(b) {
				return false, true
			}
			b["cache_control"] = ephemeralCacheControl()
			return true, true
		}
	}
	return false, false
}

func isEligibleMessageContentBlock(b map[string]any) bool {
	if b == nil {
		return false
	}
	typ, _ := b["type"].(string)
	switch typ {
	case "text":
		text, _ := b["text"].(string)
		return strings.TrimSpace(text) != ""
	case "tool_result", "tool_use", "image":
		return true
	default:
		return false
	}
}
