package otlpingest

import (
	"slices"
	"strconv"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// The mappings below were written from the harnesses' published documentation
// (Claude Code monitoring-usage, Codex otel configuration and source,
// Gemini CLI telemetry reference), retrieved 2026-11-10. See
// docs/observability.md for which were exercised against a real client.
//
// Source of truth per harness: per-request log events. Metrics (cumulative or
// delta counters) and traces are accepted but never turned into records, so a
// request cannot be counted twice by also arriving as a counter or a span.

// normalizeSkillTrigger canonicalizes harness skill activation trigger values.
// Unrecognized or empty values return "" so unknown stays absent, never coerced.
func normalizeSkillTrigger(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "user-slash", "explicit":
		return "explicit"
	case "claude-proactive", "proactive", "implicit":
		return "proactive"
	case "nested-skill", "nested":
		return "nested"
	default:
		return ""
	}
}

func isRedactedSkillPlaceholder(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "custom_skill", "third-party", "custom":
		return true
	default:
		return false
	}
}

// claudeEvent maps Claude Code events. Documented attributes of
// claude_code.api_request: model, cost_usd, cost_usd_micros, duration_ms,
// input_tokens (excludes cache tokens), output_tokens, cache_read_tokens,
// cache_creation_tokens, request_id, client_request_id, speed, effort,
// query_source, skill.name (when OTEL_LOG_TOOL_DETAILS=1); common: session.id,
// prompt.id, event.sequence. Also maps skill_activated, plugin_installed,
// plugin_loaded, and Skill-tool tool_result onto PlaneSkills.
func claudeEvent(name string, a attrSet) (*event, string) {
	switch name {
	case "api_request":
		return claudeAPIRequest(name, a)
	case "api_error":
		ev := &event{name: name, model: a.str("model"), status: usageledger.StatusError, errClass: "upstream_error", session: a.str("session.id"),
			sequence: a.str("event.sequence"), promptID: a.str("prompt.id"), requestID: a.str("request_id"), clientReq: a.str("client_request_id"),
			extra: map[string]string{"query_source": a.str("query_source"), "speed": a.str("speed"), "effort": a.str("effort")}}
		ev.latencyMS = optionalNonNeg(a, "duration_ms")
		if code, ok := a.integer("status_code"); ok && code >= 100 && code <= 599 {
			ev.http = int(code)
			if code == 429 {
				ev.errClass = "rate_limited"
			}
		}
		if attempt, ok := a.integer("attempt"); ok && attempt >= 0 && attempt < 1000 {
			ev.extra["attempt"] = strconv.FormatInt(attempt, 10)
		}
		return ev, ""
	case "skill_activated":
		skillName := boundedText(a.str("skill.name", "skill_name", "gen_ai.skill.name"), usageledger.MaxTextLength)
		if skillName == "" {
			return nil, "missing skill.name"
		}
		resourceID := boundedText(a.str("skill.id", "gen_ai.skill.id", "resource_id"), usageledger.MaxTextLength)
		if resourceID == "" {
			resourceID = skillName
		}
		status, errClass, httpCode, ok := parseReportedStatus(a)
		if !ok {
			return nil, "invalid status"
		}
		extra := map[string]string{
			"skill_event":      "activated",
			"trigger":          normalizeSkillTrigger(a.str("invocation_trigger", "skill.trigger", "gen_ai.skill.trigger", "trigger")),
			"skill_source":     a.str("skill.source"),
			"skill_kind":       a.str("skill.kind"),
			"plugin_name":      a.str("plugin.name"),
			"marketplace_name": a.str("marketplace.name"),
		}
		if isRedactedSkillPlaceholder(skillName) {
			extra["redacted"] = "true"
		}
		ev := &event{
			name:            name,
			plane:           usageledger.PlaneSkills,
			skillName:       skillName,
			resourceID:      resourceID,
			resourceVersion: boundedText(a.str("skill.version", "gen_ai.skill.version", "resource_version"), 128),
			resourceDigest:  boundedText(a.str("skill.digest", "gen_ai.skill.digest", "resource_digest"), 128),
			status:          status,
			errClass:        errClass,
			http:            httpCode,
			session:         a.str("session.id"),
			sequence:        a.str("event.sequence"),
			promptID:        a.str("prompt.id"),
			requestID:       a.str("request_id"),
			clientReq:       a.str("client_request_id"),
			extra:           extra,
		}
		ev.latencyMS = optionalNonNeg(a, "duration_ms")
		return ev, ""
	case "plugin_installed", "plugin_loaded":
		pluginName := boundedText(a.str("plugin.name", "plugin_name"), usageledger.MaxTextLength)
		if pluginName == "" {
			return nil, "missing plugin.name"
		}
		extra := map[string]string{
			"skill_event":      name,
			"plugin_name":      pluginName,
			"marketplace_name": a.str("marketplace.name"),
			"plugin_scope":     a.str("plugin.scope"),
			"enabled_via":      a.str("enabled_via"),
			"install_trigger":  a.str("install.trigger"),
		}
		if isRedactedSkillPlaceholder(pluginName) {
			extra["redacted"] = "true"
		}
		ev := &event{
			name:       name,
			plane:      usageledger.PlaneSkills,
			skillName:  pluginName,
			resourceID: pluginName,
			status:     usageledger.StatusOK,
			session:    a.str("session.id"),
			sequence:   a.str("event.sequence"),
			promptID:   a.str("prompt.id"),
			requestID:  a.str("request_id"),
			clientReq:  a.str("client_request_id"),
			extra:      extra,
		}
		return ev, ""
	case "tool_result":
		return claudeSkillToolResult(name, a)
	}
	return nil, ""
}

