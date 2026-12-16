package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func budgetAdjustmentFixture(t *testing.T) (*budgetAPIFixture, *AdjustmentCache) {
	t.Helper()
	b := budgetAPINew(t, true)
	b.role(models.RoleAdmin)
	cache := NewAdjustmentCache(b.h.Store)

	budgetRouter := chi.NewRouter()
	budgetRouter.Route("/api/v1", func(r chi.Router) {
		b.h.MountBudgets(r)
	})
	adjRouter := chi.NewRouter()
	adjRouter.Route("/api/v1/budgets", func(r chi.Router) {
		b.h.MountBudgetAdjustments(r, cache)
	})

	b.api = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), keyRequestID, "request-adj-1")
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
	return b, cache
}

type failingAdjustmentStore struct {
	resources.Store
	getCalls atomic.Int64
	getErr   error
}

func (s *failingAdjustmentStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if kind == budgets.KindAdjustment {
		s.getCalls.Add(1)
		if s.getErr != nil {
			return resources.Record{}, s.getErr
		}
	}
	return s.Store.Get(ctx, tenant, kind, id)
}

func TestAdjustmentCacheO1LookupInvalidationAndFailClosed(t *testing.T) {
	baseStore := resources.NewMemoryStore()
	counting := &failingAdjustmentStore{Store: baseStore}
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	cache := NewAdjustmentCache(counting)
	cache.Now = func() time.Time { return now }

	// 1. Missing record returns (nil, false, nil) and is cached as a negative entry.
	adj, found, err := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-std", "principal:alice")
	if err != nil || found || adj != nil {
		t.Fatalf("missing adjustment = (%+v, %v, %v), want (nil, false, nil)", adj, found, err)
	}
	if calls := counting.getCalls.Load(); calls != 1 {
		t.Fatalf("expected 1 Store.Get call, got %d", calls)
	}
	// Second read within TTL hits cache without calling Store.Get.
	adj, found, err = cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-std", "principal:alice")
	if err != nil || found || adj != nil {
		t.Fatalf("cached missing = (%+v, %v, %v)", adj, found, err)
	}
	if calls := counting.getCalls.Load(); calls != 1 {
		t.Fatalf("expected cache hit with 1 total Store.Get, got %d", calls)
	}

	// 2. Write via store -> cache hit immediately invalidated by VersionedStore / Invalidate.
	adjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "seat-std", "principal:alice")
	spec, _ := json.Marshal(budgets.Adjustment{
		ID:         adjID,
		TargetKind: budgets.AdjustmentTargetBudget,
		TargetID:   "seat-std",
		ScopeKey:   "principal:alice",
		Entries: []budgets.AdjustmentEntry{{
			ID:       "ovr-1",
			Mode:     budgets.AdjustmentModeOverrideLimit,
			Unit:     budgets.UnitCost,
			Currency: "USD",
			Amount:   "100.00",
		}},
	})
	if _, err := baseStore.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: budgets.KindAdjustment, ID: adjID, Spec: spec}, 0); err != nil {
		t.Fatal(err)
	}
	cache.Invalidate("tenant")

	adj, found, err = cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-std", "principal:alice")
	if err != nil || !found || adj == nil || len(adj.Entries) != 1 || adj.Entries[0].Amount != "100.00" {
		t.Fatalf("cache miss after Put = (%+v, %v, %v)", adj, found, err)
	}
	// Returned adjustment must be cloned so mutations do not pollute cache.
	adj.Entries[0].Amount = "999.00"
	adj2, found2, err2 := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-std", "principal:alice")
	if err2 != nil || !found2 || adj2.Entries[0].Amount != "100.00" {
		t.Fatalf("expected cloned adjustment from cache, got %+v err=%v", adj2, err2)
	}

	// 3. TTL expiry + store error fails closed (must NOT serve stale cached adjustment).
	now = now.Add(10 * time.Second)
	counting.getErr = errors.New("backend read outage")
	if got, gotFound, gerr := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-std", "principal:alice"); gerr == nil || gotFound || got != nil {
		t.Fatalf("expected fail-closed error on store outage, got (%+v, %v, %v)", got, gotFound, gerr)
	}

	// 4. Corrupt stored spec fails closed.
	counting.getErr = nil
	if _, err := baseStore.Put(context.Background(), resources.Record{
		TenantID: "tenant",
		Kind:     budgets.KindAdjustment,
		ID:       adjID,
		Spec:     []byte(`{"id":"wrong-id","target_kind":"budget","target_id":"seat-std","scope_key":"principal:alice","entries":[]}`),
	}, 1); err != nil {
		t.Fatal(err)
	}
	cache.Invalidate("tenant")
	if got, gotFound, gerr := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-std", "principal:alice"); gerr == nil || gotFound || got != nil {
		t.Fatalf("expected fail-closed error on invalid adjustment spec, got (%+v, %v, %v)", got, gotFound, gerr)
	}
}

