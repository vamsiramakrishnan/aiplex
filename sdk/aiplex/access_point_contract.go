package aiplex

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// UnknownNestedFields returns defensive copies of fields this SDK cannot retain
// in its typed nested objects. Reads remain inspectable. A decoded specification
// with these fields cannot be replaced through PutAccessPoint: upgrade the SDK,
// or use GetResource/PutResource with the complete raw specification. Constructing
// a fresh AccessPoint is an explicit replacement, not a read-modify-write.
func (a AccessPoint) UnknownNestedFields() map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(a.unknownNested))
	for path, raw := range a.unknownNested {
		out[path] = append(json.RawMessage(nil), raw...)
	}
	return out
}

func (a AccessPoint) checkReplaceable() error {
	if len(a.unknownNested) == 0 {
		return nil
	}
	paths := make([]string, 0, len(a.unknownNested))
	for path := range a.unknownNested {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	path := paths[0]
	if len(path) > 180 {
		path = path[:180] + "…"
	}
	return inputErr("access point contains an unmodeled nested field at %q; replacing it would lose configuration. Upgrade the SDK or use GetResource/PutResource with the complete raw specification", path)
}

// No positional merge: nested arrays may be reordered or replaced. Only retain
// provenance for a refusal, never guess which new element an extension belongs to.
func accessPointUnknownNested(data []byte) map[string]json.RawMessage {
	var root map[string]json.RawMessage
	if json.Unmarshal(data, &root) != nil {
		return nil
	}
	found := map[string]json.RawMessage{}
	typ := reflect.TypeFor[AccessPoint]()
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "" || name == "-" || !field.IsExported() {
			continue
		}
		if raw, ok := root[name]; ok {
			collectUnknownNested(raw, field.Type, name, found)
		}
	}
	return found
}

func collectUnknownNested(data []byte, typ reflect.Type, path string, found map[string]json.RawMessage) {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if string(data) == "null" {
		return
	}
	switch typ.Kind() {
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if json.Unmarshal(data, &fields) != nil {
			return
		}
		known := map[string]reflect.Type{}
		for _, field := range reflect.VisibleFields(typ) {
			if !field.IsExported() {
				continue
			}
			name := strings.Split(field.Tag.Get("json"), ",")[0]
			if name == "-" {
				continue
			}
			if name == "" {
				name = field.Name
			}
			known[name] = field.Type
		}
		for name, raw := range fields {
			nested := path + "." + name
			if fieldType, ok := known[name]; ok {
				collectUnknownNested(raw, fieldType, nested, found)
			} else {
				found[nested] = append(json.RawMessage(nil), raw...)
			}
		}
	case reflect.Array, reflect.Slice:
		var entries []json.RawMessage
		if json.Unmarshal(data, &entries) != nil {
			return
		}
		for i, raw := range entries {
			collectUnknownNested(raw, typ.Elem(), fmt.Sprintf("%s[%d]", path, i), found)
		}
		// Maps and interfaces intentionally hold caller-owned opaque data.
	}
}
