package sandboxplex

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/registry/sqlstore"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

const (
	tenant    = "acme"
	scheduler = "operator-a"
)

func limits() Policy {
	return Policy{MaxConcurrent: 4, MaxCPUMillis: 4000, MaxMemoryMiB: 8192, MaxLifetimeSeconds: 900,
		Providers: []string{"container"}}
}

func request(attempt string) Request {
	return Request{AttemptID: attempt, Provider: "container", ImageDigest: "sha256:" + strings.Repeat("a", 64),
		EgressDigest: "sha256:" + strings.Repeat("b", 64), CPUMillis: 1000, MemoryMiB: 2048, LifetimeSeconds: 300}
}

func configure(t *testing.T, s *Service, q Policy) {
	t.Helper()
	if saved, err := s.SetPolicy(t.Context(), tenant, q, 0); err != nil || saved.Revision != 1 {
		t.Fatalf("create policy: %+v, %v", saved, err)
	}
}

func must(t *testing.T, s *Service, actor, action string, r Request) Lease {
	t.Helper()
	l, err := s.Apply(t.Context(), tenant, actor, action, r)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return l
}

func refuses(t *testing.T, s *Service, actor, action string, r Request, want error) {
	t.Helper()
	if l, err := s.Apply(t.Context(), tenant, actor, action, r); !errors.Is(err, want) || l.ID != "" {
		t.Fatalf("%s: got %+v, %v, want %v", action, l, err, want)
	}
}

func activate(t *testing.T, s *Service, l Lease) Lease {
	t.Helper()
	return must(t, s, l.Actor, "activate", Request{ID: l.ID, Generation: l.Generation, RuntimeID: "docker-" + l.AttemptID})
}

func settle(l Lease, outcome string) Request {
	return Request{ID: l.ID, Generation: l.Generation,
		Receipt: &Receipt{ID: "rcpt-" + l.AttemptID, Outcome: outcome, RuntimeID: l.RuntimeID}}
}

func TestPolicyPreviewIsolationAndIdempotency(t *testing.T) {
	ctx := t.Context()
	s := New(resources.NewMemoryStore())
	r := request("job")
	refuses(t, s, scheduler, "reserve", r, ErrDenied)
	if _, err := s.GetPolicy(ctx, tenant); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing policy: %v", err)
	}
	configure(t, s, limits())
	if _, err := s.SetPolicy(ctx, tenant, limits(), 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale policy: %v", err)
	}
	if l := must(t, s, scheduler, "admit", r); l.State != "admitted" || l.ID != "" || l.Generation != 0 {
		t.Fatal(l)
	}
	if holds, err := s.List(ctx, tenant, ""); err != nil || len(holds) != 0 {
		t.Fatal(holds, err)
	}
	l := must(t, s, scheduler, "reserve", r)
	refuses(t, s, scheduler, "admit", r, ErrConflict)
	if retry := must(t, s, scheduler, "reserve", r); !reflect.DeepEqual(retry, l) {
		t.Fatalf("reserve replay differs: %+v", retry)
	}
	r.CPUMillis++
	refuses(t, s, scheduler, "reserve", r, ErrConflict)
	refuses(t, s, "", "reserve", r, ErrDenied)
	other := must(t, s, "other", "reserve", r)
	if other.ID == l.ID {
		t.Fatal("actors share an allocation")
	}
	if _, err := s.Get(ctx, tenant, scheduler, other.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("peer read: %v", err)
	}
	refuses(t, s, scheduler, "cancel", Request{ID: other.ID, Generation: other.Generation}, ErrNotFound)
	if holds, err := s.List(ctx, tenant, scheduler); err != nil || len(holds) != 1 || holds[0].ID != l.ID {
		t.Fatal(holds, err)
	}
	if holds, err := s.List(ctx, tenant, ""); err != nil || len(holds) != 2 {
		t.Fatal(holds, err)
	}
	if _, err := s.SetPolicy(ctx, "other", limits(), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "other", "", l.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	p, err := s.GetPolicy(ctx, tenant)
	if err != nil || p.Revision != 1 {
		t.Fatal(p, err)
	}
	p.ImageDigests = []string{"sha256:" + strings.Repeat("f", 64)}
	if updated, err := s.SetPolicy(ctx, tenant, p, 1); err != nil || updated.Revision != 2 {
		t.Fatal(updated, err)
	}
	refuses(t, s, scheduler, "activate", Request{ID: l.ID, Generation: l.Generation, RuntimeID: "host"}, ErrDenied)
	must(t, s, scheduler, "settle", settle(l, "not_started"))
}

