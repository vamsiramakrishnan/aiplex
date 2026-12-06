package sqlstore

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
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

	listed, total, err := store.ListTemplates(ctx, models.PlaneLLMPlex, 1, 10)
	if err != nil || total != 1 || len(listed) != 1 {
		t.Fatalf("ListTemplates: total=%d len=%d err=%v", total, len(listed), err)
	}
	if listed[0].PricingStatus != models.PricingStatusLegacyUnsourced || listed[0].Pricing == nil || listed[0].Pricing.Status != models.PricingStatusLegacyUnsourced {
		t.Fatalf("ListTemplates did not flag legacy_unsourced: status=%q pricing=%+v", listed[0].PricingStatus, listed[0].Pricing)
	}
}