func claudeAPIRequest(name string, a attrSet) (*event, string) {
	extra := map[string]string{
		"query_source": a.str("query_source"),
		"speed":        a.str("speed"),
		"effort":       a.str("effort"),
	}
	skillName := boundedText(a.str("skill.name", "gen_ai.skill.name"), usageledger.MaxTextLength)
	if skillName != "" {
		extra["skill_name"] = skillName
	}
	ev := &event{
		name: name, skillName: skillName, model: a.str("model"), status: usageledger.StatusOK,
		session: a.str("session.id"), sequence: a.str("event.sequence"), promptID: a.str("prompt.id"),
		requestID: a.str("request_id"), clientReq: a.str("client_request_id"), extra: extra,
	}
	ev.latencyMS = optionalNonNeg(a, "duration_ms")
	var bad bool
	counter := func(keys ...string) *int64 {
		p, valid := a.tokenCounter(keys...)
		bad = bad || !valid
		return p
	}
	inP := counter("input_tokens")
	outP := counter("output_tokens")
	crP := counter("cache_read_tokens", "cache_read_input_tokens", "gen_ai.usage.cache_read.input_tokens", "gen_ai.usage.cache_read_input_tokens")
	ccP := counter("cache_creation_tokens", "cache_creation_input_tokens", "cache_write_tokens", "cache_write_input_tokens", "gen_ai.usage.cache_creation.input_tokens", "gen_ai.usage.cache_creation_input_tokens", "gen_ai.usage.cache_write.input_tokens", "gen_ai.usage.cache_write_input_tokens")
	if bad {
		return nil, "invalid token count"
	}
	u := &usageledger.Usage{OutputTokens: outP, CacheReadTokens: crP, CacheWriteTokens: ccP}
	// Claude Code's input_tokens excludes cache tokens; the ledger's is the
	// total input. Without both cache counters the total is unknown, not
	// input_tokens alone.
	u.InputTokens = sumCounters(inP, crP, ccP)
	u.TotalTokens = sumCounters(u.InputTokens, outP)
	if u.Known() {
		ev.usage = u
	}
	ev.cost = claudeCost(a)
	return ev, ""
}

func claudeSkillToolResult(name string, a attrSet) (*event, string) {
	toolName := strings.TrimSpace(a.str("tool_name", "gen_ai.tool.name"))
	skillName := boundedText(a.str("skill.name", "skill_name", "gen_ai.skill.name"), usageledger.MaxTextLength)
	if !strings.EqualFold(toolName, "Skill") || skillName == "" {
		return nil, ""
	}
	resourceID := boundedText(a.str("skill.id", "gen_ai.skill.id", "resource_id"), usageledger.MaxTextLength)
	if resourceID == "" {
		resourceID = skillName
	}
	status, errClass, httpCode, ok := parseReportedStatus(a)
	if !ok {
		return nil, "invalid status"
	}
	if strings.EqualFold(strings.TrimSpace(a.str("success")), "false") && status == usageledger.StatusOK {
		status, errClass = usageledger.StatusError, "tool_error"
	}
	extra := map[string]string{
		"skill_event":      "activated",
		"tool_name":        "Skill",
		"trigger":          normalizeSkillTrigger(a.str("invocation_trigger", "skill.trigger", "gen_ai.skill.trigger", "trigger")),
		"plugin_name":      a.str("plugin.name"),
		"marketplace_name": a.str("marketplace.name"),
	}
	if isRedactedSkillPlaceholder(skillName) {
		extra["redacted"] = "true"
	}
	ev := &event{
		name:            name,
		plane:           usageledger.PlaneSkills,
		skillName:       skillName,
		resourceID:      resourceID,
		resourceVersion: boundedText(a.str("skill.version", "gen_ai.skill.version", "resource_version"), 128),
		resourceDigest:  boundedText(a.str("skill.digest", "gen_ai.skill.digest", "resource_digest"), 128),
		status:          status,
		errClass:        errClass,
		http:            httpCode,
		session:         a.str("session.id"),
		sequence:        a.str("event.sequence"),
		promptID:        a.str("prompt.id"),
		requestID:       a.str("request_id"),
		clientReq:       a.str("client_request_id"),
		extra:           extra,
	}
	ev.latencyMS = optionalNonNeg(a, "duration_ms")
	return ev, ""
}