func TestPolicyBounds(t *testing.T) {
	for label, mutate := range map[string]func(*Policy){
		"slots":            func(q *Policy) { q.MaxConcurrent = 257 },
		"cpu":              func(q *Policy) { q.MaxCPUMillis = math.MaxInt64 },
		"memory":           func(q *Policy) { q.MaxMemoryMiB = 0 },
		"storage":          func(q *Policy) { q.MaxStorageMiB = maxUnits + 1 },
		"negative storage": func(q *Policy) { q.MaxStorageMiB = -1 },
		"wall time":        func(q *Policy) { q.MaxLifetimeSeconds = math.MaxInt64 },
		"actor":            func(q *Policy) { q.MaxPerActor = -1 },
		"image":            func(q *Policy) { q.ImageDigests = []string{"latest"} },
		"network":          func(q *Policy) { q.EgressDigests = []string{"*"} },
		"provider":         func(q *Policy) { q.Providers = nil },
	} {
		t.Run(label, func(t *testing.T) {
			s := New(resources.NewMemoryStore())
			q := limits()
			mutate(&q)
			if _, err := s.SetPolicy(t.Context(), tenant, q, 0); !errors.Is(err, ErrInvalid) {
				t.Fatal(err)
			}
		})
	}
}

func TestConcurrentResourceAndActorLimits(t *testing.T) {
	for label, mutate := range map[string]func(*Policy){
		"cpu":    func(q *Policy) { q.MaxCPUMillis = 1999 },
		"memory": func(q *Policy) { q.MaxMemoryMiB = 4095 },
		"actor":  func(q *Policy) { q.MaxPerActor = 1 },
		"slots":  func(q *Policy) { q.MaxConcurrent = 1 },
	} {
		t.Run(label, func(t *testing.T) {
			s := New(resources.NewMemoryStore())
			q := limits()
			mutate(&q)
			configure(t, s, q)
			must(t, s, scheduler, "reserve", request("first"))
			refuses(t, s, scheduler, "reserve", request("second"), ErrExhausted)
			if label == "actor" {
				must(t, s, "other", "reserve", request("second"))
			}
		})
	}
}

func TestDelegationAndRevocation(t *testing.T) {
	s := New(resources.NewMemoryStore())
	configure(t, s, limits())
	parent := activate(t, s, must(t, s, scheduler, "reserve", request("top")))
	child := request("child")
	child.ParentID = parent.ID
	child.LifetimeSeconds = 100
	refuses(t, s, "other", "reserve", child, ErrDenied)
	for _, mutate := range []func(*Request){
		func(r *Request) { r.CPUMillis++ },
		func(r *Request) { r.MemoryMiB++ },
		func(r *Request) { r.ImageDigest = parent.EgressDigest },
		func(r *Request) { r.EgressDigest = parent.ImageDigest },
		func(r *Request) { r.LifetimeSeconds = 400 },
	} {
		bad := child
		mutate(&bad)
		refuses(t, s, scheduler, "reserve", bad, ErrDenied)
	}
	c := activate(t, s, must(t, s, scheduler, "reserve", child))
	child.AttemptID = "sibling"
	refuses(t, s, scheduler, "reserve", child, ErrDenied)
	child.AttemptID = "nested"
	child.ParentID = c.ID
	child.LifetimeSeconds = 50
	g := must(t, s, scheduler, "reserve", child)
	cancel := Request{ID: parent.ID, Generation: parent.Generation}
	must(t, s, scheduler, "cancel", cancel)
	must(t, s, scheduler, "cancel", cancel)
	if l, err := s.List(t.Context(), tenant, ""); err != nil || len(l) != 3 {
		t.Fatal(l, err)
	} else {
		for _, hold := range l {
			if hold.State != "canceling" {
				t.Fatalf("still live: %+v", hold)
			}
		}
	}
	refuses(t, s, scheduler, "activate", Request{ID: g.ID, Generation: g.Generation, RuntimeID: "late"}, ErrConflict)
	refuses(t, s, scheduler, "renew", Request{ID: c.ID, Generation: c.Generation, LifetimeSeconds: 105}, ErrConflict)
	must(t, s, scheduler, "settle", settle(parent, "destroyed"))
	if l, err := s.List(t.Context(), tenant, ""); err != nil || len(l) != 2 {
		t.Fatal(l, err)
	}
}

