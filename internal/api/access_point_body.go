package api

import (
	"bytes"
	"encoding/json"
	"strings"
)

// topValue is one top-level value of a request body. Only objects and arrays
// are dropped, each kept as an empty one of its kind, since routing asks only
// whether it is there. Every scalar, a long "input", "prompt" or "system"
// string included, is copied once.
type topValue []byte

var emptyObject, emptyArray = topValue("{}"), topValue("[]")

func (v *topValue) UnmarshalJSON(data []byte) error {
	switch data[0] {
	case '{':
		*v = emptyObject
	case '[':
		*v = emptyArray
	default:
		*v = bytes.Clone(data)
	}
	return nil
}

// requestBody is the top level of a body, with the bytes it was decoded from,
// so one decode finds the model and answers statefulRequest.
type requestBody struct {
	data   []byte
	fields map[string]topValue
}

// fieldsOf is the top level of data, decoded again unless data is the very
// slice already decoded. It reports false when data does not decode as an object
// or null.
func (b requestBody) fieldsOf(data []byte) (map[string]topValue, bool) {
	if b.fields != nil && len(b.data) == len(data) && len(data) > 0 && &b.data[0] == &data[0] {
		return b.fields, true
	}
	var fields map[string]topValue
	if json.Unmarshal(data, &fields) != nil {
		return nil, false
	}
	return fields, true
}

// model is the "model" string, or "". The name is matched without regard to
// case, as for a struct field; a validated body has at most one such key.
func (b requestBody) model() string {
	raw, ok := b.fields["model"]
	if !ok {
		for key, value := range b.fields {
			if strings.EqualFold(key, "model") {
				raw = value
				break
			}
		}
	}
	var model string
	if raw == nil || json.Unmarshal(raw, &model) != nil {
		return ""
	}
	return model
}
