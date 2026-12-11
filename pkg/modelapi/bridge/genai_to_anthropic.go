package bridge

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

type anthropicMessage struct {
	Role    string `json:"role"`
	Content []any  `json:"content"`
}

func validateAndDecodeGenAIRequest(body []byte) (map[string]json.RawMessage, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		return nil, fmt.Errorf("JSON object required")
	}
	if err := checkCaseSpelling(doc,
		"model", "contents",
		"systemInstruction", "system_instruction",
		"generationConfig", "generation_config",
		"tools", "toolConfig", "tool_config",
		"labels", "cachedContent", "cached_content",
		"safetySettings", "safety_settings",
	); err != nil {
		return nil, err
	}
	for key := range doc {
		switch key {
		case "model", "contents", "systemInstruction", "system_instruction",
			"generationConfig", "generation_config", "tools", "toolConfig", "tool_config", "labels":
		default:
			return nil, fmt.Errorf("unsupported GenAI field %q", key)
		}
	}
	if rawModel := doc["model"]; rawModel != nil && !isJSONNull(rawModel) {
		if _, err := parseString(rawModel, "model"); err != nil {
			return nil, err
		}
	}
	if rawLabels := doc["labels"]; rawLabels != nil && !isJSONNull(rawLabels) {
		var labels map[string]string
		if err := json.Unmarshal(rawLabels, &labels); err != nil {
			return nil, fmt.Errorf("labels must be a string map")
		}
	}
	return doc, nil
}

func translateGenAIToAnthropicWithOptions(targetModel string, isStream bool, body []byte, opts TranslateOptions) ([]byte, bool, error) {
	doc, err := validateAndDecodeGenAIRequest(body)
	if err != nil {
		return nil, false, err
	}

	out := map[string]any{
		"model": targetModel,
	}

	var systemBlocks []map[string]any
	stablePrefixIdx := -1
	sysRaw, err := pickCamelSnake(doc, "systemInstruction", "system_instruction")
	if err != nil {
		return nil, false, err
	}
	if sysRaw != nil && !isJSONNull(sysRaw) {
		sysParts, err := parseGenAISystemInstruction(sysRaw)
		if err != nil {
			return nil, false, err
		}
		systemBlocks, stablePrefixIdx = splitSystemBlocks(sysParts)
		if len(systemBlocks) > 0 {
			out["system"] = systemBlocks
		}
	}

	rawContents := doc["contents"]
	if isJSONNull(rawContents) {
		return nil, false, fmt.Errorf("contents is required")
	}
	var contents []json.RawMessage
	if err := json.Unmarshal(rawContents, &contents); err != nil || len(contents) == 0 {
		return nil, false, fmt.Errorf("contents must be a non-empty array")
	}
	messages, err := parseGenAIContents(contents)
	if err != nil {
		return nil, false, err
	}
	out["messages"] = messages

	if err := applyGenAIToolsAndConfig(doc, out); err != nil {
		return nil, false, err
	}

	if opts.shouldInjectPromptCache() {
		applyAnthropicPromptCaching(out, systemBlocks, stablePrefixIdx, messages)
	}

	if isStream {
		out["stream"] = true
	}

	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, false, err
	}
	return encoded, isStream, nil
}

func applyGenAIToolsAndConfig(doc map[string]json.RawMessage, out map[string]any) error {
	var declaredTools []map[string]any
	if rawTools := doc["tools"]; rawTools != nil && !isJSONNull(rawTools) {
		var err error
		declaredTools, err = parseGenAITools(rawTools)
		if err != nil {
			return err
		}
		if len(declaredTools) > 0 {
			out["tools"] = declaredTools
		}
	}

	tcRaw, err := pickCamelSnake(doc, "toolConfig", "tool_config")
	if err != nil {
		return err
	}
	if tcRaw != nil && !isJSONNull(tcRaw) {
		toolChoice, filteredTools, err := parseGenAIToolConfig(tcRaw, declaredTools)
		if err != nil {
			return err
		}
		if toolChoice != nil {
			out["tool_choice"] = toolChoice
		}
		if filteredTools != nil {
			out["tools"] = filteredTools
		}
	}

	gcRaw, err := pickCamelSnake(doc, "generationConfig", "generation_config")
	if err != nil {
		return err
	}
	return applyGenAIGenerationConfig(gcRaw, out)
}

