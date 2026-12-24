package modelapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

type jsonObservation struct {
	usage *UsageObservation
	// advisory usage (an InvokeModel family body) is ledger telemetry only:
	// it is never fed to a token-metered lease.
	advisory         bool
	resource         Resource
	nativeTerminal   bool
	gemini           bool
	candidateCount   int
	foreignCandidate bool
	modelVersion     string
	deferredVersion  bool
	eventType        string
}

func cumulativeUsage(op Operation) bool {
	switch op.ID {
	case "models.generateContent", "models.streamGenerateContent", "endpoints.generateContent", "endpoints.streamGenerateContent",
		BusinessAICodeGenerateOperation, BusinessAICodeStreamGenerateOperation,
		CloudCodePAGenerateOperation, CloudCodePAStreamGenerateOperation, CloudCodePACompleteCodeOperation, CloudCodePAGenerateCodeOperation,
		"openai.chat-completions", "response.create", "response.get", "interaction.create", "interaction.get", "anthropic.messages", BedrockMantleMessagesOperation, AzureAnthropicMessagesOperation,
		"openai.v1.chat-completions", "openai.v1.responses", "azure.v1.chat-completions", "azure.v1.responses", "azure.deployments.chat-completions", "compat.chat-completions",
		openAICompletionsOperation, azureCompletionsOperation, compatCompletionsOperation,
		"bedrock.converse", "bedrock.converse-stream":
		return true
	default:
		return utilityCumulative(op)
	}
}

// anthropicWire reports a Messages-format body on this surface: the native
// Messages API, Vertex rawPredict on the anthropic publisher, or a Bedrock
// InvokeModel body whose model-native payload is the Messages shape.
func (g *Gateway) anthropicWire(op Operation) bool {
	return anthropicMessagesOperation(op) || (g.surface.Publisher == "anthropic" && anthropicOperation(op)) || bedrockInvoke(op)
}

// nativePayload shares a decoded object between the SSE error check and the
// provider reducer. Keep the original bytes for strict duplicate/depth checks,
// non-object protocols and byte-preserving relay. Never cache across frames.
type nativePayload struct {
	data      []byte
	root      map[string]json.RawMessage
	eventType string
}

