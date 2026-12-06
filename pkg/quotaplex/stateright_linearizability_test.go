package quotaplex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

type linHistoryRecorder struct {
	mu  sync.Mutex
	seq uint64
	buf bytes.Buffer
	enc *json.Encoder
}

func newLinHistoryRecorder() *linHistoryRecorder {
	r := &linHistoryRecorder{}
	r.enc = json.NewEncoder(&r.buf)
	r.enc.SetEscapeHTML(false)
	return r
}

func (r *linHistoryRecorder) writeConfig(scenario string, lenderLimit, borrowerLimit, protectedFloor, loanMaxAmount int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.enc.Encode(map[string]any{
		"kind":            "config",
		"scenario":        scenario,
		"lender_limit":    lenderLimit,
		"borrower_limit":  borrowerLimit,
		"protected_floor": protectedFloor,
		"loan_max_amount": loanMaxAmount,
	}); err != nil {
		panic(err)
	}
}

func (r *linHistoryRecorder) invoke(threadID uint64, op map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	if err := r.enc.Encode(map[string]any{
		"kind":      "invoke",
		"seq":       r.seq,
		"thread_id": threadID,
		"op":        op,
	}); err != nil {
		panic(err)
	}
}

func (r *linHistoryRecorder) ret(threadID uint64, ret map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	if err := r.enc.Encode(map[string]any{
		"kind":      "return",
		"seq":       r.seq,
		"thread_id": threadID,
		"ret":       ret,
	}); err != nil {
		panic(err)
	}
}

func linErrorKind(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrConflict):
		return "conflict"
	case errors.Is(err, ErrDenied):
		return "denied"
	case errors.Is(err, ErrDispatchClaimed):
		return "dispatch_claimed"
	case errors.Is(err, ErrInvalidTransition):
		return "invalid_transition"
	case errors.Is(err, ErrTransactionLimit):
		return "transaction_limit"
	default:
		return "other"
	}
}

func (r *linHistoryRecorder) callAdmit(ctx context.Context, engine *Engine, threadID uint64, now time.Time, attemptID, account string, bound int64) (Decision, error) {
	demand := loanFixtureDemand(now, attemptID, account, bound)
	r.invoke(threadID, map[string]any{
		"type":       "admit",
		"attempt_id": attemptID,
		"account":    account,
		"bound":      bound,
	})
	dec, err := engine.Admit(ctx, demand)
	if err != nil {
		r.ret(threadID, map[string]any{
			"type":  "admit",
			"ok":    false,
			"error": linErrorKind(err),
		})
		return dec, err
	}
	r.ret(threadID, map[string]any{
		"type":    "admit",
		"ok":      true,
		"allowed": dec.Allowed,
		"state":   dec.State,
		"reason":  dec.Reason,
	})
	return dec, nil
}

func (r *linHistoryRecorder) callClaimDispatch(ctx context.Context, engine *Engine, threadID uint64, attemptID string) (DispatchClaim, error) {
	r.invoke(threadID, map[string]any{
		"type":       "claim_dispatch",
		"attempt_id": attemptID,
	})
	claim, err := engine.ClaimDispatch(ctx, "tenant", attemptID)
	if err != nil {
		r.ret(threadID, map[string]any{
			"type":  "claim_dispatch",
			"ok":    false,
			"error": linErrorKind(err),
		})
		return claim, err
	}
	r.ret(threadID, map[string]any{
		"type":  "claim_dispatch",
		"ok":    true,
		"fence": claim.Fence,
	})
	return claim, nil
}

func (r *linHistoryRecorder) callSettle(ctx context.Context, engine *Engine, threadID uint64, attemptID, eventID string, fence uint64, actualTokens int64) (Decision, error) {
	r.invoke(threadID, map[string]any{
		"type":          "settle",
		"attempt_id":    attemptID,
		"event_id":      eventID,
		"fence":         fence,
		"actual_tokens": actualTokens,
	})
	dec, err := engine.Settle(ctx, Settlement{
		TenantID:     "tenant",
		AttemptID:    attemptID,
		EventID:      eventID,
		Claim:        DispatchClaim{TenantID: "tenant", AttemptID: attemptID, Fence: fence},
		Usage:        Vector{"requests": 1, "tokens": actualTokens},
		ModelVersion: "resolved-v1",
	})
	if err != nil {
		r.ret(threadID, map[string]any{
			"type":  "settle",
			"ok":    false,
			"error": linErrorKind(err),
		})
		return dec, err
	}
	r.ret(threadID, map[string]any{
		"type":    "settle",
		"ok":      true,
		"allowed": dec.Allowed,
		"state":   dec.State,
		"reason":  dec.Reason,
	})
	return dec, nil
}

