package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/url"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func quotaJSONUnique(decoder *json.Decoder, depth int) error {
	if depth > 64 {
		return fmt.Errorf("JSON nesting is too deep")
	}
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for decoder.More() {
			token, err = decoder.Token()
			if err != nil {
				return err
			}
			key, ok := token.(string)
			if !ok || seen[key] {
				return fmt.Errorf("duplicate JSON field")
			}
			seen[key] = true
			if err = quotaJSONUnique(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return fmt.Errorf("invalid JSON object")
		}
	case '[':
		for decoder.More() {
			if err = quotaJSONUnique(decoder, depth+1); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return fmt.Errorf("invalid JSON array")
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter")
	}
	return nil
}

var quotaJSONRules = modelapi.JSONFieldRules{MaxDepth: 64, ScalarsCount: true}

// quotaJSONSingleUnique checks that body is one JSON value with no repeated key and
// no value nested more than 64 deep. Valid JSON is checked on its own bytes; invalid
// JSON takes the decoder, which copies it but says what is wrong.
func quotaJSONSingleUnique(body []byte) error {
	if json.Valid(body) {
		if err := modelapi.CheckJSONFields(body, quotaJSONRules); err != nil {
			return quotaJSONFieldError(err)
		}
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := quotaJSONUnique(decoder, 0); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("single JSON object required")
	}
	return nil
}

// quotaJSONFieldError spells the errors of CheckJSONFields as quotaJSONUnique does.
func quotaJSONFieldError(err error) error {
	if strings.HasPrefix(err.Error(), "JSON nesting") {
		return fmt.Errorf("JSON nesting is too deep")
	}
	return fmt.Errorf("duplicate JSON field")
}

func quotaJSONObject(body []byte) (map[string]json.RawMessage, error) {
	if len(body) == 0 || len(body) > 8<<20 {
		return nil, fmt.Errorf("bounded JSON body required")
	}
	doc, ok := modelapi.ScanJSON(body, quotaJSONRules)
	if !ok {
		if err := quotaJSONSingleUnique(body); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("bounded JSON body required")
	}
	object, ok := doc.Object()
	if !ok {
		return nil, fmt.Errorf("JSON object required")
	}
	return object, nil
}

