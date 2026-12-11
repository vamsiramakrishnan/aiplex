package pricecatalog

import (
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"
)

func TestDecodeContractDiscount(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	raw := []byte(`{
		"id": "ent-openai-20",
		"display_name": "Enterprise OpenAI 20%",
		"provider": "openai",
		"model_prefix": "gpt-4o",
		"effective_from": "2026-01-01T00:00:00Z",
		"effective_to": "2027-01-01T00:00:00Z",
		"discount_pct": "20.5",
		"priority": 10
	}`)
	d, err := DecodeContractDiscount("ent-openai-20", raw)
	if err != nil {
		t.Fatalf("DecodeContractDiscount failed: %v", err)
	}
	if d.ID != "ent-openai-20" || !d.EffectiveFrom.Equal(t0) || d.DiscountPct != "20.5" || d.Priority != 10 {
		t.Fatalf("unexpected decoded discount: %+v", d)
	}

	if _, err := DecodeContractDiscount("other-id", raw); err == nil {
		t.Fatal("expected ID mismatch to fail")
	}
	if _, err := DecodeContractDiscount("", raw); err == nil {
		t.Fatal("expected empty ID to fail")
	}
	unknown := []byte(`{"id":"d1","effective_from":"2026-01-01T00:00:00Z","discount_pct":"10","extra":true}`)
	if _, err := DecodeContractDiscount("d1", unknown); err == nil {
		t.Fatal("expected unknown JSON field to fail")
	}
	trailing := []byte(`{"id":"d1","effective_from":"2026-01-01T00:00:00Z","discount_pct":"10"} {}`)
	if _, err := DecodeContractDiscount("d1", trailing); err == nil {
		t.Fatal("expected trailing JSON data to fail")
	}
	badPct := []byte(`{"id":"d1","effective_from":"2026-01-01T00:00:00Z","discount_pct":"101"}`)
	if _, err := DecodeContractDiscount("d1", badPct); err == nil {
		t.Fatal("expected out-of-range discount_pct to fail validation on decode")
	}
}

