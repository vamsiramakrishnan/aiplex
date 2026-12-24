package api

import (
	"context"
	"maps"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/accounting"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
)

// quotaUsagePolicy adapts provider-native semantics. Durable admission, dispatch,
// terminal acknowledgement and uncertain recovery belong to pkg/accounting.
func quotaUsagePolicy(binding QuotaBinding, proof *QuotaBoundsProof, request []byte) accounting.UsagePolicy {
	binding = quotaCloneBinding(binding)
	if proof != nil {
		copy := *proof
		copy.NativeBounds = make(map[string]int64, len(proof.NativeBounds))
		maps.Copy(copy.NativeBounds, proof.NativeBounds)
		proof = &copy
	}
	policy := accounting.UsagePolicy{
		Profile: binding.Profile, Plane: binding.Plane, Meters: binding.Meters,
		ModelVersion: binding.ModelVersion, Strict: quotaStrictProfile(binding.Profile),
		ExposureIsAllowance: binding.Profile == quotaProfileLiveAllowance,
		ZeroOnNotSent:       binding.Plane == "llmplex" || binding.Plane == "a2aplex" || binding.Plane == "skillsplex" || binding.Profile == quotaProfileToolUsage || isGovernedNonCallPrimitive(binding.OperationID),
		ZeroOnRejection:     binding.Plane == "llmplex" || binding.Profile == quotaProfileToolUsage,
		ZeroOnCache:         binding.Plane == "llmplex", UnpricedOnRejection: binding.Plane == "a2aplex",
		ValidateTerminal:    func(native map[string]int64) error { return quotaValidateNativeUsage(binding, native) },
		ExceedsNativeBounds: func(native map[string]int64) bool { return quotaExceedsNativeBounds(binding, proof, native) },
	}
	if proof != nil && proof.FallbackInput > 0 && proof.FallbackOutput > 0 {
		full := QuotaBoundsProof{NativeBounds: map[string]int64{"uncached_input_tokens": proof.FallbackInput, "output_tokens": proof.FallbackOutput}}
		policy.WithinFallback = func(native map[string]int64) bool {
			return native["requests"] <= 1 && native["server_tool_calls"] == 0 && native["cache_write_tokens"] == 0 && !quotaExceedsNativeBounds(binding, &full, native)
		}
	}
	switch binding.Profile {
	case quotaProfileRequests:
		policy.Mode = accounting.RequestCount
	case quotaProfileBatch:
		policy.Mode = accounting.AsyncBatch
	case quotaProfileVoiceSeconds:
		policy.NormalizeTerminal = quotaVoiceSecondsNative
		policy.Partial = func(interim map[string]int64, _ int64) (observed, estimated map[string]int64) {
			return quotaVoiceSecondsNative(interim), nil
		}
	}
	if quotaTextProfile(binding.Profile) {
		policy.Partial = quotaPartialUsage(binding, request)
	}
	if binding.Provider == modelapi.ProviderBusinessAICode {
		policy.FallbackModelVersion = binding.ModelVersion
		if policy.FallbackModelVersion == "" {
			policy.FallbackModelVersion = binding.Model
		}
	}
	return policy
}

func quotaDurableContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return execution.CleanupContext(ctx, 5*time.Second)
}

// Missing partial counters do not assert zero. A known subset beyond its bound
// or known disjoint subsets whose sum exceeds a shared ceiling is already
// sufficient evidence.
func quotaExceedsNativeBounds(binding QuotaBinding, proof *QuotaBoundsProof, native map[string]int64) bool {
	if proof == nil {
		return false
	}
	inputLimit, attested := proof.NativeBounds["uncached_input_tokens"]
	if !attested {
		inputLimit = proof.NativeBounds["input_tokens"]
	}
	if value, known := native["input_tokens"]; known && value > inputLimit {
		return true
	}
	exceeds := func(counters []string, limit int64) bool {
		var sum int64
		for _, counter := range counters {
			value, known := native[counter]
			if !known {
				continue
			}
			if value > limit || sum > limit-value {
				return true
			}
			sum += value
		}
		return false
	}
	inputs := []string{"uncached_input_tokens", "cached_tokens", "cache_write_tokens"}
	if quotaExclusiveInputProfile(binding.Profile) {
		if _, normalized := native["uncached_input_tokens"]; !normalized {
			inputs[0] = "input_tokens"
		}
	}
	if exceeds(inputs, inputLimit) {
		return true
	}
	if binding.Profile == quotaProfileRealtime && exceeds(quotaRealtimeInputCounters, inputLimit) {
		return true
	}
	return exceeds(quotaProfileOutputCounters(binding.Profile), proof.NativeBounds["output_tokens"])
}

func quotaExclusiveInputProfile(profile string) bool {
	return profile == quotaProfileAnthropic || profile == quotaProfileAnthropicAgentic || profile == quotaProfileBedrockConverse || profile == quotaProfileBedrockConverseAgentic
}

// quotaValidateNativeUsage fails closed when a terminal report carries a
// positive cache write that the binding has no meter for, or a per-TTL
// mapping whose buckets do not add up to the reported total.
func quotaValidateNativeUsage(binding QuotaBinding, native map[string]int64) error {
	if !quotaStrictProfile(binding.Profile) {
		return nil
	}
	write := native["cache_write_tokens"]
	mapped, _ := quotaBindingCacheWrites(binding)
	if write > 0 && len(mapped) == 0 {
		return quotaStatus(502, "QUOTA_USAGE_UNMETERED", "positive cache writes have no configured meter")
	}
	if len(mapped) > 1 {
		var sum int64
		for _, counter := range mapped {
			value, present := native[counter]
			if !present {
				return quotaStatus(502, "QUOTA_USAGE_INCOMPLETE", "terminal usage omits the cache-write breakdown")
			}
			sum += value
		}
		if sum != write {
			return quotaStatus(502, "QUOTA_USAGE_INVALID", "cache-write breakdown conflicts with its total")
		}
	}
	if native["server_tool_calls"] != 0 {
		return quotaStatus(502, "QUOTA_USAGE_UNMETERED", "server-tool quantities have no token meter")
	}
	return nil
}
