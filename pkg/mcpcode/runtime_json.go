package mcpcode

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"unicode/utf8"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
)

const (
	maxJSON      = 256 << 10
	maxJSONDepth = 32
)

var errJSON = errors.New("expected JSON up to 256 KiB and 32 levels deep, with string keys and finite numbers")

// Re-decode into plain JSON so the evaluator never sees host-specific Go
// objects. UseNumber keeps integral identifiers precise through the adapter.
func jsonData(v any) (any, error) {
	left := maxJSON
	if !boundedData(reflect.ValueOf(v), 0, &left) {
		return nil, errJSON
	}
	data, err := json.Marshal(v)
	if err != nil || len(data) > maxJSON {
		return nil, errJSON
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil || !validData(value, 0) {
		return nil, errJSON
	}
	return value, nil
}

// Marshal buffers an entire value. Bound the tree before allocating that
// buffer, including repeated references to the same map or slice. Charge at
// least one byte per scalar, plus unescaped string lengths and separators.
// The exact encoded-size check above also accounts for numeric widths and
// JSON escaping. Only plain JSON data may cross this boundary, never a host
// object's custom marshaling code.
func boundedData(v reflect.Value, depth int, left *int) bool {
	if depth > maxJSONDepth || *left <= 0 {
		return false
	}
	if v.Kind() == reflect.Interface {
		v = v.Elem()
	}
	if !v.IsValid() {
		*left--
		return true
	}
	switch v.Type() {
	case reflect.TypeFor[json.RawMessage]():
		*left -= max(1, v.Len())
		return *left >= 0 && utf8.Valid(v.Bytes())
	case reflect.TypeFor[json.Number]():
		*left -= max(1, v.Len())
		return *left >= 0
	}
	if v.Type().PkgPath() != "" {
		return false
	}
	*left--
	switch v.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	case reflect.Float32, reflect.Float64:
		return safeDouble(v.Float())
	case reflect.String:
		*left -= v.Len() + 1
		return *left >= 0 && utf8.ValidString(v.String())
	case reflect.Array, reflect.Slice:
		if v.Len() > *left/2 {
			return false
		}
		*left -= v.Len()
		for i := range v.Len() {
			if !boundedData(v.Index(i), depth+1, left) {
				return false
			}
		}
	case reflect.Map:
		if v.Type().Key() != reflect.TypeFor[string]() || v.Len() > *left/5 {
			return false
		}
		iter := v.MapRange()
		for iter.Next() {
			key := iter.Key().String()
			*left -= len(key) + 4
			if *left < 0 || !utf8.ValidString(key) || !boundedData(iter.Value(), depth+1, left) {
				return false
			}
		}
	default:
		return false
	}
	return true
}

func validData(v any, depth int) bool {
	if depth > maxJSONDepth {
		return false
	}
	switch t := v.(type) {
	case map[string]any:
		for _, item := range t {
			if !validData(item, depth+1) {
				return false
			}
		}
	case []any:
		for _, item := range t {
			if !validData(item, depth+1) {
				return false
			}
		}
	case json.Number:
		// The CEL adapter otherwise falls back to double for integer
		// overflow, silently changing the key of the requested record.
		if !strings.ContainsAny(string(t), ".eE") {
			_, err := t.Int64()
			return err == nil
		}
		n, err := t.Float64()
		if err != nil || !safeDouble(n) {
			return false
		}
		// Reject a nonzero decimal that would underflow to zero.
		mantissa, _, _ := strings.Cut(strings.ToLower(string(t)), "e")
		return n != 0 || !strings.ContainsAny(mantissa, "123456789")
	}
	return true
}

// Whole identifiers outside the exact range of a double must use int64 or a string.
func safeDouble(n float64) bool {
	return math.Abs(n) <= (1<<53)-1
}

// Convert explicitly: CEL's protobuf JSON conversion represents large
// integers as strings. Walk with a budget before serializing shared subtrees.
func jsonResult(v ref.Val) (any, error) {
	left := maxJSON
	result, err := unpack(v, 0, &left)
	if err != nil {
		return nil, err
	}
	if data, err := json.Marshal(result); err != nil || len(data) > maxJSON {
		return nil, errJSON
	}
	return result, nil
}

func unpack(v ref.Val, depth int, left *int) (any, error) {
	*left--
	if depth > maxJSONDepth || *left < 0 {
		return nil, errJSON
	}
	switch t := v.(type) {
	case types.Null:
		return nil, nil
	case types.String:
		*left -= len(t) + 1 // closing quote
		if *left >= 0 && utf8.ValidString(string(t)) {
			return string(t), nil
		}
	case types.Bool, types.Int:
		return v.Value(), nil
	case types.Double:
		if safeDouble(float64(t)) {
			return float64(t), nil
		}
	case types.Uint:
		if t <= math.MaxInt64 {
			return int64(t), nil
		}
	case traits.Lister:
		out := make([]any, 0)
		for it := t.Iterator(); it.HasNext() == types.True; {
			*left-- // separator or closing bracket
			value, err := unpack(it.Next(), depth+1, left)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		}
		return out, nil
	case traits.Mapper:
		out := make(map[string]any)
		for it := t.Iterator(); it.HasNext() == types.True; {
			key, ok := it.Next().(types.String)
			if !ok || !utf8.ValidString(string(key)) {
				return nil, errJSON
			}
			*left -= len(key) + 4 // quotes, colon and separator or closing brace
			value, err := unpack(t.Get(key), depth+1, left)
			if err != nil {
				return nil, err
			}
			out[string(key)] = value
		}
		return out, nil
	}
	return nil, errJSON
}
