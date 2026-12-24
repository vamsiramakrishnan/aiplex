package sqlstore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

type sqliteLinHistoryRecorder struct {
	mu  sync.Mutex
	seq uint64
	buf bytes.Buffer
	enc *json.Encoder
}

func newSQLiteLinHistoryRecorder() *sqliteLinHistoryRecorder {
	r := &sqliteLinHistoryRecorder{}
	r.enc = json.NewEncoder(&r.buf)
	r.enc.SetEscapeHTML(false)
	return r
}

func (r *sqliteLinHistoryRecorder) writeConfig(scenario string, lenderLimit, borrowerLimit, protectedFloor, loanMaxAmount int64) {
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

func (r *sqliteLinHistoryRecorder) invoke(threadID uint64, op map[string]any) {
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

func (r *sqliteLinHistoryRecorder) ret(threadID uint64, ret map[string]any) {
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

func sqliteLinErrorKind(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, quotaplex.ErrNotFound):
		return "not_found"
	case errors.Is(err, quotaplex.ErrConflict):
		return "conflict"
	case errors.Is(err, quotaplex.ErrDenied):
		return "denied"
	case errors.Is(err, quotaplex.ErrDispatchClaimed):
		return "dispatch_claimed"
	case errors.Is(err, quotaplex.ErrInvalidTransition):
		return "invalid_transition"
	case errors.Is(err, quotaplex.ErrTransactionLimit):
		return "transaction_limit"
	default:
		return "other"
	}
}

func sqliteLinDemand(now time.Time, attemptID, account string, bound int64) quotaplex.Demand {
	ref := contracts.SnapshotRef{ID: "principal-membership", Version: "1"}
	return quotaplex.Demand{
		Version: quotaplex.Version,
		Context: contracts.RequestContext{
			Version:               contracts.Version,
			TenantID:              "tenant",
			RequestID:             "req-" + attemptID,
			PrincipalID:           "human",
			MembershipSnapshotRef: &ref,
			ResourceID:            "model",
		},
		Principal: quotaplex.Subject{
			ID:   "human",
			Kind: "human",
			Membership: quotaplex.Membership{
				Ref:       ref,
				TenantID:  "tenant",
				SubjectID: "human",
				Groups:    []quotaplex.GroupRef{{Source: "directory", ID: "engineering"}},
				IssuedAt:  now.Add(-time.Hour),
				ExpiresAt: now.Add(time.Hour),
			},
		},
		LogicalOperationID: "logical",
		AttemptID:          attemptID,
		PayloadDigest:      strings.Repeat("a", 64),
		Target: quotaplex.Target{
			ConfigurationDigest: strings.Repeat("c", 64),
			Plane:               "llmplex",
			Provider:            "example",
			ResourceID:          "model",
			Operation:           "generate",
			PoolID:              "provider-capacity",
			BillingAccount:      "provider-project",
			Region:              "global",
			ModelVersion:        "resolved-v1",
		},
		FundingAccountID: account,
		Bounds:           quotaplex.Vector{"requests": 1, "tokens": bound},
	}
}

func sqliteLinPolicy(now time.Time) quotaplex.Policy {
	return quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "lin-policy",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"tokens":   {ID: "tokens", Unit: "tokens"},
			"requests": {ID: "requests", Unit: "requests"},
		},
		Accounts: []quotaplex.Account{
			{ID: "lender", TenantWide: true},
			{ID: "borrower", TenantWide: true},
		},
		Budgets: []quotaplex.BudgetRule{
			{
				ID:      "lender-budget",
				Scope:   quotaplex.Scope{Kind: "account", ID: "lender"},
				MeterID: "tokens",
				Limit:   10,
				Period:  quotaplex.Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(23 * time.Hour)},
			},
			{
				ID:      "borrower-budget",
				Scope:   quotaplex.Scope{Kind: "account", ID: "borrower"},
				MeterID: "tokens",
				Limit:   2,
				Period:  quotaplex.Period{Kind: "fixed", Start: now.Add(-time.Hour), End: now.Add(23 * time.Hour)},
			},
		},
		Sharing: []quotaplex.LoanRule{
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

func (r *sqliteLinHistoryRecorder) callAdmit(ctx context.Context, engine *quotaplex.Engine, threadID uint64, now time.Time, attemptID, account string, bound int64) (quotaplex.Decision, error) {
	demand := sqliteLinDemand(now, attemptID, account, bound)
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
			"error": sqliteLinErrorKind(err),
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

func (r *sqliteLinHistoryRecorder) callClaimDispatch(ctx context.Context, engine *quotaplex.Engine, threadID uint64, attemptID string) (quotaplex.DispatchClaim, error) {
	r.invoke(threadID, map[string]any{
		"type":       "claim_dispatch",
		"attempt_id": attemptID,
	})
	claim, err := engine.ClaimDispatch(ctx, "tenant", attemptID)
	if err != nil {
		r.ret(threadID, map[string]any{
			"type":  "claim_dispatch",
			"ok":    false,
			"error": sqliteLinErrorKind(err),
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

func (r *sqliteLinHistoryRecorder) callSettle(ctx context.Context, engine *quotaplex.Engine, threadID uint64, attemptID, eventID string, fence uint64, actualTokens int64) (quotaplex.Decision, error) {
	r.invoke(threadID, map[string]any{
		"type":          "settle",
		"attempt_id":    attemptID,
		"event_id":      eventID,
		"fence":         fence,
		"actual_tokens": actualTokens,
	})
	dec, err := engine.Settle(ctx, quotaplex.Settlement{
		TenantID:     "tenant",
		AttemptID:    attemptID,
		EventID:      eventID,
		Claim:        quotaplex.DispatchClaim{TenantID: "tenant", AttemptID: attemptID, Fence: fence},
		Usage:        quotaplex.Vector{"requests": 1, "tokens": actualTokens},
		ModelVersion: "resolved-v1",
	})
	if err != nil {
		r.ret(threadID, map[string]any{
			"type":  "settle",
			"ok":    false,
			"error": sqliteLinErrorKind(err),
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

func (r *sqliteLinHistoryRecorder) callAbort(ctx context.Context, engine *quotaplex.Engine, threadID uint64, attemptID string) error {
	r.invoke(threadID, map[string]any{
		"type":       "abort",
		"attempt_id": attemptID,
	})
	err := engine.Abort(ctx, "tenant", attemptID)
	if err != nil {
		r.ret(threadID, map[string]any{
			"type":  "abort",
			"ok":    false,
			"error": sqliteLinErrorKind(err),
		})
		return err
	}
	r.ret(threadID, map[string]any{
		"type": "abort",
		"ok":   true,
	})
	return nil
}

func (r *sqliteLinHistoryRecorder) callGrantLoan(ctx context.Context, engine *quotaplex.Engine, threadID uint64, loanID string, amount int64, expiresAt time.Time) (quotaplex.LoanInfo, error) {
	r.invoke(threadID, map[string]any{
		"type":    "grant_loan",
		"loan_id": loanID,
		"amount":  amount,
	})
	info, err := engine.GrantLoan(ctx, quotaplex.LoanRequest{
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
			"error": sqliteLinErrorKind(err),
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

func (r *sqliteLinHistoryRecorder) callReturnUnusedLoan(ctx context.Context, engine *quotaplex.Engine, threadID uint64, loanID string) (quotaplex.LoanInfo, error) {
	r.invoke(threadID, map[string]any{
		"type":    "return_unused_loan",
		"loan_id": loanID,
	})
	info, err := engine.ReturnUnusedLoan(ctx, "tenant", loanID)
	if err != nil {
		r.ret(threadID, map[string]any{
			"type":  "return_unused_loan",
			"ok":    false,
			"error": sqliteLinErrorKind(err),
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

func (r *sqliteLinHistoryRecorder) callBudgetBalance(ctx context.Context, engine *quotaplex.Engine, threadID uint64, account, budgetKey string) (quotaplex.BudgetBalance, error) {
	r.invoke(threadID, map[string]any{
		"type":    "budget_balance",
		"account": account,
	})
	bal, err := engine.BudgetBalance(ctx, "tenant", budgetKey)
	if err != nil {
		r.ret(threadID, map[string]any{
			"type":  "budget_balance",
			"ok":    false,
			"error": sqliteLinErrorKind(err),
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

func runSQLiteConcurrentPhase(fns ...func()) {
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

func validateSQLiteHistoryStructure(t *testing.T, raw []byte) {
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

func sqliteBudgetKeys(t *testing.T, compiled *quotaplex.CompiledPolicy, now time.Time) (lenderKey, borrowerKey string) {
	t.Helper()
	lPlan, err := compiled.Resolve(sqliteLinDemand(now, "key-l", "lender", 1), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range lPlan.Budgets {
		if b.RuleID == "lender-budget" {
			lenderKey = b.Key
		}
	}
	bPlan, err := compiled.Resolve(sqliteLinDemand(now, "key-b", "borrower", 1), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bPlan.Budgets {
		if b.RuleID == "borrower-budget" {
			borrowerKey = b.Key
		}
	}
	if lenderKey == "" || borrowerKey == "" {
		t.Fatalf("missing resolved budget keys: lender=%q borrower=%q", lenderKey, borrowerKey)
	}
	return lenderKey, borrowerKey
}

func TestSQLiteQuotaPlexLinearizability(t *testing.T) {
	checkQuotaHistory(t, "sqlite", func() []*Store {
		return openReplicas(t, DialectSQLite, filepath.Join(t.TempDir(), "quota.db"), 1)
	})
}

// Two replicas share the records, so that transitions meet in the database and
// not only in one replica's lane.
func TestPostgresQuotaPlexLinearizability(t *testing.T) {
	checkQuotaHistory(t, "postgres", func() []*Store {
		return openReplicas(t, DialectPostgres, postgresTestDSN(t), 2)
	})
}

// checkOpenList compares the list of open attempts with the attempts themselves:
// each one that has not ended is on it once, and nothing else is.
func checkOpenList(t testing.TB, store quotaplex.Store) {
	t.Helper()
	open, listed := map[string]int{}, map[string]int{}
	if err := store.View(t.Context(), "tenant", func(tx quotaplex.Tx) error {
		attempts, err := tx.List("attempt")
		if err != nil {
			return err
		}
		for _, stored := range attempts {
			var attempt struct{ Decision struct{ State string } }
			if err := json.Unmarshal(stored.Value, &attempt); err != nil {
				return err
			}
			if !slices.Contains([]string{"settled", "aborted", "denied"}, attempt.Decision.State) {
				open[stored.ID] = 1
			}
		}
		entries, err := tx.List("attempt-open")
		for _, stored := range entries {
			var entry struct {
				Attempt string `json:"attempt_id"`
			}
			if err := json.Unmarshal(stored.Value, &entry); err != nil {
				return err
			}
			listed[entry.Attempt]++
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(open, listed) {
		t.Fatalf("open attempts %v, listed %v", open, listed)
	}
}

// checkQuotaHistory runs concurrent operations against fresh replicas and
// records when each began and ended. The formal model then searches for an order
// of single operations that explains every result.
func checkQuotaHistory(t *testing.T, name string, open func() []*Store) {
	ctx := context.Background()
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	rec := newSQLiteLinHistoryRecorder()

	// Every client of the history uses one of the replicas.
	var records quotaplex.Store
	newReplicas := func() (at func(client uint64) *quotaplex.Engine, lenderKey, borrowerKey string) {
		compiled, err := quotaplex.Compile(sqliteLinPolicy(now))
		if err != nil {
			t.Fatal(err)
		}
		var engines []*quotaplex.Engine
		for _, store := range open() {
			records = store.QuotaStore()
			engine, err := quotaplex.NewEngine(compiled, records, func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			engines = append(engines, engine)
		}
		if err := engines[0].Activate(ctx, ""); err != nil {
			t.Fatal(err)
		}
		lenderKey, borrowerKey = sqliteBudgetKeys(t, compiled, now)
		return func(client uint64) *quotaplex.Engine { return engines[client%uint64(len(engines))] }, lenderKey, borrowerKey
	}

	// Scenario 1: Concurrent GrantLoan, Admit, ClaimDispatch race, Settle race, Abort race, ReturnUnusedLoan, BudgetBalance.
	{
		at, lenderKey, borrowerKey := newReplicas()
		rec.writeConfig(name+"_loans_and_lifecycle", 10, 2, 2, 6)

		runSQLiteConcurrentPhase(
			func() { _, _ = rec.callGrantLoan(ctx, at(1), 1, "loan-1", 4, now.Add(30*time.Minute)) },
			func() { _, _ = rec.callAdmit(ctx, at(2), 2, now, "l-att-1", "lender", 4) },
			func() { _, _ = rec.callAdmit(ctx, at(3), 3, now, "b-att-1", "borrower", 4) },
			func() { _, _ = rec.callBudgetBalance(ctx, at(4), 4, "borrower", borrowerKey) },
		)

		runSQLiteConcurrentPhase(
			func() { _, _ = rec.callClaimDispatch(ctx, at(1), 1, "l-att-1") },
			func() { _, _ = rec.callClaimDispatch(ctx, at(2), 2, "l-att-1") },
			func() { _, _ = rec.callSettle(ctx, at(3), 3, "l-att-1", "evt-l1", 1, 3) },
			func() { _, _ = rec.callAdmit(ctx, at(4), 4, now, "b-att-2", "borrower", 2) },
			func() { _, _ = rec.callGrantLoan(ctx, at(5), 5, "loan-2", 3, now.Add(30*time.Minute)) },
		)

		runSQLiteConcurrentPhase(
			func() { _ = rec.callAbort(ctx, at(1), 1, "b-att-2") },
			func() { _, _ = rec.callClaimDispatch(ctx, at(2), 2, "b-att-2") },
			func() { _, _ = rec.callReturnUnusedLoan(ctx, at(3), 3, "loan-1") },
			func() { _, _ = rec.callBudgetBalance(ctx, at(4), 4, "lender", lenderKey) },
		)

		runSQLiteConcurrentPhase(
			func() { _, _ = rec.callSettle(ctx, at(1), 1, "l-att-1", "evt-l1", 1, 3) },
			func() { _, _ = rec.callReturnUnusedLoan(ctx, at(2), 2, "loan-1") },
			func() { _, _ = rec.callBudgetBalance(ctx, at(3), 3, "borrower", borrowerKey) },
		)

		lBal, err := at(0).BudgetBalance(ctx, "tenant", lenderKey)
		if err != nil {
			t.Fatal(err)
		}
		bBal, err := at(0).BudgetBalance(ctx, "tenant", borrowerKey)
		if err != nil {
			t.Fatal(err)
		}
		loan1, err := at(0).GetLoan(ctx, "tenant", "loan-1")
		if err != nil {
			t.Fatal(err)
		}
		if lBal.Debited != bBal.Credited || lBal.Debited != loan1.Outstanding {
			t.Fatalf("conservation mismatch after scenario 1: lender=%+v borrower=%+v loan=%+v", lBal, bBal, loan1)
		}
		checkOpenList(t, records)
	}

	// Scenario 2: Concurrent Settle + ReturnUnusedLoan + lender headroom reclaim Admit + BudgetBalance.
	{
		at, lenderKey, borrowerKey := newReplicas()
		rec.writeConfig(name+"_settle_return_reclaim", 10, 2, 2, 6)

		runSQLiteConcurrentPhase(
			func() { _, _ = rec.callGrantLoan(ctx, at(1), 1, "loan-a", 5, now.Add(30*time.Minute)) },
			func() { _, _ = rec.callAdmit(ctx, at(2), 2, now, "l-hold", "lender", 3) },
		)

		if d, err := rec.callAdmit(ctx, at(1), 1, now, "b-use", "borrower", 4); err != nil || !d.Allowed {
			t.Fatalf("borrower admit failed: %+v %v", d, err)
		}
		if _, err := rec.callClaimDispatch(ctx, at(1), 1, "b-use"); err != nil {
			t.Fatal(err)
		}

		runSQLiteConcurrentPhase(
			func() { _, _ = rec.callSettle(ctx, at(1), 1, "b-use", "evt-b-use", 1, 3) },
			func() { _, _ = rec.callReturnUnusedLoan(ctx, at(2), 2, "loan-a") },
			func() { _, _ = rec.callAdmit(ctx, at(3), 3, now, "l-reclaim", "lender", 5) },
			func() { _, _ = rec.callBudgetBalance(ctx, at(4), 4, "lender", lenderKey) },
		)

		runSQLiteConcurrentPhase(
			func() { _, _ = rec.callReturnUnusedLoan(ctx, at(1), 1, "loan-a") },
			func() { _, _ = rec.callBudgetBalance(ctx, at(2), 2, "borrower", borrowerKey) },
		)

		lBal, err := at(0).BudgetBalance(ctx, "tenant", lenderKey)
		if err != nil {
			t.Fatal(err)
		}
		bBal, err := at(0).BudgetBalance(ctx, "tenant", borrowerKey)
		if err != nil {
			t.Fatal(err)
		}
		loanA, err := at(0).GetLoan(ctx, "tenant", "loan-a")
		if err != nil {
			t.Fatal(err)
		}
		if lBal.Debited != bBal.Credited || lBal.Debited != loanA.Outstanding {
			t.Fatalf("conservation mismatch after scenario 2: lender=%+v borrower=%+v loan=%+v", lBal, bBal, loanA)
		}
		checkOpenList(t, records)
	}

	validateSQLiteHistoryStructure(t, rec.buf.Bytes())

	tracePath := filepath.Join("..", "..", "..", "formal", "stateright", "traces", "linearizability_"+name+".jsonl")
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
		validateSQLiteHistoryStructure(t, checkedIn)
	}

	if os.Getenv("AIPLEX_STATERIGHT_VERIFY") == "1" {
		tmp := filepath.Join(t.TempDir(), "live.jsonl")
		if err := os.WriteFile(tmp, rec.buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("cargo", "run", "--locked", "--", "verify-linearizability", tmp)
		cmd.Dir = filepath.Join("..", "..", "..", "formal", "stateright")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("stateright verify-linearizability failed on the live history: %v\n%s", err, out)
		}
	}
}
