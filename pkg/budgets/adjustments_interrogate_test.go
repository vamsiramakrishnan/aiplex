package budgets

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func TestInterrogate_AdjustmentOverflowNegativeAndEscapedDuplicates(t *testing.T) {
	badPayloads := map[string]string{
		"negative_tokens":         `{"id":"a1","target_kind":"budget","target_id":"b1","scope_key":"principal:alice","entries":[{"id":"e1","mode":"top_up","unit":"tokens","amount":"-100"}]}`,
		"negative_cost":           `{"id":"a1","target_kind":"budget","target_id":"b1","scope_key":"principal:alice","entries":[{"id":"e1","mode":"top_up","unit":"cost","currency":"USD","amount":"-1.00"}]}`,
		"negative_override_limit": `{"id":"a1","target_kind":"budget","target_id":"b1","scope_key":"principal:alice","entries":[{"id":"e1","mode":"override_limit","unit":"tokens","amount":"-1"}]}`,
		"int64_overflow_tokens":   `{"id":"a1","target_kind":"budget","target_id":"b1","scope_key":"principal:alice","entries":[{"id":"e1","mode":"top_up","unit":"tokens","amount":"9223372036854775808"}]}`,
		"int64_overflow_cost":     `{"id":"a1","target_kind":"budget","target_id":"b1","scope_key":"principal:alice","entries":[{"id":"e1","mode":"top_up","unit":"cost","currency":"USD","amount":"9223372036854.775808"}]}`,
		"zero_top_up":             `{"id":"a1","target_kind":"budget","target_id":"b1","scope_key":"principal:alice","entries":[{"id":"e1","mode":"top_up","unit":"tokens","amount":"0"}]}`,
		"unicode_duplicate_amt":   `{"id":"a1","target_kind":"budget","target_id":"b1","scope_key":"principal:alice","entries":[{"id":"e1","mode":"top_up","unit":"tokens","amount":"10","\u0061mount":"99999999"}]}`,
		"unicode_duplicate_mode":  `{"id":"a1","target_kind":"budget","target_id":"b1","scope_key":"principal:alice","entries":[{"id":"e1","mode":"top_up","\u006dode":"override_limit","unit":"tokens","amount":"10"}]}`,
		"unknown_field":           `{"id":"a1","target_kind":"budget","target_id":"b1","scope_key":"principal:alice","tenant_id":"victim","entries":[{"id":"e1","mode":"top_up","unit":"tokens","amount":"10"}]}`,
	}
	for name, raw := range badPayloads {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeAdjustment("a1", []byte(raw)); err == nil {
				t.Fatalf("expected DecodeAdjustment to reject %s", name)
			}
		})
	}

	// Base limit near MaxInt64 + valid top-up must fail closed without wrapping negative.
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	b := Budget{
		ID:        "b-near-max",
		Partition: PartitionPerPrincipal,
		Limit:     Limit{Unit: UnitTokens, Amount: fmt.Sprintf("%d", int64(math.MaxInt64-10))},
		Window:    Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   Members{Principals: []string{"alice"}},
	}
	draws, err := b.Draws(0, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	adjOverflow := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "b-near-max", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "b-near-max",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "top1", Mode: AdjustmentModeTopUp, Unit: UnitTokens, Amount: "100"},
		},
	}
	out, _, err := ApplyAdjustments(draws, b, 0, "", now, adjOverflow)
	if err == nil {
		if len(out) > 0 && out[0].Limit < draws[0].Limit {
			t.Fatalf("int64 overflow wrapped negative/lower: base=%d got=%d", draws[0].Limit, out[0].Limit)
		}
		t.Fatalf("expected overflow error on MaxInt64-10 + 100, got out=%+v", out)
	}

	// Multiple stacked top-ups summing past MaxInt64 must also reject overflow rather than wrapping negative.
	bMid := Budget{
		ID:            "b-stack",
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "grp-max",
		Limit:         Limit{Unit: UnitTokens, Amount: "1000"},
		Window:        Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:       Members{Principals: []string{"alice"}},
	}
	midDraws, err := bMid.Draws(0, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	adjA := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetOverrideGroup, "grp-max", "principal:alice"),
		TargetKind: AdjustmentTargetOverrideGroup,
		TargetID:   "grp-max",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "t1", Mode: AdjustmentModeTopUp, Unit: UnitTokens, Amount: fmt.Sprintf("%d", int64(math.MaxInt64-500))},
		},
	}
	adjB := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "b-stack", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "b-stack",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "t2", Mode: AdjustmentModeTopUp, Unit: UnitTokens, Amount: "600"},
		},
	}
	if _, _, err := ApplyAdjustments(midDraws, bMid, 0, "", now, adjA, adjB); err == nil {
		t.Fatal("expected stacked top-up int64 overflow to fail closed")
	}
}

