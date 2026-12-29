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
// structured schemas, inline images and PDFs, and cached content are permitted;
// server-side grounding and code-execution tools and external file URIs are refused.
func quotaGeminiAgenticOutput(binding QuotaBinding, body []byte) (int64, error) {
	object, err := quotaJSONObject(body)
	if err != nil {
		return 0, err
	}
	switch binding.OperationID {
	case modelapi.CloudCodePACompleteCodeOperation, modelapi.CloudCodePAGenerateCodeOperation:
		return quotaCloudCodePACodeAgenticOutput(object, binding.Model)
	case modelapi.CloudCodePAGenerateOperation, modelapi.CloudCodePAStreamGenerateOperation:
		object, err = quotaCloudCodePAGenerateUnwrap(object, binding.Model)
		if err != nil {
			return 0, err
		}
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
	if err := quotaGeminiAgenticToolsAndConfig(object); err != nil {
		return 0, err
	}
	return quotaGeminiAgenticGenerationConfig(object)
}

func quotaCloudCodePACodeAgenticOutput(object map[string]json.RawMessage, boundModel string) (int64, error) {
	if !quotaOnlyFields(object,
		"model", "project", "user_prompt_id", "userPromptId",
		"prefix", "suffix", "prompt", "contents",
		"systemInstruction", "system_instruction",
		"generationConfig", "generation_config",
		"completionConfig", "completion_config",
		"additionalContext", "additional_context",
		"tools", "toolConfig", "tool_config",
		"file_path", "filePath", "language",
		"metadata", "labels",
	) {
		return 0, fmt.Errorf("unsupported CloudCodePA agentic code feature")
	}
	if err := quotaNoCamelSnakeDuplicates(object,
		[2]string{"user_prompt_id", "userPromptId"},
		[2]string{"systemInstruction", "system_instruction"},
		[2]string{"generationConfig", "generation_config"},
		[2]string{"completionConfig", "completion_config"},
		[2]string{"additionalContext", "additional_context"},
		[2]string{"toolConfig", "tool_config"},
		[2]string{"file_path", "filePath"},
	); err != nil {
		return 0, err
	}
	if raw := object["model"]; raw != nil && !isJSONNull(raw) {
		var model string
		if !quotaTextValue(raw) || json.Unmarshal(raw, &model) != nil || !quotaText(model, true) {
			return 0, fmt.Errorf("invalid model field")
		}
		if boundModel != "" && model != boundModel {
			return 0, fmt.Errorf("model must match bound selection")
		}
	}
	for _, sKey := range []string{"project", "user_prompt_id", "userPromptId", "file_path", "filePath", "language"} {
		if raw := object[sKey]; raw != nil && !isJSONNull(raw) && !quotaTextValue(raw) {
			return 0, fmt.Errorf("invalid %s field", sKey)
		}
	}
	hasInput := false
	for _, sKey := range []string{"prefix", "prompt"} {
		if raw := object[sKey]; raw != nil && !isJSONNull(raw) {
			if !quotaTextValue(raw) {
				return 0, fmt.Errorf("invalid %s field", sKey)
			}
			hasInput = true
		}
	}
	if raw := object["suffix"]; raw != nil && !isJSONNull(raw) && !quotaTextValue(raw) {
		return 0, fmt.Errorf("invalid suffix field")
	}
	if raw := object["contents"]; raw != nil && !isJSONNull(raw) {
		var contents []json.RawMessage
		if json.Unmarshal(raw, &contents) != nil || len(contents) == 0 || len(contents) > 4096 {
			return 0, fmt.Errorf("bounded agentic contents required")
		}
		for _, item := range contents {
			if err := quotaGeminiAgenticContent(item, false); err != nil {
				return 0, err
			}
		}
		hasInput = true
	}
	if !hasInput {
		return 0, fmt.Errorf("prefix, prompt or contents is required")
	}
	for _, sysKey := range []string{"systemInstruction", "system_instruction"} {
		if raw := object[sysKey]; raw != nil && !isJSONNull(raw) {
			if err := quotaGeminiAgenticContent(raw, true); err != nil {
				return 0, err
			}
		}
	}
	for _, objKey := range []string{"completionConfig", "completion_config", "metadata"} {
		if raw := object[objKey]; raw != nil && !isJSONNull(raw) {
			var m map[string]json.RawMessage
			if json.Unmarshal(raw, &m) != nil || m == nil {
				return 0, fmt.Errorf("%s must be a JSON object", objKey)
			}
		}
	}
	if raw := object["labels"]; raw != nil && !isJSONNull(raw) {
		var labels map[string]string
		if json.Unmarshal(raw, &labels) != nil || len(labels) > 64 {
			return 0, fmt.Errorf("invalid labels")
		}
	}
	for _, ctxKey := range []string{"additionalContext", "additional_context"} {
		if raw := object[ctxKey]; raw != nil && !isJSONNull(raw) {
			var m map[string]json.RawMessage
			var arr []json.RawMessage
			if json.Unmarshal(raw, &m) != nil && json.Unmarshal(raw, &arr) != nil {
				return 0, fmt.Errorf("additionalContext must be a JSON array or object")
			}
		}
	}
	if err := quotaGeminiAgenticToolsAndConfig(object); err != nil {
		return 0, err
	}
	return quotaGeminiAgenticGenerationConfig(object)
}

func quotaGeminiAgenticToolsAndConfig(object map[string]json.RawMessage) error {
	if raw := object["tools"]; raw != nil {
		var tools []map[string]json.RawMessage
		if isJSONNull(raw) || json.Unmarshal(raw, &tools) != nil || len(tools) > 256 {
			return fmt.Errorf("bounded Gemini tool declarations required")
		}
		for _, tool := range tools {
			if tool == nil || !quotaOnlyFields(tool, "functionDeclarations", "function_declarations") {
				return fmt.Errorf("server-executed Gemini tools are not metered by token profiles")
			}
			if err := quotaNoCamelSnakeDuplicates(tool, [2]string{"functionDeclarations", "function_declarations"}); err != nil {
				return err
			}
			for _, fdKey := range []string{"functionDeclarations", "function_declarations"} {
				if fdRaw := tool[fdKey]; fdRaw != nil && isJSONNull(fdRaw) {
					return fmt.Errorf("invalid Gemini functionDeclarations")
				}
			}
		}
	}
	for _, tcKey := range []string{"toolConfig", "tool_config"} {
		if raw := object[tcKey]; raw != nil {
			var tc map[string]json.RawMessage
			if isJSONNull(raw) || json.Unmarshal(raw, &tc) != nil || tc == nil || !quotaOnlyFields(tc, "functionCallingConfig", "function_calling_config") {
				return fmt.Errorf("unsupported Gemini toolConfig")
			}
			if err := quotaNoCamelSnakeDuplicates(tc, [2]string{"functionCallingConfig", "function_calling_config"}); err != nil {
				return err
			}
			for _, fccKey := range []string{"functionCallingConfig", "function_calling_config"} {
				if fccRaw := tc[fccKey]; fccRaw != nil && isJSONNull(fccRaw) {
					return fmt.Errorf("invalid Gemini functionCallingConfig")
				}
			}
		}
	}
	return nil
}

func quotaGeminiAgenticGenerationConfig(object map[string]json.RawMessage) (int64, error) {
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
	if err := quotaNoCamelSnakeDuplicates(generation,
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
			if isJSONNull(raw) || json.Unmarshal(raw, &thinking) != nil || thinking == nil || !quotaOnlyFields(thinking, "thinkingBudget", "thinking_budget", "thinkingLevel", "thinking_level", "includeThoughts", "include_thoughts") {
				return 0, fmt.Errorf("unsupported thinkingConfig")
			}
			if err := quotaNoCamelSnakeDuplicates(thinking,
				[2]string{"thinkingBudget", "thinking_budget"},
				[2]string{"thinkingLevel", "thinking_level"},
				[2]string{"includeThoughts", "include_thoughts"},
			); err != nil {
				return 0, err
			}
			if (thinking["thinkingBudget"] != nil || thinking["thinking_budget"] != nil) && (thinking["thinkingLevel"] != nil || thinking["thinking_level"] != nil) {
				return 0, fmt.Errorf("thinkingBudget and thinkingLevel are mutually exclusive")
			}
			for _, bKey := range []string{"thinkingBudget", "thinking_budget"} {
				if bRaw := thinking[bKey]; bRaw != nil {
					var value int64
					if isJSONNull(bRaw) || json.Unmarshal(bRaw, &value) != nil || value < 0 || value > output {
						return 0, fmt.Errorf("thinking budget exceeds protected output exposure")
					}
				}
			}
			for _, lKey := range []string{"thinkingLevel", "thinking_level"} {
				if lRaw := thinking[lKey]; lRaw != nil {
					if err := quotaValidGeminiThinkingLevel(lRaw); err != nil {
						return 0, err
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

// quotaGeminiInlineMedia admits an image or a PDF that the request carries itself.
// Google charges both like text and reports them in promptTokenCount, and the input
// limit that every call reserves covers them. Audio, video and file URIs stay out:
// on some models audio has a price of its own, and the size of a file is not known.
func quotaGeminiInlineMedia(part map[string]json.RawMessage) error {
	if err := quotaNoCamelSnakeDuplicates(part, [2]string{"inlineData", "inline_data"}); err != nil {
		return err
	}
	raw := part["inlineData"]
	if raw == nil {
		raw = part["inline_data"]
	}
	var blob map[string]json.RawMessage
	if isJSONNull(raw) || json.Unmarshal(raw, &blob) != nil || !quotaOnlyFields(blob, "mimeType", "mime_type", "data", "displayName", "display_name") {
		return fmt.Errorf("invalid Gemini inlineData")
	}
	if err := quotaNoCamelSnakeDuplicates(blob, [2]string{"mimeType", "mime_type"}, [2]string{"displayName", "display_name"}); err != nil {
		return err
	}
	media := blob["mimeType"]
	if media == nil {
		media = blob["mime_type"]
	}
	switch strings.Trim(string(media), `"`) {
	case "image/png", "image/jpeg", "image/webp", "image/heic", "image/heif", "application/pdf":
	default:
		return fmt.Errorf("only images and PDFs are supported as Gemini inlineData")
	}
	if !quotaTextValue(blob["data"]) {
		return fmt.Errorf("invalid Gemini inlineData")
	}
	return nil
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
		inline := part["inlineData"] != nil || part["inline_data"] != nil
		if part == nil || inline && system || !quotaOnlyFields(part,
			"text",
			"functionCall", "function_call",
			"functionResponse", "function_response",
			"inlineData", "inline_data",
			"thought",
			"thoughtSignature", "thought_signature",
		) {
			return fmt.Errorf("external media or server-tool parts are unsupported")
		}
		if inline {
			if err := quotaGeminiInlineMedia(part); err != nil {
				return err
			}
		}
		if err := quotaNoCamelSnakeDuplicates(part,
			[2]string{"functionCall", "function_call"},
			[2]string{"functionResponse", "function_response"},
			[2]string{"thoughtSignature", "thought_signature"},
		); err != nil {
			return err
		}
		if !inline && part["text"] == nil && part["functionCall"] == nil && part["function_call"] == nil && part["functionResponse"] == nil && part["function_response"] == nil {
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
						if quotaOnlyFields(np, "text") && quotaTextValue(np["text"]) {
							continue
						}
						if !quotaOnlyFields(np, "inlineData", "inline_data") {
							return fmt.Errorf("only text, images and PDFs are supported as Gemini functionResponse parts")
						}
						if err := quotaGeminiInlineMedia(np); err != nil {
							return err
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
		if err := quotaValidAnthropicThinking(raw, maximum); err != nil {
			return 0, err
		}
	}
	if raw := object["output_config"]; raw != nil {
		if err := quotaValidAnthropicOutputConfig(raw, true); err != nil {
			return 0, err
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

	if isOpenAICompletionsOperation(binding.OperationID) {
		return quotaOpenAICompletionsOutput(object, true)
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
		if raw := object["reasoning"]; raw != nil {
			if err := quotaValidOpenAIReasoning(raw); err != nil {
				return 0, err
			}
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
	if raw := object["reasoning_effort"]; raw != nil {
		if err := quotaValidOpenAIReasoningEffort(raw); err != nil {
			return 0, err
		}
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
		if isJSONNull(extra) || json.Unmarshal(extra, &add) != nil || add == nil || !quotaOnlyFields(add, "thinking", "output_config", "anthropic_beta", "top_k") {
			return 0, fmt.Errorf("unsupported Converse additionalModelRequestFields")
		}
		if raw := add["anthropic_beta"]; raw != nil {
			var betas []string
			if json.Unmarshal(raw, &betas) != nil || quotaDisallowedAnthropicBeta(betas) {
				return 0, fmt.Errorf("unsupported Converse anthropic_beta")
			}
		}
		if raw := add["thinking"]; raw != nil {
			if err := quotaValidAnthropicThinking(raw, output); err != nil {
				return 0, err
			}
		}
		if raw := add["output_config"]; raw != nil {
			if err := quotaValidAnthropicOutputConfig(raw, false); err != nil {
				return 0, err
			}
		}
	}
	return output, nil
}
