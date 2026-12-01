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
	if path == "" {
		return nil, fmt.Errorf("-f <file> is required (use '-' for stdin)")
	}
	var raw []byte
	var err error
	if path == "-" {
		raw, err = io.ReadAll(io.LimitReader(stdin, 1<<20+1))
	} else {
		raw, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if len(raw) > 1<<20 {
		return nil, fmt.Errorf("%s exceeds 1 MiB", path)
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
