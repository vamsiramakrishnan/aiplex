package quotaplex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type staterightTraceStep struct {
	Scenario                string `json:"scenario"`
	Op                      string `json:"op"`
	Attempt                 string `json:"attempt,omitempty"`
	Parent                  string `json:"parent,omitempty"`
	EventID                 string `json:"event_id,omitempty"`
	Bound                   int64  `json:"bound,omitempty"`
	ActualTokens            int64  `json:"actual_tokens,omitempty"`
	ModelVersion            string `json:"model_version,omitempty"`
	RequireModelVersion     bool   `json:"require_model_version,omitempty"`
	SimulateAckCrash        bool   `json:"simulate_ack_crash,omitempty"`
	AdvanceSeconds          int64  `json:"advance_seconds,omitempty"`
	ExpectOK                bool   `json:"expect_ok"`
	ExpectAllowed           bool   `json:"expect_allowed,omitempty"`
	ExpectReason            string `json:"expect_reason,omitempty"`
	ExpectErrorKind         string `json:"expect_error_kind,omitempty"`
	ExpectState             string `json:"expect_state,omitempty"`
	ExpectFence             uint64 `json:"expect_fence,omitempty"`
	ExpectOutboxStatus      string `json:"expect_outbox_status,omitempty"`
	ExpectBudgetHeld        int64  `json:"expect_budget_held"`
	ExpectBudgetConsumed    int64  `json:"expect_budget_consumed"`
	ExpectConcurrencyActive int64  `json:"expect_concurrency_active"`
	ExpectParentRefs        int64  `json:"expect_parent_refs,omitempty"`
}

func traceErrorKind(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrDispatchClaimed):
		return "dispatch_claimed"
	case errors.Is(err, ErrInvalidTransition):
		return "invalid_transition"
	case errors.Is(err, ErrModelVersionMismatch):
		return "model_version_mismatch"
	case errors.Is(err, ErrModelVersionMissing):
		return "model_version_missing"
	case errors.Is(err, ErrRecoveryDeferred):
		return "recovery_deferred"
	case errors.Is(err, ErrConflict):
		return "conflict"
	default:
		return "other"
	}
}

