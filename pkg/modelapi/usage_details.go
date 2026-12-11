package modelapi

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Batch and synchronous responses can carry several aliases of a counter.
// Merge only agreeing reports, regardless of field or map iteration order.
func readNativeUsage(parents ...map[string]json.RawMessage) (map[string]json.RawMessage, bool, error) {
	gemini := false
	usage := map[string]json.RawMessage{}
	for _, parent := range parents {
		for _, key := range []string{"usage", "usageMetadata"} {
			if raw := parent[key]; raw != nil {
				var current map[string]json.RawMessage
				if json.Unmarshal(raw, &current) != nil {
					return nil, false, fmt.Errorf("invalid provider usage object")
				}
				for field, value := range current {
					if prior, exists := usage[field]; exists && !bytes.Equal(prior, value) {
						return nil, false, fmt.Errorf("conflicting native usage objects")
					}
					usage[field] = value
				}
				if key == "usageMetadata" {
					gemini = true
				}
			}
		}
	}

	return usage, gemini, nil
}

func readTokenCounter(counters map[string]int64, meter string, raw json.RawMessage) error {
	n, known, err := nonNegativeCounter(raw)
	if err != nil || !known {
		return err
	}
	return mergeTokenCounter(counters, meter, n)
}

func mergeTokenCounter(counters map[string]int64, meter string, n int64) error {
	if prior, ok := counters[meter]; ok && prior != n {
		return fmt.Errorf("conflicting provider usage counters")
	}
	counters[meter] = n
	return nil
}

func readTokenDetails(usage map[string]json.RawMessage, counters map[string]int64, anthropic bool) error {
	for _, parent := range []string{"input_tokens_details", "prompt_tokens_details", "output_tokens_details", "completion_tokens_details"} {
		raw := usage[parent]
		if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			continue
		}
		var detail map[string]json.RawMessage
		if json.Unmarshal(raw, &detail) != nil {
			return fmt.Errorf("invalid provider usage detail")
		}
		if parent == "output_tokens_details" || parent == "completion_tokens_details" {
			for _, name := range []string{"reasoning_tokens", "thinking_tokens"} {
				if err := readTokenCounter(counters, "thought_tokens", detail[name]); err != nil {
					return err
				}
			}
			continue
		}
		if err := readTokenCounter(counters, "cached_tokens", detail["cached_tokens"]); err != nil {
			return err
		}
		if err := readTokenCounter(counters, "cache_write_tokens", detail["cache_write_tokens"]); err != nil {
			return err
		}
		if err := mergeCacheBuckets(counters, detail["cache_write_tokens_details"], map[string]string{"ttl_30m_tokens": "cache_write_30m_tokens", "ttl_12h_tokens": "cache_write_12h_tokens"}); err != nil {
			return err
		}
	}
	if anthropic {
		if err := mergeCacheBuckets(counters, usage["cache_creation"], map[string]string{"ephemeral_5m_input_tokens": "cache_write_5m_tokens", "ephemeral_1h_input_tokens": "cache_write_1h_tokens"}); err != nil {
			return err
		}
	}
	return reconcileCacheWriteBuckets(counters)
}

func mergeCacheBuckets(counters map[string]int64, raw json.RawMessage, names map[string]string) error {
	if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	buckets, err := cacheWriteBuckets(raw, names)
	if err != nil {
		return err
	}
	for meter, n := range buckets {
		if err := mergeTokenCounter(counters, meter, n); err != nil {
			return err
		}
	}
	return nil
}