func claudeCost(a attrSet) usageledger.Cost {
	if micros, ok := a.integer("cost_usd_micros"); ok {
		if c, valid := microCost(micros, "USD"); valid {
			return c
		}
		return usageledger.UnknownCost()
	}
	if usd, ok := a.float("cost_usd"); ok {
		if c, valid := floatCost(usd, "USD"); valid {
			return c
		}
	}
	return usageledger.UnknownCost()
}

// codexEvent maps Codex events. A response's token counts are on the
// codex.sse_event with event.kind response.completed: input_token_count,
// output_token_count, cached_token_count, cache_write_token_count,
// reasoning_token_count. Codex exports no cost.
func codexEvent(name string, a attrSet) (*event, string) {
	if name != "sse_event" || a.str("event.kind") != "response.completed" {
		return nil, ""
	}
	ev := &event{name: "response.completed", model: a.str("model"), status: usageledger.StatusOK, session: a.str("conversation.id", "conversation_id"),
		extra: map[string]string{"effort": a.str("model_reasoning_effort"), "service_tier": a.str("service_tier")}}
	var bad bool
	counter := func(keys ...string) *int64 {
		p, valid := a.tokenCounter(keys...)
		bad = bad || !valid
		return p
	}
	u := &usageledger.Usage{
		InputTokens:      counter("input_token_count"),
		OutputTokens:     counter("output_token_count"),
		CacheReadTokens:  counter("cached_token_count"),
		CacheWriteTokens: counter("cache_write_token_count"),
		ReasoningTokens:  counter("reasoning_token_count"),
	}
	if bad {
		return nil, "invalid token count"
	}
	if u.InputTokens != nil && u.CacheReadTokens != nil && *u.CacheReadTokens > *u.InputTokens {
		return nil, "cached token count exceeds input token count"
	}
	// OpenAI input_tokens includes cached tokens, and output_tokens includes
	// reasoning tokens.
	u.TotalTokens = sumCounters(u.InputTokens, u.OutputTokens)
	if u.Known() {
		ev.usage = u
	}
	return ev, ""
}

// geminiEvent maps Gemini CLI events. gemini_cli.api_response carries model,
// status_code, duration_ms, input_token_count, output_token_count,
// cached_content_token_count, thoughts_token_count, tool_token_count and
// total_token_count; gemini_cli.api_error carries model_name, status_code and
// duration.
func geminiEvent(name string, a attrSet) (*event, string) {
	switch name {
	case "api_response":
		ev := &event{name: name, model: a.str("model"), status: usageledger.StatusOK, session: a.str("session.id"), promptID: a.str("prompt_id"),
			extra: map[string]string{}}
		ev.latencyMS = optionalNonNeg(a, "duration_ms")
		if code, ok := a.integer("status_code"); ok && code >= 100 && code <= 599 {
			ev.http = int(code)
			if code == 429 {
				ev.status, ev.errClass = usageledger.StatusError, "rate_limited"
			} else if code >= 400 {
				ev.status, ev.errClass = usageledger.StatusError, "upstream_error"
			}
		}
		var bad bool
		counter := func(keys ...string) *int64 {
			p, valid := a.tokenCounter(keys...)
			bad = bad || !valid
			return p
		}
		u := &usageledger.Usage{
			InputTokens:     counter("input_token_count"),
			OutputTokens:    counter("output_token_count"),
			CacheReadTokens: counter("cached_content_token_count"),
			ReasoningTokens: counter("thoughts_token_count"),
			TotalTokens:     counter("total_token_count"),
			UnitUsage: usageledger.UnitUsage{
				ToolUsePromptTokens: counter("tool_token_count", "tool_use_prompt_token_count"),
			},
		}
		if bad {
			return nil, "invalid token count"
		}
		if u.InputTokens != nil && u.CacheReadTokens != nil && *u.CacheReadTokens > *u.InputTokens {
			return nil, "cached token count exceeds input token count"
		}
		if u.Known() {
			ev.usage = u
		}
		return ev, ""
	case "api_error":
		ev := &event{name: name, model: a.str("model_name", "model"), status: usageledger.StatusError, errClass: "upstream_error", session: a.str("session.id"), promptID: a.str("prompt_id"),
			extra: map[string]string{}}
		ev.latencyMS = optionalNonNeg(a, "duration", "duration_ms")
		if code, ok := a.integer("status_code"); ok && code >= 100 && code <= 599 {
			ev.http = int(code)
			if code == 429 {
				ev.errClass = "rate_limited"
			}
		}
		return ev, ""
	case "tool_call":
		fn := strings.TrimSpace(a.str("function_name", "tool_name", "gen_ai.tool.name"))
		skillName := boundedText(a.str("gen_ai.skill.name", "skill.name", "skill_name", "skill"), usageledger.MaxTextLength)
		isSkillTool := fn == "activate_skill" || fn == "load_skill" || fn == "use_skill" || fn == "skill"
		hasExplicitSkillAttr := a.str("gen_ai.skill.name", "skill.name") != ""
		if skillName == "" || (!isSkillTool && !hasExplicitSkillAttr) {
			return nil, ""
		}
		resourceID := boundedText(a.str("gen_ai.skill.id", "skill.id", "skill_id", "resource_id"), usageledger.MaxTextLength)
		if resourceID == "" {
			resourceID = skillName
		}
		status, errClass, httpCode, ok := parseReportedStatus(a)
		if !ok {
			return nil, "invalid status"
		}
		if strings.EqualFold(strings.TrimSpace(a.str("success")), "false") && status == usageledger.StatusOK {
			status, errClass = usageledger.StatusError, "tool_error"
		}
		extra := map[string]string{
			"skill_event": "activated",
			"tool_name":   fn,
			"trigger":     normalizeSkillTrigger(a.str("invocation_trigger", "skill.trigger", "gen_ai.skill.trigger", "trigger", "invoke_type", "activation_mode")),
		}
		if isRedactedSkillPlaceholder(skillName) {
			extra["redacted"] = "true"
		}
		ev := &event{
			name:            name,
			plane:           usageledger.PlaneSkills,
			skillName:       skillName,
			resourceID:      resourceID,
			resourceVersion: boundedText(a.str("gen_ai.skill.version", "skill.version", "skill_version", "resource_version"), 128),
			resourceDigest:  boundedText(a.str("gen_ai.skill.digest", "skill.digest", "skill_digest", "resource_digest"), 128),
			status:          status,
			errClass:        errClass,
			http:            httpCode,
			session:         a.str("session.id"),
			sequence:        a.str("event.sequence"),
			promptID:        a.str("prompt_id", "prompt.id"),
			requestID:       a.str("request_id"),
			clientReq:       a.str("client_request_id"),
			extra:           extra,
		}
		ev.latencyMS = optionalNonNeg(a, "duration_ms", "duration")
		return ev, ""
	}
	return nil, ""
}