func pickCamelSnake(obj map[string]json.RawMessage, camel, snake string) (json.RawMessage, error) {
	cRaw, hasC := obj[camel]
	sRaw, hasS := obj[snake]
	if hasC && hasS {
		return nil, fmt.Errorf("conflicting %s and %s", camel, snake)
	}
	if hasC {
		return cRaw, nil
	}
	if hasS {
		return sRaw, nil
	}
	return nil, nil
}

func parseGenAISystemInstruction(raw json.RawMessage) ([]string, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("systemInstruction must be an object")
	}
	if err := checkCaseSpelling(obj, "role", "parts"); err != nil {
		return nil, err
	}
	for k := range obj {
		if k != "role" && k != "parts" {
			return nil, fmt.Errorf("unsupported systemInstruction field %q", k)
		}
	}
	if rawRole := obj["role"]; rawRole != nil && !isJSONNull(rawRole) {
		role, err := parseString(rawRole, "systemInstruction.role")
		if err != nil {
			return nil, err
		}
		if role != "system" && role != "user" {
			return nil, fmt.Errorf("invalid systemInstruction role %q", role)
		}
	}
	if isJSONNull(obj["parts"]) {
		return nil, fmt.Errorf("systemInstruction.parts is required")
	}
	var parts []map[string]json.RawMessage
	if err := json.Unmarshal(obj["parts"], &parts); err != nil || len(parts) == 0 {
		return nil, fmt.Errorf("systemInstruction.parts must be a non-empty array")
	}
	var texts []string
	for _, p := range parts {
		if p == nil {
			return nil, fmt.Errorf("systemInstruction part must be an object")
		}
		for k := range p {
			if k != "text" {
				return nil, fmt.Errorf("unsupported systemInstruction part field %q", k)
			}
		}
		t, err := parseString(p["text"], "systemInstruction.parts[].text")
		if err != nil {
			return nil, err
		}
		texts = append(texts, t)
	}
	return texts, nil
}

