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

func TestResourceReservationStoreOwnershipExpiryAndGet(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	resStore := resources.NewMemoryStore()
	store := NewResourceReservationStore(
		resStore,
		WithResourceReservationTTL(10*time.Minute),
		WithResourceReservationClock(clock),
	)
	ctx := context.Background()

	res1, err := store.Put(ctx, Reservation{
		TenantID:    "tenant-a",
		PrincipalID: "user-1",
		ProxyID:     "swp-1",
		Target:      ExtractedTarget{Provider: "openai", Model: "gpt-4o", Operation: "openai.v1.chat-completions", WireFormat: WireOpenAI},
	})
	if err != nil {
		t.Fatalf("Put res1: %v", err)
	}
	if res1.ReservationID == "" || res1.Settled {
		t.Fatalf("unexpected res1: %+v", res1)
	}

	// Verify record is keyed under (tenant, KindReservation, res1.ReservationID).
	rec, err := resStore.Get(ctx, "tenant-a", KindReservation, res1.ReservationID)
	if err != nil || rec.Revision != 1 {
		t.Fatalf("resources.Store.Get: rec=%+v err=%v", rec, err)
	}

	// Duplicate ReservationID fails closed with ErrInvalidRequest.
	if _, err := store.Put(ctx, Reservation{
		ReservationID: res1.ReservationID,
		TenantID:      "tenant-a",
		PrincipalID:   "user-1",
		ProxyID:       "swp-1",
	}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("duplicate Put got %v, want ErrInvalidRequest", err)
	}

	// Ownership checks on Get and Claim.
	if _, err := store.Get(ctx, "tenant-b", "user-1", res1.ReservationID); !errors.Is(err, ErrReservationNotFound) {
		t.Fatalf("cross-tenant Get got %v, want ErrReservationNotFound", err)
	}
	if _, err := store.Get(ctx, "tenant-a", "user-2", res1.ReservationID); !errors.Is(err, ErrReservationForbidden) {
		t.Fatalf("wrong-principal Get got %v, want ErrReservationForbidden", err)
	}
	got, err := store.Get(ctx, "tenant-a", "user-1", res1.ReservationID)
	if err != nil || got.ReservationID != res1.ReservationID {
		t.Fatalf("owner Get: got=%+v err=%v", got, err)
	}

	if _, err := store.Claim(ctx, res1.ReservationID, "tenant-b", "user-1"); !errors.Is(err, ErrReservationNotFound) {
		t.Fatalf("cross-tenant Claim got %v, want ErrReservationNotFound", err)
	}
	if _, err := store.Claim(ctx, res1.ReservationID, "tenant-a", "user-2"); !errors.Is(err, ErrReservationForbidden) {
		t.Fatalf("wrong-principal Claim got %v, want ErrReservationForbidden", err)
	}

	// True owner Claim settles once; replay returns ErrAlreadySettled.
	claimed, err := store.Claim(ctx, res1.ReservationID, "tenant-a", "user-1")
	if err != nil || !claimed.Settled || !claimed.SettledAt.Equal(now) {
		t.Fatalf("valid Claim: got=%+v err=%v", claimed, err)
	}
	if _, err := store.Claim(ctx, res1.ReservationID, "tenant-a", "user-1"); !errors.Is(err, ErrAlreadySettled) {
		t.Fatalf("second Claim got %v, want ErrAlreadySettled", err)
	}

	// Exact expiry boundary fails closed with ErrReservationExpired.
	res2, err := store.Put(ctx, Reservation{
		TenantID:    "tenant-a",
		PrincipalID: "user-1",
		ProxyID:     "swp-1",
	})
	if err != nil {
		t.Fatalf("Put res2: %v", err)
	}
	advance(10 * time.Minute)
	if _, err := store.Claim(ctx, res2.ReservationID, "tenant-a", "user-1"); !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("expired Claim got %v, want ErrReservationExpired", err)
	}
}

