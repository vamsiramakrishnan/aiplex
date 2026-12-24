package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// spReadSpec reads a JSON or YAML document from a file or stdin ("-").
func spReadSpec(path string, stdin io.Reader) ([]byte, error) {
	return spReadSpecMax(path, stdin, 1<<20)
}

func spReadSpecMax(path string, stdin io.Reader, maxBytes int) ([]byte, error) {
	if path == "" {
		return nil, fmt.Errorf("-f <file> is required (use '-' for stdin)")
	}
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	var raw []byte
	var err error
	if path == "-" {
		raw, err = io.ReadAll(io.LimitReader(stdin, int64(maxBytes)+1))
	} else {
		f, oErr := os.Open(path)
		if oErr != nil {
			return nil, fmt.Errorf("read %s: %w", path, oErr)
		}
		defer f.Close()
		raw, err = io.ReadAll(io.LimitReader(f, int64(maxBytes)+1))
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(raw) > maxBytes {
		return nil, fmt.Errorf("%s exceeds %d MiB", path, max(1, maxBytes>>20))
	}
	if path != "-" && strings.EqualFold(filepath.Ext(path), ".json") && !json.Valid(raw) {
		return nil, fmt.Errorf("parse %s: invalid JSON", path)
	}
	generic, err := decodeSingleDoc(raw)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if generic == nil {
		return nil, fmt.Errorf("parse %s: empty document", path)
	}
	out, err := json.Marshal(generic)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return out, nil
}

// decodeSingleDoc reads one JSON or YAML document and refuses a mapping that
// names a key twice. JSON has a decoder of its own because the YAML one refuses
// some of its escapes: the pair \ud83d\ude80 for an emoji, and \/.
func decodeSingleDoc(raw []byte) (any, error) {
	// The JSON decoder puts U+FFFD for bytes that are not UTF-8 and for half a
	// surrogate pair, without a word. The YAML one refuses both.
	if !json.Valid(raw) || !utf8.Valid(raw) || hasHalfPair(raw) {
		return decodeSingleYAMLDoc(raw)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return readJSONValue(dec)
}

// jsonEscape matches one escape, or the two that make a surrogate pair. Half a
// pair is in the group.
var jsonEscape = regexp.MustCompile(`\\(?:u[dD][89abAB]..\\u[dD][c-fC-F]..|(u[dD][89a-fA-F])|.)`)

// hasHalfPair looks for half a surrogate pair in valid JSON.
func hasHalfPair(raw []byte) bool {
	for {
		escape := jsonEscape.FindSubmatchIndex(raw)
		if escape == nil || escape[2] >= 0 {
			return escape != nil
		}
		raw = raw[escape[1]:]
	}
}

// readJSONValue reads the next value of a document that is valid JSON.
func readJSONValue(dec *json.Decoder) (any, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch v := token.(type) {
	case json.Number:
		return jsonNumber(v)
	case json.Delim:
		if v == '[' {
			return readJSONArray(dec)
		}
		return readJSONObject(dec)
	}
	return token, nil
}

func readJSONArray(dec *json.Decoder) (any, error) {
	out := []any{}
	for dec.More() {
		value, err := readJSONValue(dec)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	_, err := dec.Token() // the closing bracket
	return out, err
}

func readJSONObject(dec *json.Decoder) (any, error) {
	out := map[string]any{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := token.(string)
		if _, exists := out[key]; exists {
			return nil, fmt.Errorf("duplicate JSON key %q", key)
		}
		if out[key], err = readJSONValue(dec); err != nil {
			return nil, err
		}
	}
	_, err := dec.Token() // the closing brace
	return out, err
}

// jsonNumber reads a number as the YAML decoder does. An integer keeps all its
// digits, and 24.0 becomes 24, which an integer field accepts.
func jsonNumber(n json.Number) (any, error) {
	if i, err := n.Int64(); err == nil {
		return i, nil
	}
	if u, err := strconv.ParseUint(n.String(), 10, 64); err == nil {
		return u, nil
	}
	return n.Float64()
}

func spReadManifest(path string, stdin io.Reader, maxBytes int, into any) error {
	raw, err := spReadSpecMax(path, stdin, maxBytes)
	if err != nil {
		return err
	}
	return spStrictDecode(raw, into)
}