func TestBudgetAdjustmentsCRUDTopUpAndRBAC(t *testing.T) {
	b, cache := budgetAdjustmentFixture(t)

	// Create partitioned per_principal cost budget and shared request budget.
	seatSpec := `{
		"id":"seat-default",
		"display_name":"Default seat",
		"limit":{"unit":"cost","currency":"USD","amount":"25.00"},
		"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},
		"partition":"per_principal",
		"members":{"groups":[` + apGroup("engineering") + `]}
	}`
	if w := b.call(http.MethodPut, "/api/v1/budgets/seat-default", seatSpec); w.Code != http.StatusOK {
		t.Fatalf("create seat-default: %d %s", w.Code, w.Body.String())
	}
	sharedSpec := `{
		"id":"team-shared",
		"limit":{"unit":"requests","amount":"100"},
		"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},
		"members":{"groups":[` + apGroup("engineering") + `]}
	}`
	if w := b.call(http.MethodPut, "/api/v1/budgets/team-shared", sharedSpec); w.Code != http.StatusOK {
		t.Fatalf("create team-shared: %d %s", w.Code, w.Body.String())
	}

	// Non-operator cannot read adjustments; deployer can read but cannot write.
	b.role()
	if w := b.call(http.MethodGet, "/api/v1/budgets/seat-default/adjustments", ""); w.Code != http.StatusForbidden {
		t.Fatalf("non-operator GET status = %d, want 403", w.Code)
	}
	b.role(models.RoleDeployer)
	if w := b.call(http.MethodGet, "/api/v1/budgets/seat-default/adjustments", ""); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("deployer GET = %d %s", w.Code, w.Body.String())
	}
	if w := b.call(http.MethodPut, "/api/v1/budgets/seat-default/adjustments", `{"scope_key":"alice","entries":[]}`); w.Code != http.StatusForbidden {
		t.Fatalf("deployer PUT status = %d, want 403", w.Code)
	}
	b.role(models.RoleAdmin)

	// Shared (non-partitioned) budget rejects adjustments and top-ups.
	if w := b.call(http.MethodPut, "/api/v1/budgets/team-shared/adjustments", `{"scope_key":"principal:alice","entries":[]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("shared budget PUT status = %d %s, want 400", w.Code, w.Body.String())
	}
	if w := b.call(http.MethodPost, "/api/v1/budgets/team-shared/top-ups", `{"scope_key":"principal:alice","amount":"5","expires_in_seconds":3600}`); w.Code != http.StatusBadRequest {
		t.Fatalf("shared budget top-up status = %d %s, want 400", w.Code, w.Body.String())
	}

	// Unit/currency mismatch, actor prefix on per_principal, and trailing JSON are rejected.
	for name, body := range map[string]string{
		"wrong-unit":     `{"scope_key":"alice","entries":[{"id":"e1","mode":"override_limit","unit":"tokens","amount":"100"}]}`,
		"wrong-currency": `{"scope_key":"alice","entries":[{"id":"e1","mode":"override_limit","unit":"cost","currency":"EUR","amount":"100"}]}`,
		"actor-prefix":   `{"scope_key":"actor:bot","entries":[{"id":"e1","mode":"override_limit","unit":"cost","currency":"USD","amount":"100"}]}`,
		"mismatched-id":  `{"id":"budget:seat-default/` + strings.Repeat("0", 64) + `","scope_key":"alice","entries":[]}`,
		"unknown-field":  `{"scope_key":"alice","extra":true,"entries":[]}`,
	} {
		if w := b.call(http.MethodPut, "/api/v1/budgets/seat-default/adjustments", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: got status %d (%s), want 400", name, w.Code, w.Body.String())
		}
	}

	// Valid PUT overrides Alice's limit to $150.00 (normalizing "alice" -> "principal:alice").
	putBody := `{
		"scope_key":"alice",
		"entries":[
			{"id":"pro-override","mode":"override_limit","unit":"cost","currency":"USD","amount":"150.00","reason":"promotion"}
		]
	}`
	w := b.call(http.MethodPut, "/api/v1/budgets/seat-default/adjustments", putBody)
	if w.Code != http.StatusOK || w.Header().Get("ETag") != `"1"` {
		t.Fatalf("PUT adjustment failed: %d etag=%q body=%s", w.Code, w.Header().Get("ETag"), w.Body.String())
	}
	var savedRec resources.Record
	if err := json.Unmarshal(w.Body.Bytes(), &savedRec); err != nil {
		t.Fatal(err)
	}
	wantAdjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "seat-default", "principal:alice")
	if savedRec.ID != wantAdjID || savedRec.Kind != budgets.KindAdjustment || savedRec.Revision != 1 {
		t.Fatalf("unexpected saved record: %+v", savedRec)
	}

	// Cache lookup reflects override immediately.
	cached, found, err := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-default", "principal:alice")
	if err != nil || !found || cached.Entries[0].Amount != "150.00" {
		t.Fatalf("cache Get = (%+v, %v, %v)", cached, found, err)
	}

	// Top-up validations: negative/zero amount, past expires_at, missing expiry, both expiries rejected.
	for name, body := range map[string]string{
		"zero-amount":   `{"scope_key":"alice","amount":"0","expires_in_seconds":3600}`,
		"past-expires":  fmt.Sprintf(`{"scope_key":"alice","amount":"10.00","expires_at":%q}`, apQuotaNow.Add(-time.Minute).Format(time.RFC3339)),
		"no-expiry":     `{"scope_key":"alice","amount":"10.00"}`,
		"both-expiries": fmt.Sprintf(`{"scope_key":"alice","amount":"10.00","expires_in_seconds":60,"expires_at":%q}`, apQuotaNow.Add(time.Hour).Format(time.RFC3339)),
		"wrong-unit":    `{"scope_key":"alice","amount":"10","unit":"requests","expires_in_seconds":60}`,
	} {
		if w := b.call(http.MethodPost, "/api/v1/budgets/seat-default/top-ups", body); w.Code != http.StatusBadRequest {
			t.Errorf("top-up %s: got %d %s, want 400", name, w.Code, w.Body.String())
		}
	}

	// Valid POST /top-ups appends expiring top_up to Alice's Adjustment.
	w = b.call(http.MethodPost, "/api/v1/budgets/seat-default/top-ups", `{
		"scope_key":"alice",
		"entry_id":"boost-oct",
		"amount":"25.00",
		"expires_in_seconds":7200,
		"reason":"sprint burst"
	}`)
	if w.Code != http.StatusOK || w.Header().Get("ETag") != `"2"` {
		t.Fatalf("POST top-up failed: %d etag=%q body=%s", w.Code, w.Header().Get("ETag"), w.Body.String())
	}

	// GET list + ?scope_key= filter.
	w = b.call(http.MethodGet, "/api/v1/budgets/seat-default/adjustments?scope_key=alice", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET filtered failed: %d %s", w.Code, w.Body.String())
	}
	var filtered []resources.Record
	if err := json.Unmarshal(w.Body.Bytes(), &filtered); err != nil || len(filtered) != 1 || filtered[0].Revision != 2 {
		t.Fatalf("unexpected filtered records: %s err=%v", w.Body.String(), err)
	}
	var decoded budgets.Adjustment
	if err := json.Unmarshal(filtered[0].Spec, &decoded); err != nil || len(decoded.Entries) != 2 || decoded.Entries[1].ID != "boost-oct" {
		t.Fatalf("unexpected entries after top-up: %+v err=%v", decoded, err)
	}

	// Verify ApplyAdjustments computes 150 + 25 = 175 USD at apQuotaNow, and reverts to 150 USD after expiry.
	bSpec, err := b.h.Store.Get(context.Background(), "tenant", BudgetKind, "seat-default")
	if err != nil {
		t.Fatal(err)
	}
	seatBudget, _ := budgets.Decode("seat-default", bSpec.Spec)
	baseDraws, _ := seatBudget.Draws(6, "principal:alice")
	afterDraws, meta, err := budgets.ApplyAdjustments(baseDraws, seatBudget, 6, "", apQuotaNow, &decoded)
	if err != nil || afterDraws[0].Limit != 175_000_000 || meta[0].TopUpDelta != 25_000_000 {
		t.Fatalf("ApplyAdjustments = (%+v, %+v, %v)", afterDraws, meta, err)
	}
	afterExpiry, _, err := budgets.ApplyAdjustments(baseDraws, seatBudget, 6, "", apQuotaNow.Add(3*time.Hour), &decoded)
	if err != nil || afterExpiry[0].Limit != 150_000_000 {
		t.Fatalf("ApplyAdjustments after expiry = %+v err=%v", afterExpiry, err)
	}

	// DELETE rejects missing If-Match (428), rejects wrong budget prefix (400), and succeeds with If-Match "2".
	delPath := "/api/v1/budgets/seat-default/adjustments/" + url.PathEscape(wantAdjID)
	if w := b.call(http.MethodDelete, delPath, ""); w.Code != http.StatusPreconditionRequired {
		t.Fatalf("DELETE without If-Match = %d, want 428", w.Code)
	}
	foreignID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "other-budget", "principal:alice")
	reqForeign := httptest.NewRequest(http.MethodDelete, "/api/v1/budgets/seat-default/adjustments/"+url.PathEscape(foreignID), nil)
	reqForeign.Header.Set("If-Match", `"2"`)
	wForeign := httptest.NewRecorder()
	b.api.ServeHTTP(wForeign, reqForeign)
	if wForeign.Code != http.StatusBadRequest {
		t.Fatalf("DELETE foreign adj_id = %d %s, want 400", wForeign.Code, wForeign.Body.String())
	}

	reqDel := httptest.NewRequest(http.MethodDelete, delPath, nil)
	reqDel.Header.Set("If-Match", `"2"`)
	wDel := httptest.NewRecorder()
	b.api.ServeHTTP(wDel, reqDel)
	if wDel.Code != http.StatusNoContent {
		t.Fatalf("DELETE valid = %d %s, want 204", wDel.Code, wDel.Body.String())
	}

	// Cache is invalidated immediately on DELETE.
	if got, found, err := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetBudget, "seat-default", "principal:alice"); err != nil || found || got != nil {
		t.Fatalf("expected nil after delete, got (%+v, %v, %v)", got, found, err)
	}
}

func TestOverrideGroupAdjustmentsAndTopUps(t *testing.T) {
	b, cache := budgetAdjustmentFixture(t)

	stdSpec := `{
		"id":"tier-std",
		"limit":{"unit":"cost","currency":"USD","amount":"20.00"},
		"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},
		"partition":"per_principal",
		"override_group":"dev-pool",
		"precedence":10,
		"members":{"groups":[` + apGroup("engineering") + `]}
	}`
	proSpec := `{
		"id":"tier-pro",
		"limit":{"unit":"cost","currency":"USD","amount":"80.00"},
		"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},
		"partition":"per_principal",
		"override_group":"dev-pool",
		"precedence":20,
		"members":{"groups":[` + apGroup("staff") + `]}
	}`
	for id, spec := range map[string]string{"tier-std": stdSpec, "tier-pro": proSpec} {
		if w := b.call(http.MethodPut, "/api/v1/budgets/"+id, spec); w.Code != http.StatusOK {
			t.Fatalf("create %s: %d %s", id, w.Code, w.Body.String())
		}
	}

	// Unknown override group returns 404.
	if w := b.call(http.MethodGet, "/api/v1/budgets/override-groups/missing-group/adjustments", ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown override group = %d, want 404", w.Code)
	}

	// POST top-up on override-groups/dev-pool.
	w := b.call(http.MethodPost, "/api/v1/budgets/override-groups/dev-pool/top-ups", `{
		"scope_key":"bob",
		"amount":"15.00",
		"expires_in_seconds":3600,
		"reason":"hackathon"
	}`)
	if w.Code != http.StatusOK {
		t.Fatalf("override group top-up failed: %d %s", w.Code, w.Body.String())
	}

	adj, found, err := cache.Get(context.Background(), "tenant", budgets.AdjustmentTargetOverrideGroup, "dev-pool", "principal:bob")
	if err != nil || !found || adj.TargetKind != budgets.AdjustmentTargetOverrideGroup || len(adj.Entries) != 1 || adj.Entries[0].Amount != "15.00" {
		t.Fatalf("override group cache lookup = (%+v, %v, %v)", adj, found, err)
	}

	// PUT override limit on override-groups/dev-pool at revision 1.
	reqPut := httptest.NewRequest(http.MethodPut, "/api/v1/budgets/override-groups/dev-pool/adjustments", strings.NewReader(`{
		"scope_key":"principal:bob",
		"entries":[{"id":"cap-bob","mode":"override_limit","unit":"cost","currency":"USD","amount":"120.00"}]
	}`))
	reqPut.Header.Set("If-Match", `"1"`)
	wPut := httptest.NewRecorder()
	b.api.ServeHTTP(wPut, reqPut)
	if wPut.Code != http.StatusOK || wPut.Header().Get("ETag") != `"2"` {
		t.Fatalf("override group PUT = %d etag=%q body=%s", wPut.Code, wPut.Header().Get("ETag"), wPut.Body.String())
	}

	// GET list on override group.
	wGet := b.call(http.MethodGet, "/api/v1/budgets/override-groups/dev-pool/adjustments", "")
	if wGet.Code != http.StatusOK || !strings.Contains(wGet.Body.String(), "cap-bob") {
		t.Fatalf("override group GET = %d %s", wGet.Code, wGet.Body.String())
	}

	// DELETE supporting unescaped split route override_group:dev-pool/<hex>.
	adjID := budgets.AdjustmentResourceID(budgets.AdjustmentTargetOverrideGroup, "dev-pool", "principal:bob")
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/v1/budgets/override-groups/dev-pool/adjustments/"+adjID, nil)
	reqDel.Header.Set("If-Match", `"2"`)
	wDel := httptest.NewRecorder()
	b.api.ServeHTTP(wDel, reqDel)
	if wDel.Code != http.StatusNoContent {
		t.Fatalf("override group DELETE = %d %s, want 204", wDel.Code, wDel.Body.String())
	}
}

func TestTopUpRetryAcrossConcurrentRequestsAndExpiration(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	createBulkTestSeatBudget(t, b, "class", "pool")
	now := apQuotaNow
	b.h.clock = func() time.Time { return now }
	const path = "/api/v1/budgets/class/top-ups"
	const grant = `{"entry_id":"grant-1","scope_key":"alice","amount":"6.00","expires_in_seconds":3600,"reason":"approved"}`

	// Simultaneous deliveries share a single revision, including the first
	// insertion of an adjustment for a new principal.
	const deliveries = 16
	responses := make(chan *httptest.ResponseRecorder, deliveries)
	start := make(chan struct{})
	for range deliveries {
		go func() {
			<-start
			responses <- b.call(http.MethodPost, path, grant)
		}()
	}
	close(start)
	unchanged := 0
	for range deliveries {
		w := <-responses
		if w.Code != http.StatusOK || w.Header().Get("ETag") != `"1"` {
			t.Fatalf("concurrent delivery failed: %d %s", w.Code, w.Body.String())
		}
		if w.Header().Get("X-Aiplex-Top-Up-Status") == "unchanged" {
			unchanged++
		}
	}
	if unchanged != deliveries-1 {
		t.Fatalf("unchanged = %d, want %d", unchanged, deliveries-1)
	}

	now = now.Add(2 * time.Hour)
	replay := strings.Replace(grant, `"alice"`, `"principal:alice"`, 1)
	w := b.call(http.MethodPost, path, replay)
	var record resources.Record
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &record) != nil || record.Revision != 1 {
		t.Fatalf("retry after expiration: %d %s", w.Code, w.Body.String())
	}
	adj, err := budgets.DecodeAdjustment(record.ID, record.Spec)
	if err != nil || len(adj.Entries) != 1 || !adj.Entries[0].CreatedAt.Equal(apQuotaNow) ||
		!adj.Entries[0].ExpiresAt.Equal(apQuotaNow.Add(time.Hour)) {
		t.Fatalf("retry changed original grant: %+v err=%v", adj, err)
	}
	for old, newValue := range map[string]string{
		"3600": "7200", "6.00": "12.00", "approved": "changed",
		`"reason"`: `"model":"only-one","reason"`,
	} {
		w := b.call(http.MethodPost, path, strings.Replace(grant, old, newValue, 1))
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "TOP_UP_CONFLICT") {
			t.Fatalf("changed %q: %d %s", old, w.Code, w.Body.String())
		}
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(grant))
	req.Header.Set("If-Match", "0")
	w = httptest.NewRecorder()
	b.api.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "REVISION_CONFLICT") {
		t.Fatalf("replay ignored explicit revision: %d %s", w.Code, w.Body.String())
	}
	for _, other := range []struct{ path, body string }{
		{path, strings.Replace(grant, "alice", "bob", 1)},
		{"/api/v1/budgets/override-groups/pool/top-ups", grant},
	} {
		w := b.call(http.MethodPost, other.path, other.body)
		if w.Code != http.StatusOK || w.Header().Get("X-Aiplex-Top-Up-Status") != "" {
			t.Fatalf("independent scope/target: %d %s", w.Code, w.Body.String())
		}
	}
}

func TestKeyedTopUpCannotRestoreRemovedGrantAcrossSQLiteRestart(t *testing.T) {
	db := filepath.Join(t.TempDir(), "grants.db")
	open := func() (*budgetAPIFixture, *sqlstore.Store) {
		s, err := sqlstore.Open(t.Context(), sqlstore.DialectSQLite, db)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		b, cache := budgetAdjustmentFixture(t)
		b.h.Store = s.ModuleResources()
		cache.Store = b.h.Store
		b.h.clock = func() time.Time { return apQuotaNow }
		return b, s
	}
	b, conn := open()
	createBulkTestSeatBudget(t, b, "class", "")
	const path = "/api/v1/budgets/class"
	grant := fmt.Sprintf(`{"entry_id":"portal-42","scope_key":"alice","amount":"6","expires_at":%q}`, apQuotaNow.Add(time.Hour).Format(time.RFC3339))
	post := func(body string) *httptest.ResponseRecorder { return b.call(http.MethodPost, path+"/top-ups", body) }
	first := post(grant)
	if first.Code != http.StatusOK || first.Header().Get("ETag") != `"1"` {
		t.Fatalf("first grant: %d %s", first.Code, first.Body.String())
	}
	if w := post(grant); w.Code != http.StatusOK || w.Body.String() != first.Body.String() {
		t.Fatalf("absolute replay: %d %s", w.Code, w.Body.String())
	}
	if w := b.call(http.MethodGet, path+"/adjustments", ""); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "grant:") {
		t.Fatalf("list exposed grant marker: %d %s", w.Code, w.Body.String())
	}
	replace := httptest.NewRequest(http.MethodPut, path+"/adjustments", strings.NewReader(`{"scope_key":"alice","entries":[]}`))
	replace.Header.Set("If-Match", "1")
	w := httptest.NewRecorder()
	b.api.ServeHTTP(w, replace)
	if w.Code != http.StatusOK || w.Header().Get("ETag") != `"2"` {
		t.Fatalf("replace: %d %s", w.Code, w.Body.String())
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ = open()
	checkRemoved := func() {
		t.Helper()
		if w := post(grant); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "TOP_UP_RETIRED") {
			t.Fatalf("late retry: %d %s", w.Code, w.Body.String())
		}
	}
	checkRemoved()
	id := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "class", "principal:alice")
	// The rejected batch must roll back its adjustment write, even when
	// the adjustment sorts before the marker in the SQL transaction.
	if err := b.h.Store.Delete(t.Context(), "tenant", budgets.KindAdjustment, id, 2); err != nil {
		t.Fatal(err)
	}
	checkRemoved()
	if w := b.call(http.MethodGet, path+"/adjustments", ""); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("late retry re-created adjustment: %d %s", w.Code, w.Body.String())
	}
	if w := post(strings.Replace(grant, "portal-42", "portal-43", 1)); w.Code != http.StatusOK || w.Header().Get("ETag") != `"3"` {
		t.Fatalf("new grant: %d %s", w.Code, w.Body.String())
	}
}

func TestKeyedTopUpRejectsUnknownWindowBeforeConsumingGrantID(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	createBulkTestSeatBudget(t, b, "class", "pool")
	for _, path := range []string{"/api/v1/budgets/class", "/api/v1/budgets/override-groups/pool"} {
		const invalid = `{"scope_key":"alice","entry_id":"portal-9","window_id":"missing","amount":"6","expires_in_seconds":600}`
		if w := b.call(http.MethodPost, path+"/top-ups", invalid); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "window_id") {
			t.Fatalf("unknown window on grant: %d %s", w.Code, w.Body.String())
		}
		const badOverride = `{"scope_key":"alice","entries":[{"id":"override","mode":"override_limit","unit":"cost","currency":"USD","amount":"12","window_id":"missing"}]}`
		if w := b.call(http.MethodPut, path+"/adjustments", badOverride); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "window_id") {
			t.Fatalf("unknown window on replacement: %d %s", w.Code, w.Body.String())
		}
		valid := strings.Replace(invalid, `"window_id":"missing",`, "", 1)
		if w := b.call(http.MethodPost, path+"/top-ups", valid); w.Code != http.StatusOK || w.Header().Get("ETag") != `"1"` {
			t.Fatalf("valid retry after window correction: %d %s", w.Code, w.Body.String())
		}
	}
}