func parseGenAIContents(contents []json.RawMessage) ([]anthropicMessage, error) {
	pendingToolIDs := map[string][]string{}
	var messages []anthropicMessage

	appendMsg := func(role string, blocks []any) {
		if len(messages) > 0 && messages[len(messages)-1].Role == role {
			messages[len(messages)-1].Content = append(messages[len(messages)-1].Content, blocks...)
			return
		}
		messages = append(messages, anthropicMessage{Role: role, Content: blocks})
	}

	for msgIdx, rawContent := range contents {
		if isJSONNull(rawContent) {
			return nil, fmt.Errorf("contents[%d] must be an object", msgIdx)
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(rawContent, &obj); err != nil || obj == nil {
			return nil, fmt.Errorf("contents[%d] must be an object", msgIdx)
		}
		if err := checkCaseSpelling(obj, "role", "parts"); err != nil {
			return nil, err
		}
		for k := range obj {
			if k != "role" && k != "parts" {
				return nil, fmt.Errorf("unsupported contents[%d] field %q", msgIdx, k)
			}
		}
		role := "user"
		if rawRole := obj["role"]; rawRole != nil && !isJSONNull(rawRole) {
			var err error
			role, err = parseString(rawRole, "contents[].role")
			if err != nil {
				return nil, err
			}
		}
		var anthropicRole string
		switch role {
		case "user", "function", "tool":
			anthropicRole = "user"
		case "model":
			anthropicRole = "assistant"
		default:
			return nil, fmt.Errorf("unsupported content role %q", role)
		}

		if isJSONNull(obj["parts"]) {
			return nil, fmt.Errorf("contents[%d].parts is required", msgIdx)
		}
		var parts []json.RawMessage
		if err := json.Unmarshal(obj["parts"], &parts); err != nil || len(parts) == 0 {
			return nil, fmt.Errorf("contents[%d].parts must be a non-empty array", msgIdx)
		}

		var blocks []any
		for partIdx, rawPart := range parts {
			var part map[string]json.RawMessage
			if err := json.Unmarshal(rawPart, &part); err != nil || part == nil {
				return nil, fmt.Errorf("contents[%d].parts[%d] must be an object", msgIdx, partIdx)
			}
			if err := checkCaseSpelling(part,
				"text", "thought", "thoughtSignature", "thought_signature",
				"functionCall", "function_call",
				"functionResponse", "function_response",
				"inlineData", "inline_data",
			); err != nil {
				return nil, err
			}
			for k := range part {
				switch k {
				case "text", "thought", "thoughtSignature", "thought_signature",
					"functionCall", "function_call", "functionResponse", "function_response",
					"inlineData", "inline_data":
				default:
					return nil, fmt.Errorf("unsupported GenAI part field %q", k)
				}
			}

			fcRaw, err := pickCamelSnake(part, "functionCall", "function_call")
			if err != nil {
				return nil, err
			}
			frRaw, err := pickCamelSnake(part, "functionResponse", "function_response")
			if err != nil {
				return nil, err
			}
			idRaw, err := pickCamelSnake(part, "inlineData", "inline_data")
			if err != nil {
				return nil, err
			}
			tsRaw, err := pickCamelSnake(part, "thoughtSignature", "thought_signature")
			if err != nil {
				return nil, err
			}

			isThought := false
			if part["thought"] != nil && !isJSONNull(part["thought"]) {
				isThought, err = parseBool(part["thought"], "thought")
				if err != nil {
					return nil, err
				}
			}

			partKinds := 0
			if part["text"] != nil && !isJSONNull(part["text"]) {
				partKinds++
			}
			if fcRaw != nil && !isJSONNull(fcRaw) {
				partKinds++
			}
			if frRaw != nil && !isJSONNull(frRaw) {
				partKinds++
			}
			if idRaw != nil && !isJSONNull(idRaw) {
				partKinds++
			}
			if partKinds == 0 {
				return nil, fmt.Errorf("empty content part at contents[%d].parts[%d]", msgIdx, partIdx)
			}
			if partKinds > 1 {
				return nil, fmt.Errorf("ambiguous content part at contents[%d].parts[%d]", msgIdx, partIdx)
			}

			switch {
			case part["text"] != nil && !isJSONNull(part["text"]):
				text, err := parseString(part["text"], "part.text")
				if err != nil {
					return nil, err
				}
				if isThought {
					if anthropicRole != "assistant" {
						return nil, fmt.Errorf("thought part is only valid in model turns")
					}
					if tsRaw != nil && !isJSONNull(tsRaw) {
						sig, err := parseString(tsRaw, "thoughtSignature")
						if err != nil {
							return nil, err
						}
						if sig != "" {
							blocks = append(blocks, map[string]any{
								"type":      "thinking",
								"thinking":  text,
								"signature": sig,
							})
						}
					}
					// Unsigned thought parts are never emitted as Anthropic thinking blocks.
					continue
				}
				blocks = append(blocks, map[string]any{
					"type": "text",
					"text": text,
				})

			case fcRaw != nil && !isJSONNull(fcRaw):
				if anthropicRole != "assistant" {
					return nil, fmt.Errorf("functionCall is only valid in model turns")
				}
				var fc map[string]json.RawMessage
				if err := json.Unmarshal(fcRaw, &fc); err != nil || fc == nil {
					return nil, fmt.Errorf("functionCall must be an object")
				}
				for k := range fc {
					if k != "id" && k != "name" && k != "args" {
						return nil, fmt.Errorf("unsupported functionCall field %q", k)
					}
				}
				name, err := parseString(fc["name"], "functionCall.name")
				if err != nil || strings.TrimSpace(name) == "" {
					return nil, fmt.Errorf("functionCall.name is required")
				}
				callID := fmt.Sprintf("toolu_%d_%d", msgIdx, partIdx)
				if fc["id"] != nil && !isJSONNull(fc["id"]) {
					callID, err = parseString(fc["id"], "functionCall.id")
					if err != nil || strings.TrimSpace(callID) == "" {
						return nil, fmt.Errorf("functionCall.id must be a non-empty string")
					}
				}
				pendingToolIDs[name] = append(pendingToolIDs[name], callID)

				input := map[string]any{}
				if fc["args"] != nil && !isJSONNull(fc["args"]) {
					if err := json.Unmarshal(fc["args"], &input); err != nil || input == nil {
						return nil, fmt.Errorf("functionCall.args must be a JSON object")
					}
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    callID,
					"name":  name,
					"input": input,
				})

			case frRaw != nil && !isJSONNull(frRaw):
				if anthropicRole != "user" {
					return nil, fmt.Errorf("functionResponse is only valid in user/function turns")
				}
				var fr map[string]json.RawMessage
				if err := json.Unmarshal(frRaw, &fr); err != nil || fr == nil {
					return nil, fmt.Errorf("functionResponse must be an object")
				}
				if err := checkCaseSpelling(fr, "id", "name", "response", "parts", "willContinue", "will_continue", "scheduling"); err != nil {
					return nil, err
				}
				if _, err := pickCamelSnake(fr, "willContinue", "will_continue"); err != nil {
					return nil, err
				}
				for k := range fr {
					switch k {
					case "id", "name", "response", "parts", "willContinue", "will_continue", "scheduling":
					default:
						return nil, fmt.Errorf("unsupported functionResponse field %q", k)
					}
				}
				name, err := parseString(fr["name"], "functionResponse.name")
				if err != nil || strings.TrimSpace(name) == "" {
					return nil, fmt.Errorf("functionResponse.name is required")
				}
				if isJSONNull(fr["response"]) {
					return nil, fmt.Errorf("functionResponse.response is required")
				}
				var callID string
				if fr["id"] != nil && !isJSONNull(fr["id"]) {
					callID, err = parseString(fr["id"], "functionResponse.id")
					if err != nil || strings.TrimSpace(callID) == "" {
						return nil, fmt.Errorf("functionResponse.id must be a non-empty string")
					}
				} else if q := pendingToolIDs[name]; len(q) > 0 {
					callID = q[0]
					pendingToolIDs[name] = q[1:]
				} else {
					return nil, fmt.Errorf("functionResponse for %q missing id without matching prior functionCall", name)
				}

				var resultStr string
				if s, sErr := parseString(fr["response"], "response"); sErr == nil {
					resultStr = s
				} else {
					resultStr = string(fr["response"])
				}
				blocks = append(blocks, map[string]any{
					"type":        "tool_result",
					"tool_use_id": callID,
					"content":     resultStr,
				})

			case idRaw != nil && !isJSONNull(idRaw):
				if anthropicRole != "user" {
					return nil, fmt.Errorf("inlineData is only valid in user turns")
				}
				var inline map[string]json.RawMessage
				if err := json.Unmarshal(idRaw, &inline); err != nil || inline == nil {
					return nil, fmt.Errorf("inlineData must be an object")
				}
				if err := checkCaseSpelling(inline, "mimeType", "mime_type", "data"); err != nil {
					return nil, err
				}
				for k := range inline {
					if k != "mimeType" && k != "mime_type" && k != "data" {
						return nil, fmt.Errorf("unsupported inlineData field %q", k)
					}
				}
				mimeRaw, err := pickCamelSnake(inline, "mimeType", "mime_type")
				if err != nil {
					return nil, err
				}
				mimeType, err := parseString(mimeRaw, "inlineData.mimeType")
				if err != nil || !allowedImageMediaType(mimeType) {
					return nil, fmt.Errorf("unsupported inlineData mimeType %q", mimeType)
				}
				b64, err := parseString(inline["data"], "inlineData.data")
				if err != nil || strings.TrimSpace(b64) == "" {
					return nil, fmt.Errorf("inlineData.data must be non-empty base64")
				}
				decoded, err := base64.StdEncoding.DecodeString(b64)
				if err != nil || len(decoded) == 0 {
					return nil, fmt.Errorf("inlineData.data must be valid base64")
				}
				blocks = append(blocks, map[string]any{
					"type": "image",
					"source": map[string]any{
						"type":       "base64",
						"media_type": mimeType,
						"data":       b64,
					},
				})
			}
		}

		if len(blocks) == 0 {
			return nil, fmt.Errorf("contents[%d] produced no valid Anthropic content blocks", msgIdx)
		}
		appendMsg(anthropicRole, blocks)
	}

	if len(messages) == 0 || messages[0].Role != "user" {
		return nil, fmt.Errorf("messages must be non-empty and start with a user message")
	}
	return messages, nil
}

