package accounting

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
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
	err := lease.Finish(ctx, execution.Result{StatusCode: 200, OutputTextBytes: 4, CallerGone: true})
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
	if err := lease.Finish(ctx, execution.Result{OutputTextBytes: 100}); !errors.Is(err, quotaplex.ErrTerminalEvidenceRequired) {
		t.Fatal(err)
	}
	info, err := cfg.Engine.GetAttempt(ctx, "tenant", "attempt")
	if err != nil || !maps.Equal(info.ObservedUsage, quotaplex.Vector{"work": 2}) || len(info.EstimatedUsage) != 0 {
		t.Fatalf("%+v %v", info, err)
	}
}

// Only a call that the provider ended is over. One that was given up here may still run
// there, and then it counts among the open calls.
func TestFinishSaysWhoEndedTheCall(t *testing.T) {
	for name, test := range map[string]struct {
		result execution.Result
		reason string
	}{
		"error status":           {execution.Result{StatusCode: 503, ResponseComplete: true}, quotaplex.UnknownProviderEnded},
		"answer without usage":   {execution.Result{StatusCode: 200, ResponseComplete: true}, quotaplex.UnknownProviderEnded},
		"error in the stream":    {execution.Result{StatusCode: 200, ResponseComplete: true, Err: errors.New("the provider's error")}, quotaplex.UnknownProviderEnded},
		"no valid tool answer":   {execution.Result{StatusCode: 200, Err: fmt.Errorf("tool: %w", execution.ErrEndedByUpstream)}, quotaplex.UnknownProviderEnded},
		"stream broke off":       {execution.Result{StatusCode: 200, Err: &execution.UpstreamError{Phase: execution.PhaseBody, Err: io.ErrUnexpectedEOF}}, quotaplex.UnknownProviderEnded},
		"connection lost":        {execution.Result{Err: &execution.UpstreamError{Phase: execution.PhaseHeaders, Err: io.EOF}}, quotaplex.UnknownProviderEnded},
		"time limit":             {execution.Result{Err: &execution.UpstreamError{Phase: execution.PhaseHeaders, TimedOut: true}}, usageUnavailable},
		"answer refused here":    {execution.Result{StatusCode: 200, Err: errors.New("too large")}, usageUnavailable},
		"caller left":            {execution.Result{StatusCode: 200, CallerGone: true, Err: &execution.UpstreamError{Phase: execution.PhaseBody, Err: context.Canceled}}, quotaplex.UnknownClientDisconnected},
		"caller left at the end": {execution.Result{StatusCode: 200, CallerGone: true, ResponseComplete: true}, quotaplex.UnknownProviderEnded},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, _ := accountingFixture(t)
			lease := admitFixture(t, cfg)
			if err := lease.BeforeDispatch(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := lease.Finish(t.Context(), test.result); !errors.Is(err, quotaplex.ErrTerminalEvidenceRequired) {
				t.Fatal(err)
			}
			info, err := cfg.Engine.GetAttempt(t.Context(), "tenant", cfg.Demand.AttemptID)
			if err != nil || info.Decision.State != "unknown" || info.UnknownReason != test.reason {
				t.Fatalf("%s %q %v, want the reason %q", info.Decision.State, info.UnknownReason, err, test.reason)
			}
		})
	}
}

