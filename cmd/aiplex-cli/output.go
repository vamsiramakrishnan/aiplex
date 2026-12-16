package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

var debug bool

func printJSON(v any) { _ = newJSONEncoder(os.Stdout).Encode(v) }
func printYAML(v any) { _ = writeYAML(os.Stdout, v) }

func newJSONEncoder(w io.Writer) *json.Encoder {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc
}

func newYAMLEncoder(w io.Writer) *yaml.Encoder {
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	return enc
}

func writeYAML(w io.Writer, v any) error {
	enc := newYAMLEncoder(w)
	if err := enc.Encode(v); err != nil {
		return err
	}
	return enc.Close()
}

// spStructured writes a record to the command's writer when -o requests it.
func spStructured(cmd *cobra.Command, v any) bool {
	if !machineOutput() {
		return false
	}
	if err := writeRecord(cmd.OutOrStdout(), v); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "Error: render %s: %v\n", output, err)
	}
	return true
}

func writeRecord(w io.Writer, v any) error {
	if output == "yaml" {
		return writeYAMLViaJSON(w, v)
	}
	return newJSONEncoder(w).Encode(v)
}

// Preserve JSON field names, omitted values, custom marshaling and raw fields
// when a record is exported to YAML and later reapplied.
func writeYAMLViaJSON(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var record any
	if err := dec.Decode(&record); err != nil {
		return err
	}
	return writeYAML(w, yamlNumbers(record))
}

// Only numbers from the JSON decoder can be emitted as plain numeric scalars.
// yaml.v3 would quote json.Number as a string, and a float64 round trip can
// silently change the revision a later If-Match sends to the server.
func yamlNumbers(value any) any {
	switch v := value.(type) {
	case json.Number:
		return &yaml.Node{Kind: yaml.ScalarNode, Value: v.String()}
	case map[string]any:
		for k, child := range v {
			v[k] = yamlNumbers(child)
		}
	case []any:
		for i, child := range v {
			v[i] = yamlNumbers(child)
		}
	}
	return value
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