func TestQuotaPlexStaterightTraceConformance(t *testing.T) {
	ctx := context.Background()
	baseNow := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)

	var steps []staterightTraceStep
	var now time.Time
	var store *terminalFailStore
	var engine *Engine
	var tokenKey string
	var concKey string
	claims := map[string]DispatchClaim{}

	resetHarness := func(scenario string) {
		now = baseNow
		policy := engineFixturePolicy(now)
		policy.Rates = nil
		policy.Concurrency[0].Limit = 1
		store = &terminalFailStore{Store: NewMemoryStore()}
		engine = engineFixture(t, policy, func() time.Time { return now }, store)
		engineActivate(t, engine, "")
		sample := engineFixtureDemand(now, "sample", 1)
		tokenKey = engineBudgetKey(t, engine, sample, "token-budget")
		plan, err := engine.policy.Resolve(sample, now)
		if err != nil {
			t.Fatal(err)
		}
		concKey = plan.Concurrency[0].Key
		claims = map[string]DispatchClaim{}
		steps = append(steps, staterightTraceStep{
			Scenario: scenario,
			Op:       "reset",
			ExpectOK: true,
		})
	}

	snapshotMetrics := func(parent string) (held, consumed, active, parentRefs int64) {
		bal, err := engine.BudgetBalance(ctx, "tenant", tokenKey)
		if err != nil {
			t.Fatal(err)
		}
		var conc concurrencyRecord
		if err := store.View(ctx, "tenant", func(tx Tx) error {
			err := tx.Get(concurrencyKind, concKey, &conc)
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var refs int64
		if parent != "" {
			info, err := engine.GetAttempt(ctx, "tenant", parent)
			if err != nil {
				t.Fatal(err)
			}
			refs = info.ConcurrencyReferences[concKey]
		}
		return bal.Held, bal.Consumed, conc.Active, refs
	}

	attemptSnapshot := func(attempt string) (string, uint64) {
		info, err := engine.GetAttempt(ctx, "tenant", attempt)
		if err != nil {
			return "", 0
		}
		return info.Decision.State, info.Claim.Fence
	}

	outboxStatus := func(eventID string) string {
		if eventID == "" {
			return ""
		}
		ack, err := engine.GetUsageAcknowledgement(ctx, "tenant", eventID)
		if err != nil {
			return ""
		}
		return ack.Status
	}

	recordAdmit := func(scenario, attempt, parent string, bound int64) Decision {
		demand := engineFixtureDemand(now, attempt, bound)
		demand.RequireModelVersion = true
		if parent != "" {
			demand.ParentAttemptIDs = []string{parent}
		}
		dec, err := engine.Admit(ctx, demand)
		held, consumed, active, refs := snapshotMetrics(parent)
		st, fence := attemptSnapshot(attempt)
		steps = append(steps, staterightTraceStep{
			Scenario:                scenario,
			Op:                      "admit",
			Attempt:                 attempt,
			Parent:                  parent,
			Bound:                   bound,
			ModelVersion:            demand.Target.ModelVersion,
			RequireModelVersion:     true,
			ExpectOK:                err == nil,
			ExpectAllowed:           dec.Allowed,
			ExpectReason:            dec.Reason,
			ExpectErrorKind:         traceErrorKind(err),
			ExpectState:             st,
			ExpectFence:             fence,
			ExpectBudgetHeld:        held,
			ExpectBudgetConsumed:    consumed,
			ExpectConcurrencyActive: active,
			ExpectParentRefs:        refs,
		})
		return dec
	}

	recordClaim := func(scenario, attempt string) {
		claim, err := engine.ClaimDispatch(ctx, "tenant", attempt)
		if err == nil {
			claims[attempt] = claim
		}
		held, consumed, active, _ := snapshotMetrics("")
		st, fence := attemptSnapshot(attempt)
		steps = append(steps, staterightTraceStep{
			Scenario:                scenario,
			Op:                      "claim_dispatch",
			Attempt:                 attempt,
			ExpectOK:                err == nil,
			ExpectErrorKind:         traceErrorKind(err),
			ExpectState:             st,
			ExpectFence:             fence,
			ExpectBudgetHeld:        held,
			ExpectBudgetConsumed:    consumed,
			ExpectConcurrencyActive: active,
		})
	}

	recordMarkUnknown := func(scenario, attempt string) {
		err := engine.MarkUnknown(ctx, claims[attempt], "upstream timeout")
		held, consumed, active, _ := snapshotMetrics("")
		st, fence := attemptSnapshot(attempt)
		steps = append(steps, staterightTraceStep{
			Scenario:                scenario,
			Op:                      "mark_unknown",
			Attempt:                 attempt,
			ExpectOK:                err == nil,
			ExpectErrorKind:         traceErrorKind(err),
			ExpectState:             st,
			ExpectFence:             fence,
			ExpectBudgetHeld:        held,
			ExpectBudgetConsumed:    consumed,
			ExpectConcurrencyActive: active,
		})
	}

	recordAbort := func(scenario, attempt string) {
		err := engine.Abort(ctx, "tenant", attempt)
		held, consumed, active, _ := snapshotMetrics("")
		st, fence := attemptSnapshot(attempt)
		steps = append(steps, staterightTraceStep{
			Scenario:                scenario,
			Op:                      "abort",
			Attempt:                 attempt,
			ExpectOK:                err == nil,
			ExpectErrorKind:         traceErrorKind(err),
			ExpectState:             st,
			ExpectFence:             fence,
			ExpectBudgetHeld:        held,
			ExpectBudgetConsumed:    consumed,
			ExpectConcurrencyActive: active,
		})
	}

	recordSettle := func(scenario, attempt, eventID string, tokens int64, modelVersion string) {
		_, err := engine.Settle(ctx, Settlement{
			TenantID:     "tenant",
			AttemptID:    attempt,
			EventID:      eventID,
			Claim:        claims[attempt],
			Usage:        Vector{"requests": 1, "tokens": tokens},
			ModelVersion: modelVersion,
		})
		held, consumed, active, _ := snapshotMetrics("")
		st, fence := attemptSnapshot(attempt)
		steps = append(steps, staterightTraceStep{
			Scenario:                scenario,
			Op:                      "settle",
			Attempt:                 attempt,
			EventID:                 eventID,
			ActualTokens:            tokens,
			ModelVersion:            modelVersion,
			ExpectOK:                err == nil,
			ExpectErrorKind:         traceErrorKind(err),
			ExpectState:             st,
			ExpectFence:             fence,
			ExpectBudgetHeld:        held,
			ExpectBudgetConsumed:    consumed,
			ExpectConcurrencyActive: active,
		})
	}

	recordEnqueue := func(scenario, attempt, eventID string, tokens int64, modelVersion string) {
		demand := engineFixtureDemand(now, attempt, 1)
		ack, err := engine.EnqueueTerminal(ctx, TerminalEvidence{
			Version:              Version,
			ProducerID:           "host/native-v1",
			ConfigurationDigest:  demand.Target.ConfigurationDigest,
			ObservedModelVersion: modelVersion,
			RequireModelVersion:  true,
			Settlement: Settlement{
				TenantID:  "tenant",
				AttemptID: attempt,
				EventID:   eventID,
				Claim:     claims[attempt],
				Usage:     Vector{"requests": 1, "tokens": tokens},
			},
		})
		held, consumed, active, _ := snapshotMetrics("")
		st, fence := attemptSnapshot(attempt)
		steps = append(steps, staterightTraceStep{
			Scenario:                scenario,
			Op:                      "enqueue_terminal",
			Attempt:                 attempt,
			EventID:                 eventID,
			ActualTokens:            tokens,
			ModelVersion:            modelVersion,
			RequireModelVersion:     true,
			ExpectOK:                err == nil,
			ExpectErrorKind:         traceErrorKind(err),
			ExpectState:             st,
			ExpectFence:             fence,
			ExpectOutboxStatus:      ack.Status,
			ExpectBudgetHeld:        held,
			ExpectBudgetConsumed:    consumed,
			ExpectConcurrencyActive: active,
		})
	}

	recordProcess := func(scenario, attempt, eventID string, crashAck bool) {
		if crashAck {
			store.failAt.Store(store.calls.Load() + 3) // lease acquire, settle, then fail ack write
		}
		_, err := engine.ProcessTerminal(ctx, "tenant", eventID)
		errKind := traceErrorKind(err)
		if crashAck && err != nil {
			errKind = "ack_lost"
		}
		held, consumed, active, _ := snapshotMetrics("")
		st, fence := attemptSnapshot(attempt)
		steps = append(steps, staterightTraceStep{
			Scenario:                scenario,
			Op:                      "process_terminal",
			Attempt:                 attempt,
			EventID:                 eventID,
			SimulateAckCrash:        crashAck,
			ExpectOK:                err == nil,
			ExpectErrorKind:         errKind,
			ExpectState:             st,
			ExpectFence:             fence,
			ExpectOutboxStatus:      outboxStatus(eventID),
			ExpectBudgetHeld:        held,
			ExpectBudgetConsumed:    consumed,
			ExpectConcurrencyActive: active,
		})
	}

	recordAdvance := func(scenario string, seconds int64) {
		now = now.Add(time.Duration(seconds) * time.Second)
		held, consumed, active, _ := snapshotMetrics("")
		steps = append(steps, staterightTraceStep{
			Scenario:                scenario,
			Op:                      "advance_clock",
			AdvanceSeconds:          seconds,
			ExpectOK:                true,
			ExpectBudgetHeld:        held,
			ExpectBudgetConsumed:    consumed,
			ExpectConcurrencyActive: active,
		})
	}

	// Scenario 1: Shared concurrency permit survives parent settlement until unknown child settles.
	const s1 = "parent_child_shared_concurrency"
	resetHarness(s1)
	if d := recordAdmit(s1, "parent", "", 10); !d.Allowed {
		t.Fatalf("parent admit: %+v", d)
	}
	recordClaim(s1, "parent")
	if d := recordAdmit(s1, "child", "parent", 10); !d.Allowed {
		t.Fatalf("child admit: %+v", d)
	}
	recordClaim(s1, "child")
	recordMarkUnknown(s1, "child")
	recordSettle(s1, "parent", "evt-parent", 6, "resolved-v1")
	if d := recordAdmit(s1, "challenger-blocked", "", 5); d.Allowed || d.Reason != "concurrency_exhausted" {
		t.Fatalf("challenger should be blocked while child holds permit: %+v", d)
	}
	recordSettle(s1, "child", "evt-child", 4, "resolved-v1")
	if d := recordAdmit(s1, "challenger-ok", "", 5); !d.Allowed {
		t.Fatalf("challenger should succeed after child settles: %+v", d)
	}

	// Scenario 2: Outbox ack crash recovery, lease deferral, and idempotent settlement.
	const s2 = "outbox_crash_recovery"
	resetHarness(s2)
	recordAdmit(s2, "a1", "", 12)
	recordClaim(s2, "a1")
	recordClaim(s2, "a1") // duplicate claim must fail with ErrDispatchClaimed
	recordEnqueue(s2, "a1", "evt-a1", 8, "resolved-v1")
	recordProcess(s2, "a1", "evt-a1", true)  // Settle commits, ack write fails
	recordProcess(s2, "a1", "evt-a1", false) // Live lease defers retry
	recordAdvance(s2, 30)
	recordProcess(s2, "a1", "evt-a1", false) // Retry converges cleanly with zero double charge

	// Scenario 3: Model version mismatch never settles and retains hold, plus abort path.
	const s3 = "model_version_mismatch_and_abort"
	resetHarness(s3)
	recordAdmit(s3, "a2", "", 10)
	recordClaim(s3, "a2")
	recordEnqueue(s3, "a2", "evt-a2", 5, "wrong-v2")
	recordProcess(s3, "a2", "evt-a2", false)
	resetHarness(s3)
	recordAdmit(s3, "a3", "", 10)
	recordAbort(s3, "a3")
	recordClaim(s3, "a3")

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, step := range steps {
		if err := enc.Encode(step); err != nil {
			t.Fatal(err)
		}
	}

	tracePath := filepath.Join("..", "..", "formal", "stateright", "traces", "quotaplex_conformance.jsonl")
	if os.Getenv("AIPLEX_STATERIGHT_WRITE_TRACE") == "1" {
		if err := os.MkdirAll(filepath.Dir(tracePath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tracePath, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}

	want, err := os.ReadFile(tracePath)
	if err != nil {
		t.Fatalf("read checked-in conformance trace %s: %v (run with AIPLEX_STATERIGHT_WRITE_TRACE=1 to regenerate)", tracePath, err)
	}
	if strings.TrimSpace(buf.String()) != strings.TrimSpace(string(want)) {
		t.Fatalf("Go QuotaPlex execution diverged from checked-in Stateright trace %s;\nrun AIPLEX_STATERIGHT_WRITE_TRACE=1 go test ./pkg/quotaplex -run TestQuotaPlexStaterightTraceConformance and verify with cargo test in formal/stateright", tracePath)
	}
}
