package api

import "github.com/vamsiramakrishnan/aiplex/pkg/modelapi"

const (
	quotaProfileOpenAI      = "openai-text"
	quotaProfileAnthropic   = "anthropic-text"
	quotaProfileInteraction = "gemini-interaction-text"
	// quotaProfileBedrockConverse meters Bedrock Converse/ConverseStream,
	// whose TokenUsage inputTokens is exclusive of cache reads and writes.
	quotaProfileBedrockConverse = "bedrock-converse-text"
	// Agentic text profiles meter multi-turn coding harness exchanges (client
	// function/tool calls, tool results, structured JSON schemas, bounded or
	// adaptive thinking, and allowlisted Anthropic betas) while still failing
	// closed on missing output caps or unpriced server-executed tools.
	quotaProfileGeminiAgentic          = "gemini-agentic-text"
	quotaProfileOpenAIAgentic          = "openai-agentic-text"
	quotaProfileAnthropicAgentic       = "anthropic-agentic-text"
	quotaProfileBedrockConverseAgentic = "bedrock-converse-agentic-text"
	// quotaProfileVertexOpenAI meters the Vertex OpenAI-compatible chat
	// endpoint, which reports no cached-input breakdown: total input and
	// billed output (reasoning folded in only when the native total proves
	// the composition).
	quotaProfileVertexOpenAI = "vertex-openai-text"
	// quotaProfileRealtime meters one admitted OpenAI Realtime response on
	// disjoint modality meters (Realtime prices text, audio and image input
	// and text and audio output separately).
	quotaProfileRealtime = "openai-realtime"
	// quotaProfileLiveAllowance meters a Gemini Live session in renewable
	// allowance windows held from the saved surface configuration.
	quotaProfileLiveAllowance = "gemini-live-allowance"
	// quotaProfileEmbedding meters input-only embedding exchanges.
	quotaProfileEmbedding = "embedding-input"
)

var (
	quotaRealtimeInputCounters  = []string{"uncached_text_input_tokens", "uncached_audio_input_tokens", "uncached_image_input_tokens", "cached_text_input_tokens", "cached_audio_input_tokens", "cached_image_input_tokens"}
	quotaRealtimeOutputCounters = []string{"text_output_tokens", "audio_output_tokens"}
	quotaLiveCounters           = []string{"input_tokens", "cached_tokens", "output_tokens", "thought_tokens", "tool_use_tokens", "total_tokens"}
)

func quotaAgenticProfile(profile string) bool {
	switch profile {
	case quotaProfileGeminiAgentic, quotaProfileOpenAIAgentic, quotaProfileAnthropicAgentic, quotaProfileBedrockConverseAgentic:
		return true
	}
	return false
}

func quotaStrictProfile(profile string) bool {
	if quotaAgenticProfile(profile) {
		return true
	}
	switch profile {
	case quotaProfileGemini, quotaProfileOpenAI, quotaProfileAnthropic, quotaProfileInteraction, quotaProfileBedrockConverse, quotaProfileVertexOpenAI, quotaProfileRealtime, quotaProfileLiveAllowance, quotaProfileEmbedding:
		return true
	}
	return false
}

// quotaProfileCounters are the token meters every binding of the profile maps.
func quotaProfileCounters(profile string) []string {
	switch profile {
	case quotaProfileGemini, quotaProfileGeminiAgentic, quotaProfileInteraction:
		return []string{"uncached_input_tokens", "cached_tokens", "output_tokens", "thought_tokens"}
	case quotaProfileOpenAI, quotaProfileOpenAIAgentic, quotaProfileAnthropic, quotaProfileAnthropicAgentic, quotaProfileBedrockConverse, quotaProfileBedrockConverseAgentic:
		return []string{"uncached_input_tokens", "cached_tokens", "output_tokens"}
	case quotaProfileVertexOpenAI:
		return []string{"input_tokens", "output_tokens"}
	case quotaProfileEmbedding:
		return []string{"input_tokens"}
	case quotaProfileRealtime:
		return append(append([]string(nil), quotaRealtimeInputCounters...), quotaRealtimeOutputCounters...)
	}
	return nil
}