func TestContractDiscountValidate(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)

	validCases := []ContractDiscount{
		{ID: "tenant-default", EffectiveFrom: from, DiscountPct: "0"},
		{ID: "zero-decimals", EffectiveFrom: from, DiscountPct: "0.000000"},
		{ID: "full-discount", EffectiveFrom: from, DiscountPct: "100"},
		{ID: "full-decimals", EffectiveFrom: from, DiscountPct: "100.000000"},
		{ID: "six-decimals", Provider: "OpenAI", SurfaceID: "surf-1", ModelPrefix: "gpt-4o", EffectiveFrom: from, EffectiveTo: &to, DiscountPct: "12.345678", Priority: -10000},
		{ID: "max-prio", DisplayName: "Top tier", EffectiveFrom: from, DiscountPct: "5", Priority: 10000},
	}
	for _, tc := range validCases {
		if err := tc.Validate(); err != nil {
			t.Errorf("Validate(%q) unexpected error: %v", tc.ID, err)
		}
	}

	equalTo := from
	beforeFrom := from.Add(-time.Second)
	zeroTime := time.Time{}

	invalidCases := map[string]ContractDiscount{
		"bad-id-empty":       {ID: "", EffectiveFrom: from, DiscountPct: "10"},
		"bad-id-punct":       {ID: "-bad", EffectiveFrom: from, DiscountPct: "10"},
		"bad-id-slash":       {ID: "a/b", EffectiveFrom: from, DiscountPct: "10"},
		"bad-id-len":         {ID: strings.Repeat("a", 65), EffectiveFrom: from, DiscountPct: "10"},
		"bad-display-ctrl":   {ID: "d1", DisplayName: "bad\nname", EffectiveFrom: from, DiscountPct: "10"},
		"bad-display-trim":   {ID: "d1", DisplayName: " lead", EffectiveFrom: from, DiscountPct: "10"},
		"bad-display-len":    {ID: "d1", DisplayName: strings.Repeat("x", 129), EffectiveFrom: from, DiscountPct: "10"},
		"bad-provider-wild":  {ID: "d1", Provider: "open*", EffectiveFrom: from, DiscountPct: "10"},
		"bad-provider-space": {ID: "d1", Provider: "open ai", EffectiveFrom: from, DiscountPct: "10"},
		"bad-provider-len":   {ID: "d1", Provider: strings.Repeat("p", 129), EffectiveFrom: from, DiscountPct: "10"},
		"bad-surface-wild":   {ID: "d1", SurfaceID: "surf?", EffectiveFrom: from, DiscountPct: "10"},
		"bad-prefix-star":    {ID: "d1", ModelPrefix: "gpt-*", EffectiveFrom: from, DiscountPct: "10"},
		"bad-prefix-q":       {ID: "d1", ModelPrefix: "gpt-?", EffectiveFrom: from, DiscountPct: "10"},
		"bad-prefix-regex":   {ID: "d1", ModelPrefix: "gpt-[4]", EffectiveFrom: from, DiscountPct: "10"},
		"bad-prefix-len":     {ID: "d1", ModelPrefix: strings.Repeat("m", 129), EffectiveFrom: from, DiscountPct: "10"},
		"zero-from":          {ID: "d1", EffectiveFrom: zeroTime, DiscountPct: "10"},
		"to-equal-from":      {ID: "d1", EffectiveFrom: from, EffectiveTo: &equalTo, DiscountPct: "10"},
		"to-before-from":     {ID: "d1", EffectiveFrom: from, EffectiveTo: &beforeFrom, DiscountPct: "10"},
		"to-zero":            {ID: "d1", EffectiveFrom: from, EffectiveTo: &zeroTime, DiscountPct: "10"},
		"pct-empty":          {ID: "d1", EffectiveFrom: from, DiscountPct: ""},
		"pct-negative":       {ID: "d1", EffectiveFrom: from, DiscountPct: "-1"},
		"pct-over-100":       {ID: "d1", EffectiveFrom: from, DiscountPct: "100.000001"},
		"pct-7-decimals":     {ID: "d1", EffectiveFrom: from, DiscountPct: "10.1234567"},
		"pct-leading-zero":   {ID: "d1", EffectiveFrom: from, DiscountPct: "010"},
		"pct-leading-dot":    {ID: "d1", EffectiveFrom: from, DiscountPct: ".5"},
		"pct-trailing-dot":   {ID: "d1", EffectiveFrom: from, DiscountPct: "10."},
		"pct-exp":            {ID: "d1", EffectiveFrom: from, DiscountPct: "1e1"},
		"pct-spaces":         {ID: "d1", EffectiveFrom: from, DiscountPct: " 10"},
		"prio-low":           {ID: "d1", EffectiveFrom: from, DiscountPct: "10", Priority: -10001},
		"prio-high":          {ID: "d1", EffectiveFrom: from, DiscountPct: "10", Priority: 10001},
	}
	for name, tc := range invalidCases {
		if err := tc.Validate(); err == nil {
			t.Errorf("Validate(%s) unexpectedly succeeded", name)
		}
	}
}

