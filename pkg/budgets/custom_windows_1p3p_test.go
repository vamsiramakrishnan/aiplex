package budgets

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestCustomTumblingAnchorValidationAndRollover(t *testing.T) {
	t.Parallel()

	anchor := "2026-03-10T06:00:00Z"
	b := Budget{
		ID:      "custom-14d",
		Limit:   Limit{Unit: UnitCost, Currency: "USD", Amount: "50.00"},
		Window:  Window{Kind: WindowTumbling, Hours: 14 * 24, Anchor: anchor},
		Members: Members{Principals: []string{"alice"}},
	}
	if err := b.Validate(); err != nil {
		t.Fatalf("valid custom tumbling anchor failed validation: %v", err)
	}

	// Rollover boundaries around anchor + 14d (2026-03-24T06:00:00Z).
	beforeRollover := time.Date(2026, 3, 24, 5, 59, 59, 0, time.UTC)
	w1, err := ResolveWindow(b.Window, beforeRollover)
	if err != nil {
		t.Fatalf("ResolveWindow before rollover: %v", err)
	}
	wantStart1 := time.Date(2026, 3, 10, 6, 0, 0, 0, time.UTC)
	wantEnd1 := time.Date(2026, 3, 24, 6, 0, 0, 0, time.UTC)
	if !w1.Start.Equal(wantStart1) || !w1.End.Equal(wantEnd1) {
		t.Fatalf("window before rollover = %+v, want [%s, %s)", w1, wantStart1, wantEnd1)
	}

	atRollover := time.Date(2026, 3, 24, 6, 0, 0, 0, time.UTC)
	w2, err := ResolveWindow(b.Window, atRollover)
	if err != nil {
		t.Fatalf("ResolveWindow at rollover: %v", err)
	}
	wantEnd2 := time.Date(2026, 4, 7, 6, 0, 0, 0, time.UTC)
	if !w2.Start.Equal(wantEnd1) || !w2.End.Equal(wantEnd2) {
		t.Fatalf("window at rollover = %+v, want [%s, %s)", w2, wantEnd1, wantEnd2)
	}

	// Before anchor fails closed with ErrOutsidePeriod.
	if _, err := ResolveWindow(b.Window, wantStart1.Add(-time.Second)); !errors.Is(err, quotaplex.ErrOutsidePeriod) {
		t.Fatalf("expected ErrOutsidePeriod before anchor, got %v", err)
	}

	// Backward compatibility when anchor is omitted (defaults to 2024-01-01T00:00:00Z).
	omitted := Budget{
		ID:      "legacy-tumbling",
		Limit:   Limit{Unit: UnitRequests, Amount: "10"},
		Window:  Window{Kind: WindowTumbling, Hours: 6},
		Members: Members{Principals: []string{"alice"}},
	}
	explicitDefault := omitted
	explicitDefault.Window.Anchor = "2024-01-01T00:00:00Z"
	dOmitted, err := omitted.Draw(0)
	if err != nil {
		t.Fatal(err)
	}
	dExplicit, err := explicitDefault.Draw(0)
	if err != nil {
		t.Fatal(err)
	}
	if !dOmitted.Period.Anchor.Equal(time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)) || quotaplex.DrawShape(dOmitted) != quotaplex.DrawShape(dExplicit) {
		t.Fatalf("omitted anchor compatibility broken: omitted=%+v explicit=%+v", dOmitted, dExplicit)
	}

	// Invalid anchors must fail with FieldError on window/anchor.
	invalidAnchors := map[string]string{
		"non_utc_offset":  "2026-03-10T06:00:00+02:00",
		"negative_offset": "2026-03-10T06:00:00-00:00",
		"lowercase_z":     "2026-03-10T06:00:00z",
		"leading_space":   " 2026-03-10T06:00:00Z",
		"trailing_space":  "2026-03-10T06:00:00Z ",
		"year_zero":       "0000-01-01T00:00:00Z",
		"year_overflow":   "9999-12-31T23:00:00Z",
		"over_64_bytes":   "2026-03-10T06:00:00." + strings.Repeat("0", 50) + "Z",
		"invalid_month":   "2026-13-01T00:00:00Z",
		"not_rfc3339":     "2026-03-10 06:00:00Z",
	}
	for name, raw := range invalidAnchors {
		bad := b
		bad.Window.Anchor = raw
		if raw == "year_overflow" {
			bad.Window.Hours = 2 // end crosses into year 10000
		}
		err := bad.Validate()
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != "window/anchor" {
			t.Errorf("%s: expected FieldError(window/anchor), got %v", name, err)
		}
	}

	// Reject anchor on calendar and rolling windows, both top-level and inside windows[].
	for name, w := range map[string]Window{
		"calendar": {Kind: WindowCalendar, Unit: "day", TimeZone: "UTC", Anchor: anchor},
		"rolling":  {Kind: WindowRolling, Hours: 5, Anchor: anchor},
	} {
		top := Budget{ID: "top-" + name, Limit: Limit{Unit: UnitRequests, Amount: "5"}, Window: w}
		var fe *FieldError
		if err := top.Validate(); !errors.As(err, &fe) || fe.Field != "window/anchor" {
			t.Errorf("top-level %s with anchor: want FieldError(window/anchor), got %v", name, err)
		}
		multi := Budget{
			ID: "multi-" + name,
			Windows: []WindowSpec{
				{ID: "w0", Limit: Limit{Unit: UnitRequests, Amount: "5"}, Window: w},
			},
		}
		fe = nil
		if err := multi.Validate(); !errors.As(err, &fe) || fe.Field != "windows/0/window/anchor" {
			t.Errorf("windows[0] %s with anchor: want FieldError(windows/0/window/anchor), got %v", name, err)
		}
	}

	// Mixing top-level window.anchor with windows[] must be rejected.
	mixed := Budget{
		ID:      "mixed-anchor",
		Window:  Window{Anchor: anchor},
		Windows: []WindowSpec{{ID: "w0", Limit: Limit{Unit: UnitRequests, Amount: "5"}, Window: Window{Kind: WindowTumbling, Hours: 1, Anchor: anchor}}},
	}
	if err := mixed.Validate(); err == nil {
		t.Fatal("mixing top-level window.anchor with windows[] should be rejected")
	}
}

