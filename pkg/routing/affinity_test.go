package routing

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"strings"
	"testing"
)

func intPtr(v int) *int { return &v }

func TestBackendBridgeJSONAndValidation(t *testing.T) {
	b := Backend{
		SurfaceRef:  "openai-prod",
		NativeModel: "gpt-5",
		Bridge:      "anthropic-to-openai-chat",
		Weight:      intPtr(2),
		Priority:    1,
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatalf("marshal backend: %v", err)
	}
	if !strings.Contains(string(raw), `"bridge":"anthropic-to-openai-chat"`) {
		t.Fatalf("expected bridge in JSON, got %s", raw)
	}

	var decoded Backend
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal backend: %v", err)
	}
	if decoded.Bridge != b.Bridge {
		t.Fatalf("decoded bridge = %q, want %q", decoded.Bridge, b.Bridge)
	}

	plain, err := json.Marshal(Backend{SurfaceRef: "anthropic-prod", NativeModel: "claude-sonnet-4-6"})
	if err != nil {
		t.Fatalf("marshal plain backend: %v", err)
	}
	if strings.Contains(string(plain), "bridge") {
		t.Fatalf("expected omitempty on empty bridge, got %s", plain)
	}

	if err := ValidateBackends([]Backend{b}); err != nil {
		t.Fatalf("ValidateBackends valid bridge failed: %v", err)
	}

	for _, bad := range []string{" anthropic-to-openai-chat", "anthropic-to-openai-chat ", "bad bridge", "bad\tbridge", "bad\x00bridge"} {
		err := ValidateBackends([]Backend{{
			SurfaceRef:  "openai-prod",
			NativeModel: "gpt-5",
			Bridge:      bad,
		}})
		if err == nil {
			t.Fatalf("expected ValidateBackends to reject bridge %q", bad)
		}
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != "backends/0/bridge" {
			t.Fatalf("err = %v, want FieldError backends/0/bridge", err)
		}
	}
}

func TestAffinityValidationAndCompile(t *testing.T) {
	// Valid configurations.
	for _, tc := range []struct {
		name         string
		r            *Routing
		wantMode     string
		wantMaxBytes int
	}{
		{
			name:         "nil routing",
			r:            nil,
			wantMode:     "",
			wantMaxBytes: 0,
		},
		{
			name:         "nil affinity",
			r:            &Routing{Strategy: StrategyWeighted},
			wantMode:     "",
			wantMaxBytes: 0,
		},
		{
			name:         "empty affinity defaults",
			r:            &Routing{Affinity: &Affinity{}},
			wantMode:     AffinityPrefixHash,
			wantMaxBytes: DefaultAffinityPrefixBytes,
		},
		{
			name:         "explicit prefix_hash and custom bytes",
			r:            &Routing{Affinity: &Affinity{Mode: AffinityPrefixHash, MaxPrefixBytes: 2048}},
			wantMode:     AffinityPrefixHash,
			wantMaxBytes: 2048,
		},
		{
			name:         "max allowed prefix bytes",
			r:            &Routing{Affinity: &Affinity{Mode: AffinityPrefixHash, MaxPrefixBytes: MaxAffinityPrefixBytes}},
			wantMode:     AffinityPrefixHash,
			wantMaxBytes: MaxAffinityPrefixBytes,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.r.Validate(2); err != nil {
				t.Fatalf("Validate failed: %v", err)
			}
			eff := Compile(tc.r)
			if !reflect.DeepEqual(eff, tc.r.Effective()) {
				t.Fatalf("Compile() != Effective(): %+v vs %+v", eff, tc.r.Effective())
			}
			if eff.AffinityMode != tc.wantMode || eff.AffinityMaxPrefixBytes != tc.wantMaxBytes {
				t.Fatalf("got (%q, %d), want (%q, %d)", eff.AffinityMode, eff.AffinityMaxPrefixBytes, tc.wantMode, tc.wantMaxBytes)
			}
		})
	}

	// Invalid configurations.
	for _, tc := range []struct {
		name      string
		affinity  *Affinity
		wantField string
	}{
		{
			name:      "unknown mode",
			affinity:  &Affinity{Mode: "sticky"},
			wantField: "routing/affinity/mode",
		},
		{
			name:      "whitespace mode",
			affinity:  &Affinity{Mode: "prefix_hash "},
			wantField: "routing/affinity/mode",
		},
		{
			name:      "negative max_prefix_bytes",
			affinity:  &Affinity{Mode: AffinityPrefixHash, MaxPrefixBytes: -1},
			wantField: "routing/affinity/max_prefix_bytes",
		},
		{
			name:      "exceeds MaxAffinityPrefixBytes",
			affinity:  &Affinity{Mode: AffinityPrefixHash, MaxPrefixBytes: MaxAffinityPrefixBytes + 1},
			wantField: "routing/affinity/max_prefix_bytes",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := (&Routing{Affinity: tc.affinity}).Validate(2)
			if err == nil {
				t.Fatalf("expected validation error for %+v", tc.affinity)
			}
			var fe *FieldError
			if !errors.As(err, &fe) || fe.Field != tc.wantField {
				t.Fatalf("err = %v, want FieldError %q", err, tc.wantField)
			}
		})
	}
}

