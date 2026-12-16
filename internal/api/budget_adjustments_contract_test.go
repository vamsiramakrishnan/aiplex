package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const contractGrant = `{"scope_key":"alice","entry_id":"portal-42","amount":"6.00","expires_in_seconds":3600}`

func replaceGrantRecord(t *testing.T, b *budgetAPIFixture, path string, rev int, adj budgets.Adjustment) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(adj)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPut, path+"/adjustments", strings.NewReader(string(data)))
	r.Header.Set("If-Match", fmt.Sprint(rev))
	w := httptest.NewRecorder()
	b.api.ServeHTTP(w, r)
	return w
}

func grantRecord(t *testing.T, w *httptest.ResponseRecorder) budgets.Adjustment {
	t.Helper()
	var rec resources.Record
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &rec) != nil {
		t.Fatalf("grant: %d %.360s", w.Code, w.Body.String())
	}
	adj, err := budgets.DecodeAdjustment(rec.ID, rec.Spec)
	if err != nil {
		t.Fatal(err)
	}
	return adj
}

func TestGrantContractReplacementAndRevocation(t *testing.T) {
	for _, path := range []string{"/api/v1/budgets/class", "/api/v1/budgets/override-groups/pool"} {
		t.Run(path, func(t *testing.T) {
			b, _ := budgetAdjustmentFixture(t)
			createBulkTestSeatBudget(t, b, "class", "pool")
			adj := grantRecord(t, b.call(http.MethodPost, path+"/top-ups", contractGrant))
			grant := adj.Entries[0]
			if w := replaceGrantRecord(t, b, path, 0, adj); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "REVISION_CONFLICT") {
				t.Fatalf("stale PUT misclassified an active grant: %d %.240s", w.Code, w.Body.String())
			}
			for _, edit := range []func(*budgets.AdjustmentEntry){
				func(e *budgets.AdjustmentEntry) { e.Amount = "60.00" },
				func(e *budgets.AdjustmentEntry) { e.GrantedBy = "someone-else" },
				func(e *budgets.AdjustmentEntry) { e.ExpiresAt = nil },
				func(e *budgets.AdjustmentEntry) { e.Mode = budgets.AdjustmentModeOverrideLimit },
			} {
				adj.Entries[0] = grant
				edit(&adj.Entries[0])
				if w := replaceGrantRecord(t, b, path, 1, adj); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "TOP_UP_CONFLICT") {
					t.Fatalf("keyed grant rewritten by PUT: %d %.240s", w.Code, w.Body.String())
				}
			}
			adj.Entries[0] = grant
			adj.Entries = append(adj.Entries, budgets.AdjustmentEntry{ID: "override", Mode: budgets.AdjustmentModeOverrideLimit, Unit: "cost", Currency: "USD", Amount: "12.00"})
			grantRecord(t, replaceGrantRecord(t, b, path, 1, adj))
			w := b.call(http.MethodPost, path+"/top-ups", contractGrant)
			if len(grantRecord(t, w).Entries) != 2 || w.Header().Get("ETag") != `"2"` {
				t.Fatal("replay changed the grant or erased the override")
			}
			adj.Entries = adj.Entries[1:]
			grantRecord(t, replaceGrantRecord(t, b, path, 2, adj))
			adj.Entries = append(adj.Entries, grant)
			if w := replaceGrantRecord(t, b, path, 3, adj); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "TOP_UP_RETIRED") {
				t.Fatalf("revoked grant restored by PUT: %d %.240s", w.Code, w.Body.String())
			}
		})
	}
}

func TestGrantContractBlankKey(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	createBulkTestSeatBudget(t, b, "class", "")
	const path = "/api/v1/budgets/class"
	for _, key := range []string{`""`, `"   "`, `null`} {
		w := b.call(http.MethodPost, path+"/top-ups", strings.Replace(contractGrant, `"portal-42"`, key, 1))
		if w.Code != http.StatusBadRequest {
			t.Errorf("explicit blank key %s allocated a random grant: %d", key, w.Code)
		}
	}
	if w := b.call(http.MethodGet, path+"/adjustments", ""); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("invalid keys credited a principal: %.250s", w.Body.String())
	}
}

func TestGrantContractCapacityRetiresOnlyExpiredKeyedEntries(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	createBulkTestSeatBudget(t, b, "class", "")
	now := apQuotaNow
	b.h.clock = func() time.Time { return now }
	const path = "/api/v1/budgets/class/top-ups"
	post := func(i int) *httptest.ResponseRecorder {
		body := strings.Replace(contractGrant, "portal-42", fmt.Sprintf("grant-%d", i), 1)
		if i == 1 {
			body = strings.Replace(body, "3600", "1", 1)
		}
		return b.call(http.MethodPost, path, body)
	}
	for i := range budgets.MaxAdjustmentEntries {
		grantRecord(t, post(i))
	}
	if w := post(100); w.Code != http.StatusBadRequest {
		t.Fatalf("evicted an active grant: %d", w.Code)
	}
	if w := post(0); w.Code != http.StatusOK || w.Header().Get("X-Aiplex-Top-Up-Status") != "unchanged" {
		t.Fatal("full record rejected replay")
	}
	now = now.Add(time.Second)
	adj := grantRecord(t, post(100))
	if len(adj.Entries) != budgets.MaxAdjustmentEntries || adj.Entries[0].ID != "grant-0" || adj.Entries[1].ID != "grant-2" || adj.Entries[len(adj.Entries)-1].ID != "grant-100" {
		t.Fatal("wrong grant removed during rotation")
	}
	if w := post(1); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "TOP_UP_RETIRED") {
		t.Fatalf("late delivery of expired grant: %d %.160s", w.Code, w.Body.String())
	}
}

