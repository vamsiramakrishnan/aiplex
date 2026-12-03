package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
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
	// YAML 1.2 is a superset of JSON; normalise through the strict single-doc,
	// duplicate-key-rejecting yaml.Node decoder so JSON and YAML share identical
	// fail-closed semantics.
	generic, err := decodeSingleYAMLDoc(raw)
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

func spReadManifest(path string, stdin io.Reader, maxBytes int, into any) error {
	raw, err := spReadSpecMax(path, stdin, maxBytes)
	if err != nil {
		return err
	}
	return spStrictDecode(raw, into)
}
