package bridge

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

func parseOpenAIStreamSettings(isStream bool, doc map[string]json.RawMessage, out map[string]any) (bool, error) {
	effectiveStream := isStream
	hasBodyStream := false
	if rawStream := doc["stream"]; rawStream != nil && !isJSONNull(rawStream) {
		bodyStream, err := parseBool(rawStream, "stream")
		if err != nil {
			return false, err
		}
		hasBodyStream = true
		if isStream && !bodyStream {
			return false, fmt.Errorf("conflicting stream flags")
		}
		effectiveStream = bodyStream
	}
	if effectiveStream {
		out["stream"] = true
	} else if hasBodyStream {
		out["stream"] = false
	}

	if rawSO := doc["stream_options"]; rawSO != nil && !isJSONNull(rawSO) {
		var so map[string]json.RawMessage
		if err := json.Unmarshal(rawSO, &so); err != nil || so == nil {
			return false, fmt.Errorf("stream_options must be an object")
		}
		for k := range so {
			if k != "include_usage" {
				return false, fmt.Errorf("unsupported stream_options field %q", k)
			}
		}
		if so["include_usage"] != nil && !isJSONNull(so["include_usage"]) {
			if _, err := parseBool(so["include_usage"], "stream_options.include_usage"); err != nil {
				return false, err
			}
		}
	}
	return effectiveStream, nil
}

func parseOpenAIMaxTokens(doc map[string]json.RawMessage) (int64, error) {
	hasMCT := doc["max_completion_tokens"] != nil && !isJSONNull(doc["max_completion_tokens"])
	hasMT := doc["max_tokens"] != nil && !isJSONNull(doc["max_tokens"])
	if hasMCT && hasMT {
		return 0, fmt.Errorf("conflicting max_completion_tokens and max_tokens")
	}
	if hasMCT {
		return parsePositiveInt(doc["max_completion_tokens"], "max_completion_tokens")
	}
	if hasMT {
		return parsePositiveInt(doc["max_tokens"], "max_tokens")
	}
	return defaultMaxTokens, nil
}

func translateOpenAIChatToAnthropicWithOptions(targetModel string, isStream bool, body []byte, opts TranslateOptions) ([]byte, bool, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		return nil, false, fmt.Errorf("JSON object required")
	}
	if err := validateOpenAIChatHeader(doc); err != nil {
		return nil, false, err
	}

	out := map[string]any{
		"model": targetModel,
	}

	effectiveStream, err := parseOpenAIStreamSettings(isStream, doc, out)
	if err != nil {
		return nil, false, err
	}
	maxTokens, err := parseOpenAIMaxTokens(doc)
	if err != nil {
		return nil, false, err
	}
	out["max_tokens"] = maxTokens

	if err := applyOpenAIGenParams(doc, out); err != nil {
		return nil, false, err
	}

	// Messages.
	rawMessages := doc["messages"]
	if isJSONNull(rawMessages) {
		return nil, false, fmt.Errorf("messages is required")
	}
	var inMsgs []json.RawMessage
	if err := json.Unmarshal(rawMessages, &inMsgs); err != nil || len(inMsgs) == 0 {
		return nil, false, fmt.Errorf("messages must be a non-empty array")
	}
	systemParts, messages, err := parseOpenAIMessages(inMsgs)
	if err != nil {
		return nil, false, err
	}
	systemBlocks, stablePrefixIdx := splitSystemBlocks(systemParts)
	if len(systemBlocks) > 0 {
		out["system"] = systemBlocks
	}
	out["messages"] = messages

	if err := applyOpenAIToolsAndChoice(doc, out); err != nil {
		return nil, false, err
	}

	if opts.shouldInjectPromptCache() {
		applyAnthropicPromptCaching(out, systemBlocks, stablePrefixIdx, messages)
	}

	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, false, err
	}
	return encoded, effectiveStream, nil
}

