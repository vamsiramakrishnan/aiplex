package quotaplex

import (
	"context"
	"maps"
	"testing"
	"time"
)

func TestProvisionalUsageTakesTheBestKnownQuantity(t *testing.T) {
	const observed, estimated, unknown = UsageObserved, UsageEstimated, UsageUnknown
	meters := map[string]Meter{
		"requests": {Unit: "requests"}, "calls": {Unit: "calls"}, "usd": {Unit: "money"},
		"input": {Unit: "tokens"}, "cache": {Unit: "tokens"}, "output": {Unit: "tokens"}, "reason": {Unit: "tokens"},
	}
	// Input and cache share one ceiling, and so do output and reason.
	groups := map[string]string{"input": "in", "cache": "in", "output": "out", "reason": "out"}
	bounds := Vector{"requests": 1, "calls": 1, "usd": 900, "input": 100, "cache": 100, "output": 20, "reason": 20}
	for name, test := range map[string]struct {
		observed, estimated Vector
		groups              map[string]string
		usage               Vector
		basis               map[string]string
	}{
		"nothing known": {
			usage: Vector{"input": 0, "cache": 0, "output": 0, "reason": 0},
			basis: map[string]string{"input": unknown, "cache": unknown, "output": unknown, "reason": unknown},
		},
		"observed quantities stand": {
			observed:  Vector{"input": 60, "cache": 30, "output": 5},
			estimated: Vector{"input": 50, "output": 5},
			usage:     Vector{"input": 60, "cache": 30, "output": 5, "reason": 0},
			basis:     map[string]string{"input": observed, "cache": observed, "output": observed, "reason": unknown},
		},
		"an estimate fills gaps and raises a lower bound": {
			observed:  Vector{"output": 5},
			estimated: Vector{"input": 70, "cache": 0, "output": 9},
			usage:     Vector{"input": 70, "cache": 0, "output": 9, "reason": 0},
			basis:     map[string]string{"input": estimated, "cache": estimated, "output": estimated, "reason": unknown},
		},
		"an estimate stays within the admitted bound": {
			estimated: Vector{"input": 5000, "output": 21},
			usage:     Vector{"input": 100, "cache": 0, "output": 20, "reason": 0},
			basis:     map[string]string{"input": estimated, "cache": unknown, "output": estimated, "reason": unknown},
		},
		"an estimate stays within a shared bound": {
			observed:  Vector{"cache": 80, "output": 4},
			estimated: Vector{"input": 5000, "output": 15, "reason": 15},
			groups:    groups,
			usage:     Vector{"input": 20, "cache": 80, "output": 15, "reason": 5},
			basis:     map[string]string{"input": estimated, "cache": observed, "output": estimated, "reason": estimated},
		},
		"an observed overrun is not hidden": {
			observed:  Vector{"input": 90, "cache": 40, "output": 25},
			estimated: Vector{"input": 95, "output": 30, "reason": 3},
			groups:    groups,
			usage:     Vector{"input": 90, "cache": 40, "output": 25, "reason": 0},
			basis:     map[string]string{"input": observed, "cache": observed, "output": observed, "reason": estimated},
		},
	} {
		t.Run(name, func(t *testing.T) {
			record := attemptRecord{ObservedUsage: test.observed, EstimatedUsage: test.estimated}
			record.Demand.Bounds, record.Demand.TokenBoundGroups, record.Plan.Meters = bounds, test.groups, meters
			test.usage["requests"], test.usage["calls"] = 1, 1
			for range 5 { // map order must not matter
				usage, basis := provisionalUsage(record)
				if !maps.Equal(usage, test.usage) || !maps.Equal(basis, test.basis) {
					t.Fatalf("%v %v, want %v %v", usage, basis, test.usage, test.basis)
				}
			}
		})
	}
}