func (p *nativePayload) decodeRoot() error {
	if p.root != nil {
		return nil
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(p.data, &root); err != nil {
		return err
	}
	p.root = root
	p.eventType = nativeString(root["type"])
	return nil
}

// Optional metadata is routinely absent on deltas. Avoid asking the JSON
// decoder to construct a syntax error for every missing field.
func nativeString(raw json.RawMessage) string {
	if raw == nil {
		return ""
	}
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func (g *Gateway) inspectJSON(ctx context.Context, owner Owner, op Operation, data []byte, terminal, includeUsage bool) (jsonObservation, error) {
	return g.inspectPayload(ctx, owner, op, nativePayload{data: data}, terminal, includeUsage)
}

func (g *Gateway) inspectPayload(ctx context.Context, owner Owner, op Operation, payload nativePayload, terminal, includeUsage bool) (jsonObservation, error) {
	data := payload.data
	if isBusinessAICodeStatelessNoUsage(op) || isCloudCodePAStatelessNoUsage(op) {
		return jsonObservation{}, nil
	}
	if utilityNoUsage(op) {
		includeUsage = false // ops_utility.go: never a usage-bearing response
	}
	if result, handled, err := inspectStateless(g.surface.ID, op, data, includeUsage); handled {
		return result, err
	}
	if route := invokeRouteOf(ctx); bedrockInvoke(op) && !route.anthropic {
		// A documented family is read only by its own parser, and an id that
		// names another vendor never reaches the Anthropic one, whatever the
		// body looks like (bedrock_invoke_families.go).
		if !includeUsage || op.ID != "bedrock.invoke" || route.family == nil {
			return jsonObservation{}, nil
		}
		return g.inspectInvokeFamily(route.family, op, data), nil
	}
	if bedrockOperation(op) && !(bedrockInvoke(op) && anthropicShaped(data)) {
		return g.inspectBedrockJSON(op, data, includeUsage)
	}
	if geminiGeneration(op) && jsonArray(data) {
		return g.inspectGeminiArray(ctx, owner, op, data, terminal, includeUsage)
	}
	var result jsonObservation
	if err := payload.decodeRoot(); err != nil {
		if op.Action == Create {
			return result, fmt.Errorf("invalid resource creation response")
		}
		return result, nil
	}
	object, envelope, err := payload.responseObject(&result, includeUsage)
	if err != nil {
		return result, err
	}
	if err := g.inspectResource(ctx, owner, op, object, &result, terminal, includeUsage); err != nil {
		return result, err
	}
	if !includeUsage {
		// A stream has an end, whether or not it reports usage.
		result.nativeTerminal = payload.nativeTerminal(object)
		return result, nil
	}
	return g.inspectUsage(op, payload, object, envelope, result, terminal)
}

// Only wrapped responses carry a separate envelope. Preserve it for conflict
// checks without decoding identical usage blocks twice on ordinary deltas.
func (payload nativePayload) responseObject(result *jsonObservation, includeUsage bool) (object, envelope map[string]json.RawMessage, err error) {
	root := payload.root
	if includeUsage {
		if raw := root["modelVersion"]; raw != nil {
			if json.Unmarshal(raw, &result.modelVersion) != nil {
				return nil, nil, fmt.Errorf("invalid native model version")
			}
		}
	}
	result.eventType = payload.eventType
	object = root
	for _, key := range []string{"interaction", "response", "message"} {
		if raw := root[key]; raw != nil {
			if envelope == nil {
				envelope = root
				object = maps.Clone(object)
			}
			if err := json.Unmarshal(raw, &object); err != nil || object == nil {
				return nil, nil, fmt.Errorf("invalid native response object")
			}
		}
	}
	if includeUsage && result.modelVersion == "" {
		if raw := object["modelVersion"]; raw != nil {
			if json.Unmarshal(raw, &result.modelVersion) != nil {
				return nil, nil, fmt.Errorf("invalid native model version")
			}
		}
	}
	if includeUsage && result.modelVersion == "" {
		if raw := object["model"]; raw != nil {
			if json.Unmarshal(raw, &result.modelVersion) != nil {
				return nil, nil, fmt.Errorf("invalid native model identity")
			}
		}
	}
	return object, envelope, nil
}

func (g *Gateway) inspectResource(ctx context.Context, owner Owner, op Operation, object map[string]json.RawMessage, result *jsonObservation, terminal, includeUsage bool) error {
	id := ""
	for _, key := range []string{"id", "name", "responseId"} {
		if raw := object[key]; raw != nil {
			if json.Unmarshal(raw, &id) != nil {
				if includeUsage || op.Action == Create {
					return fmt.Errorf("invalid native resource identity")
				}
				continue
			}
			if id != "" {
				break
			}
		}
	}
	if id != "" && op.ResourceKind != "" {
		normalized, err := g.resourceID(op.ResourceKind, id)
		if err != nil {
			return err
		}
		id = normalized
		if op.Action == Create {
			if err = g.options.Ownership.Bind(ctx, owner, Resource{op.ResourceKind, id}); err != nil {
				return err
			}
		}
	} else if op.Action == Create && terminal {
		return fmt.Errorf("creation response omitted resource identity")
	}
	if id != "" {
		kind := op.ResourceKind
		if kind == "" {
			kind = "response"
		}
		result.resource = Resource{kind, id}
	}
	return nil
}

func (g *Gateway) inspectUsage(op Operation, payload nativePayload, object, envelope map[string]json.RawMessage, result jsonObservation, terminal bool) (jsonObservation, error) {
	root := payload.root
	usage, gemini, err := readNativeUsage(object, envelope)
	if err != nil {
		return result, err
	}
	result.gemini = gemini
	result.nativeTerminal = payload.nativeTerminal(object)
	rawCandidates := root["candidates"]
	if rawCandidates == nil {
		rawCandidates = object["candidates"]
	}
	if !result.nativeTerminal && (op.ID == CloudCodePACompleteCodeOperation || op.ID == CloudCodePAGenerateCodeOperation) && rawCandidates == nil && result.gemini && !payload.hasTopLevelSSEError() {
		result.nativeTerminal = true
	}
	if rawCandidates != nil {
		var candidates []struct {
			Index int `json:"index"`
		}
		if json.Unmarshal(rawCandidates, &candidates) != nil {
			return result, fmt.Errorf("invalid provider candidates")
		}
		result.candidateCount = len(candidates)
		for _, candidate := range candidates {
			if candidate.Index != 0 {
				result.foreignCandidate = true
			}
		}
	}
	if result.eventType == "message_start" && g.anthropicWire(op) {
		// message_start.output_tokens is a placeholder (1-3 tokens), never a
		// usage report; the cumulative message_delta carries the real count.
		delete(usage, "output_tokens")
	}
	if raw := root["predictions"]; raw != nil && len(usage) == 0 && predictOperation(op) {
		return result, embeddingPredictUsage(&result, g.surface.ID, op, raw)
	}
	if len(usage) == 0 {
		return result, nil
	}
	counters := map[string]int64{}
	if err := g.readNativeCounters(op, usage, counters); err != nil {
		return result, err
	}
	g.applyNativeComposition(op, object, usage, rawCandidates, counters, result)
	if len(counters) == 0 {
		return result, nil
	}
	if root["event_type"] != nil || root["type"] != nil {
		terminal = result.nativeTerminal
	}
	result.usage = &UsageObservation{Source: "upstream", SurfaceID: g.surface.ID, OperationID: op.ID, ResourceID: result.resource.ID, Terminal: terminal, Counters: counters, Cumulative: cumulativeUsage(op) || g.anthropicWire(op), ModelVersion: result.modelVersion}
	if tier := serviceTier(object, usage); tier != "" {
		result.usage.Dimensions = map[string]string{DimensionServiceTier: tier}
	}
	return result, nil
}

var nativeTokenNames = map[string]string{
	"input_tokens": "input_tokens", "total_input_tokens": "input_tokens", "totalInputTokens": "input_tokens", "promptTokenCount": "input_tokens", "prompt_tokens": "input_tokens",
	"output_tokens": "output_tokens", "total_output_tokens": "output_tokens", "totalOutputTokens": "output_tokens", "candidatesTokenCount": "output_tokens", "completion_tokens": "output_tokens",
	"cache_read_input_tokens": "cached_tokens", "cache_creation_input_tokens": "cache_write_tokens",
	"total_thought_tokens": "thought_tokens", "totalThoughtTokens": "thought_tokens", "thoughtsTokenCount": "thought_tokens",
	"total_cached_tokens": "cached_tokens", "totalCachedTokens": "cached_tokens", "cachedContentTokenCount": "cached_tokens",
	"total_tokens": "total_tokens", "totalTokens": "total_tokens", "totalTokenCount": "total_tokens", "total_tool_use_tokens": "tool_use_tokens", "totalToolUseTokens": "tool_use_tokens", "toolUsePromptTokenCount": "tool_use_tokens",
}

func (g *Gateway) readNativeCounters(op Operation, usage map[string]json.RawMessage, counters map[string]int64) error {
	for native, target := range nativeTokenNames {
		if err := readTokenCounter(counters, target, usage[native]); err != nil {
			return err
		}
	}
	if err := readTokenDetails(usage, counters, g.anthropicWire(op)); err != nil {
		return err
	}
	if raw := usage["server_tool_use"]; raw != nil {
		var calls map[string]json.RawMessage
		if json.Unmarshal(raw, &calls) != nil {
			return fmt.Errorf("invalid native server-tool usage")
		}
		// Server-tool requests are billed per request, not per token. Each
		// documented counter is kept as ledger telemetry under its own name;
		// server_tool_calls marks any positive quantity so that every strict
		// token profile fails closed (see serverToolMetering).
		for key, quantity := range calls {
			if bytes.Equal(bytes.TrimSpace(quantity), []byte("null")) {
				continue
			}
			var n int64
			if json.Unmarshal(quantity, &n) != nil || n < 0 {
				return fmt.Errorf("invalid native server-tool quantity")
			}
			if meter, valid := serverToolCounter(strings.TrimSuffix(key, "_requests")); valid {
				counters[meter] = n
			}
			if n > 0 {
				counters["server_tool_calls"] = 1
			}
		}
	}
	// Per-modality token splits (units.go): subsets, observed when reported;
	// an unreadable split is dropped (unknown), never guessed.
	if modality := map[string]int64{}; modalityCounters(usage, modality) == nil {
		for key, n := range modality {
			counters[key] = n
		}
	}
	return nil
}

func (g *Gateway) applyNativeComposition(op Operation, object, usage map[string]json.RawMessage, rawCandidates json.RawMessage, counters map[string]int64, result jsonObservation) {
	// Provider-side tool requests the response reports (OpenAI built-in tool
	// output items, Gemini grounding queries): per-call quantities, never
	// tokens. Anthropic's server_tool_use is read above.
	if ResponsesOperation(op.ID) {
		countResponsesServerTools(object["output"], counters)
	}
	if result.gemini {
		countGeminiServerTools(usage, rawCandidates, counters)
	}
	if op.ID == "openai.chat-completions" && g.surface.Provider == nil {
		vertexCompletionComposition(counters)
	}
	if result.gemini && geminiGeneration(op) && ((g.surface.Provider != nil && g.surface.Provider.ID == ProviderGeminiDeveloper) || g.surface.IsBusinessAICode() || g.surface.IsCloudCodePA()) {
		if result.nativeTerminal {
			if input, inputOK := counters["input_tokens"]; inputOK {
				if total, totalOK := counters["total_tokens"]; totalOK {
					if _, outputOK := counters["output_tokens"]; !outputOK {
						thoughts, hasThoughts := counters["thought_tokens"]
						if input >= 0 && thoughts >= 0 && total >= input && ((!hasThoughts && total == input+counters["tool_use_tokens"]) || (hasThoughts && input+thoughts+counters["tool_use_tokens"] == total)) {
							counters["output_tokens"] = 0
						}
					}
				}
			}
		}
		geminiProto3Defaults(counters)
	}
	if (op.ID == "compat.chat-completions" || op.ID == compatCompletionsOperation) && g.surface.Provider != nil && g.surface.Provider.UsageSemantics == UsageSemanticsDeepSeek {
		deepseekCacheCounters(usage, counters)
	}
}

// deepseekCacheCounters settles the cache split of a usage object on a surface
// that declares DeepSeek usage semantics. DeepSeek documents
// (https://api-docs.deepseek.com/api/create-chat-completion, read 2026-11-14)
// prompt_tokens as "prompt_cache_hit_tokens + prompt_cache_miss_tokens" and
// prompt_tokens_details.cached_tokens as "Same as prompt_cache_hit_tokens";
// input is billed as cache hit or cache miss only, so no tokens are written to
// the cache apart from them. With hit, miss and prompt all present as
// non-negative integers, hit + miss = prompt, cached_tokens (when reported)
// equal to hit and no positive cache_write_tokens, the hit is cached input and
// cache writes are zero. Otherwise the split is unknown: cached and
// cache-write tokens are removed, never guessed, and under the openai-text
// profile the attempt stays unknown as for any usage without a cached-input
// breakdown. Input and output tokens are kept as reported.
func deepseekCacheCounters(usage map[string]json.RawMessage, counters map[string]int64) {
	read := func(field string) (int64, bool) {
		raw := usage[field]
		var n int64
		if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &n) != nil || n < 0 {
			return 0, false
		}
		return n, true
	}
	hit, hitOK := read("prompt_cache_hit_tokens")
	miss, missOK := read("prompt_cache_miss_tokens")
	prompt, promptOK := read("prompt_tokens")
	cached, cachedOK := counters["cached_tokens"]
	if hitOK && missOK && promptOK && hit <= prompt && miss == prompt-hit && (!cachedOK || cached == hit) && counters["cache_write_tokens"] == 0 {
		counters["cached_tokens"] = hit
		counters["cache_write_tokens"] = 0
		return
	}
	delete(counters, "cached_tokens")
	delete(counters, "cache_write_tokens")
}

// geminiProto3Defaults applies the rule strict settlement uses
// (normalizeGeminiFinal) to the ledger's observation of a generation usage
// block that reports prompt, candidates and total: proto3 omits zero counters,
// so an absent cachedContentTokenCount is 0 (the live Gemini Developer API
// omits it when nothing was cached), and thoughts are
// total - prompt - candidates - tool-use prompt. A block missing any of the
// three counters is left as reported (unknown stays unknown).
func geminiProto3Defaults(counters map[string]int64) {
	input, inputOK := counters["input_tokens"]
	output, outputOK := counters["output_tokens"]
	total, totalOK := counters["total_tokens"]
	if !inputOK || !outputOK || !totalOK {
		return
	}
	if _, ok := counters["cached_tokens"]; !ok {
		counters["cached_tokens"] = 0
	}
	thought := total - input - output - counters["tool_use_tokens"]
	if explicit, ok := counters["thought_tokens"]; thought >= 0 && (!ok || explicit == thought) {
		counters["thought_tokens"] = thought
	}
}

// vertexCompletionComposition gives the Vertex OpenAI-compatible endpoint's
// counters OpenAI semantics. Unlike OpenAI, Gemini on that endpoint reports
// completion_tokens EXCLUDING reasoning_tokens (prompt + completion +
// reasoning = total). Open models on the same endpoint may follow OpenAI's
// inclusive convention, so the native total decides: an exclusive composition
// folds reasoning into output; an inclusive one stays; anything else leaves
// output and total unknown rather than guessing.
func vertexCompletionComposition(counters map[string]int64) {
	thought, hasThought := counters["thought_tokens"]
	output, hasOutput := counters["output_tokens"]
	if !hasThought || thought == 0 || !hasOutput {
		return
	}
	input, hasInput := counters["input_tokens"]
	total, hasTotal := counters["total_tokens"]
	switch {
	case hasInput && hasTotal && total == input+output+thought:
		counters["output_tokens"] = output + thought
	case hasInput && hasTotal && total == input+output && thought <= output:
	default:
		delete(counters, "output_tokens")
		delete(counters, "total_tokens")
	}
}

// cacheWriteBuckets maps a per-TTL cache-write breakdown object. Every key
// must be a known bucket: an unrecognized bucket would leave the documented
// sum incomplete, so it is rejected rather than ignored. A missing known
// bucket is its documented default 0.
func cacheWriteBuckets(raw json.RawMessage, names map[string]string) (map[string]int64, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, fmt.Errorf("invalid cache-write breakdown")
	}
	out := map[string]int64{}
	for _, meter := range names {
		out[meter] = 0
	}
	for key, value := range fields {
		meter, known := names[key]
		if !known {
			return nil, fmt.Errorf("unrecognized cache-write bucket %q", key)
		}
		var n int64
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			continue
		}
		if json.Unmarshal(value, &n) != nil || n < 0 || n > 1<<53 {
			return nil, fmt.Errorf("invalid cache-write bucket")
		}
		out[meter] = n
	}
	return out, nil
}