// antigravityEvent maps Antigravity agent/IDE telemetry events
// (antigravity.api_request, antigravity.api_response, antigravity.llm_request,
// antigravity.api_error, antigravity.llm_error) and Gemini Enterprise AI
// developer tools Cloud Logging records (businessaicode.inference_response,
// businessaicode.inference_request). Unknown token counts stay nil, never zero.
func antigravityEvent(name string, a attrSet) (*event, string) {
	switch name {
	case "businessaicode.inference_request", "inference_request":
		return nil, ""
	case "businessaicode.inference_response", "inference_response":
		return businessAICodeResponseEvent(a)
	case "api_request", "api_response", "llm_request":
		ev := &event{
			name:      name,
			model:     a.str("model", "gen_ai.response.model", "gen_ai.request.model"),
			status:    usageledger.StatusOK,
			session:   a.str("session.id", "conversation.id"),
			sequence:  a.str("event.sequence"),
			promptID:  a.str("prompt.id", "prompt_id"),
			requestID: a.str("request_id", "gen_ai.response.id"),
			clientReq: a.str("client_request_id"),
			extra:     map[string]string{"effort": a.str("effort", "thinking_level")},
		}
		ev.latencyMS = optionalNonNeg(a, "duration_ms", "duration")
		if code, ok := a.integer("status_code", "http.response.status_code"); ok && code >= 100 && code <= 599 {
			ev.http = int(code)
			if code == 429 {
				ev.status, ev.errClass = usageledger.StatusError, "rate_limited"
			} else if code >= 400 {
				ev.status, ev.errClass = usageledger.StatusError, "upstream_error"
			}
		}
		var bad bool
		counter := func(keys ...string) *int64 {
			p, valid := a.tokenCounter(keys...)
			bad = bad || !valid
			return p
		}
		u := &usageledger.Usage{
			InputTokens:      counter("input_token_count", "input_tokens", "gen_ai.usage.input_tokens"),
			OutputTokens:     counter("output_token_count", "output_tokens", "gen_ai.usage.output_tokens"),
			CacheReadTokens:  counter("cached_content_token_count", "cache_read_tokens", "cache_read_input_tokens", "gen_ai.usage.cache_read_input_tokens", "gen_ai.usage.cache_read.input_tokens"),
			CacheWriteTokens: counter("cache_creation_tokens", "cache_creation_input_tokens", "cache_write_tokens", "cache_write_input_tokens", "gen_ai.usage.cache_creation_input_tokens", "gen_ai.usage.cache_creation.input_tokens", "gen_ai.usage.cache_write.input_tokens", "gen_ai.usage.cache_write_input_tokens"),
			ReasoningTokens:  counter("thoughts_token_count", "reasoning_tokens", "gen_ai.usage.reasoning.output_tokens", "gen_ai.usage.reasoning_tokens"),
			TotalTokens:      counter("total_token_count", "total_tokens"),
		}
		if bad {
			return nil, "invalid token count"
		}
		if u.InputTokens != nil && u.CacheReadTokens != nil && *u.CacheReadTokens > *u.InputTokens {
			return nil, "cached token count exceeds input token count"
		}
		if u.Known() {
			ev.usage = u
		}
		ev.cost = claudeCost(a)
		return ev, ""
	case "api_error", "llm_error":
		ev := &event{
			name:      name,
			model:     a.str("model", "model_name", "gen_ai.request.model"),
			status:    usageledger.StatusError,
			errClass:  "upstream_error",
			session:   a.str("session.id", "conversation.id"),
			sequence:  a.str("event.sequence"),
			promptID:  a.str("prompt.id", "prompt_id"),
			requestID: a.str("request_id"),
			clientReq: a.str("client_request_id"),
			extra:     map[string]string{},
		}
		ev.latencyMS = optionalNonNeg(a, "duration_ms", "duration")
		if code, ok := a.integer("status_code", "http.response.status_code"); ok && code >= 100 && code <= 599 {
			ev.http = int(code)
			if code == 429 {
				ev.errClass = "rate_limited"
			}
		}
		return ev, ""
	}
	return nil, ""
}

