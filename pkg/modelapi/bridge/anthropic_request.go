package bridge

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

type parsedAnthropicBlock struct {
	kind      string // "text", "image", "thinking", "tool_use", "tool_result"
	text      string
	thinking  string
	signature string
	mediaType string
	b64Data   string
	toolID    string
	toolName  string
	toolInput map[string]any
	isError   bool
	trTexts   []string
	trImages  []parsedAnthropicImage
}

type parsedAnthropicImage struct {
	mediaType string
	b64Data   string
}

type parsedAnthropicMessage struct {
	role   string
	blocks []parsedAnthropicBlock
}

type parsedAnthropicTool struct {
	name        string
	description string
	hasDesc     bool
	inputSchema any
	hasStrict   bool
	strict      bool
}

type parsedAnthropicToolChoice struct {
	kind                   string // "auto", "any", "tool", "none"
	name                   string
	hasDisableParallel     bool
	disableParallelToolUse bool
}

type parsedAnthropicRequest struct {
	systemText      string
	hasSystem       bool
	messages        []parsedAnthropicMessage
	maxTokens       int64
	stream          bool
	hasStream       bool
	hasTemperature  bool
	temperature     float64
	hasTopP         bool
	topP            float64
	hasTopK         bool
	topK            int64
	stopSequences   []string
	tools           []parsedAnthropicTool
	toolChoice      *parsedAnthropicToolChoice
	thinkingType    string // "", "enabled", "disabled", "adaptive"
	thinkingBudget  int64
	effort          string // "", "low", "medium", "high", "max"
	hasMetadataUser bool
	metadataUserID  string
	toolIDToName    map[string]string
}

func translateAnthropicToOpenAIChat(targetModel string, isStream bool, body []byte) ([]byte, bool, error) {
	req, err := parseAnthropicRequest(isStream, body, false)
	if err != nil {
		return nil, false, err
	}

	out := map[string]any{
		"model":                 targetModel,
		"max_completion_tokens": req.maxTokens,
	}
	if req.stream {
		out["stream"] = true
		out["stream_options"] = map[string]any{"include_usage": true}
	} else if req.hasStream {
		out["stream"] = false
	}
	if req.hasTemperature {
		out["temperature"] = req.temperature
	}
	if req.hasTopP {
		out["top_p"] = req.topP
	}
	if len(req.stopSequences) > 0 {
		out["stop"] = req.stopSequences
	}
	if req.hasMetadataUser && req.metadataUserID != "" {
		out["user"] = req.metadataUserID
	}

	if effort, ok := mapAnthropicThinkingToOpenAI(req.thinkingType, req.thinkingBudget, req.effort); ok {
		out["reasoning_effort"] = effort
	}

	var outMsgs []map[string]any
	if req.hasSystem && req.systemText != "" {
		outMsgs = append(outMsgs, map[string]any{
			"role":    "system",
			"content": req.systemText,
		})
	}

	for _, msg := range req.messages {
		switch msg.role {
		case "user":
			var userParts []any
			flushUser := func() {
				if len(userParts) == 0 {
					return
				}
				if len(userParts) == 1 {
					if part, ok := userParts[0].(map[string]any); ok && part["type"] == "text" {
						outMsgs = append(outMsgs, map[string]any{
							"role":    "user",
							"content": part["text"],
						})
						userParts = nil
						return
					}
				}
				outMsgs = append(outMsgs, map[string]any{
					"role":    "user",
					"content": userParts,
				})
				userParts = nil
			}
			for _, b := range msg.blocks {
				switch b.kind {
				case "tool_result":
					flushUser()
					if len(b.trImages) > 0 {
						return nil, false, fmt.Errorf("image blocks inside tool_result are unsupported for OpenAI Chat")
					}
					content := strings.Join(b.trTexts, "\n")
					if b.isError {
						errObj := map[string]any{"is_error": true}
						if content != "" {
							errObj["content"] = content
						}
						encoded, _ := json.Marshal(errObj)
						content = string(encoded)
					}
					outMsgs = append(outMsgs, map[string]any{
						"role":         "tool",
						"tool_call_id": b.toolID,
						"content":      content,
					})
				case "text":
					userParts = append(userParts, map[string]any{
						"type": "text",
						"text": b.text,
					})
				case "image":
					userParts = append(userParts, map[string]any{
						"type": "image_url",
						"image_url": map[string]any{
							"url": fmt.Sprintf("data:%s;base64,%s", b.mediaType, b.b64Data),
						},
					})
				}
			}
			flushUser()

		case "assistant":
			var textParts []string
			var toolCalls []any
			for _, b := range msg.blocks {
				switch b.kind {
				case "thinking", "redacted_thinking":
					// OpenAI Chat request messages do not carry Anthropic thinking blocks.
				case "text":
					textParts = append(textParts, b.text)
				case "tool_use":
					argsBytes, err := json.Marshal(b.toolInput)
					if err != nil {
						return nil, false, fmt.Errorf("invalid tool_use input: %w", err)
					}
					toolCalls = append(toolCalls, map[string]any{
						"id":   b.toolID,
						"type": "function",
						"function": map[string]any{
							"name":      b.toolName,
							"arguments": string(argsBytes),
						},
					})
				}
			}
			if len(textParts) == 0 && len(toolCalls) == 0 {
				return nil, false, fmt.Errorf("assistant message has no translatable text or tool_use blocks")
			}
			m := map[string]any{"role": "assistant"}
			if len(textParts) > 0 {
				m["content"] = strings.Join(textParts, "")
			} else {
				m["content"] = nil
			}
			if len(toolCalls) > 0 {
				m["tool_calls"] = toolCalls
			}
			outMsgs = append(outMsgs, m)
		}
	}
	out["messages"] = outMsgs

	if len(req.tools) > 0 {
		tools := make([]map[string]any, 0, len(req.tools))
		for _, t := range req.tools {
			fn := map[string]any{
				"name":       t.name,
				"parameters": t.inputSchema,
			}
			if t.hasDesc {
				fn["description"] = t.description
			}
			if t.hasStrict {
				fn["strict"] = t.strict
			}
			tools = append(tools, map[string]any{
				"type":     "function",
				"function": fn,
			})
		}
		out["tools"] = tools
	}

	if req.toolChoice != nil {
		switch req.toolChoice.kind {
		case "auto":
			out["tool_choice"] = "auto"
		case "any":
			out["tool_choice"] = "required"
		case "none":
			out["tool_choice"] = "none"
		case "tool":
			out["tool_choice"] = map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": req.toolChoice.name,
				},
			}
		}
		if req.toolChoice.hasDisableParallel && req.toolChoice.kind != "none" {
			out["parallel_tool_calls"] = !req.toolChoice.disableParallelToolUse
		}
	}

	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, false, err
	}
	return encoded, req.stream, nil
}