// A user who cancels every call before the provider's final report must still
// run into the spending limit.
func TestCancelledCallsReachTheSpendingLimit(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	policy := roomyPolicy(now)
	policy.Budgets[0].Limit = 100_000
	policy.Budgets[1].Limit = 1000 // of the money meter; one token costs 3/2
	engine := engineFixture(t, policy, func() time.Time { return now }, NewMemoryStore())
	engineActivate(t, engine, "")
	worker, err := NewRecovery(engine, nil)
	if err != nil {
		t.Fatal(err)
	}
	var released []string
	worker.SetAutoResolution(time.Minute, 0, func(_ context.Context, rule string) { released = append(released, rule) })

	served := 0
	for i := range 14 {
		attempt := "cancelled-" + string(rune('a'+i))
		demand := engineFixtureDemand(now, attempt, 220)
		if decision := engineAdmit(t, engine, demand); !decision.Allowed {
			if decision.Reason != "budget_exhausted" {
				t.Fatal(decision)
			}
			break
		}
		claim, err := engine.ClaimDispatch(ctx, "tenant", attempt)
		if err != nil {
			t.Fatal(err)
		}
		if err := engine.MarkUnknownWithUsage(ctx, claim, "client_disconnected", PartialUsage{Estimated: Vector{"tokens": 200}}); err != nil {
			t.Fatal(err)
		}
		served++
		now = now.Add(2 * time.Minute)
		if report := requireSweep(t, worker); report.Settled != 1 || report.Unknown.Attempts != 0 {
			t.Fatalf("%+v", report)
		}
	}
	if served != 3 || len(released) != 3 {
		t.Fatalf("%d calls of 300 each were served from a limit of 1000 (%v)", served, released)
	}
	info := requireAttempt(t, engine, "cancelled-a", "settled", "client_disconnected")
	if info.Actual["tokens"] != 200 || info.Actual["usd"] != 300 || !maps.Equal(info.UsageBasis, map[string]string{"tokens": UsageEstimated}) || info.Decision.Overrun {
		t.Fatalf("%+v", info)
	}
	for _, limit := range info.Plan.Budgets {
		balance, err := engine.BudgetBalance(ctx, "tenant", limit.Key)
		if err != nil || balance.Held != 0 || balance.Estimated != 3 {
			t.Fatalf("%+v %v", balance, err)
		}
	}
	marked := 0
	if err := engine.store.View(ctx, "tenant", func(tx Tx) error {
		marked = 0
		records, err := tx.List(ledgerKind)
		if err != nil {
			return err
		}
		for _, record := range records {
			var entry ledgerEntry
			if err := DecodeStoreValue(record.Value, &entry); err != nil {
				return err
			}
			if entry.UsageBasis["tokens"] == UsageEstimated && entry.Usage["tokens"] == 200 {
				marked++
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if marked != 3 {
		t.Fatalf("%d ledger entries say that they are estimates", marked)
	}
}

func TestEstimateFromTheDispatchIsKeptUnlessReplaced(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine, _ := openFixture(t, &now)
	for attempt, usage := range map[string]PartialUsage{
		"kept":     {},
		"replaced": {Observed: Vector{"tokens": 4}, Estimated: Vector{"tokens": 6}},
	} {
		bound := dispatchFixture(t, engine, engineFixtureDemand(now, attempt, 10), Vector{"tokens": 5})
		if err := engine.MarkUnknownWithUsage(ctx, *bound.claim, "timeout", usage); err != nil {
			t.Fatal(err)
		}
	}
	if info := requireAttempt(t, engine, "kept", "unknown", "timeout"); info.EstimatedUsage["tokens"] != 5 || info.ObservedUsage != nil {
		t.Fatalf("%+v", info)
	}
	if info := requireAttempt(t, engine, "replaced", "unknown", "timeout"); info.EstimatedUsage["tokens"] != 6 || info.ObservedUsage["tokens"] != 4 {
		t.Fatalf("%+v", info)
	}
	claim := DispatchClaim{TenantID: "tenant", AttemptID: "kept", Fence: 1}
	for _, usage := range []PartialUsage{{Observed: Vector{"tokens": -1}}, {Estimated: Vector{"tokens": -1}}} {
		if err := engine.MarkUnknownWithUsage(ctx, claim, "timeout", usage); err == nil {
			t.Fatalf("%+v accepted", usage)
		}
	}
}

// A provisional settlement ends the attempt. Usage that arrives afterwards must
// not be charged on top of it.
func TestProvisionalSettlementIsFinal(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine, worker := openFixture(t, &now)
	evidence := terminalEvidenceFixture(t, engine, now, "late", "event", 9)
	if err := engine.MarkUnknown(ctx, evidence.Settlement.Claim, "timeout"); err != nil {
		t.Fatal(err)
	}
	worker.SetAutoResolution(0, time.Hour, nil)
	now = now.Add(time.Hour)
	if report := requireSweep(t, worker); report.Settled != 1 {
		t.Fatalf("%+v", report)
	}
	if ack, err := engine.CompleteTerminal(ctx, evidence); err == nil {
		t.Fatalf("charged twice: %+v", ack)
	}
	info := requireAttempt(t, engine, "late", "settled", "timeout")
	if info.Actual["tokens"] != 0 || info.UsageBasis["tokens"] != UsageUnknown {
		t.Fatalf("%+v", info)
	}
	balance, err := engine.BudgetBalance(ctx, "tenant", terminalTokenKey(t, info))
	if err != nil || balance.Held != 0 || balance.Consumed != 0 || balance.Estimated != 1 {
		t.Fatalf("%+v %v", balance, err)
	}
	requireOpen(t, engine)
}

// Every replica looks for attempts to release. One of them does it and reports it.
func TestReleaseByAgeIsReportedOnce(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	ignore := func(string, Footprint) {}
	store := &admissionWaitStore{Store: NewMemoryStore(), before: ignore}
	engine := engineFixture(t, roomyPolicy(now), func() time.Time { return now }, store)
	engineActivate(t, engine, "")
	reported := 0
	replica := func() *Recovery {
		worker, err := NewRecovery(engine, nil)
		if err != nil {
			t.Fatal(err)
		}
		worker.SetAutoResolution(time.Minute, 0, func(context.Context, string) { reported++ })
		return worker
	}
	bound := dispatchFixture(t, engine, engineFixtureDemand(now, "stream", 10), nil)
	if err := bound.MarkUnknown(t.Context(), UnknownClientDisconnected); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	first, second := replica(), replica()
	store.before = func(string, Footprint) { // the first has decided to release it
		store.before = ignore
		if report := requireSweep(t, second); report.Settled != 1 {
			t.Errorf("%+v", report)
		}
	}
	if report := requireSweep(t, first); report.Settled != 1 || report.Unknown.Attempts != 0 || reported != 1 {
		t.Fatalf("reported %d times: %+v", reported, report)
	}
}

func TestEstimatedCountAgesOutOfARollingWindow(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine, worker := openFixture(t, &now)
	worker.SetAutoResolution(time.Minute, 0, nil)
	draw := BudgetDraw{ID: "rolling", Unit: DrawTokens, Limit: 1000, Period: Period{Kind: "rolling", Duration: 24 * time.Hour, Granularity: time.Hour}}
	requests := BudgetDraw{ID: "requests", Unit: DrawRequests, Limit: 1000, Period: drawPeriod(now)}
	for _, attempt := range []string{"first", "second"} {
		demand := engineFixtureDemand(now, attempt, 10)
		demand.Budgets = []BudgetDraw{draw, requests}
		bound := dispatchFixture(t, engine, demand, nil) // nothing known: 0 tokens
		if err := bound.MarkUnknown(ctx, "client_disconnected"); err != nil {
			t.Fatal(err)
		}
		now = now.Add(2 * time.Hour)
		requireSweep(t, worker)
	}
	balance := func(draw BudgetDraw) int64 {
		t.Helper()
		b, err := engine.DrawBalance(ctx, "tenant", draw, now)
		if err != nil || b.Held != 0 {
			t.Fatalf("%+v %v", b, err)
		}
		return b.Estimated
	}
	if got := balance(draw); got != 2 {
		t.Fatalf("%d provisional requests in the window", got)
	}
	if got := balance(requests); got != 0 {
		t.Fatal("the number of requests is certain", got)
	}
	now = now.Add(21 * time.Hour)
	if got := balance(draw); got != 1 {
		t.Fatalf("%d provisional requests after the first left the window", got)
	}
}

func TestObservedUsageIsDetachedFromTheCaller(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	engine, _ := openFixture(t, &now)
	observed := Vector{"tokens": 3}
	evidence := terminalEvidenceFixture(t, engine, now, "a", "event", 1)
	if err := engine.MarkUnknownWithObserved(ctx, evidence.Settlement.Claim, "timeout", observed); err != nil {
		t.Fatal(err)
	}
	observed["tokens"] = 99
	if info := requireAttempt(t, engine, "a", "unknown", "timeout"); info.ObservedUsage["tokens"] != 3 {
		t.Fatalf("%+v", info)
	}
}