func parseGenAITools(raw json.RawMessage) ([]map[string]any, error) {
	var tools []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &tools); err != nil {
		return nil, fmt.Errorf("tools must be an array")
	}
	var out []map[string]any
	for _, tool := range tools {
		if tool == nil {
			return nil, fmt.Errorf("tool entry must be an object")
		}
		if err := checkCaseSpelling(tool, "functionDeclarations", "function_declarations"); err != nil {
			return nil, err
		}
		for k := range tool {
			if k != "functionDeclarations" && k != "function_declarations" {
				return nil, fmt.Errorf("unsupported Gemini tool type %q", k)
			}
		}
		fdRaw, err := pickCamelSnake(tool, "functionDeclarations", "function_declarations")
		if err != nil {
			return nil, err
		}
		if isJSONNull(fdRaw) {
			return nil, fmt.Errorf("functionDeclarations is required")
		}
		var decls []map[string]json.RawMessage
		if err := json.Unmarshal(fdRaw, &decls); err != nil {
			return nil, fmt.Errorf("functionDeclarations must be an array")
		}
		for _, decl := range decls {
			if decl == nil {
				return nil, fmt.Errorf("functionDeclaration must be an object")
			}
			if err := checkCaseSpelling(decl, "name", "description", "parameters", "parametersJsonSchema", "parameters_json_schema", "response"); err != nil {
				return nil, err
			}
			for k := range decl {
				switch k {
				case "name", "description", "parameters", "parametersJsonSchema", "parameters_json_schema", "response":
				default:
					return nil, fmt.Errorf("unsupported functionDeclaration field %q", k)
				}
			}
			name, err := parseString(decl["name"], "functionDeclaration.name")
			if err != nil || strings.TrimSpace(name) == "" {
				return nil, fmt.Errorf("functionDeclaration.name is required")
			}
			pjsRaw, err := pickCamelSnake(decl, "parametersJsonSchema", "parameters_json_schema")
			if err != nil {
				return nil, err
			}
			if decl["parameters"] != nil && pjsRaw != nil {
				return nil, fmt.Errorf("conflicting parameters and parametersJsonSchema")
			}
			schemaRaw := decl["parameters"]
			if pjsRaw != nil {
				schemaRaw = pjsRaw
			}
			inputSchema, err := normalizeJSONSchema(schemaRaw)
			if err != nil {
				return nil, fmt.Errorf("invalid functionDeclaration schema: %w", err)
			}
			entry := map[string]any{
				"name":         name,
				"input_schema": inputSchema,
			}
			if decl["description"] != nil && !isJSONNull(decl["description"]) {
				desc, err := parseString(decl["description"], "functionDeclaration.description")
				if err != nil {
					return nil, err
				}
				entry["description"] = desc
			}
			out = append(out, entry)
		}
	}
	return out, nil
}

