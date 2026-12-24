package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func bulkReplayed(t *testing.T, w *httptest.ResponseRecorder) bool {
	t.Helper()
	var resp BulkAdjustmentResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); w.Code != http.StatusOK || err != nil {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return resp.Replayed
}

// The single top-up route and adjustments:bulk must agree on which spellings
// are the same request.
func TestBulkAndSingleTopUpAgreeOnTheSameRequest(t *testing.T) {
	for _, tc := range []struct {
		name, amount, again string
		row, rowAgain       string
		same                bool
	}{
		{"trailing zero", "1.0", "1.00", `"principal_id":"alice"`, `"principal_id":"alice"`, true},
		{"no fraction", "1.00", "1", `"principal_id":"alice"`, `"principal_id":"alice"`, true},
		{"leading zero", "1.5", "01.50", `"principal_id":"alice"`, `"principal_id":"alice"`, true},
		{"scope spelled out", "1.5", "1.5", `"scope_key":"alice"`, `"scope_key":"principal:alice"`, true},
		{"another amount", "1.0", "1.01", `"principal_id":"alice"`, `"principal_id":"alice"`, false},
		{"another scope", "1.0", "1.0", `"principal_id":"alice"`, `"principal_id":"bob"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := budgetAdjustmentFixture(t)
			createSeatCostBudget(t, b, "seat")
			bulk := func(row, amount string) *httptest.ResponseRecorder {
				return b.call(http.MethodPost, "/api/v1/budgets/seat/adjustments:bulk", `{"idempotency_key":"k","mode":"top_up","unit":"cost","expires_in_seconds":3600,"items":[{`+row+`,"amount":"`+amount+`"}]}`)
			}
			if bulkReplayed(t, bulk(tc.row, tc.amount)) {
				t.Fatal("first request replayed")
			}
			second := bulk(tc.rowAgain, tc.again)
			if tc.same {
				if !bulkReplayed(t, second) {
					t.Fatal("same request applied again")
				}
			} else if second.Code != http.StatusConflict || !strings.Contains(second.Body.String(), "IDEMPOTENCY_CONFLICT") {
				t.Fatalf("different request: %d %s", second.Code, second.Body)
			}
		})
	}
}

// Receipts written by 2.2.0 pin the rows as they were sent. The fingerprint
// below came from the 2.2.0 code. It is stored data: never recompute it here.
func TestBulkRecognisesReceiptsWrittenBy220(t *testing.T) {
	const fingerprint = "66131b5c7535ed3e27393b9cb57abfb5777e70ea57412edd862fdd356b97c9f7"
	const body = `{"idempotency_key":"k1","mode":"top_up","unit":"cost","currency":"USD","expires_at":"2099-12-20T02:00:00+02:00","reason":" burst ","items":[{"principal_id":" alice ","amount":"1.0"},{"scope_key":"principal:bob","amount":"25.00","entry_id":"e-2","expected_revision":3}]}`
	run := budgets.BulkAdjustmentRun{TenantID: "tenant", BudgetID: "seat", IdempotencyKey: "k1", RequestSHA256: fingerprint, CreatedAt: apQuotaNow, Total: 2, Applied: 2}

	b, _ := budgetAdjustmentFixture(t)
	createSeatCostBudget(t, b, "seat")
	if _, _, err := budgets.SaveBulkAdjustmentRun(t.Context(), b.h.Store, "tenant", run); err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/budgets/seat/adjustments:bulk"
	if !bulkReplayed(t, b.call(http.MethodPost, path, body)) {
		t.Fatal("a 2.2.0 receipt was not recognized")
	}
	if w := b.call(http.MethodPost, path, strings.Replace(body, `"1.0"`, `"1.1"`, 1)); w.Code != http.StatusConflict {
		t.Fatalf("another request under a 2.2.0 receipt: %d %s", w.Code, w.Body)
	}

	// A 2.2.0 replica claims the key between this replica's check and claim.
	b, _ = budgetAdjustmentFixture(t)
	createSeatCostBudget(t, b, "seat")
	run.Applied, run.Pending = 0, true
	b.h.Store = &racedBulkClaim{MemoryStore: b.h.Store.(*resources.MemoryStore), run: run}
	if w := b.call(http.MethodPost, path, body); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "BULK_ADJUSTMENT_PENDING") {
		t.Fatalf("raced claim: %d %s", w.Code, w.Body)
	}
}

// During a rolling upgrade a retry may land on a 2.2.0 replica. The spelling
// the CLI writes has to give both releases the same fingerprint.
func TestBulkPlainRowsKeepThe220Fingerprint(t *testing.T) {
	b := budgets.Budget{ID: "seat", Partition: budgets.PartitionPerPrincipal}
	req := BulkAdjustmentRequest{IdempotencyKey: "k", Mode: "top_up", Unit: "cost", Items: []BulkAdjustmentItem{{PrincipalID: "alice", Amount: "25"}, {PrincipalID: "bob", Amount: "0.5", EntryID: "e-1"}}}
	now, err := bulkRequestHash("seat", req, "USD", func(it BulkAdjustmentItem) BulkAdjustmentItem { return canonicalBulkItem(b, it) })
	if err != nil {
		t.Fatal(err)
	}
	if by220, err := bulkRequestHash("seat", req, "USD", sentBulkItem); err != nil || now != by220 {
		t.Fatalf("%s != %s: %v", now, by220, err)
	}
}

type racedBulkClaim struct {
	*resources.MemoryStore
	run   budgets.BulkAdjustmentRun
	raced bool
}

func (s *racedBulkClaim) Put(ctx context.Context, r resources.Record, expected uint64) (resources.Record, error) {
	if r.Kind == budgets.KindBulkAdjustmentRun && !s.raced {
		s.raced = true
		if _, _, err := budgets.SaveBulkAdjustmentRun(ctx, s.MemoryStore, r.TenantID, s.run); err != nil {
			return resources.Record{}, err
		}
	}
	return s.MemoryStore.Put(ctx, r, expected)
}

// cancelsAfterClaim ends the request once its claim is stored.
type cancelsAfterClaim struct {
	*resources.MemoryStore
	cancel context.CancelFunc
}

func (s *cancelsAfterClaim) Put(ctx context.Context, r resources.Record, expected uint64) (resources.Record, error) {
	rec, err := s.MemoryStore.Put(ctx, r, expected)
	if r.Kind == budgets.KindBulkAdjustmentRun && expected == 0 {
		s.cancel()
	}
	if ctx.Err() != nil {
		return resources.Record{}, ctx.Err()
	}
	return rec, err
}

func (s *cancelsAfterClaim) ApplyBatch(ctx context.Context, tenant, kind string, ops []resources.BatchOp) ([]resources.Record, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return s.MemoryStore.ApplyBatch(ctx, tenant, kind, ops)
}

// A caller that times out or presses Ctrl-C must not leave a claimed run
// halfway: the same request later gets the receipt.
func TestBulkRunFinishesAfterTheCallerLeft(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	createSeatCostBudget(t, b, "seat")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b.h.Store = &cancelsAfterClaim{MemoryStore: b.h.Store.(*resources.MemoryStore), cancel: cancel}
	const path = "/api/v1/budgets/seat/adjustments:bulk"
	const body = `{"idempotency_key":"k","mode":"top_up","unit":"cost","expires_in_seconds":3600,"items":[{"principal_id":"alice","amount":"1"},{"principal_id":"bob","amount":"1"}]}`
	b.api.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body)))
	if ctx.Err() == nil {
		t.Fatal("the request was not cancelled")
	}
	w := b.call(http.MethodPost, path, body)
	var resp BulkAdjustmentResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || !resp.Replayed || resp.Applied != 2 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}