func TestPrefixHashDeterminismInvarianceAndBounds(t *testing.T) {
	if h := PrefixHash(nil, DefaultAffinityPrefixBytes); h != 0 {
		t.Fatalf("nil body hash = %d, want 0", h)
	}
	if h := PrefixHash([]byte("   \n\t "), DefaultAffinityPrefixBytes); h != 0 {
		t.Fatalf("whitespace body hash = %d, want 0", h)
	}

	bodyA := []byte(`{
		"model": "claude-sonnet-4-6",
		"stream": false,
		"system": "You are a concise compiler assistant.",
		"tools": [{"name": "read_file", "input_schema": {"type": "object"}}],
		"messages": [{"role": "user", "content": "Explain AST passes."}]
	}`)
	bodyB := []byte(`{"messages":[{"content":"Explain AST passes.","role":"user"}],"tools":[{"input_schema":{"type":"object"},"name":"read_file"}],"system":"You are a concise compiler assistant.","stream":true,"stream_options":{"include_usage":true},"model":"gpt-5","aicode":"team-alpha","entitlement":"pro"}`)

	ha := PrefixHash(bodyA, 4096)
	hb := PrefixHash(bodyB, 4096)
	if ha == 0 {
		t.Fatalf("expected non-zero hash for valid JSON body")
	}
	if ha != hb {
		t.Fatalf("expected canonical/metadata-invariant hash match: %x != %x", ha, hb)
	}
	if ha != PrefixHash(bodyA, 4096) {
		t.Fatalf("PrefixHash is not deterministic")
	}

	bodyDiff := []byte(`{"model":"claude-sonnet-4-6","system":"You are a different assistant.","messages":[{"role":"user","content":"Explain AST passes."}]}`)
	if hc := PrefixHash(bodyDiff, 4096); hc == ha {
		t.Fatalf("expected different system prompt to produce distinct hash %x", hc)
	}

	// Bounded prefix truncation test: divergence beyond maxBytes does not alter hash,
	// whereas divergence inside maxBytes changes hash.
	sharedPrefix := strings.Repeat("alpha-", 200) // 1200 bytes > 512 bytes
	msg1 := fmt.Sprintf(`{"system":"%s","messages":[{"role":"user","content":"tail-one"}]}`, sharedPrefix)
	msg2 := fmt.Sprintf(`{"system":"%s","messages":[{"role":"user","content":"tail-two"}]}`, sharedPrefix)
	hBound1 := PrefixHash([]byte(msg1), 512)
	hBound2 := PrefixHash([]byte(msg2), 512)
	if hBound1 == 0 || hBound1 != hBound2 {
		t.Fatalf("expected bounded prefix hash at 512B to ignore trailing delta (%x vs %x)", hBound1, hBound2)
	}
	hWide1 := PrefixHash([]byte(msg1), 4096)
	hWide2 := PrefixHash([]byte(msg2), 4096)
	if hWide1 == hWide2 {
		t.Fatalf("expected full prefix hash at 4096B to distinguish trailing delta (%x == %x)", hWide1, hWide2)
	}

	// Default and upper clamping on maxBytes.
	largePrefix := strings.Repeat("beta-", 20000) // 100,000 bytes > MaxAffinityPrefixBytes (65536)
	large1 := fmt.Sprintf(`{"system":"%s","tail":1}`, largePrefix)
	large2 := fmt.Sprintf(`{"system":"%s","tail":2}`, largePrefix)
	if PrefixHash([]byte(bodyA), 0) != ha {
		t.Fatalf("maxBytes <= 0 should default to DefaultAffinityPrefixBytes")
	}
	if PrefixHash([]byte(large1), MaxAffinityPrefixBytes+50000) != PrefixHash([]byte(large2), MaxAffinityPrefixBytes) {
		t.Fatalf("maxBytes > MaxAffinityPrefixBytes should clamp at %d", MaxAffinityPrefixBytes)
	}

	// Non-JSON raw prefix normalization.
	raw1 := PrefixHash([]byte("  hello\t\n  world   from   raw  "), 64)
	raw2 := PrefixHash([]byte("hello world from raw"), 64)
	if raw1 == 0 || raw1 != raw2 {
		t.Fatalf("raw whitespace normalization mismatch: %x vs %x", raw1, raw2)
	}
}

