package quotaplex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBudgetDrawCounterIDEmptyMatchesBaseline(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	anchor := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)

	draws := []struct {
		name string
		draw BudgetDraw
		win  Window
	}{
		{
			name: "shared-fixed",
			draw: BudgetDraw{
				ID:       "team-fixed",
				Unit:     DrawTokens,
				Limit:    1000,
				Period:   Period{Kind: "fixed", Start: base.Add(-time.Hour), End: base.Add(time.Hour)},
				WindowID: "w1",
			},
			win: Window{Start: base.Add(-time.Hour), End: base.Add(time.Hour)},
		},
		{
			name: "partitioned-calendar",
			draw: BudgetDraw{
				ID:        "eng-monthly",
				Partition: "per_principal",
				ScopeKey:  "principal:alice",
				Unit:      DrawCost,
				Currency:  "USD",
				Scale:     6,
				Limit:     50_000_000,
				Period:    Period{Kind: "calendar", Anchor: anchor, CalendarUnit: "month", TimeZone: "UTC"},
			},
			win: Window{Start: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), End: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
		},
		{
			name: "rolling",
			draw: BudgetDraw{
				ID:        "rolling-5h",
				Partition: "per_actor",
				ScopeKey:  "actor:agent-1",
				WindowID:  "w5h",
				Unit:      DrawRequests,
				Limit:     100,
				Period:    Period{Kind: "rolling", Duration: 5 * time.Hour},
			},
			win: Window{Start: base.Add(-5 * time.Hour), End: base},
		},
	}

	for _, tc := range draws {
		t.Run(tc.name, func(t *testing.T) {
			if tc.draw.CounterID != "" {
				t.Fatalf("expected empty CounterID")
			}
			// Baseline lineage formula before CounterID existed: policyLineage(policyID, "tenant-budget", d.ID+"\x00"+DrawShape(d))
			wantLineage := policyLineage("pol-1", "tenant-budget", tc.draw.ID+"\x00"+DrawShape(tc.draw))
			if got := tc.draw.lineage("pol-1"); got != wantLineage {
				t.Fatalf("lineage(%q) = %q, want baseline %q", tc.draw.ID, got, wantLineage)
			}

			var parts []string
			if tc.draw.Period.Kind == "rolling" {
				parts = []string{wantLineage, "budget", "rolling"}
			} else {
				parts = []string{wantLineage, "budget", tc.win.Start.UTC().Format(time.RFC3339Nano), tc.win.End.UTC().Format(time.RFC3339Nano)}
			}
			if tc.draw.ScopeKey != "" || tc.draw.WindowID != "" {
				parts = append(parts, tc.draw.ScopeKey, tc.draw.WindowID)
			}
			wantKey := policyKey(parts...)
			if got := DrawKey("pol-1", tc.draw, tc.win); got != wantKey {
				t.Fatalf("DrawKey = %q, want baseline %q", got, wantKey)
			}

			raw, err := json.Marshal(tc.draw)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "counter_id") {
				t.Fatalf("empty CounterID must be omitted from JSON, got %s", raw)
			}
		})
	}
}

func TestBudgetDrawCounterIDValidationAndSameDemandCollision(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	p := drawPeriod(base)

	valid := BudgetDraw{
		ID:        "tier-standard",
		CounterID: "override-group:dev/monthly-1",
		Partition: "per_principal",
		ScopeKey:  "principal:alice",
		Unit:      DrawTokens,
		Limit:     100,
		Period:    p,
	}
	if err := ValidateDraw(valid); err != nil {
		t.Fatalf("ValidateDraw rejected valid CounterID with :, -, /: %v", err)
	}

	for name, badID := range map[string]string{
		"control-char": "override-group:dev\x00bad",
		"newline":      "override-group:dev\nbad",
		"del-char":     "override-group:dev\x7f",
		"invalid-utf8": "override-group:\xff",
		"too-long":     strings.Repeat("a", 1025),
	} {
		d := valid
		d.CounterID = badID
		if err := ValidateDraw(d); err == nil {
			t.Errorf("ValidateDraw accepted invalid CounterID %s", name)
		}
	}

	// Two draws with distinct IDs sharing one physical CounterID in the SAME demand must fail closed.
	d1 := valid
	d2 := valid
	d2.ID = "tier-power"
	if err := validateDraws([]BudgetDraw{d1, d2}); err == nil {
		t.Fatal("expected same-demand CounterID collision between distinct draw IDs to fail closed")
	}

	// Collision where one draw uses CounterID="" (effective ID = d.ID) and another sets CounterID=d1.ID.
	dPlain := BudgetDraw{
		ID:        "override-group:dev/monthly-1",
		Partition: "per_principal",
		ScopeKey:  "principal:alice",
		Unit:      DrawTokens,
		Limit:     100,
		Period:    p,
	}
	if err := validateDraws([]BudgetDraw{dPlain, d2}); err == nil {
		t.Fatal("expected same-demand collision between ID and another draw's CounterID to fail closed")
	}

	// Engine.Admit must reject the same-demand CounterID collision too.
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))
	dem := engineFixtureDemand(base, "collide-1", 10)
	dem.Budgets = []BudgetDraw{d1, d2}
	if _, err := e.Admit(context.Background(), dem); err == nil {
		t.Fatal("Engine.Admit accepted same-demand CounterID collision")
	}

	// Same CounterID across different ScopeKeys or different WindowIDs in one demand is allowed.
	dOtherUser := d2
	dOtherUser.ScopeKey = "principal:bob"
	if err := validateDraws([]BudgetDraw{d1, dOtherUser}); err != nil {
		t.Fatalf("same CounterID across different ScopeKeys must be allowed: %v", err)
	}
	dW1 := d1
	dW1.WindowID = "daily"
	dW2 := d2
	dW2.WindowID = "monthly"
	if err := validateDraws([]BudgetDraw{dW1, dW2}); err != nil {
		t.Fatalf("same CounterID across different WindowIDs must be allowed: %v", err)
	}
}

