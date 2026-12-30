package usageledger

import "testing"

func TestPartialDeliveryIsNotWithheld(t *testing.T) {
	for _, decision := range []string{HookDeny, HookError} {
		t.Run(decision, func(t *testing.T) {
			partial := HookResult{ID: "policy/scan", Type: "redact", Phase: "response", Decision: decision,
				Rules: []HookRuleCount{{ID: "secret", Count: 1}, {ID: HookRulePartialDelivery, Count: 1}}}
			s := &HookSummary{}
			s.Add(partial)
			if s.ResponseWithheld == nil || *s.ResponseWithheld || s.Withheld() {
				t.Fatalf("partial delivery recorded as withheld: %+v", s)
			}
			if s.Decision != decision {
				t.Fatalf("decision = %q, want %q", s.Decision, decision)
			}
			if got := ExchangeFacts(Record{Hooks: s}).Delivery; got == "withheld" {
				t.Fatalf("delivery = %q", got)
			}
			// Records without an explicit disposition are read from Results.
			if (&HookSummary{Results: []HookResult{partial}}).Withheld() {
				t.Fatal("result with partial delivery read as withheld")
			}

			whole := partial
			whole.Rules = []HookRuleCount{{ID: "secret", Count: 1}}
			w := &HookSummary{}
			w.Add(whole)
			if !w.Withheld() || ExchangeFacts(Record{Hooks: w}).Delivery != "withheld" {
				t.Fatalf("refusal without the rule must be withheld: %+v", w)
			}

			s.Add(HookResult{ID: "policy/later", Type: "redact", Phase: "response", Decision: HookDeny})
			if !s.Withheld() {
				t.Fatal("a later ordinary response deny must set withheld")
			}
		})
	}
}
