package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"
)

var debug bool

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}

func printYAML(v any) {
	enc := yaml.NewEncoder(os.Stdout)
	enc.SetIndent(2)
	enc.Encode(v)
	enc.Close()
}

// writeYAMLViaJSON writes v as YAML with the keys and values of its JSON
// form, so json tags, custom JSON marshaling and fields kept as raw JSON come
// out as they do with -o json rather than as Go field names.
func writeYAMLViaJSON(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		return err
	}
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(generic); err != nil {
		return err
	}
	return enc.Close()
}

// printTable renders rows under the CLI table policy (see table.go). Every
// column is shown; cells shorten to fit the terminal.
func printTable(headers []string, rows [][]string) {
	tableFrom(headers, rows).render(os.Stdout)
}

func tableFrom(headers []string, rows [][]string) *outTable {
	cols := make([]column, len(headers))
	for i, h := range headers {
		cols[i] = col(h)
	}
	return &outTable{cols: cols, rows: rows}
}

func debugf(format string, args ...any) {
	if debug {
		fmt.Fprintf(os.Stderr, "[DEBUG] "+format+"\n", args...)
	}
}
