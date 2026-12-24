package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

// bulkRuns is a budget "seat" whose clock the test sets.
type bulkRuns struct {
	*budgetAPIFixture
	mem   *resources.MemoryStore
	clock atomic.Int64
}

func newBulkRuns(t *testing.T) *bulkRuns {
	t.Helper()
	b, _ := budgetAdjustmentFixture(t)
	createSeatCostBudget(t, b, "seat")
	f := &bulkRuns{budgetAPIFixture: b, mem: b.h.Store.(*resources.MemoryStore)}
	f.clock.Store(apQuotaNow.UnixNano())
	b.h.clock = func() time.Time { return time.Unix(0, f.clock.Load()) }
	return f
}

func (f *bulkRuns) pass(d time.Duration) { f.clock.Add(int64(d)) }

func (f *bulkRuns) send(req BulkAdjustmentRequest) (BulkAdjustmentResponse, *httptest.ResponseRecorder) {
	f.t.Helper()
	req.Unit = "cost"
	raw, err := json.Marshal(req)
	if err != nil {
		f.t.Fatal(err)
	}
	w := f.call(http.MethodPost, "/api/v1/budgets/seat/adjustments:bulk", string(raw))
	var resp BulkAdjustmentResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		f.t.Fatal(err)
	}
	return resp, w
}

// interrupt sends a request whose server stops after so many rows.
func (f *bulkRuns) interrupt(req BulkAdjustmentRequest, rows int) {
	f.t.Helper()
	f.h.Store = &stoppingWriter{MemoryStore: f.mem, rows: rows}
	_, w := f.send(req)
	f.h.Store = f.mem
	if w.Code == http.StatusOK {
		f.t.Fatal("the run was not interrupted")
	}
}

// interrupt220 leaves behind what a 2.2.0 server left that stopped after so many
// rows. It fingerprinted the rows as they were sent and took the default entry
// IDs from that. The records are the same.
func (f *bulkRuns) interrupt220(req BulkAdjustmentRequest, rows int) {
	f.t.Helper()
	req.Unit = "cost"
	hash, err := bulkRequestHash("seat", req, "USD", sentBulkItem)
	if err != nil {
		f.t.Fatal(err)
	}
	run := budgets.BulkAdjustmentRun{BudgetID: "seat", IdempotencyKey: req.IdempotencyKey, RequestSHA256: hash, CreatedAt: f.h.now(), Total: len(req.Items), Pending: true}
	if _, _, err := budgets.SaveBulkAdjustmentRun(f.t.Context(), f.mem, "tenant", run); err != nil {
		f.t.Fatal(err)
	}
	req.IdempotencyKey, req.Items = "rows-220", slices.Clone(req.Items)
	for i := range req.Items {
		req.Items[i].EntryID = fmt.Sprintf("bulk-%s-%d", hash[:12], i)
	}
	f.interrupt(req, rows)
}

// adjustment returns what is stored for a principal, or revision 0.
func (f *bulkRuns) adjustment(principal string) (budgets.Adjustment, uint64) {
	f.t.Helper()
	id := budgets.AdjustmentResourceID(budgets.AdjustmentTargetBudget, "seat", "principal:"+principal)
	rec, err := f.mem.Get(f.t.Context(), "tenant", budgets.KindAdjustment, id)
	if err != nil {
		return budgets.Adjustment{}, 0
	}
	adj, err := budgets.DecodeAdjustment(id, rec.Spec)
	if err != nil {
		f.t.Fatal(err)
	}
	return adj, rec.Revision
}

// stoppingWriter stores so many rows and nothing more.
type stoppingWriter struct {
	*resources.MemoryStore
	rows int
}

func (s *stoppingWriter) ApplyBatch(ctx context.Context, tenant, kind string, ops []resources.BatchOp) ([]resources.Record, error) {
	const perRow = 2 // the adjustment and its marker
	n := min(s.rows, len(ops)/perRow)
	s.rows -= n
	saved, err := s.MemoryStore.ApplyBatch(ctx, tenant, kind, ops[:n*perRow])
	if err == nil && len(saved) < len(ops) {
		return nil, context.DeadlineExceeded
	}
	return saved, err
}

