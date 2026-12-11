package modelapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

// Normalized non-token counters. The names equal the usage ledger fields and
// model-price meters (pkg/usageledger/units.go); they are never folded into
// a token counter.
const (
	CounterInputTextTokens          = "input_text_tokens"
	CounterInputAudioTokens         = "input_audio_tokens"
	CounterInputImageTokens         = "input_image_tokens"
	CounterInputVideoTokens         = "input_video_tokens"
	CounterOutputTextTokens         = "output_text_tokens"
	CounterOutputAudioTokens        = "output_audio_tokens"
	CounterOutputImageTokens        = "output_image_tokens"
	CounterAudioInputMilliseconds   = "audio_input_milliseconds"
	CounterVoiceSessionMilliseconds = "voice_session_milliseconds"
	CounterVideoOutputMilliseconds  = "video_output_milliseconds"
	CounterGeneratedImages          = "generated_images"
)

// Observation dimension keys.
const (
	DimensionBatch        = "batch"
	DimensionImageSize    = "image_size"
	DimensionImageQuality = "image_quality"
	// DimensionServiceTier is the processing tier the provider reported
	// (OpenAI service_tier, Anthropic usage.service_tier).
	DimensionServiceTier = "service_tier"
)

// secondsToMilliseconds converts a provider-reported (possibly fractional)
// number of seconds to milliseconds, rounding up so no billed fraction is
// lost. The ceiling is computed exactly from the decimal text of the JSON
// number (no floating point): 1.0000000001 s is 1001 ms, and any positive
// length is at least 1 ms. The number is bounded (0 to 1e9 seconds, at most
// 64 characters, exponent within ±64).
func secondsToMilliseconds(raw json.RawMessage) (int64, error) {
	seconds, ok := providerDecimal(raw)
	if !ok || seconds.Cmp(big.NewRat(1e9, 1)) > 0 {
		return 0, fmt.Errorf("invalid provider duration")
	}
	ms := new(big.Rat).Mul(seconds, big.NewRat(1000, 1))
	whole := new(big.Int).Quo(ms.Num(), ms.Denom())
	if new(big.Rat).SetInt(whole).Cmp(ms) < 0 {
		whole.Add(whole, big.NewInt(1))
	}
	return whole.Int64(), nil
}

// providerDecimal parses a nonnegative decimal directly from a JSON number.
// Bound both the mantissa and exponent before invoking arbitrary precision.
func providerDecimal(raw json.RawMessage) (*big.Rat, bool) {
	text := bytes.TrimSpace(raw)
	if len(text) == 0 || len(text) > 64 || (text[0] != '-' && (text[0] < '0' || text[0] > '9')) || !json.Valid(text) {
		return nil, false
	}
	if i := bytes.IndexAny(text, "eE"); i >= 0 {
		if e, err := strconv.Atoi(string(text[i+1:])); err != nil || e < -64 || e > 64 {
			return nil, false
		}
	}
	n, ok := new(big.Rat).SetString(string(text))
	return n, ok && n.Sign() >= 0
}

func nonNegativeCounter(raw json.RawMessage) (int64, bool, error) {
	if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return 0, false, nil
	}
	var n int64
	if json.Unmarshal(raw, &n) != nil || n < 0 || n > 1<<53 {
		return 0, false, fmt.Errorf("invalid provider usage counter")
	}
	return n, true, nil
}

