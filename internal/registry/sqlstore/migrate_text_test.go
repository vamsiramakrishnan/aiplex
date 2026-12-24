package sqlstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/audit"
	"github.com/vamsiramakrishnan/aiplex/pkg/receipts"
)

func TestEscapeText(t *testing.T) {
	for _, tc := range []struct{ stored, want string }{
		{"", ""},
		{"plain /a/é/\ufffd", "plain /a/é/\ufffd"},
		{"zz\x00y", `zz\x00y`},
		{"\xff\xfe\x00", `\xff\xfe\x00`},
		{"cut \xe2\x82", `cut \xe2\x82`},
		{"surrogate \xed\xa0\x80", `surrogate \xed\xa0\x80`},
	} {
		if got := escapeText(tc.stored, false); got != tc.want {
			t.Errorf("escapeText(%q) = %q, want %q", tc.stored, got, tc.want)
		}
		// A reader of the copied document finds the same text as in a column.
		var value string
		if err := json.Unmarshal([]byte(`"`+escapeText(tc.stored, true)+`"`), &value); err != nil || value != tc.want {
			t.Errorf("escapeText(%q) in JSON reads as %q, %v, want %q", tc.stored, value, err, tc.want)
		}
	}
}

// SQLite takes any bytes as text. The audit log of an older release has the
// decoded paths of refused requests, and its hashes cover them. The rows are
// inserted here, because an audit store can refuse or change such text.
func TestMigrateStoreTextThatPostgreSQLCannotStore(t *testing.T) {
	from := freshAddress(t, DialectSQLite)
	src, err := Open(t.Context(), from.Dialect, from.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	prev := audit.GenesisHash
	for i, path := range []string{"/api/v1/budgets/a", "/api/v1/budgets/zz\x00y", "/api/v1/budgets/\xff"} {
		e := audit.Event{
			ID: "evt-" + string(rune('a'+i)), TenantID: "acme", Timestamp: time.Date(2026, 12, 20, 12, 0, i, 0, time.UTC),
			Method: "DELETE", Path: path, StatusCode: 403, ChainSeq: uint64(i + 1),
		}
		payload, err := audit.CanonicalPayload(e)
		if err != nil {
			t.Fatal(err)
		}
		e.EntryHash = audit.ComputeEntryHash(prev, e.ChainSeq, payload)
		if _, err := src.db.ExecContext(t.Context(), `INSERT INTO audit_events
			(tenant_id, id, timestamp_ns, principal_id, method, path, action, resource_kind, status_code, duration_ms, chain_seq, prev_hash, entry_hash)
			VALUES (?, ?, ?, '', ?, ?, '', '', ?, 0, ?, ?, ?)`,
			e.TenantID, e.ID, e.Timestamp.UnixNano(), e.Method, e.Path, e.StatusCode, e.ChainSeq, prev, e.EntryHash); err != nil {
			t.Fatal(err)
		}
		prev = e.EntryHash
	}
	if _, err := src.db.ExecContext(t.Context(), `INSERT INTO execution_runs (run_id, tenant_id, agent_id, updated_at_ns, payload_json) VALUES ('run-1', 'acme', 'a', 1, ?)`, "{\"note\":\"caf\xe9\"}"); err != nil {
		t.Fatal(err)
	}
	original, err := src.AuditStore().List(t.Context(), "acme", audit.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if broken := brokenLinks(t, src); slices.Contains(broken, 2) {
		t.Fatalf("broken links in the source: %v", broken)
	}
	want := []UnstorableRow{
		{Table: "audit_events", TenantID: "acme", Key: "2/evt-b", Columns: []string{"path"}},
		{Table: "audit_events", TenantID: "acme", Key: "3/evt-c", Columns: []string{"path"}},
		{Table: "execution_runs", Key: "run-1", Columns: []string{"payload_json"}},
	}

	to := freshAddress(t, DialectPostgres)
	plan, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: to, DryRun: true})
	if err != nil || !errors.Is(plan.Refusal, ErrUnstorableText) || plan.UnstorableRows != 3 || !reflect.DeepEqual(plan.Unstorable, want) {
		t.Fatalf("dry run: refusal %v, %d rows %+v, %v, want %+v", plan.Refusal, plan.UnstorableRows, plan.Unstorable, err, want)
	}
	if plan, err = MigrateStore(t.Context(), MigrateOptions{From: from, To: to, DryRun: true, EscapeText: true}); err != nil || plan.Refusal != nil {
		t.Fatalf("dry run with escaped text: refusal %v, %v", plan.Refusal, err)
	}
	refused, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: to})
	if !errors.Is(err, ErrUnstorableText) || !reflect.DeepEqual(refused.Unstorable, want) || strings.Contains(err.Error(), "zz") {
		t.Fatalf("copy: %+v, %v", refused.Unstorable, err)
	}
	if got := contents(t, to); got != "" {
		t.Fatalf("a refused copy created %s", got)
	}

	report, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: to, EscapeText: true})
	if err != nil || !report.Verified || !reflect.DeepEqual(report.Unstorable, want) {
		t.Fatalf("copy with escaped text: %+v, %v", report, err)
	}
	// The plan of a dry run has both reasons, and its refusal is the one that the
	// copy would stop at.
	if plan, err = MigrateStore(t.Context(), MigrateOptions{From: from, To: to, DryRun: true}); err != nil || !errors.Is(plan.Refusal, ErrTargetNotEmpty) || plan.UnstorableRows != 3 {
		t.Fatalf("dry run into a filled target: refusal %v, %d rows, %v", plan.Refusal, plan.UnstorableRows, err)
	}
	dst, err := Open(t.Context(), to.Dialect, to.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dst.Close() }()
	copied, err := dst.AuditStore().List(t.Context(), "acme", audit.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	original.Events[0].Path, original.Events[1].Path = `/api/v1/budgets/\xff`, `/api/v1/budgets/zz\x00y`
	if !reflect.DeepEqual(copied.Events, original.Events) {
		t.Errorf("copied events:\n%+v\nwant\n%+v", copied.Events, original.Events)
	}
	// Their hashes cover the original bytes. The other one still verifies.
	if broken := brokenLinks(t, dst); !slices.Equal(broken, []uint64{3, 2}) {
		t.Errorf("broken links in the copy: %v", broken)
	}
	var note string
	if err := dst.db.QueryRowContext(t.Context(), `SELECT payload_json::jsonb ->> 'note' FROM execution_runs`).Scan(&note); err != nil || note != `caf\xe9` {
		t.Errorf("copied note = %q, %v, want %q", note, err, `caf\xe9`)
	}

	file := freshAddress(t, DialectSQLite)
	if report, err = MigrateStore(t.Context(), MigrateOptions{From: from, To: file, EscapeText: true}); err != nil || report.UnstorableRows != 0 || contents(t, file) != contents(t, from) {
		t.Fatalf("a copy into SQLite has to keep every byte: %+v, %v", report, err)
	}
}