func (r *linHistoryRecorder) callAbort(ctx context.Context, engine *Engine, threadID uint64, attemptID string) error {
	r.invoke(threadID, map[string]any{
		"type":       "abort",
		"attempt_id": attemptID,
	})
	err := engine.Abort(ctx, "tenant", attemptID)
	if err != nil {
		r.ret(threadID, map[string]any{
			"type":  "abort",
			"ok":    false,
			"error": linErrorKind(err),
		})
		return err
	}
	r.ret(threadID, map[string]any{
		"type": "abort",
		"ok":   true,
	})
	return nil
}

func (r *linHistoryRecorder) callGrantLoan(ctx context.Context, engine *Engine, threadID uint64, loanID string, amount int64, expiresAt time.Time) (LoanInfo, error) {
	r.invoke(threadID, map[string]any{
		"type":    "grant_loan",
		"loan_id": loanID,
		"amount":  amount,
	})
	info, err := engine.GrantLoan(ctx, LoanRequest{
		TenantID:  "tenant",
		ID:        loanID,
		RuleID:    "lend",
		Amount:    amount,
		ExpiresAt: expiresAt,
	})
	if err != nil {
		r.ret(threadID, map[string]any{
			"type":  "grant_loan",
			"ok":    false,
			"error": linErrorKind(err),
		})
		return info, err
	}
	r.ret(threadID, map[string]any{
		"type":        "grant_loan",
		"ok":          true,
		"amount":      info.Request.Amount,
		"returned":    info.Returned,
		"outstanding": info.Outstanding,
		"state":       info.State,
	})
	return info, nil
}

func (r *linHistoryRecorder) callReturnUnusedLoan(ctx context.Context, engine *Engine, threadID uint64, loanID string) (LoanInfo, error) {
	r.invoke(threadID, map[string]any{
		"type":    "return_unused_loan",
		"loan_id": loanID,
	})
	info, err := engine.ReturnUnusedLoan(ctx, "tenant", loanID)
	if err != nil {
		r.ret(threadID, map[string]any{
			"type":  "return_unused_loan",
			"ok":    false,
			"error": linErrorKind(err),
		})
		return info, err
	}
	r.ret(threadID, map[string]any{
		"type":        "return_unused_loan",
		"ok":          true,
		"amount":      info.Request.Amount,
		"returned":    info.Returned,
		"outstanding": info.Outstanding,
		"state":       info.State,
	})
	return info, nil
}

func (r *linHistoryRecorder) callBudgetBalance(ctx context.Context, engine *Engine, threadID uint64, account, budgetKey string) (BudgetBalance, error) {
	r.invoke(threadID, map[string]any{
		"type":    "budget_balance",
		"account": account,
	})
	bal, err := engine.BudgetBalance(ctx, "tenant", budgetKey)
	if err != nil {
		r.ret(threadID, map[string]any{
			"type":  "budget_balance",
			"ok":    false,
			"error": linErrorKind(err),
		})
		return bal, err
	}
	r.ret(threadID, map[string]any{
		"type":      "budget_balance",
		"ok":        true,
		"limit":     bal.Limit,
		"held":      bal.Held,
		"consumed":  bal.Consumed,
		"credited":  bal.Credited,
		"debited":   bal.Debited,
		"available": bal.Available,
	})
	return bal, nil
}

func linTestPolicy(now time.Time) Policy {
	return Policy{
		Version:     Version,
		TenantID:    "tenant",
		ID:          "lin-policy",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]Meter{
			"tokens":   {ID: "tokens", Unit: "tokens"},
			"requests": {ID: "requests", Unit: "requests"},
		},
		Accounts: []Account{
			{ID: "lender", TenantWide: true},
			{ID: "borrower", TenantWide: true},
		},
		Budgets: []BudgetRule{
			{
				ID:      "lender-budget",
				Scope:   Scope{Kind: "account", ID: "lender"},
				MeterID: "tokens",
				Limit:   10,
				Period:  Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(23 * time.Hour)},
			},
			{
				ID:      "borrower-budget",
				Scope:   Scope{Kind: "account", ID: "borrower"},
				MeterID: "tokens",
				Limit:   2,
				Period:  Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(23 * time.Hour)},
			},
		},
		Sharing: []LoanRule{
			{
				ID:             "lend",
				LenderRuleID:   "lender-budget",
				BorrowerRuleID: "borrower-budget",
				MaxAmount:      6,
				ProtectedFloor: 2,
				MaxDuration:    time.Hour,
			},
		},
	}
}

