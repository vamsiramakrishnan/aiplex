package api

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

// quotaDisallowedAnthropicBeta rejects beta flags that activate server-billed
// container or MCP execution whose non-token charges are not metered by a
// token profile. Client-side tool, caching, thinking, and context betas pass
// (subject to the surface's own anthropic_betas allowlist).
func quotaDisallowedAnthropicBeta(values []string) bool {
	for _, raw := range values {
		for _, part := range strings.Split(raw, ",") {
			beta := strings.ToLower(strings.TrimSpace(part))
			if strings.HasPrefix(beta, "code-execution") || strings.HasPrefix(beta, "mcp-client") || strings.HasPrefix(beta, "files-api") {
				return true
			}
		}
	}
	return false
}

func quotaAgenticTextOutput(binding QuotaBinding, body []byte) (int64, error) {
	switch binding.Profile {
	case quotaProfileGeminiAgentic:
		return quotaGeminiAgenticOutput(binding, body)
	case quotaProfileAnthropicAgentic:
		return quotaAnthropicAgenticOutput(binding, body)
	case quotaProfileOpenAIAgentic:
		return quotaOpenAIAgenticOutput(binding, body)
	case quotaProfileBedrockConverseAgentic:
		writes, _ := quotaBindingCacheWrites(binding)
		return quotaConverseAgenticOutput(body, len(writes) > 0)
	default:
		return 0, fmt.Errorf("unsupported agentic profile")
	}
}

func quotaNoCamelSnakeDuplicates(object map[string]json.RawMessage, pairs ...[2]string) error {
	for _, pair := range pairs {
		if object[pair[0]] != nil && object[pair[1]] != nil {
			return fmt.Errorf("ambiguous %s / %s spelling", pair[0], pair[1])
		}
	}
	return nil
}