func validateOpenAIChatHeader(doc map[string]json.RawMessage) error {
	if err := checkCaseSpelling(doc,
		"model", "messages", "tools", "tool_choice",
		"max_completion_tokens", "max_tokens",
		"temperature", "top_p", "stop", "stream", "stream_options",
		"reasoning_effort", "n", "store", "parallel_tool_calls",
		"user", "metadata", "response_format", "service_tier",
	); err != nil {
		return err
	}
	for key := range doc {
		switch key {
		case "model", "messages", "tools", "tool_choice",
			"max_completion_tokens", "max_tokens",
			"temperature", "top_p", "stop", "stream", "stream_options",
			"reasoning_effort", "n", "store", "parallel_tool_calls",
			"user", "metadata", "response_format":
		default:
			return fmt.Errorf("unsupported OpenAI Chat field %q", key)
		}
	}
	if rawModel := doc["model"]; rawModel != nil && !isJSONNull(rawModel) {
		if _, err := parseString(rawModel, "model"); err != nil {
			return err
		}
	}
	if rawStore := doc["store"]; rawStore != nil && !isJSONNull(rawStore) {
		store, err := parseBool(rawStore, "store")
		if err != nil {
			return err
		}
		if store {
			return fmt.Errorf("store=true is not supported on bridged Anthropic surfaces")
		}
	}
	if rawN := doc["n"]; rawN != nil && !isJSONNull(rawN) {
		n, err := parsePositiveInt(rawN, "n")
		if err != nil || n != 1 {
			return fmt.Errorf("n must be 1")
		}
	}
	if rawRF := doc["response_format"]; rawRF != nil && !isJSONNull(rawRF) {
		var rf map[string]json.RawMessage
		if err := json.Unmarshal(rawRF, &rf); err != nil || rf == nil {
			return fmt.Errorf("response_format must be an object")
		}
		t, err := parseString(rf["type"], "response_format.type")
		if err != nil || t != "text" {
			return fmt.Errorf("unsupported response_format type %q", t)
		}
	}
	return nil
}

func applyOpenAIGenParams(doc map[string]json.RawMessage, out map[string]any) error {
	if doc["temperature"] != nil && !isJSONNull(doc["temperature"]) {
		t, err := parseFloatBound(doc["temperature"], "temperature", 0, 1.0)
		if err != nil {
			return err
		}
		out["temperature"] = t
	}
	if doc["top_p"] != nil && !isJSONNull(doc["top_p"]) {
		p, err := parseFloatBound(doc["top_p"], "top_p", 0, 1.0)
		if err != nil {
			return err
		}
		out["top_p"] = p
	}
	if rawStop := doc["stop"]; rawStop != nil && !isJSONNull(rawStop) {
		if s, err := parseString(rawStop, "stop"); err == nil {
			if s != "" {
				out["stop_sequences"] = []string{s}
			}
		} else {
			var stops []string
			if err := json.Unmarshal(rawStop, &stops); err != nil {
				return fmt.Errorf("stop must be a string or string array")
			}
			if len(stops) > 0 {
				out["stop_sequences"] = stops
			}
		}
	}
	if rawEffort := doc["reasoning_effort"]; rawEffort != nil && !isJSONNull(rawEffort) {
		rawStr, err := parseString(rawEffort, "reasoning_effort")
		if err != nil {
			return err
		}
		if rawStr == "none" {
			out["thinking"] = map[string]any{"type": "disabled"}
		} else {
			var effort string
			switch rawStr {
			case "minimal", "low":
				effort = "low"
			case "medium":
				effort = "medium"
			case "high":
				effort = "high"
			case "xhigh":
				effort = "max"
			default:
				return fmt.Errorf("unsupported reasoning_effort %q", rawStr)
			}
			out["thinking"] = map[string]any{"type": "adaptive"}
			out["output_config"] = map[string]any{"effort": effort}
		}
	}
	if rawUser := doc["user"]; rawUser != nil && !isJSONNull(rawUser) {
		u, err := parseString(rawUser, "user")
		if err != nil {
			return err
		}
		if u != "" {
			out["metadata"] = map[string]any{"user_id": u}
		}
	}
	return nil
}

func applyOpenAIToolsAndChoice(doc map[string]json.RawMessage, out map[string]any) error {
	if rawTools := doc["tools"]; rawTools != nil && !isJSONNull(rawTools) {
		tools, err := parseOpenAITools(rawTools)
		if err != nil {
			return err
		}
		if len(tools) > 0 {
			out["tools"] = tools
		}
	}

	disableParallel := false
	if rawParallel := doc["parallel_tool_calls"]; rawParallel != nil && !isJSONNull(rawParallel) {
		p, err := parseBool(rawParallel, "parallel_tool_calls")
		if err != nil {
			return err
		}
		disableParallel = !p
	}

	var toolChoice map[string]any
	if rawTC := doc["tool_choice"]; rawTC != nil && !isJSONNull(rawTC) {
		var err error
		toolChoice, err = parseOpenAIToolChoice(rawTC)
		if err != nil {
			return err
		}
	}
	if disableParallel {
		if toolChoice == nil {
			toolChoice = map[string]any{"type": "auto"}
		}
		if toolChoice["type"] != "none" {
			toolChoice["disable_parallel_tool_use"] = true
		}
	}
	if toolChoice != nil {
		out["tool_choice"] = toolChoice
	}
	return nil
}

