package egresscallout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func newInterrogateEngine(backend ReservationBackend, quotaSettleCalls, ledgerCalls, quotaAbortCalls *atomic.Int64) *Engine {
	return NewEngineWithBackend(backend, EngineOptions{
		PolicyEvaluator: func(_ context.Context, _ Identity, _ ExtractedTarget, _ EvaluateRequest) (PolicyOutcome, error) {
			return PolicyOutcome{Allowed: true, PolicyID: "pol-allow", PolicyRule: "allow-openai"}, nil
		},
		RequestHookEvaluator: func(_ context.Context, _ Identity, _ ExtractedTarget, _ EvaluateRequest) (HookOutcome, error) {
			return HookOutcome{Allowed: true, Decision: "allow"}, nil
		},
		ResponseHookEvaluator: func(_ context.Context, _ Reservation, _ SettleRequest) (HookOutcome, error) {
			return HookOutcome{Allowed: true, Decision: "allow"}, nil
		},
		QuotaReserver: func(_ context.Context, _ Identity, _ ExtractedTarget, _ EvaluateRequest) (QuotaReservation, error) {
			return QuotaReservation{
				Allowed:            true,
				QuotaAttemptID:     "attempt-1",
				QuotaReservationID: "qres-1",
				QuotaClaimFence:    1,
				QuotaClaimToken:    "tok-1",
				BudgetIDs:          []string{"bgt-1"},
			}, nil
		},
		QuotaAborter: func(_ context.Context, _ Reservation) error {
			if quotaAbortCalls != nil {
				quotaAbortCalls.Add(1)
			}
			return nil
		},
		QuotaSettler: func(_ context.Context, _ Reservation, _ SettleRequest, _ *ObservedUsage, _ bool) error {
			if quotaSettleCalls != nil {
				quotaSettleCalls.Add(1)
			}
			return nil
		},
		LedgerRecorder: func(_ context.Context, res Reservation, _ SettleRequest, _ *ObservedUsage, _ bool) (string, error) {
			n := int64(1)
			if ledgerCalls != nil {
				n = ledgerCalls.Add(1)
			}
			return fmt.Sprintf("rec-%s-%d", res.ReservationID, n), nil
		},
	})
}

func testEvaluateReq() EvaluateRequest {
	return EvaluateRequest{
		ProxyID:         "proxy-1",
		DestinationHost: "api.openai.com",
		DestinationPath: "/v1/chat/completions",
		Method:          http.MethodPost,
		WireFormat:      WireOpenAI,
		Model:           "gpt-4o",
		Body:            json.RawMessage(`{"model":"gpt-4o","messages":[{"role":"user","content":"ping"}]}`),
	}
}