// modalityCounters reads per-modality token splits from a native usage object
// and adds them to counters. Splits are subsets of input/output tokens; a
// split that is not reported stays unknown. Supported shapes:
//
//   - OpenAI input_tokens_details / input_token_details / prompt_tokens_details
//     {text_tokens, audio_tokens, image_tokens} and output_tokens_details /
//     output_token_details / completion_tokens_details {text_tokens,
//     audio_tokens, image_tokens}
//     (https://developers.openai.com/api/reference/resources/images/methods/generate,
//     .../audio/subresources/transcriptions/methods/create,
//     .../chat/subresources/completions/methods/create)
//   - Gemini promptTokensDetails / candidatesTokensDetails /
//     responseTokensDetails [{modality, tokenCount}] (ModalityTokenCount,
//     https://aistudio.google.com/api-reference/generate-content and
//     https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/rest/v1/GenerateContentResponse)
//
// A conflicting duplicate fails the observation; counters already present
// with the same value are accepted.
func modalityCounters(usage map[string]json.RawMessage, counters map[string]int64) error {
	set := func(name string, n int64) error {
		if prior, ok := counters[name]; ok && prior != n {
			return fmt.Errorf("conflicting modality usage")
		}
		counters[name] = n
		return nil
	}
	for parent, prefix := range map[string]string{"input_tokens_details": "input", "input_token_details": "input", "prompt_tokens_details": "input", "output_tokens_details": "output", "output_token_details": "output", "completion_tokens_details": "output"} {
		raw := usage[parent]
		if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			continue
		}
		var detail map[string]json.RawMessage
		if json.Unmarshal(raw, &detail) != nil {
			return fmt.Errorf("invalid usage details")
		}
		for _, modality := range []string{"text", "audio", "image"} {
			n, known, err := nonNegativeCounter(detail[modality+"_tokens"])
			if err != nil {
				return err
			}
			if !known {
				continue
			}
			name := prefix + "_" + modality + "_tokens"
			if name == CounterOutputImageTokens || name == CounterInputImageTokens || name == CounterInputTextTokens || name == CounterInputAudioTokens || name == CounterOutputTextTokens || name == CounterOutputAudioTokens {
				if err := set(name, n); err != nil {
					return err
				}
			}
		}
	}
	for parent, prefix := range map[string]string{"promptTokensDetails": "input", "candidatesTokensDetails": "output", "responseTokensDetails": "output"} {
		raw := usage[parent]
		if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			continue
		}
		var entries []struct {
			Modality   string          `json:"modality"`
			TokenCount json.RawMessage `json:"tokenCount"`
		}
		if json.Unmarshal(raw, &entries) != nil {
			return fmt.Errorf("invalid modality token details")
		}
		sums := map[string]int64{}
		var listed int64
		for _, entry := range entries {
			n, known, err := nonNegativeCounter(entry.TokenCount)
			if err != nil {
				return err
			}
			if !known {
				// proto3 omits a zero tokenCount; the entry still names the modality.
				n = 0
			}
			if listed > (1<<53)-n {
				return fmt.Errorf("modality token total exceeds provider counter limit")
			}
			listed += n
			modality := strings.ToLower(entry.Modality)
			name := prefix + "_" + modality + "_tokens"
			switch name {
			case CounterInputTextTokens, CounterInputAudioTokens, CounterInputImageTokens, CounterInputVideoTokens, CounterOutputTextTokens, CounterOutputAudioTokens, CounterOutputImageTokens:
				sums[name] += n
			}
		}
		// The details list names only the modalities that carried tokens (a
		// zero tokenCount is omitted; live Gemini Developer API, 2026-11-10: a
		// text-only prompt lists TEXT alone). When the listed counts add up to
		// the whole prompt or candidate count, every standard modality not
		// listed carried none, so it is a reported zero rather than unknown;
		// without that, a price that separates audio could never cost a
		// text-only request. A list that does not add up leaves the rest
		// unknown.
		parentCounters := []string{"promptTokenCount"}
		if prefix == "output" {
			parentCounters = []string{"candidatesTokenCount", "responseTokenCount"}
		}
		for _, counter := range parentCounters {
			whole, known, err := nonNegativeCounter(usage[counter])
			if err != nil || !known || whole != listed {
				continue
			}
			for _, modality := range []string{"text", "audio", "image", "video"} {
				name := prefix + "_" + modality + "_tokens"
				switch name {
				case CounterInputTextTokens, CounterInputAudioTokens, CounterInputImageTokens, CounterInputVideoTokens, CounterOutputTextTokens, CounterOutputAudioTokens, CounterOutputImageTokens:
					if _, present := sums[name]; !present {
						sums[name] = 0
					}
				}
			}
			break
		}
		for name, n := range sums {
			if err := set(name, n); err != nil {
				return err
			}
		}
	}
	return nil
}
