package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/roster"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type rosterTestFixture struct {
	store    *resources.MemoryStore
	ledger   usageledger.Store
	h        *UsageHandler
	router   chi.Router
	now      time.Time
	identity *models.WIFIdentity
	access   *models.ResolvedAccess
}

func newRosterTestFixture(t *testing.T, ledger usageledger.Store) *rosterTestFixture {
	t.Helper()
	if ledger == nil {
		ledger = usageledger.NewMemoryStore()
	}
	store := resources.NewMemoryStore()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	f := &rosterTestFixture{
		store:  store,
		ledger: ledger,
		now:    now,
		identity: &models.WIFIdentity{
			PrincipalID: "principal-admin",
			IsWorkforce: true,
		},
		access: &models.ResolvedAccess{
			Roles: []models.IAMRole{models.RoleAdmin},
		},
	}
	f.h = NewUsageHandler(ledger, func(*http.Request) (string, error) { return "tenant", nil }, false)
	f.h.Store = store
	f.h.Now = func() time.Time { return f.now }

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := context.WithValue(req.Context(), keyRequestID, "req-roster-1")
			if f.identity != nil {
				ctx = context.WithValue(ctx, keyWIFIdentity, f.identity)
			}
			if f.access != nil {
				ctx = context.WithValue(ctx, keyWIFAccess, f.access)
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/api/v1/usage", func(r chi.Router) {
		r.Get("/summary", f.h.Summary)
		r.Get("/licensed-roster", f.h.ListLicensedRoster)
		r.Post("/licensed-roster:sync", f.h.SyncLicensedRoster)
		r.Delete("/licensed-roster/{roster_id}", f.h.DeleteLicensedRoster)
	})
	f.router = r
	return f
}