func (s *stoppingWriter) PutBatch(ctx context.Context, items []resources.BatchPutItem) ([]resources.BatchPutResult, error) {
	n := min(s.rows, len(items))
	s.rows -= n
	saved, err := s.MemoryStore.PutBatch(ctx, items[:n])
	if err == nil && n < len(items) {
		return nil, context.DeadlineExceeded
	}
	return saved, err
}

func bulkRowsFor(n int, amount string) []BulkAdjustmentItem {
	items := make([]BulkAdjustmentItem, n)
	for i := range items {
		items[i] = BulkAdjustmentItem{PrincipalID: fmt.Sprintf("p%d", i), Amount: amount}
	}
	return items
}

// After a crash the operator repeats the request, and nothing else. It is
// refused as long as the first writer can be alive, and finishes the run then.
func TestInterruptedBulkRunIsFinishedByTheSameRequest(t *testing.T) {
	for _, by220 := range []bool{false, true} {
		t.Run(fmt.Sprintf("interrupted under 2.2.0 %v", by220), func(t *testing.T) {
			f := newBulkRuns(t)
			req := BulkAdjustmentRequest{IdempotencyKey: "k", Mode: "top_up", ExpiresInSeconds: new(int64(3600)), Reason: "burst", Items: bulkRowsFor(300, "1.00")}
			if by220 {
				f.interrupt220(req, 125)
			} else {
				f.interrupt(req, 125)
			}

			for _, wait := range []struct {
				pass  time.Duration
				after string
			}{{0, "360"}, {5 * time.Minute, "60"}, {time.Minute - time.Second, "1"}} {
				f.pass(wait.pass)
				if _, w := f.send(req); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "BULK_ADJUSTMENT_PENDING") || w.Header().Get("Retry-After") != wait.after {
					t.Fatalf("Retry-After %q, want %q: %d %s", w.Header().Get("Retry-After"), wait.after, w.Code, w.Body)
				}
			}
			dry := req
			dry.DryRun = true
			if plan, w := f.send(dry); plan.Applied != 125 || plan.Valid != 175 || plan.Failed != 0 || plan.Results[0].Status != "applied" || plan.Results[299].Status != "valid" {
				t.Fatalf("dry run: %d %.300s", w.Code, w.Body)
			}

			f.pass(time.Second)
			for _, other := range []BulkAdjustmentRequest{dry, req} {
				other.Reason = "another reason"
				if _, w := f.send(other); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "IDEMPOTENCY_CONFLICT") {
					t.Fatalf("another request, dry run %v: %d %s", other.DryRun, w.Code, w.Body)
				}
			}
			done, w := f.send(req)
			if done.Applied != 300 || done.Failed != 0 || done.Replayed {
				t.Fatalf("%d %.300s", w.Code, w.Body)
			}
			for i := range 300 {
				adj, rev := f.adjustment(fmt.Sprintf("p%d", i))
				if rev != 1 || len(adj.Entries) != 1 {
					t.Fatalf("row %d is at revision %d with %d entries", i, rev, len(adj.Entries))
				}
			}
			// The rest has the terms of the request, and a lifetime of its own.
			first, _ := f.adjustment("p0")
			last, _ := f.adjustment("p299")
			if last.Entries[0].Reason != "burst" || !last.Entries[0].ExpiresAt.Equal(first.Entries[0].ExpiresAt.Add(bulkRunLifetime)) {
				t.Fatalf("%+v", last.Entries[0])
			}
			// From now on both answer with the result.
			for _, again := range []BulkAdjustmentRequest{req, dry} {
				if resp, w := f.send(again); !resp.Replayed || resp.Applied != 300 || resp.Failed != 0 || resp.DryRun != again.DryRun {
					t.Fatalf("%d %.300s", w.Code, w.Body)
				}
			}
		})
	}
}

// slowReader needs its time to list the adjustments. It notes how long the run
// can still write when it claims its key.
type slowReader struct {
	*resources.MemoryStore
	pass func()
	left time.Duration
}

func (s *slowReader) ListPage(ctx context.Context, tenant, kind string, q resources.Query) (resources.Page, error) {
	if kind == budgets.KindAdjustment {
		s.pass()
	}
	return s.MemoryStore.ListPage(ctx, tenant, kind, q)
}