// quotaProfileOutputCounters are the subsets of one output cap.
func quotaProfileOutputCounters(profile string) []string {
	switch profile {
	case quotaProfileGemini, quotaProfileGeminiAgentic, quotaProfileInteraction:
		return []string{"output_tokens", "thought_tokens"}
	case quotaProfileRealtime:
		return quotaRealtimeOutputCounters
	case quotaProfileEmbedding:
		return nil
	}
	return []string{"output_tokens"}
}

// quotaProfileCacheWriteOptions lists the alternative cache-write meter sets a
// binding of the profile may map: the scalar alone (one price for every TTL)
// or the provider's complete per-TTL breakdown (one price per TTL). Mapping
// both would double count. A binding that maps neither refuses any positive
// cache write (fail closed).
func quotaProfileCacheWriteOptions(profile string) [][]string {
	switch profile {
	case quotaProfileAnthropic, quotaProfileAnthropicAgentic, quotaProfileBedrockConverse, quotaProfileBedrockConverseAgentic, quotaProfileGemini, quotaProfileGeminiAgentic:
		return [][]string{{"cache_write_tokens"}, {"cache_write_5m_tokens", "cache_write_1h_tokens"}}
	case quotaProfileOpenAI, quotaProfileOpenAIAgentic:
		return [][]string{{"cache_write_tokens"}, {"cache_write_30m_tokens", "cache_write_12h_tokens"}}
	}
	return nil
}

// quotaProfileTokenCounter reports whether a native counter may be mapped by
// a binding of the profile.
func quotaProfileTokenCounter(profile, native string) bool {
	if profile == quotaProfileLiveAllowance {
		for _, counter := range quotaLiveCounters {
			if native == counter {
				return true
			}
		}
		return false
	}
	for _, required := range quotaProfileCounters(profile) {
		if native == required {
			return true
		}
	}
	for _, option := range quotaProfileCacheWriteOptions(profile) {
		for _, counter := range option {
			if native == counter {
				return true
			}
		}
	}
	return false
}

// quotaBindingCacheWrites returns the cache-write counters a binding maps, or
// false when its mapping is not exactly one complete documented option.
func quotaBindingCacheWrites(binding QuotaBinding) ([]string, bool) {
	var mapped []string
	for _, option := range quotaProfileCacheWriteOptions(binding.Profile) {
		count := 0
		for _, counter := range option {
			if binding.Meters[counter] != "" {
				count++
			}
		}
		if count == 0 {
			continue
		}
		if count != len(option) || mapped != nil {
			return nil, false
		}
		mapped = option
	}
	return mapped, true
}

// quotaProfileInputCounters are the disjoint subsets of one input ceiling.
func quotaProfileInputCounters(binding QuotaBinding) []string {
	if binding.Profile == quotaProfileVertexOpenAI || binding.Profile == quotaProfileEmbedding {
		return []string{"input_tokens"}
	}
	if binding.Profile == quotaProfileRealtime {
		return quotaRealtimeInputCounters
	}
	counters := []string{"uncached_input_tokens", "cached_tokens"}
	writes, _ := quotaBindingCacheWrites(binding)
	return append(counters, writes...)
}