// quotaGeminiAgenticOutput bounds multi-turn Gemini / Antigravity / Gemini CLI
// agentic requests: function declarations, function calls/responses, thoughts,
// structured schemas, and cached content are permitted; server-side grounding
// and code-execution tools and external file URIs are refused.
func quotaGeminiAgenticOutput(binding QuotaBinding, body []byte) (int64, error) {
	object, err := quotaJSONObject(body)
	if err != nil {
		return 0, err
	}
	if !quotaOnlyFields(object,
		"contents",
		"systemInstruction", "system_instruction",
		"generationConfig", "generation_config",
		"safetySettings", "safety_settings",
		"tools",
		"toolConfig", "tool_config",
		"cachedContent", "cached_content",
		"labels",
		"model",
		"aicode", "entitlement",
	) {
		return 0, fmt.Errorf("unsupported Gemini agentic exposure feature")
	}
	if err = quotaNoCamelSnakeDuplicates(object,
		[2]string{"systemInstruction", "system_instruction"},
		[2]string{"generationConfig", "generation_config"},
		[2]string{"safetySettings", "safety_settings"},
		[2]string{"toolConfig", "tool_config"},
		[2]string{"cachedContent", "cached_content"},
	); err != nil {
		return 0, err
	}
	if raw := object["model"]; raw != nil && !quotaTextValue(raw) {
		return 0, fmt.Errorf("invalid model field")
	}
	for _, ccKey := range []string{"cachedContent", "cached_content"} {
		if raw := object[ccKey]; raw != nil && !quotaTextValue(raw) {
			return 0, fmt.Errorf("invalid cachedContent")
		}
	}
	if raw := object["labels"]; raw != nil {
		var labels map[string]string
		if isJSONNull(raw) || json.Unmarshal(raw, &labels) != nil || len(labels) > 64 {
			return 0, fmt.Errorf("invalid labels")
		}
	}
	if err = quotaBusinessAICodeEnvelope(object, binding.Model); err != nil {
		return 0, err
	}
	var contents []json.RawMessage
	if isJSONNull(object["contents"]) || json.Unmarshal(object["contents"], &contents) != nil || len(contents) == 0 || len(contents) > 4096 {
		return 0, fmt.Errorf("bounded agentic contents required")
	}
	for _, item := range contents {
		if err := quotaGeminiAgenticContent(item, false); err != nil {
			return 0, err
		}
	}
	for _, sysKey := range []string{"systemInstruction", "system_instruction"} {
		if raw := object[sysKey]; raw != nil {
			if err := quotaGeminiAgenticContent(raw, true); err != nil {
				return 0, err
			}
		}
	}
	for _, ssKey := range []string{"safetySettings", "safety_settings"} {
		if raw := object[ssKey]; raw != nil {
			var settings []map[string]json.RawMessage
			if isJSONNull(raw) || json.Unmarshal(raw, &settings) != nil || len(settings) > 16 {
				return 0, fmt.Errorf("invalid safetySettings")
			}
			for _, setting := range settings {
				if setting == nil || !quotaOnlyFields(setting, "category", "threshold") {
					return 0, fmt.Errorf("unsupported safetySettings")
				}
				for _, value := range setting {
					var text string
					if !quotaTextValue(value) || json.Unmarshal(value, &text) != nil || !quotaText(text, true) {
						return 0, fmt.Errorf("invalid safetySetting")
					}
				}
			}
		}
	}
	if raw := object["tools"]; raw != nil {
		var tools []map[string]json.RawMessage
		if isJSONNull(raw) || json.Unmarshal(raw, &tools) != nil || len(tools) > 256 {
			return 0, fmt.Errorf("bounded Gemini tool declarations required")
		}
		for _, tool := range tools {
			if tool == nil || !quotaOnlyFields(tool, "functionDeclarations", "function_declarations") {
				return 0, fmt.Errorf("server-executed Gemini tools are not metered by token profiles")
			}
			if err := quotaNoCamelSnakeDuplicates(tool, [2]string{"functionDeclarations", "function_declarations"}); err != nil {
				return 0, err
			}
			for _, fdKey := range []string{"functionDeclarations", "function_declarations"} {
				if fdRaw := tool[fdKey]; fdRaw != nil && isJSONNull(fdRaw) {
					return 0, fmt.Errorf("invalid Gemini functionDeclarations")
				}
			}
		}
	}
	for _, tcKey := range []string{"toolConfig", "tool_config"} {
		if raw := object[tcKey]; raw != nil {
			var tc map[string]json.RawMessage
			if isJSONNull(raw) || json.Unmarshal(raw, &tc) != nil || tc == nil || !quotaOnlyFields(tc, "functionCallingConfig", "function_calling_config") {
				return 0, fmt.Errorf("unsupported Gemini toolConfig")
			}
			if err := quotaNoCamelSnakeDuplicates(tc, [2]string{"functionCallingConfig", "function_calling_config"}); err != nil {
				return 0, err
			}
			for _, fccKey := range []string{"functionCallingConfig", "function_calling_config"} {
				if fccRaw := tc[fccKey]; fccRaw != nil && isJSONNull(fccRaw) {
					return 0, fmt.Errorf("invalid Gemini functionCallingConfig")
				}
			}
		}
	}
	genRaw := object["generationConfig"]
	if genRaw == nil {
		genRaw = object["generation_config"]
	}
	var generation map[string]json.RawMessage
	if isJSONNull(genRaw) || json.Unmarshal(genRaw, &generation) != nil || generation == nil {
		return 0, fmt.Errorf("explicit generationConfig required")
	}
	if !quotaOnlyFields(generation,
		"maxOutputTokens", "max_output_tokens",
		"candidateCount", "candidate_count",
		"thinkingConfig", "thinking_config",
		"temperature", "topP", "top_p", "topK", "top_k",
		"seed", "stopSequences", "stop_sequences",
		"responseMimeType", "response_mime_type",
		"responseSchema", "response_schema",
		"responseJsonSchema", "response_json_schema",
		"responseModalities", "response_modalities",
		"presencePenalty", "presence_penalty",
		"frequencyPenalty", "frequency_penalty",
	) {
		return 0, fmt.Errorf("unsupported Gemini generationConfig field")
	}
	if err = quotaNoCamelSnakeDuplicates(generation,
		[2]string{"maxOutputTokens", "max_output_tokens"},
		[2]string{"candidateCount", "candidate_count"},
		[2]string{"thinkingConfig", "thinking_config"},
		[2]string{"topP", "top_p"},
		[2]string{"topK", "top_k"},
		[2]string{"stopSequences", "stop_sequences"},
		[2]string{"responseMimeType", "response_mime_type"},
		[2]string{"responseSchema", "response_schema"},
		[2]string{"responseJsonSchema", "response_json_schema"},
		[2]string{"responseModalities", "response_modalities"},
		[2]string{"presencePenalty", "presence_penalty"},
		[2]string{"frequencyPenalty", "frequency_penalty"},
	); err != nil {
		return 0, err
	}
	outRaw := generation["maxOutputTokens"]
	if outRaw == nil {
		outRaw = generation["max_output_tokens"]
	}
	output, err := quotaPositiveInteger(outRaw)
	if err != nil {
		return 0, err
	}
	for _, candKey := range []string{"candidateCount", "candidate_count"} {
		if raw := generation[candKey]; raw != nil {
			v, e := quotaPositiveInteger(raw)
			if e != nil || v != 1 {
				return 0, fmt.Errorf("only one candidate is supported")
			}
		}
	}
	for _, mimeKey := range []string{"responseMimeType", "response_mime_type"} {
		if raw := generation[mimeKey]; raw != nil {
			var value string
			if isJSONNull(raw) || json.Unmarshal(raw, &value) != nil || (value != "text/plain" && value != "application/json") {
				return 0, fmt.Errorf("text responseMimeType required")
			}
		}
	}
	for _, modKey := range []string{"responseModalities", "response_modalities"} {
		if raw := generation[modKey]; raw != nil {
			var values []string
			if isJSONNull(raw) || json.Unmarshal(raw, &values) != nil || len(values) != 1 || values[0] != "TEXT" {
				return 0, fmt.Errorf("TEXT response modality required")
			}
		}
	}
	for _, schemaKey := range []string{"responseSchema", "response_schema", "responseJsonSchema", "response_json_schema"} {
		if raw := generation[schemaKey]; raw != nil && isJSONNull(raw) {
			return 0, fmt.Errorf("invalid response schema")
		}
	}
	for _, thinkKey := range []string{"thinkingConfig", "thinking_config"} {
		if raw := generation[thinkKey]; raw != nil {
			var thinking map[string]json.RawMessage
			if isJSONNull(raw) || json.Unmarshal(raw, &thinking) != nil || thinking == nil || !quotaOnlyFields(thinking, "thinkingBudget", "thinking_budget", "includeThoughts", "include_thoughts") {
				return 0, fmt.Errorf("unsupported thinkingConfig")
			}
			if err := quotaNoCamelSnakeDuplicates(thinking,
				[2]string{"thinkingBudget", "thinking_budget"},
				[2]string{"includeThoughts", "include_thoughts"},
			); err != nil {
				return 0, err
			}
			for _, bKey := range []string{"thinkingBudget", "thinking_budget"} {
				if bRaw := thinking[bKey]; bRaw != nil {
					var value int64
					if isJSONNull(bRaw) || json.Unmarshal(bRaw, &value) != nil || value < 0 || value > output {
						return 0, fmt.Errorf("thinking budget exceeds protected output exposure")
					}
				}
			}
			for _, incKey := range []string{"includeThoughts", "include_thoughts"} {
				if incRaw := thinking[incKey]; incRaw != nil {
					var value bool
					if isJSONNull(incRaw) || json.Unmarshal(incRaw, &value) != nil {
						return 0, fmt.Errorf("invalid includeThoughts")
					}
				}
			}
		}
	}
	for _, key := range []string{"temperature", "topP", "top_p"} {
		if raw := generation[key]; raw != nil {
			var value float64
			maximum := 2.0
			if key != "temperature" {
				maximum = 1.0
			}
			if isJSONNull(raw) || json.Unmarshal(raw, &value) != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > maximum {
				return 0, fmt.Errorf("invalid sampling configuration")
			}
		}
	}
	for _, topKKey := range []string{"topK", "top_k"} {
		if raw := generation[topKKey]; raw != nil {
			v, e := quotaPositiveInteger(raw)
			if e != nil || v > 1000 {
				return 0, fmt.Errorf("invalid topK")
			}
		}
	}
	if raw := generation["seed"]; raw != nil {
		var value int32
		if isJSONNull(raw) || json.Unmarshal(raw, &value) != nil {
			return 0, fmt.Errorf("invalid seed")
		}
	}
	for _, stopKey := range []string{"stopSequences", "stop_sequences"} {
		if raw := generation[stopKey]; raw != nil {
			var values []string
			if isJSONNull(raw) || json.Unmarshal(raw, &values) != nil || len(values) > 16 {
				return 0, fmt.Errorf("invalid stopSequences")
			}
			for _, v := range values {
				if len(v) > 1024 {
					return 0, fmt.Errorf("oversized stop sequence")
				}
			}
		}
	}
	for _, penKey := range []string{"presencePenalty", "presence_penalty", "frequencyPenalty", "frequency_penalty"} {
		if raw := generation[penKey]; raw != nil {
			var value float64
			if isJSONNull(raw) || json.Unmarshal(raw, &value) != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < -2.0 || value > 2.0 {
				return 0, fmt.Errorf("invalid penalty configuration")
			}
		}
	}
	return output, nil
}

