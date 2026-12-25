package memplex_test

import (
	"context"
	"errors"
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

// A request of ann is under way, at each of its calls to the store in turn, when another
// replica serves others: her namespace goes, and bob may take the ID, or it gets notes.
func TestRequestsUnderWayWhenANamespaceChangesHands(t *testing.T) {
	ann := func(action, key string) request { return request{"ann", action, "team", key, "a note of ann"} }
	bob := func(action, key string) request { return request{"bob", action, "team", key, "a note of bob"} }
	for _, first := range []request{ann("create", ""), ann("put", "a"), ann("put", "b"), ann("read", ""), ann("delete note", "a"), ann("delete", "")} {
		for _, others := range [][]request{
			{ann("delete", "")},
			{ann("delete", ""), bob("create", "")},
			{ann("delete", ""), bob("create", ""), bob("put", "a")},
			{ann("put", "a"), ann("put", "b"), ann("rename", "")},
		} {
			for call := 1; underWay(t, first, call, others); call++ {
				if t.Failed() {
					t.Fatalf("%v is at call %d when others do %v", first, call, others)
				}
			}
		}
	}
}

// underWay reports whether the request has got to the call.
func underWay(t *testing.T, first request, call int, others []request) (reached bool) {
	store := resources.NewMemoryStore()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := func(ahead time.Duration) memplex.Option {
		return memplex.WithClock(func() time.Time { now = now.Add(1); return now.Add(ahead) })
	}
	other := memplex.NewService(store, clock(0))
	ofBob := map[string]string{}
	replica := memplex.NewService(&watchedStore{store, func(_ context.Context, do func() error) error {
		if call--; call == 0 {
			reached = true
			for _, r := range others {
				_, err := send(t.Context(), other, r)
				if r.who == "bob" && err != nil {
					t.Errorf("%v: %v", r, err)
				}
				if r.who == "bob" && r.action == "put" {
					ofBob[r.key] = r.text
				}
			}
		}
		return do()
	}}, clock(time.Hour))

	if first.action != "create" {
		if _, err := send(t.Context(), other, request{who: "ann", action: "create", id: "team"}); err != nil {
			t.Fatal(err)
		}
	}
	storeAs220(store, request{id: "team", key: "a", text: "a note of ann"}, now)
	read, err := send(t.Context(), replica, first)
	for _, notes := range read {
		for key, text := range notes {
			if text != "a note of ann" {
				t.Errorf("ann reads %q under %s", text, key)
			}
		}
	}
	if n := storedEntries(store, "team"); first.action == "delete" && (err != nil && !errors.Is(err, memplex.ErrNotFound) || n != len(ofBob)) {
		t.Errorf("the delete leaves %d entries in the store, %v", n, err)
	}
	if reached && len(others) > 1 && others[1].who == "bob" {
		read, err := send(t.Context(), other, request{who: "bob", action: "read", id: "team"})
		if err != nil || !maps.Equal(read[0], ofBob) || !maps.Equal(read[1], ofBob) || !maps.Equal(read[2], ofBob) {
			t.Errorf("bob reads %v, %v, want %v", read, err, ofBob)
		}
	}
	return reached
}

// At each call of a delete in turn the client leaves, which does not stop it, the store
// fails, or the client leaves a store that never answers.
func TestADeleteIsFinishedOrCanBeRepeated(t *testing.T) {
	for event, want := range map[string]error{"the client leaves": nil, "the store fails": errCut, "the store hangs": errCut} {
		for call, reached := 1, true; reached; call++ {
			synctest.Test(t, func(t *testing.T) {
				store := resources.NewMemoryStore()
				svc := memplex.NewService(store)
				for _, r := range []request{{"ann", "create", "team", "", ""}, {"ann", "put", "team", "a", "a note"}, {"ann", "put", "team", "b", "a note"}} {
					if _, err := send(t.Context(), svc, r); err != nil {
						t.Fatal(err)
					}
				}
				client, leave := context.WithCancel(t.Context())
				defer leave()
				calls, remove := 0, request{who: "ann", action: "delete", id: "team"}
				_, err := send(client, memplex.NewService(&watchedStore{store, func(ctx context.Context, do func() error) error {
					if calls++; calls != call {
						return do()
					}
					switch event {
					case "the client leaves":
						leave()
						return do()
					case "the store hangs":
						leave()
						select {
						case <-ctx.Done():
						case <-time.After(24 * time.Hour):
							t.Errorf("the delete still waits for call %d after a day", call)
						}
					}
					return errCut
				}}), remove)
				reached = calls >= call
				if reached && call > 1 && !errors.Is(err, want) { // The first call only checks her right.
					t.Errorf("%s at call %d: %v, want %v", event, call, err, want)
				}
				if err != nil {
					_, err = send(t.Context(), svc, remove)
				}
				if n := storedEntries(store, "team"); n != 0 || err != nil && !errors.Is(err, memplex.ErrNotFound) {
					t.Errorf("%s at call %d, and ann cannot delete the rest: %d entries, %v", event, call, n, err)
				}
			})
		}
	}
}

// A delete can take long. During each of its calls to the store somebody writes to the
// namespace, and does not wait for the delete.
func TestADeleteHoldsNobodyUp(t *testing.T) {
	var svc *memplex.Service
	put := request{"ann", "put", "team", "a", "a note"}
	deleting := false
	svc = memplex.NewService(&watchedStore{resources.NewMemoryStore(), func(_ context.Context, do func() error) error {
		if deleting {
			deleting = false // Not for the calls of the put.
			answer := make(chan error, 1)
			go func() { _, err := send(t.Context(), svc, put); answer <- err }()
			select {
			case err := <-answer:
				if err != nil && !errors.Is(err, memplex.ErrNotFound) {
					t.Errorf("a put during the delete: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("a put waits for the delete")
			}
			deleting = true
		}
		return do()
	}})
	for _, r := range []request{{who: "ann", action: "create", id: "team"}, put} {
		if _, err := send(t.Context(), svc, r); err != nil {
			t.Fatal(err)
		}
	}
	deleting = true
	if _, err := send(t.Context(), svc, request{who: "ann", action: "delete", id: "team"}); err != nil {
		t.Fatal(err)
	}
}

// Release 2.2.0 deleted a namespace before its entries, and could leave some.
func TestEntriesLeftByAnEarlierReleaseAreNotRead(t *testing.T) {
	store := resources.NewMemoryStore()
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	svc := memplex.NewService(store, memplex.WithClock(func() time.Time { return created }))
	bob := sharing.Caller{TenantID: "t1", PrincipalID: "bob"}
	create := func(id string) {
		t.Helper()
		if _, err := svc.CreateNamespace(t.Context(), bob, memplex.NamespaceSpec{ID: id, MaxEntries: 1}); err != nil {
			t.Fatal(err)
		}
	}
	reads := func(id string, want map[string]string) {
		t.Helper()
		read, err := send(t.Context(), svc, request{who: "bob", action: "read", id: id})
		if err != nil || !maps.Equal(read[0], want) || !maps.Equal(read[1], want) || !maps.Equal(read[2], want) {
			t.Errorf("%s holds %v, %v, want %v", id, read, err, want)
		}
	}
	answers := func(want error, action, id, key, text string) {
		t.Helper()
		if _, err := send(t.Context(), svc, request{"bob", action, id, key, text}); !errors.Is(err, want) {
			t.Errorf("%s %s: %v, want %v", action, key, err, want)
		}
	}
	before := created.Add(-time.Hour)

	storeAs220(store, request{id: "left", key: "a", text: "a note left behind"}, before)
	create("left")
	reads("left", nil)
	if n := storedEntries(store, "left"); n != 0 {
		t.Errorf("a new namespace has %d entries in the store", n)
	}

	// The first namespace of an ID has no predecessor, whatever the clocks said.
	create("first")
	storeAs220(store, request{id: "first", key: "a", text: "a note of bob"}, before)
	reads("first", map[string]string{"a": "a note of bob"})

	// Release 2.2.0 also created the next namespace, and wrote to it.
	create("again")
	answers(nil, "delete", "again", "", "")
	create("again")
	storeAs220(store, request{id: "again", key: "a", text: "a note left behind"}, before)
	storeAs220(store, request{id: "again", key: "b", text: "a note left behind"}, before)
	storeAs220(store, request{id: "again", key: "b", text: "a note of bob"}, created)
	reads("again", map[string]string{"b": "a note of bob"})
	answers(memplex.ErrNotFound, "delete note", "again", "a", "")
	answers(memplex.ErrCapacityExceeded, "put", "again", "a", "one too many")
	answers(nil, "delete note", "again", "b", "")
	answers(nil, "put", "again", "a", "a new note")
	reads("again", map[string]string{"a": "a new note"})
}