func parseGenAIToolConfig(raw json.RawMessage, declared []map[string]any) (map[string]any, []map[string]any, error) {
	var tc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &tc); err != nil || tc == nil {
		return nil, nil, fmt.Errorf("toolConfig must be an object")
	}
	if err := checkCaseSpelling(tc, "functionCallingConfig", "function_calling_config"); err != nil {
		return nil, nil, err
	}
	for k := range tc {
		if k != "functionCallingConfig" && k != "function_calling_config" {
			return nil, nil, fmt.Errorf("unsupported toolConfig field %q", k)
		}
	}
	fccRaw, err := pickCamelSnake(tc, "functionCallingConfig", "function_calling_config")
	if err != nil {
		return nil, nil, err
	}
	if fccRaw == nil || isJSONNull(fccRaw) {
		return nil, nil, nil
	}
	var fcc map[string]json.RawMessage
	if err := json.Unmarshal(fccRaw, &fcc); err != nil || fcc == nil {
		return nil, nil, fmt.Errorf("functionCallingConfig must be an object")
	}
	if err := checkCaseSpelling(fcc, "mode", "allowedFunctionNames", "allowed_function_names"); err != nil {
		return nil, nil, err
	}
	for k := range fcc {
		if k != "mode" && k != "allowedFunctionNames" && k != "allowed_function_names" {
			return nil, nil, fmt.Errorf("unsupported functionCallingConfig field %q", k)
		}
	}
	mode := "AUTO"
	if fcc["mode"] != nil && !isJSONNull(fcc["mode"]) {
		mode, err = parseString(fcc["mode"], "functionCallingConfig.mode")
		if err != nil {
			return nil, nil, err
		}
	}
	namesRaw, err := pickCamelSnake(fcc, "allowedFunctionNames", "allowed_function_names")
	if err != nil {
		return nil, nil, err
	}
	var allowedNames []string
	if namesRaw != nil && !isJSONNull(namesRaw) {
		if err := json.Unmarshal(namesRaw, &allowedNames); err != nil {
			return nil, nil, fmt.Errorf("allowedFunctionNames must be an array of strings")
		}
	}

	filterTools := func(names []string) ([]map[string]any, error) {
		allowSet := map[string]bool{}
		for _, n := range names {
			if strings.TrimSpace(n) == "" {
				return nil, fmt.Errorf("allowedFunctionNames cannot contain empty strings")
			}
			allowSet[n] = true
		}
		var filtered []map[string]any
		seen := map[string]bool{}
		for _, t := range declared {
			name, _ := t["name"].(string)
			if allowSet[name] {
				filtered = append(filtered, t)
				seen[name] = true
			}
		}
		if len(seen) != len(allowSet) {
			return nil, fmt.Errorf("allowedFunctionNames references undeclared tool")
		}
		return filtered, nil
	}

	switch mode {
	case "AUTO":
		if len(allowedNames) > 0 {
			filtered, err := filterTools(allowedNames)
			if err != nil {
				return nil, nil, err
			}
			return map[string]any{"type": "auto"}, filtered, nil
		}
		return map[string]any{"type": "auto"}, nil, nil
	case "ANY":
		if len(allowedNames) == 1 {
			filtered, err := filterTools(allowedNames)
			if err != nil {
				return nil, nil, err
			}
			return map[string]any{"type": "tool", "name": allowedNames[0]}, filtered, nil
		}
		if len(allowedNames) > 1 {
			filtered, err := filterTools(allowedNames)
			if err != nil {
				return nil, nil, err
			}
			return map[string]any{"type": "any"}, filtered, nil
		}
		return map[string]any{"type": "any"}, nil, nil
	case "NONE":
		if len(allowedNames) > 0 {
			return nil, nil, fmt.Errorf("allowedFunctionNames cannot be set with mode NONE")
		}
		return map[string]any{"type": "none"}, nil, nil
	default:
		return nil, nil, fmt.Errorf("unsupported functionCallingConfig mode %q", mode)
	}
}