func quotaGeminiAgenticContent(raw json.RawMessage, system bool) error {
	var content map[string]json.RawMessage
	if isJSONNull(raw) || json.Unmarshal(raw, &content) != nil || content == nil || !quotaOnlyFields(content, "role", "parts") {
		return fmt.Errorf("invalid Gemini content object")
	}
	if roleRaw := content["role"]; roleRaw != nil {
		var role string
		if isJSONNull(roleRaw) || json.Unmarshal(roleRaw, &role) != nil {
			return fmt.Errorf("invalid Gemini content role")
		}
		if system {
			if role != "system" && role != "user" {
				return fmt.Errorf("invalid systemInstruction role")
			}
		} else if role != "user" && role != "model" && role != "function" && role != "tool" {
			return fmt.Errorf("unsupported Gemini conversation role")
		}
	}
	var parts []map[string]json.RawMessage
	if isJSONNull(content["parts"]) || json.Unmarshal(content["parts"], &parts) != nil || len(parts) == 0 || len(parts) > 2048 {
		return fmt.Errorf("bounded Gemini parts required")
	}
	for _, part := range parts {
		if part == nil || !quotaOnlyFields(part,
			"text",
			"functionCall", "function_call",
			"functionResponse", "function_response",
			"thought",
			"thoughtSignature", "thought_signature",
		) {
			return fmt.Errorf("external media or server-tool parts are unsupported")
		}
		if err := quotaNoCamelSnakeDuplicates(part,
			[2]string{"functionCall", "function_call"},
			[2]string{"functionResponse", "function_response"},
			[2]string{"thoughtSignature", "thought_signature"},
		); err != nil {
			return err
		}
		if part["text"] == nil && part["functionCall"] == nil && part["function_call"] == nil && part["functionResponse"] == nil && part["function_response"] == nil {
			return fmt.Errorf("empty Gemini content part")
		}
		if part["text"] != nil && !quotaTextValue(part["text"]) {
			return fmt.Errorf("invalid Gemini text part")
		}
		if part["thought"] != nil {
			var b bool
			if isJSONNull(part["thought"]) || json.Unmarshal(part["thought"], &b) != nil {
				return fmt.Errorf("invalid Gemini thought flag")
			}
		}
		for _, tsKey := range []string{"thoughtSignature", "thought_signature"} {
			if part[tsKey] != nil && !quotaTextValue(part[tsKey]) {
				return fmt.Errorf("invalid Gemini thoughtSignature")
			}
		}
		for _, fcKey := range []string{"functionCall", "function_call"} {
			if fcRaw := part[fcKey]; fcRaw != nil {
				var fc map[string]json.RawMessage
				if isJSONNull(fcRaw) || json.Unmarshal(fcRaw, &fc) != nil || fc == nil || !quotaTextValue(fc["name"]) {
					return fmt.Errorf("invalid Gemini functionCall")
				}
			}
		}
		for _, frKey := range []string{"functionResponse", "function_response"} {
			if frRaw := part[frKey]; frRaw != nil {
				var fr map[string]json.RawMessage
				if isJSONNull(frRaw) || json.Unmarshal(frRaw, &fr) != nil || fr == nil || !quotaOnlyFields(fr, "id", "name", "response", "parts", "willContinue", "will_continue", "scheduling") {
					return fmt.Errorf("invalid Gemini functionResponse")
				}
				if err := quotaNoCamelSnakeDuplicates(fr, [2]string{"willContinue", "will_continue"}); err != nil {
					return err
				}
				if !quotaTextValue(fr["name"]) || fr["response"] == nil || isJSONNull(fr["response"]) {
					return fmt.Errorf("invalid Gemini functionResponse payload")
				}
				if nestedRaw := fr["parts"]; nestedRaw != nil {
					var nested []map[string]json.RawMessage
					if isJSONNull(nestedRaw) || json.Unmarshal(nestedRaw, &nested) != nil || len(nested) > 256 {
						return fmt.Errorf("bounded Gemini functionResponse parts required")
					}
					for _, np := range nested {
						if !quotaOnlyFields(np, "text") || !quotaTextValue(np["text"]) {
							return fmt.Errorf("multimodal Gemini functionResponse parts are not supported in text profile")
						}
					}
				}
			}
		}
	}
	return nil
}

