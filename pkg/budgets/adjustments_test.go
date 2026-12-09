package budgets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestCounterScopeValidationDrawsAndTreeConsistency(t *testing.T) {
	bStd := Budget{
		ID:            "tier-standard",
		Limit:         Limit{Unit: UnitCost, Currency: "USD", Amount: "50.00"},
		Window:        Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "dev-monthly",
		CounterScope:  CounterScopeOverrideGroup,
		Precedence:    10,
		Members:       Members{Principals: []string{"alice", "bob"}},
	}
	if err := bStd.Validate(); err != nil {
		t.Fatalf("valid override_group counter_scope rejected: %v", err)
	}
	if bStd.EffectiveCounterScope() != CounterScopeOverrideGroup {
		t.Fatalf("EffectiveCounterScope = %q, want %q", bStd.EffectiveCounterScope(), CounterScopeOverrideGroup)
	}

	bDefault := bStd
	bDefault.CounterScope = ""
	if bDefault.EffectiveCounterScope() != CounterScopeBudget {
		t.Fatalf("empty CounterScope must normalize to %q, got %q", CounterScopeBudget, bDefault.EffectiveCounterScope())
	}

	bBudgetScope := bStd
	bBudgetScope.CounterScope = CounterScopeBudget
	if err := bBudgetScope.Validate(); err != nil || bBudgetScope.EffectiveCounterScope() != CounterScopeBudget {
		t.Fatalf("explicit budget counter_scope failed: %v", err)
	}

	// Invalid CounterScope values & preconditions
	for name, mutate := range map[string]func(*Budget){
		"unknown-scope": func(b *Budget) { b.CounterScope = "tenant" },
		"shared-partition": func(b *Budget) {
			b.Partition = PartitionShared
			b.OverrideGroup = ""
			b.Precedence = 0
		},
		"default-partition": func(b *Budget) {
			b.Partition = ""
			b.OverrideGroup = ""
			b.Precedence = 0
		},
		"empty-override-group": func(b *Budget) {
			b.OverrideGroup = ""
		},
	} {
		bad := bStd
		mutate(&bad)
		err := bad.Validate()
		var fe *FieldError
		if err == nil || !errors.As(err, &fe) || fe.Field == "" {
			t.Errorf("%s: expected FieldError, got %v", name, err)
		}
	}

	// Decode accepts counter_scope and refuses unknown fields.
	raw := []byte(`{"id":"tier-standard","limit":{"unit":"cost","currency":"USD","amount":"50.00"},"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},"partition":"per_principal","override_group":"dev-monthly","counter_scope":"override_group","precedence":10}`)
	decB, err := Decode("tier-standard", raw)
	if err != nil || decB.CounterScope != CounterScopeOverrideGroup {
		t.Fatalf("Decode counter_scope failed: %+v %v", decB, err)
	}

	// Draws() populates CounterID only when CounterScope == CounterScopeOverrideGroup.
	drawsOG, err := bStd.Draws(6, "principal:alice")
	if err != nil || len(drawsOG) != 1 || drawsOG[0].CounterID != "override-group:dev-monthly" {
		t.Fatalf("Draws with override_group counter_scope = %+v err=%v", drawsOG, err)
	}
	drawsBudget, err := bDefault.Draws(6, "principal:alice")
	if err != nil || len(drawsBudget) != 1 || drawsBudget[0].CounterID != "" {
		t.Fatalf("Draws with default counter_scope = %+v err=%v", drawsBudget, err)
	}
	// Unvalidated Draws() with CounterScopeOverrideGroup and missing OverrideGroup fails closed.
	unvalidated := bStd
	unvalidated.OverrideGroup = ""
	if _, err := unvalidated.Draws(6, "principal:alice"); err == nil {
		t.Fatal("expected Draws() with CounterScopeOverrideGroup and empty OverrideGroup to fail closed")
	}

	// NewTree accepts consistent tiers in the same override_group (e.g. $50/mo vs $200/mo).
	bPower := bStd
	bPower.ID = "tier-power"
	bPower.Limit.Amount = "200.00"
	bPower.Precedence = 50
	if _, err := NewTree([]Budget{bStd, bPower}); err != nil {
		t.Fatalf("NewTree rejected compatible override_group tiers: %v", err)
	}

	// NewTree accepts compatible multi-window budgets in the same override_group regardless of window declaration order.
	mw1 := Budget{
		ID: "mw-std", Partition: PartitionPerPrincipal, OverrideGroup: "mw-grp", CounterScope: CounterScopeOverrideGroup, Precedence: 10,
		Windows: []WindowSpec{
			{ID: "daily", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "10.00"}, Window: Window{Kind: WindowCalendar, Unit: "day", TimeZone: "UTC"}},
			{ID: "monthly", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "100.00"}, Window: Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"}},
		},
	}
	mw2 := Budget{
		ID: "mw-pwr", Partition: PartitionPerPrincipal, OverrideGroup: "mw-grp", CounterScope: CounterScopeOverrideGroup, Precedence: 20,
		Windows: []WindowSpec{
			{ID: "monthly", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "300.00"}, Window: Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"}},
			{ID: "daily", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "30.00"}, Window: Window{Kind: WindowCalendar, Unit: "day", TimeZone: "UTC"}},
		},
	}
	if _, err := NewTree([]Budget{mw1, mw2}); err != nil {
		t.Fatalf("NewTree rejected compatible multi-window override_group tiers: %v", err)
	}

	// NewTree fails closed on incompatible shapes among counter_scope == "override_group" members.
	badActor := bPower
	badActor.Partition = PartitionPerActor
	if _, err := NewTree([]Budget{bStd, badActor}); err == nil {
		t.Fatal("NewTree accepted mismatched EffectivePartition in override_group")
	}

	badTokens := bPower
	badTokens.Limit = Limit{Unit: UnitTokens, Amount: "1000"}
	if _, err := NewTree([]Budget{bStd, badTokens}); err == nil {
		t.Fatal("NewTree accepted mismatched EffectiveUnit in override_group")
	}

	badEUR := bPower
	badEUR.Limit.Currency = "EUR"
	if _, err := NewTree([]Budget{bStd, badEUR}); err == nil {
		t.Fatal("NewTree accepted mismatched EffectiveCurrency in override_group")
	}

	badWindow := bPower
	badWindow.Window = Window{Kind: WindowCalendar, Unit: "day", TimeZone: "UTC"}
	if _, err := NewTree([]Budget{bStd, badWindow}); err == nil {
		t.Fatal("NewTree accepted mismatched window period in override_group")
	}

	mwMismatchID := mw2
	mwMismatchID.Windows = []WindowSpec{
		{ID: "weekly", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "30.00"}, Window: Window{Kind: WindowCalendar, Unit: "day", TimeZone: "UTC"}},
		mw2.Windows[0],
	}
	if _, err := NewTree([]Budget{mw1, mwMismatchID}); err == nil {
		t.Fatal("NewTree accepted mismatched window IDs in override_group")
	}
}