func TestBudgetDrawCounterIDReplayIdentity(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))
	p := drawPeriod(base)

	dem := engineFixtureDemand(base, "replay-counter-id", 10)
	dem.Budgets = []BudgetDraw{{
		ID:        "tier-standard",
		CounterID: "override-group:g1",
		Partition: "per_principal",
		ScopeKey:  "principal:alice",
		Unit:      DrawTokens,
		Limit:     100,
		Period:    p,
	}}
	dec := engineAdmit(t, e, dem)
	if !dec.Allowed {
		t.Fatalf("initial admit failed: %+v", dec)
	}

	// Identical replay succeeds.
	replayDec := engineAdmit(t, e, dem)
	if !replayDec.Allowed || replayDec.AttemptID != dec.AttemptID {
		t.Fatalf("identical replay failed: %+v", replayDec)
	}

	// Changing CounterID with same AttemptID must conflict.
	demChanged := dem
	demChanged.Budgets = []BudgetDraw{{
		ID:        "tier-standard",
		CounterID: "override-group:g2",
		Partition: "per_principal",
		ScopeKey:  "principal:alice",
		Unit:      DrawTokens,
		Limit:     100,
		Period:    p,
	}}
	if _, err := e.Admit(context.Background(), demChanged); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict when CounterID changes on replay, got %v", err)
	}
}

func TestBudgetDrawSharedCounterAcrossTierUpgradeAndPrincipalIsolation(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))
	p := drawPeriod(base)

	tierStandardAlice := BudgetDraw{
		ID:        "tier-standard",
		CounterID: "override-group:dev-monthly",
		Partition: "per_principal",
		ScopeKey:  "principal:alice",
		Unit:      DrawTokens,
		Limit:     50,
		Period:    p,
	}
	tierPowerAlice := BudgetDraw{
		ID:        "tier-power",
		CounterID: "override-group:dev-monthly",
		Partition: "per_principal",
		ScopeKey:  "principal:alice",
		Unit:      DrawTokens,
		Limit:     150,
		Period:    p,
	}
	tierPowerBob := BudgetDraw{
		ID:        "tier-power",
		CounterID: "override-group:dev-monthly",
		Partition: "per_principal",
		ScopeKey:  "principal:bob",
		Unit:      DrawTokens,
		Limit:     150,
		Period:    p,
	}

	makeDemand := func(attempt, principal string, tokens int64, draw BudgetDraw) Demand {
		dem := engineFixtureDemand(base, attempt, tokens)
		dem.Context.PrincipalID = principal
		dem.Principal.ID = principal
		dem.Principal.Membership.SubjectID = principal
		dem.Budgets = []BudgetDraw{draw}
		return dem
	}

	// Step 1: Alice admits & settles 40 on tier-standard (Limit: 50).
	d1 := makeDemand("alice-1", "alice", 40, tierStandardAlice)
	if dec := engineAdmit(t, e, d1); !dec.Allowed {
		t.Fatalf("alice-1 admit failed: %+v", dec)
	}
	drawSettle(t, e, d1, Vector{"requests": 1, "tokens": 40}, "ev-alice-1")

	balStd, err := e.DrawBalance(context.Background(), "tenant", tierStandardAlice, base)
	if err != nil || balStd.Consumed != 40 || balStd.Available != 10 {
		t.Fatalf("standard balance mismatch: %+v err=%v", balStd, err)
	}

	// Step 2: Alice upgrades to tier-power (Limit: 150) sharing the same CounterID.
	balPwr, err := e.DrawBalance(context.Background(), "tenant", tierPowerAlice, base)
	if err != nil || balPwr.Consumed != 40 || balPwr.Available != 110 || balPwr.Key != balStd.Key {
		t.Fatalf("upgraded tier balance mismatch: %+v (std=%+v) err=%v", balPwr, balStd, err)
	}

	// Admitting 120 must FAIL (40 already consumed, only 110 available out of 150) and name tier-power.
	decTooMuch := engineAdmit(t, e, makeDemand("alice-2-deny", "alice", 120, tierPowerAlice))
	if decTooMuch.Allowed || decTooMuch.Reason != ReasonBudgetExhausted || decTooMuch.BudgetID != "tier-power" {
		t.Fatalf("expected exhaustion naming tier-power, got %+v", decTooMuch)
	}

	// Admitting 110 must SUCCEED.
	d3 := makeDemand("alice-3-ok", "alice", 110, tierPowerAlice)
	if dec := engineAdmit(t, e, d3); !dec.Allowed {
		t.Fatalf("alice-3 admit 110 failed: %+v", dec)
	}
	drawSettle(t, e, d3, Vector{"requests": 1, "tokens": 110}, "ev-alice-3")

	balAfter, err := e.DrawBalance(context.Background(), "tenant", tierPowerAlice, base)
	if err != nil || balAfter.Consumed != 150 || balAfter.Available != 0 {
		t.Fatalf("alice final balance mismatch: %+v err=%v", balAfter, err)
	}

	// Step 3: Bob stays completely isolated (Available: 150).
	balBob, err := e.DrawBalance(context.Background(), "tenant", tierPowerBob, base)
	if err != nil || balBob.Consumed != 0 || balBob.Available != 150 || balBob.Key == balPwr.Key {
		t.Fatalf("bob isolation broken: %+v err=%v", balBob, err)
	}
	dBob := makeDemand("bob-1", "bob", 150, tierPowerBob)
	if dec := engineAdmit(t, e, dBob); !dec.Allowed {
		t.Fatalf("bob should be allowed 150 independently of alice: %+v", dec)
	}
}

