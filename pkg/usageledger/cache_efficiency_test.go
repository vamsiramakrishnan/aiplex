package usageledger

import (
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestSummaryGroupCacheHitRatioAndUncachedInputTokens(t *testing.T) {
	now := time.Now().UTC()
	i64 := func(v int64) *int64 { return &v }
	makeRec := func(id, model string, u *Usage) Record {
		return Record{
			ID: id, TenantID: "t", StartedAt: now, FinishedAt: now,
			Plane: PlaneLLM, ResourceID: "s", ModelID: model, Source: SourceManaged,
			Requests: 1, Status: StatusOK, Usage: u, Cost: UnknownCost(),
		}
	}

	agg := NewAggregator(SummaryQuery{GroupBy: []string{"model_id"}})
	// Group "cached": both input_tokens and cache_read_tokens reported on every record.
	_ = agg.Add(makeRec("r1", "cached", &Usage{InputTokens: i64(100), CacheReadTokens: i64(0)}))
	_ = agg.Add(makeRec("r2", "cached", &Usage{InputTokens: i64(100), CacheReadTokens: i64(80)}))
	// Group "zero-hit": reported 0 cache reads on every record -> ratio 0.0, uncached 50.
	_ = agg.Add(makeRec("r3", "zero-hit", &Usage{InputTokens: i64(50), CacheReadTokens: i64(0)}))
	// Group "partial-unknown": one record omits cache_read_tokens -> MUST stay nil (unknown != 0).
	_ = agg.Add(makeRec("r4", "partial-unknown", &Usage{InputTokens: i64(100), CacheReadTokens: i64(50)}))
	_ = agg.Add(makeRec("r5", "partial-unknown", &Usage{InputTokens: i64(100), CacheReadTokens: nil}))
	// Group "zero-input": input_tokens = 0 -> MUST stay nil (no divide by zero).
	_ = agg.Add(makeRec("r6", "zero-input", &Usage{InputTokens: i64(0), CacheReadTokens: i64(0)}))

	res := agg.Result()
	byModel := map[string]SummaryGroup{}
	for _, g := range res.Groups {
		byModel[g.Key["model_id"]] = g
	}

	g := byModel["cached"]
	if g.CacheHitRatio == nil || math.Abs(*g.CacheHitRatio-0.4) > 1e-9 || g.UncachedInputTokens == nil || *g.UncachedInputTokens != 120 {
		t.Fatalf("cached group = ratio:%v uncached:%v, want 0.4 and 120", g.CacheHitRatio, g.UncachedInputTokens)
	}

	z := byModel["zero-hit"]
	if z.CacheHitRatio == nil || *z.CacheHitRatio != 0 || z.UncachedInputTokens == nil || *z.UncachedInputTokens != 50 {
		t.Fatalf("zero-hit group = ratio:%v uncached:%v, want 0 and 50", z.CacheHitRatio, z.UncachedInputTokens)
	}

	for _, name := range []string{"partial-unknown", "zero-input"} {
		u := byModel[name]
		if u.CacheHitRatio != nil || u.UncachedInputTokens != nil {
			t.Fatalf("%s must omit derived cache fields when unknown or zero input: %+v", name, u)
		}
		raw, _ := json.Marshal(u)
		var decoded map[string]any
		_ = json.Unmarshal(raw, &decoded)
		if _, ok := decoded["cache_hit_ratio"]; ok {
			t.Fatalf("%s marshaled cache_hit_ratio: %s", name, raw)
		}
		if _, ok := decoded["uncached_input_tokens"]; ok {
			t.Fatalf("%s marshaled uncached_input_tokens: %s", name, raw)
		}
	}
}