func TestAdjustment4000UsersUniqueIDsAndDecodeValidation(t *testing.T) {
	seen := make(map[string]struct{}, 4000)
	maxTargetID := strings.Repeat("g", 64)
	for i := 0; i < 4000; i++ {
		scopeKey := fmt.Sprintf("principal:user-%04d", i)
		id := AdjustmentResourceID(AdjustmentTargetOverrideGroup, maxTargetID, scopeKey)
		if len(id) > 512 {
			t.Fatalf("resource id len %d exceeds 512: %q", len(id), id)
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate resource id %q at i=%d", id, i)
		}
		seen[id] = struct{}{}
	}

	longScope := "principal:" + strings.Repeat("u", 1014) // total 1024 bytes
	longID := AdjustmentResourceID(AdjustmentTargetOverrideGroup, maxTargetID, longScope)
	if len(longID) > 512 {
		t.Fatalf("long scope key produced resource id > 512 bytes: %d", len(longID))
	}

	now := time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC)
	exp := now.Add(24 * time.Hour)
	winStart := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	scopeKey := "principal:alice"
	validID := AdjustmentResourceID(AdjustmentTargetOverrideGroup, "dev-monthly", scopeKey)
	adj := Adjustment{
		ID:          validID,
		TargetKind:  AdjustmentTargetOverrideGroup,
		TargetID:    "dev-monthly",
		ScopeKey:    scopeKey,
		PrincipalID: "alice",
		Entries: []AdjustmentEntry{
			{
				ID:          "grant-1",
				Mode:        AdjustmentModeTopUp,
				Unit:        UnitCost,
				Currency:    "USD",
				Amount:      "25.00",
				WindowID:    "monthly",
				Model:       "gpt-4o",
				WindowStart: &winStart,
				ExpiresAt:   &exp,
				Reason:      "incident mitigation",
				GrantedBy:   "admin@example.com",
				CreatedAt:   now,
			},
		},
	}
	if err := adj.Validate(); err != nil {
		t.Fatalf("valid Adjustment rejected: %v", err)
	}

	raw, err := json.Marshal(adj)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeAdjustment(validID, raw)
	if err != nil || decoded.ID != validID || len(decoded.Entries) != 1 {
		t.Fatalf("DecodeAdjustment failed: %+v err=%v", decoded, err)
	}

	// DecodeAdjustment rejects unknown fields, trailing data, id mismatch, non-canonical id.
	if _, err := DecodeAdjustment(validID, []byte(`{"id":"`+validID+`","target_kind":"override_group","target_id":"dev-monthly","scope_key":"principal:alice","entries":[],"extra":1}`)); err == nil {
		t.Fatal("DecodeAdjustment accepted unknown field")
	}
	if _, err := DecodeAdjustment(validID, append(append([]byte(nil), raw...), []byte(" {}")...)); err == nil {
		t.Fatal("DecodeAdjustment accepted trailing data")
	}
	if _, err := DecodeAdjustment("wrong-id", raw); err == nil {
		t.Fatal("DecodeAdjustment accepted id mismatch")
	}
	nonCanonical := adj
	nonCanonical.ID = "custom-id"
	badRaw, _ := json.Marshal(nonCanonical)
	if _, err := DecodeAdjustment("custom-id", badRaw); err == nil {
		t.Fatal("DecodeAdjustment accepted non-canonical resource id")
	}

	// Validation negative matrix
	badCases := map[string]func(*Adjustment){
		"bad-id":          func(a *Adjustment) { a.ID = "override_group:dev-monthly/not-sha" },
		"bad-target-kind": func(a *Adjustment) { a.TargetKind = "tenant" },
		"bad-target-id":   func(a *Adjustment) { a.TargetID = "bad id!" },
		"bad-scope-prefix": func(a *Adjustment) {
			a.ScopeKey = "user:alice"
			a.ID = AdjustmentResourceID(a.TargetKind, a.TargetID, a.ScopeKey)
		},
		"empty-scope-subject": func(a *Adjustment) {
			a.ScopeKey = "principal:"
			a.ID = AdjustmentResourceID(a.TargetKind, a.TargetID, a.ScopeKey)
		},
		"scope-too-long": func(a *Adjustment) {
			a.ScopeKey = "principal:" + strings.Repeat("x", 1020)
			a.ID = AdjustmentResourceID(a.TargetKind, a.TargetID, a.ScopeKey)
		},
		"principal-too-long": func(a *Adjustment) { a.PrincipalID = strings.Repeat("p", 1025) },
		"too-many-entries": func(a *Adjustment) {
			a.Entries = make([]AdjustmentEntry, MaxAdjustmentEntries+1)
			for i := range a.Entries {
				a.Entries[i] = AdjustmentEntry{ID: fmt.Sprintf("e-%d", i), Mode: AdjustmentModeTopUp, Unit: UnitTokens, Amount: "10"}
			}
		},
		"dup-entry-id": func(a *Adjustment) {
			a.Entries = append(append([]AdjustmentEntry(nil), a.Entries...), a.Entries[0])
		},
		"bad-entry-id":       func(a *Adjustment) { a.Entries[0].ID = "bad id" },
		"bad-entry-mode":     func(a *Adjustment) { a.Entries[0].Mode = "multiply" },
		"bad-entry-unit":     func(a *Adjustment) { a.Entries[0].Unit = "bytes" },
		"bad-entry-currency": func(a *Adjustment) { a.Entries[0].Currency = "usd" },
		"bad-entry-amount":   func(a *Adjustment) { a.Entries[0].Amount = "-5.00" },
		"tokens-decimal": func(a *Adjustment) {
			a.Entries[0].Unit = UnitTokens
			a.Entries[0].Currency = ""
			a.Entries[0].Amount = "1.5"
		},
		"bad-entry-window-id": func(a *Adjustment) { a.Entries[0].WindowID = "bad window" },
		"bad-entry-model":     func(a *Adjustment) { a.Entries[0].Model = strings.Repeat("m", 257) },
		"zero-window-start": func(a *Adjustment) {
			z := time.Time{}
			a.Entries[0].WindowStart = &z
		},
		"zero-expires-at": func(a *Adjustment) {
			z := time.Time{}
			a.Entries[0].ExpiresAt = &z
		},
		"long-reason":     func(a *Adjustment) { a.Entries[0].Reason = strings.Repeat("r", 257) },
		"long-granted-by": func(a *Adjustment) { a.Entries[0].GrantedBy = strings.Repeat("g", 257) },
	}
	for name, mutate := range badCases {
		cp := adj
		cp.Entries = append([]AdjustmentEntry(nil), adj.Entries...)
		mutate(&cp)
		err := cp.Validate()
		var fe *FieldError
		if err == nil || !errors.As(err, &fe) || fe.Field == "" {
			t.Errorf("%s: expected FieldError, got %v", name, err)
		}
	}
}

