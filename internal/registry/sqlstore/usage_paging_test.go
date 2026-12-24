package sqlstore

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestUsagePagesReturnEveryRecordOnceAndStartAtTheCursor(t *testing.T) {
	onBothDatabases(t, func(t *testing.T, s, _ *Store) {
		const retention = 100 * 365 * 24 * time.Hour
		ledger := s.UsageLedger(retention)
		base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		var want []usageledger.Record
		for i := range 300 {
			// Many records share a start time, also across page borders.
			r := contractUsage(fmt.Sprintf("r-%03d", rand.IntN(1<<20)*1000+i), base.Add(time.Duration(rand.IntN(40))*time.Second))
			if err := ledger.Append(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			want = append(want, r)
		}
		slices.SortFunc(want, func(a, b usageledger.Record) int {
			if usageledger.Less(a, b) {
				return -1
			}
			return 1
		})
		for _, until := range []time.Time{{}, base.Add(20 * time.Second), base.Add(time.Hour)} {
			var ids, wantIDs []string
			for _, r := range want {
				if until.IsZero() || r.StartedAt.Before(until) {
					wantIDs = append(wantIDs, r.ID)
				}
			}
			q := usageledger.Query{Filter: usageledger.Filter{Until: until}, Limit: 7}
			for {
				page, err := ledger.List(t.Context(), "acme", q)
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range page.Records {
					ids = append(ids, r.ID)
				}
				if q.Cursor = page.NextCursor; q.Cursor == "" {
					break
				}
			}
			if !slices.Equal(ids, wantIDs) {
				t.Errorf("until %v: got %d records, want %d", until, len(ids), len(wantIDs))
			}
		}
		// A cursor newer than until must not widen the window.
		pos := usageledger.Position{StartedAt: base.Add(30 * time.Second), ID: "zzz"}
		a := &usageAdapter{s: s, retention: retention}
		where, args := a.buildUsageWhere("acme", usageledger.Filter{Until: base.Add(10 * time.Second)}, &pos)
		var newest int64
		if err := s.db.QueryRow(s.rebind(`SELECT MAX(started_at_ns) FROM usage_ledger_records WHERE `+where), args...).Scan(&newest); err != nil || newest >= base.Add(10*time.Second).UnixNano() {
			t.Errorf("newest %d err %v", newest, err)
		}
		// The index scan starts at the cursor.
		pos = usageledger.Position{StartedAt: base.Add(5 * time.Second), ID: "zzz"}
		where, args = a.buildUsageWhere("acme", usageledger.Filter{Until: base.Add(time.Hour)}, &pos)
		query := `SELECT record_json FROM usage_ledger_records WHERE ` + where + ` ORDER BY started_at_ns DESC, id DESC LIMIT 7`
		var plan strings.Builder
		if s.dialect == DialectPostgres {
			tx, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			for _, off := range []string{"enable_seqscan", "enable_bitmapscan", "enable_sort"} {
				if _, err := tx.Exec(`SET LOCAL ` + off + ` = off`); err != nil {
					t.Fatal(err)
				}
			}
			var raw json.RawMessage
			if err := tx.QueryRow(s.rebind(`EXPLAIN (ANALYZE, FORMAT JSON) `+query), args...).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var out []struct {
				Plan struct {
					Plans []struct {
						Cond    string `json:"Index Cond"`
						Removed int    `json:"Rows Removed by Filter"`
					}
				}
			}
			if err := json.Unmarshal(raw, &out); err != nil || len(out) != 1 || len(out[0].Plan.Plans) != 1 {
				t.Fatal(string(raw), err)
			}
			scan := out[0].Plan.Plans[0]
			t.Logf("cond=%s removed=%d", scan.Cond, scan.Removed)
			if !strings.Contains(scan.Cond, "started_at_ns <= ") || scan.Removed > 60 {
				t.Error("the page scan does not start at the cursor")
			}
			return
		}
		rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(detail + "\n")
		}
		t.Log(plan.String())
		if strings.Contains(plan.String(), "TEMP B-TREE") || strings.Contains(plan.String(), "MULTI-INDEX") {
			t.Error("the page is sorted instead of read in order")
		}
	})
}
