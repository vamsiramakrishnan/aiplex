package main

import (
	"encoding/json"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"testing"
)

func TestListMode(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		sarif string
		list  bool
	}{
		{nil, "", true},
		{[]string{"-sarif", "out.sarif"}, "out.sarif", true},
		{[]string{"--sarif=out.sarif"}, "out.sarif", true},
		{[]string{"./..."}, "", false},
		{[]string{"-V=full"}, "", false},
		{[]string{"-flags"}, "", false},
		{[]string{"/tmp/vet.cfg"}, "", false},
		{[]string{"-sarif", "out.sarif", "./..."}, "", false},
	} {
		sarif, list := listMode(tc.args)
		if sarif != tc.sarif || list != tc.list {
			t.Errorf("listMode(%q) = %q, %v; want %q, %v", tc.args, sarif, list, tc.sarif, tc.list)
		}
	}
}

func TestSARIF(t *testing.T) {
	const source = `package quotaplex
type Engine struct{}
func (*Engine) Abort() error { return nil }
func exercise(q *Engine) error {
	q.Abort()
	defer q.Abort()
	return nil
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "pkg/quotaplex/sample.go", source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	found, err := run(fset, types.Config{Importer: importer.Default()}, module+"pkg/quotaplex", []*ast.File{f})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "out.sarif")
	if err := writeSARIF(path, fset, found); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var log sarifLog
	if err := json.Unmarshal(data, &log); err != nil {
		t.Fatal(err)
	}
	if log.Version != "2.1.0" || len(log.Runs) != 1 {
		t.Fatalf("not a SARIF 2.1.0 log: %s", data)
	}
	run := log.Runs[0]
	if len(run.Tool.Driver.Rules) != 5 || len(run.Results) != 2 {
		t.Fatalf("want 5 rules and 2 results, got %d and %d", len(run.Tool.Driver.Rules), len(run.Results))
	}
	first, second := run.Results[0], run.Results[1]
	loc := first.Locations[0].PhysicalLocation
	if first.RuleID != "QUOTA002" || run.Tool.Driver.Rules[first.RuleIndex].ID != "QUOTA002" ||
		loc.ArtifactLocation.URI != "pkg/quotaplex/sample.go" || loc.Region.StartLine != 5 || loc.Region.StartColumn != 2 {
		t.Errorf("unexpected first result %+v", first)
	}
	if len(first.Fixes) != 1 || first.Fixes[0].ArtifactChanges[0].Replacements[0].InsertedContent.Text != "if err := q.Abort(); err != nil {\n\t\treturn err\n\t}" {
		t.Errorf("missing or wrong fix: %+v", first.Fixes)
	}
	if len(second.Fixes) != 0 {
		t.Errorf("a deferred call has no mechanical fix: %+v", second.Fixes)
	}
}