func TestApplyAdjustmentsLayeringAndSpecificity(t *testing.T) {
	now := time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC)
	b := Budget{
		ID:            "tier-std",
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "dev-group",
		CounterScope:  CounterScopeOverrideGroup,
		Windows: []WindowSpec{
			{ID: "daily", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "10.00"}, Window: Window{Kind: WindowCalendar, Unit: "day", TimeZone: "UTC"}},
			{ID: "monthly", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "50.00"}, Window: Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"}},
		},
		Members: Members{Principals: []string{"alice"}},
	}
	draws, err := b.Draws(6, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}

	groupAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetOverrideGroup, "dev-group", "principal:alice"),
		TargetKind: AdjustmentTargetOverrideGroup,
		TargetID:   "dev-group",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			// score 0: generic override -> $80
			{ID: "og-generic", Mode: AdjustmentModeOverrideLimit, Unit: UnitCost, Currency: "USD", Amount: "80.00"},
			// score 1: monthly window override -> $120
			{ID: "og-monthly", Mode: AdjustmentModeOverrideLimit, Unit: UnitCost, Currency: "USD", Amount: "120.00", WindowID: "monthly"},
			// score 2: model gpt-4o override -> $200
			{ID: "og-gpt4o", Mode: AdjustmentModeOverrideLimit, Unit: UnitCost, Currency: "USD", Amount: "200.00", Model: "gpt-4o"},
			// top-up on override_group -> +$10 on all windows
			{ID: "og-topup", Mode: AdjustmentModeTopUp, Unit: UnitCost, Currency: "USD", Amount: "10.00"},
		},
	}
	budgetAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "tier-std", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "tier-std",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			// score 3: monthly + gpt-4o -> $300
			{ID: "b-monthly-gpt4o", Mode: AdjustmentModeOverrideLimit, Unit: UnitCost, Currency: "USD", Amount: "300.00", WindowID: "monthly", Model: "gpt-4o"},
			// top-up on budget -> +$25 on monthly only
			{ID: "b-topup-monthly", Mode: AdjustmentModeTopUp, Unit: UnitCost, Currency: "USD", Amount: "25.00", WindowID: "monthly"},
		},
	}

	// Case 1: model = "gpt-4o"
	out, meta, err := ApplyAdjustments(draws, b, 6, "gpt-4o", now, groupAdj, budgetAdj)
	if err != nil {
		t.Fatalf("ApplyAdjustments(gpt-4o) failed: %v", err)
	}
	// daily: score 2 ($200) + $10 = $210
	if out[0].Limit != 210_000_000 || meta[0].BaseLimit != 10_000_000 || !meta[0].Overridden || meta[0].TopUpDelta != 10_000_000 {
		t.Fatalf("daily gpt-4o mismatch: draw=%+v meta=%+v", out[0], meta[0])
	}
	// monthly: score 3 ($300) + $10 + $25 = $335
	if out[1].Limit != 335_000_000 || meta[1].BaseLimit != 50_000_000 || !meta[1].Overridden || meta[1].TopUpDelta != 35_000_000 {
		t.Fatalf("monthly gpt-4o mismatch: draw=%+v meta=%+v", out[1], meta[1])
	}
	// Verify original draws slice untouched and structural identity preserved.
	if draws[0].Limit != 10_000_000 || draws[1].Limit != 50_000_000 {
		t.Fatal("ApplyAdjustments mutated input draws slice")
	}
	for i := range draws {
		if out[i].ID != draws[i].ID || out[i].CounterID != draws[i].CounterID || out[i].ScopeKey != draws[i].ScopeKey || out[i].WindowID != draws[i].WindowID || quotaplex.DrawShape(out[i]) != quotaplex.DrawShape(draws[i]) {
			t.Fatalf("counter identity changed at %d: before=%+v after=%+v", i, draws[i], out[i])
		}
	}

	// Case 2: model = "claude-3" (no model entries match)
	outC, metaC, err := ApplyAdjustments(draws, b, 6, "claude-3", now, groupAdj, budgetAdj)
	if err != nil {
		t.Fatalf("ApplyAdjustments(claude-3) failed: %v", err)
	}
	// daily: score 0 ($80) + $10 = $90
	// monthly: score 1 ($120) + $10 + $25 = $155
	if outC[0].Limit != 90_000_000 || outC[1].Limit != 155_000_000 || len(metaC[1].EntryIDs) != 3 {
		t.Fatalf("claude-3 mismatch: out=%+v meta=%+v", outC, metaC)
	}

	// Case 3: model = "" (non-model call; model-scoped entries must not match)
	outEmpty, _, err := ApplyAdjustments(draws, b, 6, "", now, groupAdj, budgetAdj)
	if err != nil {
		t.Fatal(err)
	}
	if outEmpty[0].Limit != 90_000_000 || outEmpty[1].Limit != 155_000_000 {
		t.Fatalf("empty model mismatch: %+v", outEmpty)
	}

	// Case 4: nil adjustments in variadic list are cleanly skipped
	outBase, metaBase, err := ApplyAdjustments(draws, b, 6, "gpt-4o", now, nil, nil)
	if err != nil || outBase[0].Limit != 10_000_000 || outBase[1].Limit != 50_000_000 || metaBase[0].Overridden || metaBase[0].TopUpDelta != 0 {
		t.Fatalf("nil adjustments failed: out=%+v meta=%+v err=%v", outBase, metaBase, err)
	}
}