func (s *slowReader) Put(ctx context.Context, r resources.Record, expected uint64) (resources.Record, error) {
	if deadline, ok := ctx.Deadline(); ok && s.left == 0 {
		s.left = time.Until(deadline)
	}
	return s.MemoryStore.Put(ctx, r, expected)
}

// Another request can take a run over some time after its created_at. The writer
// has to stop before that, however long it needed until it claimed the key.
func TestBulkRunCountsItsTimeFromTheStart(t *testing.T) {
	const reading = 4 * time.Minute
	f := newBulkRuns(t)
	store := &slowReader{MemoryStore: f.mem, pass: func() { f.pass(reading) }}
	f.h.Store = store
	if resp, w := f.send(BulkAdjustmentRequest{IdempotencyKey: "k", Mode: "top_up", Items: bulkRowsFor(1, "1")}); resp.Applied != 1 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if store.left <= 0 || store.left > bulkApplyTimeout-reading {
		t.Fatalf("the run can write for another %s", store.left)
	}
}

// takeoverHook calls takenOver once a second writer has claimed the run.
type takeoverHook struct {
	*resources.MemoryStore
	takenOver func()
}

func (s *takeoverHook) Put(ctx context.Context, r resources.Record, expected uint64) (resources.Record, error) {
	saved, err := s.MemoryStore.Put(ctx, r, expected)
	if r.Kind == budgets.KindBulkAdjustmentRun && expected == 1 && err == nil {
		s.takenOver()
	}
	return saved, err
}

// heldWriter stops the first writer before its second batch until resume.
type heldWriter struct {
	takeoverHook
	batches atomic.Int32
	held    chan struct{}
	resume  chan struct{}
}

func (s *heldWriter) hold() {
	if s.batches.Add(1) == 2 {
		close(s.held)
		<-s.resume
	}
}

func (s *heldWriter) ApplyBatch(ctx context.Context, tenant, kind string, ops []resources.BatchOp) ([]resources.Record, error) {
	s.hold()
	return s.MemoryStore.ApplyBatch(ctx, tenant, kind, ops)
}

func (s *heldWriter) PutBatch(ctx context.Context, items []resources.BatchPutItem) ([]resources.BatchPutResult, error) {
	s.hold()
	return s.MemoryStore.PutBatch(ctx, items)
}

// The first writer can be slow instead of dead. Whenever it goes on, each row is
// written once, and its caller hears from the run that took over.
func TestBulkRunWithTwoWritersAppliesEachRowOnce(t *testing.T) {
	const rows = 2000
	for _, mode := range []string{budgets.AdjustmentModeTopUp, budgets.AdjustmentModeOverrideLimit} {
		for _, goesOn := range []string{"before the second writes", "while the second writes", "after the second"} {
			t.Run(mode+" "+goesOn, func(t *testing.T) {
				f := newBulkRuns(t)
				store := &heldWriter{held: make(chan struct{}), resume: make(chan struct{})}
				resume := sync.OnceFunc(func() { close(store.resume) })
				defer resume()
				f.h.Store = store
				req := BulkAdjustmentRequest{IdempotencyKey: "k", Mode: mode, Items: bulkRowsFor(rows, "1")}
				var first *httptest.ResponseRecorder
				answered := make(chan struct{})
				store.takeoverHook = takeoverHook{f.mem, func() {
					if goesOn != "after the second" {
						resume()
					}
					if goesOn == "before the second writes" {
						<-answered
					}
				}}
				go func() {
					defer close(answered)
					_, first = f.send(req)
				}()
				<-store.held
				f.pass(bulkRunLifetime)
				if second, w := f.send(req); second.Applied != rows || second.Failed != 0 || second.Replayed {
					t.Fatalf("second writer: %d %.300s", w.Code, w.Body)
				}
				resume()
				<-answered
				replayed := first.Code == http.StatusOK && strings.Contains(first.Body.String(), `"replayed":true`) && strings.Contains(first.Body.String(), `"applied":2000`)
				pending := first.Code == http.StatusConflict && strings.Contains(first.Body.String(), "BULK_ADJUSTMENT_PENDING") && first.Header().Get("Retry-After") == "360"
				if replayed == pending || goesOn == "after the second" && !replayed || goesOn == "before the second writes" && !pending {
					t.Fatalf("first writer: %d %.300s", first.Code, first.Body)
				}
				for i := range rows {
					if adj, rev := f.adjustment(fmt.Sprintf("p%d", i)); rev != 1 || len(adj.Entries) != 1 {
						t.Fatalf("row %d is at revision %d with %d entries", i, rev, len(adj.Entries))
					}
				}
				if again, w := f.send(req); !again.Replayed || again.Applied != rows {
					t.Fatalf("%d %.300s", w.Code, w.Body)
				}
			})
		}
	}
}

