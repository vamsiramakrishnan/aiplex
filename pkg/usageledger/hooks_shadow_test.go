package usageledger

import "testing"

func TestShadowResultNeverCounts(t *testing.T) {
	// RunShadow never produces these shapes. The ledger must not trust that.
	shapes := map[string]HookResult{
		"deny": {ID: "policy/shadow", Type: "redact", Phase: "response", Decision: HookDeny, Shadow: true},
		"fail open error": {ID: "policy/shadow", Type: "http", Phase: "response", Decision: HookError,
			FailOpenUsed: true, Shadow: true},
		"error":                   {ID: "policy/shadow", Type: "http", Phase: "response", Decision: HookError, Shadow: true},
		"withheld provider error": {ID: "policy/shadow", Type: "redact", Phase: "response", Decision: HookSkipped, Rules: []HookRuleCount{{ID: "provider_error_withheld", Count: 1}}, Shadow: true},
	}
	for name, shadow := range shapes {
		t.Run(name, func(t *testing.T) {
			s := &HookSummary{}
			s.Add(shadow)
			assertUncounted(t, "Add", s)

			direct := &HookSummary{Results: []HookResult{shadow}}
			direct.Summarize()
			assertUncounted(t, "Summarize", direct)

			merged := &HookSummary{}
			merged.Merge(s)
			assertUncounted(t, "Merge", merged)

			s.Add(HookResult{ID: "policy/enforce", Type: "redact", Phase: "request", Decision: HookAllow})
			s.Summarize()
			if s.Decision != HookAllow || s.FailOpenUsed || s.Withheld() {
				t.Fatalf("after an enforcing allow: %+v", s)
			}
		})
	}
}

func assertUncounted(t *testing.T, via string, s *HookSummary) {
	t.Helper()
	r := Record{Hooks: s}
	if s.Decision != "" || s.FailOpenUsed || s.Withheld() || hookDecision(r) != HookDecisionNone {
		t.Fatalf("%s counted a shadow result: %+v", via, s)
	}
	if got := ExchangeFacts(r).Delivery; got == "withheld" {
		t.Fatalf("%s: delivery = %q", via, got)
	}
	if len(s.Results) != 1 || !s.Results[0].Shadow {
		t.Fatalf("%s lost the shadow result: %+v", via, s.Results)
	}
}

func TestShadowResultIsEvictedFirst(t *testing.T) {
	enforcing := HookResult{ID: "policy/enforce", Phase: "request", Decision: HookSkipped}
	shadow := HookResult{ID: "policy/shadow", Phase: "response", Decision: HookDeny, Shadow: true}

	full := &HookSummary{}
	for range MaxHookResults {
		full.Add(enforcing)
	}
	full.Add(shadow)
	if full.OmittedResults != 1 || len(full.Results) != MaxHookResults {
		t.Fatalf("shadow result not counted as omitted: %+v", full)
	}
	for _, r := range full.Results {
		if r.Shadow {
			t.Fatal("a shadow result evicted an enforcing one")
		}
	}

	s := &HookSummary{}
	s.Add(shadow)
	for range MaxHookResults {
		s.Add(enforcing)
	}
	if s.OmittedResults != 1 {
		t.Fatalf("omitted = %d, want 1", s.OmittedResults)
	}
	for _, r := range s.Results {
		if r.Shadow {
			t.Fatal("an enforcing result did not evict the shadow one")
		}
	}
}