type lostGrantResponse struct {
	*resources.MemoryStore
	lost atomic.Bool
}

func (s *lostGrantResponse) ApplyBatch(ctx context.Context, tenant, kind string, ops []resources.BatchOp) ([]resources.Record, error) {
	saved, err := s.MemoryStore.ApplyBatch(ctx, tenant, kind, ops)
	if err == nil && s.lost.CompareAndSwap(false, true) {
		return nil, context.DeadlineExceeded
	}
	return saved, err
}

func TestGrantContractLostCommitReplyAcrossReplicas(t *testing.T) {
	a, ac := budgetAdjustmentFixture(t)
	b, bc := budgetAdjustmentFixture(t)
	store := &lostGrantResponse{MemoryStore: resources.NewMemoryStore()}
	a.h.Store, ac.Store, b.h.Store, bc.Store = store, store, store.MemoryStore, store.MemoryStore
	createBulkTestSeatBudget(t, a, "class", "")
	const path = "/api/v1/budgets/class/top-ups"
	if w := a.call(http.MethodPost, path, contractGrant); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("lost commit reply: %d", w.Code)
	}
	w := b.call(http.MethodPost, path, contractGrant)
	if len(grantRecord(t, w).Entries) != 1 || w.Header().Get("ETag") != `"1"` || w.Header().Get("X-Aiplex-Top-Up-Status") != "unchanged" {
		t.Fatal("retry of a lost reply created a second grant")
	}
}

// Interleave a second replica's entire grant/revoke cycle after the initial
// marker lookup and before this replica's create-only adjustment write.
type grantRaceStore struct {
	*resources.MemoryStore
	beforeCreate func()
}

func (s *grantRaceStore) Put(ctx context.Context, rec resources.Record, rev uint64) (resources.Record, error) {
	if rec.Kind == budgets.KindAdjustment {
		s.beforeCreate()
	}
	return s.MemoryStore.Put(ctx, rec, rev)
}

func (s *grantRaceStore) ApplyBatch(ctx context.Context, tenant, kind string, ops []resources.BatchOp) ([]resources.Record, error) {
	if kind == budgets.KindAdjustment {
		s.beforeCreate()
	}
	return s.MemoryStore.ApplyBatch(ctx, tenant, kind, ops)
}

func TestGrantContractStaleCreateAfterConcurrentRevocation(t *testing.T) {
	a, ac := budgetAdjustmentFixture(t)
	b, bc := budgetAdjustmentFixture(t)
	store := &grantRaceStore{MemoryStore: resources.NewMemoryStore()}
	a.h.Store, ac.Store, b.h.Store, bc.Store = store, store, store.MemoryStore, store.MemoryStore
	createBulkTestSeatBudget(t, b, "class", "")
	const path = "/api/v1/budgets/class"
	expiry := apQuotaNow.Add(time.Hour)
	adj := budgets.Adjustment{ScopeKey: "alice", Entries: []budgets.AdjustmentEntry{
		{ID: "portal-42", Mode: budgets.AdjustmentModeTopUp, Unit: "cost", Currency: "USD", Amount: "6.00", CreatedAt: apQuotaNow, ExpiresAt: &expiry},
	}}
	store.beforeCreate = func() {
		granted := grantRecord(t, replaceGrantRecord(t, b, path, 0, adj))
		request := httptest.NewRequest(http.MethodDelete, path+"/adjustments/"+granted.ID, nil)
		request.Header.Set("If-Match", "1")
		response := httptest.NewRecorder()
		b.api.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent {
			t.Fatalf("concurrent revoke: %d %.180s", response.Code, response.Body.String())
		}
	}
	if w := replaceGrantRecord(t, a, path, 0, adj); w.Code != http.StatusConflict {
		t.Fatalf("stale create restored revoked grant: %d %.180s", w.Code, w.Body.String())
	}
	if w := b.call(http.MethodPost, path+"/top-ups", contractGrant); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "TOP_UP_RETIRED") {
		t.Fatalf("delayed single delivery restored PUT grant: %d %.180s", w.Code, w.Body.String())
	}
	if w := b.call(http.MethodGet, path+"/adjustments", ""); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("rejected transaction left credits: %.180s", w.Body.String())
	}
}
