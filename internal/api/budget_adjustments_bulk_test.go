package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

type countingVersionedAdjustmentStore struct {
	resources.Store
	vs       resources.VersionedStore
	bp       resources.BatchPutter
	getCalls atomic.Int64
}

func (s *countingVersionedAdjustmentStore) KindVersion(tenant, kind string) uint64 {
	return s.vs.KindVersion(tenant, kind)
}

func (s *countingVersionedAdjustmentStore) PutBatch(ctx context.Context, items []resources.BatchPutItem) ([]resources.BatchPutResult, error) {
	return s.bp.PutBatch(ctx, items)
}

func (s *countingVersionedAdjustmentStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if kind == budgets.KindAdjustment {
		s.getCalls.Add(1)
	}
	return s.Store.Get(ctx, tenant, kind, id)
}

func createSeatCostBudget(t *testing.T, b *budgetAPIFixture, id string) {
	t.Helper()
	spec := `{
		"id":"` + id + `",
		"display_name":"Default seat",
		"limit":{"unit":"cost","currency":"USD","amount":"25.00"},
		"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},
		"partition":"per_principal",
		"members":{"groups":[` + apGroup("engineering") + `]}
	}`
	if w := b.call(http.MethodPut, "/api/v1/budgets/"+id, spec); w.Code != http.StatusOK {
		t.Fatalf("create %s: %d %s", id, w.Code, w.Body.String())
	}
}