func applyGenAIGenerationConfig(raw json.RawMessage, out map[string]any) error {
	if raw == nil || isJSONNull(raw) {
		out["max_tokens"] = defaultMaxTokens
		return nil
	}
	var gc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &gc); err != nil || gc == nil {
		return fmt.Errorf("generationConfig must be an object")
	}
	if err := checkCaseSpelling(gc,
		"maxOutputTokens", "max_output_tokens",
		"temperature",
		"topP", "top_p",
		"topK", "top_k",
		"stopSequences", "stop_sequences",
		"thinkingConfig", "thinking_config",
		"candidateCount", "candidate_count",
		"responseMimeType", "response_mime_type",
		"responseModalities", "response_modalities",
	); err != nil {
		return err
	}
	for k := range gc {
		switch k {
		case "maxOutputTokens", "max_output_tokens",
			"temperature",
			"topP", "top_p",
			"topK", "top_k",
			"stopSequences", "stop_sequences",
			"thinkingConfig", "thinking_config",
			"candidateCount", "candidate_count",
			"responseMimeType", "response_mime_type",
			"responseModalities", "response_modalities":
		default:
			return fmt.Errorf("unsupported generationConfig field %q", k)
		}
	}

	maxRaw, err := pickCamelSnake(gc, "maxOutputTokens", "max_output_tokens")
	if err != nil {
		return err
	}
	maxTokens := defaultMaxTokens
	if maxRaw != nil {
		maxTokens, err = parsePositiveInt(maxRaw, "maxOutputTokens")
		if err != nil {
			return err
		}
	}
	out["max_tokens"] = maxTokens

	if candRaw, err := pickCamelSnake(gc, "candidateCount", "candidate_count"); err != nil {
		return err
	} else if candRaw != nil && !isJSONNull(candRaw) {
		c, err := parsePositiveInt(candRaw, "candidateCount")
		if err != nil || c != 1 {
			return fmt.Errorf("candidateCount must be 1")
		}
	}

	if mimeRaw, err := pickCamelSnake(gc, "responseMimeType", "response_mime_type"); err != nil {
		return err
	} else if mimeRaw != nil && !isJSONNull(mimeRaw) {
		m, err := parseString(mimeRaw, "responseMimeType")
		if err != nil || m != "text/plain" {
			return fmt.Errorf("unsupported responseMimeType %q", m)
		}
	}

	if modRaw, err := pickCamelSnake(gc, "responseModalities", "response_modalities"); err != nil {
		return err
	} else if modRaw != nil && !isJSONNull(modRaw) {
		var mods []string
		if err := json.Unmarshal(modRaw, &mods); err != nil || len(mods) != 1 || mods[0] != "TEXT" {
			return fmt.Errorf("responseModalities must be [\"TEXT\"]")
		}
	}

	if err := applyGenAISamplingAndStop(gc, out); err != nil {
		return err
	}

	tcRaw, err := pickCamelSnake(gc, "thinkingConfig", "thinking_config")
	if err != nil {
		return err
	}
	if tcRaw != nil && !isJSONNull(tcRaw) {
		return applyGenAIThinkingConfig(tcRaw, maxTokens, out)
	}
	return nil
}

