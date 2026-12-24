package sqlstore

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
)

var auditBatchTime = time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)

// auditBatch returns n events, every third of them in tenant "other".
func auditBatch(name string, n int) []audit.Event {
	events := make([]audit.Event, n)
	for i := range events {
		events[i] = audit.Event{
			ID: fmt.Sprintf("%s-%03d", name, i), Timestamp: auditBatchTime.Add(time.Duration(i) * time.Millisecond), TenantID: "acme",
			PrincipalID: "alice", Method: "PUT", Path: "/api/v1/budgets/b", Action: "upsert", ResourceKind: "budget", ResourceID: "b", StatusCode: 200,
		}
		if i%3 == 2 {
			events[i].TenantID = "other"
		}
	}
	return events
}

// requireChain exports a tenant's events and verifies them the way an auditor does.
func requireChain(t *testing.T, s *Store, tenant string, want int) []audit.Event {
	t.Helper()
	signer, err := receipts.NewEphemeralEd25519Signer("k")
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.AuditStore().List(t.Context(), tenant, audit.Filter{Limit: audit.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	var export bytes.Buffer
	if _, err := audit.WriteSignedExportNDJSON(t.Context(), s.AuditStore(), tenant, audit.Filter{}, first, &export, signer); err != nil {
		t.Fatal(err)
	}
	report, err := receipts.VerifyNDJSONAuditStream(&export, signer.PublicKey())
	if err != nil || !report.Valid || report.ChainedCount != want {
		t.Fatalf("%s: %d of %d events chained, err=%v, report=%+v", tenant, report.ChainedCount, want, err, report)
	}
	return first.Events
}

func TestAuditAppendAll(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, a, b *Store) {
		batches := func(s *Store) audit.BatchStore { return s.AuditStore().(audit.BatchStore) }

		var wg sync.WaitGroup
		for i, s := range []*Store{a, b, a, b} {
			wg.Go(func() {
				for j := range 5 {
					batch := auditBatch(fmt.Sprintf("batch-%d-%d", i, j), 30)
					err := batches(s).AppendAll(t.Context(), batch)
					for isRetryablePGError(err) { // too many conflicts: the same batch is sent again
						err = batches(s).AppendAll(t.Context(), batch)
					}
					if err != nil {
						t.Error(err)
					}
				}
			})
		}
		wg.Wait()
		requireChain(t, a, "acme", 400)
		requireChain(t, b, "other", 200)

		if err := batches(b).AppendAll(t.Context(), auditBatch("batch-0-0", 30)); err != nil {
			t.Fatalf("a batch that is already stored: %v", err)
		}
		requireChain(t, a, "acme", 400)
	})
}

func TestAuditStoresWhatARequestBringsAlong(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, s, _ *Store) {
		e := auditBatch("odd", 1)[0]
		e.PrincipalID = "a\x00b\xff"
		e.Path = "/" + strings.Repeat("ä", 1<<20)
		if err := s.AuditStore().Append(t.Context(), e); err != nil {
			t.Fatal(err)
		}
		got := requireChain(t, s, "acme", 1)[0]
		if got.PrincipalID != "a\uFFFDb\uFFFD" || len(got.Path) != audit.MaxFieldBytes-1 || !utf8.ValidString(got.Path) {
			t.Errorf("principal %q, path of %d bytes", got.PrincipalID, len(got.Path))
		}
	})
}

func TestPostgresAuditRejectsAWholeBatch(t *testing.T) {
	s := openReplicas(t, DialectPostgres, postgresTestDSN(t), 1)[0]
	batch := auditBatch("bad", 3)
	batch[1].Method = "PO\x00ST"
	if err := s.AuditStore().(audit.BatchStore).AppendAll(t.Context(), batch); !errors.Is(err, audit.ErrRejected) {
		t.Fatalf("err = %v, want ErrRejected", err)
	}
	page, err := s.AuditStore().List(t.Context(), "acme", audit.Filter{})
	if err != nil || len(page.Events) != 0 {
		t.Fatalf("%d events of a rejected batch are stored, %v", len(page.Events), err)
	}
}