func TestApplyAdjustmentsExpiryAndWindowStartPinning(t *testing.T) {
	b := Budget{
		ID:        "b-monthly",
		Partition: PartitionPerPrincipal,
		Limit:     Limit{Unit: UnitTokens, Amount: "100"},
		Window:    Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   Members{Principals: []string{"alice"}},
	}
	draws, err := b.Draws(0, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}

	marchStart := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	// Also test non-UTC representation of the exact same instant (2026-03-01T11:00:00+11:00 == 2026-03-01T00:00:00Z).
	locPlus11 := time.FixedZone("UTC+11", 11*3600)
	marchStartPlus11 := time.Date(2026, 3, 1, 11, 0, 0, 0, locPlus11)
	expAt := time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC)

	adj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "b-monthly", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "b-monthly",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "pin-march", Mode: AdjustmentModeTopUp, Unit: UnitTokens, Amount: "50", WindowStart: &marchStartPlus11, ExpiresAt: &expAt},
		},
	}

	// Before expiry inside March window: active -> 150
	out, _, err := ApplyAdjustments(draws, b, 0, "", expAt.Add(-time.Nanosecond), adj)
	if err != nil || out[0].Limit != 150 {
		t.Fatalf("before expiry: out=%+v err=%v", out, err)
	}
	// Exactly at ExpiresAt: expired -> 100
	out, _, err = ApplyAdjustments(draws, b, 0, "", expAt, adj)
	if err != nil || out[0].Limit != 100 {
		t.Fatalf("at exact expiry: out=%+v err=%v", out, err)
	}

	// Without expiry, WindowStart stops applying in April!
	adjNoExp := *adj
	adjNoExp.Entries = []AdjustmentEntry{
		{ID: "pin-march-only", Mode: AdjustmentModeTopUp, Unit: UnitTokens, Amount: "50", WindowStart: &marchStart},
	}
	aprilNow := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	outApr, _, err := ApplyAdjustments(draws, b, 0, "", aprilNow, &adjNoExp)
	if err != nil || outApr[0].Limit != 100 {
		t.Fatalf("WindowStart from March must not apply in April: out=%+v err=%v", outApr, err)
	}
	outMar, _, err := ApplyAdjustments(draws, b, 0, "", marchStart.Add(time.Hour), &adjNoExp)
	if err != nil || outMar[0].Limit != 150 {
		t.Fatalf("WindowStart must apply in March: out=%+v err=%v", outMar, err)
	}

	// Zero-cap override_limit ("0") suspends allowance; WindowStart on multi-window targets only matching window.
	mw := Budget{
		ID:        "mw-pin",
		Partition: PartitionPerPrincipal,
		Windows: []WindowSpec{
			{ID: "daily", Limit: Limit{Unit: UnitTokens, Amount: "100"}, Window: Window{Kind: WindowCalendar, Unit: "day", TimeZone: "UTC"}},
			{ID: "monthly", Limit: Limit{Unit: UnitTokens, Amount: "1000"}, Window: Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"}},
		},
		Members: Members{Principals: []string{"alice"}},
	}
	mwDraws, err := mw.Draws(0, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	dayStart := time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)
	mwAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "mw-pin", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "mw-pin",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "zero-day", Mode: AdjustmentModeOverrideLimit, Unit: UnitTokens, Amount: "0", WindowStart: &dayStart},
		},
	}
	mwOut, mwMeta, err := ApplyAdjustments(mwDraws, mw, 0, "", dayStart.Add(time.Hour), mwAdj)
	if err != nil || mwOut[0].Limit != 0 || !mwMeta[0].Overridden || mwOut[1].Limit != 1000 || mwMeta[1].Overridden {
		t.Fatalf("multi-window WindowStart/zero-cap mismatch: out=%+v meta=%+v err=%v", mwOut, mwMeta, err)
	}
}