func applyGenAISamplingAndStop(gc map[string]json.RawMessage, out map[string]any) error {
	if gc["temperature"] != nil && !isJSONNull(gc["temperature"]) {
		t, err := parseFloatBound(gc["temperature"], "temperature", 0, 1.0)
		if err != nil {
			return err
		}
		out["temperature"] = t
	}
	if topPRaw, err := pickCamelSnake(gc, "topP", "top_p"); err != nil {
		return err
	} else if topPRaw != nil && !isJSONNull(topPRaw) {
		p, err := parseFloatBound(topPRaw, "topP", 0, 1.0)
		if err != nil {
			return err
		}
		out["top_p"] = p
	}
	if topKRaw, err := pickCamelSnake(gc, "topK", "top_k"); err != nil {
		return err
	} else if topKRaw != nil && !isJSONNull(topKRaw) {
		k, err := parsePositiveInt(topKRaw, "topK")
		if err != nil {
			return err
		}
		out["top_k"] = k
	}
	if stopRaw, err := pickCamelSnake(gc, "stopSequences", "stop_sequences"); err != nil {
		return err
	} else if stopRaw != nil && !isJSONNull(stopRaw) {
		var stops []string
		if err := json.Unmarshal(stopRaw, &stops); err != nil {
			return fmt.Errorf("stopSequences must be a string array")
		}
		if len(stops) > 0 {
			out["stop_sequences"] = stops
		}
	}
	return nil
}