func TestResourceReservationStoreCASRace16Goroutines(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 30, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	resStore := resources.NewMemoryStore()

	replicaA := NewResourceReservationStore(resStore, WithResourceReservationClock(clock))
	replicaB := NewResourceReservationStore(resStore, WithResourceReservationClock(clock))

	res, err := replicaA.Put(context.Background(), Reservation{
		TenantID:    "tenant-a",
		PrincipalID: "alice",
		ProxyID:     "swp-prod",
		Target:      ExtractedTarget{Provider: "openai", Model: "gpt-4o", Operation: "openai.v1.chat-completions", WireFormat: WireOpenAI},
	})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}

	const workers = 16
	var ready sync.WaitGroup
	ready.Add(workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var winners atomic.Int64
	var alreadySettled atomic.Int64

	for i := 0; i < workers; i++ {
		wg.Add(1)
		backend := replicaA
		if i%2 == 1 {
			backend = replicaB
		}
		go func(s *ResourceReservationStore) {
			defer wg.Done()
			ready.Done()
			<-start
			claimed, cerr := s.Claim(context.Background(), res.ReservationID, "tenant-a", "alice")
			switch {
			case cerr == nil:
				if !claimed.Settled {
					t.Errorf("claimed reservation not marked Settled")
				}
				winners.Add(1)
			case errors.Is(cerr, ErrAlreadySettled):
				alreadySettled.Add(1)
			default:
				t.Errorf("unexpected Claim error during CAS race: %v", cerr)
			}
		}(backend)
	}

	ready.Wait()
	close(start)
	wg.Wait()

	if winners.Load() != 1 || alreadySettled.Load() != 15 {
		t.Fatalf("expected 1 winner and 15 ErrAlreadySettled losers, got winners=%d settled=%d", winners.Load(), alreadySettled.Load())
	}
}

