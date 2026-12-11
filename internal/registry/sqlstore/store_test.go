package sqlstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestRebindForDialect(t *testing.T) {
	q := `SELECT id FROM tbl WHERE tenant_id = ? AND note = 'literal?' AND id = ?`
	if got := RebindForDialect(DialectSQLite, q); got != q {
		t.Fatalf("sqlite rebind mutated query: %q", got)
	}
	wantPG := `SELECT id FROM tbl WHERE tenant_id = $1 AND note = 'literal?' AND id = $2`
	if got := RebindForDialect(DialectPostgres, q); got != wantPG {
		t.Fatalf("postgres rebind = %q, want %q", got, wantPG)
	}
}

func TestSQLiteResourcesCASTombstoneAndRestartDurability(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "aiplex.db")

	store, err := Open(ctx, DialectSQLite, dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	res := store.ModuleResources()

	created, err := res.Put(ctx, resources.Record{
		TenantID: "acme",
		Kind:     "access-point",
		ID:       "eng",
		Spec:     json.RawMessage(`{"display_name":"Engineering"}`),
	}, 0)
	if err != nil || created.Revision != 1 {
		t.Fatalf("create failed: rec=%+v err=%v", created, err)
	}

	// Duplicate create must conflict.
	if _, err := res.Put(ctx, created, 0); !errors.Is(err, resources.ErrConflict) {
		t.Fatalf("expected conflict on duplicate create, got %v", err)
	}

	// Delete retains tombstone so recreating advances revision to 2.
	if err := res.Delete(ctx, "acme", "access-point", "eng", 1); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := res.Get(ctx, "acme", "access-point", "eng"); !errors.Is(err, resources.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if _, err := res.Put(ctx, resources.Record{TenantID: "acme", Kind: "access-point", ID: "eng", Spec: json.RawMessage(`{"v":2}`)}, 1); !errors.Is(err, resources.ErrConflict) {
		t.Fatalf("expected stale rev conflict on deleted resource, got %v", err)
	}
	recreated, err := res.Put(ctx, resources.Record{TenantID: "acme", Kind: "access-point", ID: "eng", Spec: json.RawMessage(`{"v":2}`)}, 0)
	if err != nil || recreated.Revision != 2 {
		t.Fatalf("recreate expected revision 2, got %+v err=%v", recreated, err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Re-open the same file to verify durable persistence across restart.
	reopened, err := Open(ctx, DialectSQLite, dbPath)
	if err != nil {
		t.Fatalf("reopen sqlite: %v", err)
	}
	defer reopened.Close()
	got, err := reopened.ModuleResources().Get(ctx, "acme", "access-point", "eng")
	if err != nil || got.Revision != 2 {
		t.Fatalf("persisted record mismatch: %+v err=%v", got, err)
	}
}

func TestSQLiteQuotaConcurrentAdmissionNoOvershoot(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, DialectSQLite, filepath.Join(t.TempDir(), "quota.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()

	qs := store.QuotaStore()
	type counter struct {
		Remaining int `json:"remaining"`
	}
	if err := qs.Update(ctx, "acme", func(tx quotaplex.Tx) error {
		return tx.Create("bucket", "shared", counter{Remaining: 10})
	}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	var admitted atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = qs.Update(ctx, "acme", func(tx quotaplex.Tx) error {
				var c counter
				if err := tx.Get("bucket", "shared", &c); err != nil {
					return err
				}
				if c.Remaining <= 0 {
					return errors.New("exhausted")
				}
				c.Remaining--
				if err := tx.Put("bucket", "shared", c); err != nil {
					return err
				}
				admitted.Add(1)
				return nil
			})
		}()
	}
	wg.Wait()

	if admitted.Load() != 10 {
		t.Fatalf("expected exactly 10 admissions without overshoot, got %d", admitted.Load())
	}
	var final counter
	if err := qs.View(ctx, "acme", func(tx quotaplex.Tx) error {
		return tx.Get("bucket", "shared", &final)
	}); err != nil || final.Remaining != 0 {
		t.Fatalf("expected 0 remaining, got %+v err=%v", final, err)
	}
}

func TestSQLiteUsageLedgerBackfillFeedbackAndAudit(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, DialectSQLite, filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()

	ledger := store.UsageLedger(24 * time.Hour)
	now := time.Now().UTC().Add(-time.Minute)
	inTok, outTok := int64(100), int64(50)
	rec := usageledger.Record{
		ID:            "rec_1",
		TenantID:      "acme",
		Plane:         "llmplex",
		Operation:     "chat.completions",
		Provider:      "openai",
		ModelID:       "gpt-4o-mini",
		AccessPointID: "eng",
		CallerKind:    "user",
		PrincipalID:   "principal-1",
		RequestID:     "req-1",
		TraceID:       "0123456789abcdef0123456789abcdef",
		StartedAt:     now,
		FinishedAt:    now.Add(120 * time.Millisecond),
		Status:        usageledger.StatusOK,
		Source:        usageledger.SourceManaged,
		Usage:         &usageledger.Usage{InputTokens: &inTok, OutputTokens: &outTok},
		Cost:          usageledger.Cost{Basis: usageledger.BasisUnknown},
	}
	if err := ledger.Append(ctx, rec); err != nil {
		t.Fatalf("append usage: %v", err)
	}
	if err := ledger.Append(ctx, rec); !errors.Is(err, usageledger.ErrConflict) {
		t.Fatalf("expected duplicate usage conflict, got %v", err)
	}
	page, err := ledger.List(ctx, "acme", usageledger.Query{Filter: usageledger.Filter{ModelID: "gpt-4o-mini", TraceID: rec.TraceID}})
	if err != nil || len(page.Records) != 1 || page.Records[0].ID != "rec_1" {
		t.Fatalf("list usage mismatch: %+v err=%v", page, err)
	}

	bf := ledger.(usageledger.CostBackfiller)
	backfilledAt := now.Add(time.Minute)
	updated, err := bf.BackfillCost(ctx, "acme", "rec_1", usageledger.Cost{
		Basis:        usageledger.BasisEstimated,
		Currency:     "USD",
		Amount:       "450",
		Scale:        6,
		PriceID:      "p1",
		BackfilledAt: &backfilledAt,
	})
	if err != nil || !updated {
		t.Fatalf("backfill failed: updated=%v err=%v", updated, err)
	}
	// Second backfill must be a no-op because cost is no longer unknown.
	updated2, err := bf.BackfillCost(ctx, "acme", "rec_1", usageledger.Cost{Basis: usageledger.BasisEstimated, Currency: "USD", Amount: "1000000", Scale: 6})
	if err != nil || updated2 {
		t.Fatalf("expected second backfill no-op: updated=%v err=%v", updated2, err)
	}

	fb := store.UsageFeedback(24 * time.Hour)
	if err := fb.Append(ctx, usageledger.Feedback{ID: "fb_1", TenantID: "acme", RecordID: "rec_1", By: "principal-1", CreatedAt: now, Score: 1, Label: "helpful"}); err != nil {
		t.Fatalf("append feedback: %v", err)
	}
	latest, err := fb.Latest(ctx, "acme", []string{"rec_1"})
	if err != nil || latest["rec_1"].Label != "helpful" {
		t.Fatalf("latest feedback: %+v err=%v", latest, err)
	}

	aud := store.AuditStore()
	if err := aud.Append(ctx, audit.Event{ID: "a1", Timestamp: now, TenantID: "acme", PrincipalID: "principal-1", Method: "PUT", Path: "/api/v1/budgets/b1", Action: "upsert", ResourceKind: "budget", ResourceID: "b1", StatusCode: 200}); err != nil {
		t.Fatalf("append audit: %v", err)
	}
	audPage, err := aud.List(ctx, "acme", audit.Filter{ResourceKind: "budget"})
	if err != nil || len(audPage.Events) != 1 || audPage.Events[0].ID != "a1" {
		t.Fatalf("list audit: %+v err=%v", audPage, err)
	}

	// Verify legacy store + VersionedConfigurationStore + ReadIdentityAccess.
	if err := store.PutRoleBinding(ctx, &models.RoleBinding{ID: "rb-1", Group: "admins", Role: models.RoleAdmin, Scopes: []string{"llm:model:*"}}); err != nil {
		t.Fatalf("put role binding: %v", err)
	}
	if err := store.SetUserScopes(ctx, "principal-1", []string{"aiplex:tenant:acme"}); err != nil {
		t.Fatalf("set user scopes: %v", err)
	}
	bindings, scopes, gen, err := store.ReadIdentityAccess(ctx, "principal-1")
	if err != nil || len(bindings) != 1 || len(scopes) != 1 || gen < 2 {
		t.Fatalf("ReadIdentityAccess: bindings=%d scopes=%v gen=%d err=%v", len(bindings), scopes, gen, err)
	}
	if _, err := store.GetConfiguration(ctx, registry.ConfigRoleBinding, "rb-1"); err != nil {
		t.Fatalf("GetConfiguration: %v", err)
	}
}

func TestSQLiteLegacyTemplatePricingFlagged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := Open(ctx, DialectSQLite, filepath.Join(t.TempDir(), "templates.db"))
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	defer store.Close()

	if err := store.PutTemplate(ctx, &models.Template{
		ID:      "legacy-row",
		Plane:   models.PlaneLLMPlex,
		Name:    "Legacy Row",
		ModelID: "legacy-row",
		Pricing: &models.Pricing{Input: 0.5, Output: 1.5},
	}); err != nil {
		t.Fatalf("put legacy template: %v", err)
	}

	got, err := store.GetTemplate(ctx, "legacy-row")
	if err != nil {
		t.Fatalf("GetTemplate: %v", err)
	}
	if got.PricingStatus != models.PricingStatusLegacyUnsourced || got.Pricing == nil || got.Pricing.Status != models.PricingStatusLegacyUnsourced {
		t.Fatalf("GetTemplate did not flag legacy_unsourced: status=%q pricing=%+v", got.PricingStatus, got.Pricing)
	}

	listed, total, err := store.ListTemplates(ctx, models.PlaneLLMPlex, 0, 10)
	if err != nil || total != 1 || len(listed) != 1 {
		t.Fatalf("ListTemplates: total=%d len=%d err=%v", total, len(listed), err)
	}
	if listed[0].PricingStatus != models.PricingStatusLegacyUnsourced || listed[0].Pricing == nil || listed[0].Pricing.Status != models.PricingStatusLegacyUnsourced {
		t.Fatalf("ListTemplates did not flag legacy_unsourced: status=%q pricing=%+v", listed[0].PricingStatus, listed[0].Pricing)
	}
}

func TestSQLiteFinOpsFiltersAndTriggerProjectionSync(t *testing.T) {
	ctx := context.Background()
	store := contractStore(t)
	ledger := store.UsageLedger(24 * time.Hour)
	memory := usageledger.NewMemoryStore(usageledger.WithRetention(24 * time.Hour))
	now := time.Now().UTC().Add(-time.Minute)

	r1 := contractUsage("fin-1", now)
	r1.BillingTier = usageledger.BillingTier1PPAYG
	r1.WorkflowLoop = usageledger.WorkflowLoopInner
	r1.ActorOrigin = usageledger.ActorOriginHuman
	r1.GrossCostUSD = "0.500000"
	r1.NetCostUSD = "0.400000"
	r1.DiscountID = "ent-20"
	r1.DiscountPct = "20"
	r1.Productivity = &usageledger.ProductivityMetrics{
		ToolCallsAccepted: usageledger.Int64(4),
		ToolCallsRejected: usageledger.Int64(1),
		PRCorrelationID:   "org/repo#12",
		PRState:           usageledger.PRStateMerged,
	}

	r2 := contractUsage("fin-2", now.Add(time.Second))
	r2.BillingTier = usageledger.BillingTierIncludedPool
	r2.WorkflowLoop = usageledger.WorkflowLoopOuter
	r2.ActorOrigin = usageledger.ActorOriginAgent

	rLegacy := contractUsage("fin-legacy", now.Add(2*time.Second)) // empty FinOps dims

	rExplicitUnk := contractUsage("fin-unk", now.Add(3*time.Second))
	rExplicitUnk.BillingTier = usageledger.BillingTierUnknown
	rExplicitUnk.WorkflowLoop = usageledger.WorkflowLoopUnknown
	rExplicitUnk.ActorOrigin = usageledger.ActorOriginUnknown

	for _, r := range []usageledger.Record{r1, r2, rLegacy, rExplicitUnk} {
		if err := ledger.Append(ctx, r); err != nil {
			t.Fatalf("sql append %s: %v", r.ID, err)
		}
		if err := memory.Append(ctx, r); err != nil {
			t.Fatalf("mem append %s: %v", r.ID, err)
		}
	}

	filters := []usageledger.Filter{
		{},
		{BillingTier: usageledger.BillingTier1PPAYG},
		{BillingTier: usageledger.BillingTierUnknown},
		{WorkflowLoop: usageledger.WorkflowLoopOuter},
		{WorkflowLoop: usageledger.WorkflowLoopUnknown},
		{ActorOrigin: usageledger.ActorOriginAgent},
		{ActorOrigin: usageledger.ActorOriginUnknown},
		{BillingTier: usageledger.BillingTier1PPAYG, WorkflowLoop: usageledger.WorkflowLoopInner, ActorOrigin: usageledger.ActorOriginHuman},
	}
	for _, f := range filters {
		sqlPage, err := ledger.List(ctx, "acme", usageledger.Query{Filter: f, Limit: 100})
		if err != nil {
			t.Fatalf("sql list %+v: %v", f, err)
		}
		memPage, err := memory.List(ctx, "acme", usageledger.Query{Filter: f, Limit: 100})
		if err != nil {
			t.Fatalf("mem list %+v: %v", f, err)
		}
		var gotIDs, wantIDs []string
		for _, r := range sqlPage.Records {
			gotIDs = append(gotIDs, r.ID)
		}
		for _, r := range memPage.Records {
			wantIDs = append(wantIDs, r.ID)
		}
		if !reflect.DeepEqual(gotIDs, wantIDs) {
			t.Fatalf("filter %+v parity mismatch: sql=%v mem=%v", f, gotIDs, wantIDs)
		}
	}

	// Verify UPDATE OF record_json trigger keeps billing_tier, workflow_loop, actor_origin columns synced.
	updated := rLegacy
	updated.BillingTier = usageledger.BillingTier3PPAYG
	updated.WorkflowLoop = usageledger.WorkflowLoopOuter
	updated.ActorOrigin = usageledger.ActorOriginAgent
	raw, _ := json.Marshal(updated)
	if _, err := store.db.ExecContext(ctx, `UPDATE usage_ledger_records SET record_json = ? WHERE tenant_id = ? AND id = ?`, string(raw), "acme", updated.ID); err != nil {
		t.Fatalf("update record_json: %v", err)
	}
	afterPage, err := ledger.List(ctx, "acme", usageledger.Query{Filter: usageledger.Filter{BillingTier: usageledger.BillingTier3PPAYG, WorkflowLoop: usageledger.WorkflowLoopOuter, ActorOrigin: usageledger.ActorOriginAgent}})
	if err != nil || len(afterPage.Records) != 1 || afterPage.Records[0].ID != updated.ID {
		t.Fatalf("update trigger failed to project FinOps dimensions: %+v err=%v", afterPage, err)
	}

	// Verify Summarize over SQLite aggregates Gross/Net cost and Productivity.
	sum, err := usageledger.Summarize(ctx, ledger, "acme", usageledger.SummaryQuery{
		Filter: usageledger.Filter{BillingTier: usageledger.BillingTier1PPAYG},
	})
	if err != nil || len(sum.Groups) != 1 {
		t.Fatalf("summarize over sqlite: %+v err=%v", sum, err)
	}
	g := sum.Groups[0]
	if g.GrossCostUSD != "0.500000" || g.NetCostUSD != "0.400000" || g.Productivity == nil || g.Productivity.ToolCallsAccepted != 4 || g.Productivity.PRCorrelatedEvents != 1 {
		t.Fatalf("sqlite summary group mismatch: %+v", g)
	}
}

func TestSQLiteResourcesPutBatch1000AndMixedConflicts(t *testing.T) {
	ctx := context.Background()
	store := contractStore(t)
	res := store.ModuleResources()
	bp, ok := res.(resources.BatchPutter)
	if !ok {
		t.Fatal("sqlstore.ModuleResources() does not implement resources.BatchPutter")
	}

	// Empty batch and canceled context.
	if empty, err := bp.PutBatch(ctx, nil); err != nil || len(empty) != 0 {
		t.Fatalf("empty PutBatch = (%+v, %v)", empty, err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := bp.PutBatch(cctx, []resources.BatchPutItem{{
		Record: resources.Record{TenantID: "acme", Kind: usageledger.KindLicensedSeat, ID: "s0", Spec: json.RawMessage(`{}`)},
	}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Seed conflict and tombstone fixtures.
	seeded, err := res.Put(ctx, resources.Record{TenantID: "acme", Kind: usageledger.KindLicensedSeat, ID: "existing", Spec: json.RawMessage(`{"v":1}`)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := res.Put(ctx, resources.Record{TenantID: "acme", Kind: usageledger.KindLicensedSeat, ID: "deleted", Spec: json.RawMessage(`{"v":1}`)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := res.Delete(ctx, "acme", usageledger.KindLicensedSeat, "deleted", deleted.Revision); err != nil {
		t.Fatal(err)
	}

	// Build 1,050 items spanning multiple chunks with mixed CAS conflicts, invalid JSON, and tombstone cases.
	items := make([]resources.BatchPutItem, 0, 1055)
	for i := 0; i < 1050; i++ {
		items = append(items, resources.BatchPutItem{
			Record: resources.Record{
				TenantID: "acme",
				Kind:     usageledger.KindLicensedSeat,
				ID:       fmt.Sprintf("seat-%04d", i),
				Spec:     json.RawMessage(fmt.Sprintf(`{"n":%d}`, i)),
			},
			Expected: 0,
		})
	}
	// Inject a conflict in chunk 1 (index 300 duplicates seat-0001 with expected=0 -> ErrConflict),
	// invalid spec at index 301, valid update of existing at 1050, stale update of existing at 1051,
	// stale update of tombstone at 1052, valid recreate of tombstone at 1053.
	items[300] = resources.BatchPutItem{
		Record:   resources.Record{TenantID: "acme", Kind: usageledger.KindLicensedSeat, ID: "seat-0001", Spec: json.RawMessage(`{"n":999}`)},
		Expected: 0,
	}
	items[301] = resources.BatchPutItem{
		Record:   resources.Record{TenantID: "acme", Kind: usageledger.KindLicensedSeat, ID: "bad-json", Spec: json.RawMessage(`{broken`)},
		Expected: 0,
	}
	items = append(items,
		resources.BatchPutItem{
			Record:   resources.Record{TenantID: "acme", Kind: usageledger.KindLicensedSeat, ID: "existing", Spec: json.RawMessage(`{"v":2}`)},
			Expected: seeded.Revision,
		},
		resources.BatchPutItem{
			Record:   resources.Record{TenantID: "acme", Kind: usageledger.KindLicensedSeat, ID: "existing", Spec: json.RawMessage(`{"v":3}`)},
			Expected: seeded.Revision, // stale!
		},
		resources.BatchPutItem{
			Record:   resources.Record{TenantID: "acme", Kind: usageledger.KindLicensedSeat, ID: "deleted", Spec: json.RawMessage(`{"v":2}`)},
			Expected: deleted.Revision, // stale tombstone!
		},
		resources.BatchPutItem{
			Record:   resources.Record{TenantID: "acme", Kind: usageledger.KindLicensedSeat, ID: "deleted", Spec: json.RawMessage(`{"v":2}`)},
			Expected: 0, // recreate!
		},
	)

	results, err := bp.PutBatch(ctx, items)
	if err != nil {
		t.Fatalf("PutBatch failed: %v", err)
	}
	if len(results) != len(items) {
		t.Fatalf("results len = %d, want %d", len(results), len(items))
	}
	if !errors.Is(results[300].Err, resources.ErrConflict) {
		t.Fatalf("index 300 expected ErrConflict, got %v", results[300].Err)
	}
	if results[301].Err == nil || errors.Is(results[301].Err, resources.ErrConflict) {
		t.Fatalf("index 301 expected validation error, got %v", results[301].Err)
	}
	if results[1050].Err != nil || results[1050].Record.Revision != 2 {
		t.Fatalf("index 1050 update failed: %+v", results[1050])
	}
	if !errors.Is(results[1051].Err, resources.ErrConflict) {
		t.Fatalf("index 1051 expected ErrConflict, got %v", results[1051].Err)
	}
	if !errors.Is(results[1052].Err, resources.ErrConflict) {
		t.Fatalf("index 1052 expected ErrConflict against tombstone, got %v", results[1052].Err)
	}
	if results[1053].Err != nil || results[1053].Record.Revision <= deleted.Revision {
		t.Fatalf("index 1053 recreate failed: %+v", results[1053])
	}

	// Verify valid items in the same chunk as 300/301 committed cleanly (1048 seats + existing + deleted = 1050).
	listed, err := res.List(ctx, "acme", usageledger.KindLicensedSeat)
	if err != nil || len(listed) != 1050 {
		t.Fatalf("listed count = %d, err = %v (want 1050)", len(listed), err)
	}
}

func TestSQLiteResourcesPrefixPaginationAndChunkedBatch(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, DialectSQLite, filepath.Join(t.TempDir(), "batch.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer store.Close()
	mr := store.ModuleResources()

	ops := make([]resources.BatchOp, 520)
	for i := range ops {
		pfx := "budget:a/"
		if i >= 510 {
			pfx = "café/"
		}
		ops[i] = resources.BatchOp{
			Record: resources.Record{
				TenantID: "acme",
				Kind:     "budget-adjustment",
				ID:       pfx + string(rune('a'+(i%26))) + "-" + time.Date(2026, 1, 1, 0, 0, 0, i, time.UTC).Format("000") + "-" + string([]byte{byte('0' + (i/100)%10), byte('0' + (i/10)%10), byte('0' + i%10)}),
				Spec:     json.RawMessage(`{"v":1}`),
			},
			Unconditional: true,
		}
	}
	saved, err := resources.ApplyChunkedBatch(ctx, mr, "acme", "budget-adjustment", ops)
	if err != nil || len(saved) != 520 {
		t.Fatalf("ApplyChunkedBatch len=%d err=%v", len(saved), err)
	}

	// Verify UTF-8 prefix isolation & cursor continuation.
	var gotCafe []string
	q := resources.Query{Prefix: "café/", Limit: 3}
	for {
		page, err := resources.ListPage(ctx, mr, "acme", "budget-adjustment", q)
		if err != nil {
			t.Fatal(err)
		}
		for _, rec := range page.Records {
			gotCafe = append(gotCafe, rec.ID)
		}
		if page.NextCursor == "" {
			break
		}
		if _, err := resources.ListPage(ctx, mr, "acme", "budget-adjustment", resources.Query{Prefix: "budget:a/", Cursor: page.NextCursor}); !errors.Is(err, resources.ErrInvalidQuery) {
			t.Fatalf("expected ErrInvalidQuery on prefix mismatch cursor, got %v", err)
		}
		q.Cursor = page.NextCursor
	}
	if len(gotCafe) != 10 {
		t.Fatalf("expected 10 café/ records, got %d: %v", len(gotCafe), gotCafe)
	}

	// Verify transactional rollback on CAS mismatch within ApplyBatch.
	id0 := saved[0].ID
	id1 := saved[1].ID
	if _, err := mr.(resources.BatchStore).ApplyBatch(ctx, "acme", "budget-adjustment", []resources.BatchOp{
		{Record: resources.Record{TenantID: "acme", Kind: "budget-adjustment", ID: id0, Spec: json.RawMessage(`{"v":99}`)}, Unconditional: true},
		{Record: resources.Record{TenantID: "acme", Kind: "budget-adjustment", ID: id1, Spec: json.RawMessage(`{"v":99}`)}, Expected: 999},
	}); !errors.Is(err, resources.ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	check0, _ := mr.Get(ctx, "acme", "budget-adjustment", id0)
	if string(check0.Spec) != `{"v":1}` {
		t.Fatalf("SQLite batch rollback failed: %s", string(check0.Spec))
	}
}