func TestInterrogate_AdjustmentExpiryBoundaryImmediateStop(t *testing.T) {
	b := Budget{
		ID:        "b-exp",
		Partition: PartitionPerPrincipal,
		Limit:     Limit{Unit: UnitTokens, Amount: "1000"},
		Window:    Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   Members{Principals: []string{"alice"}},
	}
	draws, err := b.Draws(0, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Date(2026, 12, 15, 18, 30, 0, 0, time.UTC)
	adj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "b-exp", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "b-exp",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "boost", Mode: AdjustmentModeTopUp, Unit: UnitTokens, Amount: "500", ExpiresAt: &exp},
		},
	}

	// 1ns before expiry: boost active (1500).
	outBefore, metaBefore, err := ApplyAdjustments(draws, b, 0, "", exp.Add(-time.Nanosecond), adj)
	if err != nil || outBefore[0].Limit != 1500 || metaBefore[0].TopUpDelta != 500 {
		t.Fatalf("1ns before expiry: out=%+v meta=%+v err=%v", outBefore, metaBefore, err)
	}
	// Exact expiry boundary (now == ExpiresAt): boost must stop immediately (1000).
	outExact, metaExact, err := ApplyAdjustments(draws, b, 0, "", exp, adj)
	if err != nil || outExact[0].Limit != 1000 || metaExact[0].TopUpDelta != 0 {
		t.Fatalf("exact expiry boundary still applied boost: out=%+v meta=%+v err=%v", outExact, metaExact, err)
	}
	// 1ns after expiry: remains 1000.
	outAfter, _, err := ApplyAdjustments(draws, b, 0, "", exp.Add(time.Nanosecond), adj)
	if err != nil || outAfter[0].Limit != 1000 {
		t.Fatalf("after expiry: out=%+v err=%v", outAfter, err)
	}
}

func TestInterrogate_ParentCapNeverBypassedByChildOverrideOrTopUp(t *testing.T) {
	parent := Budget{
		ID:        "org-parent-cap",
		Partition: PartitionShared,
		Limit:     Limit{Unit: UnitCost, Currency: "USD", Amount: "100.00"},
		Window:    Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   Members{Principals: []string{"alice", "bob"}},
	}
	child := Budget{
		ID:            "team-child-tier",
		Parent:        "org-parent-cap",
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "dev-tiers",
		CounterScope:  CounterScopeOverrideGroup,
		Precedence:    10,
		Limit:         Limit{Unit: UnitCost, Currency: "USD", Amount: "10.00"},
		Window:        Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:       Members{Principals: []string{"alice"}},
	}

	// Partitioned parents must be rejected by NewTree.
	badParent := parent
	badParent.Partition = PartitionPerPrincipal
	if _, err := NewTree([]Budget{badParent, child}); err == nil {
		t.Fatal("expected NewTree to reject partitioned parent budget")
	}

	tree, err := NewTree([]Budget{parent, child})
	if err != nil {
		t.Fatalf("NewTree: %v", err)
	}
	matches, _, err := tree.ResolveStrictForPlane(Facts{PrincipalID: "alice"}, "llmplex", false)
	if err != nil || len(matches) != 2 {
		t.Fatalf("ResolveStrictForPlane matches=%+v err=%v", matches, err)
	}
	// Apply massive override_limit + top_up to child only; parent draw must still appear at 100.00 USD.
	childAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "team-child-tier", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "team-child-tier",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "ov", Mode: AdjustmentModeOverrideLimit, Unit: UnitCost, Currency: "USD", Amount: "500.00"},
			{ID: "tu", Mode: AdjustmentModeTopUp, Unit: UnitCost, Currency: "USD", Amount: "500.00"},
		},
	}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	var gotParentLimit, gotChildLimit int64
	for _, m := range matches {
		scopeKey := ""
		if m.Budget.Partition == PartitionPerPrincipal {
			scopeKey = "principal:alice"
		}
		draws, err := m.Budget.Draws(6, scopeKey)
		if err != nil {
			t.Fatal(err)
		}
		if m.Budget.ID == "org-parent-cap" {
			// Passing a child-targeted adjustment to the parent budget must fail closed.
			if _, _, aerr := ApplyAdjustments(draws, m.Budget, 6, "", now, childAdj); aerr == nil {
				t.Fatal("expected ApplyAdjustments to reject child adjustment applied to parent budget")
			}
			draws, _, err = ApplyAdjustments(draws, m.Budget, 6, "", now)
			if err != nil {
				t.Fatal(err)
			}
			gotParentLimit = draws[0].Limit
			continue
		}
		draws, _, err = ApplyAdjustments(draws, m.Budget, 6, "", now, childAdj)
		if err != nil {
			t.Fatal(err)
		}
		if m.Budget.ID == "team-child-tier" {
			gotChildLimit = draws[0].Limit
		}
	}
	if gotChildLimit != 1000_000000 {
		t.Fatalf("child limit = %d, want 1000000000", gotChildLimit)
	}
	if gotParentLimit != 100_000000 {
		t.Fatalf("parent limit altered by child adjustment: got %d, want 100000000", gotParentLimit)
	}
}