func (f *rosterTestFixture) call(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

type truncatedUsageStore struct {
	usageledger.Store
	seq int
}

func (s *truncatedUsageStore) List(ctx context.Context, tenant string, q usageledger.Query) (usageledger.Page, error) {
	if strings.HasPrefix(q.Cursor, "trunc-") {
		q.Cursor = ""
	}
	p, err := s.Store.List(ctx, tenant, q)
	if err != nil {
		return p, err
	}
	s.seq++
	p.NextCursor = fmt.Sprintf("trunc-%d", s.seq)
	return p, nil
}

func appendUsageRecord(t *testing.T, store usageledger.Store, tenant, id, principal, display string, ts time.Time, costAmount string, budgetIDs ...string) {
	t.Helper()
	i64 := func(v int64) *int64 { return &v }
	rec := usageledger.Record{
		ID:               id,
		StartedAt:        ts,
		FinishedAt:       ts,
		TenantID:         tenant,
		Plane:            usageledger.PlaneLLM,
		ResourceID:       "local-models",
		Operation:        "chat.completions",
		ModelID:          "mock-gpt",
		Source:           usageledger.SourceManaged,
		PrincipalID:      principal,
		PrincipalDisplay: display,
		Requests:         1,
		Status:           usageledger.StatusOK,
		BudgetIDs:        budgetIDs,
		Usage: &usageledger.Usage{
			InputTokens:  i64(100),
			OutputTokens: i64(20),
			TotalTokens:  i64(120),
		},
		Cost: usageledger.Cost{
			Currency: "USD",
			Basis:    usageledger.BasisSettled,
			Amount:   costAmount,
			Scale:    6,
		},
	}
	if err := store.Append(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
}

func TestLicensedRosterSyncListPaginationAndDelete(t *testing.T) {
	f := newRosterTestFixture(t, nil)

	// Non-admin roles, delegated actors, and unauthenticated requests are rejected.
	f.access.Roles = []models.IAMRole{models.RoleDeployer}
	if w := f.call(http.MethodGet, "/api/v1/usage/licensed-roster", ""); w.Code != http.StatusForbidden {
		t.Fatalf("deployer GET licensed-roster status = %d, want 403", w.Code)
	}
	if w := f.call(http.MethodPost, "/api/v1/usage/licensed-roster:sync", `{"seats":[]}`); w.Code != http.StatusForbidden {
		t.Fatalf("deployer POST licensed-roster:sync status = %d, want 403", w.Code)
	}
	f.access.Roles = []models.IAMRole{models.RoleAdmin}
	f.identity.ActorID = "agent-delegated"
	if w := f.call(http.MethodDelete, "/api/v1/usage/licensed-roster/default", ""); w.Code != http.StatusForbidden {
		t.Fatalf("delegated actor DELETE status = %d, want 403", w.Code)
	}
	f.identity.ActorID = ""

	// Duplicate principal_id fails closed before any writes.
	dupSync, _ := json.Marshal(LicensedRosterSyncRequest{
		RosterID: "eng",
		Seats: []roster.Seat{
			{PrincipalID: "principal:alice"},
			{PrincipalID: " principal:alice "},
		},
	})
	if w := f.call(http.MethodPost, "/api/v1/usage/licensed-roster:sync", string(dupSync)); w.Code != http.StatusBadRequest {
		t.Fatalf("duplicate principal_id status = %d %s, want 400", w.Code, w.Body.String())
	}
	if listW := f.call(http.MethodGet, "/api/v1/usage/licensed-roster?roster_id=eng", ""); listW.Code != http.StatusOK {
		t.Fatal(listW.Body.String())
	} else {
		var list LicensedRosterList
		_ = json.Unmarshal(listW.Body.Bytes(), &list)
		if len(list.Items) != 0 {
			t.Fatalf("expected 0 writes after validation rejection, got %d", len(list.Items))
		}
	}

	// Sync 520 seats (3 x <=250 chunks), 1 inactive.
	seats520 := make([]roster.Seat, 520)
	for i := 0; i < 520; i++ {
		status := roster.StatusActive
		if i == 0 {
			status = roster.StatusInactive
		}
		seats520[i] = roster.Seat{
			PrincipalID: fmt.Sprintf("principal:u-%04d", i),
			DisplayName: fmt.Sprintf("User %d", i),
			Email:       fmt.Sprintf("u%04d@example.com", i),
			Department:  "eng",
			Tier:        "pro",
			Status:      status,
		}
	}
	syncRaw, _ := json.Marshal(LicensedRosterSyncRequest{
		RosterID: "eng",
		Mode:     RosterSyncModeReplace,
		Seats:    seats520,
	})
	sw := f.call(http.MethodPost, "/api/v1/usage/licensed-roster:sync", string(syncRaw))
	if sw.Code != http.StatusOK {
		t.Fatalf("520-seat sync failed: %d %s", sw.Code, sw.Body.String())
	}
	var sr LicensedRosterSyncReceipt
	if err := json.Unmarshal(sw.Body.Bytes(), &sr); err != nil {
		t.Fatal(err)
	}
	if sr.Upserted != 520 || sr.Chunks != 3 || sr.ActiveSeats != 519 || sr.Deleted != 0 {
		t.Fatalf("unexpected 520-seat receipt: %+v", sr)
	}

	// Mode=replace shrinks to 3 seats and chunk-deletes the remaining 517.
	replace3, _ := json.Marshal(LicensedRosterSyncRequest{
		RosterID: "eng",
		Mode:     RosterSyncModeReplace,
		Seats:    seats520[1:4],
	})
	rw := f.call(http.MethodPost, "/api/v1/usage/licensed-roster:sync", string(replace3))
	if rw.Code != http.StatusOK {
		t.Fatalf("replace shrink: %d %s", rw.Code, rw.Body.String())
	}
	var rr LicensedRosterSyncReceipt
	_ = json.Unmarshal(rw.Body.Bytes(), &rr)
	if rr.Upserted != 3 || rr.Deleted != 517 || rr.ActiveSeats != 3 {
		t.Fatalf("unexpected shrink receipt: %+v", rr)
	}

	// Mode=upsert adds 1 seat while preserving existing 3 seats.
	upsert1, _ := json.Marshal(LicensedRosterSyncRequest{
		RosterID: "eng",
		Mode:     RosterSyncModeUpsert,
		Seats:    []roster.Seat{{PrincipalID: "principal:extra", DisplayName: "Extra"}},
	})
	uw := f.call(http.MethodPost, "/api/v1/usage/licensed-roster:sync", string(upsert1))
	if uw.Code != http.StatusOK {
		t.Fatalf("upsert: %d %s", uw.Code, uw.Body.String())
	}
	var ur LicensedRosterSyncReceipt
	_ = json.Unmarshal(uw.Body.Bytes(), &ur)
	if ur.Upserted != 1 || ur.ActiveSeats != 4 {
		t.Fatalf("unexpected upsert receipt: %+v", ur)
	}

	// Paginated GET ?limit=2&cursor=... returns all 4 seats across 2 pages.
	p1w := f.call(http.MethodGet, "/api/v1/usage/licensed-roster?roster_id=eng&limit=2", "")
	if p1w.Code != http.StatusOK {
		t.Fatalf("GET page 1: %d %s", p1w.Code, p1w.Body.String())
	}
	var p1 LicensedRosterList
	_ = json.Unmarshal(p1w.Body.Bytes(), &p1)
	if p1.TotalReturned != 2 || len(p1.Items) != 2 || p1.NextCursor == "" {
		t.Fatalf("unexpected page 1: %+v", p1)
	}
	p2w := f.call(http.MethodGet, "/api/v1/usage/licensed-roster?roster_id=eng&limit=2&cursor="+url.QueryEscape(p1.NextCursor), "")
	if p2w.Code != http.StatusOK {
		t.Fatalf("GET page 2: %d %s", p2w.Code, p2w.Body.String())
	}
	var p2 LicensedRosterList
	_ = json.Unmarshal(p2w.Body.Bytes(), &p2)
	if p2.TotalReturned != 2 || len(p2.Items) != 2 || p2.NextCursor != "" {
		t.Fatalf("unexpected page 2: %+v", p2)
	}

	// DELETE clears the roster; repeating DELETE is idempotent with 0 deleted.
	dw := f.call(http.MethodDelete, "/api/v1/usage/licensed-roster/eng", "")
	if dw.Code != http.StatusOK {
		t.Fatalf("DELETE roster: %d %s", dw.Code, dw.Body.String())
	}
	var dr LicensedRosterDeleteReceipt
	_ = json.Unmarshal(dw.Body.Bytes(), &dr)
	if dr.Deleted != 4 || dr.Chunks != 1 {
		t.Fatalf("unexpected delete receipt: %+v", dr)
	}
	dw2 := f.call(http.MethodDelete, "/api/v1/usage/licensed-roster/eng", "")
	var dr2 LicensedRosterDeleteReceipt
	_ = json.Unmarshal(dw2.Body.Bytes(), &dr2)
	if dr2.Deleted != 0 || dr2.Chunks != 0 {
		t.Fatalf("expected idempotent second delete, got %+v", dr2)
	}
}

func TestUsageSummaryIncludeZeroUsageSeats(t *testing.T) {
	f := newRosterTestFixture(t, nil)
	appendUsageRecord(t, f.ledger, "tenant", "rec-alice", "principal:alice", "Alice", f.now.Add(-time.Minute), "1000")

	future := f.now.Add(time.Hour)
	syncReq, _ := json.Marshal(LicensedRosterSyncRequest{
		RosterID: roster.DefaultRosterID,
		Seats: []roster.Seat{
			{PrincipalID: "principal:alice", DisplayName: "Alice", Status: roster.StatusActive},
			{PrincipalID: "principal:bob", DisplayName: "Bob", Status: roster.StatusActive},
			{PrincipalID: "principal:carol", DisplayName: "Carol", Status: roster.StatusInactive},
			{PrincipalID: "principal:dave", DisplayName: "Dave", Status: roster.StatusActive, EffectiveFrom: &future},
		},
	})
	if w := f.call(http.MethodPost, "/api/v1/usage/licensed-roster:sync", string(syncReq)); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}

	// Non-admin 403 and query constraint rejections.
	f.access.Roles = []models.IAMRole{models.RoleDeployer}
	if w := f.call(http.MethodGet, "/api/v1/usage/summary?group_by=principal_id&include_zero_usage_seats=true", ""); w.Code != http.StatusForbidden {
		t.Fatalf("non-admin include_zero_usage_seats status = %d, want 403", w.Code)
	}
	f.access.Roles = []models.IAMRole{models.RoleAdmin}

	for _, badPath := range []string{
		"/api/v1/usage/summary?group_by=model_id&include_zero_usage_seats=true",
		"/api/v1/usage/summary?group_by=principal_id&bucket=day&include_zero_usage_seats=true",
		"/api/v1/usage/summary?group_by=principal_id&roster_id=eng",
		"/api/v1/usage/summary?group_by=principal_id&include_zero_usage_seats=maybe",
	} {
		if w := f.call(http.MethodGet, badPath, ""); w.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d %s, want 400", badPath, w.Code, w.Body.String())
		}
	}

	// Happy path: active non-spenders appear with 0 requests and strictly nil unknown metrics.
	w := f.call(http.MethodGet, "/api/v1/usage/summary?group_by=principal_id&include_zero_usage_seats=true", "")
	if w.Code != http.StatusOK {
		t.Fatalf("summary with zero seats: %d %s", w.Code, w.Body.String())
	}
	var sum usageledger.Summary
	if err := json.Unmarshal(w.Body.Bytes(), &sum); err != nil {
		t.Fatal(err)
	}
	if sum.LicensedRosterID != "default" || sum.LicensedSeatsTotal == nil || *sum.LicensedSeatsTotal != 2 || sum.ZeroUsageSeatsCount == nil || *sum.ZeroUsageSeatsCount != 1 {
		t.Fatalf("unexpected roster counts: roster=%q total=%v zero=%v", sum.LicensedRosterID, sum.LicensedSeatsTotal, sum.ZeroUsageSeatsCount)
	}
	if len(sum.Groups) != 2 {
		t.Fatalf("expected 2 summary groups (alice + bob), got %d: %+v", len(sum.Groups), sum.Groups)
	}
	var foundBob bool
	for _, g := range sum.Groups {
		if g.Key["principal_id"] == "principal:bob" {
			foundBob = true
			if g.Requests != 0 || g.Records != 0 || g.CacheHitRatio != nil || g.UncachedInputTokens != nil || g.SuccessRate != nil || g.DistinctGroups != nil {
				t.Fatalf("bob zero-usage row leaked non-nil/non-zero metrics: %+v", g)
			}
		}
	}
	if !foundBob {
		t.Fatalf("expected zero-usage row for principal:bob in %+v", sum.Groups)
	}

	// Truncated summary must NOT synthesize zero-usage rows or zero_usage_seats_count.
	fTrunc := newRosterTestFixture(t, &truncatedUsageStore{Store: f.ledger})
	fTrunc.store = f.store
	fTrunc.h.Store = f.store
	wt := fTrunc.call(http.MethodGet, "/api/v1/usage/summary?group_by=principal_id&include_zero_usage_seats=true", "")
	if wt.Code != http.StatusOK {
		t.Fatalf("truncated summary: %d %s", wt.Code, wt.Body.String())
	}
	var sumT usageledger.Summary
	_ = json.Unmarshal(wt.Body.Bytes(), &sumT)
	if !sumT.Truncated || sumT.ZeroUsageSeatsCount != nil || len(sumT.Groups) > 1 {
		t.Fatalf("truncated summary should omit zero rows and leave zero_usage_seats_count=nil, got truncated=%v count=%v groups=%d", sumT.Truncated, sumT.ZeroUsageSeatsCount, len(sumT.Groups))
	}
	if !strings.Contains(strings.Join(sumT.Notes, " "), "truncated") {
		t.Fatalf("expected truncation note, got %+v", sumT.Notes)
	}
}