// cacheWriteFamilies are the per-TTL cache-write meters of each provider.
var cacheWriteFamilies = [][]string{{"cache_write_5m_tokens", "cache_write_1h_tokens"}, {"cache_write_30m_tokens", "cache_write_12h_tokens"}}

// reconcileCacheWriteBuckets derives the scalar from a complete breakdown and
// rejects a breakdown that contradicts a reported scalar.
func reconcileCacheWriteBuckets(counters map[string]int64) error {
	for _, family := range cacheWriteFamilies {
		var sum int64
		present := false
		for _, meter := range family {
			if n, ok := counters[meter]; ok {
				present = true
				sum += n
			}
		}
		if !present {
			continue
		}
		if sum > 1<<53 {
			return fmt.Errorf("cache writes exceed provider counter limit")
		}
		if scalar, ok := counters["cache_write_tokens"]; ok && scalar != sum {
			return fmt.Errorf("cache-write breakdown conflicts with its total")
		}
		counters["cache_write_tokens"] = sum
	}
	return nil
}

func jsonArray(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	return len(trimmed) > 0 && trimmed[0] == '['
}

// anthropicShaped reports a decoded Messages-API object or stream event: the
// documented shape of an Anthropic model's InvokeModel body on Bedrock.
func anthropicShaped(data []byte) bool {
	var probe struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &probe) != nil {
		return false
	}
	switch probe.Type {
	case "message", "message_start", "message_delta", "message_stop", "content_block_start", "content_block_delta", "content_block_stop", "ping", "error":
		return true
	}
	return false
}