func TestResolveContractDiscount(t *testing.T) {
	t0 := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	t1 := t0.Add(24 * time.Hour)
	t2 := t1.Add(24 * time.Hour)

	t.Run("effective_half_open_boundaries", func(t *testing.T) {
		discounts := []ContractDiscount{
			{ID: "windowed", Provider: "openai", EffectiveFrom: t0, EffectiveTo: &t2, DiscountPct: "15"},
		}
		if got, err := ResolveContractDiscount(discounts, "openai", "s1", "gpt-4o", t0.Add(-time.Nanosecond)); err != nil || got != nil {
			t.Fatalf("before effective_from: got=%v err=%v", got, err)
		}
		if got, err := ResolveContractDiscount(discounts, "OpenAI", "s1", "gpt-4o", t0); err != nil || got == nil || got.ID != "windowed" {
			t.Fatalf("at effective_from (and case-insensitive provider): got=%v err=%v", got, err)
		}
		if got, err := ResolveContractDiscount(discounts, "openai", "s1", "gpt-4o", t2); err != nil || got != nil {
			t.Fatalf("at effective_to (half-open): got=%v err=%v", got, err)
		}
	})

	t.Run("specificity_and_priority_ranking", func(t *testing.T) {
		discounts := []ContractDiscount{
			{ID: "tenant-all", EffectiveFrom: t0, DiscountPct: "5"},
			{ID: "prefix-short", ModelPrefix: "gpt-", EffectiveFrom: t0, DiscountPct: "10"},
			{ID: "prefix-long", ModelPrefix: "gpt-4o", EffectiveFrom: t0, DiscountPct: "12"},
			{ID: "provider-only", Provider: "openai", EffectiveFrom: t0, DiscountPct: "15"},
			{ID: "provider-prefix", Provider: "openai", ModelPrefix: "gpt-4o", EffectiveFrom: t0, DiscountPct: "18"},
			{ID: "surface-only", SurfaceID: "surf-eu", EffectiveFrom: t0, DiscountPct: "25"},
			{ID: "low-prio-surface", SurfaceID: "surf-eu", EffectiveFrom: t0, DiscountPct: "90", Priority: -1},
			{ID: "high-prio-catchall", EffectiveFrom: t0, DiscountPct: "30", Priority: 50},
		}

		// High priority overrides everything when included.
		got, err := ResolveContractDiscount(discounts, "openai", "surf-eu", "gpt-4o-mini", t1)
		if err != nil || got == nil || got.ID != "high-prio-catchall" {
			t.Fatalf("priority winner mismatch: got=%v err=%v", got, err)
		}

		// Without high-prio catchall, Surface (+4) beats Provider+Prefix (+3).
		withoutHighPrio := discounts[:len(discounts)-1]
		got, err = ResolveContractDiscount(withoutHighPrio, "openai", "surf-eu", "gpt-4o-mini", t1)
		if err != nil || got == nil || got.ID != "surface-only" {
			t.Fatalf("surface specificity winner mismatch: got=%v err=%v", got, err)
		}

		// On a different surface, Provider+Prefix (+3) wins.
		got, err = ResolveContractDiscount(withoutHighPrio, "openai", "surf-us", "gpt-4o-mini", t1)
		if err != nil || got == nil || got.ID != "provider-prefix" {
			t.Fatalf("provider+prefix specificity winner mismatch: got=%v err=%v", got, err)
		}

		// Different provider + matching prefix: longer ModelPrefix wins (+1, len 6 > len 4).
		got, err = ResolveContractDiscount(withoutHighPrio, "azure-openai", "surf-us", "gpt-4o", t1)
		if err != nil || got == nil || got.ID != "prefix-long" {
			t.Fatalf("longest prefix winner mismatch: got=%v err=%v", got, err)
		}

		// Unmatched selectors fall back to tenant-wide catch-all.
		got, err = ResolveContractDiscount(withoutHighPrio, "anthropic", "surf-us", "claude-3-5-sonnet", t1)
		if err != nil || got == nil || got.ID != "tenant-all" {
			t.Fatalf("tenant catch-all winner mismatch: got=%v err=%v", got, err)
		}
	})

	t.Run("ties_and_fail_closed", func(t *testing.T) {
		ambiguous := []ContractDiscount{
			{ID: "d-a", Provider: "openai", ModelPrefix: "gpt-4", EffectiveFrom: t0, DiscountPct: "10"},
			{ID: "d-b", Provider: "openai", ModelPrefix: "gpt-5", EffectiveFrom: t0, DiscountPct: "99"}, // doesn't match
			{ID: "d-c", Provider: "openai", ModelPrefix: "gpt-4", EffectiveFrom: t0, DiscountPct: "20"},
		}
		if got, err := ResolveContractDiscount(ambiguous, "openai", "s1", "gpt-4o", t1); !errors.Is(err, ErrAmbiguousDiscount) || got != nil {
			t.Fatalf("expected ErrAmbiguousDiscount, got=(%v, %v)", got, err)
		}

		// Equal-rank tie with equal discount percentage ("15" == "15.00") succeeds deterministically.
		equalPct := []ContractDiscount{
			{ID: "z-same", Provider: "openai", EffectiveFrom: t0, EffectiveTo: &t2, DiscountPct: "15.00"},
			{ID: "a-same", Provider: "openai", EffectiveFrom: t0, EffectiveTo: &t2, DiscountPct: "15"},
		}
		got, err := ResolveContractDiscount(equalPct, "openai", "s1", "gpt-4o", t1)
		if err != nil || got == nil || got.ID != "a-same" {
			t.Fatalf("expected deterministic tie winner a-same, got=%v err=%v", got, err)
		}
		// Ensure returned pointer does not alias input slice.
		*got.EffectiveTo = t0
		if !equalPct[1].EffectiveTo.Equal(t2) {
			t.Fatal("mutating resolved EffectiveTo mutated caller slice")
		}

		// Invalid time or invalid discount entry fails closed.
		if _, err := ResolveContractDiscount(equalPct, "openai", "s1", "gpt-4o", time.Time{}); err == nil {
			t.Fatal("expected zero evaluation time to fail closed")
		}
		invalidEntry := []ContractDiscount{{ID: "bad id", EffectiveFrom: t0, DiscountPct: "10"}}
		if _, err := ResolveContractDiscount(invalidEntry, "openai", "s1", "gpt-4o", t1); err == nil {
			t.Fatal("expected invalid discount in list to fail closed")
		}
	})
}