func TestReservationInterrogateMultiReplica16WayClaimAndSettle(t *testing.T) {
	shared := resources.NewMemoryStore()
	now := time.Date(2026, 12, 8, 6, 30, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	storeA := NewResourceReservationStore(shared, WithResourceReservationTTL(5*time.Minute), WithResourceReservationClock(clock))
	storeB := NewResourceReservationStore(shared, WithResourceReservationTTL(5*time.Minute), WithResourceReservationClock(clock))
	ctx := context.Background()

	// Part A: 16 goroutines racing Claim directly across two independent ResourceReservationStore instances.
	res := Reservation{
		ReservationID:   "rsv-store-race-1",
		TenantID:        "tenant-a",
		PrincipalID:     "alice",
		ProxyID:         "proxy-1",
		DestinationHost: "api.openai.com",
		DestinationPath: "/v1/chat/completions",
		Method:          http.MethodPost,
		Target:          ExtractedTarget{Provider: "openai", Model: "gpt-4o", Operation: "openai.v1.chat-completions", WireFormat: WireOpenAI},
		CreatedAt:       now,
		ExpiresAt:       now.Add(5 * time.Minute),
	}
	if _, err := storeA.Put(ctx, res); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	const workers = 16
	start := make(chan struct{})
	claimErrs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		s := storeA
		if i%2 == 1 {
			s = storeB
		}
		wg.Add(1)
		go func(st *ResourceReservationStore) {
			defer wg.Done()
			<-start
			_, err := st.Claim(ctx, res.ReservationID, res.TenantID, res.PrincipalID)
			claimErrs <- err
		}(s)
	}
	close(start)
	wg.Wait()
	close(claimErrs)

	claimWins := 0
	claimAlreadySettled := 0
	for err := range claimErrs {
		if err == nil {
			claimWins++
		} else if errors.Is(err, ErrAlreadySettled) {
			claimAlreadySettled++
		} else {
			t.Fatalf("unexpected Claim race error: %v", err)
		}
	}
	if claimWins != 1 || claimAlreadySettled != workers-1 {
		t.Fatalf("Claim 16-way race: wins=%d alreadySettled=%d, want 1 and %d", claimWins, claimAlreadySettled, workers-1)
	}

	// Part B: 16 goroutines racing Engine.Settle across two independent Engines sharing the same resources.Store.
	var quotaSettles, ledgerRecords, quotaAborts atomic.Int64
	engineA := newInterrogateEngine(storeA, &quotaSettles, &ledgerRecords, &quotaAborts)
	engineB := newInterrogateEngine(storeB, &quotaSettles, &ledgerRecords, &quotaAborts)

	alice := Identity{TenantID: "tenant-a", PrincipalID: "alice", AccessPointID: "ap-1"}
	evalResp, err := engineA.Evaluate(ctx, alice, testEvaluateReq())
	if err != nil {
		t.Fatalf("Evaluate failed: %v", err)
	}
	if evalResp.Decision != DecisionAllow || evalResp.ReservationID == "" {
		t.Fatalf("unexpected Evaluate response: %+v", evalResp)
	}

	type settleOutcome struct {
		resp SettleResponse
		err  error
	}
	settleStart := make(chan struct{})
	settleRes := make(chan settleOutcome, workers)
	var settleWG sync.WaitGroup
	for i := 0; i < workers; i++ {
		eng := engineA
		if i%2 == 1 {
			eng = engineB
		}
		settleWG.Add(1)
		go func(e *Engine) {
			defer settleWG.Done()
			<-settleStart
			resp, err := e.Settle(ctx, alice, SettleRequest{
				ReservationID: evalResp.ReservationID,
				HTTPStatus:    http.StatusOK,
				ObservedUsage: &ObservedUsage{InputTokens: int64Ptr(12), OutputTokens: int64Ptr(8), TotalTokens: int64Ptr(20)},
			})
			settleRes <- settleOutcome{resp: resp, err: err}
		}(eng)
	}
	close(settleStart)
	settleWG.Wait()
	close(settleRes)

	settleWins := 0
	settleDupes := 0
	for res := range settleRes {
		if res.err == nil {
			if !res.resp.Settled {
				t.Fatalf("winning Settle had Settled=false: %+v", res.resp)
			}
			settleWins++
		} else if errors.Is(res.err, ErrAlreadySettled) {
			settleDupes++
		} else {
			t.Fatalf("unexpected Settle race error: %v", res.err)
		}
	}
	if settleWins != 1 || settleDupes != workers-1 {
		t.Fatalf("Settle 16-way race: wins=%d dupes=%d, want 1 and %d", settleWins, settleDupes, workers-1)
	}
	if quotaSettles.Load() != 1 || ledgerRecords.Load() != 1 || quotaAborts.Load() != 0 {
		t.Fatalf("side effects not strictly single-shot: quotaSettles=%d ledgerRecords=%d quotaAborts=%d",
			quotaSettles.Load(), ledgerRecords.Load(), quotaAborts.Load())
	}
}