func parseOpenAITextParts(raw json.RawMessage) ([]any, string, error) {
	if s, err := parseString(raw, "content"); err == nil {
		return []any{map[string]any{"type": "text", "text": s}}, s, nil
	}
	var parts []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, "", fmt.Errorf("message content must be a string or parts array")
	}
	var blocks []any
	var texts []string
	for _, p := range parts {
		if p == nil {
			return nil, "", fmt.Errorf("content part must be an object")
		}
		t, err := parseString(p["type"], "part.type")
		if err != nil {
			return nil, "", err
		}
		switch t {
		case "text", "input_text":
			txt, err := parseString(p["text"], "part.text")
			if err != nil {
				return nil, "", err
			}
			blocks = append(blocks, map[string]any{"type": "text", "text": txt})
			texts = append(texts, txt)
		case "image_url":
			var iu map[string]json.RawMessage
			if err := json.Unmarshal(p["image_url"], &iu); err != nil || iu == nil {
				return nil, "", fmt.Errorf("image_url must be an object")
			}
			urlStr, err := parseString(iu["url"], "image_url.url")
			if err != nil {
				return nil, "", err
			}
			mediaType, b64, err := parseDataImageURI(urlStr)
			if err != nil {
				return nil, "", err
			}
			blocks = append(blocks, map[string]any{
				"type": "image",
				"source": map[string]any{
					"type":       "base64",
					"media_type": mediaType,
					"data":       b64,
				},
			})
		default:
			return nil, "", fmt.Errorf("unsupported OpenAI content part type %q", t)
		}
	}
	return blocks, strings.Join(texts, "\n"), nil
}

func parseDataImageURI(raw string) (string, string, error) {
	if !strings.HasPrefix(raw, "data:") {
		return "", "", fmt.Errorf("only base64 data:image/* URIs are supported")
	}
	rest := strings.TrimPrefix(raw, "data:")
	meta, b64, ok := strings.Cut(rest, ",")
	if !ok {
		return "", "", fmt.Errorf("malformed data URI")
	}
	mediaType, encoding, hasEnc := strings.Cut(meta, ";")
	if !hasEnc || encoding != "base64" || !allowedImageMediaType(mediaType) {
		return "", "", fmt.Errorf("unsupported image data URI media type %q", mediaType)
	}
	decoded, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(decoded) == 0 {
		return "", "", fmt.Errorf("invalid base64 image data")
	}
	return mediaType, b64, nil
}

func parseOpenAIMessageEnvelope(idx int, rawMsg json.RawMessage) (string, map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(rawMsg, &m); err != nil || m == nil {
		return "", nil, fmt.Errorf("messages[%d] must be an object", idx)
	}
	if err := checkCaseSpelling(m, "role", "content", "name", "tool_calls", "tool_call_id", "refusal", "reasoning_content"); err != nil {
		return "", nil, err
	}
	for k := range m {
		switch k {
		case "role", "content", "name", "tool_calls", "tool_call_id", "refusal", "reasoning_content":
		default:
			return "", nil, fmt.Errorf("unsupported OpenAI message field %q", k)
		}
	}
	role, err := parseString(m["role"], "messages[].role")
	if err != nil {
		return "", nil, err
	}
	return role, m, nil
}

func parseOpenAISystemParts(role string, rawContent json.RawMessage) ([]string, error) {
	if isJSONNull(rawContent) {
		return nil, fmt.Errorf("%s message requires content", role)
	}
	blocks, _, err := parseOpenAITextParts(rawContent)
	if err != nil {
		return nil, err
	}
	var parts []string
	for _, b := range blocks {
		bm, ok := b.(map[string]any)
		if !ok || bm["type"] != "text" {
			return nil, fmt.Errorf("%s message cannot contain non-text parts", role)
		}
		if txt, _ := bm["text"].(string); txt != "" {
			parts = append(parts, txt)
		}
	}
	return parts, nil
}