// quotaAnthropicAgenticOutput bounds Claude Code / Anthropic Messages agentic
// requests across 1P Anthropic, Vertex rawPredict, Bedrock Invoke/Mantle, and
// Azure AI Foundry.
func quotaAnthropicAgenticOutput(binding QuotaBinding, body []byte) (int64, error) {
	object, err := quotaJSONObject(body)
	if err != nil {
		return 0, err
	}
	if raw := object["model"]; raw != nil {
		var model string
		if json.Unmarshal(raw, &model) != nil || model != binding.Model {
			return 0, fmt.Errorf("model must match bound selection")
		}
	}
	if !quotaOnlyFields(object,
		"model", "messages", "system", "max_tokens", "stream",
		"anthropic_version", "temperature", "top_p", "top_k", "stop_sequences",
		"thinking", "cache_control", "tools", "tool_choice",
		"metadata", "output_config", "context_management",
	) {
		return 0, fmt.Errorf("unsupported Anthropic agentic field")
	}
	writes, _ := quotaBindingCacheWrites(binding)
	cache := len(writes) > 0
	if raw := object["cache_control"]; raw != nil && (!cache || !quotaAnthropicCacheControl(raw)) {
		return 0, fmt.Errorf("cache controls require metered cache writes")
	}
	if raw := object["system"]; raw != nil && !quotaTextValue(raw) && !quotaAnthropicAgenticSystemBlocks(raw, cache) {
		return 0, fmt.Errorf("bounded text system prompt required")
	}
	var messages []map[string]json.RawMessage
	if json.Unmarshal(object["messages"], &messages) != nil || len(messages) == 0 || len(messages) > 4096 {
		return 0, fmt.Errorf("bounded Anthropic messages required")
	}
	for _, m := range messages {
		var role string
		if !quotaOnlyFields(m, "role", "content") || json.Unmarshal(m["role"], &role) != nil || (role != "user" && role != "assistant") {
			return 0, fmt.Errorf("valid Anthropic message role required")
		}
		if !quotaTextValue(m["content"]) && !quotaAnthropicAgenticBlocks(m["content"], cache) {
			return 0, fmt.Errorf("unsupported Anthropic content block")
		}
	}
	if raw := object["tools"]; raw != nil {
		if err := quotaAnthropicAgenticTools(raw, cache); err != nil {
			return 0, err
		}
	}
	maximum, err := quotaPositiveInteger(object["max_tokens"])
	if err != nil {
		return 0, err
	}
	if raw := object["thinking"]; raw != nil {
		var thinking map[string]json.RawMessage
		var kind string
		if json.Unmarshal(raw, &thinking) != nil || !quotaOnlyFields(thinking, "type", "budget_tokens") || json.Unmarshal(thinking["type"], &kind) != nil {
			return 0, fmt.Errorf("bounded thinking required")
		}
		switch kind {
		case "enabled":
			n, e := quotaPositiveInteger(thinking["budget_tokens"])
			if e != nil || n > maximum {
				return 0, fmt.Errorf("thinking exceeds output bound")
			}
		case "disabled", "adaptive":
			if thinking["budget_tokens"] != nil {
				return 0, fmt.Errorf("budget_tokens applies only to enabled thinking")
			}
		default:
			return 0, fmt.Errorf("unsupported thinking mode")
		}
	}
	return maximum, nil
}