// A scope can change between reading and writing. The next row for it goes on
// top of the change.
func TestFinishedBulkRunAfterALateChange(t *testing.T) {
	for _, tc := range []struct {
		name    string
		before  func(*bulkRuns)
		change  func(*bulkRuns)
		applied int
		want    []string
	}{
		{"the first writer stored the row", func(*bulkRuns) {}, func(f *bulkRuns) { f.topUp("alice", "e-1", "10") }, 2, []string{"e-1", "e-2"}},
		{"the scope was removed", func(f *bulkRuns) { f.topUp("alice", "e-0", "1") }, func(f *bulkRuns) { f.remove("alice") }, 1, []string{"e-2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBulkRuns(t)
			tc.before(f)
			req := BulkAdjustmentRequest{IdempotencyKey: "k", Mode: "top_up", ExpiresInSeconds: new(int64(3600)), Items: []BulkAdjustmentItem{
				{PrincipalID: "alice", EntryID: "e-1", Amount: "10"}, {PrincipalID: "alice", EntryID: "e-2", Amount: "5"},
			}}
			f.interrupt(req, 0)
			f.pass(bulkRunLifetime)
			f.h.Store = &takeoverHook{f.mem, func() { tc.change(f) }}
			if done, w := f.send(req); done.Applied != tc.applied || done.Failed != 2-tc.applied {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			adj, _ := f.adjustment("alice")
			var ids []string
			for _, e := range adj.Entries {
				ids = append(ids, e.ID)
			}
			if !slices.Equal(ids, tc.want) {
				t.Fatalf("alice has %v, want %v", ids, tc.want)
			}
		})
	}
}

// setLimit adds or changes an override and saves the whole adjustment, as the
// Console does. A changed entry is sent with the created_at that it had.
func (f *bulkRuns) setLimit(principal, entryID, amount string) {
	f.t.Helper()
	adj, _ := f.adjustment(principal)
	i := slices.IndexFunc(adj.Entries, func(e budgets.AdjustmentEntry) bool { return e.ID == entryID })
	if i < 0 {
		i = len(adj.Entries)
		adj.Entries = append(adj.Entries, budgets.AdjustmentEntry{ID: entryID, Mode: budgets.AdjustmentModeOverrideLimit, Unit: "cost", Currency: "USD"})
	}
	adj.Entries[i].Amount = amount
	f.save(principal, adj.Entries)
}

func (f *bulkRuns) save(principal string, entries []budgets.AdjustmentEntry) {
	f.t.Helper()
	body, err := json.Marshal(budgets.Adjustment{ScopeKey: principal, Entries: entries})
	if err != nil {
		f.t.Fatal(err)
	}
	_, rev := f.adjustment(principal)
	r := httptest.NewRequest(http.MethodPut, "/api/v1/budgets/seat/adjustments", bytes.NewReader(body))
	r.Header.Set("If-Match", fmt.Sprint(rev))
	w := httptest.NewRecorder()
	f.api.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		f.t.Fatalf("save the adjustment: %d %s", w.Code, w.Body)
	}
}

// dropTimes leaves the overrides of a principal as 2.2.0 stored them when the
// client sent no created_at.
func (f *bulkRuns) dropTimes(principal string) {
	f.t.Helper()
	adj, rev := f.adjustment(principal)
	for i := range adj.Entries {
		adj.Entries[i].CreatedAt = time.Time{}
	}
	raw, err := json.Marshal(adj)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.mem.Put(f.t.Context(), resources.Record{TenantID: "tenant", Kind: budgets.KindAdjustment, ID: adj.ID, Spec: raw}, rev); err != nil {
		f.t.Fatal(err)
	}
}

