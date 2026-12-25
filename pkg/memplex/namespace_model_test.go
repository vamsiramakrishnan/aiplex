package memplex_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

var (
	noteKeys = []string{"a", "b", "c"}
	errCut   = errors.New("the store is away")
)

// Ann and bob use the same ID and the same keys. Any call to the store can fail, before
// or after it took effect, the client can leave, and a replica of 2.2.0 can delete the
// namespace and leave its notes. A model knows what both were told. Nobody reads what is
// gone or somebody else's, and no accepted note gets lost.
func TestNobodyReadsWhatIsGoneOrSomebodyElses(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		store := resources.NewMemoryStore()
		now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		var calls int // How many there are up to the one that is cut.
		var cut func(call func() error) error
		svc := memplex.NewService(&watchedStore{store, func(_ context.Context, call func() error) error {
			if calls--; calls == 0 {
				return cut(call)
			}
			return call()
		}}, memplex.WithClock(func() time.Time { now = now.Add(1); return now }))

		var owner string              // Of the namespace, if there is one.
		var maybe bool                // It is not known whether it is there.
		var notes map[string][]string // What each key can hold, "" for no note.
		for n := range rapid.IntRange(1, 60).Draw(t, "requests") {
			r := request{
				who:    rapid.SampledFrom([]string{"ann", "bob"}).Draw(t, "who"),
				action: rapid.SampledFrom([]string{"create", "put", "put", "put", "delete note", "rename", "delete", "delete by 2.2.0"}).Draw(t, "action"),
				id:     "team",
				key:    rapid.SampledFrom(noteKeys).Draw(t, "key"),
				text:   fmt.Sprintf("note %d", n),
			}
			var want error
			switch {
			case r.action == "create" && owner != "":
				want = memplex.ErrAlreadyExists
			case r.action != "create" && owner != r.who, r.action == "delete note" && notes[r.key][0] == "":
				want = memplex.ErrNotFound
			}
			ctx, leave := context.WithCancel(t.Context())
			how := rapid.SampledFrom([]string{"the store fails", "the answer is lost", "the client leaves"}).Draw(t, "cut")
			calls, cut = rapid.IntRange(0, 12).Draw(t, "cut at call"), func(call func() error) error {
				if how == "the client leaves" {
					leave()
					return call()
				}
				if how == "the answer is lost" {
					_ = call()
				}
				return errCut
			}
			err := want
			if r.action != "delete by 2.2.0" {
				_, err = send(ctx, svc, r)
			} else if err == nil {
				rec, _ := store.Get(ctx, "t1", memplex.KindNamespace, r.id)
				err = store.Delete(ctx, "t1", memplex.KindNamespace, r.id, rec.Revision)
			}
			leave()
			t.Logf("%v: %v", r, err)
			unknown := errors.Is(err, errCut) || errors.Is(err, context.Canceled)
			if !unknown && !errors.Is(err, want) {
				t.Fatalf("%v: %v, want %v", r, err, want)
			}
			learn := func(key, text string) {
				if !unknown {
					notes[key] = nil
				}
				notes[key] = append(notes[key], text)
			}
			switch {
			case want != nil || r.action == "rename":
			case r.action == "create":
				owner, maybe, notes = r.who, unknown, map[string][]string{"a": {""}, "b": {""}, "c": {""}}
			case r.action == "put":
				learn(r.key, r.text)
				if !unknown && rapid.Bool().Draw(t, "stored by 2.2.0") {
					storeAs220(store, r, now)
				}
			case r.action == "delete note":
				learn(r.key, "")
			case !unknown: // The namespace is deleted.
				owner = ""
			default: // Perhaps it is, or only some of its notes are.
				maybe = true
				for _, key := range noteKeys {
					learn(key, "")
				}
			}

			calls = 0
			for _, who := range []string{"ann", "bob"} {
				read, err := send(t.Context(), svc, request{who: who, action: "read", id: "team"})
				if who == owner && maybe && errors.Is(err, memplex.ErrNotFound) {
					owner = ""
				}
				if who != owner {
					if !errors.Is(err, memplex.ErrNotFound) {
						t.Fatalf("%s reads %v, %v", who, read, err)
					}
					continue
				}
				if err != nil || !maps.Equal(read[0], read[1]) || !maps.Equal(read[0], read[2]) {
					t.Fatalf("%s reads %v, %v", who, read, err)
				}
				maybe = false
				for _, key := range noteKeys {
					if !slices.Contains(notes[key], read[0][key]) {
						t.Fatalf("%s reads %q under %s, want one of %q", who, read[0][key], key, notes[key])
					}
					notes[key] = []string{read[0][key]}
				}
			}
		}
	})
}