func TestEngineWithResourceReservationBackendMultiReplica(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	resStore := resources.NewMemoryStore()
	replicaA := NewResourceReservationStore(resStore, WithResourceReservationTTL(5*time.Minute), WithResourceReservationClock(clock))
	replicaB := NewResourceReservationStore(resStore, WithResourceReservationTTL(5*time.Minute), WithResourceReservationClock(clock))

	var quotaSettleCount atomic.Int64
	var ledgerCount atomic.Int64
	opts := EngineOptions{
		PolicyEvaluator: func(_ context.Context, _ Identity, _ ExtractedTarget, _ EvaluateRequest) (PolicyOutcome, error) {
			return PolicyOutcome{Allowed: true, PolicyID: "pol-1", PolicyRule: "allow-openai"}, nil
		},
		QuotaReserver: func(_ context.Context, _ Identity, _ ExtractedTarget, _ EvaluateRequest) (QuotaReservation, error) {
			return QuotaReservation{Allowed: true, QuotaAttemptID: "att-1", BudgetIDs: []string{"b-1"}}, nil
		},
		QuotaSettler: func(_ context.Context, _ Reservation, _ SettleRequest, _ *ObservedUsage, _ bool) error {
			quotaSettleCount.Add(1)
			return nil
		},
		LedgerRecorder: func(_ context.Context, res Reservation, _ SettleRequest, _ *ObservedUsage, _ bool) (string, error) {
			n := ledgerCount.Add(1)
			return fmt.Sprintf("ul_%s_%d", res.ReservationID, n), nil
		},
	}

	engA := NewEngineWithBackend(replicaA, opts)
	engB := NewEngineWithBackend(replicaB, opts)
	if engA.Store() != nil || engA.Backend() != replicaA {
		t.Fatalf("unexpected Store/Backend on engA: store=%v backend=%v", engA.Store(), engA.Backend())
	}

	// NewEngine(nil, EngineOptions{ReservationBackend: replicaA}) also routes via backend.
	engViaOpts := NewEngine(nil, EngineOptions{ReservationBackend: replicaA})
	if engViaOpts.Backend() != replicaA {
		t.Fatalf("NewEngine did not preserve opts.ReservationBackend")
	}
	// NewEngineWithBackend(nil, EngineOptions{}) creates a default in-memory backend.
	engDefault := NewEngineWithBackend(nil, EngineOptions{})
	if engDefault.Store() == nil || engDefault.Backend() == nil {
		t.Fatalf("NewEngineWithBackend(nil, ...) did not initialize default store")
	}

	alice := Identity{TenantID: "tenant-a", PrincipalID: "alice", AccessPointID: "eng-ap"}
	evalReq, err := DecodeEvaluateRequest([]byte(`{
		"proxy_id":"swp-1",
		"access_point_id":"eng-ap",
		"destination_host":"api.openai.com",
		"destination_path":"/v1/chat/completions",
		"method":"POST",
		"wire_format":"openai",
		"body":{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}
	}`))
	if err != nil {
		t.Fatal(err)
	}

	evalResp, err := engA.Evaluate(context.Background(), alice, evalReq)
	if err != nil || evalResp.Decision != DecisionAllow || evalResp.ReservationID == "" {
		t.Fatalf("engA.Evaluate failed: resp=%+v err=%v", evalResp, err)
	}

	// Cross-tenant and cross-principal settle on replica B fail closed.
	if _, err := engB.Settle(context.Background(), Identity{TenantID: "tenant-b", PrincipalID: "alice"}, SettleRequest{
		ReservationID: evalResp.ReservationID,
		HTTPStatus:    http.StatusOK,
	}); !errors.Is(err, ErrReservationNotFound) {
		t.Fatalf("cross-tenant settle got %v, want ErrReservationNotFound", err)
	}
	if _, err := engB.Settle(context.Background(), Identity{TenantID: "tenant-a", PrincipalID: "bob"}, SettleRequest{
		ReservationID: evalResp.ReservationID,
		HTTPStatus:    http.StatusOK,
	}); !errors.Is(err, ErrReservationForbidden) {
		t.Fatalf("wrong-principal settle got %v, want ErrReservationForbidden", err)
	}

	// 16-goroutine multi-replica settle race across engA and engB.
	const workers = 16
	var ready sync.WaitGroup
	ready.Add(workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	var wins, conflicts atomic.Int64
	settleBody := json.RawMessage(`{"usage":{"prompt_tokens":10,"completion_tokens":5}}`)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		eng := engA
		if i%2 == 1 {
			eng = engB
		}
		go func(e *Engine) {
			defer wg.Done()
			ready.Done()
			<-start
			sr, serr := e.Settle(context.Background(), alice, SettleRequest{
				ReservationID: evalResp.ReservationID,
				HTTPStatus:    http.StatusOK,
				ResponseBody:  settleBody,
			})
			switch {
			case serr == nil && sr.Settled:
				wins.Add(1)
			case errors.Is(serr, ErrAlreadySettled):
				conflicts.Add(1)
			default:
				t.Errorf("unexpected settle race outcome: resp=%+v err=%v", sr, serr)
			}
		}(eng)
	}

	ready.Wait()
	close(start)
	wg.Wait()

	if wins.Load() != 1 || conflicts.Load() != 15 {
		t.Fatalf("expected 1 winner and 15 ErrAlreadySettled, got wins=%d conflicts=%d", wins.Load(), conflicts.Load())
	}
	if quotaSettleCount.Load() != 1 || ledgerCount.Load() != 1 {
		t.Fatalf("expected single settle/ledger invocation, got settle=%d ledger=%d", quotaSettleCount.Load(), ledgerCount.Load())
	}
}

