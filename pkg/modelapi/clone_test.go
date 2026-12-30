package modelapi

import (
	"reflect"
	"strconv"
	"testing"
)

// fill sets every exported field, at any depth, to a non-zero value, so a field
// added later is covered without changing this test.
func fill(v reflect.Value, length int) {
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint32, reflect.Uint64:
		v.SetUint(7)
	case reflect.Float64:
		v.SetFloat(0.5)
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem(), length)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), length, length))
		for i := range length {
			fill(v.Index(i), length)
		}
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		for i := range length {
			item := reflect.New(v.Type().Elem()).Elem()
			fill(item, length)
			v.SetMapIndex(reflect.ValueOf("k"+strconv.Itoa(i)), item)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			fill(v.Field(i), length)
		}
	default:
		panic("fill: unhandled kind " + v.Kind().String())
	}
}

// shared fails when a and b reach the same memory through a pointer, map or slice.
func shared(t *testing.T, path string, a, b reflect.Value) {
	t.Helper()
	switch a.Kind() {
	case reflect.Pointer:
		if !a.IsNil() {
			if a.Pointer() == b.Pointer() {
				t.Errorf("%s: pointer is shared", path)
			}
			shared(t, path, a.Elem(), b.Elem())
		}
	case reflect.Slice:
		if a.Len() > 0 && a.Pointer() == b.Pointer() {
			t.Errorf("%s: slice is shared", path)
		}
		for i := range a.Len() {
			shared(t, path+"[]", a.Index(i), b.Index(i))
		}
	case reflect.Map:
		if !a.IsNil() && a.Pointer() == b.Pointer() {
			t.Errorf("%s: map is shared", path)
		}
		for _, k := range a.MapKeys() {
			shared(t, path+"[k]", a.MapIndex(k), b.MapIndex(k))
		}
	case reflect.Struct:
		for i := range a.NumField() {
			shared(t, path+"."+a.Type().Field(i).Name, a.Field(i), b.Field(i))
		}
	}
}

func TestConnectionCloneSharesNothing(t *testing.T) {
	for _, length := range []int{0, 2} {
		var original Connection
		fill(reflect.ValueOf(&original).Elem(), length)
		copied := original.Clone()
		// DeepEqual tells a nil slice or map from an empty one.
		if !reflect.DeepEqual(original, copied) {
			t.Fatalf("length %d: copy differs:\n%#v\n%#v", length, original, copied)
		}
		shared(t, "Connection", reflect.ValueOf(original), reflect.ValueOf(copied))
	}
	if copied := (Connection{}).Clone(); !reflect.DeepEqual(copied, Connection{}) {
		t.Fatalf("zero value changed: %#v", copied)
	}
}