// inspectGeminiArray observes streamGenerateContent without alt=sse: one JSON
// array of GenerateContentResponse. usageMetadata is cumulative within the
// stream, so the last element is authoritative; earlier elements must not
// regress and are never added.
func (g *Gateway) inspectGeminiArray(ctx context.Context, owner Owner, op Operation, data []byte, terminal, includeUsage bool) (jsonObservation, error) {
	var elements []json.RawMessage
	if err := json.Unmarshal(data, &elements); err != nil {
		return jsonObservation{}, nil
	}
	var last jsonObservation
	var cumulative execution.CumulativeUsage
	version := ""
	seenTerminal := false
	for i, element := range elements {
		value, err := g.inspectJSON(ctx, owner, op, element, terminal && i == len(elements)-1, includeUsage)
		if err != nil {
			return value, err
		}
		if value.modelVersion != "" {
			if version != "" && version != value.modelVersion {
				return value, fmt.Errorf("native model version changed within stream")
			}
			version = value.modelVersion
		}
		if value.usage != nil {
			if err = cumulative.Observe(value.usage.Counters); err != nil {
				return value, err
			}
		}
		if seenTerminal && (value.candidateCount > 0 || value.usage == nil || !value.gemini) {
			return value, fmt.Errorf("native generation continued after final marker")
		}
		if value.nativeTerminal {
			seenTerminal = true
		}
		if value.candidateCount > last.candidateCount {
			last.candidateCount = value.candidateCount
		}
		last.foreignCandidate = last.foreignCandidate || value.foreignCandidate
		if value.usage != nil {
			last.usage = value.usage
		}
		if value.resource.ID != "" {
			last.resource = value.resource
		}
		last.gemini = last.gemini || value.gemini
		last.nativeTerminal = seenTerminal
	}
	last.modelVersion = version
	if last.usage != nil {
		if last.usage.ModelVersion == "" {
			last.usage.ModelVersion = version
		}
		if terminal && last.nativeTerminal {
			last.usage.Terminal = true
		}
	}
	return last, nil
}

