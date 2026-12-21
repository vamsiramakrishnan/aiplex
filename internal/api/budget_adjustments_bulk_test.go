package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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

type spyNoListAdjustmentStore struct {
	*resources.MemoryStore
	listCalls atomic.Int64
}

func (s *spyNoListAdjustmentStore) List(ctx context.Context, tenant, kind string) ([]resources.Record, error) {
	if kind == budgets.KindAdjustment {
		s.listCalls.Add(1)
		return nil, errors.New("unexpected full-tenant Store.List scan")
	}
	return s.MemoryStore.List(ctx, tenant, kind)
}

func (s *spyNoListAdjustmentStore) ListPage(ctx context.Context, tenant, kind string, q resources.Query) (resources.Page, error) {
	return s.MemoryStore.ListPage(ctx, tenant, kind, q)
}

func (s *spyNoListAdjustmentStore) ApplyBatch(ctx context.Context, tenant, kind string, ops []resources.BatchOp) ([]resources.Record, error) {
	return s.MemoryStore.ApplyBatch(ctx, tenant, kind, ops)
}

func (s *spyNoListAdjustmentStore) KindVersion(tenant, kind string) uint64 {
	return s.MemoryStore.KindVersion(tenant, kind)
}

var (
	_ resources.Store          = (*spyNoListAdjustmentStore)(nil)
	_ resources.PagedStore     = (*spyNoListAdjustmentStore)(nil)
	_ resources.BatchStore     = (*spyNoListAdjustmentStore)(nil)
	_ resources.VersionedStore = (*spyNoListAdjustmentStore)(nil)
)