func TestBulkAdjustDryRunIdempotencyConflictAndPartialFailures(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	createSeatCostBudget(t, b, "seat-bulk")

	// 1. Dry-run validates valid and invalid rows without writing anything.
	dryReq := BulkAdjustmentRequest{
		IdempotencyKey: "bulk-dry-1",
		DryRun:         true,
		Mode:           budgets.AdjustmentModeOverrideLimit,
		Unit:           budgets.UnitCost,
		Currency:       "USD",
		Reason:         "quarterly tier update",
		Items: []BulkAdjustmentItem{
			{PrincipalID: "alice", Amount: "100.00"},
			{PrincipalID: "bob", Amount: "-5.00"},
			{Amount: "50.00"}, // missing principal_id / scope_key
		},
	}
	rawDry, err := json.Marshal(dryReq)
	if err != nil {
		t.Fatal(err)
	}
	w := b.call(http.MethodPost, "/api/v1/budgets/seat-bulk/adjustments:bulk", string(rawDry))
	if w.Code != http.StatusOK {
		t.Fatalf("dry-run status = %d %s", w.Code, w.Body.String())
	}
	var dryResp BulkAdjustmentResponse
	if err := json.Unmarshal(w.Body.Bytes(), &dryResp); err != nil {
		t.Fatal(err)
	}
	if !dryResp.DryRun || dryResp.Total != 3 || dryResp.Valid != 1 || dryResp.Invalid != 2 || dryResp.Applied != 0 || dryResp.Failed != 2 {
		t.Fatalf("unexpected dry-run summary: %+v", dryResp)
	}
	if len(dryResp.Results) != 3 || dryResp.Results[0].Status != "valid" || dryResp.Results[1].Status != "invalid" || dryResp.Results[2].Status != "invalid" {
		t.Fatalf("unexpected dry-run rows: %+v", dryResp.Results)
	}
	// Ensure dry-run wrote zero adjustments and zero BulkAdjustmentRun records.
	if recs, err := b.h.Store.List(context.Background(), "tenant", budgets.KindAdjustment); err != nil || len(recs) != 0 {
		t.Fatalf("dry-run wrote adjustments: len=%d err=%v", len(recs), err)
	}
	if recs, err := b.h.Store.List(context.Background(), "tenant", budgets.KindBulkAdjustmentRun); err != nil || len(recs) != 0 {
		t.Fatalf("dry-run wrote bulk run: len=%d err=%v", len(recs), err)
	}

	// 2. Apply with partial failures (valid + invalid amount + revision conflict + duplicate principal multi-round).
	applyReq := BulkAdjustmentRequest{
		IdempotencyKey: "bulk-apply-1",
		Mode:           budgets.AdjustmentModeTopUp,
		Unit:           budgets.UnitCost,
		Currency:       "USD",
		Reason:         "sprint boost",
		Items: []BulkAdjustmentItem{
			{PrincipalID: "alice", Amount: "15.00", EntryID: "tu-alice-1"},
			{PrincipalID: "bob", Amount: "0.00"},                      // invalid: top-up must be positive
			{PrincipalID: "charlie", Amount: "10.00", ExpectedRev: 9}, // conflict: record does not exist
			{PrincipalID: "alice", Amount: "5.00", EntryID: "tu-alice-2"},
		},
	}
	rawApply, err := json.Marshal(applyReq)
	if err != nil {
		t.Fatal(err)
	}
	w = b.call(http.MethodPost, "/api/v1/budgets/seat-bulk/adjustments:bulk", string(rawApply))
	if w.Code != http.StatusOK {
		t.Fatalf("apply status = %d %s", w.Code, w.Body.String())
	}
	var applyResp BulkAdjustmentResponse
	if err := json.Unmarshal(w.Body.Bytes(), &applyResp); err != nil {
		t.Fatal(err)
	}
	if applyResp.Replayed || applyResp.ResultsTruncated || applyResp.Total != 4 || applyResp.Applied != 2 || applyResp.Failed != 2 {
		t.Fatalf("unexpected apply response: %+v", applyResp)
	}
	if applyResp.Results[0].Status != "applied" || applyResp.Results[0].Revision != 1 ||
		applyResp.Results[1].Status != "failed" ||
		applyResp.Results[2].Status != "failed" ||
		applyResp.Results[3].Status != "applied" || applyResp.Results[3].Revision != 2 {
		t.Fatalf("unexpected apply per-row results: %+v", applyResp.Results)
	}

	// 3. Exact idempotency replay returns cached result without re-applying.
	wReplay := b.call(http.MethodPost, "/api/v1/budgets/seat-bulk/adjustments:bulk", string(rawApply))
	if wReplay.Code != http.StatusOK {
		t.Fatalf("replay status = %d %s", wReplay.Code, wReplay.Body.String())
	}
	var replayResp BulkAdjustmentResponse
	if err := json.Unmarshal(wReplay.Body.Bytes(), &replayResp); err != nil {
		t.Fatal(err)
	}
	if !replayResp.Replayed || replayResp.ResultsTruncated || replayResp.Total != 4 || replayResp.Applied != 2 || replayResp.Failed != 2 || len(replayResp.Results) != 4 {
		t.Fatalf("unexpected replay response: %+v", replayResp)
	}
	// Verify alice's record still has revision 2 (no duplicate application).
	aliceAdjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "seat-bulk", "principal:alice")
	aliceRec, err := b.h.Store.Get(context.Background(), "tenant", budgets.KindAdjustment, aliceAdjID)
	if err != nil || aliceRec.Revision != 2 {
		t.Fatalf("alice adjustment changed after replay: rev=%d err=%v", aliceRec.Revision, err)
	}

	// 4. Same idempotency_key with different payload returns 409 IDEMPOTENCY_CONFLICT.
	conflictReq := applyReq
	conflictReq.Items = []BulkAdjustmentItem{{PrincipalID: "alice", Amount: "99.00"}}
	rawConflict, err := json.Marshal(conflictReq)
	if err != nil {
		t.Fatal(err)
	}
	wConflict := b.call(http.MethodPost, "/api/v1/budgets/seat-bulk/adjustments:bulk", string(rawConflict))
	if wConflict.Code != http.StatusConflict || !strings.Contains(wConflict.Body.String(), "IDEMPOTENCY_CONFLICT") {
		t.Fatalf("expected 409 IDEMPOTENCY_CONFLICT, got %d %s", wConflict.Code, wConflict.Body.String())
	}

	// 5. Non-admin is forbidden and >20,000 items is rejected with 400.
	b.role(models.RoleDeployer)
	if wDen := b.call(http.MethodPost, "/api/v1/budgets/seat-bulk/adjustments:bulk", string(rawApply)); wDen.Code != http.StatusForbidden {
		t.Fatalf("deployer bulk POST = %d, want 403", wDen.Code)
	}
	b.role(models.RoleAdmin)
	tooMany := make([]BulkAdjustmentItem, maxBulkAdjustmentItems+1)
	for i := range tooMany {
		tooMany[i] = BulkAdjustmentItem{PrincipalID: fmt.Sprintf("u-%d", i), Amount: "1.00"}
	}
	rawTooMany, err := json.Marshal(BulkAdjustmentRequest{
		IdempotencyKey: "bulk-too-many",
		Mode:           budgets.AdjustmentModeOverrideLimit,
		Unit:           budgets.UnitCost,
		Currency:       "USD",
		Items:          tooMany,
	})
	if err != nil {
		t.Fatal(err)
	}
	if wBig := b.call(http.MethodPost, "/api/v1/budgets/seat-bulk/adjustments:bulk", string(rawTooMany)); wBig.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >20000 items, got %d %s", wBig.Code, wBig.Body.String())
	}
}