func baicMetadataKeys(camel, snake string) []string {
	return []string{
		"metadata." + camel,
		"jsonPayload.metadata." + camel,
		"protoPayload.metadata." + camel,
		camel,
		"metadata." + snake,
		"jsonPayload.metadata." + snake,
		"protoPayload.metadata." + snake,
		snake,
	}
}

// businessAICodeResponseEvent maps google.cloud.businessaicode.logging.v1.InferenceResponseLog
// entries exported from Cloud Logging via OTLP. Absent counters remain nil, never zero.
func businessAICodeResponseEvent(a attrSet) (*event, string) {
	ev := &event{
		name: "businessaicode.inference_response",
		model: strings.TrimSpace(a.str(
			"experience", "jsonPayload.experience", "protoPayload.experience",
			"labels.model", "jsonPayload.labels.model", "protoPayload.labels.model",
			"gcp.labels.model", "gcp.label.model",
			"model", "jsonPayload.model", "protoPayload.model",
		)),
		status: usageledger.StatusOK,
		session: a.str(
			"labels.trajectory_id", "jsonPayload.labels.trajectory_id", "protoPayload.labels.trajectory_id",
			"gcp.labels.trajectory_id", "gcp.label.trajectory_id",
			"trajectory_id", "jsonPayload.trajectory_id", "protoPayload.trajectory_id",
		),
		requestID: a.str(
			"labels.request_id", "jsonPayload.labels.request_id", "protoPayload.labels.request_id",
			"gcp.labels.request_id", "gcp.label.request_id",
			"request_id", "jsonPayload.request_id", "protoPayload.request_id",
		),
		extra: map[string]string{
			"quota_type": a.str(
				"metadata.quotaType", "jsonPayload.metadata.quotaType", "protoPayload.metadata.quotaType",
				"metadata.quota_type", "jsonPayload.metadata.quota_type", "protoPayload.metadata.quota_type",
				"labels.quota_type", "jsonPayload.labels.quota_type", "protoPayload.labels.quota_type",
				"gcp.labels.quota_type", "gcp.label.quota_type",
				"quotaType", "quota_type",
			),
			"model_provider": a.str(
				"labels.model_provider", "jsonPayload.labels.model_provider", "protoPayload.labels.model_provider",
				"gcp.labels.model_provider", "gcp.label.model_provider",
				"model_provider", "jsonPayload.model_provider", "protoPayload.model_provider",
			),
			"client_name": a.str(
				"labels.client_name", "jsonPayload.labels.client_name", "protoPayload.labels.client_name",
				"gcp.labels.client_name", "gcp.label.client_name",
				"client_name", "jsonPayload.client_name", "protoPayload.client_name",
			),
		},
	}
	ev.latencyMS = optionalNonNeg(a, "duration_ms", "duration")
	if code, ok := a.integer("status_code", "http.response.status_code"); ok && code >= 100 && code <= 599 {
		ev.http = int(code)
		if code == 429 {
			ev.status, ev.errClass = usageledger.StatusError, "rate_limited"
		} else if code >= 400 {
			ev.status, ev.errClass = usageledger.StatusError, "upstream_error"
		}
	}
	var bad bool
	counter := func(keys ...string) *int64 {
		p, valid := a.tokenCounter(keys...)
		bad = bad || !valid
		return p
	}
	u := &usageledger.Usage{
		InputTokens:     counter(baicMetadataKeys("promptTokenCount", "prompt_token_count")...),
		OutputTokens:    counter(baicMetadataKeys("candidatesTokenCount", "candidates_token_count")...),
		CacheReadTokens: counter(baicMetadataKeys("cachedContentTokenCount", "cached_content_token_count")...),
		ReasoningTokens: counter(baicMetadataKeys("thoughtsTokenCount", "thoughts_token_count")...),
		TotalTokens:     counter(baicMetadataKeys("totalTokenCount", "total_token_count")...),
		UnitUsage: usageledger.UnitUsage{
			ToolUsePromptTokens: counter(append(baicMetadataKeys("toolUsePromptTokenCount", "tool_use_prompt_token_count"), baicMetadataKeys("tool_use_prompt_tokens", "tool_use_tokens")...)...),
		},
	}
	if bad {
		return nil, "invalid token count"
	}
	if u.InputTokens != nil && u.CacheReadTokens != nil && *u.CacheReadTokens > *u.InputTokens {
		return nil, "cached token count exceeds input token count"
	}
	if u.Known() {
		ev.usage = u
	}
	return ev, ""
}

