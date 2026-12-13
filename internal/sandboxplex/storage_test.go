package sandboxplex

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestStorageBudgetPolicyChanges(t *testing.T) {
	ctx := t.Context()
	store := resources.NewMemoryStore()
	s := New(store)
	configure(t, s, limits())
	q := limits()
	q.MaxStorageMiB = 16
	change := func(rev uint64) {
		t.Helper()
		if _, err := s.SetPolicy(ctx, tenant, q, rev); err != nil {
			t.Fatal(err)
		}
	}
	r := request("job")
	r.StorageMiB = 16
	refuses(t, s, scheduler, "reserve", r, ErrDenied)
	legacy := must(t, s, scheduler, "reserve", request("old"))
	change(1)
	for _, action := range []string{"admit", "reserve"} {
		refuses(t, s, scheduler, action, request("missing"), ErrDenied)
		for _, n := range []int64{-1, maxUnits + 1} {
			bad := r
			bad.StorageMiB = n
			refuses(t, s, scheduler, action, bad, ErrInvalid)
		}
		refuses(t, s, scheduler, action, r, ErrExhausted)
	}
	refuses(t, s, scheduler, "activate", Request{ID: legacy.ID, Generation: legacy.Generation, RuntimeID: "old"}, ErrDenied)
	must(t, s, scheduler, "settle", settle(legacy, "not_started"))
	if preview := must(t, s, scheduler, "admit", r); preview.StorageMiB != 16 || preview.ID != "" {
		t.Fatal(preview)
	}
	l := must(t, s, scheduler, "reserve", r)
	r.StorageMiB--
	refuses(t, s, scheduler, "reserve", r, ErrConflict)
	r.AttemptID = "another"
	refuses(t, s, "other", "reserve", r, ErrExhausted)

	q.MaxStorageMiB--
	change(2)
	refuses(t, s, scheduler, "activate", Request{ID: l.ID, Generation: l.Generation, RuntimeID: "run"}, ErrExhausted)
	q.MaxStorageMiB++
	change(3)
	l = activate(t, s, l)
	q.MaxStorageMiB--
	change(4)
	renew := Request{ID: l.ID, Generation: l.Generation, LifetimeSeconds: 450}
	refuses(t, s, scheduler, "renew", renew, ErrExhausted)
	q.MaxStorageMiB = 0
	change(5)
	refuses(t, s, scheduler, "renew", renew, ErrDenied)
	refuses(t, s, scheduler, "reserve", request("new"), ErrExhausted)
	checkLegacyRead(t, store, false)
	must(t, s, scheduler, "settle", settle(l, "destroyed"))
	checkLegacyRead(t, store, true)
	must(t, s, scheduler, "reserve", request("new"))
}

// A legacy server must fail its revision check before it can overwrite fields
// that its JSON encoder would strip.
func checkLegacyRead(t *testing.T, store resources.Store, readable bool) {
	t.Helper()
	rec, err := store.Get(t.Context(), tenant, kind, poolID)
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		Policy Policy `json:"policy"`
	}
	if err = json.Unmarshal(rec.Spec, &old); err != nil || (old.Policy.Revision != 0) != readable {
		t.Fatalf("legacy policy revision %d, want readable=%v: %v", old.Policy.Revision, readable, err)
	}
}

func TestDelegationStorageAndGeneration(t *testing.T) {
	s := New(resources.NewMemoryStore())
	q := limits()
	q.MaxStorageMiB = 20
	q.Providers = []string{"agent-sandbox"}
	configure(t, s, q)
	r := request("top")
	r.StorageMiB, r.Provider = 10, "agent-sandbox"
	parent := must(t, s, scheduler, "reserve", r)
	child := r
	child.AttemptID = "child"
	child.ParentID, child.ParentGeneration = parent.ID, parent.Generation
	child.LifetimeSeconds, child.StorageMiB = 60, 6
	child.CPUMillis, child.MemoryMiB = 500, 1024
	refuses(t, s, scheduler, "reserve", child, ErrDenied)
	parent = activate(t, s, parent)
	bad := child
	bad.ParentID = ""
	refuses(t, s, scheduler, "reserve", bad, ErrInvalid)
	bad = child
	bad.ParentGeneration++
	refuses(t, s, scheduler, "admit", bad, ErrDenied)
	refuses(t, s, scheduler, "reserve", bad, ErrDenied)
	bad = child
	bad.StorageMiB = 11
	refuses(t, s, scheduler, "reserve", bad, ErrDenied)

	first := must(t, s, scheduler, "reserve", child)
	bad = child
	bad.ParentGeneration = 0
	refuses(t, s, scheduler, "reserve", bad, ErrConflict)
	renew := Request{ID: parent.ID, Generation: parent.Generation, LifetimeSeconds: 450}
	refuses(t, s, scheduler, "renew", renew, ErrConflict)
	first = activate(t, s, first)
	refuses(t, s, scheduler, "renew", renew, ErrConflict)
	second := child
	second.AttemptID, second.StorageMiB = "second", 5
	refuses(t, s, scheduler, "reserve", second, ErrDenied)
	must(t, s, scheduler, "settle", settle(first, "unknown"))
	refuses(t, s, scheduler, "reserve", second, ErrDenied)
	second.StorageMiB = 4
	last := must(t, s, scheduler, "reserve", second)
	must(t, s, scheduler, "cancel", Request{ID: parent.ID, Generation: parent.Generation})
	refuses(t, s, scheduler, "activate", Request{ID: last.ID, Generation: last.Generation, RuntimeID: "late"}, ErrConflict)
	must(t, s, scheduler, "settle", settle(parent, "destroyed"))
	r.AttemptID, r.StorageMiB = "whole", 20
	refuses(t, s, scheduler, "reserve", r, ErrExhausted)
	must(t, s, scheduler, "settle", settle(last, "not_started"))
	refuses(t, s, scheduler, "reserve", r, ErrExhausted)
	must(t, s, "", "reconcile", settle(first, "destroyed"))
	must(t, s, scheduler, "reserve", r)
}

func TestPinnedReservationRacesParentRenewal(t *testing.T) {
	for range 20 {
		store := resources.NewMemoryStore()
		s := New(store)
		configure(t, s, limits())
		p := activate(t, s, must(t, s, scheduler, "reserve", request("parent")))
		child := request("child")
		child.ParentID, child.ParentGeneration, child.LifetimeSeconds = p.ID, p.Generation, 60
		renew := Request{ID: p.ID, Generation: p.Generation, LifetimeSeconds: 450}
		result := make(chan error, 1)
		go func() {
			_, err := New(store).Apply(t.Context(), tenant, scheduler, "renew", renew)
			result <- err
		}()
		l, childErr := s.Apply(t.Context(), tenant, scheduler, "reserve", child)
		renewErr := <-result
		switch {
		case childErr == nil && errors.Is(renewErr, ErrConflict):
			checkLegacyRead(t, store, false)
			must(t, s, scheduler, "settle", settle(l, "not_started"))
			checkLegacyRead(t, store, true)
			must(t, s, scheduler, "renew", renew)
		case renewErr == nil && errors.Is(childErr, ErrDenied):
			refuses(t, s, scheduler, "reserve", child, ErrDenied)
		default:
			t.Fatalf("expected exactly one winner: reserve %v, renew %v", childErr, renewErr)
		}
	}
}