func parseOpenAIToolCall(tc map[string]json.RawMessage) (map[string]any, error) {
	if tc == nil {
		return nil, fmt.Errorf("tool_call must be an object")
	}
	for k := range tc {
		if k != "id" && k != "type" && k != "function" {
			return nil, fmt.Errorf("unsupported tool_call field %q", k)
		}
	}
	tcID, err := parseString(tc["id"], "tool_calls[].id")
	if err != nil || strings.TrimSpace(tcID) == "" {
		return nil, fmt.Errorf("tool_calls[].id is required")
	}
	tcType, err := parseString(tc["type"], "tool_calls[].type")
	if err != nil || tcType != "function" {
		return nil, fmt.Errorf("unsupported tool_call type %q", tcType)
	}
	var fn map[string]json.RawMessage
	if err := json.Unmarshal(tc["function"], &fn); err != nil || fn == nil {
		return nil, fmt.Errorf("tool_calls[].function must be an object")
	}
	fnName, err := parseString(fn["name"], "tool_calls[].function.name")
	if err != nil || strings.TrimSpace(fnName) == "" {
		return nil, fmt.Errorf("tool_calls[].function.name is required")
	}
	argsStr := "{}"
	if fn["arguments"] != nil && !isJSONNull(fn["arguments"]) {
		argsStr, err = parseString(fn["arguments"], "tool_calls[].function.arguments")
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(argsStr) == "" {
			argsStr = "{}"
		}
	}
	var input map[string]any
	if err := json.Unmarshal([]byte(argsStr), &input); err != nil || input == nil {
		return nil, fmt.Errorf("tool_calls[].function.arguments must decode to a JSON object")
	}
	return map[string]any{
		"type":  "tool_use",
		"id":    tcID,
		"name":  fnName,
		"input": input,
	}, nil
}

func parseOpenAIAssistantBlocks(m map[string]json.RawMessage) ([]any, error) {
	var blocks []any
	if m["content"] != nil && !isJSONNull(m["content"]) {
		cBlocks, text, err := parseOpenAITextParts(m["content"])
		if err != nil {
			return nil, err
		}
		for _, b := range cBlocks {
			if bm, ok := b.(map[string]any); ok && bm["type"] != "text" {
				return nil, fmt.Errorf("assistant message cannot contain non-text content parts")
			}
		}
		if text != "" || len(cBlocks) > 0 {
			// Skip empty string content when tool_calls are present.
			if !(text == "" && m["tool_calls"] != nil && !isJSONNull(m["tool_calls"])) {
				blocks = append(blocks, cBlocks...)
			}
		}
	}
	if m["tool_calls"] != nil && !isJSONNull(m["tool_calls"]) {
		var toolCalls []map[string]json.RawMessage
		if err := json.Unmarshal(m["tool_calls"], &toolCalls); err != nil {
			return nil, fmt.Errorf("tool_calls must be an array")
		}
		for _, tc := range toolCalls {
			block, err := parseOpenAIToolCall(tc)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, block)
		}
	}
	if len(blocks) == 0 {
		return nil, fmt.Errorf("assistant message must have content or tool_calls")
	}
	return blocks, nil
}

func parseOpenAIToolResultBlock(m map[string]json.RawMessage) (map[string]any, error) {
	callID, err := parseString(m["tool_call_id"], "tool_call_id")
	if err != nil || strings.TrimSpace(callID) == "" {
		return nil, fmt.Errorf("tool message requires tool_call_id")
	}
	var content any = ""
	if m["content"] != nil && !isJSONNull(m["content"]) {
		if s, err := parseString(m["content"], "tool.content"); err == nil {
			content = s
		} else {
			blocks, _, err := parseOpenAITextParts(m["content"])
			if err != nil {
				return nil, err
			}
			content = blocks
		}
	}
	return map[string]any{
		"type":        "tool_result",
		"tool_use_id": callID,
		"content":     content,
	}, nil
}