func optionalNonNeg(a attrSet, keys ...string) *int64 {
	if n, ok := a.integer(keys...); ok && n >= 0 {
		return &n
	}
	// Some harnesses export durations as fractional milliseconds.
	if f, ok := a.float(keys...); ok && f >= 0 && f < 1e12 {
		n := int64(f + 0.5)
		return &n
	}
	return nil
}

func defaultKeys(configured []string, fallback ...string) []string {
	if len(configured) > 0 {
		return configured
	}
	return fallback
}

func customCost(a attrSet, microsKeys, usdKeys []string) usageledger.Cost {
	if micros, ok := a.integer(defaultKeys(microsKeys, "cost_usd_micros")...); ok {
		if c, valid := microCost(micros, "USD"); valid {
			return c
		}
		return usageledger.UnknownCost()
	}
	if usd, ok := a.float(defaultKeys(usdKeys, "cost_usd")...); ok {
		if c, valid := floatCost(usd, "USD"); valid {
			return c
		}
	}
	return usageledger.UnknownCost()
}

// customEvent maps an OTLP log record matched by MapOptions.ExtraEventMappings.
// Absent token counters remain nil (never fabricated as zero), and invalid or
// negative counters fail closed.
func customEvent(name string, spec EventSpec, a attrSet) (*event, string) {
	plane := strings.ToLower(strings.TrimSpace(spec.Plane))
	if plane != "" && !slices.Contains(usageledger.ValidPlanes, plane) {
		return nil, "invalid plane"
	}
	status := strings.TrimSpace(spec.Status)
	if status == "" {
		status = usageledger.StatusOK
	}
	ev := &event{
		name:      name,
		plane:     plane,
		model:     a.str(defaultKeys(spec.ModelKeys, "model", "gen_ai.response.model", "gen_ai.request.model")...),
		status:    status,
		errClass:  strings.TrimSpace(spec.ErrorClass),
		session:   a.str(defaultKeys(spec.SessionKeys, "session.id", "conversation.id")...),
		sequence:  a.str(defaultKeys(spec.SequenceKeys, "event.sequence")...),
		promptID:  a.str(defaultKeys(spec.PromptIDKeys, "prompt.id", "prompt_id")...),
		requestID: a.str(defaultKeys(spec.RequestIDKeys, "request_id", "gen_ai.response.id")...),
		clientReq: a.str(defaultKeys(spec.ClientRequestIDKeys, "client_request_id")...),
		extra:     map[string]string{},
	}
	applyCustomPlaneFields(ev, plane, spec, a)
	for ledgerKey, attrKey := range spec.ExtraAttributes {
		if strings.TrimSpace(ledgerKey) != "" && strings.TrimSpace(attrKey) != "" {
			ev.extra[strings.TrimSpace(ledgerKey)] = a.str(strings.TrimSpace(attrKey))
		}
	}
	ev.latencyMS = optionalNonNeg(a, defaultKeys(spec.DurationMSKeys, "duration_ms", "duration")...)
	if code, ok := a.integer(defaultKeys(spec.StatusCodeKeys, "status_code", "http.response.status_code")...); ok && code >= 100 && code <= 599 {
		ev.http = int(code)
		if code == 429 {
			ev.status, ev.errClass = usageledger.StatusError, "rate_limited"
		} else if code >= 400 && ev.status == usageledger.StatusOK {
			ev.status = usageledger.StatusError
			if ev.errClass == "" {
				ev.errClass = "upstream_error"
			}
		}
	}
	u, reason := customUsage(a, spec)
	if reason != "" {
		return nil, reason
	}
	ev.usage = u
	ev.cost = customCost(a, spec.CostUSDMicrosKeys, spec.CostUSDKeys)
	return ev, ""
}

func applyCustomPlaneFields(ev *event, plane string, spec EventSpec, a attrSet) {
	if len(spec.ResourceIDKeys) > 0 {
		ev.resourceID = boundedText(a.str(spec.ResourceIDKeys...), usageledger.MaxTextLength)
	} else if plane == usageledger.PlaneSkills || plane == usageledger.PlaneA2A {
		ev.resourceID = boundedText(a.str("resource_id", "aiplex.resource.id"), usageledger.MaxTextLength)
	}
	if len(spec.SkillNameKeys) > 0 {
		ev.skillName = boundedText(a.str(spec.SkillNameKeys...), usageledger.MaxTextLength)
	} else if plane == usageledger.PlaneSkills {
		ev.skillName = boundedText(a.str("skill.name", "skill_name", "gen_ai.skill.name"), usageledger.MaxTextLength)
	}
	if len(spec.ToolNameKeys) > 0 {
		ev.toolName = boundedText(a.str(spec.ToolNameKeys...), usageledger.MaxTextLength)
	} else if plane == usageledger.PlaneMCP {
		ev.toolName = boundedText(a.str("tool_name", "gen_ai.tool.name"), usageledger.MaxTextLength)
	}
	if len(spec.ParentRequestIDKeys) > 0 {
		ev.parentReq = a.str(spec.ParentRequestIDKeys...)
	}
}

