package budgets

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestMultiWindowBudgetValidationAndDraws(t *testing.T) {
	b := Budget{
		ID: "dev-multi",
		Windows: []WindowSpec{
			{ID: "w5h", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "10.00"}, Window: Window{Kind: WindowRolling, Hours: 5}},
			{ID: "daily", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "25.00"}, Window: Window{Kind: WindowCalendar, Unit: "day", TimeZone: "UTC"}},
			{ID: "monthly", Limit: Limit{Unit: UnitCost, Currency: "USD", Amount: "200.00"}, Window: Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC", DayOfMonth: 15, ResetHour: intPtr(9)}},
		},
		Members: Members{AccessPoints: []string{"ap-1"}},
	}
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	if b.EffectiveUnit() != UnitCost || b.EffectiveCurrency() != "USD" {
		t.Fatalf("effective unit/currency = %q/%q", b.EffectiveUnit(), b.EffectiveCurrency())
	}
	if _, err := b.Draw(6); err == nil {
		t.Fatal("single-window Draw() must reject multi-window budget")
	}
	draws, err := b.Draws(6, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(draws) != 3 {
		t.Fatalf("got %d draws, want 3", len(draws))
	}
	if draws[0].WindowID != "w5h" || draws[0].Period.Kind != "rolling" || draws[0].Period.Duration != 5*time.Hour || draws[0].Limit != 10_000_000 {
		t.Fatalf("draw 0: %+v", draws[0])
	}
	if draws[1].WindowID != "daily" || draws[1].Period.Kind != "calendar" || draws[1].Limit != 25_000_000 {
		t.Fatalf("draw 1: %+v", draws[1])
	}
	if draws[2].WindowID != "monthly" || draws[2].Period.Kind != "calendar" || draws[2].Limit != 200_000_000 {
		t.Fatalf("draw 2: %+v", draws[2])
	}
	w2, err := draws[2].Period.Resolve(time.Date(2026, 4, 15, 8, 59, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if !w2.Start.Equal(time.Date(2026, 3, 15, 9, 0, 0, 0, time.UTC)) || !w2.End.Equal(time.Date(2026, 4, 15, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("custom monthly draw window = %+v", w2)
	}

	// Reject mixing top-level Limit/Window with Windows
	bad := b
	bad.Limit = Limit{Unit: UnitCost, Currency: "USD", Amount: "1"}
	if err := bad.Validate(); err == nil {
		t.Fatal("mixed top-level limit and windows accepted")
	}
	// Reject mixed units or currencies in Windows
	badUnit := b
	badUnit.Windows = append([]WindowSpec(nil), b.Windows...)
	badUnit.Windows[1].Limit = Limit{Unit: UnitTokens, Amount: "100"}
	if err := badUnit.Validate(); err == nil {
		t.Fatal("mixed units across windows accepted")
	}
	badCur := b
	badCur.Windows = append([]WindowSpec(nil), b.Windows...)
	badCur.Windows[1].Limit = Limit{Unit: UnitCost, Currency: "EUR", Amount: "10"}
	if err := badCur.Validate(); err == nil {
		t.Fatal("mixed currencies across windows accepted")
	}
	// Minutes support
	minB := Budget{
		ID:      "m15",
		Limit:   Limit{Unit: UnitRequests, Amount: "5"},
		Window:  Window{Kind: WindowRolling, Minutes: 15},
		Members: Members{AccessPoints: []string{"ap-1"}},
	}
	if err := minB.Validate(); err != nil {
		t.Fatal(err)
	}
	dMin, err := minB.Draw(0)
	if err != nil || dMin.Period.Kind != "rolling" || dMin.Period.Duration != 15*time.Minute {
		t.Fatalf("minutes rolling draw = %+v %v", dMin, err)
	}
	// Mutually exclusive Hours and Minutes
	badMin := minB
	badMin.Window.Hours = 1
	if err := badMin.Validate(); err == nil {
		t.Fatal("both hours and minutes accepted")
	}
}

func TestPerPrincipalPartitioningAndOverridePrecedence(t *testing.T) {
	engGroup := quotaplex.GroupRef{Source: "okta", ID: "eng"}
	teamDefault := Budget{
		ID:            "eng-default",
		Limit:         Limit{Unit: UnitCost, Currency: "USD", Amount: "20.00"},
		Window:        Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "eng-user-cap",
		Precedence:    10,
		Members:       Members{Groups: []quotaplex.GroupRef{engGroup}},
	}
	vipOverride := Budget{
		ID:            "alice-vip",
		Limit:         Limit{Unit: UnitCost, Currency: "USD", Amount: "100.00"},
		Window:        Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "eng-user-cap",
		Precedence:    50,
		Members:       Members{Principals: []string{"alice"}},
	}
	for _, b := range []Budget{teamDefault, vipOverride} {
		if err := b.Validate(); err != nil {
			t.Fatal(err)
		}
	}

	// Partitioned budget cannot be parent
	child := cost("child", "eng-default", "USD", "5.00")
	if _, err := NewTree([]Budget{teamDefault, child}); err == nil {
		t.Fatal("partitioned budget accepted as parent")
	}

	tree, err := NewTree([]Budget{teamDefault, vipOverride})
	if err != nil {
		t.Fatal(err)
	}

	// Bob gets teamDefault ($20)
	bobMatches, err := tree.ResolveStrict(Facts{Groups: []quotaplex.GroupRef{engGroup}, PrincipalID: "bob"})
	if err != nil || len(bobMatches) != 1 || bobMatches[0].ID != "eng-default" {
		t.Fatalf("bob matches = %+v err=%v", bobMatches, err)
	}
	// Alice gets ONLY alice-vip ($100), overriding teamDefault ($20)
	aliceMatches, err := tree.ResolveStrict(Facts{Groups: []quotaplex.GroupRef{engGroup}, PrincipalID: "alice"})
	if err != nil || len(aliceMatches) != 1 || aliceMatches[0].ID != "alice-vip" {
		t.Fatalf("alice matches = %+v err=%v", aliceMatches, err)
	}

	// Equal precedence tie in same OverrideGroup fails closed in ResolveStrict
	tie := vipOverride
	tie.ID = "alice-tie"
	tieTree, err := NewTree([]Budget{teamDefault, vipOverride, tie})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tieTree.ResolveStrict(Facts{Groups: []quotaplex.GroupRef{engGroup}, PrincipalID: "alice"}); err == nil {
		t.Fatal("expected equal-precedence tie to fail closed in ResolveStrict")
	}

	// Verify Alice and Bob counters are completely isolated on QuotaPlex Engine
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	policy := quotaplex.Policy{
		Version: quotaplex.Version, TenantID: "tenant", ID: "pol", Revision: 1, EffectiveAt: base.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests": {ID: "requests", Unit: "requests"},
			"tokens":   {ID: "tokens", Unit: "tokens", Billable: true},
			"usd":      {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
		},
		PriceBooks: []quotaplex.PriceBook{{
			ID: "pb", Revision: 1,
			Prices: []quotaplex.UnitPrice{{MeterID: "tokens", MoneyMeterID: "usd", Numerator: 1, Denominator: 1}},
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

	bobDraws, err := teamDefault.Draws(6, "principal:bob")
	if err != nil {
		t.Fatal(err)
	}
	aliceDraws, err := vipOverride.Draws(6, "principal:alice")
	if err != nil {
		t.Fatal(err)
	}
	makeDemand := func(attempt, principal string, tokens int64, draws []quotaplex.BudgetDraw) quotaplex.Demand {
		ref := contracts.SnapshotRef{ID: "m", Version: "1"}
		return quotaplex.Demand{
			Version: quotaplex.Version,
			Context: contracts.RequestContext{
				Version: contracts.Version, TenantID: "tenant", RequestID: attempt,
				PrincipalID: principal, MembershipSnapshotRef: &ref, ResourceID: "gpt-4",
			},
			Principal: quotaplex.Subject{
				ID: principal, Kind: "human",
				Membership: quotaplex.Membership{
					Ref: ref, TenantID: "tenant", SubjectID: principal,
					Groups: []quotaplex.GroupRef{engGroup}, IssuedAt: base.Add(-time.Hour), ExpiresAt: base.Add(time.Hour),
				},
			},
			LogicalOperationID: attempt, AttemptID: attempt, PayloadDigest: strings.Repeat("a", 64),
			Target: quotaplex.Target{
				ConfigurationDigest: strings.Repeat("c", 64), Plane: "llmplex", Provider: "openai", ResourceID: "gpt-4", Operation: "generate",
			},
			Bounds:  quotaplex.Vector{"requests": 1, "tokens": tokens},
			Budgets: draws,
		}
	}

	// Bob exhausts his $20 (20_000_000 micro-USD).
	decBob1, err := engine.Admit(context.Background(), makeDemand("b1", "bob", 20_000_000, bobDraws))
	if err != nil || !decBob1.Allowed {
		t.Fatalf("bob first admit failed: %+v %v", decBob1, err)
	}
	decBob2, err := engine.Admit(context.Background(), makeDemand("b2", "bob", 1, bobDraws))
	if err != nil || decBob2.Allowed || decBob2.Reason != "budget_exhausted" {
		t.Fatalf("bob should be exhausted: %+v %v", decBob2, err)
	}

	// Alice is NOT blocked by Bob, AND can spend $50 (> $20 team default!).
	decAlice, err := engine.Admit(context.Background(), makeDemand("a1", "alice", 50_000_000, aliceDraws))
	if err != nil || !decAlice.Allowed {
		t.Fatalf("alice should be allowed up to $100: %+v %v", decAlice, err)
	}
}

func TestProviderModelSelectorsActorGroupsAndIncludeAgentCalls(t *testing.T) {
	actorGrp := quotaplex.GroupRef{Source: "spiffe", ID: "research-agents"}
	b := Budget{
		ID:                "openai-gpt4-agents",
		Limit:             Limit{Unit: UnitTokens, Amount: "1000"},
		Window:            Window{Kind: WindowTumbling, Hours: 24},
		IncludeAgentCalls: true,
		Members: Members{
			Groups:    []quotaplex.GroupRef{actorGrp},
			Providers: []string{"openai"},
			Models:    []string{"gpt-4o"},
		},
	}
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	if !b.Applies(PlaneModels) || !b.Applies(PlaneAgents) || b.Applies(PlaneTools) {
		t.Fatalf("IncludeAgentCalls token budget plane applicability wrong")
	}

	// Refused on requests budgets
	reqB := b
	reqB.Limit = Limit{Unit: UnitRequests, Amount: "10"}
	if err := reqB.Validate(); err == nil {
		t.Fatal("include_agent_calls should be refused on requests budgets")
	}

	// Matching checks identity/actor group AND provider AND model
	if reasons := b.Reasons(Facts{ActorGroups: []quotaplex.GroupRef{actorGrp}, Provider: "openai", Model: "gpt-4o"}); len(reasons) != 3 {
		t.Fatalf("expected actor group + provider + model match, got %v", reasons)
	}
	if reasons := b.Reasons(Facts{ActorGroups: []quotaplex.GroupRef{actorGrp}, Provider: "anthropic", Model: "gpt-4o"}); len(reasons) != 0 {
		t.Fatalf("wrong provider matched: %v", reasons)
	}
	if reasons := b.Reasons(Facts{ActorGroups: []quotaplex.GroupRef{actorGrp}, Provider: "openai", Model: "gpt-3.5"}); len(reasons) != 0 {
		t.Fatalf("wrong model matched: %v", reasons)
	}
	// Provider/model alone without identity selector does not match
	if reasons := b.Reasons(Facts{Provider: "openai", Model: "gpt-4o"}); len(reasons) != 0 {
		t.Fatalf("matched without identity selector: %v", reasons)
	}
}

func TestCalendarDSTValidationRejectsAnnualBlackoutSchedules(t *testing.T) {
	// C1-P1-6: day_of_month=8, reset_hour=2 in America/New_York hits Spring Forward (2026-03-08 02:00).
	b := Budget{
		ID:      "ny-dst-bad",
		Limit:   Limit{Unit: UnitRequests, Amount: "100"},
		Window:  Window{Kind: WindowCalendar, Unit: "month", TimeZone: "America/New_York", DayOfMonth: 8, ResetHour: intPtr(2)},
		Members: Members{AccessPoints: []string{"ap-1"}},
	}
	if err := b.Validate(); err == nil {
		t.Fatal("expected monthly day_of_month=8 reset_hour=2 in America/New_York to fail validation")
	}

	// Daily or Sunday reset_hour=2 in America/New_York also hits Spring Forward.
	badDaily := b
	badDaily.Window = Window{Kind: WindowCalendar, Unit: "day", TimeZone: "America/New_York", ResetHour: intPtr(2)}
	if err := badDaily.Validate(); err == nil {
		t.Fatal("expected daily reset_hour=2 in America/New_York to fail validation")
	}
	badWeekly := b
	badWeekly.Window = Window{Kind: WindowCalendar, Unit: "week", TimeZone: "America/New_York", Weekday: "sunday", ResetHour: intPtr(2)}
	if err := badWeekly.Validate(); err == nil {
		t.Fatal("expected weekly sunday reset_hour=2 in America/New_York to fail validation")
	}

	// Safe reset_hour (e.g. 6 AM) passes validation.
	good := b
	good.Window.ResetHour = intPtr(6)
	if err := good.Validate(); err != nil {
		t.Fatalf("safe monthly custom schedule failed validation: %v", err)
	}

	// Hourly calendar window in DST-observing zone (America/New_York) must fail validation,
	// whereas UTC and non-DST Asia/Tokyo succeed.
	badHourly := b
	badHourly.Window = Window{Kind: WindowCalendar, Unit: "hour", TimeZone: "America/New_York"}
	if err := badHourly.Validate(); err == nil {
		t.Fatal("expected hourly calendar window in America/New_York to fail validation")
	}
	for _, safeZone := range []string{"UTC", "Asia/Tokyo"} {
		goodHourly := b
		goodHourly.Window = Window{Kind: WindowCalendar, Unit: "hour", TimeZone: safeZone}
		if err := goodHourly.Validate(); err != nil {
			t.Fatalf("expected hourly calendar window in %s to succeed, got %v", safeZone, err)
		}
	}
}

func TestResolveStrictForPlaneFiltersBeforeOverrideGroupCompetition(t *testing.T) {
	highLLMOnly := Budget{
		ID:            "high-llm",
		Limit:         Limit{Unit: UnitCost, Currency: "USD", Amount: "10.00"},
		Window:        Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Partition:     PartitionPerPrincipal,
		OverrideGroup: "seat",
		Precedence:    100,
		Members:       Members{Principals: []string{"alice"}},
	}
	lowWithTools := Budget{
		ID:               "low-tools",
		Limit:            Limit{Unit: UnitCost, Currency: "USD", Amount: "5.00"},
		Window:           Window{Kind: WindowCalendar, Unit: "month", TimeZone: "UTC"},
		Partition:        PartitionPerPrincipal,
		OverrideGroup:    "seat",
		Precedence:       10,
		IncludeToolCalls: true,
		Members:          Members{Principals: []string{"alice"}},
	}
	tree, err := NewTree([]Budget{highLLMOnly, lowWithTools})
	if err != nil {
		t.Fatal(err)
	}
	matches, skipped, err := tree.ResolveStrictForPlane(Facts{PrincipalID: "alice"}, PlaneTools, false)
	if err != nil {
		t.Fatalf("ResolveStrictForPlane failed: %v", err)
	}
	if len(matches) != 1 || matches[0].ID != "low-tools" {
		t.Fatalf("expected low-tools to apply on mcplex, got %+v", matches)
	}
	if len(skipped) != 1 || skipped[0].ID != "high-llm" {
		t.Fatalf("expected high-llm to be skipped on mcplex, got %+v", skipped)
	}
}

func intPtr(v int) *int { return &v }

func TestCalendarDrawsAvoidsPerRequestDSTScan(t *testing.T) {
	b := Budget{
		ID:      "ny-daily",
		Limit:   Limit{Unit: UnitCost, Currency: "USD", Amount: "50.00"},
		Window:  Window{Kind: WindowCalendar, Unit: "day", TimeZone: "America/New_York", ResetHour: intPtr(6)},
		Members: Members{AccessPoints: []string{"ap-1"}},
	}
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := 0; i < 500; i++ {
		draws, err := b.Draws(6, "")
		if err != nil || len(draws) != 1 {
			t.Fatalf("Draws failed at iter %d: %v", i, err)
		}
	}
	// 500 iterations of a 39ms 4-year DST scan would take ~19.5s; without it, 500 calls take <5ms.
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("500 America/New_York Draws() calls took %v; expected fast O(1) hot-path conversion without 4-year DST scan", elapsed)
	}
}
