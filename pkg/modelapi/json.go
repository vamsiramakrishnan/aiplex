package modelapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// MaxJSONDepth bounds nested objects and arrays in strict JSON validation so
// deeply nested payloads cannot trigger a Go stack overflow.
const MaxJSONDepth = 128

// HasCaseVariantKey reports the first key in doc that matches any reserved name
// case-insensitively without matching its canonical spelling.
func HasCaseVariantKey[V any](doc map[string]V, reserved ...string) (string, bool) {
	for key := range doc {
		for _, canonical := range reserved {
			if strings.EqualFold(key, canonical) && key != canonical {
				return key, true
			}
		}
	}
	return "", false
}

func rejectCaseVariants[V any](doc map[string]V, reserved ...string) error {
	if _, ambiguous := HasCaseVariantKey(doc, reserved...); ambiguous {
		return forbidden("ambiguous security field spelling")
	}
	return nil
}

// ValidateJSON rejects malformed/trailing JSON, excessive nesting depth, and
// duplicate object fields at every nesting level. Facades must call it before
// decoding/re-encoding native payloads, so normalization cannot erase ambiguous
// security-relevant fields. It does not rewrite the supplied bytes or validate a
// provider's request schema.
func ValidateJSON(body []byte) error { return validateJSON(body) }

// Native payloads remain byte-for-byte unchanged, but ambiguous duplicate JSON
// fields are rejected before security-relevant fields are interpreted.
func validateJSON(body []byte) error {
	if checkJSON(body, strictJSON) {
		return nil
	}
	return refusedJSON(body)
}

// refusedJSON says what is wrong with a body that checkJSON refuses. Only refused
// bodies take these slower checks. Should they find nothing, the body stays refused.
func refusedJSON(body []byte) error {
	check := validateJSONDecoder
	if json.Valid(body) {
		check = func(body []byte) error { return CheckJSONFields(body, strictJSON) }
	}
	if err := check(body); err != nil {
		return err
	}
	return fmt.Errorf("invalid JSON")
}

// validateJSONDecoder is the decoder-based check. It copies the body, so only
// invalid JSON, which it refuses, takes it.
func validateJSONDecoder(body []byte) error {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var value func(depth int) error
	value = func(depth int) error {
		token, e := d.Token()
		if e != nil {
			return e
		}
		delimiter, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		if depth >= MaxJSONDepth {
			return fmt.Errorf("JSON nesting exceeds maximum depth (%d)", MaxJSONDepth)
		}
		switch delimiter {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				key, e := d.Token()
				if e != nil {
					return e
				}
				name, ok := key.(string)
				if !ok {
					return fmt.Errorf("duplicate or invalid JSON field")
				}
				lower := strings.ToLower(name)
				if seen[lower] {
					return fmt.Errorf("duplicate or invalid JSON field")
				}
				seen[lower] = true
				if e = value(depth + 1); e != nil {
					return e
				}
			}
			end, e := d.Token()
			if e != nil || end != json.Delim('}') {
				return fmt.Errorf("invalid JSON object")
			}
		case '[':
			for d.More() {
				if e = value(depth + 1); e != nil {
					return e
				}
			}
			end, e := d.Token()
			if e != nil || end != json.Delim(']') {
				return fmt.Errorf("invalid JSON array")
			}
		default:
			return fmt.Errorf("invalid JSON delimiter")
		}
		return nil
	}
	if e := value(0); e != nil {
		return e
	}
	if _, e := d.Token(); e != io.EOF {
		return fmt.Errorf("trailing JSON data")
	}
	return nil
}
