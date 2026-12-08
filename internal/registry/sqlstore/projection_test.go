package sqlstore

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func assertUsageProjectionFilters(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	ledger := s.UsageLedger(time.Hour)
	memory := usageledger.NewMemoryStore()
	for i := 0; i < 8; i++ {
		r := contractUsage(fmt.Sprintf("projection-%02d", i), time.Now().UTC().Add(-time.Minute))
		r.ResourceID, r.Operation, r.ResourceDigest, r.SkillName, r.ParentRequestID = "surface", "responses", "digest", "skill", "parent"
		r.BudgetIDs = []string{"budget", "budget"}
		r.Tags = map[string]string{"workflow": "one", "phase": "first"}
		r.ActorID = "agent"
		if i%2 == 0 {
			r.Batch = true
			r.PolicyID = "pol-a"
			r.Hooks = &usageledger.HookSummary{Decision: usageledger.HookAllow}
		}
		if i%3 == 0 {
			r.UsageBound = usageledger.UsageLowerBound
			r.ResourceID = "other"
			r.PolicyRule = "rule-b"
		}
		if i%5 == 0 {
			r.PrincipalID = "other"
			r.ActorID = "other-agent"
			r.Tags = map[string]string{"workflow": "two"}
			r.BudgetIDs = nil
		}
		if i == 7 {
			r.TenantID = "foreign"
		}
		if err := ledger.Append(ctx, r); err != nil {
			t.Fatal(err)
		}
		if err := memory.Append(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	yes, no := true, false
	for _, filter := range []usageledger.Filter{
		{}, {ResourceID: "surface"}, {Operation: "responses"}, {ResourceDigest: "digest"}, {SkillName: "skill"}, {ParentRequestID: "parent"},
		{PolicyID: "pol-a"}, {PolicyRule: "rule-b"}, {PolicyID: "pol-a", PolicyRule: "rule-b"},
		{UsageBound: usageledger.UsageLowerBound}, {UsageBound: usageledger.UsageBoundNone}, {Batch: &yes}, {Batch: &no},
		{HookDecision: usageledger.HookAllow}, {HookDecision: usageledger.HookDecisionNone}, {BudgetID: "budget"},
		{Tags: map[string]string{"workflow": "one"}}, {Tags: map[string]string{"phase": "first"}},
		{Visibility: []string{"alice"}}, {Visibility: []string{"agent"}}, {Visibility: []string{"alice", "other-agent"}},
		{ResourceID: "surface", Operation: "responses", Visibility: []string{"alice"}, BudgetID: "budget", Tags: map[string]string{"workflow": "one", "phase": "first"}},
		{ResourceID: "missing"}, {PolicyID: "missing"}, {Visibility: []string{"denied"}},
	} {
		want, err := memory.List(ctx, "acme", usageledger.Query{Filter: filter, Limit: 1000})
		if err != nil {
			t.Fatal(err)
		}
		var gotIDs, wantIDs []string
		for _, r := range want.Records {
			wantIDs = append(wantIDs, r.ID)
		}
		q := usageledger.Query{Filter: filter, Limit: 1}
		for i := 0; ; i++ {
			if i > 10 {
				t.Fatal("query did not terminate")
			}
			page, err := ledger.List(ctx, "acme", q)
			if err != nil {
				t.Fatalf("filter %+v: %v", filter, err)
			}
			if page.Scanned > 2 {
				t.Fatalf("decoded nonmatching rows: %+v", page)
			}
			for _, r := range page.Records {
				gotIDs = append(gotIDs, r.ID)
			}
			if page.NextCursor == "" {
				break
			}
			q.Cursor = page.NextCursor
		}
		if !reflect.DeepEqual(gotIDs, wantIDs) {
			t.Fatalf("filter=%+v got=%v want=%v", filter, gotIDs, wantIDs)
		}
	}
	// Replacing canonical JSON (cost backfill's write shape) refreshes all
	// projections; memberships removed from the JSON cannot remain queryable.
	r, err := ledger.Get(ctx, "acme", "projection-01")
	if err != nil {
		t.Fatal(err)
	}
	r.ResourceID = "updated"
	r.Tags = nil
	r.BudgetIDs = nil
	raw, _ := json.Marshal(r)
	if _, err = s.db.ExecContext(ctx, s.rebind(`UPDATE usage_ledger_records SET record_json=? WHERE tenant_id=? AND id=?`), string(raw), r.TenantID, r.ID); err != nil {
		t.Fatal(err)
	}
	page, err := ledger.List(ctx, "acme", usageledger.Query{Filter: usageledger.Filter{ResourceID: "updated"}})
	if err != nil || len(page.Records) != 1 {
		t.Fatalf("updated projection: %+v %v", page, err)
	}
	page, err = ledger.List(ctx, "acme", usageledger.Query{Filter: usageledger.Filter{ResourceID: "updated", BudgetID: "budget"}})
	if err != nil || len(page.Records) != 0 {
		t.Fatalf("stale membership: %+v %v", page, err)
	}
}

func TestSQLiteUsageProjectionFilterEquivalence(t *testing.T) {
	assertUsageProjectionFilters(t, contractStore(t))
}

func BenchmarkUsageSparseResourceQuery(b *testing.B) {
	s, err := Open(context.Background(), DialectSQLite, ":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		b.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO usage_ledger_records (tenant_id,id,started_at_ns,expires_at_ns,principal_id,record_json) VALUES (?,?,?,?,?,?)`)
	if err != nil {
		b.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Minute)
	for i := 0; i < 10000; i++ {
		r := contractUsage(fmt.Sprintf("row-%05d", i), at)
		r.ResourceID = "ordinary"
		if i < 20 {
			r.ResourceID = "needle"
		}
		raw, _ := json.Marshal(r)
		if _, err = stmt.Exec(r.TenantID, r.ID, at.UnixNano(), at.Add(time.Hour).UnixNano(), r.PrincipalID, string(raw)); err != nil {
			b.Fatal(err)
		}
	}
	stmt.Close()
	if err = tx.Commit(); err != nil {
		b.Fatal(err)
	}
	filter := usageledger.Filter{ResourceID: "needle", Operation: "chat.completions", Visibility: []string{"alice"}}
	b.Run("legacy_postfilter", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			rows, err := s.db.Query(`SELECT record_json FROM usage_ledger_records WHERE tenant_id=? ORDER BY started_at_ns DESC,id DESC LIMIT 10000`, "acme")
			if err != nil {
				b.Fatal(err)
			}
			decoded, matches := 0, 0
			for rows.Next() {
				var raw string
				var r usageledger.Record
				if err = rows.Scan(&raw); err != nil {
					b.Fatal(err)
				}
				if err = json.Unmarshal([]byte(raw), &r); err != nil {
					b.Fatal(err)
				}
				decoded++
				if filter.Matches(r) {
					matches++
				}
			}
			if err = rows.Err(); err != nil {
				b.Fatal(err)
			}
			rows.Close()
			if matches != 20 {
				b.Fatal(matches)
			}
			b.ReportMetric(float64(decoded), "decoded/op")
		}
	})
	b.Run("indexed_projection", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			page, err := s.UsageLedger(time.Hour).List(ctx, "acme", usageledger.Query{Filter: filter, Limit: 100})
			if err != nil || len(page.Records) != 20 {
				b.Fatalf("%+v %v", page, err)
			}
			b.ReportMetric(float64(page.Scanned), "decoded/op")
		}
	})
}