func TestApplyAdjustmentsFailClosedCases(t *testing.T) {
	now := time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC)
	bCost := Budget{
		ID:            "cost-b",
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "grp",
		Limit:         Limit{Unit: UnitCost, Currency: "USD", Amount: "50.00"},
		Window:        Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:       Members{Principals: []string{"alice"}},
	}
	draws, err := bCost.Draws(6, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Per-budget override_limit supersedes override_group override_limit cleanly at equal model/window specificity
	ogAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetOverrideGroup, "grp", "principal:alice"),
		TargetKind: AdjustmentTargetOverrideGroup,
		TargetID:   "grp",
		ScopeKey:   "principal:alice",
		Entries:    []AdjustmentEntry{{ID: "o1", Mode: AdjustmentModeOverrideLimit, Unit: UnitCost, Currency: "USD", Amount: "100.00", Model: "gpt-4o"}},
	}
	bAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "cost-b", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "cost-b",
		ScopeKey:   "principal:alice",
		Entries:    []AdjustmentEntry{{ID: "o2", Mode: AdjustmentModeOverrideLimit, Unit: UnitCost, Currency: "USD", Amount: "200.00", Model: "gpt-4o"}},
	}
	if gotDraws, gotMeta, err := ApplyAdjustments(draws, bCost, 6, "gpt-4o", now, ogAdj, bAdj); err != nil || gotDraws[0].Limit != 200_000_000 || len(gotMeta[0].EntryIDs) != 1 || gotMeta[0].EntryIDs[0] != "o2" {
		t.Fatalf("expected per-budget override_limit (200.00 / o2) to win over override_group, got draws=%+v meta=%+v err=%v", gotDraws, gotMeta, err)
	}
	// Tie within same adjustment
	sameAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "cost-b", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "cost-b",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "o1", Mode: AdjustmentModeOverrideLimit, Unit: UnitCost, Currency: "USD", Amount: "100.00"},
			{ID: "o2", Mode: AdjustmentModeOverrideLimit, Unit: UnitCost, Currency: "USD", Amount: "200.00"},
		},
	}
	if _, _, err := ApplyAdjustments(draws, bCost, 6, "", now, sameAdj); err == nil || !strings.Contains(err.Error(), "ambiguous override_limit adjustment") {
		t.Fatalf("expected ambiguous override_limit error within adjustment, got %v", err)
	}

	// 2. Checked int64 overflow on top_up
	bTok := Budget{
		ID:        "tok-b",
		Partition: PartitionPerPrincipal,
		Limit:     Limit{Unit: UnitTokens, Amount: fmt.Sprintf("%d", math.MaxInt64-10)},
		Window:    Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:   Members{Principals: []string{"alice"}},
	}
	tokDraws, err := bTok.Draws(0, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	overflowAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "tok-b", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "tok-b",
		ScopeKey:   "principal:alice",
		Entries:    []AdjustmentEntry{{ID: "t1", Mode: AdjustmentModeTopUp, Unit: UnitTokens, Amount: "11"}},
	}
	if _, _, err := ApplyAdjustments(tokDraws, bTok, 0, "", now, overflowAdj); !errors.Is(err, quotaplex.ErrQuantityOverflow) {
		t.Fatalf("expected ErrQuantityOverflow on top_up overflow, got %v", err)
	}

	// 3. Unit / Currency / Scale mismatches fail closed when non-expired; expired ones do not block
	for name, entry := range map[string]AdjustmentEntry{
		"unit-mismatch":     {ID: "bad-u", Mode: AdjustmentModeTopUp, Unit: UnitTokens, Amount: "10"},
		"currency-mismatch": {ID: "bad-c", Mode: AdjustmentModeTopUp, Unit: UnitCost, Currency: "EUR", Amount: "10.00"},
		"scale-too-fine":    {ID: "bad-s", Mode: AdjustmentModeTopUp, Unit: UnitCost, Currency: "USD", Amount: "1.0000001"},
	} {
		badAdj := &Adjustment{
			ID:         AdjustmentResourceID(AdjustmentTargetBudget, "cost-b", "principal:alice"),
			TargetKind: AdjustmentTargetBudget,
			TargetID:   "cost-b",
			ScopeKey:   "principal:alice",
			Entries:    []AdjustmentEntry{entry},
		}
		if _, _, err := ApplyAdjustments(draws, bCost, 6, "", now, badAdj); err == nil {
			t.Errorf("%s: expected fail-closed error, got nil", name)
		}
		// Expired entry does not block
		past := now.Add(-time.Minute)
		entry.ExpiresAt = &past
		badAdj.Entries = []AdjustmentEntry{entry}
		if _, _, err := ApplyAdjustments(draws, bCost, 6, "", now, badAdj); err != nil {
			t.Errorf("%s (expired): unexpected error: %v", name, err)
		}
	}

	// 4. Target / ScopeKey / Scale / Duplicate / Shared budget / Zero clock fail closed
	wrongTarget := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "other-b", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "other-b",
		ScopeKey:   "principal:alice",
	}
	if _, _, err := ApplyAdjustments(draws, bCost, 6, "", now, wrongTarget); err == nil {
		t.Fatal("wrong TargetID accepted")
	}
	wrongScope := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "cost-b", "principal:bob"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "cost-b",
		ScopeKey:   "principal:bob",
	}
	if _, _, err := ApplyAdjustments(draws, bCost, 6, "", now, wrongScope); err == nil {
		t.Fatal("wrong ScopeKey accepted")
	}
	if _, _, err := ApplyAdjustments(draws, bCost, 2, "", now, nil); err == nil {
		t.Fatal("mismatched scale accepted")
	}
	if _, _, err := ApplyAdjustments(draws, bCost, 6, "", now, ogAdj, ogAdj); err == nil {
		t.Fatal("duplicate adjustment accepted")
	}
	if _, _, err := ApplyAdjustments(draws, bCost, 6, "", time.Time{}, nil); err == nil {
		t.Fatal("zero time accepted")
	}
	sharedB := Budget{
		ID:      "shared-b",
		Limit:   Limit{Unit: UnitCost, Currency: "USD", Amount: "50.00"},
		Window:  Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members: Members{AccessPoints: []string{"ap-1"}},
	}
	sharedDraws, _ := sharedB.Draws(6, "")
	sharedAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "shared-b", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "shared-b",
		ScopeKey:   "principal:alice",
	}
	if _, _, err := ApplyAdjustments(sharedDraws, sharedB, 6, "", now, sharedAdj); err == nil {
		t.Fatal("partitioned adjustment on shared budget accepted")
	}
}

