package sqlstore

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/capability"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
)

func TestSQLiteAuditHashChainPersistenceChainHeadAndTamperDetection(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "audit_chain.db")
	store, err := Open(ctx, DialectSQLite, dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}

	aud := store.AuditStore()
	chs, ok := aud.(audit.ChainHeadStore)
	if !ok {
		t.Fatal("sqlstore AuditStore does not implement audit.ChainHeadStore")
	}

	emptyHead, err := chs.ChainHead(ctx, "acme")
	if err != nil {
		t.Fatalf("ChainHead empty: %v", err)
	}
	if emptyHead.TenantID != "acme" || emptyHead.ChainSeq != 0 || emptyHead.HeadHash != "" || emptyHead.EventCount != 0 {
		t.Fatalf("unexpected empty head: %+v", emptyHead)
	}

	base := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if err := aud.Append(ctx, audit.Event{
			ID:           fmt.Sprintf("ev-%d", i+1),
			Timestamp:    base.Add(time.Duration(i) * time.Minute),
			TenantID:     "acme",
			PrincipalID:  "alice",
			Method:       http.MethodPut,
			Path:         "/api/v1/budgets/monthly",
			Action:       "upsert",
			ResourceKind: "budget",
			ResourceID:   "monthly",
			StatusCode:   200,
			DurationMS:   int64(5 + i),
			Summary:      fmt.Sprintf("step %d", i+1),
			CanonicalURI: capability.ForBudget("acme", "monthly").String(),
		}); err != nil {
			t.Fatalf("append acme[%d]: %v", i, err)
		}
	}

	// Separate tenant gets an independent chain starting at seq 1.
	if err := aud.Append(ctx, audit.Event{
		ID:           "other-1",
		Timestamp:    base,
		TenantID:     "beta",
		PrincipalID:  "bob",
		Method:       http.MethodPost,
		Path:         "/api/v1/policies",
		Action:       "create",
		ResourceKind: "access_policy",
		ResourceID:   "p1",
		StatusCode:   201,
		CanonicalURI: capability.ForPolicy("beta", "p1").String(),
	}); err != nil {
		t.Fatalf("append beta: %v", err)
	}

	headBeforeClose, err := chs.ChainHead(ctx, "acme")
	if err != nil {
		t.Fatalf("ChainHead(acme): %v", err)
	}
	if headBeforeClose.ChainSeq != 3 || headBeforeClose.EventCount != 3 || headBeforeClose.HeadHash == "" {
		t.Fatalf("unexpected headBeforeClose: %+v", headBeforeClose)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Reopen and append a 4th event; chain must resume seamlessly from seq 3.
	reopened, err := Open(ctx, DialectSQLite, dbPath)
	if err != nil {
		t.Fatalf("reopen sqlite: %v", err)
	}
	defer reopened.Close()

	aud2 := reopened.AuditStore()
	chs2 := aud2.(audit.ChainHeadStore)
	if err := aud2.Append(ctx, audit.Event{
		ID:           "ev-4",
		Timestamp:    base.Add(3 * time.Minute),
		TenantID:     "acme",
		PrincipalID:  "alice",
		Method:       http.MethodDelete,
		Path:         "/api/v1/budgets/monthly",
		Action:       "delete",
		ResourceKind: "budget",
		ResourceID:   "monthly",
		StatusCode:   204,
		Summary:      "step 4",
		CanonicalURI: capability.ForBudget("acme", "monthly").String(),
	}); err != nil {
		t.Fatalf("append after reopen: %v", err)
	}

	headAfter, err := chs2.ChainHead(ctx, "acme")
	if err != nil {
		t.Fatalf("ChainHead after reopen: %v", err)
	}
	if headAfter.ChainSeq != 4 || headAfter.EventCount != 4 {
		t.Fatalf("unexpected headAfter: %+v", headAfter)
	}

	page, err := aud2.List(ctx, "acme", audit.Filter{Query: "aiplex://acme/budget/monthly"})
	if err != nil || len(page.Events) != 4 {
		t.Fatalf("list by canonical_uri = (%d, %v), want 4", len(page.Events), err)
	}
	if page.Events[0].ChainSeq != 4 || page.Events[0].PrevHash != headBeforeClose.HeadHash {
		t.Fatalf("reopened append did not chain from seq 3 head: ev=%+v prevHead=%+v", page.Events[0], headBeforeClose)
	}
	if page.Events[3].ChainSeq != 1 || page.Events[3].PrevHash != audit.GenesisHash {
		t.Fatalf("seq 1 prev_hash mismatch: %+v", page.Events[3])
	}

	signer, err := receipts.NewEphemeralEd25519Signer("sqlstore-k1")
	if err != nil {
		t.Fatal(err)
	}

	firstPage, err := aud2.List(ctx, "acme", audit.Filter{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	var exportBuf bytes.Buffer
	written, err := audit.WriteSignedExportNDJSON(ctx, aud2, "acme", audit.Filter{}, firstPage, &exportBuf, signer)
	if err != nil || written != 4 {
		t.Fatalf("WriteSignedExportNDJSON = (%d, %v), want (4, nil)", written, err)
	}
	rep, err := receipts.VerifyNDJSONAuditStream(bytes.NewReader(exportBuf.Bytes()), signer.PublicKey())
	if err != nil || !rep.Valid || !rep.SignatureValid || !rep.KeyPinned || rep.ChainHeadHash != headAfter.HeadHash {
		t.Fatalf("VerifyNDJSONAuditStream failed: report=%+v err=%v", rep, err)
	}

	// Simulate out-of-band SQL tampering on a middle event and verify detection.
	if _, err := reopened.db.ExecContext(ctx, `UPDATE audit_events SET summary = 'tampered!' WHERE tenant_id = 'acme' AND id = 'ev-2'`); err != nil {
		t.Fatalf("tamper SQL: %v", err)
	}
	tamperedFirst, err := aud2.List(ctx, "acme", audit.Filter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var tamperedBuf bytes.Buffer
	if _, err := audit.WriteSignedExportNDJSON(ctx, aud2, "acme", audit.Filter{}, tamperedFirst, &tamperedBuf, signer); err != nil {
		t.Fatal(err)
	}
	tamperedRep, err := receipts.VerifyNDJSONAuditStream(bytes.NewReader(tamperedBuf.Bytes()), signer.PublicKey())
	if err != nil {
		t.Fatalf("VerifyNDJSONAuditStream on tampered DB: %v", err)
	}
	if tamperedRep.Valid || len(tamperedRep.BrokenLinks) == 0 {
		t.Fatalf("expected BrokenLinks for tampered SQLite row, got %+v", tamperedRep)
	}

	// Verify beta tenant remained untouched and valid.
	betaHead, err := chs2.ChainHead(ctx, "beta")
	if err != nil || betaHead.ChainSeq != 1 || betaHead.EventCount != 1 {
		t.Fatalf("unexpected beta head: %+v err=%v", betaHead, err)
	}
}

func TestSQLiteAuditConcurrentAppendsPreserveContiguousChain(t *testing.T) {
	ctx := context.Background()
	store := contractStore(t)
	aud := store.AuditStore()
	chs := aud.(audit.ChainHeadStore)

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	base := time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- aud.Append(ctx, audit.Event{
				ID:           fmt.Sprintf("conc-%02d", i),
				Timestamp:    base,
				TenantID:     "acme",
				PrincipalID:  "alice",
				Method:       http.MethodPost,
				Path:         "/api/v1/budgets",
				Action:       "create",
				ResourceKind: "budget",
				StatusCode:   201,
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent append failed: %v", err)
		}
	}

	head, err := chs.ChainHead(ctx, "acme")
	if err != nil {
		t.Fatalf("ChainHead: %v", err)
	}
	if head.ChainSeq != workers || head.EventCount != workers {
		t.Fatalf("unexpected head after concurrent appends: %+v", head)
	}

	signer, err := receipts.NewEphemeralEd25519Signer("conc-k1")
	if err != nil {
		t.Fatal(err)
	}
	firstPage, err := aud.List(ctx, "acme", audit.Filter{Limit: workers})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := audit.WriteSignedExportNDJSON(ctx, aud, "acme", audit.Filter{}, firstPage, &buf, signer); err != nil {
		t.Fatal(err)
	}
	rep, err := receipts.VerifyNDJSONAuditStream(bytes.NewReader(buf.Bytes()), signer.PublicKey())
	if err != nil || !rep.Valid {
		t.Fatalf("concurrent chain verification failed: report=%+v err=%v", rep, err)
	}
}

func TestSQLiteAuditLegacyRowsUpgradeCoexistsWithChainedAppends(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy_audit.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := migrationFiles.ReadFile("migrations/sqlite/00001_baseline.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, string(baseline)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO audit_events (
		tenant_id, id, timestamp_ns, principal_id, actor_id, method, path, action,
		resource_kind, resource_id, status_code, duration_ms, request_id, trace_id, summary
	) VALUES ('acme', 'legacy-1', 1764928800000000000, 'alice', '', 'PUT', '/api/v1/budgets/b0', 'upsert', 'budget', 'b0', 200, 10, '', '', 'before chain')`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(ctx, DialectSQLite, path)
	if err != nil {
		t.Fatalf("upgrade open: %v", err)
	}
	defer store.Close()

	aud := store.AuditStore()
	chs := aud.(audit.ChainHeadStore)

	headBefore, err := chs.ChainHead(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if headBefore.ChainSeq != 0 || headBefore.HeadHash != "" || headBefore.EventCount != 1 {
		t.Fatalf("unexpected pre-append head with legacy row: %+v", headBefore)
	}

	if err := aud.Append(ctx, audit.Event{
		ID:           "chained-1",
		Timestamp:    time.Unix(1764928900, 0).UTC(),
		TenantID:     "acme",
		PrincipalID:  "alice",
		Method:       http.MethodPut,
		Path:         "/api/v1/budgets/b1",
		Action:       "upsert",
		ResourceKind: "budget",
		ResourceID:   "b1",
		StatusCode:   200,
	}); err != nil {
		t.Fatalf("append after legacy upgrade: %v", err)
	}

	signer, err := receipts.NewEphemeralEd25519Signer("upg-k1")
	if err != nil {
		t.Fatal(err)
	}
	firstPage, err := aud.List(ctx, "acme", audit.Filter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	written, err := audit.WriteSignedExportNDJSON(ctx, aud, "acme", audit.Filter{}, firstPage, &buf, signer)
	if err != nil || written != 2 {
		t.Fatalf("export = (%d, %v), want (2, nil)", written, err)
	}
	rep, err := receipts.VerifyNDJSONAuditStream(bytes.NewReader(buf.Bytes()), signer.PublicKey())
	if err != nil || !rep.Valid || rep.LegacyCount != 1 || rep.ChainedCount != 1 || rep.FirstSeq != 1 || rep.LastSeq != 1 {
		t.Fatalf("mixed legacy+chained verification failed: report=%+v err=%v", rep, err)
	}
}