func TestResourceReservationStoreBoundedTTLCleanup(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	rawStore := resources.NewMemoryStore()
	store := NewResourceReservationStore(rawStore, WithResourceReservationTTL(5*time.Minute), WithResourceReservationClock(clock))
	ctx := context.Background()

	// Seed 80 unsettled reservations; settle one of them.
	for i := 0; i < 80; i++ {
		res, err := store.Put(ctx, Reservation{
			ReservationID: fmt.Sprintf("res-%03d", i),
			TenantID:      "tenant-clean",
			PrincipalID:   "alice",
			ProxyID:       "swp-1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, err := store.Claim(ctx, res.ReservationID, "tenant-clean", "alice"); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Advance past TTL: settled res-000 needs SettledAt+TTL (= 5m) and ExpiresAt (= 5m), so advance 6m.
	advance(6 * time.Minute)
	// Put a fresh active reservation, triggering a bounded sweep of up to 64 expired records.
	if _, err := store.Put(ctx, Reservation{
		ReservationID: "res-fresh",
		TenantID:      "tenant-clean",
		PrincipalID:   "alice",
		ProxyID:       "swp-1",
	}); err != nil {
		t.Fatal(err)
	}
	recsAfterFirstSweep, err := rawStore.List(ctx, "tenant-clean", KindReservation)
	if err != nil {
		t.Fatal(err)
	}
	// 80 expired - 64 deleted + 1 fresh = 17 records remaining.
	if len(recsAfterFirstSweep) != 17 {
		t.Fatalf("expected 17 remaining records after bounded 64-entry sweep, got %d", len(recsAfterFirstSweep))
	}

	// Second explicit sweep finishes the remaining 16 expired records while keeping res-fresh.
	deleted, err := store.CleanupExpired(ctx, "tenant-clean", 64)
	if err != nil || deleted != 16 {
		t.Fatalf("CleanupExpired = (%d, %v), want (16, nil)", deleted, err)
	}
	recsAfterSecond, err := rawStore.List(ctx, "tenant-clean", KindReservation)
	if err != nil {
		t.Fatal(err)
	}
	if len(recsAfterSecond) != 1 || recsAfterSecond[0].ID != "res-fresh" {
		t.Fatalf("expected only res-fresh to remain, got %+v", recsAfterSecond)
	}
}

func TestEgressSettleRetryPreservesTransformAfterAbortedLease(t *testing.T) {
	resStore := NewResourceReservationStore(resources.NewMemoryStore())
	var ledgerCalls atomic.Int64
	eng := NewEngineWithBackend(resStore, EngineOptions{
		ResponseHookEvaluator: func(_ context.Context, _ Reservation, _ SettleRequest) (HookOutcome, error) {
			return HookOutcome{
				Allowed:         true,
				Decision:        "transform",
				TransformedBody: json.RawMessage(`{"choices":[{"message":{"content":"[REDACTED]"}}]}`),
				TransformedText: "[REDACTED]",
			}, nil
		},
		LedgerRecorder: func(_ context.Context, _ Reservation, _ SettleRequest, _ *ObservedUsage, _ bool) (string, error) {
			if ledgerCalls.Add(1) == 1 {
				return "", errors.New("transient ledger outage")
			}
			return "rec-retry-1", nil
		},
	})

	ctx := context.Background()
	id := Identity{
		TenantID:    "tenant-a",
		PrincipalID: "alice",
		CallerKind:  "user",
	}
	evalResp, err := eng.Evaluate(ctx, id, EvaluateRequest{
		ProxyID:         "swp-1",
		DestinationHost: "api.openai.com",
		DestinationPath: "/v1/chat/completions",
		Method:          "POST",
		WireFormat:      WireOpenAI,
		Body:            json.RawMessage(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
	})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if evalResp.Decision != DecisionAllow || evalResp.ReservationID == "" {
		t.Fatalf("unexpected Evaluate response: %+v", evalResp)
	}

	settleReq := SettleRequest{
		ReservationID:       evalResp.ReservationID,
		HTTPStatus:          200,
		ResponseContentType: "application/json",
		ResponseBody:        json.RawMessage(`{"choices":[{"message":{"content":"secret token sk-123"}}]}`),
	}
	if _, err := eng.Settle(ctx, id, settleReq); err == nil {
		t.Fatalf("expected initial Settle to fail on transient ledger error")
	}

	retryResp, err := eng.Settle(ctx, id, settleReq)
	if err != nil {
		t.Fatalf("retry Settle: %v", err)
	}
	if !retryResp.Settled {
		t.Fatalf("expected retry Settled=true, got %+v", retryResp)
	}
	if retryResp.HookDecision != "transform" {
		t.Fatalf("HookDecision = %q, want transform", retryResp.HookDecision)
	}
	if len(retryResp.TransformedBody) == 0 {
		t.Fatalf("expected non-empty TransformedBody on settle retry, got empty (%+v)", retryResp)
	}
	if retryResp.TransformedText != "[REDACTED]" {
		t.Fatalf("TransformedText = %q, want [REDACTED]", retryResp.TransformedText)
	}
}