func TestAdjustmentsCounterPreservationWithQuotaplexEngine(t *testing.T) {
	base := time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC)
	var clockNow atomic.Int64
	clockNow.Store(base.UnixNano())
	clock := func() time.Time { return time.Unix(0, clockNow.Load()).UTC() }

	policy := quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "pol", Revision: 1, EffectiveAt: base.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests": {ID: "requests", Unit: "requests"},
			"tokens":   {ID: "tokens", Unit: "tokens", Billable: true},
			"usd":      {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
		},
		PriceBooks: []quotaplex.PriceBook{{
			ID:       "pb",
			Revision: 1,
			Prices:   []quotaplex.UnitPrice{{MeterID: "tokens", MoneyMeterID: "usd", Numerator: 1, Denominator: 1}},
		}},
		Accounts:    []quotaplex.Account{{ID: "acc", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "c", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 100}},
	}
	compiled, err := quotaplex.Compile(policy)
	if err != nil {
		t.Fatal(err)
	}
	engine, err := quotaplex.NewEngine(compiled, quotaplex.NewMemoryStore(), clock)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Activate(context.Background(), ""); err != nil {
		t.Fatal(err)
	}

	bStd := Budget{
		ID:            "tier-standard",
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "dev-monthly",
		CounterScope:  CounterScopeOverrideGroup,
		Precedence:    10,
		Limit:         Limit{Unit: UnitCost, Currency: "USD", Amount: "50.00"},
		Window:        Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Members:       Members{Principals: []string{"alice", "bob"}},
	}
	bPower := bStd
	bPower.ID = "tier-power"
	bPower.Limit.Amount = "150.00"
	bPower.Precedence = 50
	if _, err := NewTree([]Budget{bStd, bPower}); err != nil {
		t.Fatal(err)
	}

	makeDemand := func(attempt, principal string, tokens int64, draws []quotaplex.BudgetDraw) quotaplex.Demand {
		ref := contracts.SnapshotRef{ID: "m", Version: "1"}
		return quotaplex.Demand{
			Version: quotaplex.Version,
			Context: contracts.RequestContext{
				Version: contracts.Version, TenantID: "tenant", RequestID: attempt,
				PrincipalID: principal, MembershipSnapshotRef: &ref, ResourceID: "gpt-4o",
			},
			Principal: quotaplex.Subject{
				ID: principal, Kind: "human",
				Membership: quotaplex.Membership{
					Ref: ref, TenantID: "tenant", SubjectID: principal,
					IssuedAt: base.Add(-time.Hour), ExpiresAt: base.Add(48 * time.Hour),
				},
			},
			LogicalOperationID: attempt, AttemptID: attempt, PayloadDigest: strings.Repeat("a", 64),
			Target: quotaplex.Target{
				ConfigurationDigest: strings.Repeat("c", 64), Plane: "llmplex", Provider: "openai", ResourceID: "gpt-4o", Operation: "generate",
			},
			Bounds:  quotaplex.Vector{"requests": 1, "tokens": tokens},
			Budgets: draws,
		}
	}
	admitAndSettle := func(attempt, principal string, tokens int64, draws []quotaplex.BudgetDraw) quotaplex.Decision {
		d := makeDemand(attempt, principal, tokens, draws)
		dec, err := engine.Admit(context.Background(), d)
		if err != nil {
			t.Fatal(err)
		}
		if !dec.Allowed {
			return dec
		}
		claim, err := engine.ClaimDispatch(context.Background(), "tenant", attempt)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := engine.Settle(context.Background(), quotaplex.Settlement{
			TenantID: "tenant", AttemptID: attempt, EventID: "ev-" + attempt,
			Claim: claim, Usage: quotaplex.Vector{"requests": 1, "tokens": tokens},
		}); err != nil {
			t.Fatal(err)
		}
		return dec
	}

	// Alice spends $40 on tier-standard.
	aliceStdDraws, err := bStd.Draws(6, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	if dec := admitAndSettle("a-1", "alice", 40_000_000, aliceStdDraws); !dec.Allowed {
		t.Fatalf("alice std spend failed: %+v", dec)
	}

	// Alice upgrades to tier-power ($150) AND receives override_limit $200 + top_up $50 ($250 effective).
	alicePwrBase, err := bPower.Draws(6, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	exp := base.Add(2 * time.Hour)
	aliceOGAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetOverrideGroup, "dev-monthly", "principal:alice"),
		TargetKind: AdjustmentTargetOverrideGroup,
		TargetID:   "dev-monthly",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "ov-1", Mode: AdjustmentModeOverrideLimit, Unit: UnitCost, Currency: "USD", Amount: "200.00"},
			{ID: "tu-1", Mode: AdjustmentModeTopUp, Unit: UnitCost, Currency: "USD", Amount: "50.00", ExpiresAt: &exp},
		},
	}
	alicePwrAdjusted, meta, err := ApplyAdjustments(alicePwrBase, bPower, 6, "gpt-4o", clock(), aliceOGAdj)
	if err != nil || alicePwrAdjusted[0].Limit != 250_000_000 || meta[0].TopUpDelta != 50_000_000 {
		t.Fatalf("adjusted draws mismatch: %+v meta=%+v err=%v", alicePwrAdjusted, meta, err)
	}
	bal, err := engine.DrawBalance(context.Background(), "tenant", alicePwrAdjusted[0], clock())
	if err != nil || bal.Consumed != 40_000_000 || bal.Available != 210_000_000 {
		t.Fatalf("upgraded + adjusted balance did not preserve $40 consumed: %+v err=%v", bal, err)
	}

	// Alice can spend $210 more (total $250), but $211 fails.
	decDeny, err := engine.Admit(context.Background(), makeDemand("a-deny", "alice", 211_000_000, alicePwrAdjusted))
	if err != nil || decDeny.Allowed || decDeny.Reason != quotaplex.ReasonBudgetExhausted {
		t.Fatalf("expected denial above $250 effective limit, got %+v err=%v", decDeny, err)
	}
	if dec := admitAndSettle("a-2", "alice", 150_000_000, alicePwrAdjusted); !dec.Allowed {
		t.Fatalf("alice spend under adjusted $250 limit failed: %+v", dec)
	}

	// When top-up expires, effective limit drops back to $200 ($190 consumed -> $10 available).
	clockNow.Store(exp.Add(time.Second).UnixNano())
	aliceExpired, _, err := ApplyAdjustments(alicePwrBase, bPower, 6, "gpt-4o", clock(), aliceOGAdj)
	if err != nil || aliceExpired[0].Limit != 200_000_000 {
		t.Fatalf("post-expiry limit = %+v err=%v", aliceExpired, err)
	}
	balExp, err := engine.DrawBalance(context.Background(), "tenant", aliceExpired[0], clock())
	if err != nil || balExp.Consumed != 190_000_000 || balExp.Available != 10_000_000 {
		t.Fatalf("post-expiry balance = %+v err=%v", balExp, err)
	}

	// Bob stays completely isolated at $50.
	bobDraws, _ := bStd.Draws(6, "principal:bob")
	balBob, err := engine.DrawBalance(context.Background(), "tenant", bobDraws[0], clock())
	if err != nil || balBob.Consumed != 0 || balBob.Available != 50_000_000 {
		t.Fatalf("bob isolation failed: %+v err=%v", balBob, err)
	}
}