func runConcurrentPhase(fns ...func()) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(len(fns))
	for _, fn := range fns {
		go func(f func()) {
			defer wg.Done()
			<-start
			f()
		}(fn)
	}
	close(start)
	wg.Wait()
}

func validateRecordedHistoryStructure(t *testing.T, raw []byte) {
	t.Helper()
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	inFlight := map[uint64]bool{}
	configs := 0
	invokes := 0
	returns := 0
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev struct {
			Kind     string `json:"kind"`
			ThreadID uint64 `json:"thread_id"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatalf("invalid history JSONL line %q: %v", string(line), err)
		}
		switch ev.Kind {
		case "config":
			for tid, busy := range inFlight {
				if busy {
					t.Fatalf("thread %d left in-flight across scenario boundary", tid)
				}
			}
			configs++
		case "invoke":
			if inFlight[ev.ThreadID] {
				t.Fatalf("thread %d invoked while already in-flight", ev.ThreadID)
			}
			inFlight[ev.ThreadID] = true
			invokes++
		case "return":
			if !inFlight[ev.ThreadID] {
				t.Fatalf("thread %d returned without in-flight invoke", ev.ThreadID)
			}
			inFlight[ev.ThreadID] = false
			returns++
		default:
			t.Fatalf("unexpected history event kind %q", ev.Kind)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if configs < 2 || invokes == 0 || invokes != returns {
		t.Fatalf("unexpected history counts: configs=%d invokes=%d returns=%d", configs, invokes, returns)
	}
}

func TestQuotaPlexMemoryStoreLinearizability(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	rec := newLinHistoryRecorder()

	// Scenario 1: Concurrent GrantLoan, Admit, ClaimDispatch race, Settle race, Abort race, ReturnUnusedLoan, BudgetBalance.
	{
		store := NewMemoryStore()
		engine := engineFixture(t, linTestPolicy(now), func() time.Time { return now }, store)
		engineActivate(t, engine, "")
		lenderKey := engineBudgetKey(t, engine, loanFixtureDemand(now, "key-l", "lender", 1), "lender-budget")
		borrowerKey := engineBudgetKey(t, engine, loanFixtureDemand(now, "key-b", "borrower", 1), "borrower-budget")
		rec.writeConfig("memory_loans_and_lifecycle", 10, 2, 2, 6)

		runConcurrentPhase(
			func() { _, _ = rec.callGrantLoan(ctx, engine, 1, "loan-1", 4, now.Add(30*time.Minute)) },
			func() { _, _ = rec.callAdmit(ctx, engine, 2, now, "l-att-1", "lender", 4) },
			func() { _, _ = rec.callAdmit(ctx, engine, 3, now, "b-att-1", "borrower", 4) },
			func() { _, _ = rec.callBudgetBalance(ctx, engine, 4, "borrower", borrowerKey) },
		)

		runConcurrentPhase(
			func() { _, _ = rec.callClaimDispatch(ctx, engine, 1, "l-att-1") },
			func() { _, _ = rec.callClaimDispatch(ctx, engine, 2, "l-att-1") },
			func() { _, _ = rec.callSettle(ctx, engine, 3, "l-att-1", "evt-l1", 1, 3) },
			func() { _, _ = rec.callAdmit(ctx, engine, 4, now, "b-att-2", "borrower", 2) },
			func() { _, _ = rec.callGrantLoan(ctx, engine, 5, "loan-2", 3, now.Add(30*time.Minute)) },
		)

		runConcurrentPhase(
			func() { _ = rec.callAbort(ctx, engine, 1, "b-att-2") },
			func() { _, _ = rec.callClaimDispatch(ctx, engine, 2, "b-att-2") },
			func() { _, _ = rec.callReturnUnusedLoan(ctx, engine, 3, "loan-1") },
			func() { _, _ = rec.callBudgetBalance(ctx, engine, 4, "lender", lenderKey) },
		)

		runConcurrentPhase(
			func() { _, _ = rec.callSettle(ctx, engine, 1, "l-att-1", "evt-l1", 1, 3) },
			func() { _, _ = rec.callReturnUnusedLoan(ctx, engine, 2, "loan-1") },
			func() { _, _ = rec.callBudgetBalance(ctx, engine, 3, "borrower", borrowerKey) },
		)

		lBal := loanBalance(t, engine, lenderKey)
		bBal := loanBalance(t, engine, borrowerKey)
		loan1, err := engine.GetLoan(ctx, "tenant", "loan-1")
		if err != nil {
			t.Fatal(err)
		}
		if lBal.Debited != bBal.Credited || lBal.Debited != loan1.Outstanding {
			t.Fatalf("conservation mismatch after scenario 1: lender=%+v borrower=%+v loan=%+v", lBal, bBal, loan1)
		}
	}

	// Scenario 2: Concurrent Settle + ReturnUnusedLoan + lender headroom reclaim Admit + BudgetBalance.
	{
		store := NewMemoryStore()
		engine := engineFixture(t, linTestPolicy(now), func() time.Time { return now }, store)
		engineActivate(t, engine, "")
		lenderKey := engineBudgetKey(t, engine, loanFixtureDemand(now, "key-l2", "lender", 1), "lender-budget")
		borrowerKey := engineBudgetKey(t, engine, loanFixtureDemand(now, "key-b2", "borrower", 1), "borrower-budget")
		rec.writeConfig("memory_settle_return_reclaim", 10, 2, 2, 6)

		runConcurrentPhase(
			func() { _, _ = rec.callGrantLoan(ctx, engine, 1, "loan-a", 5, now.Add(30*time.Minute)) },
			func() { _, _ = rec.callAdmit(ctx, engine, 2, now, "l-hold", "lender", 3) },
		)

		if d, err := rec.callAdmit(ctx, engine, 1, now, "b-use", "borrower", 4); err != nil || !d.Allowed {
			t.Fatalf("borrower admit failed: %+v %v", d, err)
		}
		if _, err := rec.callClaimDispatch(ctx, engine, 1, "b-use"); err != nil {
			t.Fatal(err)
		}

		runConcurrentPhase(
			func() { _, _ = rec.callSettle(ctx, engine, 1, "b-use", "evt-b-use", 1, 3) },
			func() { _, _ = rec.callReturnUnusedLoan(ctx, engine, 2, "loan-a") },
			func() { _, _ = rec.callAdmit(ctx, engine, 3, now, "l-reclaim", "lender", 5) },
			func() { _, _ = rec.callBudgetBalance(ctx, engine, 4, "lender", lenderKey) },
		)

		runConcurrentPhase(
			func() { _, _ = rec.callReturnUnusedLoan(ctx, engine, 1, "loan-a") },
			func() { _, _ = rec.callBudgetBalance(ctx, engine, 2, "borrower", borrowerKey) },
		)

		lBal := loanBalance(t, engine, lenderKey)
		bBal := loanBalance(t, engine, borrowerKey)
		loanA, err := engine.GetLoan(ctx, "tenant", "loan-a")
		if err != nil {
			t.Fatal(err)
		}
		if lBal.Debited != bBal.Credited || lBal.Debited != loanA.Outstanding {
			t.Fatalf("conservation mismatch after scenario 2: lender=%+v borrower=%+v loan=%+v", lBal, bBal, loanA)
		}
	}

	validateRecordedHistoryStructure(t, rec.buf.Bytes())

	tracePath := filepath.Join("..", "..", "formal", "stateright", "traces", "linearizability_memory.jsonl")
	if os.Getenv("AIPLEX_STATERIGHT_WRITE_TRACE") == "1" {
		if err := os.MkdirAll(filepath.Dir(tracePath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tracePath, rec.buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	} else {
		checkedIn, err := os.ReadFile(tracePath)
		if err != nil {
			t.Fatalf("read checked-in linearizability trace %s: %v (run with AIPLEX_STATERIGHT_WRITE_TRACE=1 to regenerate)", tracePath, err)
		}
		validateRecordedHistoryStructure(t, checkedIn)
	}

	if os.Getenv("AIPLEX_STATERIGHT_VERIFY") == "1" {
		tmp := filepath.Join(t.TempDir(), "live_memory.jsonl")
		if err := os.WriteFile(tmp, rec.buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("cargo", "run", "--locked", "--", "verify-linearizability", tmp)
		cmd.Dir = filepath.Join("..", "..", "formal", "stateright")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("stateright verify-linearizability failed on live MemoryStore history: %v\n%s", err, out)
		}
	}
}