func TestBulkAdjust20000ItemsCapsStoredRunAndReturnsFullResponse(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	createSeatCostBudget(t, b, "seat-20k")

	const count = maxBulkAdjustmentItems // 20,000
	items := make([]BulkAdjustmentItem, count)
	for i := 0; i < count; i++ {
		items[i] = BulkAdjustmentItem{
			PrincipalID: fmt.Sprintf("user-%05d", i),
			Amount:      "40.00",
		}
	}
	req := BulkAdjustmentRequest{
		IdempotencyKey: "bulk-20k-run",
		Mode:           budgets.AdjustmentModeOverrideLimit,
		Unit:           budgets.UnitCost,
		Currency:       "USD",
		Reason:         "enterprise rollout",
		Items:          items,
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}

	w := b.call(http.MethodPost, "/api/v1/budgets/seat-20k/adjustments:bulk", string(raw))
	if w.Code != http.StatusOK {
		t.Fatalf("20k bulk POST failed: %d %s", w.Code, w.Body.String())
	}
	var resp BulkAdjustmentResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Total != count || resp.Applied != count || resp.Failed != 0 || resp.Replayed || resp.ResultsTruncated {
		t.Fatalf("unexpected 20k summary: total=%d applied=%d failed=%d replayed=%v truncated=%v",
			resp.Total, resp.Applied, resp.Failed, resp.Replayed, resp.ResultsTruncated)
	}
	if len(resp.Results) != count {
		t.Fatalf("expected full %d per-row results in HTTP response, got %d", count, len(resp.Results))
	}
	if resp.Results[0].Status != "applied" || resp.Results[count-1].Status != "applied" {
		t.Fatalf("unexpected boundary row status: first=%+v last=%+v", resp.Results[0], resp.Results[count-1])
	}

	// Stored KindBulkAdjustmentRun must stay well under the 1 MiB resources.Record cap.
	runID := budgets.BulkAdjustmentRunResourceID("seat-20k", "bulk-20k-run")
	rec, err := b.h.Store.Get(context.Background(), "tenant", budgets.KindBulkAdjustmentRun, runID)
	if err != nil {
		t.Fatalf("stored bulk run missing: %v", err)
	}
	if len(rec.Spec) >= 1<<20 || len(rec.Spec) > maxStoredBulkResultBytes {
		t.Fatalf("stored bulk run exceeds cap: %d bytes", len(rec.Spec))
	}
	storedRun, err := budgets.DecodeBulkAdjustmentRun(rec.ID, rec.Spec)
	if err != nil {
		t.Fatalf("decode stored bulk run: %v", err)
	}
	if storedRun.Total != count || storedRun.Applied != count || len(storedRun.Results) > budgets.MaxBulkAdjustmentRows {
		t.Fatalf("unexpected stored bulk run: total=%d applied=%d results=%d", storedRun.Total, storedRun.Applied, len(storedRun.Results))
	}

	// Replaying the 20,000-item request succeeds via idempotency and marks ResultsTruncated=true.
	wReplay := b.call(http.MethodPost, "/api/v1/budgets/seat-20k/adjustments:bulk", string(raw))
	if wReplay.Code != http.StatusOK {
		t.Fatalf("20k replay failed: %d %s", wReplay.Code, wReplay.Body.String())
	}
	var replayResp BulkAdjustmentResponse
	if err := json.Unmarshal(wReplay.Body.Bytes(), &replayResp); err != nil {
		t.Fatal(err)
	}
	if !replayResp.Replayed || !replayResp.ResultsTruncated || replayResp.Total != count || replayResp.Applied != count {
		t.Fatalf("unexpected 20k replay response: %+v", replayResp)
	}
}