func parseOpenAIMessages(inMsgs []json.RawMessage) ([]string, []anthropicMessage, error) {
	var systemParts []string
	var messages []anthropicMessage

	appendMsg := func(role string, blocks []any) {
		if len(messages) > 0 && messages[len(messages)-1].Role == role {
			messages[len(messages)-1].Content = append(messages[len(messages)-1].Content, blocks...)
			return
		}
		messages = append(messages, anthropicMessage{Role: role, Content: blocks})
	}

	for idx, rawMsg := range inMsgs {
		role, m, err := parseOpenAIMessageEnvelope(idx, rawMsg)
		if err != nil {
			return nil, nil, err
		}
		switch role {
		case "system", "developer":
			parts, err := parseOpenAISystemParts(role, m["content"])
			if err != nil {
				return nil, nil, err
			}
			systemParts = append(systemParts, parts...)

		case "user":
			if isJSONNull(m["content"]) {
				return nil, nil, fmt.Errorf("user message requires content")
			}
			blocks, _, err := parseOpenAITextParts(m["content"])
			if err != nil {
				return nil, nil, err
			}
			if len(blocks) == 0 {
				return nil, nil, fmt.Errorf("user message requires non-empty content")
			}
			appendMsg("user", blocks)

		case "assistant":
			blocks, err := parseOpenAIAssistantBlocks(m)
			if err != nil {
				return nil, nil, err
			}
			appendMsg("assistant", blocks)

		case "tool":
			block, err := parseOpenAIToolResultBlock(m)
			if err != nil {
				return nil, nil, err
			}
			appendMsg("user", []any{block})

		default:
			return nil, nil, fmt.Errorf("unsupported OpenAI message role %q", role)
		}
	}

	if len(messages) == 0 || messages[0].Role != "user" {
		return nil, nil, fmt.Errorf("messages must contain at least one non-system user message first")
	}
	return systemParts, messages, nil
}

func parseOpenAITools(raw json.RawMessage) ([]map[string]any, error) {
	var tools []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &tools); err != nil {
		return nil, fmt.Errorf("tools must be an array")
	}
	var out []map[string]any
	for _, tool := range tools {
		if tool == nil {
			return nil, fmt.Errorf("tool must be an object")
		}
		for k := range tool {
			if k != "type" && k != "function" {
				return nil, fmt.Errorf("unsupported OpenAI tool field %q", k)
			}
		}
		kind, err := parseString(tool["type"], "tools[].type")
		if err != nil || kind != "function" {
			return nil, fmt.Errorf("unsupported OpenAI tool type %q", kind)
		}
		var fn map[string]json.RawMessage
		if err := json.Unmarshal(tool["function"], &fn); err != nil || fn == nil {
			return nil, fmt.Errorf("tools[].function must be an object")
		}
		for k := range fn {
			switch k {
			case "name", "description", "parameters", "strict":
			default:
				return nil, fmt.Errorf("unsupported OpenAI function tool field %q", k)
			}
		}
		name, err := parseString(fn["name"], "tools[].function.name")
		if err != nil || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("tools[].function.name is required")
		}
		schema, err := normalizeJSONSchema(fn["parameters"])
		if err != nil {
			return nil, fmt.Errorf("invalid function parameters schema: %w", err)
		}
		entry := map[string]any{
			"name":         name,
			"input_schema": schema,
		}
		if fn["description"] != nil && !isJSONNull(fn["description"]) {
			desc, err := parseString(fn["description"], "tools[].function.description")
			if err != nil {
				return nil, err
			}
			entry["description"] = desc
		}
		if fn["strict"] != nil && !isJSONNull(fn["strict"]) {
			strictVal, err := parseBool(fn["strict"], "tools[].function.strict")
			if err != nil {
				return nil, err
			}
			entry["strict"] = strictVal
		}
		out = append(out, entry)
	}
	return out, nil
}

func parseOpenAIToolChoice(raw json.RawMessage) (map[string]any, error) {
	if s, err := parseString(raw, "tool_choice"); err == nil {
		switch s {
		case "auto":
			return map[string]any{"type": "auto"}, nil
		case "none":
			return map[string]any{"type": "none"}, nil
		case "required":
			return map[string]any{"type": "any"}, nil
		default:
			return nil, fmt.Errorf("unsupported tool_choice %q", s)
		}
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("tool_choice must be a string or function selector object")
	}
	for k := range obj {
		if k != "type" && k != "function" {
			return nil, fmt.Errorf("unsupported tool_choice field %q", k)
		}
	}
	kind, err := parseString(obj["type"], "tool_choice.type")
	if err != nil || kind != "function" {
		return nil, fmt.Errorf("unsupported tool_choice type %q", kind)
	}
	var fn map[string]json.RawMessage
	if err := json.Unmarshal(obj["function"], &fn); err != nil || fn == nil {
		return nil, fmt.Errorf("tool_choice.function must be an object")
	}
	for k := range fn {
		if k != "name" {
			return nil, fmt.Errorf("unsupported tool_choice.function field %q", k)
		}
	}
	name, err := parseString(fn["name"], "tool_choice.function.name")
	if err != nil || strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("tool_choice.function.name is required")
	}
	return map[string]any{"type": "tool", "name": name}, nil
}
