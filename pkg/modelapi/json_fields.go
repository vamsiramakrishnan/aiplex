package modelapi

import (
	"encoding/json"
	"fmt"
	"strings"
)

// JSONFieldRules says how CheckJSONFields treats a valid JSON document.
type JSONFieldRules struct {
	// MaxDepth bounds nesting. With ScalarsCount, a value of any kind inside more than
	// MaxDepth containers is refused; without it, a container that opens inside
	// MaxDepth or more containers is.
	MaxDepth     int
	ScalarsCount bool
	// FoldCase treats keys that differ only in case as duplicates.
	FoldCase bool
}

// Errors of CheckJSONFields, kept as the decoder-based checks spelled them.
var (
	errJSONDuplicateField = fmt.Errorf("duplicate or invalid JSON field")
	errJSONNoMember       = fmt.Errorf("JSON object has no such member")
	errJSONMemberValue    = fmt.Errorf("invalid JSON member value")
)

// CheckJSONFields reports whether body, which must already be valid JSON
// (json.Valid), nests no deeper than the rules allow and repeats no key within an
// object. It works on the bytes it is given and copies no value: a model request
// can be megabytes, and a json.Decoder would copy all of it into its buffer and
// again into the string of each token. Keys are compared after JSON unescaping, as
// a decoder compares them.
func CheckJSONFields(body []byte, rules JSONFieldRules) error {
	w := jsonFieldWalk{b: body, rules: rules}
	return w.value(0)
}

type jsonFieldWalk struct {
	b     []byte
	i     int
	rules JSONFieldRules
}

func (w *jsonFieldWalk) space() {
	for w.i < len(w.b) {
		switch w.b[w.i] {
		case ' ', '\t', '\r', '\n':
			w.i++
		default:
			return
		}
	}
}

func (w *jsonFieldWalk) depthError() error {
	return fmt.Errorf("JSON nesting exceeds maximum depth (%d)", w.rules.MaxDepth)
}

func (w *jsonFieldWalk) value(depth int) error {
	if w.rules.ScalarsCount && depth > w.rules.MaxDepth {
		return w.depthError()
	}
	w.space()
	if w.i >= len(w.b) {
		return fmt.Errorf("unexpected end of JSON input")
	}
	switch w.b[w.i] {
	case '{':
		if !w.rules.ScalarsCount && depth >= w.rules.MaxDepth {
			return w.depthError()
		}
		return w.object(depth)
	case '[':
		if !w.rules.ScalarsCount && depth >= w.rules.MaxDepth {
			return w.depthError()
		}
		w.i++
		for {
			w.space()
			if w.i < len(w.b) && w.b[w.i] == ']' {
				w.i++
				return nil
			}
			if err := w.value(depth + 1); err != nil {
				return err
			}
			w.space()
			if w.i < len(w.b) && w.b[w.i] == ',' {
				w.i++
			}
		}
	case '"':
		w.str()
		return nil
	default: // number, true, false, null: valid JSON ends them at a delimiter or space
		for w.i < len(w.b) {
			switch w.b[w.i] {
			case ',', ']', '}', ' ', '\t', '\r', '\n':
				return nil
			}
			w.i++
		}
		return nil
	}
}

func (w *jsonFieldWalk) object(depth int) error {
	w.i++ // '{'
	var seen map[string]struct{}
	for {
		w.space()
		if w.i < len(w.b) && w.b[w.i] == '}' {
			w.i++
			return nil
		}
		key, err := w.key()
		if err != nil {
			return err
		}
		if seen == nil {
			seen = map[string]struct{}{}
		}
		if _, dup := seen[key]; dup {
			return errJSONDuplicateField
		}
		seen[key] = struct{}{}
		w.space()
		w.i++ // ':'
		if err := w.value(depth + 1); err != nil {
			return err
		}
		w.space()
		if w.i < len(w.b) && w.b[w.i] == ',' {
			w.i++
		}
	}
}

// key returns an object key as a decoder would see it.
func (w *jsonFieldWalk) key() (string, error) {
	start := w.i
	escaped := w.str()
	raw := w.b[start:w.i]
	var key string
	if escaped {
		if err := json.Unmarshal(raw, &key); err != nil {
			return "", errJSONDuplicateField
		}
	} else {
		key = string(raw[1 : len(raw)-1])
	}
	if w.rules.FoldCase {
		key = strings.ToLower(key)
	}
	return key, nil
}

// str moves past a string and reports whether it holds an escape.
func (w *jsonFieldWalk) str() (escaped bool) {
	w.i++ // '"'
	for w.i < len(w.b) {
		switch w.b[w.i] {
		case '\\':
			escaped = true
			w.i += 2
			continue
		case '"':
			w.i++
			return escaped
		}
		w.i++
	}
	return escaped
}