func TestSurfaceAndModelPrefixValidationAndMatching(t *testing.T) {
	t.Parallel()

	base := Budget{
		ID:      "surf-prefix",
		Limit:   Limit{Unit: UnitRequests, Amount: "10"},
		Window:  Window{Kind: WindowTumbling, Hours: 1},
		Members: Members{Principals: []string{"alice"}},
	}

	// Max 128 surface selectors and 128 model prefixes accepted; 129 rejected.
	okMax := base
	okMax.Members.Surfaces = make([]string, MaxSurfaceSelectors)
	okMax.Members.ModelPrefixes = make([]string, MaxModelPrefixes)
	for i := 0; i < MaxSurfaceSelectors; i++ {
		okMax.Members.Surfaces[i] = fmt.Sprintf("surf-%03d", i)
		okMax.Members.ModelPrefixes[i] = fmt.Sprintf("model-%03d-", i)
	}
	if err := okMax.Validate(); err != nil {
		t.Fatalf("128 surfaces and prefixes should validate: %v", err)
	}

	overSurf := okMax
	overSurf.Members.Surfaces = append(append([]string(nil), okMax.Members.Surfaces...), "surf-extra")
	var fe *FieldError
	if err := overSurf.Validate(); !errors.As(err, &fe) || fe.Field != "members/surfaces" {
		t.Fatalf("expected members/surfaces cap error, got %v", err)
	}

	overPref := okMax
	overPref.Members.ModelPrefixes = append(append([]string(nil), okMax.Members.ModelPrefixes...), "model-extra-")
	fe = nil
	if err := overPref.Validate(); !errors.As(err, &fe) || fe.Field != "members/model_prefixes" {
		t.Fatalf("expected members/model_prefixes cap error, got %v", err)
	}

	// Invalid and duplicate surfaces.
	for name, surfaces := range map[string][]string{
		"empty":     {""},
		"space":     {"bad surface"},
		"slash":     {"vertex/prod"},
		"duplicate": {"vertex-a", "vertex-a"},
	} {
		bad := base
		bad.Members.Surfaces = surfaces
		if err := bad.Validate(); err == nil {
			t.Errorf("surfaces %s unexpectedly accepted", name)
		}
	}

	// Reject metacharacters, whitespace, non-ASCII, empty, >128 length, and duplicates in model_prefixes.
	badPrefixes := map[string][]string{
		"empty":     {""},
		"too_long":  {strings.Repeat("a", MaxModelPrefixLength+1)},
		"space":     {"gemini 2"},
		"tab":       {"gemini\t2"},
		"non_ascii": {"geminï-"},
		"star":      {"gemini-*"},
		"question":  {"gemini-?"},
		"lbracket":  {"gemini-[a"},
		"rbracket":  {"gemini-]"},
		"lparen":    {"(gemini-)"},
		"rparen":    {"gemini-)"},
		"lbrace":    {"gemini-{1}"},
		"rbrace":    {"gemini-}"},
		"caret":     {"^gemini-"},
		"dollar":    {"gemini-$"},
		"backslash": {`gemini-\d`},
		"pipe":      {"gemini-|claude-"},
		"plus":      {"gemini-+"},
		"duplicate": {"gemini-", "gemini-"},
	}
	for name, prefixes := range badPrefixes {
		bad := base
		bad.Members.ModelPrefixes = prefixes
		var pfe *FieldError
		if err := bad.Validate(); !errors.As(err, &pfe) || !strings.HasPrefix(pfe.Field, "members/model_prefixes/") {
			t.Errorf("model_prefixes %s: expected FieldError(members/model_prefixes/i), got %v", name, err)
		}
	}

	// Valid prefix punctuation like '-', '_', '.', '/', ':' is accepted.
	punct := base
	punct.Members.ModelPrefixes = []string{"publishers/anthropic/models/claude-3.5_sonnet:v1"}
	if err := punct.Validate(); err != nil {
		t.Fatalf("valid prefix punctuation rejected: %v", err)
	}

	// Members.Empty() ignores surfaces and model_prefixes alone.
	filterOnly := Budget{
		ID:      "filter-only",
		Limit:   Limit{Unit: UnitRequests, Amount: "5"},
		Window:  Window{Kind: WindowTumbling, Hours: 1},
		Members: Members{Surfaces: []string{"vertex-prod"}, ModelPrefixes: []string{"gemini-"}},
	}
	if !filterOnly.Members.Empty() {
		t.Fatal("Members.Empty() must stay false only when identity/entry-point selectors are present")
	}
	if reasons := filterOnly.Reasons(Facts{SurfaceID: "vertex-prod", Model: "gemini-2.5-pro"}); len(reasons) != 0 {
		t.Fatalf("budget without identity selector must not match: %v", reasons)
	}

	// Matching semantics: surface + model + longest model_prefix + case sensitivity.
	prefBudget := base
	prefBudget.Members.Surfaces = []string{"vertex-prod"}
	prefBudget.Members.Models = []string{"claude-exact"}
	prefBudget.Members.ModelPrefixes = []string{"gemini-", "gemini-2.5-"}
	if err := prefBudget.Validate(); err != nil {
		t.Fatal(err)
	}
	if r := prefBudget.Reasons(Facts{PrincipalID: "alice", SurfaceID: "vertex-prod", Model: "gemini-2.5-pro"}); strings.Join(r, ",") != "principal:alice,surface:vertex-prod,model_prefix:gemini-2.5-" {
		t.Fatalf("expected longest prefix match, got %v", r)
	}
	if r := prefBudget.Reasons(Facts{PrincipalID: "alice", SurfaceID: "vertex-prod", Model: "claude-exact"}); strings.Join(r, ",") != "principal:alice,surface:vertex-prod,model:claude-exact" {
		t.Fatalf("expected exact model match alongside model_prefixes, got %v", r)
	}
	if r := prefBudget.Reasons(Facts{PrincipalID: "alice", SurfaceID: "vertex-prod", Model: "Gemini-2.5-pro"}); len(r) != 0 {
		t.Fatalf("model prefix matching must be case-sensitive, got %v", r)
	}
	if r := prefBudget.Reasons(Facts{PrincipalID: "alice", SurfaceID: "", Model: "gemini-2.5-pro"}); len(r) != 0 {
		t.Fatalf("missing surface must fail closed, got %v", r)
	}
	if r := prefBudget.Reasons(Facts{PrincipalID: "alice", SurfaceID: "vertex-prod", Model: ""}); len(r) != 0 {
		t.Fatalf("missing model must fail closed, got %v", r)
	}
}