func quotaOnlyFields(object map[string]json.RawMessage, allowed ...string) bool {
	set := map[string]bool{}
	for _, key := range allowed {
		set[key] = true
	}
	for key := range object {
		if !set[key] {
			return false
		}
	}
	return true
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func quotaTextParts(raw json.RawMessage, system bool) error {
	var content map[string]json.RawMessage
	if isJSONNull(raw) || json.Unmarshal(raw, &content) != nil || content == nil || !quotaOnlyFields(content, "role", "parts") {
		return fmt.Errorf("text-only content required")
	}
	if roleRaw := content["role"]; roleRaw != nil {
		var role string
		if isJSONNull(roleRaw) || json.Unmarshal(roleRaw, &role) != nil || (!system && role != "user") || (system && role != "system" && role != "user") {
			return fmt.Errorf("unsupported conversation role")
		}
	}
	var parts []map[string]json.RawMessage
	if isJSONNull(content["parts"]) || json.Unmarshal(content["parts"], &parts) != nil || len(parts) == 0 || len(parts) > 1024 {
		return fmt.Errorf("bounded text parts required")
	}
	for _, part := range parts {
		if len(part) != 1 || !quotaTextValue(part["text"]) {
			return fmt.Errorf("external, media and function parts are unsupported")
		}
	}
	return nil
}

func quotaPositiveInteger(raw json.RawMessage) (int64, error) {
	var value int64
	if raw == nil || isJSONNull(raw) || json.Unmarshal(raw, &value) != nil || value <= 0 {
		return 0, fmt.Errorf("positive explicit integer required")
	}
	return value, nil
}

func quotaBusinessAICodeEnvelope(object map[string]json.RawMessage, boundModel string) error {
	if raw := object["aicode"]; raw != nil {
		var aicode map[string]json.RawMessage
		var experience string
		if isJSONNull(raw) || json.Unmarshal(raw, &aicode) != nil || aicode == nil || !quotaOnlyFields(aicode, "experience") || !quotaTextValue(aicode["experience"]) || json.Unmarshal(aicode["experience"], &experience) != nil || !quotaText(experience, true) {
			return fmt.Errorf("invalid aicode.experience")
		}
		if boundModel != "" && experience != boundModel {
			return fmt.Errorf("aicode.experience must match bound model")
		}
	}
	if raw := object["entitlement"]; raw != nil {
		var ent map[string]json.RawMessage
		var tier string
		if isJSONNull(raw) || json.Unmarshal(raw, &ent) != nil || ent == nil || !quotaOnlyFields(ent, "userTier") || !quotaTextValue(ent["userTier"]) || json.Unmarshal(ent["userTier"], &tier) != nil || !quotaText(tier, true) {
			return fmt.Errorf("invalid entitlement.userTier")
		}
	}
	return nil
}

func quotaCloudCodePAGenerateUnwrap(object map[string]json.RawMessage, boundModel string) (map[string]json.RawMessage, error) {
	if !quotaOnlyFields(object, "model", "project", "user_prompt_id", "userPromptId", "request") {
		return nil, fmt.Errorf("unsupported CloudCodePA envelope field")
	}
	if object["user_prompt_id"] != nil && object["userPromptId"] != nil {
		return nil, fmt.Errorf("ambiguous user_prompt_id / userPromptId spelling")
	}
	var model string
	if !quotaTextValue(object["model"]) || json.Unmarshal(object["model"], &model) != nil || !quotaText(model, true) {
		return nil, fmt.Errorf("CloudCodePA envelope model is required")
	}
	if boundModel != "" && model != boundModel {
		return nil, fmt.Errorf("CloudCodePA model must match bound selection")
	}
	if raw := object["project"]; raw != nil && !quotaTextValue(raw) {
		return nil, fmt.Errorf("invalid CloudCodePA project")
	}
	for _, k := range []string{"user_prompt_id", "userPromptId"} {
		if raw := object[k]; raw != nil && !quotaTextValue(raw) {
			return nil, fmt.Errorf("invalid CloudCodePA user_prompt_id")
		}
	}
	var inner map[string]json.RawMessage
	if isJSONNull(object["request"]) || json.Unmarshal(object["request"], &inner) != nil || inner == nil {
		return nil, fmt.Errorf("CloudCodePA request object is required")
	}
	if inner["model"] != nil || inner["aicode"] != nil || inner["entitlement"] != nil {
		return nil, fmt.Errorf("unsupported inner CloudCodePA request field")
	}
	return inner, nil
}

func quotaStringEnum(raw json.RawMessage, allowed ...string) (string, bool) {
	var value string
	if raw == nil || isJSONNull(raw) || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	for _, item := range allowed {
		if value == item {
			return value, true
		}
	}
	return "", false
}

func quotaValidGeminiThinkingLevel(raw json.RawMessage) error {
	if _, ok := quotaStringEnum(raw, "MINIMAL", "LOW", "MEDIUM", "HIGH"); !ok {
		return fmt.Errorf("unsupported Gemini thinking level")
	}
	return nil
}

func quotaValidAnthropicThinking(raw json.RawMessage, maximum int64) error {
	var thinking map[string]json.RawMessage
	if raw == nil || isJSONNull(raw) || json.Unmarshal(raw, &thinking) != nil || thinking == nil || !quotaOnlyFields(thinking, "type", "budget_tokens") {
		return fmt.Errorf("bounded thinking required")
	}
	kind, ok := quotaStringEnum(thinking["type"], "enabled", "disabled", "adaptive")
	if !ok {
		return fmt.Errorf("unsupported thinking mode")
	}
	if kind == "enabled" {
		n, err := quotaPositiveInteger(thinking["budget_tokens"])
		if err != nil || n > maximum {
			return fmt.Errorf("thinking exceeds output bound")
		}
		return nil
	}
	if thinking["budget_tokens"] != nil {
		return fmt.Errorf("budget_tokens applies only to enabled thinking")
	}
	return nil
}

func quotaValidAnthropicOutputConfig(raw json.RawMessage, allowFormat bool) error {
	var cfg map[string]json.RawMessage
	if raw == nil || isJSONNull(raw) || json.Unmarshal(raw, &cfg) != nil || cfg == nil {
		return fmt.Errorf("bounded Anthropic output_config required")
	}
	if allowFormat {
		if !quotaOnlyFields(cfg, "effort", "format") {
			return fmt.Errorf("unsupported Anthropic output_config field")
		}
	} else if !quotaOnlyFields(cfg, "effort") {
		return fmt.Errorf("unsupported Anthropic output_config field")
	}
	if effortRaw := cfg["effort"]; effortRaw != nil {
		if _, ok := quotaStringEnum(effortRaw, "low", "medium", "high", "max"); !ok {
			return fmt.Errorf("unsupported Anthropic effort level")
		}
	}
	if allowFormat {
		if fmtRaw := cfg["format"]; fmtRaw != nil {
			var fmtObj map[string]json.RawMessage
			if isJSONNull(fmtRaw) || json.Unmarshal(fmtRaw, &fmtObj) != nil || fmtObj == nil || !quotaOnlyFields(fmtObj, "type", "schema") {
				return fmt.Errorf("unsupported Anthropic output_config format")
			}
			if _, ok := quotaStringEnum(fmtObj["type"], "json_schema"); !ok {
				return fmt.Errorf("unsupported Anthropic output_config format type")
			}
			var schema map[string]json.RawMessage
			if schemaRaw := fmtObj["schema"]; schemaRaw == nil || isJSONNull(schemaRaw) || json.Unmarshal(schemaRaw, &schema) != nil || schema == nil {
				return fmt.Errorf("valid Anthropic output_config schema required")
			}
		}
	}
	return nil
}

func quotaValidOpenAIReasoningEffort(raw json.RawMessage) error {
	if _, ok := quotaStringEnum(raw, "none", "minimal", "low", "medium", "high", "xhigh"); !ok {
		return fmt.Errorf("unsupported OpenAI reasoning_effort")
	}
	return nil
}

func quotaValidOpenAIReasoning(raw json.RawMessage) error {
	var reasoning map[string]json.RawMessage
	if raw == nil || isJSONNull(raw) || json.Unmarshal(raw, &reasoning) != nil || reasoning == nil || !quotaOnlyFields(reasoning, "effort", "summary", "generate_summary") {
		return fmt.Errorf("unsupported OpenAI reasoning configuration")
	}
	if effortRaw := reasoning["effort"]; effortRaw != nil {
		if err := quotaValidOpenAIReasoningEffort(effortRaw); err != nil {
			return err
		}
	}
	for _, key := range []string{"summary", "generate_summary"} {
		if summaryRaw := reasoning[key]; summaryRaw != nil {
			if _, ok := quotaStringEnum(summaryRaw, "auto", "concise", "detailed"); !ok {
				return fmt.Errorf("unsupported OpenAI reasoning %s", key)
			}
		}
	}
	return nil
}

// quotaGeminiTextOutput rejects unbounded modalities, caches, tool work and
// alternative model routing. It does not estimate input tokens from bytes.
func quotaGeminiTextOutput(binding QuotaBinding, body []byte) (int64, error) {
	object, err := quotaJSONObject(body)
	if err != nil {
		return 0, err
	}
	switch binding.OperationID {
	case modelapi.CloudCodePACompleteCodeOperation, modelapi.CloudCodePAGenerateCodeOperation:
		return quotaCloudCodePACodeTextOutput(object, binding.Model)
	case modelapi.CloudCodePAGenerateOperation, modelapi.CloudCodePAStreamGenerateOperation:
		object, err = quotaCloudCodePAGenerateUnwrap(object, binding.Model)
		if err != nil {
			return 0, err
		}
	}
	if !quotaOnlyFields(object, "contents", "systemInstruction", "generationConfig", "safetySettings", "model", "aicode", "entitlement") {
		return 0, fmt.Errorf("unsupported Gemini exposure feature")
	}
	if raw := object["model"]; raw != nil && !quotaTextValue(raw) {
		return 0, fmt.Errorf("invalid model field")
	}
	if err = quotaBusinessAICodeEnvelope(object, binding.Model); err != nil {
		return 0, err
	}
	var contents []json.RawMessage
	if isJSONNull(object["contents"]) || json.Unmarshal(object["contents"], &contents) != nil || len(contents) != 1 {
		return 0, fmt.Errorf("one text-only user content is required")
	}
	if err = quotaTextParts(contents[0], false); err != nil {
		return 0, err
	}
	if raw := object["systemInstruction"]; raw != nil {
		if err = quotaTextParts(raw, true); err != nil {
			return 0, err
		}
	}
	output, err := quotaGeminiTextGenerationConfig(object["generationConfig"])
	if err != nil {
		return 0, err
	}
	if raw := object["safetySettings"]; raw != nil {
		var settings []map[string]json.RawMessage
		if isJSONNull(raw) || json.Unmarshal(raw, &settings) != nil || len(settings) > 16 {
			return 0, fmt.Errorf("invalid safety settings")
		}
		for _, setting := range settings {
			if !quotaOnlyFields(setting, "category", "threshold") {
				return 0, fmt.Errorf("unsupported safety settings")
			}
			for _, value := range setting {
				var text string
				if json.Unmarshal(value, &text) != nil || !quotaText(text, true) {
					return 0, fmt.Errorf("invalid safety setting")
				}
			}
		}
	}
	return output, nil
}

func quotaCloudCodePACodeTextOutput(object map[string]json.RawMessage, boundModel string) (int64, error) {
	if !quotaOnlyFields(object,
		"model", "project", "user_prompt_id", "userPromptId",
		"prefix", "suffix", "prompt", "contents",
		"systemInstruction", "system_instruction",
		"generationConfig", "generation_config",
		"completionConfig", "completion_config",
		"additionalContext", "additional_context",
		"file_path", "filePath", "language",
		"metadata", "labels",
	) {
		return 0, fmt.Errorf("unsupported CloudCodePA code exposure feature")
	}
	if object["user_prompt_id"] != nil && object["userPromptId"] != nil {
		return 0, fmt.Errorf("ambiguous user_prompt_id / userPromptId")
	}
	if object["systemInstruction"] != nil && object["system_instruction"] != nil {
		return 0, fmt.Errorf("ambiguous systemInstruction")
	}
	if object["generationConfig"] != nil && object["generation_config"] != nil {
		return 0, fmt.Errorf("ambiguous generationConfig")
	}
	if object["completionConfig"] != nil && object["completion_config"] != nil {
		return 0, fmt.Errorf("ambiguous completionConfig")
	}
	if object["additionalContext"] != nil && object["additional_context"] != nil {
		return 0, fmt.Errorf("ambiguous additionalContext")
	}
	if object["file_path"] != nil && object["filePath"] != nil {
		return 0, fmt.Errorf("ambiguous file_path / filePath")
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
		if json.Unmarshal(raw, &contents) != nil || len(contents) != 1 {
			return 0, fmt.Errorf("one text-only user content is required")
		}
		if err := quotaTextParts(contents[0], false); err != nil {
			return 0, err
		}
		hasInput = true
	}
	if !hasInput {
		return 0, fmt.Errorf("prefix, prompt or contents is required")
	}
	for _, sysKey := range []string{"systemInstruction", "system_instruction"} {
		if raw := object[sysKey]; raw != nil && !isJSONNull(raw) {
			if err := quotaTextParts(raw, true); err != nil {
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
	genRaw := object["generationConfig"]
	if genRaw == nil {
		genRaw = object["generation_config"]
	}
	return quotaGeminiTextGenerationConfig(genRaw)
}

func quotaGeminiTextGenerationConfig(genRaw json.RawMessage) (int64, error) {
	var generation map[string]json.RawMessage
	if isJSONNull(genRaw) || json.Unmarshal(genRaw, &generation) != nil || generation == nil || !quotaOnlyFields(generation, "maxOutputTokens", "candidateCount", "thinkingConfig", "temperature", "topP", "topK", "seed", "stopSequences", "responseMimeType", "responseModalities") {
		return 0, fmt.Errorf("explicit supported generation configuration required")
	}
	output, err := quotaPositiveInteger(generation["maxOutputTokens"])
	if err != nil {
		return 0, err
	}
	if raw := generation["candidateCount"]; raw != nil {
		value, e := quotaPositiveInteger(raw)
		if e != nil || value != 1 {
			return 0, fmt.Errorf("only one candidate is supported")
		}
	}
	if raw := generation["thinkingConfig"]; raw != nil {
		var thinking map[string]json.RawMessage
		if isJSONNull(raw) || json.Unmarshal(raw, &thinking) != nil || thinking == nil || !quotaOnlyFields(thinking, "thinkingBudget", "thinkingLevel", "includeThoughts") {
			return 0, fmt.Errorf("unsupported thinking configuration")
		}
		if thinking["thinkingBudget"] != nil && thinking["thinkingLevel"] != nil {
			return 0, fmt.Errorf("thinkingBudget and thinkingLevel are mutually exclusive")
		}
		if raw := thinking["thinkingBudget"]; raw != nil {
			var value int64
			if isJSONNull(raw) || json.Unmarshal(raw, &value) != nil || value < 0 || value > output {
				return 0, fmt.Errorf("thinking budget exceeds protected output exposure")
			}
		}
		if raw := thinking["thinkingLevel"]; raw != nil {
			if err = quotaValidGeminiThinkingLevel(raw); err != nil {
				return 0, err
			}
		}
		if raw := thinking["includeThoughts"]; raw != nil {
			var value bool
			if isJSONNull(raw) || json.Unmarshal(raw, &value) != nil {
				return 0, fmt.Errorf("invalid thought visibility")
			}
		}
	}
	for _, key := range []string{"temperature", "topP"} {
		if raw := generation[key]; raw != nil {
			var value float64
			maximum := 2.0
			if key == "topP" {
				maximum = 1
			}
			if isJSONNull(raw) || json.Unmarshal(raw, &value) != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > maximum {
				return 0, fmt.Errorf("invalid sampling configuration")
			}
		}
	}
	if raw := generation["topK"]; raw != nil {
		value, e := quotaPositiveInteger(raw)
		if e != nil || value > 1000 {
			return 0, fmt.Errorf("invalid topK")
		}
	}
	if raw := generation["seed"]; raw != nil {
		var value int32
		if isJSONNull(raw) || json.Unmarshal(raw, &value) != nil {
			return 0, fmt.Errorf("invalid seed")
		}
	}
	if raw := generation["stopSequences"]; raw != nil {
		var values []string
		if isJSONNull(raw) || json.Unmarshal(raw, &values) != nil || len(values) > 16 {
			return 0, fmt.Errorf("invalid stop sequences")
		}
		for _, value := range values {
			if len(value) > 1024 {
				return 0, fmt.Errorf("oversized stop sequence")
			}
		}
	}
	if raw := generation["responseMimeType"]; raw != nil {
		var value string
		if isJSONNull(raw) || json.Unmarshal(raw, &value) != nil || (value != "text/plain" && value != "application/json") {
			return 0, fmt.Errorf("text response required")
		}
	}
	if raw := generation["responseModalities"]; raw != nil {
		var values []string
		if isJSONNull(raw) || json.Unmarshal(raw, &values) != nil || len(values) != 1 || values[0] != "TEXT" {
			return 0, fmt.Errorf("text response modality required")
		}
	}
	return output, nil
}

func (h *QuotaHost) nativeBounds(ctx context.Context, binding QuotaBinding, target quotaplex.Target, in QuotaInvocation, now time.Time, fallback bool) (map[string]int64, *QuotaBoundsProof, error) {
	baicText := binding.Provider == modelapi.ProviderBusinessAICode && (binding.Profile == quotaProfileGemini || binding.Profile == quotaProfileGeminiAgentic)
	if fallback && !baicText {
		return nil, nil, quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "independent full provider limits are unavailable")
	}
	counts := map[string]int64{"requests": 1}
	if in.Plane == "mcplex" {
		counts["tool_calls"] = 1
	}
	if binding.Profile == quotaProfileRequests {
		return counts, nil, nil
	}
	if binding.Profile == quotaProfileToolUsage {
		usage, err := toolUsageBounds(binding, in)
		return usage, nil, err
	}
	if quotaExtendedProfile(binding.Profile) {
		return h.extendedBounds(ctx, binding, target, in, now)
	}
	if !quotaStrictProfile(binding.Profile) || in.Plane != "llmplex" || in.Model != binding.Model || !quotaProfileOperation(binding) {
		return nil, nil, quotaStatus(503, "QUOTA_PROFILE_UNSUPPORTED", "operation has no supported exposure contract")
	}
	if binding.Profile == quotaProfileLiveAllowance {
		// The allowance is the gateway-enforced exposure: the saved surface
		// configuration fixes it and the relay renews or closes before it is
		// exhausted. No provider bound authority is involved.
		if in.SessionAllowance <= 0 {
			return nil, nil, quotaStatus(503, "QUOTA_PROFILE_UNSUPPORTED", "the surface does not meter sessions by token allowance")
		}
		for native := range binding.Meters {
			if native != "requests" {
				counts[native] = in.SessionAllowance
			}
		}
		return counts, nil, nil
	}
	if err := validateTokenTransport(binding, in); err != nil {
		return nil, nil, err
	}
	return h.tokenBounds(ctx, binding, target, in, now, counts, baicText, fallback)
}

func validateTokenTransport(binding QuotaBinding, in QuotaInvocation) error {
	if (binding.OperationID == "compat.chat-completions" || binding.OperationID == "compat.completions") && !modelapi.TokenUsageSemantics(in.UsageSemantics) {
		return quotaStatus(503, "QUOTA_PROFILE_UNSUPPORTED", "the compatible server has no declared OpenAI or DeepSeek usage semantics")
	}
	if len(in.Headers.Values("Last-Event-ID")) > 0 || (!quotaAgenticProfile(binding.Profile) && len(in.Headers.Values("Anthropic-Beta")) > 0) {
		return quotaStatus(400, "QUOTA_PROTOCOL_UNSUPPORTED", "beta features and stream resumption require their own exposure profile")
	}
	if quotaAgenticProfile(binding.Profile) && quotaDisallowedAnthropicBeta(in.Headers.Values("Anthropic-Beta")) {
		return quotaStatus(400, "QUOTA_PROTOCOL_UNSUPPORTED", "server-side beta tools are outside the token-metered agentic profile")
	}
	return validateTokenQuery(binding, in)
}

func validateTokenQuery(binding QuotaBinding, in QuotaInvocation) error {
	query, queryErr := url.ParseQuery(in.RawQuery)
	if queryErr != nil {
		return quotaStatus(400, "QUOTA_QUERY_UNSUPPORTED", "request query is outside the protected profile")
	}
	for key, values := range query {
		if key == "model" && binding.OperationID == "openai.v1.realtime" && len(values) == 1 && values[0] == binding.Model {
			continue // the Realtime connect-time model selector
		}
		if key == "alt" && binding.OperationID == "gemini.interactions.create" && len(values) == 1 && values[0] == "sse" {
			continue // Developer API Interactions streaming selector
		}
		if key == "api-version" && binding.OperationID == "azure.deployments.embeddings" {
			continue // operator-pinned; caller values never cross upstream
		}
		if (binding.Profile != quotaProfileGemini && binding.Profile != quotaProfileGeminiAgentic) || key != "alt" || len(values) != 1 || (values[0] != "json" && values[0] != "sse") {
			return quotaStatus(400, "QUOTA_QUERY_UNSUPPORTED", "partial responses and unknown query options are unsupported")
		}
	}
	// streamGenerateContent is admitted with alt=sse (SSE frames) or without
	// it (one JSON array, buffered and observed whole before delivery).
	if (in.OperationID == "models.generateContent" ||
		in.OperationID == "endpoints.generateContent" ||
		in.OperationID == "gemini.models.generateContent" ||
		in.OperationID == modelapi.BusinessAICodeGenerateOperation ||
		in.OperationID == modelapi.CloudCodePAGenerateOperation ||
		in.OperationID == modelapi.CloudCodePACompleteCodeOperation ||
		in.OperationID == modelapi.CloudCodePAGenerateCodeOperation) && query.Get("alt") == "sse" {
		return quotaStatus(400, "QUOTA_QUERY_UNSUPPORTED", "request transport does not match protected native response semantics")
	}
	return nil
}

func (h *QuotaHost) tokenBounds(ctx context.Context, binding QuotaBinding, target quotaplex.Target, in QuotaInvocation, now time.Time, counts map[string]int64, baicText, fallback bool) (map[string]int64, *QuotaBoundsProof, error) {
	output, err := in.textCheck.run(binding, in.Body, func() (int64, error) {
		switch {
		case binding.Profile == quotaProfileGemini:
			return quotaGeminiTextOutput(binding, in.Body)
		case quotaAgenticProfile(binding.Profile):
			return quotaAgenticTextOutput(binding, in.Body)
		case binding.Profile == quotaProfileEmbedding:
			return 0, quotaEmbeddingRequest(binding.OperationID, in.Body)
		default:
			return quotaProviderTextOutput(binding, in.Body)
		}
	})
	if err != nil {
		return nil, nil, quotaStatus(400, "QUOTA_UNBOUNDED_REQUEST", "request is outside the protected text profile: "+err.Error())
	}
	if !quotaInterfacePresent(h.bounds) {
		return nil, nil, quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "trusted provider exposure authority required")
	}
	proof, err := h.bounds.Bounds(ctx, QuotaBoundsRequest{TenantID: in.Context.TenantID, BindingID: binding.ID, Target: target, Model: in.Model, Body: append([]byte(nil), in.Body...), RequestedOutput: output, At: now})
	if err != nil || !quotaText(proof.EvidenceRef, true) || !proof.ExpiresAt.After(now) || proof.ModelVersion != binding.ModelVersion || proof.ConfigurationDigest != target.ConfigurationDigest {
		return nil, nil, quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "provider exposure authority is unavailable or stale")
	}
	if err := expandTokenProof(binding, &proof, output, baicText, fallback); err != nil {
		return nil, nil, err
	}
	for native := range binding.Meters {
		if native != "requests" {
			counts[native] = proof.NativeBounds[native]
		}
	}
	return counts, &proof, nil
}

// Expand a validated provider proof into the actual per-meter limits used for
// admission. Never mutate the authority's map, even when switching to fallback.
func expandTokenProof(binding QuotaBinding, proof *QuotaBoundsProof, output int64, baicText, fallback bool) error {
	copyBounds := map[string]int64{}
	for key, value := range proof.NativeBounds {
		if !quotaText(key, true) || value < 0 {
			return quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "provider exposure proof is invalid")
		}
		copyBounds[key] = value
	}
	// The proof attests one provider-enforced input ceiling (keyed by the
	// first input subset) and the requested output cap. Every disjoint input
	// subset (uncached, cache read, each mapped cache-write meter) reserves
	// that whole ceiling; every output subset reserves the output cap.
	inputs := quotaProfileInputCounters(binding)
	ceiling, attested := copyBounds["uncached_input_tokens"]
	if !attested {
		ceiling = copyBounds["input_tokens"]
	}
	if ceiling <= 0 || copyBounds["output_tokens"] != output || ((binding.Profile == quotaProfileGemini || binding.Profile == quotaProfileGeminiAgentic || binding.Profile == quotaProfileInteraction) && copyBounds["thought_tokens"] != output) {
		return quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "provider exposure proof omits a conservative token bound")
	}
	for _, native := range inputs {
		if value, present := copyBounds[native]; present && value != ceiling {
			return quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "provider exposure proof omits a conservative token bound")
		}
		copyBounds[native] = ceiling
	}
	if fallback || proof.FallbackInput != 0 || proof.FallbackOutput != 0 {
		if !baicText || proof.FallbackInput < ceiling || proof.FallbackOutput < output {
			return quotaStatus(503, "QUOTA_BOUNDS_UNAVAILABLE", "independent full provider limits are unavailable")
		}
		if fallback {
			// The provider has already exceeded a request-specific limit. Do
			// not depend on that cap, or on the primary proof's pricing groups.
			for _, native := range inputs {
				copyBounds[native] = proof.FallbackInput
			}
			output = proof.FallbackOutput
			proof.FallbackInput, proof.FallbackOutput = 0, 0
			proof.CombinedTokenBounds = false
		}
	}
	for _, native := range quotaProfileOutputCounters(binding.Profile) {
		copyBounds[native] = output
	}
	proof.NativeBounds = copyBounds
	return nil
}