func customUsage(a attrSet, spec EventSpec) (*usageledger.Usage, string) {
	var bad bool
	counter := func(keys ...string) *int64 {
		p, valid := a.tokenCounter(keys...)
		bad = bad || !valid
		return p
	}
	u := &usageledger.Usage{
		InputTokens:      counter(defaultKeys(spec.InputTokenKeys, "input_tokens", "input_token_count", "gen_ai.usage.input_tokens")...),
		OutputTokens:     counter(defaultKeys(spec.OutputTokenKeys, "output_tokens", "output_token_count", "gen_ai.usage.output_tokens")...),
		CacheReadTokens:  counter(defaultKeys(spec.CacheReadTokenKeys, "cache_read_tokens", "cache_read_input_tokens", "cached_token_count", "cached_content_token_count", "gen_ai.usage.cache_read_input_tokens", "gen_ai.usage.cache_read.input_tokens")...),
		CacheWriteTokens: counter(defaultKeys(spec.CacheWriteTokenKeys, "cache_creation_tokens", "cache_creation_input_tokens", "cache_write_tokens", "cache_write_token_count", "cache_write_input_tokens", "gen_ai.usage.cache_creation_input_tokens", "gen_ai.usage.cache_creation.input_tokens", "gen_ai.usage.cache_write.input_tokens", "gen_ai.usage.cache_write_input_tokens")...),
		ReasoningTokens:  counter(defaultKeys(spec.ReasoningTokenKeys, "reasoning_tokens", "reasoning_token_count", "thoughts_token_count", "gen_ai.usage.reasoning.output_tokens", "gen_ai.usage.reasoning_tokens")...),
		TotalTokens:      counter(defaultKeys(spec.TotalTokenKeys, "total_tokens", "total_token_count")...),
	}
	if bad {
		return nil, "invalid token count"
	}
	if u.InputTokens != nil && u.CacheReadTokens != nil && *u.CacheReadTokens > *u.InputTokens {
		return nil, "cached token count exceeds input token count"
	}
	if !u.Known() {
		return nil, ""
	}
	return u, ""
}

func parseReportedStatus(a attrSet) (status, errClass string, httpCode int, ok bool) {
	raw := strings.ToLower(strings.TrimSpace(a.str("status", "aiplex.status", "outcome")))
	switch raw {
	case "", "ok", "success", "succeeded":
		status = usageledger.StatusOK
	case "error", "failed", "failure":
		status = usageledger.StatusError
		errClass = "upstream_error"
	case "denied", "forbidden", "rejected":
		status = usageledger.StatusDenied
	case "unknown":
		status = usageledger.StatusUnknown
	default:
		return "", "", 0, false
	}
	if code, hasCode := a.integer("status_code", "http.response.status_code", "aiplex.response.status_code"); hasCode && code >= 100 && code <= 599 {
		httpCode = int(code)
		switch {
		case code == 429 && status == usageledger.StatusOK:
			status, errClass = usageledger.StatusError, "rate_limited"
		case code == 403 && status == usageledger.StatusOK:
			status = usageledger.StatusDenied
		case code >= 400 && status == usageledger.StatusOK:
			status, errClass = usageledger.StatusError, "upstream_error"
		}
	}
	if explicitErr := boundedText(a.str("error_class", "error.type", "aiplex.error_class"), 128); explicitErr != "" && status != usageledger.StatusOK {
		errClass = explicitErr
	}
	return status, errClass, httpCode, true
}