func quotaAnthropicAgenticSystemBlocks(raw json.RawMessage, cache bool) bool {
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil || len(blocks) == 0 || len(blocks) > 1024 {
		return false
	}
	for _, block := range blocks {
		var kind string
		if !quotaOnlyFields(block, "type", "text", "cache_control") || json.Unmarshal(block["type"], &kind) != nil || kind != "text" || !quotaTextValue(block["text"]) {
			return false
		}
		if block["cache_control"] != nil && (!cache || !quotaAnthropicCacheControl(block["cache_control"])) {
			return false
		}
	}
	return true
}

func quotaAnthropicAgenticBlocks(raw json.RawMessage, cache bool) bool {
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil || len(blocks) == 0 || len(blocks) > 2048 {
		return false
	}
	for _, block := range blocks {
		var kind string
		if json.Unmarshal(block["type"], &kind) != nil {
			return false
		}
		if block["cache_control"] != nil && (!cache || !quotaAnthropicCacheControl(block["cache_control"])) {
			return false
		}
		switch kind {
		case "text":
			if !quotaOnlyFields(block, "type", "text", "cache_control", "citations") || !quotaTextValue(block["text"]) {
				return false
			}
		case "tool_use":
			if !quotaOnlyFields(block, "type", "id", "name", "input", "cache_control") || !quotaTextValue(block["id"]) || !quotaTextValue(block["name"]) || block["input"] == nil {
				return false
			}
		case "tool_result":
			if !quotaOnlyFields(block, "type", "tool_use_id", "content", "is_error", "cache_control") || !quotaTextValue(block["tool_use_id"]) {
				return false
			}
			if c := block["content"]; c != nil && !quotaTextValue(c) && !quotaAnthropicAgenticBlocks(c, cache) {
				return false
			}
		case "thinking":
			if !quotaOnlyFields(block, "type", "thinking", "signature") || !quotaTextValue(block["thinking"]) {
				return false
			}
		case "redacted_thinking":
			if !quotaOnlyFields(block, "type", "data") || !quotaTextValue(block["data"]) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func quotaAnthropicAgenticTools(raw json.RawMessage, cache bool) error {
	var tools []map[string]json.RawMessage
	if json.Unmarshal(raw, &tools) != nil || len(tools) > 256 {
		return fmt.Errorf("bounded Anthropic tools required")
	}
	for _, tool := range tools {
		if !quotaOnlyFields(tool, "type", "name", "description", "input_schema", "cache_control", "strict") {
			return fmt.Errorf("unsupported Anthropic tool field")
		}
		if tool["cache_control"] != nil && (!cache || !quotaAnthropicCacheControl(tool["cache_control"])) {
			return fmt.Errorf("tool cache_control requires metered cache writes")
		}
		var kind string
		if tool["type"] != nil {
			if json.Unmarshal(tool["type"], &kind) != nil {
				return fmt.Errorf("invalid Anthropic tool type")
			}
		}
		if kind != "" && kind != "custom" {
			return fmt.Errorf("server-executed Anthropic tools are not metered by token profiles")
		}
		if !quotaTextValue(tool["name"]) || tool["input_schema"] == nil {
			return fmt.Errorf("Anthropic custom tool requires name and input_schema")
		}
	}
	return nil
}

// quotaOpenAIAgenticOutput bounds Codex / OpenAI Responses (HTTP & WebSocket)
// and Chat Completions agentic requests across 1P OpenAI, Azure OpenAI, and
// OpenAI-compatible surfaces.
func quotaOpenAIAgenticOutput(binding QuotaBinding, body []byte) (int64, error) {
	object, err := quotaJSONObject(body)
	if err != nil {
		return 0, err
	}
	if binding.OperationID == "openai.v1.responses-websocket" {
		var kind string
		if json.Unmarshal(object["type"], &kind) != nil || kind != "response.create" {
			return 0, fmt.Errorf("one response.create event required")
		}
		delete(object, "type")
		delete(object, "event_id")
	}
	if raw := object["model"]; raw != nil {
		var model string
		if json.Unmarshal(raw, &model) != nil || model != binding.Model {
			return 0, fmt.Errorf("model must match bound selection")
		}
	}
	if !quotaFalse(object, "background", false) {
		return 0, fmt.Errorf("background work is not bounded by this exchange")
	}
	if raw := object["stream"]; raw != nil {
		var stream bool
		if json.Unmarshal(raw, &stream) != nil {
			return 0, fmt.Errorf("invalid stream selection")
		}
	}
	writes, _ := quotaBindingCacheWrites(binding)
	cache := len(writes) > 0
	if raw := object["prompt_cache_key"]; raw != nil && (!cache || !quotaTextValue(raw)) {
		return 0, fmt.Errorf("prompt cache key requires metered cache writes")
	}
	if raw := object["prompt_cache_options"]; raw != nil {
		var options map[string]json.RawMessage
		if !cache || json.Unmarshal(raw, &options) != nil || !quotaOnlyFields(options, "mode", "ttl") {
			return 0, fmt.Errorf("prompt cache options require metered cache writes")
		}
	}
	delete(object, "prompt_cache_key")
	delete(object, "prompt_cache_options")
	if raw := object["service_tier"]; raw != nil {
		var tier string
		if json.Unmarshal(raw, &tier) != nil || (tier != "auto" && tier != "default") {
			return 0, fmt.Errorf("non-standard service_tier requires its own price profile")
		}
	}

	if modelapi.ResponsesOperation(binding.OperationID) || binding.OperationID == "openai.v1.responses-websocket" {
		if !quotaOnlyFields(object,
			"model", "input", "instructions", "max_output_tokens",
			"stream", "store", "background", "previous_response_id", "include",
			"tools", "tool_choice", "parallel_tool_calls",
			"temperature", "top_p", "reasoning", "text",
			"truncation", "metadata", "user", "safety_identifier", "service_tier",
		) {
			return 0, fmt.Errorf("unsupported OpenAI Responses agentic field")
		}
		if !quotaOpenAIResponsesInput(object["input"]) {
			return 0, fmt.Errorf("bounded OpenAI Responses input required")
		}
		if raw := object["instructions"]; raw != nil && !quotaTextValue(raw) {
			return 0, fmt.Errorf("inline instructions required")
		}
		if raw := object["tools"]; raw != nil {
			if err := quotaOpenAIAgenticTools(raw); err != nil {
				return 0, err
			}
		}
		return quotaPositiveInteger(object["max_output_tokens"])
	}

	if !quotaOnlyFields(object,
		"model", "messages", "max_completion_tokens", "max_tokens",
		"stream", "stream_options", "n", "temperature", "top_p", "seed", "stop",
		"reasoning_effort", "store", "tools", "tool_choice", "parallel_tool_calls",
		"response_format", "metadata", "user", "safety_identifier", "service_tier",
	) {
		return 0, fmt.Errorf("unsupported OpenAI chat agentic field")
	}
	if !quotaOpenAIChatAgenticMessages(object["messages"]) {
		return 0, fmt.Errorf("bounded OpenAI chat messages required")
	}
	if raw := object["tools"]; raw != nil {
		if err := quotaOpenAIAgenticTools(raw); err != nil {
			return 0, err
		}
	}
	if raw := object["n"]; raw != nil {
		n, e := quotaPositiveInteger(raw)
		if e != nil || n != 1 {
			return 0, fmt.Errorf("one completion required")
		}
	}
	var streaming bool
	_ = json.Unmarshal(object["stream"], &streaming)
	if streaming {
		var options map[string]json.RawMessage
		var usage bool
		if json.Unmarshal(object["stream_options"], &options) != nil || !quotaOnlyFields(options, "include_usage") || json.Unmarshal(options["include_usage"], &usage) != nil || !usage {
			return 0, fmt.Errorf("streaming chat requires final usage")
		}
	}
	outRaw := object["max_completion_tokens"]
	if other := object["max_tokens"]; other != nil {
		if outRaw != nil {
			return 0, fmt.Errorf("ambiguous output token cap")
		}
		outRaw = other
	}
	return quotaPositiveInteger(outRaw)
}

func quotaOpenAIResponsesInput(raw json.RawMessage) bool {
	if raw == nil {
		return false
	}
	if quotaTextValue(raw) {
		return true
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(raw, &items) != nil || len(items) == 0 || len(items) > 4096 {
		return false
	}
	for _, item := range items {
		var kind string
		if item["type"] != nil && json.Unmarshal(item["type"], &kind) != nil {
			return false
		}
		switch kind {
		case "", "message":
			var role string
			if json.Unmarshal(item["role"], &role) != nil || (role != "user" && role != "system" && role != "developer" && role != "assistant") {
				return false
			}
			if !quotaTextValue(item["content"]) && !quotaOpenAIResponsesContentParts(item["content"]) {
				return false
			}
		case "function_call":
			if !quotaTextValue(item["call_id"]) || !quotaTextValue(item["name"]) || !quotaTextValue(item["arguments"]) {
				return false
			}
		case "function_call_output":
			if !quotaTextValue(item["call_id"]) || (!quotaTextValue(item["output"]) && !quotaOpenAIResponsesContentParts(item["output"])) {
				return false
			}
		case "reasoning":
		default:
			return false
		}
	}
	return true
}

func quotaOpenAIResponsesContentParts(raw json.RawMessage) bool {
	var parts []map[string]json.RawMessage
	if json.Unmarshal(raw, &parts) != nil || len(parts) == 0 || len(parts) > 2048 {
		return false
	}
	for _, p := range parts {
		var kind string
		if json.Unmarshal(p["type"], &kind) != nil {
			return false
		}
		if (kind != "input_text" && kind != "output_text" && kind != "text" && kind != "refusal") || (kind != "refusal" && !quotaTextValue(p["text"])) {
			return false
		}
	}
	return true
}

func quotaOpenAIChatAgenticMessages(raw json.RawMessage) bool {
	var messages []map[string]json.RawMessage
	if json.Unmarshal(raw, &messages) != nil || len(messages) == 0 || len(messages) > 4096 {
		return false
	}
	for _, m := range messages {
		if !quotaOnlyFields(m, "role", "content", "name", "tool_calls", "tool_call_id", "refusal") {
			return false
		}
		var role string
		if json.Unmarshal(m["role"], &role) != nil || (role != "user" && role != "system" && role != "developer" && role != "assistant" && role != "tool") {
			return false
		}
		if c := m["content"]; c != nil && string(c) != "null" && !quotaTextValue(c) && !quotaOpenAIResponsesContentParts(c) {
			return false
		}
	}
	return true
}

func quotaOpenAIAgenticTools(raw json.RawMessage) error {
	var tools []map[string]json.RawMessage
	if json.Unmarshal(raw, &tools) != nil || len(tools) > 256 {
		return fmt.Errorf("bounded OpenAI tools required")
	}
	for _, tool := range tools {
		var kind string
		if json.Unmarshal(tool["type"], &kind) != nil {
			return fmt.Errorf("invalid OpenAI tool type")
		}
		if kind != "function" && kind != "custom" {
			return fmt.Errorf("server-executed OpenAI tool %q is not metered by token profiles", kind)
		}
	}
	return nil
}

func quotaConverseToolResult(raw json.RawMessage) bool {
	var tr map[string]json.RawMessage
	if json.Unmarshal(raw, &tr) != nil || tr == nil || !quotaOnlyFields(tr, "toolUseId", "content", "status") || !quotaTextValue(tr["toolUseId"]) {
		return false
	}
	if statusRaw := tr["status"]; statusRaw != nil {
		var status string
		if json.Unmarshal(statusRaw, &status) != nil || (status != "success" && status != "error") {
			return false
		}
	}
	if contentRaw := tr["content"]; contentRaw != nil {
		var items []map[string]json.RawMessage
		if json.Unmarshal(contentRaw, &items) != nil || len(items) == 0 || len(items) > 2048 {
			return false
		}
		for _, item := range items {
			if len(item) != 1 {
				return false
			}
			switch {
			case item["text"] != nil:
				if !quotaTextValue(item["text"]) {
					return false
				}
			case item["json"] != nil:
			default:
				return false
			}
		}
	}
	return true
}

// quotaConverseAgenticOutput bounds Bedrock Converse / ConverseStream agentic
// requests with client toolConfig, toolUse/toolResult blocks, reasoningContent,
// and optional cachePoint blocks.
func quotaConverseAgenticOutput(body []byte, cache bool) (int64, error) {
	object, err := quotaJSONObject(body)
	if err != nil {
		return 0, err
	}
	if !quotaOnlyFields(object, "messages", "system", "inferenceConfig", "toolConfig", "additionalModelRequestFields", "requestMetadata") {
		return 0, fmt.Errorf("unsupported Converse agentic feature")
	}
	if tcRaw := object["toolConfig"]; tcRaw != nil {
		var tc map[string]json.RawMessage
		if json.Unmarshal(tcRaw, &tc) != nil || tc == nil || !quotaOnlyFields(tc, "tools", "toolChoice") {
			return 0, fmt.Errorf("unsupported Converse toolConfig")
		}
		var tools []map[string]json.RawMessage
		if json.Unmarshal(tc["tools"], &tools) != nil || len(tools) == 0 || len(tools) > 256 {
			return 0, fmt.Errorf("bounded Converse toolConfig.tools required")
		}
		for _, tool := range tools {
			var spec map[string]json.RawMessage
			if len(tool) != 1 || tool["toolSpec"] == nil || json.Unmarshal(tool["toolSpec"], &spec) != nil || !quotaOnlyFields(spec, "name", "description", "inputSchema") || !quotaTextValue(spec["name"]) {
				return 0, fmt.Errorf("only client toolSpec declarations are metered in Converse agentic profile")
			}
		}
	}
	blocks := func(raw json.RawMessage, allowTools bool) bool {
		var items []map[string]json.RawMessage
		if json.Unmarshal(raw, &items) != nil || len(items) == 0 || len(items) > 2048 {
			return false
		}
		for _, item := range items {
			if len(item) != 1 {
				return false
			}
			switch {
			case item["text"] != nil:
				if !quotaTextValue(item["text"]) {
					return false
				}
			case item["cachePoint"] != nil:
				var fields map[string]json.RawMessage
				var kind, ttl string
				if !cache || json.Unmarshal(item["cachePoint"], &fields) != nil || !quotaOnlyFields(fields, "type", "ttl") || json.Unmarshal(fields["type"], &kind) != nil || kind != "default" {
					return false
				}
				if fields["ttl"] != nil && (json.Unmarshal(fields["ttl"], &ttl) != nil || (ttl != "5m" && ttl != "1h")) {
					return false
				}
			case allowTools && item["toolUse"] != nil:
				var tu map[string]json.RawMessage
				if json.Unmarshal(item["toolUse"], &tu) != nil || !quotaOnlyFields(tu, "toolUseId", "name", "input") || !quotaTextValue(tu["toolUseId"]) || !quotaTextValue(tu["name"]) || tu["input"] == nil {
					return false
				}
			case allowTools && item["toolResult"] != nil:
				if !quotaConverseToolResult(item["toolResult"]) {
					return false
				}
			case allowTools && item["reasoningContent"] != nil:
			default:
				return false
			}
		}
		return true
	}
	var messages []map[string]json.RawMessage
	if json.Unmarshal(object["messages"], &messages) != nil || len(messages) == 0 || len(messages) > 4096 {
		return 0, fmt.Errorf("bounded Converse messages required")
	}
	for _, m := range messages {
		var role string
		if !quotaOnlyFields(m, "role", "content") || json.Unmarshal(m["role"], &role) != nil || (role != "user" && role != "assistant") || !blocks(m["content"], true) {
			return 0, fmt.Errorf("valid Converse agentic messages required")
		}
	}
	if raw := object["system"]; raw != nil && !blocks(raw, false) {
		return 0, fmt.Errorf("bounded Converse system prompt required")
	}
	var config map[string]json.RawMessage
	if json.Unmarshal(object["inferenceConfig"], &config) != nil || !quotaOnlyFields(config, "maxTokens", "temperature", "topP", "stopSequences") {
		return 0, fmt.Errorf("explicit Converse inferenceConfig required")
	}
	output, err := quotaPositiveInteger(config["maxTokens"])
	if err != nil {
		return 0, err
	}
	if extra := object["additionalModelRequestFields"]; extra != nil {
		var add map[string]json.RawMessage
		if json.Unmarshal(extra, &add) != nil || !quotaOnlyFields(add, "thinking", "anthropic_beta", "top_k") {
			return 0, fmt.Errorf("unsupported Converse additionalModelRequestFields")
		}
		if raw := add["anthropic_beta"]; raw != nil {
			var betas []string
			if json.Unmarshal(raw, &betas) != nil || quotaDisallowedAnthropicBeta(betas) {
				return 0, fmt.Errorf("unsupported Converse anthropic_beta")
			}
		}
		if raw := add["thinking"]; raw != nil {
			var thinking map[string]json.RawMessage
			var kind string
			if json.Unmarshal(raw, &thinking) != nil || !quotaOnlyFields(thinking, "type", "budget_tokens") || json.Unmarshal(thinking["type"], &kind) != nil {
				return 0, fmt.Errorf("bounded Converse thinking required")
			}
			if kind == "enabled" {
				n, e := quotaPositiveInteger(thinking["budget_tokens"])
				if e != nil || n > output {
					return 0, fmt.Errorf("Converse thinking exceeds maxTokens")
				}
			} else if kind != "disabled" && kind != "adaptive" {
				return 0, fmt.Errorf("unsupported Converse thinking mode")
			}
		}
	}
	return output, nil
}
