package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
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
	settle := q.Settle
	n, _ := settle() // want QUOTA002
	_, _ = q.Settle() // want QUOTA002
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
	checkDiagnostics(t, module+"pkg/quotaplex", source)
	// Identical method names and signatures in unrelated packages do not
	// acquire a durable-write or accounting contract by coincidence.
	got := diagnostics(t, module+"pkg/other", source)
	if len(got) != 4 {
		t.Fatalf("expected only direct tenant assignments, got %v", got)
	}
	for _, finding := range got {
		if !strings.HasSuffix(finding, "TENANT001") {
			t.Errorf("unrelated type triggered %s", finding)
		}
	}
	got = diagnostics(t, module+"internal/auth", source)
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

func TestModuleSelection(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.go"), []byte("package sample\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := strings.TrimSuffix(module, "/")
	var input, log strings.Builder
	enc := json.NewEncoder(&input)
	for _, pkg := range []listedPackage{
		{ImportPath: path, Dir: root, CompiledGoFiles: []string{"sample.go"}},
		{ImportPath: module + "sub", Dir: root, CompiledGoFiles: []string{"sample.go"}},
		{ImportPath: module + "dep", DepOnly: true, Dir: root, CompiledGoFiles: []string{"missing.go"}},
		{ImportPath: path + "-other", Dir: root, CompiledGoFiles: []string{"missing.go"}},
	} {
		if err := enc.Encode(pkg); err != nil {
			t.Fatal(err)
		}
	}
	if err := check(strings.NewReader(input.String()), &log); err != nil {
		t.Fatal(err)
	}
	if log.String() != "plexlint: checked 2 production packages\n" {
		t.Errorf("expected module root and subpackage, got %q", log.String())
	}
	checkDiagnostics(t, path, `package sample
import "net/http"
func use(tenantID string) {}
func handle(r *http.Request) {
	use(r.Header.Get("X-Tenant")) // want TENANT001
}
`)
}

func diagnostics(t *testing.T, path, source string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "sample.go", source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	config := types.Config{Importer: importer.Default()}
	err = analyze(fset, config, path, []*ast.File{f}, func(pos token.Pos, message string) {
		got = append(got, fmt.Sprintf("%d %s", fset.Position(pos).Line, strings.Fields(message)[0]))
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func checkDiagnostics(t *testing.T, path, source string) {
	t.Helper()
	var want []string
	for i, line := range strings.Split(source, "\n") {
		if _, rules, ok := strings.Cut(line, "// want "); ok {
			for _, rule := range strings.Fields(rules) {
				want = append(want, fmt.Sprintf("%d %s", i+1, rule))
			}
		}
	}
	if got := diagnostics(t, path, source); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestTaskOwnershipBind(t *testing.T) {
	checkDiagnostics(t, module+"pkg/a2aprotocol", `package a2aprotocol
type TaskOwnershipStore interface { Bind(owner string) error }
func save(tasks TaskOwnershipStore) error {
	_ = tasks.Bind("owner") // want STORE001
	return tasks.Bind("owner")
}
`)
}

func TestTenantAliases(t *testing.T) {
	checkDiagnostics(t, module+"internal/auth", `package auth
import (
	"net/http"
	"strings"
)
type TenantBinding struct { ID string }
func scope(tenantID string) {}
func exercise(r *http.Request, verified string) {
	header := r.Header.Get
	value := header("X-Scope")
	var candidate = strings.TrimSpace(value)
	scope(candidate) // want TENANT001
	key, other := r.PathValue("key"), verified
	_ = TenantBinding{ID: key} // want TENANT001
	scope(other)
	tenant := r.FormValue("t") // want TENANT001
	scope(tenant) // already diagnosed at the declaration
	filter := r.URL.Query().Get("filter")
	if filter == verified {
		scope(filter) // comparisons deliberately outside this rule
	}
	raw := r.FormValue("id")
	raw = verified
	scope(raw)
	alias := r.Header.Get("scope")
	{
		alias := verified
		scope(alias)
	}
	scope(alias) // want TENANT001
}
`)
}

func TestSandboxSDK(t *testing.T) {
	const source = `package aiplex
import "context"
type Request struct { ID string; Generation uint64; ParentID string }
type SandboxRequest = Request
type Client struct{}
func (*Client) SettleSandbox(ctx context.Context, r SandboxRequest) (int, error) { return 0, nil }
func (*Client) ActivateSandbox(ctx context.Context, r SandboxRequest) (int, error) { return 0, nil }
func (*Client) RenewSandbox(ctx context.Context, r SandboxRequest) (int, error) { return 0, nil }
func (*Client) CancelSandbox(ctx context.Context, r SandboxRequest) (int, error) { return 0, nil }
func (*Client) ReconcileSandboxLease(ctx context.Context, r SandboxRequest) (int, error) { return 0, nil }
func (*Client) ReserveSandbox(ctx context.Context, r SandboxRequest) (int, error) { return 0, nil }
type Other struct{}
func (*Other) RenewSandbox(ctx context.Context, r SandboxRequest) (int, error) { return 0, nil }
func exercise(ctx context.Context, c *Client, id string, gen uint64) error {
	r := SandboxRequest{ID: id, Generation: gen}
	_, _ = c.ReserveSandbox(ctx, SandboxRequest{}) // want SANDBOX001
	defer c.CancelSandbox(ctx, r) // want SANDBOX001
	renew := c.RenewSandbox
	go renew(ctx, r) // want SANDBOX001
	_, ignored := c.CancelSandbox(ctx, r) // want SANDBOX001
	_ = ignored
	_, err := c.ReserveSandbox(ctx, SandboxRequest{ParentID: id})
	_, err = c.SettleSandbox(ctx, SandboxRequest{ID: id}) // want SANDBOX002
	_, err = c.ActivateSandbox(ctx, Request{Generation: gen}) // want SANDBOX002
	_, err = c.ReconcileSandboxLease(ctx, Request{ID: "", Generation: gen}) // want SANDBOX002
	const zero = 1 - 1
	_, err = (*Client).CancelSandbox(c, ctx, Request{ID: id, Generation: zero}) // want SANDBOX002
	partial := Request{ID: id}
	_, err = c.RenewSandbox(ctx, partial) // want SANDBOX002
	later := Request{ID: id}
	later.Generation = gen
	_, err = c.RenewSandbox(ctx, later)
	_, err = c.SettleSandbox(ctx, Request{ID: id, Generation: gen})
	_, _ = new(Other).RenewSandbox(ctx, Request{})
	return err
}
`
	checkDiagnostics(t, module+"sdk/aiplex", source)
	if got := diagnostics(t, module+"pkg/unrelated", source); len(got) != 0 {
		t.Fatalf("unrelated SDK triggered %v", got)
	}
}

func TestSandboxService(t *testing.T) {
	checkDiagnostics(t, module+"internal/sandboxplex", `package sandboxplex
type Service struct{}
func (*Service) Apply() (int, error) { return 0, nil }
func (*Service) SetPolicy() (int, error) { return 0, nil }
func exercise(s *Service) error {
	s.Apply() // want SANDBOX001
	_, _ = s.SetPolicy() // want SANDBOX001
	_, err := s.Apply()
	return err
}
`)
}
