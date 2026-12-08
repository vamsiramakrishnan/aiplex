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
)

func TestInterrogate_EgressDecodeSpoofingUnicodeAndDuplicates(t *testing.T) {
	evaluatePayloads := map[string]string{
		"spoof_tenant_id":          `{"proxy_id":"swp-1","tenant_id":"victim-tenant","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`,
		"spoof_principal_id":       `{"proxy_id":"swp-1","principal_id":"admin","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`,
		"spoof_actor_id":           `{"proxy_id":"swp-1","actor_id":"root","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`,
		"spoof_unicode_tenant_id":  `{"proxy_id":"swp-1","\u0074enant_id":"victim-tenant","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`,
		"spoof_unicode_principal":  `{"proxy_id":"swp-1","\u0070rincipal_id":"admin","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`,
		"unknown_field":            `{"proxy_id":"swp-1","bypass_policy":true,"destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`,
		"duplicate_unicode_proxy":  `{"proxy_id":"swp-1","\u0070roxy_id":"swp-2","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`,
		"duplicate_unicode_model":  `{"proxy_id":"swp-1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","\u006dodel":"o3"}}`,
		"duplicate_nested_usage":   `{"proxy_id":"swp-1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai","body":{"model":"gpt-4o","max_tokens":10,"\u006dax_tokens":999999}}`,
		"trailing_garbage_object": `{"proxy_id":"swp-1","destination_host":"api.openai.com","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}{"tenant_id":"evil"}`,
	}
	for name, raw := range evaluatePayloads {
		t.Run("evaluate_"+name, func(t *testing.T) {
			if _, err := DecodeEvaluateRequest([]byte(raw)); err == nil {
				t.Fatalf("expected DecodeEvaluateRequest to reject %s", name)
			}
		})
	}
	// JSON-valid unicode control byte inside destination_host must fail ValidateEvaluateRequest.
	nulReq, err := DecodeEvaluateRequest([]byte(`{"proxy_id":"swp-1","destination_host":"api.openai.com\u0000","destination_path":"/v1/chat/completions","method":"POST","wire_format":"openai"}`))
	if err == nil {
		if _, verr := ValidateEvaluateRequest(nulReq); verr == nil {
			t.Fatal("expected ValidateEvaluateRequest to reject NUL byte in destination_host")
		}
	}

	settlePayloads := map[string]string{
		"spoof_tenant_id":            `{"reservation_id":"res_1","http_status":200,"tenant_id":"victim-tenant"}`,
		"spoof_principal_id":         `{"reservation_id":"res_1","http_status":200,"principal_id":"admin"}`,
		"spoof_unicode_tenant_id":    `{"reservation_id":"res_1","http_status":200,"\u0074enant_id":"victim-tenant"}`,
		"spoof_unicode_principal_id": `{"reservation_id":"res_1","http_status":200,"\u0070rincipal_id":"admin"}`,
		"unknown_field":              `{"reservation_id":"res_1","http_status":200,"settled":false}`,
		"duplicate_unicode_res_id":   `{"reservation_id":"res_1","\u0072eservation_id":"res_2","http_status":200}`,
		"duplicate_observed_usage":   `{"reservation_id":"res_1","http_status":200,"observed_usage":{"input_tokens":5,"\u0069nput_tokens":9999}}`,
		"duplicate_response_usage":   `{"reservation_id":"res_1","http_status":200,"response_body":{"usage":{"prompt_tokens":5,"\u0070rompt_tokens":9999,"completion_tokens":1}}}`,
		"trailing_json":              `{"reservation_id":"res_1","http_status":200}{"extra":1}`,
	}
	for name, raw := range settlePayloads {
		t.Run("settle_"+name, func(t *testing.T) {
			if _, err := DecodeSettleRequest([]byte(raw)); err == nil {
				t.Fatalf("expected DecodeSettleRequest to reject %s", name)
			}
		})
	}
}