func predictOperation(op Operation) bool {
	return op.ID == "models.predict" || op.ID == "endpoints.predict"
}

// embeddingPredictUsage reads Vertex embedding :predict statistics
// (predictions[].embeddings.statistics.token_count, summed per instance).
// Other :predict models have model-defined bodies: usage stays unknown unless
// every prediction carries the embedding statistics.
func embeddingPredictUsage(result *jsonObservation, surfaceID string, op Operation, raw json.RawMessage) error {
	var predictions []struct {
		Embeddings *struct {
			Statistics *struct {
				TokenCount json.RawMessage `json:"token_count"`
			} `json:"statistics"`
		} `json:"embeddings"`
	}
	if json.Unmarshal(raw, &predictions) != nil || len(predictions) == 0 {
		return nil
	}
	var sum int64
	for _, p := range predictions {
		if p.Embeddings == nil || p.Embeddings.Statistics == nil || p.Embeddings.Statistics.TokenCount == nil {
			return nil
		}
		// Accept 3.0 or 3e0, but never round a fractional statistic.
		count, ok := providerDecimal(p.Embeddings.Statistics.TokenCount)
		if !ok || !count.IsInt() || !count.Num().IsInt64() {
			return nil
		}
		n := count.Num().Int64()
		if n > (1<<53)-sum {
			return nil
		}
		sum += n
	}
	result.nativeTerminal = true
	result.usage = &UsageObservation{Source: "upstream", SurfaceID: surfaceID, OperationID: op.ID, Terminal: true, Counters: map[string]int64{"input_tokens": sum}, Cumulative: true}
	return nil
}