// brokenLinks verifies an export of the audit log, as aiplex audit verify does.
func brokenLinks(t *testing.T, s *Store) []uint64 {
	t.Helper()
	var export bytes.Buffer
	if _, err := audit.ExportNDJSON(t.Context(), s.AuditStore(), "acme", audit.Filter{}, &export); err != nil {
		t.Fatal(err)
	}
	report, err := receipts.VerifyNDJSONAuditStream(&export, nil)
	if err != nil || report.ChainedCount != 3 {
		t.Fatalf("verification: %+v, %v", report, err)
	}
	var broken []uint64
	for _, link := range report.BrokenLinks {
		broken = append(broken, link.Seq)
	}
	return broken
}

func TestMigrateStoreNamesTheFirstUnstorableRowsAndCountsAll(t *testing.T) {
	from := freshAddress(t, DialectSQLite)
	src, err := Open(t.Context(), from.Dialect, from.dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.db.ExecContext(t.Context(), `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 150)
INSERT INTO execution_events (run_id, seq, received_at_ns, payload_json) SELECT 'run', i, i, '{}' || char(0) FROM n`); err != nil {
		t.Fatal(err)
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
	report, err := MigrateStore(t.Context(), MigrateOptions{From: from, To: freshAddress(t, DialectPostgres), DryRun: true})
	if err != nil || report.UnstorableRows != 150 || len(report.Unstorable) != unstorableListed || report.Unstorable[9].Key != "run/10" {
		t.Fatalf("%d rows, %d named, %v", report.UnstorableRows, len(report.Unstorable), err)
	}
}

// PostgreSQL stores a document with a zero character, but refuses to read a
// field of it. One such delegation must not hide the others.
func TestDelegationListsHoldADelegationWithAZeroCharacter(t *testing.T) {
	for _, d := range []Dialect{DialectSQLite, DialectPostgres} {
		t.Run(string(d), func(t *testing.T) {
			s, err := Open(t.Context(), d, freshAddress(t, d).dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			started := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
			for _, delegation := range []models.Delegation{
				{ID: "del-1", CallerAgentID: "planner", CalleeAgentID: "worker", TraceID: "t1", Status: "failed", Error: "upstream said \x00", StartedAt: started},
				{ID: "del-2", CallerAgentID: "worker", CalleeAgentID: "search", TraceID: "t1", Status: "completed", StartedAt: started},
				{ID: "del-3", CallerAgentID: "other", CalleeAgentID: "search", TraceID: "t2", Status: "completed", StartedAt: started},
			} {
				if err := s.AppendDelegation(t.Context(), &delegation); err != nil {
					t.Fatal(err)
				}
			}
			ofWorker, err := s.ListDelegations(t.Context(), "worker", 0)
			if err != nil {
				t.Fatal("by agent: ", err)
			}
			ofTrace, err := s.ListDelegationTrace(t.Context(), "t1", 0)
			if err != nil {
				t.Fatal("by trace: ", err)
			}
			for name, got := range map[string][]models.Delegation{"by agent": ofWorker, "by trace": ofTrace} {
				if len(got) != 2 || got[0].ID != "del-1" || got[0].Error != "upstream said \x00" || got[1].ID != "del-2" {
					t.Errorf("%s: %+v", name, got)
				}
			}
		})
	}
}
