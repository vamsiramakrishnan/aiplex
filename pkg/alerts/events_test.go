package alerts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestEveryEventConstantIsRegistered fails when someone adds an Event* constant
// without describing it in eventTypes, or the reverse.
func TestEveryEventConstantIsRegistered(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, name := range spec.Names {
				if !strings.HasPrefix(name.Name, "Event") || name.Name == "EventTest" || i >= len(spec.Values) {
					continue
				}
				if lit, ok := spec.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					v, _ := strconv.Unquote(lit.Value)
					declared = append(declared, v)
				}
			}
			return true
		})
	}
	registered := AllEventTypes()
	slices.Sort(declared)
	slices.Sort(registered)
	if len(declared) == 0 || !slices.Equal(declared, registered) {
		t.Fatalf("declared   %v\nregistered %v", declared, registered)
	}
}

func TestEventTypesAreComplete(t *testing.T) {
	for _, e := range eventTypes {
		if e.Description == "" || len(e.Severities) == 0 || len(e.Details) > 16 || !slices.IsSorted(e.Details) {
			t.Errorf("%s is not described completely: %+v", e.Type, e)
		}
		for _, s := range e.Severities {
			if severityRank(s) < 0 {
				t.Errorf("%s has the unknown severity %q", e.Type, s)
			}
		}
	}
}