type request struct{ who, action, id, key, text string }

// send returns what a read lists, finds and gets, by key.
func send(ctx context.Context, svc *memplex.Service, r request) (read []map[string]string, err error) {
	caller := sharing.Caller{TenantID: "t1", PrincipalID: r.who}
	switch r.action {
	case "create":
		_, err = svc.CreateNamespace(ctx, caller, memplex.NamespaceSpec{ID: r.id})
	case "rename":
		_, err = svc.UpdateNamespace(ctx, caller, r.id, memplex.UpdateNamespaceInput{DisplayName: &r.key})
	case "delete":
		err = svc.DeleteNamespace(ctx, caller, r.id, 0)
	case "put":
		_, err = svc.PutEntry(ctx, caller, memplex.PutEntryInput{Namespace: r.id, Key: r.key, Text: r.text})
	case "delete note":
		err = svc.DeleteEntry(ctx, caller, r.id, r.key)
	case "read":
		listed, found, got := map[string]string{}, map[string]string{}, map[string]string{}
		read = []map[string]string{listed, found, got}
		page, err := svc.ListEntries(ctx, caller, memplex.ListEntriesQuery{Namespace: r.id})
		if err != nil {
			return nil, err
		}
		for _, e := range page.Entries {
			listed[e.Key] = e.Text
		}
		results, err := svc.SearchEntries(ctx, caller, memplex.SearchQuery{Namespace: r.id, Query: "note"})
		if err != nil {
			return read, err
		}
		for _, result := range results {
			found[result.Entry.Key] = result.Entry.Text
		}
		for _, key := range noteKeys {
			if e, err := svc.GetEntry(ctx, caller, r.id, key); err == nil {
				got[key] = e.Text
			} else if !errors.Is(err, memplex.ErrNotFound) {
				return read, err
			}
		}
	}
	return read, err
}

// watchedStore hands every call to a test, which decides when it runs and how it ends. A
// page has one record.
type watchedStore struct {
	*resources.MemoryStore
	around func(ctx context.Context, call func() error) error
}

func (s *watchedStore) Get(ctx context.Context, tenant, kind, id string) (rec resources.Record, err error) {
	err = s.around(ctx, func() (err error) { rec, err = s.MemoryStore.Get(ctx, tenant, kind, id); return err })
	return rec, err
}

func (s *watchedStore) List(ctx context.Context, tenant, kind string) (records []resources.Record, err error) {
	err = s.around(ctx, func() (err error) { records, err = s.MemoryStore.List(ctx, tenant, kind); return err })
	return records, err
}

func (s *watchedStore) ListPage(ctx context.Context, tenant, kind string, q resources.Query) (page resources.Page, err error) {
	q.Limit = 1
	err = s.around(ctx, func() (err error) { page, err = s.MemoryStore.ListPage(ctx, tenant, kind, q); return err })
	return page, err
}

func (s *watchedStore) Put(ctx context.Context, rec resources.Record, expected uint64) (saved resources.Record, err error) {
	err = s.around(ctx, func() (err error) { saved, err = s.MemoryStore.Put(ctx, rec, expected); return err })
	return saved, err
}

func (s *watchedStore) Delete(ctx context.Context, tenant, kind, id string, expected uint64) error {
	return s.around(ctx, func() error { return s.MemoryStore.Delete(ctx, tenant, kind, id, expected) })
}

// storeAs220 stores a note as release 2.2.0 did, which did not say to which namespace
// with this ID it belongs, and kept the creation time of a note that it replaced.
func storeAs220(store *resources.MemoryStore, r request, at time.Time) {
	id := memplex.EntryRecordID(r.id, r.key)
	replaced, _ := store.Get(context.Background(), "t1", memplex.KindEntry, id)
	note := memplex.Entry{CreatedAt: at}
	_ = json.Unmarshal(replaced.Spec, &note) // Changes nothing if there was none.
	spec, _ := json.Marshal(memplex.Entry{TenantID: "t1", Namespace: r.id, Key: r.key, Text: r.text, CreatedAt: note.CreatedAt, UpdatedAt: at})
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "t1", Kind: memplex.KindEntry, ID: id, Spec: spec}, replaced.Revision); err != nil {
		panic(err)
	}
}

func storedEntries(store *resources.MemoryStore, namespace string) int {
	page, _ := store.ListPage(context.Background(), "t1", memplex.KindEntry, resources.Query{Prefix: namespace + "/"})
	return len(page.Records)
}