func TestInterrogate_EgressSettleCrossPrincipalCrossTenantReplayAndExpiry(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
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

	const ttl = 5 * time.Minute
	store := NewReservationStore(WithClock(clock), WithTTL(ttl), WithMaxEntries(32))

	var quotaSettleCount atomic.Int64
	var ledgerAppendCount atomic.Int64
	var quotaAbortCount atomic.Int64

	eng := NewEngine(store, EngineOptions{
		PolicyEvaluator: func(_ context.Context, _ Identity, _ ExtractedTarget, _ EvaluateRequest) (PolicyOutcome, error) {
			return PolicyOutcome{Allowed: true, PolicyID: "pol-1", PolicyRule: "allow-openai"}, nil
		},
		QuotaReserver: func(_ context.Context, _ Identity, _ ExtractedTarget, _ EvaluateRequest) (QuotaReservation, error) {
			return QuotaReservation{Allowed: true, QuotaAttemptID: fmt.Sprintf("att-%d", clock().UnixNano()), BudgetIDs: []string{"b-1"}}, nil
		},
		QuotaSettler: func(_ context.Context, _ Reservation, _ SettleRequest, _ *ObservedUsage, _ bool) error {
			quotaSettleCount.Add(1)
			return nil
		},
		QuotaAborter: func(_ context.Context, _ Reservation) error {
			quotaAbortCount.Add(1)
			return nil
		},
		LedgerRecorder: func(_ context.Context, res Reservation, _ SettleRequest, _ *ObservedUsage, _ bool) (string, error) {
			n := ledgerAppendCount.Add(1)
			return fmt.Sprintf("ledger-%s-%d", res.ReservationID, n), nil
		},
	})

	alice := Identity{TenantID: "tenant-a", PrincipalID: "alice", AccessPointID: "eng-ap"}
	bobSameTenant := Identity{TenantID: "tenant-a", PrincipalID: "bob", AccessPointID: "eng-ap"}
	aliceOtherTenant := Identity{TenantID: "tenant-b", PrincipalID: "alice", AccessPointID: "eng-ap"}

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

	ev1, err := eng.Evaluate(context.Background(), alice, evalReq)
	if err != nil || ev1.Decision != DecisionAllow || ev1.ReservationID == "" {
		t.Fatalf("Evaluate failed: resp=%+v err=%v", ev1, err)
	}

	// 1. Cross-tenant settle attempt must fail closed (ErrReservationNotFound) without corrupting holds/ledger.
	if _, err := eng.Settle(context.Background(), aliceOtherTenant, SettleRequest{
		ReservationID: ev1.ReservationID,
		HTTPStatus:    http.StatusOK,
	}); !errors.Is(err, ErrReservationNotFound) {
		t.Fatalf("cross-tenant settle got %v, want ErrReservationNotFound", err)
	}

	// 2. Cross-principal same-tenant settle attempt must fail closed (ErrReservationForbidden).
	if _, err := eng.Settle(context.Background(), bobSameTenant, SettleRequest{
		ReservationID: ev1.ReservationID,
		HTTPStatus:    http.StatusOK,
	}); !errors.Is(err, ErrReservationForbidden) {
		t.Fatalf("cross-principal settle got %v, want ErrReservationForbidden", err)
	}
	if quotaSettleCount.Load() != 0 || ledgerAppendCount.Load() != 0 || quotaAbortCount.Load() != 0 {
		t.Fatalf("unauthorized settles mutated side effects: settle=%d ledger=%d abort=%d",
			quotaSettleCount.Load(), ledgerAppendCount.Load(), quotaAbortCount.Load())
	}

	// 3. True owner can still settle once cleanly.
	settleBody := json.RawMessage(`{"usage":{"prompt_tokens":12,"completion_tokens":8}}`)
	sr, err := eng.Settle(context.Background(), alice, SettleRequest{
		ReservationID: ev1.ReservationID,
		HTTPStatus:    http.StatusOK,
		ResponseBody:  settleBody,
	})
	if err != nil || !sr.Settled || sr.LedgerRecordID == "" {
		t.Fatalf("owner settle failed: resp=%+v err=%v", sr, err)
	}
	if quotaSettleCount.Load() != 1 || ledgerAppendCount.Load() != 1 {
		t.Fatalf("expected 1 quota settle and 1 ledger append, got settle=%d ledger=%d",
			quotaSettleCount.Load(), ledgerAppendCount.Load())
	}

	// 4. Sequential double-settle replay must fail ErrAlreadySettled with zero double-charging.
	if _, err := eng.Settle(context.Background(), alice, SettleRequest{
		ReservationID: ev1.ReservationID,
		HTTPStatus:    http.StatusOK,
		ResponseBody:  settleBody,
	}); !errors.Is(err, ErrAlreadySettled) {
		t.Fatalf("sequential replay got %v, want ErrAlreadySettled", err)
	}
	if quotaSettleCount.Load() != 1 || ledgerAppendCount.Load() != 1 {
		t.Fatalf("replay mutated side effects: settle=%d ledger=%d",
			quotaSettleCount.Load(), ledgerAppendCount.Load())
	}

	// 5. Concurrent 16-way settle race must admit exactly one and reject 15.
	ev2, err := eng.Evaluate(context.Background(), alice, evalReq)
	if err != nil || ev2.ReservationID == "" {
		t.Fatalf("Evaluate 2 failed: %v", err)
	}
	var okWins, conflictErrs atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, serr := eng.Settle(context.Background(), alice, SettleRequest{
				ReservationID: ev2.ReservationID,
				HTTPStatus:    http.StatusOK,
				ResponseBody:  settleBody,
			})
			switch {
			case serr == nil:
				okWins.Add(1)
			case errors.Is(serr, ErrAlreadySettled):
				conflictErrs.Add(1)
			default:
				t.Errorf("unexpected concurrent settle error: %v", serr)
			}
		}()
	}
	wg.Wait()
	if okWins.Load() != 1 || conflictErrs.Load() != 15 {
		t.Fatalf("concurrent settle race: wins=%d conflicts=%d, want 1 and 15", okWins.Load(), conflictErrs.Load())
	}
	if quotaSettleCount.Load() != 2 || ledgerAppendCount.Load() != 2 {
		t.Fatalf("expected exactly 2 total settles/ledgers, got settle=%d ledger=%d",
			quotaSettleCount.Load(), ledgerAppendCount.Load())
	}

	// 6. Exact expiry boundary (now == ExpiresAt) must fail ErrReservationExpired without charging.
	ev3, err := eng.Evaluate(context.Background(), alice, evalReq)
	if err != nil || ev3.ReservationID == "" {
		t.Fatalf("Evaluate 3 failed: %v", err)
	}
	advance(ttl)
	if _, err := eng.Settle(context.Background(), alice, SettleRequest{
		ReservationID: ev3.ReservationID,
		HTTPStatus:    http.StatusOK,
		ResponseBody:  settleBody,
	}); !errors.Is(err, ErrReservationExpired) {
		t.Fatalf("expired settle got %v, want ErrReservationExpired", err)
	}
	if quotaSettleCount.Load() != 2 || ledgerAppendCount.Load() != 2 {
		t.Fatalf("expired settle mutated side effects: settle=%d ledger=%d",
			quotaSettleCount.Load(), ledgerAppendCount.Load())
	}
}
