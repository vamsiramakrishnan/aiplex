package bridge

import (
	"encoding/json"
	"fmt"
	"strings"
)

var volatileSystemMarkers = []string{
	"<system-reminder>",
	"<current_time>",
	"<current_date>",
	"<timestamp>",
	"<git_status>",
	"<environment_details>",
	"current date:",
	"current time:",
	"today's date:",
}

// findVolatileSplit returns the byte offset in part where volatile tail content
// begins, or -1 if no volatile marker is present. Markers only match at the
// start of part, at a line boundary (ignoring leading horizontal whitespace), or
// anywhere an XML-like volatile tag appears on its own line/tail.
func findVolatileSplit(part string) int {
	lower := strings.ToLower(part)
	best := -1
	for _, marker := range volatileSystemMarkers {
		offset := 0
		for {
			idx := strings.Index(lower[offset:], marker)
			if idx < 0 {
				break
			}
			pos := offset + idx
			if isLineStartOrTag(part, pos, marker) {
				lineStart := lineStartOffset(part, pos)
				if best < 0 || lineStart < best {
					best = lineStart
				}
				break
			}
			offset = pos + len(marker)
		}
	}
	return best
}

func isLineStartOrTag(s string, pos int, marker string) bool {
	if strings.HasPrefix(marker, "<") || pos == 0 {
		return true
	}
	for i := pos - 1; i >= 0; i-- {
		switch s[i] {
		case '\n', '\r':
			return true
		case ' ', '\t':
			continue
		default:
			return false
		}
	}
	return true
}

func lineStartOffset(s string, pos int) int {
	for i := pos - 1; i >= 0; i-- {
		if s[i] == '\n' || s[i] == '\r' {
			return i + 1
		}
		if s[i] != ' ' && s[i] != '\t' {
			return pos
		}
	}
	return 0
}

// splitSystemBlocks converts raw system text parts into Anthropic structured text
// blocks, separating stable prefix blocks from volatile tail content so prompt
// cache breakpoints stay on the stable prefix. It returns the blocks and the
// index of the last stable prefix block (-1 if no stable prefix block exists).
func splitSystemBlocks(rawParts []string) ([]map[string]any, int) {
	if len(rawParts) == 0 {
		return nil, -1
	}
	var blocks []map[string]any
	stablePrefixIdx := -1
	sawVolatile := false

	for _, part := range rawParts {
		if strings.TrimSpace(part) == "" {
			continue
		}
		if sawVolatile {
			blocks = append(blocks, map[string]any{"type": "text", "text": part})
			continue
		}
		splitAt := findVolatileSplit(part)
		if splitAt < 0 {
			blocks = append(blocks, map[string]any{"type": "text", "text": part})
			stablePrefixIdx = len(blocks) - 1
			continue
		}
		prefix := strings.TrimRight(part[:splitAt], " \t\r\n")
		tail := strings.TrimLeft(part[splitAt:], "\r\n")
		if prefix != "" && strings.TrimSpace(prefix) != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": prefix})
			stablePrefixIdx = len(blocks) - 1
		}
		if strings.TrimSpace(tail) != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": tail})
		} else if prefix == "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": part})
		}
		sawVolatile = true
	}

	if len(blocks) == 0 {
		return nil, -1
	}
	return blocks, stablePrefixIdx
}

func isCacheableBlock(block any) bool {
	m, ok := block.(map[string]any)
	if !ok || m == nil {
		return false
	}
	kind, _ := m["type"].(string)
	switch kind {
	case "thinking", "redacted_thinking":
		return false
	case "text":
		text, _ := m["text"].(string)
		return strings.TrimSpace(text) != ""
	case "tool_result":
		switch content := m["content"].(type) {
		case string:
			return strings.TrimSpace(content) != ""
		case []any:
			for _, sub := range content {
				if isCacheableBlock(sub) {
					return true
				}
			}
			return false
		default:
			return false
		}
	case "tool_use", "image", "document":
		return true
	default:
		return false
	}
}

func (o TranslateOptions) shouldInjectPromptCache() bool {
	switch o.PromptCacheInjection {
	case "auto":
		return true
	case "off":
		return false
	default:
		return o.InjectPromptCache
	}
}

func applyAnthropicPromptCaching(out map[string]any, systemBlocks []map[string]any, stablePrefixIdx int, messages []anthropicMessage) {
	ephemeral := map[string]any{"type": "ephemeral"}
	used := countAnthropicCacheBreakpoints(out)
	if used >= maxAnthropicCacheBreakpoints {
		return
	}

	if stablePrefixIdx >= 0 && stablePrefixIdx < len(systemBlocks) && !hasCacheControl(systemBlocks[stablePrefixIdx]) {
		systemBlocks[stablePrefixIdx]["cache_control"] = map[string]any{"type": ephemeral["type"]}
		used++
	}

	if used < maxAnthropicCacheBreakpoints {
		if tools, ok := out["tools"].([]map[string]any); ok && len(tools) > 0 && !hasCacheControl(tools[len(tools)-1]) {
			tools[len(tools)-1]["cache_control"] = map[string]any{"type": ephemeral["type"]}
			used++
		}
	}

	if used >= maxAnthropicCacheBreakpoints {
		return
	}
	type blockPos struct{ msgIdx, blkIdx int }
	var cacheable []blockPos
	for msgIdx, msg := range messages {
		for blkIdx, blk := range msg.Content {
			if isCacheableBlock(blk) {
				cacheable = append(cacheable, blockPos{msgIdx: msgIdx, blkIdx: blkIdx})
			}
		}
	}
	if len(cacheable) >= 2 {
		target := cacheable[len(cacheable)-2]
		if blkMap, ok := messages[target.msgIdx].Content[target.blkIdx].(map[string]any); ok && blkMap != nil && !hasCacheControl(blkMap) {
			blkMap["cache_control"] = map[string]any{"type": ephemeral["type"]}
		}
	}
}

func validateAnthropicCacheControl(raw json.RawMessage, contextPath string) error {
	if isJSONNull(raw) {
		return fmt.Errorf("%s must be an object", contextPath)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return fmt.Errorf("%s must be an object", contextPath)
	}
	if err := checkCaseSpelling(obj, "type", "ttl"); err != nil {
		return err
	}
	for k := range obj {
		if k != "type" && k != "ttl" {
			return fmt.Errorf("unsupported %s field %q", contextPath, k)
		}
	}
	kind, err := parseString(obj["type"], contextPath+".type")
	if err != nil || kind != "ephemeral" {
		return fmt.Errorf("%s.type must be \"ephemeral\"", contextPath)
	}
	if rawTTL, hasTTL := obj["ttl"]; hasTTL {
		ttl, err := parseString(rawTTL, contextPath+".ttl")
		if err != nil || (ttl != "5m" && ttl != "1h") {
			return fmt.Errorf("%s.ttl must be \"5m\" or \"1h\"", contextPath)
		}
	}
	return nil
}