func translateAnthropicToGenAI(targetModel string, isStream bool, body []byte) ([]byte, bool, error) {
	req, err := parseAnthropicRequest(isStream, body, true)
	if err != nil {
		return nil, false, err
	}

	out := map[string]any{}
	if req.hasSystem && req.systemText != "" {
		out["systemInstruction"] = map[string]any{
			"role":  "system",
			"parts": []any{map[string]any{"text": req.systemText}},
		}
	}

	var contents []map[string]any
	appendContent := func(role string, parts []any) {
		if len(parts) == 0 {
			return
		}
		if len(contents) > 0 && contents[len(contents)-1]["role"] == role {
			existing := contents[len(contents)-1]["parts"].([]any)
			contents[len(contents)-1]["parts"] = append(existing, parts...)
			return
		}
		contents = append(contents, map[string]any{
			"role":  role,
			"parts": parts,
		})
	}

	for _, msg := range req.messages {
		var parts []any
		role := "user"
		if msg.role == "assistant" {
			role = "model"
		}
		for _, b := range msg.blocks {
			switch b.kind {
			case "text":
				parts = append(parts, map[string]any{"text": b.text})
			case "image":
				parts = append(parts, map[string]any{
					"inlineData": map[string]any{
						"mimeType": b.mediaType,
						"data":     b.b64Data,
					},
				})
			case "thinking":
				p := map[string]any{
					"text":    b.thinking,
					"thought": true,
				}
				if b.signature != "" {
					p["thoughtSignature"] = b.signature
				}
				parts = append(parts, p)
			case "redacted_thinking":
				// Encrypted Anthropic redacted_thinking blocks have no GenAI representation.
			case "tool_use":
				parts = append(parts, map[string]any{
					"functionCall": map[string]any{
						"id":   b.toolID,
						"name": b.toolName,
						"args": b.toolInput,
					},
				})
			case "tool_result":
				fnName, ok := req.toolIDToName[b.toolID]
				if !ok || fnName == "" {
					return nil, false, fmt.Errorf("tool_result references unknown tool_use_id %q", b.toolID)
				}
				joined := strings.Join(b.trTexts, "\n")
				respObj := map[string]any{}
				if b.isError {
					respObj["error"] = joined
				} else {
					respObj["result"] = joined
				}
				parts = append(parts, map[string]any{
					"functionResponse": map[string]any{
						"id":       b.toolID,
						"name":     fnName,
						"response": respObj,
					},
				})
				for _, img := range b.trImages {
					parts = append(parts, map[string]any{
						"inlineData": map[string]any{
							"mimeType": img.mediaType,
							"data":     img.b64Data,
						},
					})
				}
			}
		}
		if len(parts) == 0 {
			return nil, false, fmt.Errorf("%s message has no translatable blocks", msg.role)
		}
		appendContent(role, parts)
	}
	if len(contents) == 0 {
		return nil, false, fmt.Errorf("messages produced no valid GenAI contents")
	}
	out["contents"] = contents

	if len(req.tools) > 0 {
		decls := make([]map[string]any, 0, len(req.tools))
		for _, t := range req.tools {
			decl := map[string]any{
				"name":       t.name,
				"parameters": t.inputSchema,
			}
			if t.hasDesc {
				decl["description"] = t.description
			}
			decls = append(decls, decl)
		}
		out["tools"] = []any{
			map[string]any{"functionDeclarations": decls},
		}
	}

	if req.toolChoice != nil {
		if req.toolChoice.hasDisableParallel && req.toolChoice.disableParallelToolUse {
			return nil, false, fmt.Errorf("disable_parallel_tool_use is not supported on GenAI bridges")
		}
		fcc := map[string]any{}
		switch req.toolChoice.kind {
		case "auto":
			fcc["mode"] = "AUTO"
		case "any":
			fcc["mode"] = "ANY"
		case "none":
			fcc["mode"] = "NONE"
		case "tool":
			fcc["mode"] = "ANY"
			fcc["allowedFunctionNames"] = []string{req.toolChoice.name}
		}
		out["toolConfig"] = map[string]any{
			"functionCallingConfig": fcc,
		}
	}

	genCfg := map[string]any{
		"maxOutputTokens": req.maxTokens,
	}
	if req.hasTemperature {
		genCfg["temperature"] = req.temperature
	}
	if req.hasTopP {
		genCfg["topP"] = req.topP
	}
	if req.hasTopK {
		genCfg["topK"] = req.topK
	}
	if len(req.stopSequences) > 0 {
		genCfg["stopSequences"] = req.stopSequences
	}
	if tc := buildGenAIThinkingConfig(req.thinkingType, req.thinkingBudget, req.effort); tc != nil {
		genCfg["thinkingConfig"] = tc
	}
	out["generationConfig"] = genCfg

	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, false, err
	}
	return encoded, req.stream, nil
}