func (f *bulkRuns) topUp(principal, entryID, amount string) {
	f.t.Helper()
	body := fmt.Sprintf(`{"scope_key":%q,"entry_id":%q,"amount":%q,"expires_in_seconds":3600}`, principal, entryID, amount)
	if w := f.call(http.MethodPost, "/api/v1/budgets/seat/top-ups", body); w.Code != http.StatusOK {
		f.t.Fatalf("top up: %d %s", w.Code, w.Body)
	}
}

func (f *bulkRuns) remove(principal string) {
	f.t.Helper()
	adj, rev := f.adjustment(principal)
	if err := f.mem.Delete(f.t.Context(), "tenant", budgets.KindAdjustment, adj.ID, rev); err != nil {
		f.t.Fatal(err)
	}
}

// mustAgree fails if a dry run promised something else than the run did.
func mustAgree(t *testing.T, plan, done BulkAdjustmentResponse) {
	t.Helper()
	for i, row := range done.Results {
		want := map[string]string{"valid": "applied", "applied": "applied", "invalid": "failed"}[plan.Results[i].Status]
		if row.Status != want || row.Error != plan.Results[i].Error {
			t.Errorf("row %d: the dry run said %s %q, the run %s %q", i, plan.Results[i].Status, plan.Results[i].Error, row.Status, row.Error)
		}
	}
}