func TestNonUniformOverrideGroupCounterScopesAndAdjustments(t *testing.T) {
	t.Parallel()

	grp := quotaplex.GroupRef{Source: "okta", ID: "eng"}
	anchorA := "2026-03-01T00:00:00Z"
	anchorB := "2026-03-05T12:00:00Z"

	// 1. counter_scope="budget" permits non-uniform windows/anchors across override_group tiers.
	tierStandard := Budget{
		ID:            "tier-std",
		Limit:         Limit{Unit: UnitCost, Currency: "USD", Amount: "10.00"},
		Window:        Window{Kind: WindowTumbling, Hours: 14 * 24, Anchor: anchorA},
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "seat-plan",
		CounterScope:  CounterScopeBudget,
		Precedence:    10,
		Members:       Members{Groups: []quotaplex.GroupRef{grp}},
	}
	tierPro := Budget{
		ID:            "tier-pro",
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "seat-plan",
		CounterScope:  CounterScopeBudget,
		Precedence:    50,
		Members:       Members{Principals: []string{"alice"}},
		Windows: []WindowSpec{
			{ID: "w5h", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "5.00"}, Window: Window{Kind: WindowRolling, Hours: 5}},
			{ID: "w14d", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "20.00"}, Window: Window{Kind: WindowTumbling, Hours: 14 * 24, Anchor: anchorB}},
		},
	}
	if _, err := NewTree([]Budget{tierStandard, tierPro}); err != nil {
		t.Fatalf("non-uniform override_group with counter_scope=budget rejected: %v", err)
	}

	// 2. counter_scope="override_group" rejects mismatched anchors and accepts identical ones.
	ogBase := Budget{
		ID:            "og-base",
		Limit:         Limit{Unit: UnitRequests, Amount: "2"},
		Window:        Window{Kind: WindowTumbling, Hours: 24, Anchor: anchorA},
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "shared-og",
		CounterScope:  CounterScopeOverrideGroup,
		Precedence:    10,
		Members:       Members{Groups: []quotaplex.GroupRef{grp}},
	}
	ogMismatch := ogBase
	ogMismatch.ID = "og-mismatch"
	ogMismatch.Precedence = 50
	ogMismatch.Window.Anchor = anchorB
	ogMismatch.Members = Members{Principals: []string{"alice"}}
	if _, err := NewTree([]Budget{ogBase, ogMismatch}); err == nil {
		t.Fatal("counter_scope=override_group must reject mismatched tumbling anchors")
	}

	ogSame := ogMismatch
	ogSame.ID = "og-vip"
	ogSame.Limit.Amount = "5"
	ogSame.Window.Anchor = anchorA
	if _, err := NewTree([]Budget{ogBase, ogSame}); err != nil {
		t.Fatalf("counter_scope=override_group with matching anchors failed: %v", err)
	}

	// 3. ApplyAdjustments preserves draw/counter identity and respects model + window_id + expiry across both scopes.
	now := time.Date(2026, 3, 6, 12, 0, 0, 0, time.UTC)
	expFuture := now.Add(time.Hour)
	expPast := now.Add(-time.Second)

	// (a) counter_scope="budget" multi-window with model + window_id override_limit and expiring top_up.
	proDraws, err := tierPro.Draws(6, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	adjBudget := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetBudget, "tier-pro", "principal:alice"),
		TargetKind: AdjustmentTargetBudget,
		TargetID:   "tier-pro",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "ovr-w14d-opus", Mode: AdjustmentModeOverrideLimit, Unit: UnitCost, Currency: "USD", Amount: "30.00", WindowID: "w14d", Model: "claude-opus-4-6"},
			{ID: "top-active", Mode: AdjustmentModeTopUp, Unit: UnitCost, Currency: "USD", Amount: "5.00", WindowID: "w14d", Model: "claude-opus-4-6", ExpiresAt: &expFuture},
			{ID: "top-expired", Mode: AdjustmentModeTopUp, Unit: UnitCost, Currency: "USD", Amount: "99.00", WindowID: "w14d", Model: "claude-opus-4-6", ExpiresAt: &expPast},
		},
	}
	adjustedPro, _, err := ApplyAdjustments(proDraws, tierPro, 6, "claude-opus-4-6", now, adjBudget)
	if err != nil {
		t.Fatal(err)
	}
	if adjustedPro[0].Limit != 5_000_000 || adjustedPro[1].Limit != 35_000_000 {
		t.Fatalf("unexpected adjusted limits for budget scope: %+v", adjustedPro)
	}
	if quotaplex.DrawShape(adjustedPro[1]) != quotaplex.DrawShape(proDraws[1]) || adjustedPro[1].CounterID != proDraws[1].CounterID {
		t.Fatal("adjustment mutated counter identity or draw shape")
	}
	// Non-matching model leaves base limit untouched.
	unmatchedModel, _, err := ApplyAdjustments(proDraws, tierPro, 6, "gemini-2.5-pro", now, adjBudget)
	if err != nil || unmatchedModel[1].Limit != 20_000_000 {
		t.Fatalf("model-scoped adjustment leaked to other model: %+v %v", unmatchedModel, err)
	}

	// (b) counter_scope="override_group" preserves shared QuotaPlex counter across tier switch + adjustments + expiry.
	var clk atomic.Int64
	clk.Store(now.UnixNano())
	clock := func() time.Time { return time.Unix(0, clk.Load()).UTC() }
	policy := quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "pol-og", Revision: 1, EffectiveAt: now.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}},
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

	admitReq := func(attempt string, draws []quotaplex.BudgetDraw) quotaplex.Decision {
		ref := contracts.SnapshotRef{ID: "m", Version: "1"}
		dec, aerr := engine.Admit(context.Background(), quotaplex.Demand{
			Version: quotaplex.Version,
			Context: contracts.RequestContext{Version: contracts.Version, TenantID: "tenant", RequestID: attempt, PrincipalID: "alice", MembershipSnapshotRef: &ref, ResourceID: "s"},
			Principal: quotaplex.Subject{
				ID: "alice", Kind: "human",
				Membership: quotaplex.Membership{Ref: ref, TenantID: "tenant", SubjectID: "alice", Groups: []quotaplex.GroupRef{grp}, IssuedAt: now.Add(-time.Hour), ExpiresAt: now.Add(2 * time.Hour)},
			},
			LogicalOperationID: attempt, AttemptID: attempt, PayloadDigest: strings.Repeat("a", 64),
			Target:  quotaplex.Target{ConfigurationDigest: strings.Repeat("c", 64), Plane: "llmplex", Provider: "google", ResourceID: "s", Operation: "generate"},
			Bounds:  quotaplex.Vector{"requests": 1},
			Budgets: draws,
		})
		if aerr != nil {
			t.Fatal(aerr)
		}
		if dec.Allowed {
			claim, cerr := engine.ClaimDispatch(context.Background(), "tenant", attempt)
			if cerr != nil {
				t.Fatal(cerr)
			}
			if _, serr := engine.Settle(context.Background(), quotaplex.Settlement{
				TenantID:  "tenant",
				AttemptID: attempt,
				EventID:   "settle-" + attempt,
				Claim:     claim,
				Usage:     quotaplex.Vector{"requests": 1},
			}); serr != nil {
				t.Fatal(serr)
			}
		}
		return dec
	}

	baseDraws, err := ogBase.Draws(0, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	if dec := admitReq("og-1", baseDraws); !dec.Allowed {
		t.Fatalf("first admit on og-base failed: %+v", dec)
	}

	// Switch to og-vip (limit 5, same anchor + override_group counter) + override_limit 6 + expiring top_up +2 (model-scoped).
	vipDraws, err := ogSame.Draws(0, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	ogAdj := &Adjustment{
		ID:         AdjustmentResourceID(AdjustmentTargetOverrideGroup, "shared-og", "principal:alice"),
		TargetKind: AdjustmentTargetOverrideGroup,
		TargetID:   "shared-og",
		ScopeKey:   "principal:alice",
		Entries: []AdjustmentEntry{
			{ID: "ovr-pro", Mode: AdjustmentModeOverrideLimit, Unit: UnitRequests, Amount: "6", Model: "gemini-2.5-pro"},
			{ID: "top-pro", Mode: AdjustmentModeTopUp, Unit: UnitRequests, Amount: "2", Model: "gemini-2.5-pro", ExpiresAt: &expFuture},
		},
	}
	adjustedVIP, _, err := ApplyAdjustments(vipDraws, ogSame, 0, "gemini-2.5-pro", clock(), ogAdj)
	if err != nil {
		t.Fatal(err)
	}
	if adjustedVIP[0].Limit != 8 || adjustedVIP[0].CounterID != baseDraws[0].CounterID {
		t.Fatalf("expected limit 8 sharing CounterID %q, got %+v", baseDraws[0].CounterID, adjustedVIP[0])
	}
	balBefore, err := engine.DrawBalance(context.Background(), "tenant", adjustedVIP[0], clock())
	if err != nil || balBefore.Consumed != 1 {
		t.Fatalf("counter did not carry over across tier switch: bal=%+v err=%v", balBefore, err)
	}

	// Consume up to 7 total (6 more requests).
	for i := 2; i <= 7; i++ {
		if dec := admitReq(fmt.Sprintf("og-%d", i), adjustedVIP); !dec.Allowed {
			t.Fatalf("admit %d failed: %+v", i, dec)
		}
	}
	// Advance clock to exact expiry: top_up (+2) disappears, limit returns to 6, so 7 >= 6 denies!
	clk.Store(expFuture.UnixNano())
	expiredVIP, _, err := ApplyAdjustments(vipDraws, ogSame, 0, "gemini-2.5-pro", clock(), ogAdj)
	if err != nil || expiredVIP[0].Limit != 6 {
		t.Fatalf("expected expired top_up to revert limit to 6, got %+v err=%v", expiredVIP, err)
	}
	if dec := admitReq("og-8-expired", expiredVIP); dec.Allowed {
		t.Fatalf("expected request past expired top_up to be denied, got %+v", dec)
	}
}

func TestResolvePreviewForPlaneDiagnostics(t *testing.T) {
	t.Parallel()

	grp := quotaplex.GroupRef{Source: "okta", ID: "eng"}
	org := Budget{
		ID: "org", Limit: Limit{Unit: UnitRequests, Amount: "100"},
		Window: Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
	}
	aLow := Budget{
		ID: "a-low", Parent: "org", Partition: PartitionPerPrincipal, OverrideGroup: "grp-a", Precedence: 10,
		Limit: Limit{Unit: UnitRequests, Amount: "5"}, Window: Window{Kind: WindowTumbling, Hours: 1},
		Members: Members{Groups: []quotaplex.GroupRef{grp}},
	}
	aMid := Budget{
		ID: "a-mid", Parent: "org", Partition: PartitionPerPrincipal, OverrideGroup: "grp-a", Precedence: 20,
		Limit: Limit{Unit: UnitRequests, Amount: "10"}, Window: Window{Kind: WindowTumbling, Hours: 2},
		Members: Members{Principals: []string{"alice"}},
	}
	aWin := Budget{
		ID: "a-win", Parent: "org", Partition: PartitionPerPrincipal, OverrideGroup: "grp-a", Precedence: 50,
		Limit: Limit{Unit: UnitRequests, Amount: "50"}, Window: Window{Kind: WindowRolling, Hours: 5},
		Members: Members{Principals: []string{"alice"}},
	}
	bTie1 := Budget{
		ID: "b-tie-1", Partition: PartitionPerPrincipal, OverrideGroup: "grp-b", Precedence: 40,
		Limit: Limit{Unit: UnitRequests, Amount: "10"}, Window: Window{Kind: WindowTumbling, Hours: 1},
		Members: Members{Principals: []string{"alice"}},
	}
	bTie2 := Budget{
		ID: "b-tie-2", Partition: PartitionPerPrincipal, OverrideGroup: "grp-b", Precedence: 40,
		Limit: Limit{Unit: UnitRequests, Amount: "20"}, Window: Window{Kind: WindowTumbling, Hours: 1},
		Members: Members{Groups: []quotaplex.GroupRef{grp}},
	}
	bLow := Budget{
		ID: "b-low", Partition: PartitionPerPrincipal, OverrideGroup: "grp-b", Precedence: 5,
		Limit: Limit{Unit: UnitRequests, Amount: "1"}, Window: Window{Kind: WindowTumbling, Hours: 1},
		Members: Members{Principals: []string{"alice"}},
	}
	tokOnly := Budget{
		ID: "tok-llm", Limit: Limit{Unit: UnitTokens, Amount: "1000"},
		Window: Window{Kind: WindowTumbling, Hours: 1}, Members: Members{Principals: []string{"alice"}},
	}

	tree, err := NewTree([]Budget{org, aLow, aMid, aWin, bTie1, bTie2, bLow, tokOnly})
	if err != nil {
		t.Fatal(err)
	}
	facts := Facts{Groups: []quotaplex.GroupRef{grp}, PrincipalID: "alice"}

	// Live strict resolution still fails closed on grp-b tie.
	if _, _, err := tree.ResolveStrictForPlane(facts, PlaneModels, false); err == nil || !strings.Contains(err.Error(), `override_group "grp-b"`) {
		t.Fatalf("expected ResolveStrictForPlane to fail closed on grp-b tie, got %v", err)
	}

	// Preview returns grp-b conflict, grp-a winner + superseded, and non-conflicting matches.
	res := tree.ResolvePreviewForPlane(facts, PlaneModels, false)
	if len(res.Conflicts) != 1 || res.Conflicts[0].OverrideGroup != "grp-b" || res.Conflicts[0].Precedence != 40 || strings.Join(res.Conflicts[0].BudgetIDs, ",") != "b-tie-1,b-tie-2" {
		t.Fatalf("unexpected conflicts: %+v", res.Conflicts)
	}
	if len(res.Superseded) != 2 || res.Superseded[0].ID != "a-mid" || res.Superseded[1].ID != "a-low" || res.Superseded[0].WinnerID != "a-win" {
		t.Fatalf("unexpected superseded order/contents: %+v", res.Superseded)
	}
	if len(res.OverrideGroups) != 2 || res.OverrideGroups[0].OverrideGroup != "grp-a" || res.OverrideGroups[0].WinnerID != "a-win" || res.OverrideGroups[1].OverrideGroup != "grp-b" || res.OverrideGroups[1].Conflict == nil {
		t.Fatalf("unexpected override_groups: %+v", res.OverrideGroups)
	}
	var gotIDs []string
	for _, m := range res.Matches {
		gotIDs = append(gotIDs, m.ID)
		if strings.HasPrefix(m.ID, "b-") {
			t.Fatalf("tied group member %q leaked into Matches", m.ID)
		}
	}
	if strings.Join(gotIDs, ",") != "a-win,org,tok-llm" {
		t.Fatalf("expected [a-win, org, tok-llm], got %v", gotIDs)
	}

	// On mcplex plane, tok-llm is skipped cleanly while grp-a & grp-b still resolve.
	resTools := tree.ResolvePreviewForPlane(facts, PlaneTools, false)
	if len(resTools.Skipped) != 1 || resTools.Skipped[0].ID != "tok-llm" {
		t.Fatalf("expected tok-llm skipped on mcplex, got %+v", resTools.Skipped)
	}
}