func TestRenewalFencingAndReceipts(t *testing.T) {
	s := New(resources.NewMemoryStore())
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	configure(t, s, limits())
	r := request("run")
	l := activate(t, s, must(t, s, scheduler, "reserve", r))
	if again := activate(t, s, l); !reflect.DeepEqual(again, l) {
		t.Fatal(again)
	}
	refuses(t, s, scheduler, "activate", Request{ID: l.ID, Generation: l.Generation, RuntimeID: "wrong"}, ErrConflict)
	refuses(t, s, scheduler, "settle", settle(l, "not_started"), ErrInvalid)
	now = now.Add(10 * time.Second)
	renew := Request{ID: l.ID, Generation: l.Generation, LifetimeSeconds: 900}
	refuses(t, s, scheduler, "renew", renew, ErrDenied)
	renew.LifetimeSeconds = 400
	next := must(t, s, scheduler, "renew", renew)
	if next.Generation != l.Generation+1 || !next.ExpiresAt.Equal(now.Add(400*time.Second)) {
		t.Fatal(next)
	}
	refuses(t, s, scheduler, "renew", renew, ErrConflict)
	refuses(t, s, scheduler, "settle", settle(l, "destroyed"), ErrConflict)
	receipt := settle(next, "destroyed")
	receipt.Receipt.RuntimeID = "other"
	refuses(t, s, scheduler, "settle", receipt, ErrConflict)
	receipt.Receipt.RuntimeID = l.RuntimeID
	usage := int64(0)
	receipt.Receipt.CPUMillisSeconds = &usage
	done := must(t, s, scheduler, "settle", receipt)
	if done.WallSeconds == nil || *done.WallSeconds != 10 || done.State != "settled" {
		t.Fatal(done)
	}
	now = now.Add(time.Hour)
	if replay := must(t, s, scheduler, "settle", receipt); !reflect.DeepEqual(done, replay) {
		t.Fatal(replay)
	}
	replay := must(t, s, scheduler, "reserve", r)
	if replay.State != "settled" || replay.Receipt.StorageBytesSeconds != nil || replay.Receipt.CPUMillisSeconds == nil {
		t.Fatal(replay)
	}
	usage = 1
	refuses(t, s, scheduler, "settle", receipt, ErrConflict)
}

func TestSQLiteRecoveryAndFinalSlot(t *testing.T) {
	q := limits()
	q.MaxConcurrent = 1
	testSQLiteRecovery(t, q, 0)
}

func TestSQLiteRecoveryAndFinalMiB(t *testing.T) {
	q := limits()
	q.MaxStorageMiB = 1
	testSQLiteRecovery(t, q, 1)
}

func testSQLiteRecovery(t *testing.T, q Policy, storageMiB int64) {
	newJob := func(attempt string) Request {
		r := request(attempt)
		r.StorageMiB = storageMiB
		return r
	}
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "pool.sqlite")
	open := func() *sqlstore.Store {
		db, err := sqlstore.Open(ctx, sqlstore.DialectSQLite, path)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	db, peer := open(), open()
	replicas := []*Service{New(db.ModuleResources()), New(peer.ModuleResources())}
	now := time.Now().UTC()
	for _, s := range replicas {
		s.now = func() time.Time { return now }
	}
	configure(t, replicas[0], q)
	winners := make(chan Lease, 12)
	var wg sync.WaitGroup
	for i := range cap(winners) {
		wg.Go(func() {
			l, err := replicas[i%2].Apply(ctx, tenant, scheduler, "reserve", newJob(fmt.Sprintf("job-%d", i)))
			if err == nil {
				winners <- l
			} else if !errors.Is(err, ErrExhausted) {
				t.Errorf("unexpected admission failure: %v", err)
			}
		})
	}
	wg.Wait()
	close(winners)
	if len(winners) != 1 {
		t.Fatalf("got %d reservations", len(winners))
	}
	l := <-winners
	now = now.Add(301 * time.Second)
	refuses(t, replicas[1], scheduler, "activate", Request{ID: l.ID, Generation: l.Generation, RuntimeID: "late"}, ErrConflict)
	refuses(t, replicas[0], scheduler, "reserve", newJob("job-x"), ErrExhausted)
	must(t, replicas[0], scheduler, "settle", settle(l, "unknown"))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := open()
	defer reopened.Close()
	s := New(reopened.ModuleResources())
	s.now = func() time.Time { return now }
	refuses(t, s, scheduler, "reserve", newJob("job-x"), ErrExhausted)
	proof := settle(l, "not_started")
	refuses(t, s, scheduler, "settle", proof, ErrConflict)
	refuses(t, s, scheduler, "reconcile", proof, ErrDenied)
	done := must(t, s, "", "reconcile", proof)
	if done.State != "settled" || done.UnknownReceipt == nil || done.WallSeconds != nil || done.StorageMiB != storageMiB || done.Receipt.StorageBytesSeconds != nil {
		t.Fatal(done)
	}
	if retry := must(t, s, "", "reconcile", proof); !reflect.DeepEqual(done, retry) {
		t.Fatal(retry)
	}
	must(t, s, scheduler, "reserve", newJob("job-x"))
}