// What is stored for a scope when the run is finished decides about its row.
func TestFinishedBulkRunRespectsWhatIsStored(t *testing.T) {
	const topUp, limit = budgets.AdjustmentModeTopUp, budgets.AdjustmentModeOverrideLimit
	otherRun := func(key, amount, entryID string) func(*bulkRuns) {
		return func(f *bulkRuns) {
			f.t.Helper()
			resp, w := f.send(BulkAdjustmentRequest{IdempotencyKey: key, Mode: limit, Items: []BulkAdjustmentItem{{PrincipalID: "alice", Amount: amount, EntryID: entryID}}})
			if resp.Applied != 1 {
				f.t.Fatalf("%d %s", w.Code, w.Body)
			}
		}
	}
	for _, tc := range []struct {
		name          string
		mode, entryID string
		before        func(*bulkRuns) // the run began
		applied       int             // rows for alice that the first writer stored
		since         func(*bulkRuns)
		refused       string
		want          []string // alice's amounts afterwards
	}{
		{name: "limit in place", mode: limit, applied: 1, want: []string{"10"}},
		{name: "limit missing", mode: limit, want: []string{"10"}},
		{name: "limit of an older run", mode: limit, before: otherRun("older", "5", ""), want: []string{"10"}},
		{name: "limit of a newer run", mode: limit, since: otherRun("newer", "99", "newer"), refused: `override "newer" is newer than this run`, want: []string{"99"}},
		{name: "limit in place, then a newer run", mode: limit, applied: 1, since: otherRun("newer", "99", "newer"), refused: `override "newer" is newer than this run`, want: []string{"99"}},
		{name: "limit set by hand", mode: limit, before: func(f *bulkRuns) { f.setLimit("alice", "hand", "5") }, want: []string{"10"}},
		{name: "limit set by hand since", mode: limit, since: func(f *bulkRuns) { f.setLimit("alice", "hand", "99") }, refused: `override "hand" is newer than this run`, want: []string{"99"}},
		{name: "limit of an older run, changed by hand since", mode: limit, before: otherRun("older", "5", "older"), since: func(f *bulkRuns) { f.setLimit("alice", "older", "99") }, refused: `override "older" is newer than this run`, want: []string{"99"}},
		{name: "limit without a creation time", mode: limit, before: func(f *bulkRuns) {
			f.setLimit("alice", "hand", "5")
			f.dropTimes("alice")
		}, refused: `override "hand" has no creation time`, want: []string{"5"}},
		{name: "limit in place, then changed by hand", mode: limit, applied: 1, since: func(f *bulkRuns) {
			adj, _ := f.adjustment("alice")
			f.setLimit("alice", adj.Entries[0].ID, "99")
		}, want: []string{"99"}},
		{name: "limit with an entry_id in place", mode: limit, entryID: "base", applied: 1, want: []string{"10"}},
		{name: "limit with an entry_id in place, then changed by hand", mode: limit, entryID: "base", applied: 1, since: func(f *bulkRuns) { f.setLimit("alice", "base", "99") }, refused: `override "base" is newer than this run`, want: []string{"99"}},
		{name: "limit with the entry_id of an older one", mode: limit, entryID: "base", before: otherRun("older", "5", "base"), want: []string{"10"}},
		{name: "limit with the entry_id of a newer one", mode: limit, entryID: "base", since: otherRun("newer", "99", "base"), refused: `override "base" is newer than this run`, want: []string{"99"}},
		{name: "grant in place", mode: topUp, applied: 1, want: []string{"10"}},
		{name: "grant removed since", mode: topUp, applied: 1, since: func(f *bulkRuns) { f.remove("alice") }},
		{name: "grant of another request with the entry_id, removed since", mode: topUp, entryID: "e-1", since: func(f *bulkRuns) {
			f.topUp("alice", "e-1", "10")
			f.remove("alice")
		}, refused: "entry_id already granted"},
		{name: "grant next to a newer one", mode: topUp, since: func(f *bulkRuns) { f.topUp("alice", "e-9", "3") }, want: []string{"3", "10"}},
		{name: "entry_id granted on the same terms", mode: topUp, entryID: "e-1", since: func(f *bulkRuns) { f.topUp("alice", "e-1", "10.0") }, want: []string{"10.0"}},
		{name: "entry_id granted on other terms", mode: topUp, entryID: "e-1", since: func(f *bulkRuns) { f.topUp("alice", "e-1", "7") }, refused: `entry_id "e-1" already belongs to a top-up`, want: []string{"7"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBulkRuns(t)
			req := BulkAdjustmentRequest{IdempotencyKey: "k", Mode: tc.mode, Items: []BulkAdjustmentItem{{PrincipalID: "alice", Amount: "10", EntryID: tc.entryID}, {PrincipalID: "bob", Amount: "10"}}}
			if tc.mode == topUp {
				req.ExpiresInSeconds = new(int64(3600))
			}
			if tc.before != nil {
				tc.before(f)
				f.pass(time.Minute)
			}
			f.interrupt(req, tc.applied)
			if tc.since != nil {
				f.pass(time.Minute)
				tc.since(f)
			}
			_, before := f.adjustment("alice")

			f.pass(bulkRunLifetime)
			dry := req
			dry.DryRun = true
			plan, _ := f.send(dry)
			done, w := f.send(req)
			if len(done.Results) != 2 || done.Results[1].Status != "applied" {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			mustAgree(t, plan, done)
			alice := done.Results[0]
			if tc.refused == "" && alice.Status != "applied" || tc.refused != "" && (alice.Status != "failed" || !strings.Contains(alice.Error, tc.refused)) {
				t.Errorf("alice: %s %q", alice.Status, alice.Error)
			}
			adj, after := f.adjustment("alice")
			var amounts []string
			for _, e := range adj.Entries {
				amounts = append(amounts, e.Amount)
			}
			if !slices.Equal(amounts, tc.want) {
				t.Errorf("alice has %v, want %v", amounts, tc.want)
			}
			if written := after != before; written != (alice.Revision != 0) {
				t.Errorf("revision went from %d to %d, reported %d", before, after, alice.Revision)
			}
		})
	}
}

// A row applied by the first writer has moved its scope past the revision that
// the request expects.
func TestFinishedBulkRunWithExpectedRevisions(t *testing.T) {
	f := newBulkRuns(t)
	for _, p := range []string{"p0", "p1", "p2"} {
		f.topUp(p, "e-1", "1")
	}
	req := BulkAdjustmentRequest{IdempotencyKey: "k", Mode: "top_up", ExpiresInSeconds: new(int64(3600)), Items: bulkRowsFor(3, "10")}
	for i := range req.Items {
		req.Items[i].ExpectedRev = 1
	}
	f.interrupt(req, 1)
	f.topUp("p2", "e-2", "1")
	f.pass(bulkRunLifetime)
	done, w := f.send(req)
	if done.Applied != 2 || done.Failed != 1 || done.Results[2].Error != resources.ErrConflict.Error() {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for i, want := range []uint64{2, 2, 2} {
		if adj, rev := f.adjustment(fmt.Sprintf("p%d", i)); rev != want || len(adj.Entries) != 2 {
			t.Errorf("p%d is at revision %d with %d entries", i, rev, len(adj.Entries))
		}
	}
}

// The request that finishes a run can be cut off as well. The next one waits for
// the last writer, and still tells what the run wrote from what is newer.
func TestBulkRunInterruptedTwice(t *testing.T) {
	f := newBulkRuns(t)
	people := []string{"alice", "bob", "carol", "dave"}
	req := BulkAdjustmentRequest{IdempotencyKey: "k", Mode: budgets.AdjustmentModeOverrideLimit}
	for _, p := range people {
		f.setLimit(p, "base", "5")
		req.Items = append(req.Items, BulkAdjustmentItem{PrincipalID: p, EntryID: "base", Amount: "10", ExpectedRev: 1})
	}
	// 2.2.0 cannot read a run with claimed_at. So a run has it only from the
	// takeover to the result.
	mustHoldClaimedAt := func(want bool) {
		t.Helper()
		rec, err := f.mem.Get(t.Context(), "tenant", budgets.KindBulkAdjustmentRun, budgets.BulkAdjustmentRunResourceID("seat", "k"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rec.Spec), "claimed_at") != want {
			t.Errorf("the run is stored as %s", rec.Spec)
		}
	}

	f.pass(time.Minute)
	began := f.h.now()
	f.interrupt(req, 1) // stores the row for alice
	mustHoldClaimedAt(false)
	f.pass(time.Minute)
	f.setLimit("carol", "base", "99")
	f.pass(bulkRunLifetime)
	f.interrupt(req, 1) // stores the row for bob
	mustHoldClaimedAt(true)
	if _, w := f.send(req); w.Code != http.StatusConflict || w.Header().Get("Retry-After") != "360" {
		t.Fatalf("Retry-After %q: %d %s", w.Header().Get("Retry-After"), w.Code, w.Body)
	}

	f.pass(bulkRunLifetime)
	dry := req
	dry.DryRun = true
	plan, _ := f.send(dry)
	done, w := f.send(req)
	mustAgree(t, plan, done)
	if done.Applied != 3 || !strings.Contains(done.Results[2].Error, `override "base" is newer than this run`) || !done.CreatedAt.Equal(began) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	mustHoldClaimedAt(false)
	for i, want := range []string{"10", "10", "99", "10"} {
		if adj, rev := f.adjustment(people[i]); rev != 2 || adj.Entries[0].Amount != want {
			t.Errorf("%s has %s at revision %d, want %s", people[i], adj.Entries[0].Amount, rev, want)
		}
	}
}

// A bulk run that is finished late goes by the time since when an override holds.
// So the API sets that time, whatever the client sends.
func TestOverrideHoldsSinceItsTermsChanged(t *testing.T) {
	f := newBulkRuns(t)
	save := func(amount string, sent time.Time) time.Time {
		t.Helper()
		f.save("alice", []budgets.AdjustmentEntry{{ID: "base", Mode: budgets.AdjustmentModeOverrideLimit, Unit: "cost", Currency: "USD", Amount: amount, CreatedAt: sent}})
		adj, _ := f.adjustment("alice")
		return adj.Entries[0].CreatedAt
	}
	began := f.h.now()
	if got := save("5", began.Add(-time.Hour)); !got.Equal(began) {
		t.Errorf("a new override holds since %s, want %s", got, began)
	}
	f.pass(time.Hour)
	if got := save("5.00", time.Time{}); !got.Equal(began) {
		t.Errorf("an override with the same terms holds since %s, want %s", got, began)
	}
	f.pass(time.Hour)
	if got := save("6", began); !got.Equal(f.h.now()) {
		t.Errorf("a changed override holds since %s, want %s", got, f.h.now())
	}
}

func TestInterruptedBulkRunEndsWithItsExpiry(t *testing.T) {
	f := newBulkRuns(t)
	expiry := f.h.now().Add(bulkApplyTimeout)
	req := BulkAdjustmentRequest{IdempotencyKey: "k", Mode: "top_up", ExpiresAt: &expiry, Items: bulkRowsFor(2, "10")}
	f.interrupt(req, 1)
	f.pass(bulkRunLifetime)
	if _, w := f.send(req); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "expires_at must be in the future") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if _, rev := f.adjustment("p1"); rev != 0 {
		t.Fatal("granted after the expiry")
	}
}

// Two rows for one scope are a slip in the file, unless each is an approval of
// its own. The request that finishes a run says the same as the first one.
func TestBulkRowsForOneScope(t *testing.T) {
	const slip = "row 0 is for the same scope"
	for _, tc := range []struct {
		name, mode string
		rows       []BulkAdjustmentItem
		errors     []string
		want       []string
	}{
		{"top-ups", "top_up", []BulkAdjustmentItem{{PrincipalID: "alice"}, {PrincipalID: "alice"}}, []string{"", slip}, []string{"1"}},
		{"two spellings", "top_up", []BulkAdjustmentItem{{PrincipalID: "alice"}, {ScopeKey: "principal:alice"}}, []string{"", slip}, []string{"1"}},
		{"two approvals", "top_up", []BulkAdjustmentItem{{PrincipalID: "alice", EntryID: "e-1"}, {PrincipalID: "alice", EntryID: "e-2"}}, []string{"", ""}, []string{"1", "2"}},
		{"one approval twice", "top_up", []BulkAdjustmentItem{{PrincipalID: "alice", EntryID: "e-1"}, {PrincipalID: "alice", EntryID: "e-1"}}, []string{"", slip}, []string{"1"}},
		{"one approval twice on the same terms", "top_up", []BulkAdjustmentItem{{PrincipalID: "alice", EntryID: "e-1", Amount: "7"}, {PrincipalID: "alice", EntryID: "e-1", Amount: "7"}}, []string{"", slip}, []string{"7"}},
		{"limits", "override_limit", []BulkAdjustmentItem{{PrincipalID: "alice", EntryID: "e-1"}, {PrincipalID: "alice", EntryID: "e-2"}}, []string{"", slip}, []string{"1"}},
		{"a row with an error of its own", "top_up", []BulkAdjustmentItem{{PrincipalID: "alice"}, {PrincipalID: "bob", ScopeKey: "principal:alice"}}, []string{"", `scope_key "principal:alice" conflicts with principal_id "bob"`}, []string{"1"}},
	} {
		for _, interrupted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, interrupted %v", tc.name, interrupted), func(t *testing.T) {
				f := newBulkRuns(t)
				req := BulkAdjustmentRequest{IdempotencyKey: "k", Mode: tc.mode, Items: append(slices.Clone(tc.rows), BulkAdjustmentItem{PrincipalID: "zoe"})}
				for i := range req.Items {
					req.Items[i].Amount = cmp.Or(req.Items[i].Amount, fmt.Sprint(i+1))
				}
				if interrupted {
					f.interrupt(req, 1)
					f.pass(bulkRunLifetime)
				}
				dry := req
				dry.DryRun = true
				plan, _ := f.send(dry)
				done, _ := f.send(req)
				mustAgree(t, plan, done)
				for i, want := range append(slices.Clone(tc.errors), "") {
					if got := done.Results[i]; got.Error != want {
						t.Errorf("row %d: %s %q, want %q", i, got.Status, got.Error, want)
					}
				}
				adj, _ := f.adjustment("alice")
				var amounts []string
				for _, e := range adj.Entries {
					amounts = append(amounts, e.Amount)
				}
				if !slices.Equal(amounts, tc.want) {
					t.Errorf("alice has %v, want %v", amounts, tc.want)
				}
			})
		}
	}
}

// 2.2.0 granted a person twice who was in a file twice. Reporting such a grant
// as failed would invite the operator to give it again.
func TestFinishedRunOf220KeepsWhatItGrantedTwice(t *testing.T) {
	f := newBulkRuns(t)
	req := BulkAdjustmentRequest{IdempotencyKey: "k", Mode: "top_up", Items: []BulkAdjustmentItem{
		{PrincipalID: "alice", Amount: "1.0"}, {PrincipalID: "alice", Amount: "1.0"}, {PrincipalID: "bob", Amount: "1.0"}, {PrincipalID: "bob", Amount: "1.0"},
	}}
	f.interrupt220(req, 3) // the second row for bob is missing
	f.pass(bulkRunLifetime)
	done, w := f.send(req)
	if done.Applied != 3 || done.Failed != 1 || done.Results[3].Error != "row 2 is for the same scope" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	alice, _ := f.adjustment("alice")
	bob, _ := f.adjustment("bob")
	if len(alice.Entries) != 2 || len(bob.Entries) != 1 {
		t.Fatalf("alice has %d grants, bob %d", len(alice.Entries), len(bob.Entries))
	}
}