func TestBudgetStatusIncludeZeroUsageSeats(t *testing.T) {
	b, _ := budgetAdjustmentFixture(t)
	now := apQuotaNow
	b.h.clock = func() time.Time { return now }

	// Shared team budget AND per_principal seat budget.
	sharedSpec := `{
		"id":"team-shared",
		"limit":{"unit":"cost","currency":"USD","amount":"500.00"},
		"window":{"kind":"calendar","unit":"month","time_zone":"UTC"},
		"members":{"groups":[` + apGroup("engineering") + `]}
	}`
	if w := b.call(http.MethodPut, "/api/v1/budgets/team-shared", sharedSpec); w.Code != http.StatusOK {
		t.Fatalf("create shared: %d %s", w.Code, w.Body.String())
	}
	createBulkTestSeatBudget(t, b, "seat-monthly", "")

	// Seed 12 active spenders (exceeding TopSpenders top-10 cap) under BOTH budgets.
	ledgerStore := b.h.Ledger.Store()
	var rosterSeats []roster.Seat
	for i := 1; i <= 12; i++ {
		pid := fmt.Sprintf("principal:spender-%02d", i)
		cost := fmt.Sprintf("%d", (20-i)*1000) // spender-01 highest ... spender-12 lowest > 0
		appendUsageRecord(t, ledgerStore, "tenant", fmt.Sprintf("rec-s-%02d", i), pid, pid, now.Add(-time.Minute), cost, "team-shared", "seat-monthly")
		rosterSeats = append(rosterSeats, roster.Seat{
			RosterID:    "default",
			PrincipalID: pid,
			DisplayName: fmt.Sprintf("Spender %02d", i),
			Status:      roster.StatusActive,
		})
	}
	// Plus 2 genuine zero-usage active licensed seats.
	rosterSeats = append(rosterSeats,
		roster.Seat{RosterID: "default", PrincipalID: "principal:zero-1", DisplayName: "Zero One", Department: "eng", Tier: "seat", Status: roster.StatusActive},
		roster.Seat{RosterID: "default", PrincipalID: "principal:zero-2", DisplayName: "Zero Two", Department: "eng", Tier: "seat", Status: roster.StatusActive},
	)
	for _, s := range rosterSeats {
		raw, _ := json.Marshal(s)
		if _, err := b.h.Store.Put(context.Background(), resources.Record{
			TenantID: "tenant",
			Kind:     roster.KindSeat,
			ID:       roster.SeatResourceID("default", s.PrincipalID),
			Spec:     raw,
		}, 0); err != nil {
			t.Fatal(err)
		}
	}

	// Non-admin role gets 403 for include_zero_usage_seats=true.
	b.role(models.RoleDeployer)
	if w := b.call(http.MethodGet, "/api/v1/budgets/team-shared/status?include_zero_usage_seats=true", ""); w.Code != http.StatusForbidden {
		t.Fatalf("deployer budget status zero seats = %d, want 403", w.Code)
	}
	b.role(models.RoleAdmin)

	// Shared budget: only zero-1 and zero-2 appear in ZeroUsageSeats; 11th & 12th spenders MUST NOT be flagged as zero-usage!
	ws := b.call(http.MethodGet, "/api/v1/budgets/team-shared/status?include_zero_usage_seats=true", "")
	if ws.Code != http.StatusOK {
		t.Fatalf("shared budget status: %d %s", ws.Code, ws.Body.String())
	}
	var stShared BudgetStatus
	if err := json.Unmarshal(ws.Body.Bytes(), &stShared); err != nil {
		t.Fatal(err)
	}
	if len(stShared.TopSpenders) != 10 {
		t.Fatalf("expected 10 top spenders, got %d", len(stShared.TopSpenders))
	}
	if stShared.LicensedSeatsTotal == nil || *stShared.LicensedSeatsTotal != 14 || stShared.ZeroUsageSeatsTotal == nil || *stShared.ZeroUsageSeatsTotal != 2 || stShared.ZeroUsageSeatsTruncated {
		t.Fatalf("unexpected shared zero-usage totals: total=%v zero=%v trunc=%v", stShared.LicensedSeatsTotal, stShared.ZeroUsageSeatsTotal, stShared.ZeroUsageSeatsTruncated)
	}
	if len(stShared.ZeroUsageSeats) != 2 || stShared.ZeroUsageSeats[0].PrincipalID != "principal:zero-1" || stShared.ZeroUsageSeats[1].PrincipalID != "principal:zero-2" {
		t.Fatalf("expected only zero-1 and zero-2 (NOT spender-11/12), got %+v", stShared.ZeroUsageSeats)
	}

	// Partitioned per_principal budget WITHOUT ?scope_key= requires PARTITION_SCOPE_REQUIRED
	// when caller has no subject (dev admin mode), yet succeeds with omitted partition
	// counters when include_zero_usage_seats=true.
	savedIdentity := b.identity
	b.identity = nil
	if wNoScope := b.call(http.MethodGet, "/api/v1/budgets/seat-monthly/status", ""); wNoScope.Code != http.StatusBadRequest {
		t.Fatalf("per_principal without scope_key and without include_zero_usage_seats = %d %s, want 400", wNoScope.Code, wNoScope.Body.String())
	}
	wp := b.call(http.MethodGet, "/api/v1/budgets/seat-monthly/status?include_zero_usage_seats=true", "")
	b.identity = savedIdentity
	if wp.Code != http.StatusOK {
		t.Fatalf("per_principal zero-usage status without scope_key: %d %s", wp.Code, wp.Body.String())
	}
	var rawMap map[string]any
	_ = json.Unmarshal(wp.Body.Bytes(), &rawMap)
	for _, omitted := range []string{"limit", "spent", "reserved", "remaining"} {
		if _, present := rawMap[omitted]; present {
			t.Fatalf("expected partition counter %q omitted on per_principal status without scope_key, body=%s", omitted, wp.Body.String())
		}
	}
	var stPart BudgetStatus
	_ = json.Unmarshal(wp.Body.Bytes(), &stPart)
	if stPart.ZeroUsageSeatsTotal == nil || *stPart.ZeroUsageSeatsTotal != 2 || len(stPart.ZeroUsageSeats) != 2 {
		t.Fatalf("unexpected per_principal zero seats: %+v", stPart)
	}

	// Response cap at 1000 zero-usage seats with zero_usage_seats_truncated=true.
	var bulkOps []resources.BatchOp
	for i := 0; i < 1005; i++ {
		s := roster.Seat{RosterID: "big-roster", PrincipalID: fmt.Sprintf("principal:zero-%04d", i), Status: roster.StatusActive}
		spec, _ := json.Marshal(s)
		bulkOps = append(bulkOps, resources.BatchOp{
			Record:        resources.Record{TenantID: "tenant", Kind: roster.KindSeat, ID: roster.SeatResourceID("big-roster", s.PrincipalID), Spec: spec},
			Unconditional: true,
		})
	}
	if _, err := resources.ApplyChunkedBatch(context.Background(), b.h.Store, "tenant", roster.KindSeat, bulkOps); err != nil {
		t.Fatal(err)
	}
	wcap := b.call(http.MethodGet, "/api/v1/budgets/seat-monthly/status?include_zero_usage_seats=true&roster_id=big-roster", "")
	if wcap.Code != http.StatusOK {
		t.Fatalf("capped budget status: %d %s", wcap.Code, wcap.Body.String())
	}
	var stCap BudgetStatus
	_ = json.Unmarshal(wcap.Body.Bytes(), &stCap)
	if !stCap.ZeroUsageSeatsTruncated || len(stCap.ZeroUsageSeats) != 1000 || stCap.ZeroUsageSeatsTotal == nil || *stCap.ZeroUsageSeatsTotal != 1005 {
		t.Fatalf("expected 1000/1005 truncated zero seats, got len=%d total=%v truncated=%v", len(stCap.ZeroUsageSeats), stCap.ZeroUsageSeatsTotal, stCap.ZeroUsageSeatsTruncated)
	}

	// Without counters, an empty ledger does not prove that nobody has spent.
	b.h.Ledger = usageledger.NewRecorder(usageledger.NewMemoryStore())
	if w := b.call(http.MethodGet, "/api/v1/budgets/seat-monthly/status?include_zero_usage_seats=true", ""); w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"top_spenders"`) {
		t.Fatalf("status without counters and records: %d %s", w.Code, w.Body.String())
	}

	// Truncated usage ledger leaves zero_usage_seats_total == nil.
	b.h.Ledger = usageledger.NewRecorder(&truncatedUsageStore{Store: ledgerStore})
	wtrunc := b.call(http.MethodGet, "/api/v1/budgets/team-shared/status?include_zero_usage_seats=true", "")
	if wtrunc.Code != http.StatusOK {
		t.Fatalf("truncated budget status: %d %s", wtrunc.Code, wtrunc.Body.String())
	}
	var stTrunc BudgetStatus
	_ = json.Unmarshal(wtrunc.Body.Bytes(), &stTrunc)
	if stTrunc.ZeroUsageSeatsTotal != nil || len(stTrunc.ZeroUsageSeats) != 0 {
		t.Fatalf("truncated ledger should omit zero_usage_seats and keep total nil, got total=%v len=%d", stTrunc.ZeroUsageSeatsTotal, len(stTrunc.ZeroUsageSeats))
	}
}
