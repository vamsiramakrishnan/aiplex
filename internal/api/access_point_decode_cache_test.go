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

// fillValue sets every exported field, at every depth, to a non-zero value.
func fillValue(t *testing.T, v reflect.Value, path string) {
	t.Helper()
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillValue(t, v.Elem(), path)
	case reflect.Struct:
		for i := range v.NumField() {
			field := v.Type().Field(i)
			if !field.IsExported() {
				// Only a plain value is safe to leave to the struct copy.
				if field.Type.Kind() != reflect.Bool {
					t.Fatalf("%s.%s: unexported field; extend clone and this test", path, field.Name)
				}
				continue
			}
			fillValue(t, v.Field(i), path+"."+field.Name)
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillValue(t, v.Index(0), path+"[0]")
	case reflect.Map:
		key, value := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fillValue(t, key, path)
		fillValue(t, value, path)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, value)
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	default:
		t.Fatalf("%s: kind %s; extend clone and this test", path, v.Kind())
	}
}

func assertUnshared(t *testing.T, a, b reflect.Value, path string) {
	t.Helper()
	switch a.Kind() {
	case reflect.Pointer:
		if a.Pointer() == b.Pointer() {
			t.Errorf("%s is shared", path)
		}
		assertUnshared(t, a.Elem(), b.Elem(), path)
	case reflect.Struct:
		for i := range a.NumField() {
			if field := a.Type().Field(i); field.IsExported() {
				assertUnshared(t, a.Field(i), b.Field(i), path+"."+field.Name)
			}
		}
	case reflect.Slice:
		if a.Pointer() == b.Pointer() {
			t.Errorf("%s is shared", path)
		}
		for i := range a.Len() {
			assertUnshared(t, a.Index(i), b.Index(i), path+"[]")
		}
	case reflect.Map:
		if a.Pointer() == b.Pointer() {
			t.Errorf("%s is shared", path)
		}
		for _, key := range a.MapKeys() {
			if k := a.MapIndex(key).Kind(); k == reflect.Pointer || k == reflect.Slice || k == reflect.Map || k == reflect.Struct {
				t.Errorf("%s: map of %s; extend clone and this test", path, k)
			}
		}
	}
}

func TestAccessPointCloneSharesNothing(t *testing.T) {
	var ap AccessPoint
	fillValue(t, reflect.ValueOf(&ap).Elem(), "AccessPoint")
	ap.Models[0].derived = true
	got := ap.clone()
	if !reflect.DeepEqual(got, ap) {
		t.Fatalf("clone differs:\n%#v\n%#v", got, ap)
	}
	assertUnshared(t, reflect.ValueOf(ap), reflect.ValueOf(got), "AccessPoint")

	// An explicit empty list means something else than an absent one.
	empty := AccessPoint{CallerKinds: []string{}, Labels: map[string]string{}}
	if got := empty.clone(); !reflect.DeepEqual(got, empty) {
		t.Fatalf("empty and nil not kept apart: %#v", got)
	}
}

const cachedSpec = `{"id":"r","caller_kinds":["user"],"labels":{"a":"b"},"models":[{"name":"m","backends":[{"surface_ref":"a","native_model":"n"}]}]}`

func TestAccessPointDecodeCacheIsolatesCallers(t *testing.T) {
	var c apDecodeCache
	want, err := decodeAccessPoint("r", []byte(cachedSpec))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				got, err := c.decode("tenant", "r", []byte(cachedSpec))
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("decode = %#v, %v", got, err)
					return
				}
				got.CallerKinds[0], got.Labels["a"], got.Models[0].Backends[0].SurfaceRef = "agent", "changed", "z"
			}
		}()
	}
	wg.Wait()
}

func TestAccessPointUpdateSeenOnNextRead(t *testing.T) {
	ctx := context.Background()
	store := resources.NewMemoryStore()
	h := &ConnectedHandler{Store: store}
	put := func(spec string, revision uint64) resources.Record {
		t.Helper()
		rec, err := store.Put(ctx, resources.Record{TenantID: "tenant", Kind: AccessPointKind, ID: "r", Spec: json.RawMessage(spec)}, revision)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	read := func() (AccessPoint, error) {
		_, ap, err := h.loadAccessPointRecord(ctx, "tenant", "r")
		return ap, err
	}
	rec := put(cachedSpec, 0)
	if ap, err := read(); err != nil || ap.CallerKinds[0] != "user" {
		t.Fatalf("first read = %v, %v", ap.CallerKinds, err)
	}
	rec = put(strings.Replace(cachedSpec, `["user"]`, `["agent"]`, 1), rec.Revision)
	if ap, err := read(); err != nil || ap.CallerKinds[0] != "agent" {
		t.Fatalf("read after update = %v, %v", ap.CallerKinds, err)
	}
	put(`{"id":"r","unknown_field":1}`, rec.Revision)
	for range 2 {
		if _, err := read(); err == nil {
			t.Fatal("an invalid record must not be served from the cache")
		}
	}
}

func TestAccessPointDecodeCacheIsBounded(t *testing.T) {
	var c apDecodeCache
	for i := range apDecodeCacheEntries + 10 {
		id := fmt.Sprintf("ap-%d", i)
		if _, err := c.decode("tenant", id, []byte(`{"id":"`+id+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.entries) != apDecodeCacheEntries {
		t.Fatalf("entries = %d, want %d", len(c.entries), apDecodeCacheEntries)
	}
	large := []byte(`{"id":"large","display_name":"` + strings.Repeat("a", apDecodeCacheMaxSpec) + `"}`)
	if _, err := c.decode("tenant", "large", large); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.entries[apValidationKey{tenant: "tenant", id: "large"}]; ok {
		t.Fatal("an oversized specification was cached")
	}
}

// BenchmarkAccessPointDecode compares decoding a stored access point with
// reading it from the cache.
func BenchmarkAccessPointDecode(b *testing.B) {
	spec := []byte(cachedSpec)
	b.Run("decode", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := decodeAccessPoint("r", spec); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("cached", func(b *testing.B) {
		var c apDecodeCache
		b.ReportAllocs()
		for b.Loop() {
			if _, err := c.decode("tenant", "r", spec); err != nil {
				b.Fatal(err)
			}
		}
	})
}