func TestApplyAdjustmentsWindowStartSpecificityAndRollingRejection(t *testing.T) {
	now := time.Date(2026, 3, 15, 12, 0, 0, 0, time.UTC)
	dayStart := time.Date(2026, 3, 15, 0, 0, 0, 0, time.UTC)
	mw := Budget{
		ID:            "mw-spec",
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "grp",
		Windows: []WindowSpec{
			{ID: "daily", Limit: Limit{Unit: UnitTokens, Amount: "100"}, Window: Window{Kind: WindowCalendar, Unit: "day", TimeZone: "UTC"}},
			{ID: "monthly", Limit: Limit{Unit: UnitTokens, Amount: "1000"}, Window: Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"}},
		},
		Members: Members{Principals: []string{"alice"}},
	}
	draws, err := mw.Draws(0, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}

	// WindowStart breaks ties over unpinned WindowID override cleanly.
	wsAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "mw-spec", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "mw-spec",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "daily-recurring", Mode: AdjustmentModeOverrideLimit, Unit: UnitTokens, Amount: "200", WindowID: "daily"},
			{ID: "daily-pinned", Mode: AdjustmentModeOverrideLimit, Unit: UnitTokens, Amount: "50", WindowID: "daily", WindowStart: &dayStart},
		},
	}
	out, meta, err := ApplyAdjustments(draws, mw, 0, "", now, wsAdj)
	if err != nil || out[0].Limit != 50 || meta[0].EntryIDs[0] != "daily-pinned" {
		t.Fatalf("expected WindowStart override to win, got out=%+v meta=%+v err=%v", out, meta, err)
	}

	// WindowStart without WindowID also outranks unpinned WindowID override on that matching window.
	wsNoIDAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "mw-spec", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "mw-spec",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "daily-recurring", Mode: AdjustmentModeOverrideLimit, Unit: UnitTokens, Amount: "200", WindowID: "daily"},
			{ID: "day-pinned-only", Mode: AdjustmentModeOverrideLimit, Unit: UnitTokens, Amount: "75", WindowStart: &dayStart},
		},
	}
	out, meta, err = ApplyAdjustments(draws, mw, 0, "", now, wsNoIDAdj)
	if err != nil || out[0].Limit != 75 || meta[0].EntryIDs[0] != "day-pinned-only" {
		t.Fatalf("expected WindowStart-only override to beat WindowID, got out=%+v meta=%+v err=%v", out, meta, err)
	}

	// Rolling single-window budget rejects WindowStart in ValidateForBudget and ApplyAdjustments.
	rolling := Budget{
		ID:        "roll-5h",
		Partition: PartitionPerPrincipal,
		Limit:     Limit{Unit: UnitTokens, Amount: "500"},
		Window:    Window{Kind: WindowRolling, Hours: 5},
		Members:   Members{Principals: []string{"alice"}},
	}
	rDraws, err := rolling.Draws(0, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	rAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "roll-5h", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "roll-5h",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "bad-pin", Mode: AdjustmentModeOverrideLimit, Unit: UnitTokens, Amount: "900", WindowStart: &dayStart},
		},
	}
	if err := rAdj.ValidateForBudget(rolling); err == nil {
		t.Fatal("expected ValidateForBudget to reject WindowStart on rolling budget")
	}
	if _, _, err := ApplyAdjustments(rDraws, rolling, 0, "", now, rAdj); err == nil {
		t.Fatal("expected ApplyAdjustments to reject WindowStart on rolling budget")
	}

	// Multi-window budget with calendar + rolling: targeting rolling WindowID with WindowStart fails,
	// while unpinned-window-id WindowStart targets the calendar window only without breaking rolling.
	mixed := Budget{
		ID:        "mixed-mw",
		Partition: PartitionPerPrincipal,
		Windows: []WindowSpec{
			{ID: "daily", Limit: Limit{Unit: UnitTokens, Amount: "100"}, Window: Window{Kind: WindowCalendar, Unit: "day", TimeZone: "UTC"}},
			{ID: "roll", Limit: Limit{Unit: UnitTokens, Amount: "500"}, Window: Window{Kind: WindowRolling, Hours: 5}},
		},
		Members: Members{Principals: []string{"alice"}},
	}
	mDraws, err := mixed.Draws(0, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	badMixedAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "mixed-mw", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "mixed-mw",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "bad-roll-pin", Mode: AdjustmentModeOverrideLimit, Unit: UnitTokens, Amount: "900", WindowID: "roll", WindowStart: &dayStart},
		},
	}
	if err := badMixedAdj.ValidateForBudget(mixed); err == nil {
		t.Fatal("expected ValidateForBudget to reject WindowStart targeting rolling WindowID")
	}
	okMixedAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "mixed-mw", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "mixed-mw",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "cal-pin", Mode: AdjustmentModeOverrideLimit, Unit: UnitTokens, Amount: "250", WindowStart: &dayStart},
		},
	}
	mOut, _, err := ApplyAdjustments(mDraws, mixed, 0, "", now, okMixedAdj)
	if err != nil || mOut[0].Limit != 250 || mOut[1].Limit != 500 {
		t.Fatalf("expected calendar WindowStart on mixed budget to keep rolling untouched, got out=%+v err=%v", mOut, err)
	}
}