func TestReservationInterrogateCrossTenantAndPrincipalHijackNonDestructive(t *testing.T) {
	shared := resources.NewMemoryStore()
	now := time.Date(2026, 12, 8, 6, 35, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	storeA := NewResourceReservationStore(shared, WithResourceReservationTTL(5*time.Minute), WithResourceReservationClock(clock))
	storeB := NewResourceReservationStore(shared, WithResourceReservationTTL(5*time.Minute), WithResourceReservationClock(clock))

	var quotaSettles, ledgerRecords, quotaAborts atomic.Int64
	engineA := newInterrogateEngine(storeA, &quotaSettles, &ledgerRecords, &quotaAborts)
	engineB := newInterrogateEngine(storeB, &quotaSettles, &ledgerRecords, &quotaAborts)

	ctx := context.Background()
	alice := Identity{TenantID: "tenant-a", PrincipalID: "alice", AccessPointID: "ap-1"}
	evalResp, err := engineA.Evaluate(ctx, alice, testEvaluateReq())
	if err != nil {
		t.Fatalf("Evaluate failed: %v", err)
	}

	// Cross-tenant hijack must fail with ErrReservationNotFound on both store and engine.
	if _, err := storeB.Claim(ctx, evalResp.ReservationID, "tenant-b", "alice"); !errors.Is(err, ErrReservationNotFound) {
		t.Fatalf("cross-tenant Claim = %v, want ErrReservationNotFound", err)
	}
	if _, err := engineB.Settle(ctx, Identity{TenantID: "tenant-b", PrincipalID: "alice"}, SettleRequest{
		ReservationID: evalResp.ReservationID,
		HTTPStatus:    http.StatusOK,
	}); !errors.Is(err, ErrReservationNotFound) {
		t.Fatalf("cross-tenant Engine.Settle = %v, want ErrReservationNotFound", err)
	}

	// Same-tenant wrong-principal hijack must fail with ErrReservationForbidden without settling.
	if _, err := storeB.Claim(ctx, evalResp.ReservationID, "tenant-a", "mallory"); !errors.Is(err, ErrReservationForbidden) {
		t.Fatalf("wrong-principal Claim = %v, want ErrReservationForbidden", err)
	}
	if _, err := engineB.Settle(ctx, Identity{TenantID: "tenant-a", PrincipalID: "mallory"}, SettleRequest{
		ReservationID: evalResp.ReservationID,
		HTTPStatus:    http.StatusOK,
	}); !errors.Is(err, ErrReservationForbidden) {
		t.Fatalf("wrong-principal Engine.Settle = %v, want ErrReservationForbidden", err)
	}
	if quotaSettles.Load() != 0 || ledgerRecords.Load() != 0 || quotaAborts.Load() != 0 {
		t.Fatalf("unauthorized hijack attempts triggered side effects: settle=%d ledger=%d abort=%d",
			quotaSettles.Load(), ledgerRecords.Load(), quotaAborts.Load())
	}

	// Legitimate owner must still settle cleanly afterwards on replica B.
	resp, err := engineB.Settle(ctx, alice, SettleRequest{
		ReservationID: evalResp.ReservationID,
		HTTPStatus:    http.StatusOK,
		ObservedUsage: &ObservedUsage{InputTokens: int64Ptr(5), OutputTokens: int64Ptr(7), TotalTokens: int64Ptr(12)},
	})
	if err != nil || !resp.Settled {
		t.Fatalf("legitimate Settle after failed hijacks failed: resp=%+v err=%v", resp, err)
	}
	if quotaSettles.Load() != 1 || ledgerRecords.Load() != 1 {
		t.Fatalf("expected 1 settle and 1 ledger write, got settle=%d ledger=%d", quotaSettles.Load(), ledgerRecords.Load())
	}
	if _, err := engineA.Settle(ctx, alice, SettleRequest{ReservationID: evalResp.ReservationID, HTTPStatus: http.StatusOK}); !errors.Is(err, ErrAlreadySettled) {
		t.Fatalf("post-settle replay = %v, want ErrAlreadySettled", err)
	}
}

func TestReservationInterrogateMixedRaceAndExpiredMultiReplica(t *testing.T) {
	shared := resources.NewMemoryStore()
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 6, 40, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	storeA := NewResourceReservationStore(shared, WithResourceReservationTTL(3*time.Minute), WithResourceReservationClock(clock))
	storeB := NewResourceReservationStore(shared, WithResourceReservationTTL(3*time.Minute), WithResourceReservationClock(clock))
	ctx := context.Background()

	res := Reservation{
		ReservationID:   "rsv-mixed-race-1",
		TenantID:        "tenant-a",
		PrincipalID:     "alice",
		ProxyID:         "proxy-1",
		DestinationHost: "api.openai.com",
		DestinationPath: "/v1/chat/completions",
		Method:          http.MethodPost,
		Target:          ExtractedTarget{Provider: "openai", Model: "gpt-4o", Operation: "openai.v1.chat-completions", WireFormat: WireOpenAI},
		CreatedAt:       now,
		ExpiresAt:       now.Add(3 * time.Minute),
	}
	if _, err := storeA.Put(ctx, res); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	start := make(chan struct{})
	wrongTenantErrs := make(chan error, 8)
	wrongPrincipalErrs := make(chan error, 8)
	ownerErrs := make(chan error, 16)
	var wg sync.WaitGroup

	for i := 0; i < 8; i++ {
		s := storeA
		if i%2 == 1 {
			s = storeB
		}
		wg.Add(1)
		go func(st *ResourceReservationStore) {
			defer wg.Done()
			<-start
			_, err := st.Claim(ctx, res.ReservationID, "tenant-b", "alice")
			wrongTenantErrs <- err
		}(s)
		wg.Add(1)
		go func(st *ResourceReservationStore) {
			defer wg.Done()
			<-start
			_, err := st.Claim(ctx, res.ReservationID, "tenant-a", "mallory")
			wrongPrincipalErrs <- err
		}(s)
	}
	for i := 0; i < 16; i++ {
		s := storeB
		if i%2 == 1 {
			s = storeA
		}
		wg.Add(1)
		go func(st *ResourceReservationStore) {
			defer wg.Done()
			<-start
			_, err := st.Claim(ctx, res.ReservationID, "tenant-a", "alice")
			ownerErrs <- err
		}(s)
	}
	close(start)
	wg.Wait()
	close(wrongTenantErrs)
	close(wrongPrincipalErrs)
	close(ownerErrs)

	for err := range wrongTenantErrs {
		if !errors.Is(err, ErrReservationNotFound) {
			t.Fatalf("mixed race cross-tenant = %v, want ErrReservationNotFound", err)
		}
	}
	for err := range wrongPrincipalErrs {
		if !errors.Is(err, ErrReservationForbidden) {
			t.Fatalf("mixed race wrong-principal = %v, want ErrReservationForbidden", err)
		}
	}
	wins := 0
	for err := range ownerErrs {
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrAlreadySettled) {
			t.Fatalf("mixed race owner unexpected err = %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("mixed race owner wins = %d, want strictly 1", wins)
	}

	// Expired reservation race across two Engines must return ErrReservationExpired for all 16 workers.
	var quotaSettles, ledgerRecords, quotaAborts atomic.Int64
	engineA := newInterrogateEngine(storeA, &quotaSettles, &ledgerRecords, &quotaAborts)
	engineB := newInterrogateEngine(storeB, &quotaSettles, &ledgerRecords, &quotaAborts)
	alice := Identity{TenantID: "tenant-a", PrincipalID: "alice", AccessPointID: "ap-1"}
	evalResp, err := engineA.Evaluate(ctx, alice, testEvaluateReq())
	if err != nil {
		t.Fatalf("Evaluate expired test failed: %v", err)
	}

	clockMu.Lock()
	now = now.Add(3*time.Minute + time.Second)
	clockMu.Unlock()

	expStart := make(chan struct{})
	expErrs := make(chan error, 16)
	var expWG sync.WaitGroup
	for i := 0; i < 16; i++ {
		eng := engineA
		if i%2 == 1 {
			eng = engineB
		}
		expWG.Add(1)
		go func(e *Engine) {
			defer expWG.Done()
			<-expStart
			_, err := e.Settle(ctx, alice, SettleRequest{ReservationID: evalResp.ReservationID, HTTPStatus: http.StatusOK})
			expErrs <- err
		}(eng)
	}
	close(expStart)
	expWG.Wait()
	close(expErrs)

	for err := range expErrs {
		if !errors.Is(err, ErrReservationExpired) {
			t.Fatalf("expired concurrent Settle = %v, want ErrReservationExpired", err)
		}
	}
	if quotaSettles.Load() != 0 || ledgerRecords.Load() != 0 {
		t.Fatalf("expired reservation settled side effects: settle=%d ledger=%d", quotaSettles.Load(), ledgerRecords.Load())
	}
}