func TestDiscountMultiplierAndApplyDiscountRat(t *testing.T) {
	cases := []struct {
		pct string
		num int64
		den int64
	}{
		{"0", 1, 1},
		{"0.000000", 1, 1},
		{"100", 0, 1},
		{"100.000000", 0, 1},
		{"20", 4, 5},
		{"12.5", 7, 8},
		{"33.333333", 66666667, 100000000},
		{"0.000001", 99999999, 100000000},
	}
	for _, tc := range cases {
		num, den, err := DiscountMultiplier(ContractDiscount{DiscountPct: tc.pct})
		if err != nil || num != tc.num || den != tc.den {
			t.Errorf("DiscountMultiplier(%q) = (%d, %d, %v), want (%d, %d, nil)", tc.pct, num, den, err, tc.num, tc.den)
		}
	}

	if _, _, err := DiscountMultiplier(ContractDiscount{DiscountPct: "100.1"}); err == nil {
		t.Fatal("expected invalid discount_pct to fail")
	}

	gross := big.NewRat(45, 2) // 22.5 minor units
	net, err := ApplyDiscountRat(gross, ContractDiscount{DiscountPct: "20"})
	if err != nil {
		t.Fatalf("ApplyDiscountRat failed: %v", err)
	}
	if net.Cmp(big.NewRat(18, 1)) != 0 {
		t.Fatalf("ApplyDiscountRat(45/2, 20%%) = %s, want 18", net.RatString())
	}
	if gross.Cmp(big.NewRat(45, 2)) != 0 {
		t.Fatal("ApplyDiscountRat mutated caller's gross *big.Rat")
	}
	if _, err := ApplyDiscountRat(nil, ContractDiscount{DiscountPct: "10"}); err == nil {
		t.Fatal("expected nil gross to fail")
	}
	if _, err := ApplyDiscountRat(big.NewRat(-1, 1), ContractDiscount{DiscountPct: "10"}); err == nil {
		t.Fatal("expected negative gross to fail")
	}
}