func applyGenAIThinkingConfig(tcRaw json.RawMessage, maxTokens int64, out map[string]any) error {
	var tc map[string]json.RawMessage
	if err := json.Unmarshal(tcRaw, &tc); err != nil || tc == nil {
		return fmt.Errorf("thinkingConfig must be an object")
	}
	if err := checkCaseSpelling(tc, "thinkingBudget", "thinking_budget", "thinkingLevel", "thinking_level", "includeThoughts", "include_thoughts"); err != nil {
		return err
	}
	for k := range tc {
		switch k {
		case "thinkingBudget", "thinking_budget", "thinkingLevel", "thinking_level", "includeThoughts", "include_thoughts":
		default:
			return fmt.Errorf("unsupported thinkingConfig field %q", k)
		}
	}
	if incRaw, err := pickCamelSnake(tc, "includeThoughts", "include_thoughts"); err != nil {
		return err
	} else if incRaw != nil && !isJSONNull(incRaw) {
		if _, err := parseBool(incRaw, "includeThoughts"); err != nil {
			return err
		}
	}

	budgetRaw, err := pickCamelSnake(tc, "thinkingBudget", "thinking_budget")
	if err != nil {
		return err
	}
	levelRaw, err := pickCamelSnake(tc, "thinkingLevel", "thinking_level")
	if err != nil {
		return err
	}
	hasBudget := budgetRaw != nil && !isJSONNull(budgetRaw)
	hasLevel := levelRaw != nil && !isJSONNull(levelRaw)
	if hasBudget && hasLevel {
		return fmt.Errorf("thinkingBudget and thinkingLevel cannot both be set")
	}
	if hasBudget {
		budget, err := parseNonNegInt(budgetRaw, "thinkingBudget")
		if err != nil {
			return err
		}
		if budget == 0 {
			out["thinking"] = map[string]any{"type": "disabled"}
		} else {
			if budget > maxTokens {
				return fmt.Errorf("thinkingBudget %d exceeds max_tokens %d", budget, maxTokens)
			}
			out["thinking"] = map[string]any{
				"type":          "enabled",
				"budget_tokens": budget,
			}
		}
	}
	if hasLevel {
		level, err := parseString(levelRaw, "thinkingLevel")
		if err != nil {
			return err
		}
		var effort string
		switch level {
		case "MINIMAL", "LOW":
			effort = "low"
		case "MEDIUM":
			effort = "medium"
		case "HIGH":
			effort = "high"
		default:
			return fmt.Errorf("unsupported thinkingLevel %q", level)
		}
		out["thinking"] = map[string]any{"type": "adaptive"}
		out["output_config"] = map[string]any{"effort": effort}
	}
	return nil
}