func (p nativePayload) nativeTerminal(object map[string]json.RawMessage) bool {
	root, nativeType := p.root, p.eventType
	if nativeType == "message_delta" {
		var delta map[string]json.RawMessage
		var reason string
		if json.Unmarshal(root["delta"], &delta) == nil && json.Unmarshal(delta["stop_reason"], &reason) == nil && reason != "" {
			return true
		}
	}
	if nativeType == "message_stop" {
		return true
	}
	if nativeType == "message" {
		var reason string
		if json.Unmarshal(object["stop_reason"], &reason) == nil && reason != "" {
			return true
		}
	}

	for _, value := range []string{nativeString(root["event_type"]), nativeType} {
		switch value {
		case "interaction.completed", "interaction.cancelled", "interaction.failed", "response.completed", "response.cancelled", "response.failed", "response.incomplete":
			return true
		}
	}
	switch nativeString(object["status"]) {
	case "completed", "cancelled", "failed", "incomplete":
		return true
	}
	rawCandidates := root["candidates"]
	if rawCandidates == nil {
		rawCandidates = object["candidates"]
	}
	if rawCandidates != nil {
		var candidates []struct {
			FinishReason string `json:"finishReason"`
		}
		if json.Unmarshal(rawCandidates, &candidates) == nil && len(candidates) > 0 {
			for _, candidate := range candidates {
				if candidate.FinishReason == "" || candidate.FinishReason == "FINISH_REASON_UNSPECIFIED" {
					return false
				}
			}
			return true
		}
	}
	for _, raw := range []json.RawMessage{root["promptFeedback"], object["promptFeedback"]} {
		// A blocked prompt gets no candidate, so no finish reason follows.
		var feedback struct {
			BlockReason string `json:"blockReason"`
		}
		if raw != nil && json.Unmarshal(raw, &feedback) == nil && feedback.BlockReason != "" && feedback.BlockReason != "BLOCK_REASON_UNSPECIFIED" {
			return true
		}
	}
	if raw := root["choices"]; raw != nil {
		var choices []struct {
			FinishReason *string `json:"finish_reason"`
		}
		if json.Unmarshal(raw, &choices) == nil && len(choices) > 0 {
			for _, choice := range choices {
				if choice.FinishReason == nil || *choice.FinishReason == "" {
					return false
				}
			}
			return true
		}
	}
	return false
}

