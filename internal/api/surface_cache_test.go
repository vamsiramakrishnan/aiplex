package api

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestSurfaceCacheSeesUpdateAndRecreate(t *testing.T) {
	f := newRouteFixture(t)
	ctx := context.Background()
	load := func() ModelConnection {
		t.Helper()
		c, err := f.h.accessPointSurface(ctx, "tenant", "a")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first := load()
	record, err := f.store.Get(ctx, "tenant", "model-surface", "a")
	if err != nil {
		t.Fatal(err)
	}
	put := func(c ModelConnection, expected uint64) resources.Record {
		t.Helper()
		record.Spec, _ = json.Marshal(c)
		saved, err := f.store.Put(ctx, record, expected)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	first.Surface.Models = []string{"changed"}
	saved := put(first, record.Revision)
	if got := load().Surface.Models; len(got) != 1 || got[0] != "changed" {
		t.Fatalf("after update: %v", got)
	}
	if err := f.store.Delete(ctx, "tenant", "model-surface", "a", saved.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.accessPointSurface(ctx, "tenant", "a"); err == nil {
		t.Fatal("deleted surface still resolves")
	}
	first.Surface.Models = []string{"recreated"}
	put(first, 0)
	if got := load().Surface.Models; len(got) != 1 || got[0] != "recreated" {
		t.Fatalf("after recreate: %v", got)
	}
}

// A store that repeats a revision for new bytes must still be read afresh, and
// an invalid specification must not be served from an earlier valid one.
func TestSurfaceCacheComparesBytes(t *testing.T) {
	h := &ConnectedHandler{}
	record := resources.Record{ID: "s", Revision: 1, Spec: []byte(`{"identity_ref":"one"}`)}
	for _, want := range []string{"one", "two"} {
		record.Spec = []byte(`{"identity_ref":"` + want + `"}`)
		got, err := h.decodeSurface("tenant", record)
		if err != nil || got.IdentityRef != want {
			t.Fatalf("got %q %v, want %q", got.IdentityRef, err, want)
		}
	}
	for range 2 {
		if _, ok := h.validSurface("tenant", record); ok {
			t.Fatal("an invalid surface passed validation")
		}
	}
	record.Spec = []byte(`{`)
	for range 2 {
		if _, err := h.decodeSurface("tenant", record); err == nil {
			t.Fatal("a broken specification decoded")
		}
	}
}

func TestSurfaceCacheHandsOutCopies(t *testing.T) {
	f := newRouteFixture(t)
	ctx := context.Background()
	record, err := f.store.Get(ctx, "tenant", "model-surface", "a")
	if err != nil {
		t.Fatal(err)
	}
	var want ModelConnection
	if err := json.Unmarshal(record.Spec, &want); err != nil {
		t.Fatal(err)
	}
	mutate := func(c ModelConnection) {
		c.Surface.Models[0] = "mutated"
		c.Surface.Operations[0].Path = "/mutated"
		c.Surface.Provider.ID = "mutated"
		c.Auth.SecretRef = "mutated"
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 3 {
				got, err := f.h.accessPointSurface(ctx, "tenant", "a")
				if err != nil {
					t.Error(err)
					return
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("caller saw another caller's change: %+v", got.Surface)
					return
				}
				mutate(got)
				decoded, err := f.h.decodeSurface("tenant", record)
				if err != nil {
					t.Error(err)
					return
				}
				mutate(decoded)
			}
		})
	}
	wg.Wait()
}

func TestSurfaceCacheStaysBounded(t *testing.T) {
	var c surfaceCache
	for i := range maxCachedSurfaces + 10 {
		c.store(surfaceKey{"tenant", fmt.Sprint(i)}, cachedSurface{spec: []byte("{}")})
	}
	if len(c.entries) != maxCachedSurfaces || c.bytes != 2*maxCachedSurfaces {
		t.Fatalf("entries=%d bytes=%d", len(c.entries), c.bytes)
	}
	large := []byte(strings.Repeat("x", maxCachedSurfaceSpec))
	for i := range maxCachedSurfaceBytes/maxCachedSurfaceSpec + 10 {
		c.store(surfaceKey{"large", fmt.Sprint(i)}, cachedSurface{spec: large})
	}
	total := 0
	for _, entry := range c.entries {
		total += len(entry.spec)
	}
	if total != c.bytes || c.bytes > maxCachedSurfaceBytes || len(c.entries) > maxCachedSurfaces {
		t.Fatalf("entries=%d bytes=%d counted=%d", len(c.entries), c.bytes, total)
	}
	before := len(c.entries)
	c.store(surfaceKey{"tenant", "huge"}, cachedSurface{spec: append(large, 'x')})
	if _, ok := c.entries[surfaceKey{"tenant", "huge"}]; ok || len(c.entries) != before {
		t.Fatal("an oversized specification was kept")
	}
}
