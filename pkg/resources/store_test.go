package resources

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestTenantCASAndCopies(t *testing.T) {
	s := NewMemoryStore()
	ctx := context.Background()
	r := Record{TenantID: "a", Kind: "connection", ID: "same", Spec: json.RawMessage(`{}`)}
	got, e := s.Put(ctx, r, 0)
	if e != nil {
		t.Fatal(e)
	}
	got.Spec[0] = 'x'
	if _, e = s.Get(ctx, "b", "connection", "same"); !errors.Is(e, ErrNotFound) {
		t.Fatal(e)
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, e := s.Put(ctx, r, 1)
			if e == nil {
				wins.Add(1)
			} else if !errors.Is(e, ErrConflict) {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal(wins.Load())
	}
	got, e = s.Get(ctx, "a", "connection", "same")
	if e != nil || string(got.Spec) != "{}" {
		t.Fatal(e, string(got.Spec))
	}
}

func TestDeleteRecreateNeverReusesRevision(t *testing.T) {
	s := NewMemoryStore()
	ctx := context.Background()
	r := Record{TenantID: "tenant", Kind: "deployment-intent", ID: "intent", Spec: json.RawMessage(`{"inputs":{"version":"old"}}`)}
	first, e := s.Put(ctx, r, 0)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Delete(ctx, r.TenantID, r.Kind, r.ID, first.Revision); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Get(ctx, r.TenantID, r.Kind, r.ID); !errors.Is(e, ErrNotFound) {
		t.Fatal("deleted resource remained visible", e)
	}
	if listed, e := s.List(ctx, r.TenantID, r.Kind); e != nil || len(listed) != 0 {
		t.Fatal("tombstone was listed", listed, e)
	}
	if _, e = s.Put(ctx, r, first.Revision); !errors.Is(e, ErrConflict) {
		t.Fatal("stale writer resurrected deleted resource", e)
	}
	r.Spec = json.RawMessage(`{"inputs":{"version":"new"}}`)
	recreated, e := s.Put(ctx, r, 0)
	if e != nil || recreated.Revision <= first.Revision {
		t.Fatal("recreation reused old revision", recreated, e)
	}
	if _, e = s.Put(ctx, r, first.Revision); !errors.Is(e, ErrConflict) {
		t.Fatal("old ETag overwrote recreated resource", e)
	}
	if e = s.Delete(ctx, r.TenantID, r.Kind, r.ID, first.Revision); !errors.Is(e, ErrConflict) {
		t.Fatal("old ETag deleted recreated resource", e)
	}
	if e = s.Delete(ctx, r.TenantID, r.Kind, r.ID, recreated.Revision); e != nil {
		t.Fatal(e)
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := s.Put(ctx, r, 0); e == nil {
				wins.Add(1)
			} else if !errors.Is(e, ErrConflict) {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("concurrent recreation had %d successful creates", wins.Load())
	}
	final, e := s.Get(ctx, r.TenantID, r.Kind, r.ID)
	if e != nil || final.Revision <= recreated.Revision {
		t.Fatal("later incarnation reused revision", final, e)
	}
}

func TestMemoryStoreKindVersionIsolation(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	var vs VersionedStore = s

	if got := vs.KindVersion("t1", "access-policy"); got != 0 {
		t.Fatalf("initial KindVersion = %d, want 0", got)
	}

	r1, err := s.Put(ctx, Record{TenantID: "t1", Kind: "access-policy", ID: "p1", Spec: []byte(`{"id":"p1"}`)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := vs.KindVersion("t1", "access-policy"); got != 1 {
		t.Fatalf("after first Put KindVersion = %d, want 1", got)
	}

	// Mutations to other kinds or other tenants do not change t1/access-policy version.
	if _, err := s.Put(ctx, Record{TenantID: "t1", Kind: "tool-connection", ID: "c1", Spec: []byte(`{}`)}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, Record{TenantID: "t2", Kind: "access-policy", ID: "p1", Spec: []byte(`{"id":"p1"}`)}, 0); err != nil {
		t.Fatal(err)
	}
	if got := vs.KindVersion("t1", "access-policy"); got != 1 {
		t.Fatalf("unrelated Put changed KindVersion to %d, want 1", got)
	}
	if got := vs.KindVersion("t1", "tool-connection"); got != 1 {
		t.Fatalf("t1/tool-connection KindVersion = %d, want 1", got)
	}
	if got := vs.KindVersion("t2", "access-policy"); got != 1 {
		t.Fatalf("t2/access-policy KindVersion = %d, want 1", got)
	}

	// Updating t1/access-policy increments only t1/access-policy.
	r1Upd, err := s.Put(ctx, Record{TenantID: "t1", Kind: "access-policy", ID: "p1", Spec: []byte(`{"id":"p1","v":2}`)}, r1.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if got := vs.KindVersion("t1", "access-policy"); got != 2 {
		t.Fatalf("after update KindVersion = %d, want 2", got)
	}

	// Conflicting Delete must fail without bumping KindVersion.
	if err := s.Delete(ctx, "t1", "access-policy", "p1", r1.Revision); err != ErrConflict {
		t.Fatalf("stale Delete err = %v, want ErrConflict", err)
	}
	if got := vs.KindVersion("t1", "access-policy"); got != 2 {
		t.Fatalf("failed Delete changed KindVersion to %d, want 2", got)
	}

	// Deleting t1/access-policy increments t1/access-policy and leaves t2 untouched.
	if err := s.Delete(ctx, "t1", "access-policy", "p1", r1Upd.Revision); err != nil {
		t.Fatal(err)
	}
	if got := vs.KindVersion("t1", "access-policy"); got != 3 {
		t.Fatalf("after Delete KindVersion = %d, want 3", got)
	}
	if got := vs.KindVersion("t2", "access-policy"); got != 1 {
		t.Fatalf("t2/access-policy KindVersion = %d, want 1", got)
	}
}

func TestMemoryStorePutBatch(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	var bp BatchPutter = s

	// Empty batch succeeds cleanly.
	emptyRes, err := bp.PutBatch(ctx, nil)
	if err != nil || len(emptyRes) != 0 {
		t.Fatalf("empty PutBatch = (%+v, %v), want ([], nil)", emptyRes, err)
	}

	// Context cancellation fails closed without mutating store or versions.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if res, cerr := bp.PutBatch(canceledCtx, []BatchPutItem{{
		Record: Record{TenantID: "t1", Kind: "budget-adjustment", ID: "a1", Spec: json.RawMessage(`{"v":1}`)},
	}}); !errors.Is(cerr, context.Canceled) || res != nil {
		t.Fatalf("canceled PutBatch = (%+v, %v), want (nil, context.Canceled)", res, cerr)
	}
	if s.KindVersion("t1", "budget-adjustment") != 0 {
		t.Fatalf("canceled PutBatch bumped KindVersion to %d", s.KindVersion("t1", "budget-adjustment"))
	}

	// Seed a1 (rev 1) and a-del (created rev 1 -> deleted).
	rA1, err := s.Put(ctx, Record{TenantID: "t1", Kind: "budget-adjustment", ID: "a1", Spec: json.RawMessage(`{"v":1}`)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	rDel, err := s.Put(ctx, Record{TenantID: "t1", Kind: "budget-adjustment", ID: "a-del", Spec: json.RawMessage(`{"v":1}`)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "t1", "budget-adjustment", "a-del", rDel.Revision); err != nil {
		t.Fatal(err)
	}
	baseVer := s.KindVersion("t1", "budget-adjustment") // 3

	// Batch containing:
	// [0] valid update to a1 (expected rev 1 -> rev 2)
	// [1] conflict update to a1 (stale expected rev 1 -> ErrConflict)
	// [2] invalid JSON spec -> Validate() error
	// [3] stale update against deleted tombstone a-del (expected 1 -> ErrConflict)
	// [4] recreation of deleted tombstone a-del (expected 0 -> rev 2, never reusing rev 1)
	// [5] fresh create in another tenant t2 (expected 0 -> rev 1)
	items := []BatchPutItem{
		{Record: Record{TenantID: "t1", Kind: "budget-adjustment", ID: "a1", Spec: json.RawMessage(`{"v":2}`)}, Expected: rA1.Revision},
		{Record: Record{TenantID: "t1", Kind: "budget-adjustment", ID: "a1", Spec: json.RawMessage(`{"v":99}`)}, Expected: rA1.Revision},
		{Record: Record{TenantID: "t1", Kind: "budget-adjustment", ID: "bad", Spec: json.RawMessage(`{invalid`)}, Expected: 0},
		{Record: Record{TenantID: "t1", Kind: "budget-adjustment", ID: "a-del", Spec: json.RawMessage(`{"v":2}`)}, Expected: rDel.Revision},
		{Record: Record{TenantID: "t1", Kind: "budget-adjustment", ID: "a-del", Spec: json.RawMessage(`{"v":2}`)}, Expected: 0},
		{Record: Record{TenantID: "t2", Kind: "budget-adjustment", ID: "a2", Spec: json.RawMessage(`{"v":1}`)}, Expected: 0},
	}
	results, err := bp.PutBatch(ctx, items)
	if err != nil {
		t.Fatalf("PutBatch unexpected top-level error: %v", err)
	}
	if len(results) != len(items) {
		t.Fatalf("PutBatch results len = %d, want %d", len(results), len(items))
	}
	if results[0].Err != nil || results[0].Record.Revision != 2 {
		t.Fatalf("item 0 failed: %+v", results[0])
	}
	if !errors.Is(results[1].Err, ErrConflict) {
		t.Fatalf("item 1 expected ErrConflict, got %v", results[1].Err)
	}
	if results[2].Err == nil || errors.Is(results[2].Err, ErrConflict) {
		t.Fatalf("item 2 expected Validate error, got %v", results[2].Err)
	}
	if !errors.Is(results[3].Err, ErrConflict) {
		t.Fatalf("item 3 expected ErrConflict against tombstone, got %v", results[3].Err)
	}
	if results[4].Err != nil || results[4].Record.Revision <= rDel.Revision {
		t.Fatalf("item 4 recreation failed or reused revision: %+v (prev=%d)", results[4], rDel.Revision)
	}
	if results[5].Err != nil || results[5].Record.Revision != 1 {
		t.Fatalf("item 5 failed: %+v", results[5])
	}

	// Verify defensive copy on returned record.
	results[0].Record.Spec[0] = 'X'
	gotA1, err := s.Get(ctx, "t1", "budget-adjustment", "a1")
	if err != nil || string(gotA1.Spec) != `{"v":2}` || gotA1.Revision != 2 {
		t.Fatalf("stored a1 corrupted or wrong rev: %+v err=%v", gotA1, err)
	}

	// KindVersion bumped exactly once per committed write: 2 writes in t1, 1 write in t2.
	if got := s.KindVersion("t1", "budget-adjustment"); got != baseVer+2 {
		t.Fatalf("t1 KindVersion = %d, want %d", got, baseVer+2)
	}
	if got := s.KindVersion("t2", "budget-adjustment"); got != 1 {
		t.Fatalf("t2 KindVersion = %d, want 1", got)
	}

	// Intra-batch sequential CAS semantics on identical record key.
	dupItems := []BatchPutItem{
		{Record: Record{TenantID: "t3", Kind: "budget-adjustment", ID: "dup", Spec: json.RawMessage(`{"v":1}`)}, Expected: 0},
		{Record: Record{TenantID: "t3", Kind: "budget-adjustment", ID: "dup", Spec: json.RawMessage(`{"v":2}`)}, Expected: 0},
		{Record: Record{TenantID: "t3", Kind: "budget-adjustment", ID: "dup", Spec: json.RawMessage(`{"v":3}`)}, Expected: 1},
	}
	dupRes, err := bp.PutBatch(ctx, dupItems)
	if err != nil {
		t.Fatalf("dup PutBatch error: %v", err)
	}
	if dupRes[0].Err != nil || dupRes[0].Record.Revision != 1 {
		t.Fatalf("dup item 0 failed: %+v", dupRes[0])
	}
	if !errors.Is(dupRes[1].Err, ErrConflict) {
		t.Fatalf("dup item 1 expected ErrConflict, got %v", dupRes[1].Err)
	}
	if dupRes[2].Err != nil || dupRes[2].Record.Revision != 2 {
		t.Fatalf("dup item 2 failed: %+v", dupRes[2])
	}
	if got := s.KindVersion("t3", "budget-adjustment"); got != 2 {
		t.Fatalf("t3 KindVersion = %d, want 2", got)
	}
}