// A complete answer may be delivered without its usage, but only once the attempt
// is recorded as unknown and its model version does not speak against it.
func TestFinishCompleteWithoutUsage(t *testing.T) {
	const pinned = "model-1"
	complete := execution.Result{StatusCode: 200, ResponseComplete: true}
	for _, test := range []struct {
		name        string
		policy      func(*UsagePolicy)
		observed    string
		result      execution.Result
		storeDown   bool
		settled     bool
		deliverable bool
		code        string
	}{
		{name: "complete", result: complete, deliverable: true},
		{name: "pinned version answered", observed: pinned, result: complete, deliverable: true},
		{name: "another version answered", observed: "model-2", result: complete},
		{name: "strict without a version", policy: func(p *UsagePolicy) { p.Strict = true }, result: complete},
		{name: "strict with the version of the target", policy: func(p *UsagePolicy) { p.Strict, p.FallbackModelVersion = true, pinned }, result: complete, deliverable: true},
		{name: "broken off", result: execution.Result{StatusCode: 200, Err: errors.New("cut")}},
		{name: "not known to be complete", result: execution.Result{StatusCode: 200}},
		{name: "refused although complete", result: execution.Result{StatusCode: 200, ResponseComplete: true, Err: errors.New("contradictory usage")}},
		{name: "not recorded", result: complete, storeDown: true, code: "QUOTA_UNKNOWN_UNACKNOWLEDGED"},
		{name: "request count", policy: func(p *UsagePolicy) {
			p.Mode, p.Meters = RequestCount, map[string]string{"requests": "work"}
		}, result: complete, settled: true},
		{name: "batch", policy: func(p *UsagePolicy) { p.Mode = AsyncBatch }, result: complete},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			cfg, store := accountingFixture(t)
			cfg.Policy.ModelVersion = pinned
			if test.policy != nil {
				test.policy(&cfg.Policy)
			}
			cfg.Demand.Target.ModelVersion, cfg.Demand.RequireModelVersion = pinned, cfg.Policy.Strict
			lease := admitFixture(t, cfg)
			if err := lease.BeforeDispatch(ctx); err != nil {
				t.Fatal(err)
			}
			if test.observed != "" {
				// Another version is refused here already. Finish must not forget it.
				err := lease.Observe(ctx, execution.Observation{Source: "upstream", ModelVersion: test.observed})
				if (err == nil) != (test.observed == pinned) {
					t.Fatalf("Observe = %v", err)
				}
			}
			if test.storeDown {
				store.failCreate = "ledger"
			}
			err := lease.Finish(ctx, test.result)
			if test.settled {
				if err != nil || balance(t, cfg).Consumed != 1 {
					t.Fatalf("a request count needs no usage: %v, %+v", err, balance(t, cfg))
				}
				return
			}
			if errors.Is(err, execution.ErrUsageUnresolved) != test.deliverable {
				t.Fatalf("Finish = %v, deliverable %t", err, test.deliverable)
			}
			if test.code != "" {
				var refused *execution.StatusError
				if !errors.As(err, &refused) || refused.Code != test.code {
					t.Fatalf("Finish = %v, want %s", err, test.code)
				}
				return
			}
			if !errors.Is(err, quotaplex.ErrTerminalEvidenceRequired) {
				t.Fatalf("Finish = %v", err)
			}
			info, err := cfg.Engine.GetAttempt(ctx, "tenant", cfg.Demand.AttemptID)
			if err != nil || info.Decision.State != "unknown" {
				t.Fatalf("%+v %v", info, err)
			}
			if got := balance(t, cfg); got.Held != 4 || got.Consumed != 0 {
				t.Fatalf("the hold did not stay: %+v", got)
			}
		})
	}
}

// A final report that lacks a metered figure settles nothing, since a missing figure
// is not zero. The others still count: here one of them disproves the bound.
func TestFinalReportWithoutAMeteredFigure(t *testing.T) {
	ctx := t.Context()
	cfg, _ := accountingFixture(t)
	cfg.Policy.Strict, cfg.Policy.ModelVersion, cfg.Policy.FallbackModelVersion = true, "model-1", "model-1"
	cfg.Demand.Target.ModelVersion, cfg.Demand.RequireModelVersion = "model-1", true
	cfg.Policy.ExceedsNativeBounds = func(native map[string]int64) bool { return native["other"] > 5 }
	var quarantined []string
	cfg.Quarantine = func(_ context.Context, _, reason string) error {
		quarantined = append(quarantined, reason)
		return nil
	}
	lease := admitFixture(t, cfg)
	if err := lease.BeforeDispatch(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lease.Observe(ctx, execution.Observation{Source: "upstream", Counters: map[string]int64{"other": 7}, Cumulative: true, Terminal: true}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Finish(ctx, execution.Result{StatusCode: 200, ResponseComplete: true, Terminal: true}); !errors.Is(err, execution.ErrUsageUnresolved) {
		t.Fatalf("Finish = %v", err)
	}
	info, err := cfg.Engine.GetAttempt(ctx, "tenant", cfg.Demand.AttemptID)
	if got := balance(t, cfg); err != nil || info.Decision.State != "unknown" || got.Held != 4 || got.Consumed != 0 {
		t.Fatalf("%+v %+v %v", info.Decision, got, err)
	}
	if !slices.Equal(quarantined, []string{"exposure_bound_exceeded"}) {
		t.Fatalf("quarantined %q", quarantined)
	}
}

// A quota that counts requests needs no figure of the report.
func TestFinalReportSettlesARequestCount(t *testing.T) {
	cfg, _ := accountingFixture(t)
	cfg.Policy.Mode, cfg.Policy.Meters = RequestCount, map[string]string{"tool_calls": "work"}
	lease := admitFixture(t, cfg)
	if err := lease.BeforeDispatch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := lease.Observe(t.Context(), execution.Observation{Source: "upstream", Counters: map[string]int64{"other": 7}, Terminal: true}); err != nil {
		t.Fatal(err)
	}
	if got := balance(t, cfg); got.Held != 0 || got.Consumed != 1 {
		t.Fatalf("%+v", got)
	}
}