func TestBudgetDrawSharedCounterConcurrentAdmissionsRace(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))
	p := drawPeriod(base)

	drawA := BudgetDraw{
		ID:        "tier-a",
		CounterID: "override-group:race-shared",
		Partition: "per_principal",
		ScopeKey:  "principal:alice",
		Unit:      DrawTokens,
		Limit:     300,
		Period:    p,
	}
	drawB := BudgetDraw{
		ID:        "tier-b",
		CounterID: "override-group:race-shared",
		Partition: "per_principal",
		ScopeKey:  "principal:alice",
		Unit:      DrawTokens,
		Limit:     300,
		Period:    p,
	}

	var admitted atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			dr := drawA
			if i%2 == 1 {
				dr = drawB
			}
			dem := engineFixtureDemand(base, fmt.Sprintf("race-%02d", i), 50)
			dem.Budgets = []BudgetDraw{dr}
			dec, err := e.Admit(context.Background(), dem)
			if err == nil && dec.Allowed {
				admitted.Add(1)
			}
		}(i)
	}
	wg.Wait()

	bal, err := e.DrawBalance(context.Background(), "tenant", drawA, base)
	if err != nil {
		t.Fatal(err)
	}
	if admitted.Load() != 6 || bal.Held != 300 || bal.Available != 0 {
		t.Fatalf("concurrent shared CounterID exceeded limit: admitted=%d bal=%+v", admitted.Load(), bal)
	}
}

func TestBudgetDrawCounterIDCostAndThresholds(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var now atomic.Int64
	now.Store(base.UnixNano())
	e := drawEngine(t, &now, drawPolicy(base))
	p := drawPeriod(base)

	// In drawPolicy, 1 token = 3/2 micro-USD. 200 tokens = 300 micro-USD.
	std := BudgetDraw{
		ID:         "cost-std",
		CounterID:  "override-group:cost-monthly",
		Partition:  "per_principal",
		ScopeKey:   "principal:alice",
		Unit:       DrawCost,
		Currency:   "USD",
		Scale:      6,
		Limit:      500,
		Period:     p,
		Thresholds: []int{50, 100},
	}
	pwr := std
	pwr.ID = "cost-pwr"
	pwr.Limit = 1000

	d1 := engineFixtureDemand(base, "cost-1", 200)
	d1.Budgets = []BudgetDraw{std}
	if dec := engineAdmit(t, e, d1); !dec.Allowed {
		t.Fatalf("cost-1 admit failed: %+v", dec)
	}
	drawSettle(t, e, d1, Vector{"requests": 1, "tokens": 200}, "ev-cost-1")

	bal, err := e.DrawBalance(context.Background(), "tenant", pwr, base)
	if err != nil || bal.Consumed != 300 || bal.Available != 700 || len(bal.Crossed) != 1 || bal.Crossed[0].Percent != 50 {
		t.Fatalf("cost tier upgrade balance mismatch: %+v err=%v", bal, err)
	}
}