func TestOrderWithAffinityFallbackAndDeterminism(t *testing.T) {
	backends := []Backend{
		{SurfaceRef: "anthropic-a", NativeModel: "claude-a", Weight: intPtr(2), Priority: 2},
		{SurfaceRef: "openai-b", NativeModel: "gpt-b", Weight: intPtr(2), Priority: 1},
		{SurfaceRef: "fallback-low", NativeModel: "fallback-1", Weight: intPtr(0), Priority: 5},
		{SurfaceRef: "fallback-high", NativeModel: "fallback-2", Weight: intPtr(0), Priority: 0},
	}

	// Disabled affinity or zero hash delegates to Order.
	noAff := Compile(&Routing{Strategy: StrategyPriority})
	orderNoAff, exclNoAff := OrderWithAffinity(noAff, backends, nil, nil, 12345)
	wantOrder, wantExcl := Order(noAff, backends, nil, nil)
	if fmt.Sprint(orderNoAff) != fmt.Sprint(wantOrder) || fmt.Sprint(exclNoAff) != fmt.Sprint(wantExcl) {
		t.Fatalf("disabled affinity did not match Order(): got (%v, %v), want (%v, %v)", orderNoAff, exclNoAff, wantOrder, wantExcl)
	}

	aff := Compile(&Routing{Strategy: StrategyPriority, Affinity: &Affinity{Mode: AffinityPrefixHash}})
	orderZeroHash, _ := OrderWithAffinity(aff, backends, nil, nil, 0)
	if fmt.Sprint(orderZeroHash) != fmt.Sprint(wantOrder) {
		t.Fatalf("zero hash did not delegate to Order(): got %v, want %v", orderZeroHash, wantOrder)
	}

	// Deterministic HRW ranking with positive weights before weight-0 fallbacks ordered by priority.
	hash := PrefixHash([]byte(`{"system":"shared system prompt","messages":[{"role":"user","content":"hi"}]}`), aff.AffinityMaxPrefixBytes)
	order1, excl1 := OrderWithAffinity(aff, backends, nil, nil, hash)
	order2, _ := OrderWithAffinity(aff, backends, nil, nil, hash)
	if len(excl1) != 0 {
		t.Fatalf("unexpected excluded backends: %+v", excl1)
	}
	if fmt.Sprint(order1) != fmt.Sprint(order2) {
		t.Fatalf("OrderWithAffinity not deterministic: %v vs %v", order1, order2)
	}
	if len(order1) != 4 {
		t.Fatalf("len(order) = %d, want 4", len(order1))
	}
	if order1[0].Reason != ReasonAffinityPick {
		t.Fatalf("order[0].Reason = %q, want %q", order1[0].Reason, ReasonAffinityPick)
	}
	for i := 1; i < len(order1); i++ {
		if order1[i].Reason != ReasonAffinityFallback {
			t.Fatalf("order[%d].Reason = %q, want %q", i, order1[i].Reason, ReasonAffinityFallback)
		}
	}
	// Weight-0 fallbacks must trail after weighted backends and obey priority (3 before 2).
	if order1[2].Index != 3 || order1[3].Index != 2 {
		t.Fatalf("expected weight-0 fallbacks [3, 2] at tail, got [%d, %d] in %+v", order1[2].Index, order1[3].Index, order1)
	}
}