func quotaProfileOperation(binding QuotaBinding) bool {
	switch binding.Profile {
	case quotaProfileGemini, quotaProfileGeminiAgentic:
		if binding.Provider == "gemini-developer" {
			// Gemini Developer API: same GenerateContentResponse usage.
			return binding.OperationID == "gemini.models.generateContent" || binding.OperationID == "gemini.models.streamGenerateContent"
		}
		if binding.Provider == modelapi.ProviderBusinessAICode {
			return binding.OperationID == modelapi.BusinessAICodeGenerateOperation || binding.OperationID == modelapi.BusinessAICodeStreamGenerateOperation
		}
		if binding.Provider == modelapi.ProviderCloudCodePA {
			return binding.OperationID == modelapi.CloudCodePAGenerateOperation ||
				binding.OperationID == modelapi.CloudCodePAStreamGenerateOperation ||
				binding.OperationID == modelapi.CloudCodePACompleteCodeOperation ||
				binding.OperationID == modelapi.CloudCodePAGenerateCodeOperation
		}
		return binding.Provider == "google" && (binding.OperationID == "models.generateContent" || binding.OperationID == "models.streamGenerateContent" || binding.OperationID == "endpoints.generateContent" || binding.OperationID == "endpoints.streamGenerateContent")
	case quotaProfileOpenAI, quotaProfileOpenAIAgentic:
		// Provider operations share the OpenAI wire format and usage composition.
		switch binding.OperationID {
		case "openai.chat-completions", "response.create", "openai.v1.chat-completions", "openai.v1.completions", "openai.v1.responses", "azure.v1.chat-completions", "azure.v1.completions", "azure.v1.responses", "azure.deployments.chat-completions":
			return true
		case "openai.v1.responses-websocket":
			// One admitted response.create per exchange (token-metered
			// WebSocket session).
			return true
		case "compat.chat-completions", "compat.completions":
			// Generic compatible servers carry no provider usage contract;
			// the surface must declare OpenAI or DeepSeek usage semantics
			// (checked when the invocation is prepared). Both settle as
			// uncached and cached input; DeepSeek's cache hit is the cached
			// part.
			return true
		}
		return false
	case quotaProfileAnthropic, quotaProfileAnthropicAgentic:
		switch binding.OperationID {
		case "anthropic.messages":
			return true
		case "azure.anthropic.messages":
			return binding.Provider == "azure-openai"
		case "models.rawPredict", "models.streamRawPredict":
			return binding.Provider == "anthropic" || binding.Provider == "google"
		case "bedrock.invoke", "bedrock.invoke-stream":
			// Anthropic Messages bodies on Bedrock InvokeModel.
			return binding.Provider == "bedrock"
		case "bedrock-mantle.messages":
			// The Messages API on the bedrock-mantle endpoint.
			return binding.Provider == "bedrock"
		}
		return false
	case quotaProfileBedrockConverse, quotaProfileBedrockConverseAgentic:
		return binding.Provider == "bedrock" && (binding.OperationID == "bedrock.converse" || binding.OperationID == "bedrock.converse-stream")
	case quotaProfileVertexOpenAI:
		return binding.Provider == "google" && binding.OperationID == "openai.chat-completions"
	case quotaProfileInteraction:
		return (binding.Provider == "google" && binding.OperationID == "interaction.create") || (binding.Provider == "gemini-developer" && binding.OperationID == "gemini.interactions.create")
	case quotaProfileEmbedding:
		switch binding.OperationID {
		case "openai.v1.embeddings":
			return binding.Provider == "openai"
		case "azure.v1.embeddings", "azure.deployments.embeddings":
			return binding.Provider == "azure-openai"
		case "gemini.models.embedContent", "gemini.models.batchEmbedContents":
			return binding.Provider == "gemini-developer"
		case "models.predict", "endpoints.predict", "models.embedContent":
			return binding.Provider == "google"
		}
		return false
	case quotaProfileRealtime:
		return binding.OperationID == "openai.v1.realtime"
	case quotaProfileLiveAllowance:
		// Vertex Live only. Developer API Live (gemini.live.connect) has no
		// token profile: its usageMetadata snapshots are not documented as
		// session-cumulative, so no hold may be settled from them.
		return binding.Provider == "google" && binding.OperationID == "live.connect"
	}
	return binding.Profile == quotaProfileRequests
}