func mapAnthropicThinkingToOpenAI(thinkingType string, budget int64, effort string) (string, bool) {
	switch {
	case effort != "":
		switch effort {
		case "low":
			return "low", true
		case "medium":
			return "medium", true
		case "high", "max":
			return "high", true
		}
	case thinkingType == "disabled":
		return "none", true
	case thinkingType == "adaptive":
		return "medium", true
	case thinkingType == "enabled":
		if budget <= 2048 {
			return "low", true
		}
		if budget <= 8192 {
			return "medium", true
		}
		return "high", true
	}
	return "", false
}

func buildGenAIThinkingConfig(thinkingType string, budget int64, effort string) map[string]any {
	switch {
	case effort != "":
		var level string
		switch effort {
		case "low":
			level = "LOW"
		case "medium":
			level = "MEDIUM"
		case "high", "max":
			level = "HIGH"
		}
		return map[string]any{"thinkingLevel": level}
	case thinkingType == "disabled":
		return map[string]any{"thinkingBudget": int64(0)}
	case thinkingType == "enabled":
		return map[string]any{"thinkingBudget": budget}
	case thinkingType == "adaptive":
		return map[string]any{"thinkingLevel": "MEDIUM"}
	}
	return nil
}

func parseAnthropicRequest(isStream bool, body []byte, isGenAI bool) (parsedAnthropicRequest, error) {
	var out parsedAnthropicRequest
	out.toolIDToName = map[string]string{}

	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		return out, fmt.Errorf("JSON object required")
	}
	if err := checkCaseSpelling(doc,
		"model", "messages", "system", "max_tokens", "stream",
		"temperature", "top_p", "top_k", "stop_sequences",
		"tools", "tool_choice", "thinking", "output_config",
		"metadata", "cache_control", "context_management",
		"service_tier", "anthropic_version", "mcp_servers", "container",
	); err != nil {
		return out, err
	}
	for key := range doc {
		switch key {
		case "model", "messages", "system", "max_tokens", "stream",
			"temperature", "top_p", "stop_sequences",
			"tools", "tool_choice", "thinking", "output_config", "cache_control":
		case "top_k":
			if !isGenAI {
				return out, fmt.Errorf("unsupported Anthropic field %q for OpenAI Chat bridge", key)
			}
		case "metadata":
			if isGenAI {
				return out, fmt.Errorf("unsupported Anthropic field %q for GenAI bridge", key)
			}
		default:
			return out, fmt.Errorf("unsupported Anthropic field %q", key)
		}
	}

	if rawCC, exists := doc["cache_control"]; exists {
		if err := validateAnthropicCacheControl(rawCC, "cache_control"); err != nil {
			return out, err
		}
	}

	if rawModel, exists := doc["model"]; exists {
		m, err := parseString(rawModel, "model")
		if err != nil || strings.TrimSpace(m) == "" {
			return out, fmt.Errorf("model must be a non-empty string")
		}
	}

	rawMax, hasMax := doc["max_tokens"]
	if !hasMax {
		return out, fmt.Errorf("max_tokens is required")
	}
	maxTok, err := parsePositiveInt(rawMax, "max_tokens")
	if err != nil {
		return out, err
	}
	out.maxTokens = maxTok

	out.stream = isStream
	if rawStream, exists := doc["stream"]; exists {
		bodyStream, err := parseBool(rawStream, "stream")
		if err != nil {
			return out, err
		}
		out.hasStream = true
		if isStream && !bodyStream {
			return out, fmt.Errorf("conflicting stream flags")
		}
		out.stream = bodyStream
	}

	if rawSys, exists := doc["system"]; exists {
		sysText, err := parseAnthropicSystem(rawSys)
		if err != nil {
			return out, err
		}
		out.hasSystem = true
		out.systemText = sysText
	}

	if rawTemp, exists := doc["temperature"]; exists {
		t, err := parseFloatBound(rawTemp, "temperature", 0, 1.0)
		if err != nil {
			return out, err
		}
		out.hasTemperature = true
		out.temperature = t
	}
	if rawTopP, exists := doc["top_p"]; exists {
		p, err := parseFloatBound(rawTopP, "top_p", 0, 1.0)
		if err != nil {
			return out, err
		}
		out.hasTopP = true
		out.topP = p
	}
	if rawTopK, exists := doc["top_k"]; exists {
		k, err := parsePositiveInt(rawTopK, "top_k")
		if err != nil {
			return out, err
		}
		out.hasTopK = true
		out.topK = k
	}
	if rawStops, exists := doc["stop_sequences"]; exists {
		if isJSONNull(rawStops) {
			return out, fmt.Errorf("stop_sequences must be an array of strings")
		}
		var rawItems []json.RawMessage
		if err := json.Unmarshal(rawStops, &rawItems); err != nil {
			return out, fmt.Errorf("stop_sequences must be an array of strings")
		}
		stops := make([]string, 0, len(rawItems))
		for i, item := range rawItems {
			s, err := parseString(item, fmt.Sprintf("stop_sequences[%d]", i))
			if err != nil {
				return out, err
			}
			stops = append(stops, s)
		}
		out.stopSequences = stops
	}

	if rawMeta, exists := doc["metadata"]; exists {
		if isJSONNull(rawMeta) {
			return out, fmt.Errorf("metadata must be an object")
		}
		var meta map[string]json.RawMessage
		if err := json.Unmarshal(rawMeta, &meta); err != nil || meta == nil {
			return out, fmt.Errorf("metadata must be an object")
		}
		if err := checkCaseSpelling(meta, "user_id"); err != nil {
			return out, err
		}
		for k := range meta {
			if k != "user_id" {
				return out, fmt.Errorf("unsupported metadata field %q", k)
			}
		}
		if rawUID, hasUID := meta["user_id"]; hasUID {
			uid, err := parseString(rawUID, "metadata.user_id")
			if err != nil {
				return out, err
			}
			out.hasMetadataUser = true
			out.metadataUserID = uid
		}
	}

	if rawThinking, exists := doc["thinking"]; exists {
		if isJSONNull(rawThinking) {
			return out, fmt.Errorf("thinking must be an object")
		}
		var th map[string]json.RawMessage
		if err := json.Unmarshal(rawThinking, &th); err != nil || th == nil {
			return out, fmt.Errorf("thinking must be an object")
		}
		if err := checkCaseSpelling(th, "type", "budget_tokens"); err != nil {
			return out, err
		}
		for k := range th {
			if k != "type" && k != "budget_tokens" {
				return out, fmt.Errorf("unsupported thinking field %q", k)
			}
		}
		kind, err := parseString(th["type"], "thinking.type")
		if err != nil {
			return out, err
		}
		_, hasBudget := th["budget_tokens"]
		switch kind {
		case "enabled":
			if !hasBudget {
				return out, fmt.Errorf("thinking.budget_tokens is required when thinking.type is enabled")
			}
			budget, err := parsePositiveInt(th["budget_tokens"], "thinking.budget_tokens")
			if err != nil {
				return out, err
			}
			if budget > out.maxTokens {
				return out, fmt.Errorf("thinking.budget_tokens %d exceeds max_tokens %d", budget, out.maxTokens)
			}
			out.thinkingType = kind
			out.thinkingBudget = budget
		case "disabled", "adaptive":
			if hasBudget {
				return out, fmt.Errorf("thinking.budget_tokens is only allowed when thinking.type is enabled")
			}
			out.thinkingType = kind
		default:
			return out, fmt.Errorf("unsupported thinking type %q", kind)
		}
	}

	if rawOC, exists := doc["output_config"]; exists {
		if isJSONNull(rawOC) {
			return out, fmt.Errorf("output_config must be an object")
		}
		var oc map[string]json.RawMessage
		if err := json.Unmarshal(rawOC, &oc); err != nil || oc == nil {
			return out, fmt.Errorf("output_config must be an object")
		}
		if err := checkCaseSpelling(oc, "effort", "format"); err != nil {
			return out, err
		}
		for k := range oc {
			if k != "effort" {
				return out, fmt.Errorf("unsupported output_config field %q", k)
			}
		}
		if rawEffort, hasEffort := oc["effort"]; hasEffort {
			eff, err := parseString(rawEffort, "output_config.effort")
			if err != nil {
				return out, err
			}
			switch eff {
			case "low", "medium", "high", "max":
				out.effort = eff
			default:
				return out, fmt.Errorf("unsupported output_config.effort %q", eff)
			}
		}
	}

	if out.effort != "" && (out.thinkingType == "disabled" || out.thinkingType == "enabled") {
		return out, fmt.Errorf("output_config.effort conflicts with thinking.type %q", out.thinkingType)
	}

	rawMessages, hasMessages := doc["messages"]
	if !hasMessages || isJSONNull(rawMessages) {
		return out, fmt.Errorf("messages is required")
	}
	var rawMsgList []json.RawMessage
	if err := json.Unmarshal(rawMessages, &rawMsgList); err != nil || len(rawMsgList) == 0 {
		return out, fmt.Errorf("messages must be a non-empty array")
	}
	msgs, err := parseAnthropicMessages(rawMsgList, out.toolIDToName)
	if err != nil {
		return out, err
	}
	out.messages = msgs

	declaredToolNames := map[string]bool{}
	if rawTools, exists := doc["tools"]; exists {
		tools, err := parseAnthropicTools(rawTools, isGenAI)
		if err != nil {
			return out, err
		}
		for _, t := range tools {
			declaredToolNames[t.name] = true
		}
		out.tools = tools
	}

	if rawTC, exists := doc["tool_choice"]; exists {
		tc, err := parseAnthropicToolChoice(rawTC, declaredToolNames)
		if err != nil {
			return out, err
		}
		out.toolChoice = tc
	}

	return out, nil
}