func TestOrderWithAffinityWeightedDistributionAndStability(t *testing.T) {
	backends := []Backend{
		{SurfaceRef: "heavy", NativeModel: "m1", Weight: intPtr(90)},
		{SurfaceRef: "light", NativeModel: "m2", Weight: intPtr(10)},
	}
	eff := Compile(&Routing{Strategy: StrategyWeighted, Affinity: &Affinity{Mode: AffinityPrefixHash}})

	heavyWins := 0
	lightWins := 0
	const totalSamples = 1000
	for i := 0; i < totalSamples; i++ {
		h := PrefixHash([]byte(fmt.Sprintf(`{"messages":[{"role":"user","content":"session-%d"}]}`, i)), eff.AffinityMaxPrefixBytes)
		ord, _ := OrderWithAffinity(eff, backends, nil, nil, h)
		if ord[0].Index == 0 {
			heavyWins++
		} else {
			lightWins++
		}
	}
	if heavyWins < 800 || lightWins == 0 {
		t.Fatalf("unexpected weighted HRW distribution over %d hashes: heavy=%d light=%d", totalSamples, heavyWins, lightWins)
	}

	// Minimal disruption (HRW stability) under backend removal & permutation.
	three := []Backend{
		{SurfaceRef: "b0", NativeModel: "m0", Weight: intPtr(1)},
		{SurfaceRef: "b1", NativeModel: "m1", Weight: intPtr(1)},
		{SurfaceRef: "b2", NativeModel: "m2", Weight: intPtr(1)},
	}
	twoWithoutB2 := []Backend{three[0], three[1]}
	reordered := []Backend{three[2], three[1], three[0]}

	for i := 0; i < 200; i++ {
		h := PrefixHash([]byte(fmt.Sprintf(`{"system":"session-%d"}`, i)), DefaultAffinityPrefixBytes)
		ord3, _ := OrderWithAffinity(eff, three, nil, nil, h)
		ordReordered, _ := OrderWithAffinity(eff, reordered, nil, nil, h)
		if three[ord3[0].Index].SurfaceRef != reordered[ordReordered[0].Index].SurfaceRef {
			t.Fatalf("reordering backends changed HRW winner for sample %d: %s vs %s", i, three[ord3[0].Index].SurfaceRef, reordered[ordReordered[0].Index].SurfaceRef)
		}

		// If b2 did not win among 3, removing b2 must keep the exact same winner among the remaining 2.
		if ord3[0].Index != 2 {
			ord2, _ := OrderWithAffinity(eff, twoWithoutB2, nil, nil, h)
			if three[ord3[0].Index].SurfaceRef != twoWithoutB2[ord2[0].Index].SurfaceRef {
				t.Fatalf("removing non-winning b2 changed HRW winner for sample %d: %s -> %s", i, three[ord3[0].Index].SurfaceRef, twoWithoutB2[ord2[0].Index].SurfaceRef)
			}
		}
	}
}

func TestOrderWithAffinityLowestCostRequirePriceExcludes(t *testing.T) {
	backends := []Backend{
		{SurfaceRef: "usd-a", NativeModel: "m1"},
		{SurfaceRef: "unknown-b", NativeModel: "m2"},
		{SurfaceRef: "eur-c", NativeModel: "m3"},
		{SurfaceRef: "usd-d", NativeModel: "m4"},
	}
	prices := []Price{
		{Known: true, Currency: "USD", Amount: big.NewRat(5, 1)},
		{Known: false},
		{Known: true, Currency: "EUR", Amount: big.NewRat(1, 1)},
		{Known: true, Currency: "USD", Amount: big.NewRat(2, 1)},
	}
	eff := Compile(&Routing{
		Strategy:   StrategyLowestCost,
		LowestCost: &LowestCost{RequirePrice: true},
		Affinity:   &Affinity{Mode: AffinityPrefixHash},
	})
	h := PrefixHash([]byte(`{"messages":[{"role":"user","content":"cacheable"}]}`), eff.AffinityMaxPrefixBytes)
	ord, excl := OrderWithAffinity(eff, backends, prices, nil, h)

	if len(ord) != 2 {
		t.Fatalf("expected 2 eligible USD backends, got %+v", ord)
	}
	for _, c := range ord {
		if c.Index != 0 && c.Index != 3 {
			t.Fatalf("unexpected index in order: %+v", ord)
		}
	}
	if len(excl) != 2 || excl[0] != (Choice{Index: 1, Reason: ReasonExcludedNoCost}) || excl[1] != (Choice{Index: 2, Reason: ReasonExcludedNoCost}) {
		t.Fatalf("unexpected excluded choices: %+v", excl)
	}
}
