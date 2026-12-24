package accounting

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

// The policy callback speaks the provider's counters. The estimate of the request
// is stored with the claim, before anything can be lost, and the end of the call
// adds what arrived.
func TestPartialUsageIsKeptInPolicyMeters(t *testing.T) {
	cfg, _ := accountingFixture(t)
	cfg.Demand.Bounds = quotaplex.Vector{"work": 9}
	cfg.Policy.Partial = func(interim map[string]int64, text int64) (observed, estimated map[string]int64) {
		return map[string]int64{"native_work": interim["reported_work"], "unmetered": 5}, map[string]int64{"native_work": 3 + text}
	}
	ctx := context.Background()
	lease := admitFixture(t, cfg)
	if err := lease.BeforeDispatch(ctx); err != nil {
		t.Fatal(err)
	}
	attempt := func() quotaplex.AttemptInfo {
		t.Helper()
		info, err := cfg.Engine.GetAttempt(ctx, "tenant", "attempt")
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	if info := attempt(); info.Decision.State != "dispatching" || !maps.Equal(info.EstimatedUsage, quotaplex.Vector{"work": 3}) || len(info.ObservedUsage) != 0 {
		t.Fatalf("%+v", info)
	}

	// The profile is not strict. Its reports are kept all the same, except one that
	// goes back or is no running total.
	for _, observation := range []execution.Observation{
		{Counters: map[string]int64{"reported_work": 1}, Cumulative: true},
		{Counters: map[string]int64{"reported_work": 2}, Cumulative: true},
		{Counters: map[string]int64{"reported_work": 1}, Cumulative: true},
		{Counters: map[string]int64{"reported_work": 8}},
	} {
		observation.Source = "upstream"
		if err := lease.Observe(ctx, observation); err != nil {
			t.Fatal(err)
		}
	}
	err := lease.Finish(ctx, execution.Result{StatusCode: 200, OutputText: 4, Err: context.Canceled})
	if !errors.Is(err, quotaplex.ErrTerminalEvidenceRequired) {
		t.Fatal(err)
	}
	info := attempt()
	if info.Decision.State != "unknown" || info.UnknownReason != "client_disconnected" || !maps.Equal(info.ObservedUsage, quotaplex.Vector{"work": 2}) || !maps.Equal(info.EstimatedUsage, quotaplex.Vector{"work": 7}) {
		t.Fatalf("%+v", info)
	}
	if got := balance(t, cfg); got.Held != 9 || got.Consumed != 0 {
		t.Fatalf("an estimate must not settle anything by itself: %+v", got)
	}
}

// Without the callback the reported counters stand as they are.
func TestReportedCountersWithoutPartialPolicy(t *testing.T) {
	cfg, _ := accountingFixture(t)
	ctx := context.Background()
	lease := admitFixture(t, cfg)
	if err := lease.BeforeDispatch(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lease.Observe(ctx, execution.Observation{Source: "upstream", Counters: map[string]int64{"native_work": 2, "other": 7}, Cumulative: true}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Finish(ctx, execution.Result{OutputText: 100}); !errors.Is(err, quotaplex.ErrTerminalEvidenceRequired) {
		t.Fatal(err)
	}
	info, err := cfg.Engine.GetAttempt(ctx, "tenant", "attempt")
	if err != nil || !maps.Equal(info.ObservedUsage, quotaplex.Vector{"work": 2}) || len(info.EstimatedUsage) != 0 {
		t.Fatalf("%+v %v", info, err)
	}
}
