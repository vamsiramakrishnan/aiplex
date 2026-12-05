package usageledger

import (
	"encoding/json"
	"strconv"
	"testing"
)

func TestHookSummaryRetainsLateDecisionsInOrder(t *testing.T) {
	var summary HookSummary
	for i := range MaxHookResults {
		summary.Add(HookResult{ID: strconv.Itoa(i), Phase: "request", Decision: HookAllow})
	}
	drop := HookResult{ID: "late-fail-open", Phase: "request", Decision: HookError, FailOpenUsed: true}
	summary.Add(drop)
	summary.Add(HookResult{ID: "late-deny", Phase: "response", Decision: HookDeny, PolicyRevision: 9})
	if summary.Decision != HookDeny || !summary.FailOpenUsed || summary.OmittedResults != 2 || !summary.Withheld() {
		t.Fatalf("missing aggregate evidence: %+v", summary)
	}
	if len(summary.Results) != MaxHookResults || summary.Results[MaxHookResults-2].ID != drop.ID || summary.Results[MaxHookResults-1].PolicyRevision != 9 {
		t.Fatalf("expected bounded details ending with late error and deny: %+v", summary.Results)
	}
	for i, result := range summary.Results[:MaxHookResults-2] {
		if result.ID != strconv.Itoa(i) {
			t.Fatalf("early results out of order at %d", i)
		}
	}
	var merged HookSummary
	// Include a separately-truncated summary. Details merge within a single cap.
	for range MaxHookResults {
		merged.Add(HookResult{Phase: "request", Decision: HookAllow})
	}
	merged.Merge(&summary)
	if merged.OmittedResults != MaxHookResults+2 || merged.Decision != HookDeny || !merged.FailOpenUsed || !merged.Withheld() {
		t.Fatalf("lost capture facts merging summaries: %+v", merged)
	}
}

func TestHookSummaryDeliveryForHistoricalAndRoutedEvidence(t *testing.T) {
	var old Record
	if err := json.Unmarshal([]byte(`{"hooks":{"decision":"deny","results":[{"phase":"response","decision":"deny"}]}}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Hooks.Results[0].PolicyRevision != 0 || old.Hooks.ResponseWithheld != nil || ExchangeFacts(old).Delivery != "withheld" {
		t.Fatal("lost historical direct evidence")
	}
	old.Attempts = []Attempt{{}, {}}
	if ExchangeFacts(old).Delivery != "unknown" {
		t.Fatal("assigned ambiguous historical evidence to the final attempt")
	}
	no := false
	old.Hooks.ResponseWithheld = &no
	if ExchangeFacts(old).Delivery != "unknown" {
		t.Fatal("credited earlier refusal as final delivery")
	}
	copied := old.Clone()
	*copied.Hooks.ResponseWithheld = true
	if old.Hooks.Withheld() || ExchangeFacts(copied).Delivery != "withheld" {
		t.Fatal("clone aliases original disposition")
	}
}