func TestBulkAdjustTargetedCacheInvalidationPreservesUnaffectedPrincipals(t *testing.T) {
	b := budgetAPINew(t, true)
	b.role(models.RoleAdmin)

	mem := resources.NewMemoryStore()
	counting := &countingVersionedAdjustmentStore{
		Store: mem,
		vs:    mem,
		bp:    mem,
	}
	b.h.Store = counting
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	cache := NewAdjustmentCache(counting)
	cache.Now = func() time.Time { return now }

	budgetRouter := chi.NewRouter()
	budgetRouter.Route("/api/v1", func(r chi.Router) {
		b.h.MountBudgets(r)
	})
	adjRouter := chi.NewRouter()
	adjRouter.Route("/api/v1/budgets", func(r chi.Router) {
		b.h.MountBudgetAdjustments(r, cache)
	})
	b.api = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), keyRequestID, "req-bulk-cache")
		if b.identity != nil {
			ctx = context.WithValue(ctx, keyWIFIdentity, b.identity)
			ctx = context.WithValue(ctx, keyWIFAccess, b.access)
		}
		req := r.WithContext(ctx)
		if strings.Contains(r.URL.Path, "/adjustments") || strings.Contains(r.URL.Path, "/top-ups") {
			adjRouter.ServeHTTP(w, req)
			return
		}
		budgetRouter.ServeHTTP(w, req)
	})

	createSeatCostBudget(t, b, "seat-cache")

	// Warm cache for alice, bob, and charlie (3 cold Store.Get calls).
	for _, user := range []string{"principal:alice", "principal:bob", "principal:charlie"} {
		adj, found, err := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-cache", user)
		if err != nil || found || adj != nil {
			t.Fatalf("initial cache.Get(%s) = (%+v, %v, %v)", user, adj, found, err)
		}
	}
	if got := counting.getCalls.Load(); got != 3 {
		t.Fatalf("expected 3 cold Store.Get calls, got %d", got)
	}

	// Bulk-adjust ONLY alice and bob.
	raw, err := json.Marshal(BulkAdjustmentRequest{
		IdempotencyKey: "bulk-targeted-inval",
		Mode:           budgets.AdjustmentModeOverrideLimit,
		Unit:           budgets.UnitCost,
		Currency:       "USD",
		Items: []BulkAdjustmentItem{
			{PrincipalID: "alice", Amount: "75.00"},
			{PrincipalID: "bob", Amount: "80.00"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if w := b.call(http.MethodPost, "/api/v1/budgets/seat-cache/adjustments:bulk", string(raw)); w.Code != http.StatusOK {
		t.Fatalf("bulk adjust failed: %d %s", w.Code, w.Body.String())
	}

	// Charlie was untouched: cache.Get MUST be a cache HIT (zero extra Store.Get calls).
	beforeCharlie := counting.getCalls.Load()
	cAdj, cFound, cErr := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-cache", "principal:charlie")
	if cErr != nil || cFound || cAdj != nil {
		t.Fatalf("charlie cache.Get = (%+v, %v, %v)", cAdj, cFound, cErr)
	}
	if afterCharlie := counting.getCalls.Load(); afterCharlie != beforeCharlie {
		t.Fatalf("expected charlie cache hit without full-tenant wipe: Store.Get increased from %d to %d", beforeCharlie, afterCharlie)
	}

	// Alice and bob were evicted selectively and read fresh overrides immediately.
	aAdj, aFound, aErr := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-cache", "principal:alice")
	if aErr != nil || !aFound || len(aAdj.Entries) != 1 || aAdj.Entries[0].Amount != "75.00" {
		t.Fatalf("alice fresh cache.Get = (%+v, %v, %v)", aAdj, aFound, aErr)
	}
	bAdj, bFound, bErr := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-cache", "principal:bob")
	if bErr != nil || !bFound || len(bAdj.Entries) != 1 || bAdj.Entries[0].Amount != "80.00" {
		t.Fatalf("bob fresh cache.Get = (%+v, %v, %v)", bAdj, bFound, bErr)
	}
	if finalGets := counting.getCalls.Load(); finalGets != beforeCharlie+2 {
		t.Fatalf("expected exactly 2 targeted Store.Get calls for alice+bob, got %d (before=%d)", finalGets, beforeCharlie)
	}
}

func TestAdjustmentCacheExternalWriteAfterLocalWriteNotHidden(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	mem := resources.NewMemoryStore()
	cache := NewAdjustmentCache(mem)
	cache.Now = func() time.Time { return now }

	aliceAdjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "seat-cache", "principal:alice")
	charlieAdjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "seat-cache", "principal:charlie")

	// Warm cache for alice and charlie.
	for _, scope := range []string{"principal:alice", "principal:charlie"} {
		if _, found, err := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-cache", scope); err != nil || found {
			t.Fatalf("initial cache.Get(%s) found=%v err=%v", scope, found, err)
		}
	}

	// Simulate NoteLocalWrites called with 2 IDs when only 1 store write occurred,
	// then an external writer mutates charlie directly in the store.
	specAlice, err := json.Marshal(budgets.Adjustment{
		ID:          aliceAdjID,
		TargetKind:  budgets.AdjustmentTargetBudget,
		TargetID:    "seat-cache",
		ScopeKey:    "principal:alice",
		PrincipalID: "alice",
		Entries: []budgets.AdjustmentEntry{{
			ID:        "e-alice",
			Mode:      budgets.AdjustmentModeOverrideLimit,
			Unit:      budgets.UnitCost,
			Currency:  "USD",
			Amount:    "50.00",
			CreatedAt: now,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mem.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     budgets.KindAdjustment,
		ID:       aliceAdjID,
		Spec:     specAlice,
	}, 0); err != nil {
		t.Fatal(err)
	}
	cache.NoteLocalWrites("tenant", aliceAdjID, aliceAdjID)

	specCharlie, err := json.Marshal(budgets.Adjustment{
		ID:          charlieAdjID,
		TargetKind:  budgets.AdjustmentTargetBudget,
		TargetID:    "seat-cache",
		ScopeKey:    "principal:charlie",
		PrincipalID: "charlie",
		Entries: []budgets.AdjustmentEntry{{
			ID:        "e-charlie",
			Mode:      budgets.AdjustmentModeOverrideLimit,
			Unit:      budgets.UnitCost,
			Currency:  "USD",
			Amount:    "199.00",
			CreatedAt: now,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mem.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     budgets.KindAdjustment,
		ID:       charlieAdjID,
		Spec:     specCharlie,
	}, 0); err != nil {
		t.Fatal(err)
	}

	gotCharlie, found, err := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-cache", "principal:charlie")
	if err != nil || !found || gotCharlie == nil || len(gotCharlie.Entries) != 1 || gotCharlie.Entries[0].Amount != "199.00" {
		t.Fatalf("stale cached charlie hid external store write: got=%+v found=%v err=%v", gotCharlie, found, err)
	}
}

func TestBulkAdjustCanonicalIdempotencyHashTimezoneAndWhitespace(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	createSeatCostBudget(t, b, "seat-tz")

	bodyFirst := `{
		"idempotency_key": "bulk-tz-1",
		"mode": "top_up",
		"unit": "cost",
		"currency": "USD",
		"expires_at": "2026-12-20T02:00:00+02:00",
		"reason": "  sprint burst  ",
		"items": [
			{"principal_id": " alice ", "amount": " 25.00 ", "entry_id": " ent-1 "}
		]
	}`
	w1 := b.call(http.MethodPost, "/api/v1/budgets/seat-tz/adjustments:bulk", bodyFirst)
	if w1.Code != http.StatusOK {
		t.Fatalf("first bulk request = %d %s", w1.Code, w1.Body.String())
	}

	bodyReplay := `{
		"idempotency_key": "bulk-tz-1",
		"mode": "top_up",
		"unit": "cost",
		"currency": "USD",
		"expires_at": "2026-12-20T00:00:00Z",
		"expires_in_seconds": 0,
		"reason": "sprint burst",
		"items": [
			{"principal_id": "alice", "amount": "25.00", "entry_id": "ent-1"}
		]
	}`
	w2 := b.call(http.MethodPost, "/api/v1/budgets/seat-tz/adjustments:bulk", bodyReplay)
	if w2.Code != http.StatusOK {
		t.Fatalf("equivalent replay bulk request = %d %s, want 200 Replayed", w2.Code, w2.Body.String())
	}
	var resp2 BulkAdjustmentResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if !resp2.Replayed || resp2.Applied != 1 {
		t.Fatalf("expected Replayed=true Applied=1, got %+v", resp2)
	}
}