// skillInvocationEvent maps reported skill invocation / usage events
// (aiplex.skill_invocation, branchyard.skill_usage, skill_invocation,
// codex.skill_invocation, gen_ai.skill.activated, gen_ai.load_skill,
// skill.load_inst) onto PlaneSkills with SourceReported.
func skillInvocationEvent(name string, a attrSet) (*event, string) {
	skillName := boundedText(a.str("skill_name", "skill.name", "gen_ai.skill.name", "aiplex.skill.name", "skill"), usageledger.MaxTextLength)
	resourceID := boundedText(a.str("resource_id", "aiplex.resource.id", "skill_id", "skill.id", "gen_ai.skill.id", "aiplex.skill.id"), usageledger.MaxTextLength)
	if skillName == "" {
		skillName = resourceID
	}
	if resourceID == "" {
		resourceID = skillName
	}
	if skillName == "" && resourceID == "" {
		return nil, "missing skill_name or resource_id"
	}
	status, errClass, httpCode, ok := parseReportedStatus(a)
	if !ok {
		return nil, "invalid status"
	}
	extra := map[string]string{
		"skill_event":      "activated",
		"trigger":          normalizeSkillTrigger(a.str("invocation_trigger", "skill.trigger", "gen_ai.skill.trigger", "trigger", "invoke_type", "activation_mode")),
		"plugin_name":      a.str("plugin.name", "plugin_name"),
		"marketplace_name": a.str("marketplace.name"),
		"skill_source":     a.str("skill.source"),
	}
	if isRedactedSkillPlaceholder(skillName) {
		extra["redacted"] = "true"
	}
	ev := &event{
		name:            name,
		plane:           usageledger.PlaneSkills,
		skillName:       skillName,
		resourceID:      resourceID,
		resourceVersion: boundedText(a.str("resource_version", "aiplex.resource.version", "skill_version", "skill.version", "gen_ai.skill.version", "version"), 128),
		resourceDigest:  boundedText(a.str("resource_digest", "aiplex.resource.digest", "skill_digest", "skill.digest", "gen_ai.skill.digest", "digest"), 128),
		status:          status,
		errClass:        errClass,
		http:            httpCode,
		session:         a.str("session.id", "conversation.id", "session_id"),
		sequence:        a.str("event.sequence"),
		promptID:        a.str("prompt.id", "prompt_id"),
		requestID:       a.str("request_id", "aiplex.request.id"),
		clientReq:       a.str("client_request_id"),
		parentReq:       a.str("parent_request_id", "aiplex.parent_request.id"),
		extra:           extra,
	}
	ev.latencyMS = optionalNonNeg(a, "duration_ms", "latency_ms", "duration")
	u, reason := invocationUsage(a)
	if reason != "" {
		return nil, reason
	}
	ev.usage = u
	ev.cost = claudeCost(a)
	return ev, ""
}

// agentInvocationEvent maps reported agent invocation events
// (aiplex.agent_invocation, agent_invocation) onto PlaneA2A with SourceReported.
func agentInvocationEvent(name string, a attrSet) (*event, string) {
	resourceID := boundedText(a.str("resource_id", "aiplex.resource.id", "agent_id", "gen_ai.agent.id", "agent.id", "aiplex.agent.id", "agent_name", "gen_ai.agent.name", "agent"), usageledger.MaxTextLength)
	if resourceID == "" {
		return nil, "missing resource_id or agent_id"
	}
	status, errClass, httpCode, ok := parseReportedStatus(a)
	if !ok {
		return nil, "invalid status"
	}
	ev := &event{
		name:            name,
		plane:           usageledger.PlaneA2A,
		resourceID:      resourceID,
		resourceVersion: boundedText(a.str("resource_version", "aiplex.resource.version", "agent_version", "agent.version", "version"), 128),
		resourceDigest:  boundedText(a.str("resource_digest", "aiplex.resource.digest", "agent_digest", "agent.digest", "digest"), 128),
		model:           a.str("model", "model_id", "gen_ai.response.model", "gen_ai.request.model"),
		status:          status,
		errClass:        errClass,
		http:            httpCode,
		session:         a.str("session.id", "conversation.id", "session_id"),
		sequence:        a.str("event.sequence"),
		promptID:        a.str("prompt.id", "prompt_id"),
		requestID:       a.str("request_id", "aiplex.request.id", "gen_ai.response.id"),
		clientReq:       a.str("client_request_id"),
		parentReq:       a.str("parent_request_id", "aiplex.parent_request.id"),
		extra:           map[string]string{},
	}
	ev.latencyMS = optionalNonNeg(a, "duration_ms", "latency_ms", "duration")
	u, reason := invocationUsage(a)
	if reason != "" {
		return nil, reason
	}
	ev.usage = u
	ev.cost = claudeCost(a)
	return ev, ""
}

func invocationUsage(a attrSet) (*usageledger.Usage, string) {
	var bad bool
	counter := func(keys ...string) *int64 {
		p, valid := a.tokenCounter(keys...)
		bad = bad || !valid
		return p
	}
	u := &usageledger.Usage{
		InputTokens:      counter("input_tokens", "input_token_count", "gen_ai.usage.input_tokens"),
		OutputTokens:     counter("output_tokens", "output_token_count", "gen_ai.usage.output_tokens"),
		CacheReadTokens:  counter("cache_read_tokens", "cache_read_input_tokens", "cached_token_count", "gen_ai.usage.cache_read.input_tokens", "gen_ai.usage.cache_read_input_tokens"),
		CacheWriteTokens: counter("cache_write_tokens", "cache_creation_tokens", "cache_creation_input_tokens", "cache_write_input_tokens", "gen_ai.usage.cache_write.input_tokens", "gen_ai.usage.cache_write_input_tokens", "gen_ai.usage.cache_creation.input_tokens", "gen_ai.usage.cache_creation_input_tokens"),
		ReasoningTokens:  counter("reasoning_tokens", "thoughts_token_count", "gen_ai.usage.reasoning.output_tokens", "gen_ai.usage.reasoning_tokens"),
		TotalTokens:      counter("total_tokens", "total_token_count"),
	}
	if bad {
		return nil, "invalid token count"
	}
	if u.InputTokens != nil && u.CacheReadTokens != nil && *u.CacheReadTokens > *u.InputTokens {
		return nil, "cached token count exceeds input token count"
	}
	if !u.Known() {
		return nil, ""
	}
	return u, ""
}