func createBulkTestSeatBudget(t *testing.T, b *budgetAPIFixture, id, overrideGroup string) {
	t.Helper()
	ogLine := ""
	if overrideGroup != "" {
		ogLine = fmt.Sprintf(`"override_group":%q,`, overrideGroup)
	}
	spec := `{
		"id":` + fmt.Sprintf("%q", id) + `,
		"display_name":"Seat budget",
		` + ogLine + `
		"limit":{"unit":"cost","currency":"USD","amount":"25.00"},
		"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},
		"partition":"per_principal",
		"members":{"groups":[` + apGroup("engineering") + `]}
	}`
	if w := b.call(http.MethodPut, "/api/v1/budgets/"+id, spec); w.Code != http.StatusOK {
		t.Fatalf("create budget %s: %d %s", id, w.Code, w.Body.String())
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
		"expires_at": "2099-12-20T02:00:00+02:00",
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
		"expires_at": "2099-12-20T00:00:00Z",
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

func buildReplaceBulkPayload(t *testing.T, n int, prefix string) string {
	t.Helper()
	items := make([]BulkBudgetAdjustmentItem, n)
	for i := 0; i < n; i++ {
		items[i] = BulkBudgetAdjustmentItem{
			ScopeKey: fmt.Sprintf("principal:%s-%05d", prefix, i),
			Entries: []budgets.AdjustmentEntry{{
				ID:       "tier-ovr",
				Mode:     budgets.AdjustmentModeOverrideLimit,
				Unit:     budgets.UnitCost,
				Currency: "USD",
				Amount:   "50.00",
			}},
		}
	}
	raw, err := json.Marshal(BulkBudgetAdjustmentsRequest{
		BatchID: "replace-" + prefix,
		Mode:    BulkAdjustmentModeReplace,
		Items:   items,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestBulkBudgetAdjustmentReplaceOver500And20KScale(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	createBulkTestSeatBudget(t, b, "seat-500", "og-500")
	createBulkTestSeatBudget(t, b, "seat-20k", "og-20k")

	// > 500 items exercises multi-chunk transactional splitting (3 chunks of 250/250/21).
	w := b.call(http.MethodPost, "/api/v1/budgets/override-groups/og-500/adjustments:bulk", buildReplaceBulkPayload(t, 521, "u"))
	if w.Code != http.StatusOK {
		t.Fatalf("521-item bulk replace failed: %d %s", w.Code, w.Body.String())
	}
	if w.Body.Len() >= 2048 {
		t.Fatalf("bulk receipt exceeded 2 KiB: %d bytes", w.Body.Len())
	}
	var receipt500 BulkBudgetAdjustmentsReceipt
	if err := json.Unmarshal(w.Body.Bytes(), &receipt500); err != nil {
		t.Fatal(err)
	}
	if receipt500.Total != 521 || receipt500.Applied != 521 || receipt500.Chunks != 3 || receipt500.ChunkSize != BulkAdjustmentChunkSize {
		t.Fatalf("unexpected 521-item receipt: %+v", receipt500)
	}

	// Spot-check stored record via store Get.
	adjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetOverrideGroup, "og-500", "principal:u-00520")
	if _, err := b.h.Store.Get(context.Background(), "tenant", budgets.KindAdjustment, adjID); err != nil {
		t.Fatalf("stored 521st adjustment missing: %v", err)
	}

	// 20,000 items exercises 20K scale target in 80 x 250-op chunks with a compact receipt (< 2 KiB).
	payload20K := buildReplaceBulkPayload(t, 20000, "p")
	w20k := b.call(http.MethodPost, "/api/v1/budgets/override-groups/og-20k/adjustments:bulk", payload20K)
	if w20k.Code != http.StatusOK {
		t.Fatalf("20k bulk replace failed: %d %s", w20k.Code, w20k.Body.String())
	}
	if w20k.Body.Len() >= 2048 {
		t.Fatalf("20k bulk receipt exceeded 2 KiB: %d bytes (%s)", w20k.Body.Len(), w20k.Body.String())
	}
	var receipt20k BulkBudgetAdjustmentsReceipt
	if err := json.Unmarshal(w20k.Body.Bytes(), &receipt20k); err != nil {
		t.Fatal(err)
	}
	if receipt20k.Total != 20000 || receipt20k.Applied != 20000 || receipt20k.Chunks != 80 {
		t.Fatalf("unexpected 20k receipt: %+v", receipt20k)
	}
}

func TestBulkBudgetAdjustmentTopUpIdempotencyAndConflict(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	now := apQuotaNow
	b.h.clock = func() time.Time { return now }
	createBulkTestSeatBudget(t, b, "seat-topup", "og-topup")

	// Top-up without batch_id and without item entry_id must fail closed (never random IDs).
	missingIDReq, _ := json.Marshal(BulkBudgetAdjustmentsRequest{
		Mode: BulkAdjustmentModeTopUp,
		Items: []BulkBudgetAdjustmentItem{{
			ScopeKey:         "principal:alice",
			Amount:           "5.00",
			ExpiresInSeconds: 3600,
		}},
	})
	if w := b.call(http.MethodPost, "/api/v1/budgets/override-groups/og-topup/adjustments:bulk", string(missingIDReq)); w.Code != http.StatusBadRequest {
		t.Fatalf("missing batch_id and entry_id status = %d %s, want 400", w.Code, w.Body.String())
	}

	// Commit 250 items in two transactions (one adjustment and one claim per row) using batch_id="grant-nov" + expires_in_seconds.
	items300 := make([]BulkBudgetAdjustmentItem, 300)
	for i := 0; i < 300; i++ {
		items300[i] = BulkBudgetAdjustmentItem{
			ScopeKey:         fmt.Sprintf("principal:eng-%04d", i),
			Amount:           "5.00",
			ExpiresInSeconds: 3600,
			Reason:           "nov-credit",
		}
	}
	first250, _ := json.Marshal(BulkBudgetAdjustmentsRequest{
		BatchID: "grant-nov",
		Mode:    BulkAdjustmentModeTopUp,
		Items:   items300[:250],
	})
	w1 := b.call(http.MethodPost, "/api/v1/budgets/override-groups/og-topup/adjustments:bulk", string(first250))
	if w1.Code != http.StatusOK {
		t.Fatalf("first 250 top-up: %d %s", w1.Code, w1.Body.String())
	}
	var r1 BulkBudgetAdjustmentsReceipt
	if err := json.Unmarshal(w1.Body.Bytes(), &r1); err != nil {
		t.Fatal(err)
	}
	if r1.Applied != 250 || r1.Chunks != 2 || r1.SkippedIdempotent != 0 {
		t.Fatalf("unexpected r1 = %+v", r1)
	}

	// Advance clock and retry all 300 items with same batch_id + expires_in_seconds.
	// First 250 must skip idempotently; remaining 50 apply in 1 chunk.
	now = now.Add(5 * time.Minute)
	full300, _ := json.Marshal(BulkBudgetAdjustmentsRequest{
		BatchID: "grant-nov",
		Mode:    BulkAdjustmentModeTopUp,
		Items:   items300,
	})
	w2 := b.call(http.MethodPost, "/api/v1/budgets/override-groups/og-topup/adjustments:bulk", string(full300))
	if w2.Code != http.StatusOK {
		t.Fatalf("partial-retry 300 top-up: %d %s", w2.Code, w2.Body.String())
	}
	var r2 BulkBudgetAdjustmentsReceipt
	if err := json.Unmarshal(w2.Body.Bytes(), &r2); err != nil {
		t.Fatal(err)
	}
	if r2.Applied != 50 || r2.SkippedIdempotent != 250 || r2.Chunks != 1 {
		t.Fatalf("unexpected partial retry receipt = %+v", r2)
	}

	// Verify derived entry ID uses valid hyphenated format (no ':') and didn't duplicate.
	adjID0 := budgets.AdjustmentResourceID(budgets.AdjustmentTargetOverrideGroup, "og-topup", "principal:eng-0000")
	rec0, err := b.h.Store.Get(context.Background(), "tenant", budgets.KindAdjustment, adjID0)
	if err != nil {
		t.Fatal(err)
	}
	adj0, err := budgets.DecodeAdjustment(rec0.ID, rec0.Spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := adj0.Validate(); err != nil {
		t.Fatalf("adj0 validate: %v", err)
	}
	if len(adj0.Entries) != 1 || !strings.HasPrefix(adj0.Entries[0].ID, "bulk-") || strings.Contains(adj0.Entries[0].ID, ":") {
		t.Fatalf("unexpected stored top-up entries: %+v", adj0.Entries)
	}

	// Same batch_id + conflicting amount must fail with 409 TOP_UP_CONFLICT.
	conflictReq, _ := json.Marshal(BulkBudgetAdjustmentsRequest{
		BatchID: "grant-nov",
		Mode:    BulkAdjustmentModeTopUp,
		Items: []BulkBudgetAdjustmentItem{{
			ScopeKey:         "principal:eng-0000",
			Amount:           "9.00",
			ExpiresInSeconds: 3600,
			Reason:           "nov-credit",
		}},
	})
	wc := b.call(http.MethodPost, "/api/v1/budgets/override-groups/og-topup/adjustments:bulk", string(conflictReq))
	if wc.Code != http.StatusConflict {
		t.Fatalf("conflicting batch top-up status = %d %s, want 409", wc.Code, wc.Body.String())
	}
	var apiErr models.APIError
	if err := json.Unmarshal(wc.Body.Bytes(), &apiErr); err != nil || apiErr.Code != "TOP_UP_CONFLICT" {
		t.Fatalf("conflicting top-up error = %s, want TOP_UP_CONFLICT", wc.Body.String())
	}
}

func TestBulkBudgetAdjustmentValidationDeleteRBACAndOverrideGroup(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	createBulkTestSeatBudget(t, b, "seat-del", "eng-seats")

	// Non-admin (deployer) gets 403.
	b.role(models.RoleDeployer)
	if w := b.call(http.MethodPost, "/api/v1/budgets/override-groups/eng-seats/adjustments:bulk", buildReplaceBulkPayload(t, 2, "x")); w.Code != http.StatusForbidden {
		t.Fatalf("non-admin bulk POST status = %d, want 403", w.Code)
	}
	b.role(models.RoleAdmin)

	// Duplicate normalized scope keys ("alice" and "principal:alice") rejected before writing anything.
	dupReq, _ := json.Marshal(BulkBudgetAdjustmentsRequest{
		Mode: BulkAdjustmentModeReplace,
		Items: []BulkBudgetAdjustmentItem{
			{ScopeKey: "alice", Entries: []budgets.AdjustmentEntry{}},
			{ScopeKey: "principal:alice", Entries: []budgets.AdjustmentEntry{}},
		},
	})
	if w := b.call(http.MethodPost, "/api/v1/budgets/override-groups/eng-seats/adjustments:bulk", string(dupReq)); w.Code != http.StatusBadRequest {
		t.Fatalf("duplicate scope_key status = %d %s, want 400", w.Code, w.Body.String())
	}
	adjAlice := budgets.AdjustmentResourceID(budgets.AdjustmentTargetOverrideGroup, "eng-seats", "principal:alice")
	if _, err := b.h.Store.Get(context.Background(), "tenant", budgets.KindAdjustment, adjAlice); !errors.Is(err, resources.ErrNotFound) {
		t.Fatalf("duplicate scope_key should write zero records, got err=%v", err)
	}

	// Mode-field mismatch errors.
	badReplace, _ := json.Marshal(BulkBudgetAdjustmentsRequest{
		Mode: BulkAdjustmentModeReplace,
		Items: []BulkBudgetAdjustmentItem{{
			ScopeKey:         "principal:alice",
			Entries:          []budgets.AdjustmentEntry{},
			Amount:           "1.00",
			ExpiresInSeconds: 60,
		}},
	})
	if w := b.call(http.MethodPost, "/api/v1/budgets/override-groups/eng-seats/adjustments:bulk", string(badReplace)); w.Code != http.StatusBadRequest {
		t.Fatalf("replace with top_up fields status = %d, want 400", w.Code)
	}
	badTopUp, _ := json.Marshal(BulkBudgetAdjustmentsRequest{
		BatchID: "b1",
		Mode:    BulkAdjustmentModeTopUp,
		Items: []BulkBudgetAdjustmentItem{{
			ScopeKey:         "principal:alice",
			Amount:           "1.00",
			ExpiresInSeconds: 60,
			Entries:          []budgets.AdjustmentEntry{},
		}},
	})
	if w := b.call(http.MethodPost, "/api/v1/budgets/override-groups/eng-seats/adjustments:bulk", string(badTopUp)); w.Code != http.StatusBadRequest {
		t.Fatalf("top_up with entries field status = %d, want 400", w.Code)
	}

	// Override-group bulk replace followed by override-group bulk delete.
	ogPayload := buildReplaceBulkPayload(t, 2, "og")
	wog := b.call(http.MethodPost, "/api/v1/budgets/override-groups/eng-seats/adjustments:bulk", ogPayload)
	if wog.Code != http.StatusOK {
		t.Fatalf("override-group bulk replace: %d %s", wog.Code, wog.Body.String())
	}
	var ogReceipt BulkBudgetAdjustmentsReceipt
	if err := json.Unmarshal(wog.Body.Bytes(), &ogReceipt); err != nil {
		t.Fatal(err)
	}
	if ogReceipt.TargetKind != budgets.AdjustmentTargetOverrideGroup || ogReceipt.TargetID != "eng-seats" || ogReceipt.Applied != 2 {
		t.Fatalf("unexpected override-group receipt: %+v", ogReceipt)
	}

	// Delete 1 existing and 1 missing record via override-group :bulk.
	delReq, _ := json.Marshal(BulkBudgetAdjustmentsRequest{
		Mode: BulkAdjustmentModeDelete,
		Items: []BulkBudgetAdjustmentItem{
			{ScopeKey: "principal:og-00000"},
			{ScopeKey: "principal:missing"},
		},
	})
	wd := b.call(http.MethodPost, "/api/v1/budgets/override-groups/eng-seats/adjustments:bulk", string(delReq))
	if wd.Code != http.StatusOK {
		t.Fatalf("bulk delete: %d %s", wd.Code, wd.Body.String())
	}
	var rd BulkBudgetAdjustmentsReceipt
	if err := json.Unmarshal(wd.Body.Bytes(), &rd); err != nil {
		t.Fatal(err)
	}
	if rd.Applied != 1 || rd.SkippedMissing != 1 || rd.Chunks != 1 {
		t.Fatalf("unexpected delete receipt: %+v", rd)
	}
}

func TestBudgetAdjustmentsPaginationAndNoFullScan(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	spy := &spyNoListAdjustmentStore{MemoryStore: b.h.Store.(*resources.MemoryStore)}
	b.h.Store = spy
	b.h.budgetMu.Lock()
	b.h.adjustmentCache = NewAdjustmentCache(spy)
	b.h.budgetMu.Unlock()

	createBulkTestSeatBudget(t, b, "b1", "")
	createBulkTestSeatBudget(t, b, "b2", "")

	seedBulk := func(id, prefix string) {
		raw, err := json.Marshal(BulkAdjustmentRequest{
			IdempotencyKey: "seed-" + id,
			Mode:           budgets.AdjustmentModeOverrideLimit,
			Unit:           budgets.UnitCost,
			Currency:       "USD",
			Items: []BulkAdjustmentItem{
				{PrincipalID: prefix + "-0", Amount: "50.00"},
				{PrincipalID: prefix + "-1", Amount: "50.00"},
				{PrincipalID: prefix + "-2", Amount: "50.00"},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if w := b.call(http.MethodPost, "/api/v1/budgets/"+id+"/adjustments:bulk", string(raw)); w.Code != http.StatusOK {
			t.Fatalf("seed %s: %d %s", id, w.Code, w.Body.String())
		}
	}
	seedBulk("b1", "b1u")
	seedBulk("b2", "b2u")

	// Page 1 of b1 with limit=2.
	wp1 := b.call(http.MethodGet, "/api/v1/budgets/b1/adjustments?limit=2", "")
	if wp1.Code != http.StatusOK {
		t.Fatalf("page 1: %d %s", wp1.Code, wp1.Body.String())
	}
	var page1 resources.Page
	if err := json.Unmarshal(wp1.Body.Bytes(), &page1); err != nil {
		t.Fatal(err)
	}
	if len(page1.Records) != 2 || page1.NextCursor == "" {
		t.Fatalf("unexpected page1: records=%d cursor=%q", len(page1.Records), page1.NextCursor)
	}
	for _, item := range page1.Records {
		if !strings.HasPrefix(item.ID, "budget:b1/") {
			t.Fatalf("page1 leaked non-b1 record: %s", item.ID)
		}
	}

	// Cross-budget cursor reuse on b2 must fail with 400 INVALID_PAGE (prefix mismatch).
	wc := b.call(http.MethodGet, "/api/v1/budgets/b2/adjustments?limit=2&cursor="+url.QueryEscape(page1.NextCursor), "")
	if wc.Code != http.StatusBadRequest {
		t.Fatalf("cross-budget cursor status = %d %s, want 400", wc.Code, wc.Body.String())
	}
	var cursorErr models.APIError
	if err := json.Unmarshal(wc.Body.Bytes(), &cursorErr); err != nil || cursorErr.Code != "INVALID_PAGE" {
		t.Fatalf("cross-budget cursor error = %s, want INVALID_PAGE", wc.Body.String())
	}

	// Page 2 of b1 completes all 3 b1 records.
	wp2 := b.call(http.MethodGet, "/api/v1/budgets/b1/adjustments?limit=2&cursor="+url.QueryEscape(page1.NextCursor), "")
	if wp2.Code != http.StatusOK {
		t.Fatalf("page 2: %d %s", wp2.Code, wp2.Body.String())
	}
	var page2 resources.Page
	if err := json.Unmarshal(wp2.Body.Bytes(), &page2); err != nil {
		t.Fatal(err)
	}
	if len(page2.Records) != 1 || page2.NextCursor != "" {
		t.Fatalf("unexpected page2: records=%d cursor=%q", len(page2.Records), page2.NextCursor)
	}
	if !strings.HasPrefix(page2.Records[0].ID, "budget:b1/") {
		t.Fatalf("page2 leaked non-b1 record: %s", page2.Records[0].ID)
	}

	// Combining scope_key + limit fails closed.
	wcomb := b.call(http.MethodGet, "/api/v1/budgets/b1/adjustments?scope_key=alice&limit=2", "")
	if wcomb.Code != http.StatusBadRequest {
		t.Fatalf("scope_key+limit status = %d %s, want 400", wcomb.Code, wcomb.Body.String())
	}

	// Unpaged backward-compatible call returns plain array without calling Store.List.
	wall := b.call(http.MethodGet, "/api/v1/budgets/b1/adjustments", "")
	if wall.Code != http.StatusOK {
		t.Fatalf("unpaged list: %d %s", wall.Code, wall.Body.String())
	}
	var unpaged []resources.Record
	if err := json.Unmarshal(wall.Body.Bytes(), &unpaged); err != nil {
		t.Fatal(err)
	}
	if len(unpaged) != 3 {
		t.Fatalf("unpaged len = %d, want 3", len(unpaged))
	}
	if calls := spy.listCalls.Load(); calls != 0 {
		t.Fatalf("expected 0 Store.List calls on prefix-paginated adjustment queries, got %d", calls)
	}
}

type conflictSubChunkStore struct {
	*resources.MemoryStore
	applyCalls     atomic.Int64
	failOnCall     int64
	conflictInject atomic.Bool
}

func (s *conflictSubChunkStore) ListPage(ctx context.Context, tenant, kind string, q resources.Query) (resources.Page, error) {
	return s.MemoryStore.ListPage(ctx, tenant, kind, q)
}

func (s *conflictSubChunkStore) ApplyBatch(ctx context.Context, tenant, kind string, ops []resources.BatchOp) ([]resources.Record, error) {
	if kind == budgets.KindAdjustment {
		n := s.applyCalls.Add(1)
		if s.failOnCall > 0 && n == s.failOnCall && s.conflictInject.CompareAndSwap(false, true) {
			return nil, resources.ErrConflict
		}
	}
	return s.MemoryStore.ApplyBatch(ctx, tenant, kind, ops)
}

func (s *conflictSubChunkStore) KindVersion(tenant, kind string) uint64 {
	return s.MemoryStore.KindVersion(tenant, kind)
}

var (
	_ resources.Store          = (*conflictSubChunkStore)(nil)
	_ resources.PagedStore     = (*conflictSubChunkStore)(nil)
	_ resources.BatchStore     = (*conflictSubChunkStore)(nil)
	_ resources.VersionedStore = (*conflictSubChunkStore)(nil)
)

func TestBulkBudgetAdjustmentTopUpSubChunkRetryAccounting(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	store := &conflictSubChunkStore{
		MemoryStore: b.h.Store.(*resources.MemoryStore),
	}
	b.h.Store = store
	b.h.budgetMu.Lock()
	b.h.adjustmentCache = NewAdjustmentCache(store)
	b.h.budgetMu.Unlock()

	createBulkTestSeatBudget(t, b, "seat-subchunk", "og-subchunk")

	// Seed 250 principals with 60 entries (~19 KiB spec each) so top_up ops > 4 MiB split into 2 byte sub-chunks inside 1 chunk of 250 items.
	const total = 250
	padReason := strings.Repeat("r", 200)
	baseEntries := make([]budgets.AdjustmentEntry, 60)
	for i := range baseEntries {
		baseEntries[i] = budgets.AdjustmentEntry{
			ID:       fmt.Sprintf("seed-%02d", i),
			Mode:     budgets.AdjustmentModeTopUp,
			Unit:     budgets.UnitCost,
			Currency: "USD",
			Amount:   "1.00",
			Reason:   padReason,
		}
	}
	seedItems := make([]BulkBudgetAdjustmentItem, total)
	for i := 0; i < total; i++ {
		seedItems[i] = BulkBudgetAdjustmentItem{
			ScopeKey: fmt.Sprintf("principal:user-%04d", i),
			Entries:  baseEntries,
		}
	}
	seedBody, err := json.Marshal(BulkBudgetAdjustmentsRequest{
		BatchID: "seed-subchunk-batch",
		Mode:    BulkAdjustmentModeReplace,
		Items:   seedItems,
	})
	if err != nil {
		t.Fatal(err)
	}
	if w := b.call(http.MethodPost, "/api/v1/budgets/override-groups/og-subchunk/adjustments:bulk", string(seedBody)); w.Code != http.StatusOK {
		t.Fatalf("seed replace status = %d %s", w.Code, w.Body.String())
	}
	seedCalls := store.applyCalls.Load()
	if seedCalls < 2 {
		t.Fatalf("expected seed replace to span >= 2 byte chunks, got %d ApplyBatch calls", seedCalls)
	}
	store.failOnCall = seedCalls + 2 // Fail on 2nd sub-chunk of the single 250-item top_up chunk.

	topUpItems := make([]BulkBudgetAdjustmentItem, total)
	for i := 0; i < total; i++ {
		topUpItems[i] = BulkBudgetAdjustmentItem{
			ScopeKey:         fmt.Sprintf("principal:user-%04d", i),
			Amount:           "5.00",
			ExpiresInSeconds: 3600,
		}
	}
	topUpBody, err := json.Marshal(BulkBudgetAdjustmentsRequest{
		BatchID: "topup-subchunk-batch",
		Mode:    BulkAdjustmentModeTopUp,
		Items:   topUpItems,
	})
	if err != nil {
		t.Fatal(err)
	}
	wt := b.call(http.MethodPost, "/api/v1/budgets/override-groups/og-subchunk/adjustments:bulk", string(topUpBody))
	if wt.Code != http.StatusOK {
		t.Fatalf("top_up status = %d %s", wt.Code, wt.Body.String())
	}
	if !store.conflictInject.Load() {
		t.Fatalf("expected simulated CAS conflict on 2nd sub-chunk (total ApplyBatch calls=%d)", store.applyCalls.Load())
	}
	var rec BulkBudgetAdjustmentsReceipt
	if err := json.Unmarshal(wt.Body.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Applied != total || rec.SkippedIdempotent != 0 || rec.Chunks != 2 {
		t.Fatalf("receipt mismatch after sub-chunk CAS retry: %+v (want Applied=%d SkippedIdempotent=0 Chunks=2)", rec, total)
	}
}

func TestBulkBudgetAdjustmentProtectsGrantsAndWindowPins(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	createBulkTestSeatBudget(t, b, "class", "")
	const path = "/api/v1/budgets/class/adjustments"
	initial := `{"scope_key":"alice","entries":[
		{"id":"portal","mode":"top_up","unit":"cost","currency":"USD","amount":"6.00"},
		{"id":"pinned","mode":"override_limit","unit":"cost","currency":"USD","amount":"9.00","window_start":"2026-12-01T00:00:00Z"}
	]}`
	if w := b.call(http.MethodPut, path, initial); w.Code != http.StatusOK {
		t.Fatalf("seed: %d %s", w.Code, w.Body.String())
	}
	run := func(key, mode, id string, wantApplied int) {
		t.Helper()
		body := fmt.Sprintf(`{"idempotency_key":%q,"mode":%q,"unit":"cost","currency":"USD","items":[{"principal_id":"alice","amount":"12.00","entry_id":%q}]}`, key, mode, id)
		w := b.call(http.MethodPost, path+":bulk", body)
		var response BulkAdjustmentResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil ||
			response.Applied != wantApplied || response.Failed != 1-wantApplied {
			t.Fatalf("bulk %q: %d %s", key, w.Code, w.Body.String())
		}
	}
	run("first", "override_limit", "base", 1)
	run("collision", "override_limit", "portal", 0)
	run("other-window", "override_limit", "pinned", 0)
	run("other-mode", "top_up", "base", 0)
	run("duplicate", "top_up", "portal", 0)
	id := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "class", "principal:alice")
	rec, err := b.h.Store.Get(t.Context(), "tenant", budgets.KindAdjustment, id)
	if err != nil || rec.Revision != 2 {
		t.Fatalf("unexpected revision %d: %v", rec.Revision, err)
	}
	adj, err := budgets.DecodeAdjustment(id, rec.Spec)
	if err != nil || len(adj.Entries) != 3 || adj.Entries[0].Amount != "6.00" ||
		adj.Entries[1].WindowStart == nil || adj.Entries[2].ID != "base" {
		t.Fatalf("altered another grant or override: %+v err=%v", adj, err)
	}
}

func TestBulkBudgetAdjustmentRetryAfterReset(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	now := apQuotaNow
	b.h.clock = func() time.Time { return now }
	createBulkTestSeatBudget(t, b, "class", "")
	const path = "/api/v1/budgets/class/adjustments:bulk"
	body := fmt.Sprintf(`{"idempotency_key":"grant","mode":"top_up","unit":"cost","expires_at":%q,"items":[{"principal_id":"alice","amount":"6"}]}`, now.Add(time.Minute).Format(time.RFC3339))
	if w := b.call(http.MethodPost, path, body); w.Code != http.StatusOK {
		t.Fatalf("first run: %d %s", w.Code, w.Body.String())
	}
	now = now.Add(time.Hour)
	w := b.call(http.MethodPost, path, body)
	var result BulkAdjustmentResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || !result.Replayed || result.Applied != 1 {
		t.Fatalf("replay: %d %s", w.Code, w.Body.String())
	}
	if w := b.call(http.MethodPost, path, strings.Replace(body, `"6"`, `"9"`, 1)); w.Code != http.StatusConflict {
		t.Fatalf("changed terms: %d %s", w.Code, w.Body.String())
	}
	if w := b.call(http.MethodPost, path, strings.Replace(body, "grant", "new-grant", 1)); w.Code != http.StatusBadRequest {
		t.Fatalf("new expired grant: %d %s", w.Code, w.Body.String())
	}
}