type failingStorage struct{ *resources.MemoryStore }

func (s failingStorage) ApplyBatch(ctx context.Context, tenant, kind string, ops []resources.BatchOp) ([]resources.Record, error) {
	if len(ops) == 2 {
		return nil, errors.New("archive unavailable")
	}
	return s.MemoryStore.ApplyBatch(ctx, tenant, kind, ops)
}

func TestNoRefundWhenReceiptCannotCommit(t *testing.T) {
	s := New(failingStorage{resources.NewMemoryStore()})
	q := limits()
	q.MaxConcurrent = 1
	configure(t, s, q)
	l := must(t, s, scheduler, "reserve", request("job"))
	refuses(t, s, scheduler, "settle", settle(l, "not_started"), ErrUnavailable)
	refuses(t, s, scheduler, "reserve", request("job2"), ErrExhausted)
	if hold, err := s.Get(t.Context(), tenant, scheduler, l.ID); err != nil || hold.State != "reserved" {
		t.Fatal(hold, err)
	}
}

func TestInvalidTransitionsAndCorruptStorage(t *testing.T) {
	ctx := t.Context()
	store := resources.NewMemoryStore()
	s := New(store)
	configure(t, s, limits())
	l := must(t, s, scheduler, "reserve", request("job"))
	activateReq := Request{ID: l.ID, Generation: l.Generation, RuntimeID: "runtime", AttemptID: "other"}
	refuses(t, s, scheduler, "activate", activateReq, ErrInvalid)
	refuses(t, s, scheduler, "delete", Request{ID: l.ID, Generation: l.Generation}, ErrInvalid)
	r := settle(l, "destroyed")
	refuses(t, s, scheduler, "settle", r, ErrInvalid)
	other := activate(t, s, must(t, s, scheduler, "reserve", request("peer")))
	r.Receipt.RuntimeID = other.RuntimeID
	refuses(t, s, scheduler, "settle", r, ErrConflict)
	refuses(t, s, scheduler, "activate", Request{ID: l.ID, Generation: l.Generation, RuntimeID: other.RuntimeID}, ErrConflict)
	negative := int64(-1)
	r.Receipt.CPUMillisSeconds = &negative
	refuses(t, s, scheduler, "settle", r, ErrInvalid)

	rec, err := store.Get(ctx, tenant, kind, poolID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Spec = []byte("{}")
	if _, err := store.Put(ctx, rec, rec.Revision); err != nil {
		t.Fatal(err)
	}
	refuses(t, s, scheduler, "reserve", request("job2"), ErrUnavailable)
	if _, err := s.SetPolicy(ctx, tenant, limits(), 0); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("corrupt pool was treated as unconfigured: %v", err)
	}
}

func TestCompetingReceipts(t *testing.T) {
	ctx := t.Context()
	store := resources.NewMemoryStore()
	s := New(store)
	configure(t, s, limits())
	l := activate(t, s, must(t, s, scheduler, "reserve", request("job")))
	winners := make(chan Lease, 12)
	var wg sync.WaitGroup
	for i := range cap(winners) {
		wg.Go(func() {
			r := settle(l, "destroyed")
			r.Receipt.ID = fmt.Sprintf("receipt-%d", i)
			done, err := New(store).Apply(ctx, tenant, scheduler, "settle", r)
			if err == nil {
				winners <- done
			} else if !errors.Is(err, ErrConflict) {
				t.Errorf("unexpected settlement failure: %v", err)
			}
		})
	}
	wg.Wait()
	close(winners)
	if len(winners) != 1 {
		t.Fatalf("got %d distinct accepted receipts", len(winners))
	}
	if final, err := s.Get(ctx, tenant, scheduler, l.ID); err != nil || !reflect.DeepEqual(final, <-winners) {
		t.Fatalf("archived receipt differs: %+v, %v", final, err)
	}
	if outstanding, err := s.List(ctx, tenant, scheduler); err != nil || len(outstanding) != 0 {
		t.Fatal(outstanding, err)
	}
}