func parseAnthropicSystem(raw json.RawMessage) (string, error) {
	if isJSONNull(raw) {
		return "", fmt.Errorf("system must be a string or non-empty text blocks array")
	}
	if s, err := parseString(raw, "system"); err == nil {
		return s, nil
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(raw, &blocks); err != nil || len(blocks) == 0 {
		return "", fmt.Errorf("system must be a string or non-empty text blocks array")
	}
	var texts []string
	for i, rawBlock := range blocks {
		var blk map[string]json.RawMessage
		if err := json.Unmarshal(rawBlock, &blk); err != nil || blk == nil {
			return "", fmt.Errorf("system[%d] must be an object", i)
		}
		if err := checkCaseSpelling(blk, "type", "text", "cache_control"); err != nil {
			return "", err
		}
		for k := range blk {
			if k != "type" && k != "text" && k != "cache_control" {
				return "", fmt.Errorf("unsupported system block field %q", k)
			}
		}
		if rawCC, hasCC := blk["cache_control"]; hasCC {
			if err := validateAnthropicCacheControl(rawCC, fmt.Sprintf("system[%d].cache_control", i)); err != nil {
				return "", err
			}
		}
		t, err := parseString(blk["type"], "system[].type")
		if err != nil || t != "text" {
			return "", fmt.Errorf("system blocks only support type \"text\"")
		}
		txt, err := parseString(blk["text"], "system[].text")
		if err != nil {
			return "", err
		}
		texts = append(texts, txt)
	}
	return strings.Join(texts, "\n\n"), nil
}

func parseAnthropicMessages(rawMsgs []json.RawMessage, toolIDToName map[string]string) ([]parsedAnthropicMessage, error) {
	out := make([]parsedAnthropicMessage, 0, len(rawMsgs))
	for msgIdx, rawMsg := range rawMsgs {
		if isJSONNull(rawMsg) {
			return nil, fmt.Errorf("messages[%d] must be an object", msgIdx)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(rawMsg, &m); err != nil || m == nil {
			return nil, fmt.Errorf("messages[%d] must be an object", msgIdx)
		}
		if err := checkCaseSpelling(m, "role", "content"); err != nil {
			return nil, err
		}
		for k := range m {
			if k != "role" && k != "content" {
				return nil, fmt.Errorf("unsupported message field %q", k)
			}
		}
		role, err := parseString(m["role"], fmt.Sprintf("messages[%d].role", msgIdx))
		if err != nil || (role != "user" && role != "assistant") {
			return nil, fmt.Errorf("messages[%d].role must be \"user\" or \"assistant\"", msgIdx)
		}
		rawContent, hasContent := m["content"]
		if !hasContent || isJSONNull(rawContent) {
			return nil, fmt.Errorf("messages[%d].content is required", msgIdx)
		}
		var blocks []parsedAnthropicBlock
		if s, err := parseString(rawContent, "content"); err == nil {
			blocks = []parsedAnthropicBlock{{kind: "text", text: s}}
		} else {
			var rawBlocks []json.RawMessage
			if err := json.Unmarshal(rawContent, &rawBlocks); err != nil || len(rawBlocks) == 0 {
				return nil, fmt.Errorf("messages[%d].content must be a string or non-empty blocks array", msgIdx)
			}
			for blkIdx, rawBlk := range rawBlocks {
				blk, err := parseAnthropicContentBlock(msgIdx, blkIdx, role, rawBlk, toolIDToName)
				if err != nil {
					return nil, err
				}
				blocks = append(blocks, blk)
			}
		}
		out = append(out, parsedAnthropicMessage{role: role, blocks: blocks})
	}
	if len(out) == 0 || out[0].role != "user" {
		return nil, fmt.Errorf("messages must be non-empty and start with a user message")
	}
	return out, nil
}

func parseAnthropicContentBlock(msgIdx, blkIdx int, role string, rawBlk json.RawMessage, toolIDToName map[string]string) (parsedAnthropicBlock, error) {
	var out parsedAnthropicBlock
	if isJSONNull(rawBlk) {
		return out, fmt.Errorf("messages[%d].content[%d] must be an object", msgIdx, blkIdx)
	}
	var blk map[string]json.RawMessage
	if err := json.Unmarshal(rawBlk, &blk); err != nil || blk == nil {
		return out, fmt.Errorf("messages[%d].content[%d] must be an object", msgIdx, blkIdx)
	}
	if err := checkCaseSpelling(blk,
		"type", "text", "thinking", "signature", "data", "source",
		"id", "name", "input", "tool_use_id", "content", "is_error",
		"cache_control", "citations",
	); err != nil {
		return out, err
	}
	kind, err := parseString(blk["type"], "content[].type")
	if err != nil {
		return out, err
	}
	out.kind = kind

	switch kind {
	case "text":
		for k := range blk {
			if k != "type" && k != "text" && k != "cache_control" {
				return out, fmt.Errorf("unsupported text block field %q", k)
			}
		}
		if rawCC, hasCC := blk["cache_control"]; hasCC {
			if err := validateAnthropicCacheControl(rawCC, fmt.Sprintf("messages[%d].content[%d].cache_control", msgIdx, blkIdx)); err != nil {
				return out, err
			}
		}
		txt, err := parseString(blk["text"], "content[].text")
		if err != nil {
			return out, err
		}
		out.text = txt
		return out, nil

	case "image":
		if role != "user" {
			return out, fmt.Errorf("image blocks are only valid in user messages")
		}
		for k := range blk {
			if k != "type" && k != "source" && k != "cache_control" {
				return out, fmt.Errorf("unsupported image block field %q", k)
			}
		}
		if rawCC, hasCC := blk["cache_control"]; hasCC {
			if err := validateAnthropicCacheControl(rawCC, fmt.Sprintf("messages[%d].content[%d].cache_control", msgIdx, blkIdx)); err != nil {
				return out, err
			}
		}
		img, err := parseAnthropicImageSource(blk["source"])
		if err != nil {
			return out, err
		}
		out.mediaType = img.mediaType
		out.b64Data = img.b64Data
		return out, nil

	case "thinking":
		if role != "assistant" {
			return out, fmt.Errorf("thinking blocks are only valid in assistant messages")
		}
		for k := range blk {
			if k != "type" && k != "thinking" && k != "signature" {
				return out, fmt.Errorf("unsupported thinking block field %q", k)
			}
		}
		th, err := parseString(blk["thinking"], "thinking.thinking")
		if err != nil {
			return out, err
		}
		out.thinking = th
		if rawSig, hasSig := blk["signature"]; hasSig {
			sig, err := parseString(rawSig, "thinking.signature")
			if err != nil {
				return out, err
			}
			out.signature = sig
		}
		return out, nil

	case "redacted_thinking":
		if role != "assistant" {
			return out, fmt.Errorf("redacted_thinking blocks are only valid in assistant messages")
		}
		for k := range blk {
			if k != "type" && k != "data" {
				return out, fmt.Errorf("unsupported redacted_thinking block field %q", k)
			}
		}
		data, err := parseString(blk["data"], "redacted_thinking.data")
		if err != nil || strings.TrimSpace(data) == "" {
			return out, fmt.Errorf("redacted_thinking.data must be a non-empty string")
		}
		return out, nil

	case "tool_use":
		if role != "assistant" {
			return out, fmt.Errorf("tool_use blocks are only valid in assistant messages")
		}
		for k := range blk {
			if k != "type" && k != "id" && k != "name" && k != "input" && k != "cache_control" {
				return out, fmt.Errorf("unsupported tool_use block field %q", k)
			}
		}
		if rawCC, hasCC := blk["cache_control"]; hasCC {
			if err := validateAnthropicCacheControl(rawCC, fmt.Sprintf("messages[%d].content[%d].cache_control", msgIdx, blkIdx)); err != nil {
				return out, err
			}
		}
		id, err := parseString(blk["id"], "tool_use.id")
		if err != nil || strings.TrimSpace(id) == "" {
			return out, fmt.Errorf("tool_use.id is required")
		}
		name, err := parseString(blk["name"], "tool_use.name")
		if err != nil || strings.TrimSpace(name) == "" {
			return out, fmt.Errorf("tool_use.name is required")
		}
		rawInput, hasInput := blk["input"]
		if !hasInput || isJSONNull(rawInput) {
			return out, fmt.Errorf("tool_use.input must be a JSON object")
		}
		dec := json.NewDecoder(bytes.NewReader(rawInput))
		dec.UseNumber()
		var inputObj map[string]any
		if err := dec.Decode(&inputObj); err != nil || inputObj == nil {
			return out, fmt.Errorf("tool_use.input must be a JSON object")
		}
		var trailing any
		if dec.Decode(&trailing) == nil {
			return out, fmt.Errorf("tool_use.input must be a JSON object")
		}
		toolIDToName[id] = name
		out.toolID = id
		out.toolName = name
		out.toolInput = inputObj
		return out, nil

	case "tool_result":
		if role != "user" {
			return out, fmt.Errorf("tool_result blocks are only valid in user messages")
		}
		for k := range blk {
			if k != "type" && k != "tool_use_id" && k != "content" && k != "is_error" && k != "cache_control" {
				return out, fmt.Errorf("unsupported tool_result block field %q", k)
			}
		}
		if rawCC, hasCC := blk["cache_control"]; hasCC {
			if err := validateAnthropicCacheControl(rawCC, fmt.Sprintf("messages[%d].content[%d].cache_control", msgIdx, blkIdx)); err != nil {
				return out, err
			}
		}
		id, err := parseString(blk["tool_use_id"], "tool_result.tool_use_id")
		if err != nil || strings.TrimSpace(id) == "" {
			return out, fmt.Errorf("tool_result.tool_use_id is required")
		}
		out.toolID = id
		if rawErr, hasErr := blk["is_error"]; hasErr {
			b, err := parseBool(rawErr, "tool_result.is_error")
			if err != nil {
				return out, err
			}
			out.isError = b
		}
		if rawC, hasC := blk["content"]; hasC {
			if isJSONNull(rawC) {
				return out, fmt.Errorf("tool_result.content cannot be null")
			}
			if s, err := parseString(rawC, "tool_result.content"); err == nil {
				out.trTexts = []string{s}
			} else {
				var nested []json.RawMessage
				if err := json.Unmarshal(rawC, &nested); err != nil {
					return out, fmt.Errorf("tool_result.content must be a string or array of blocks")
				}
				for nIdx, nb := range nested {
					var nObj map[string]json.RawMessage
					if err := json.Unmarshal(nb, &nObj); err != nil || nObj == nil {
						return out, fmt.Errorf("tool_result content part must be an object")
					}
					if err := checkCaseSpelling(nObj, "type", "text", "source", "cache_control"); err != nil {
						return out, err
					}
					nt, err := parseString(nObj["type"], "tool_result.content[].type")
					if err != nil {
						return out, err
					}
					switch nt {
					case "text":
						for k := range nObj {
							if k != "type" && k != "text" && k != "cache_control" {
								return out, fmt.Errorf("unsupported tool_result text block field %q", k)
							}
						}
						if rawCC, hasCC := nObj["cache_control"]; hasCC {
							if err := validateAnthropicCacheControl(rawCC, fmt.Sprintf("messages[%d].content[%d].content[%d].cache_control", msgIdx, blkIdx, nIdx)); err != nil {
								return out, err
							}
						}
						txt, err := parseString(nObj["text"], "tool_result.content[].text")
						if err != nil {
							return out, err
						}
						out.trTexts = append(out.trTexts, txt)
					case "image":
						for k := range nObj {
							if k != "type" && k != "source" && k != "cache_control" {
								return out, fmt.Errorf("unsupported tool_result image block field %q", k)
							}
						}
						if rawCC, hasCC := nObj["cache_control"]; hasCC {
							if err := validateAnthropicCacheControl(rawCC, fmt.Sprintf("messages[%d].content[%d].content[%d].cache_control", msgIdx, blkIdx, nIdx)); err != nil {
								return out, err
							}
						}
						img, err := parseAnthropicImageSource(nObj["source"])
						if err != nil {
							return out, err
						}
						out.trImages = append(out.trImages, img)
					default:
						return out, fmt.Errorf("unsupported tool_result content block type %q", nt)
					}
				}
			}
		}
		return out, nil

	default:
		return out, fmt.Errorf("unsupported Anthropic content block type %q", kind)
	}
}

func parseAnthropicImageSource(raw json.RawMessage) (parsedAnthropicImage, error) {
	var out parsedAnthropicImage
	if isJSONNull(raw) {
		return out, fmt.Errorf("image.source is required")
	}
	var src map[string]json.RawMessage
	if err := json.Unmarshal(raw, &src); err != nil || src == nil {
		return out, fmt.Errorf("image.source must be an object")
	}
	if err := checkCaseSpelling(src, "type", "media_type", "data"); err != nil {
		return out, err
	}
	for k := range src {
		if k != "type" && k != "media_type" && k != "data" {
			return out, fmt.Errorf("unsupported image.source field %q", k)
		}
	}
	kind, err := parseString(src["type"], "image.source.type")
	if err != nil || kind != "base64" {
		return out, fmt.Errorf("only base64 image sources are supported")
	}
	mediaType, err := parseString(src["media_type"], "image.source.media_type")
	if err != nil || !allowedImageMediaType(mediaType) {
		return out, fmt.Errorf("unsupported image media_type %q", mediaType)
	}
	b64, err := parseString(src["data"], "image.source.data")
	if err != nil || strings.TrimSpace(b64) == "" {
		return out, fmt.Errorf("image.source.data must be non-empty base64")
	}
	decoded, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(decoded) == 0 {
		return out, fmt.Errorf("image.source.data must be valid base64")
	}
	out.mediaType = mediaType
	out.b64Data = b64
	return out, nil
}

func parseAnthropicTools(raw json.RawMessage, isGenAI bool) ([]parsedAnthropicTool, error) {
	if isJSONNull(raw) {
		return nil, fmt.Errorf("tools must be an array")
	}
	var rawTools []json.RawMessage
	if err := json.Unmarshal(raw, &rawTools); err != nil {
		return nil, fmt.Errorf("tools must be an array")
	}
	out := make([]parsedAnthropicTool, 0, len(rawTools))
	for i, rt := range rawTools {
		if isJSONNull(rt) {
			return nil, fmt.Errorf("tools[%d] must be an object", i)
		}
		var t map[string]json.RawMessage
		if err := json.Unmarshal(rt, &t); err != nil || t == nil {
			return nil, fmt.Errorf("tools[%d] must be an object", i)
		}
		if err := checkCaseSpelling(t, "type", "name", "description", "input_schema", "strict", "cache_control"); err != nil {
			return nil, err
		}
		for k := range t {
			switch k {
			case "type", "name", "description", "input_schema", "cache_control":
			case "strict":
				if isGenAI {
					return nil, fmt.Errorf("unsupported Anthropic tool field %q for GenAI bridge", k)
				}
			default:
				return nil, fmt.Errorf("unsupported Anthropic tool field %q", k)
			}
		}
		if rawCC, hasCC := t["cache_control"]; hasCC {
			if err := validateAnthropicCacheControl(rawCC, fmt.Sprintf("tools[%d].cache_control", i)); err != nil {
				return nil, err
			}
		}
		if rawType, hasType := t["type"]; hasType {
			kind, err := parseString(rawType, "tools[].type")
			if err != nil || kind != "custom" {
				return nil, fmt.Errorf("unsupported Anthropic tool type %q", kind)
			}
		}
		name, err := parseString(t["name"], "tools[].name")
		if err != nil || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("tools[].name is required")
		}
		rawSchema, hasSchema := t["input_schema"]
		if !hasSchema || isJSONNull(rawSchema) {
			return nil, fmt.Errorf("tools[].input_schema is required")
		}
		schema, err := normalizeJSONSchema(rawSchema)
		if err != nil {
			return nil, fmt.Errorf("invalid tools[].input_schema: %w", err)
		}
		if _, isObj := schema.(map[string]any); !isObj {
			return nil, fmt.Errorf("tools[].input_schema must be a JSON object")
		}
		pt := parsedAnthropicTool{
			name:        name,
			inputSchema: schema,
		}
		if rawDesc, hasDesc := t["description"]; hasDesc {
			desc, err := parseString(rawDesc, "tools[].description")
			if err != nil {
				return nil, err
			}
			pt.hasDesc = true
			pt.description = desc
		}
		if rawStrict, hasStrict := t["strict"]; hasStrict {
			strictVal, err := parseBool(rawStrict, "tools[].strict")
			if err != nil {
				return nil, err
			}
			pt.hasStrict = true
			pt.strict = strictVal
		}
		out = append(out, pt)
	}
	return out, nil
}

func parseAnthropicToolChoice(raw json.RawMessage, declared map[string]bool) (*parsedAnthropicToolChoice, error) {
	if isJSONNull(raw) {
		return nil, fmt.Errorf("tool_choice must be an object")
	}
	var tc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &tc); err != nil || tc == nil {
		return nil, fmt.Errorf("tool_choice must be an object")
	}
	if err := checkCaseSpelling(tc, "type", "name", "disable_parallel_tool_use"); err != nil {
		return nil, err
	}
	for k := range tc {
		if k != "type" && k != "name" && k != "disable_parallel_tool_use" {
			return nil, fmt.Errorf("unsupported tool_choice field %q", k)
		}
	}
	kind, err := parseString(tc["type"], "tool_choice.type")
	if err != nil {
		return nil, err
	}
	res := &parsedAnthropicToolChoice{kind: kind}
	_, hasName := tc["name"]
	switch kind {
	case "auto", "none":
		if hasName {
			return nil, fmt.Errorf("tool_choice.name is only valid with type \"tool\"")
		}
	case "any":
		if hasName {
			return nil, fmt.Errorf("tool_choice.name is only valid with type \"tool\"")
		}
		if len(declared) == 0 {
			return nil, fmt.Errorf("tool_choice \"any\" requires declared tools")
		}
	case "tool":
		name, err := parseString(tc["name"], "tool_choice.name")
		if err != nil || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("tool_choice.name is required")
		}
		if !declared[name] {
			return nil, fmt.Errorf("tool_choice references undeclared tool %q", name)
		}
		res.name = name
	default:
		return nil, fmt.Errorf("unsupported tool_choice type %q", kind)
	}
	if rawDP, hasDP := tc["disable_parallel_tool_use"]; hasDP {
		dp, err := parseBool(rawDP, "tool_choice.disable_parallel_tool_use")
		if err != nil {
			return nil, err
		}
		if kind == "none" && dp {
			return nil, fmt.Errorf("disable_parallel_tool_use cannot be true with tool_choice \"none\"")
		}
		res.hasDisableParallel = true
		res.disableParallelToolUse = dp
	}
	return res, nil
}
