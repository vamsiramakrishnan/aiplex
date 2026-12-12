package main

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestInvariantDiagnostics(t *testing.T) {
	const source = `package quotaplex
import (
	web "net/http"
	"strings"
)
type Engine struct{}
func (*Engine) Settle() (int, error) { return 0, nil }
func (*Engine) Abort() error { return nil }
func (*Engine) Finish() (int, bool) { return 0, false }
type backend interface {
	Put() (int, error)
	Append() error
}
type embedded interface { backend }
type alias = Engine
type identity struct { TenantID string }
type TenantBinding struct { ID string }
type cache struct{}
func (cache) Get(string) string { return "" }
func withTenant(tenantID string) {}
func exercise(q *alias, x embedded, r *web.Request) error {
	n, _ := q.Settle() // want QUOTA002
	_ = n
	defer q.Abort() // want QUOTA002
	go q.Abort() // want QUOTA002
	q.Settle() // want QUOTA002
	_ = (*Engine).Abort(q) // want QUOTA002
	var _ = (x.Append()) // want STORE001
	_, _ = x.Put() // want STORE001
	_, _ = x.Append(), x.Append() // want STORE001 STORE001
	if _, err := q.Settle(); err != nil { return err }
	_, _ = q.Finish()
	_, err := x.Put()
	if err != nil { return err }
	tenant := strings.TrimSpace(r.Header.Get("X-Tenant")) // want TENANT001
	i := identity{TenantID: r.URL.Query().Get("t")} // want TENANT001
	i.TenantID = r.FormValue("id") // want TENANT001
	withTenant(r.PathValue("tenant")) // want TENANT001
	b := &TenantBinding{ID: r.FormValue("id")}
	b.ID = r.Header.Get("X-Scope")
	tenant = cache{}.Get("tenant")
	tenantFilter := r.URL.Query().Get("tenant_id")
	if tenant == tenantFilter { withTenant(i.TenantID) }
	return x.Append()
}
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "sample.go", source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var got, want []string
	for i, line := range strings.Split(source, "\n") {
		if _, rules, ok := strings.Cut(line, "// want "); ok {
			for _, rule := range strings.Fields(rules) {
				want = append(want, fmt.Sprintf("%d %s", i+1, rule))
			}
		}
	}
	config := types.Config{Importer: importer.Default()}
	analyzeAt := func(path string) {
		t.Helper()
		got = nil
		err := analyze(fset, config, path, []*ast.File{f}, func(pos token.Pos, message string) {
			got = append(got, fmt.Sprintf("%d %s", fset.Position(pos).Line, strings.Fields(message)[0]))
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	analyzeAt(module + "pkg/quotaplex")
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// Identical method names and signatures in unrelated packages do not
	// acquire a durable-write or accounting contract by coincidence.
	analyzeAt(module + "pkg/other")
	if len(got) != 4 {
		t.Fatalf("expected only direct tenant assignments, got %v", got)
	}
	for _, finding := range got {
		if !strings.HasSuffix(finding, "TENANT001") {
			t.Errorf("unrelated type triggered %s", finding)
		}
	}
	analyzeAt(module + "internal/auth")
	if len(got) != 6 {
		t.Fatalf("missed direct HTTP input into TenantBinding.ID: %v", got)
	}
}

func TestRejectsIncompleteAnalysis(t *testing.T) {
	for _, input := range []string{"", "{", `{"ImportPath":"net/http"}`, `{"ImportPath":"broken","Incomplete":true}`} {
		if err := check(strings.NewReader(input), io.Discard); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestTaskOwnershipBind(t *testing.T) {
	const source = `package a2aprotocol
type TaskOwnershipStore interface { Bind(owner string) error }
func save(tasks TaskOwnershipStore) error {
	_ = tasks.Bind("owner")
	return tasks.Bind("owner")
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "task.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	var diagnostics []string
	err = analyze(fset, types.Config{}, module+"pkg/a2aprotocol", []*ast.File{file}, func(pos token.Pos, message string) {
		diagnostics = append(diagnostics, fmt.Sprintf("%d %s", fset.Position(pos).Line, message))
	})
	if err != nil || len(diagnostics) != 1 || !strings.HasPrefix(diagnostics[0], "4 STORE001") {
		t.Fatalf("unexpected diagnostics: %v %v", diagnostics, err)
	}
}