func (p nativePayload) hasTopLevelSSEError() bool {
	if p.eventType == "error" {
		return true
	}
	raw, exists := p.root["error"]
	if !exists {
		return false
	}
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func (g *Gateway) emitLegacy(ctx context.Context, owner Owner, value *UsageObservation) {
	if value != nil && g.options.Observe != nil {
		g.options.Observe(ctx, owner, *value)
	}
}
func (g *Gateway) observeJSON(ctx context.Context, owner Owner, op Operation, data []byte, terminal bool) error {
	if g.options.Observe == nil {
		_, err := g.inspectJSON(ctx, owner, op, data, terminal, false)
		return err
	}
	result, err := g.inspectJSON(ctx, owner, op, data, terminal, true)
	if err == nil {
		g.emitLegacy(ctx, owner, result.usage)
		return nil
	}
	// Legacy observation is advisory on uncontrolled paths: a response the
	// gateway would deliver without an observer is not rejected because its
	// usage object is malformed. Usage then stays unobserved (unknown).
	_, err = g.inspectJSON(ctx, owner, op, data, terminal, false)
	return err
}

// openSSEStream observes a stream without a lease, for the ledger only. It never
// fabricates usage when a stream ends without a terminal usage event, and never
// marks intermediate chunks or errored/truncated streams as terminal.
type openSSEStream struct {
	*exchange
	progress  sseProgress
	seenError bool
	latest    *UsageObservation // of the end of the answer
}

// copySSE relays a stream without a lease and preserves its native bytes, including
// comments, event IDs and multi-line data.
func (x *exchange) copySSE() *fault {
	stream := &openSSEStream{exchange: x, progress: x.g.newSSEProgress(x.op)}
	ended, broken := x.relayOpen(x.events(&stream.progress), stream.handleFrame)
	// Many callers leave as soon as they have the last event.
	terminal := (ended || x.gone()) && !stream.seenError && stream.latest != nil && stream.progress.complete()
	if stream.latest != nil {
		stream.latest.Terminal = terminal
		x.g.emitLegacy(x.r.Context(), x.owner, stream.latest)
	}
	if terminal || ended && !stream.seenError && stream.progress.closed() {
		return x.settleStream(terminal)
	}
	return broken
}

// handleFrame returns a fault only when a new resource could not be bound to its
// owner: the caller must not learn its id then.
func (s *openSSEStream) handleFrame(raw []byte) *fault {
	payload, eventID, err := s.progress.frame(raw)
	if err != nil {
		s.seenError = true
		s.noteProviderError(err)
	}
	if len(payload.data) == 0 {
		return nil
	}
	ctx := s.r.Context()
	if s.g.options.Observe == nil {
		_, err := s.g.inspectPayload(ctx, s.owner, s.op, payload, false, false)
		return s.unbound(err)
	}
	if validateJSON(payload.data) != nil {
		s.seenError = true
	}
	result, err := s.g.inspectPayload(ctx, s.owner, s.op, payload, false, true)
	if err != nil {
		s.seenError = true
		_, err = s.g.inspectPayload(ctx, s.owner, s.op, payload, false, false)
		return s.unbound(err)
	}
	if s.progress.observe(result) != nil {
		s.seenError = true
	}
	if result.usage == nil {
		return nil
	}
	result.usage.EventID = eventID
	result.usage.Terminal = false
	if s.seenError || !s.progress.final {
		s.g.emitLegacy(ctx, s.owner, result.usage)
		return nil
	}
	if s.latest != nil {
		if result.usage.ModelVersion == "" {
			result.usage.ModelVersion = s.latest.ModelVersion
		}
		if result.usage.ResourceID == "" {
			result.usage.ResourceID = s.latest.ResourceID
		}
		if !result.usage.Cumulative {
			s.latest.Terminal = false
			s.g.emitLegacy(ctx, s.owner, s.latest)
		}
	}
	s.latest = result.usage
	return nil
}

func (s *openSSEStream) unbound(err error) *fault {
	if err == nil {
		return nil
	}
	return s.refuseAnswer(err, afterResponse("OWNERSHIP_UNAVAILABLE", "resource ownership could not be persisted"))
}
