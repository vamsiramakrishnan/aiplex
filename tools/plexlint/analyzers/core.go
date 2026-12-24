// Package analyzers holds the plexlint rules as go/analysis analyzers.
//
// One traversal (the Findings analyzer) evaluates every rule in source order,
// because the TENANT001 alias tracking depends on visiting declarations before
// their uses. Each rule analyzer reports its share of that traversal, so the
// rules compose with go vet -vettool, multichecker and analysistest while
// producing exactly the diagnostics of the original go/parser tool.
package analyzers

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/printer"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// Module is the import path prefix of the packages whose contracts the rules
// guard.
const Module = "github.com/vamsiramakrishnan/aiplex/"

const module = Module

// InModule reports whether path is the AIPlex module or one of its packages.
func InModule(path string) bool {
	return path == strings.TrimSuffix(module, "/") || strings.HasPrefix(path, module)
}

// Finding is one rule violation. Message starts with the rule code so the
// text output matches the CI problem matcher.
type Finding struct {
	Pos     token.Pos
	Rule    string
	Message string
	Fix     *analysis.SuggestedFix
}

type checker struct {
	fset     *token.FileSet
	info     *types.Info
	findings []Finding
	uses     map[types.Object]int
	aliases  map[types.Object]ast.Expr
	stack    []ast.Node
}

func (c *checker) report(pos token.Pos, message string) {
	c.reportFix(pos, message, nil)
}

func (c *checker) reportFix(pos token.Pos, message string, fix *analysis.SuggestedFix) {
	rule, _, _ := strings.Cut(message, " ")
	c.findings = append(c.findings, Finding{Pos: pos, Rule: rule, Message: message, Fix: fix})
}

// Check evaluates every rule over files, which must already be type-checked
// into info, and returns the findings in traversal order. Files whose name
// ends in _test.go are skipped: the rules guard production code, and go vet
// hands test variants of a package to the analyzers.
func Check(fset *token.FileSet, info *types.Info, files []*ast.File) []Finding {
	c := checker{
		fset:    fset,
		info:    info,
		uses:    make(map[types.Object]int),
		aliases: make(map[types.Object]ast.Expr),
	}
	for _, obj := range c.info.Uses {
		if v, ok := obj.(*types.Var); ok && !v.IsField() {
			c.uses[v]++
		}
	}
	for _, file := range files {
		if strings.HasSuffix(fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		c.stack = c.stack[:0]
		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil {
				c.stack = c.stack[:len(c.stack)-1]
				return true
			}
			c.stack = append(c.stack, n)
			c.visit(n)
			return true
		})
	}
	return c.findings
}

func (c *checker) visit(n ast.Node) {
	switch stmt := n.(type) {
	case *ast.AssignStmt:
		c.assignment(stmt, stmt.Lhs, stmt.Rhs)
	case *ast.ValueSpec:
		names := make([]ast.Expr, len(stmt.Names))
		for i, name := range stmt.Names {
			names[i] = name
		}
		c.assignment(nil, names, stmt.Values)
	case *ast.ExprStmt:
		c.discard(stmt, stmt.X)
	case *ast.GoStmt:
		c.discard(nil, stmt.Call)
	case *ast.DeferStmt:
		c.discard(nil, stmt.Call)
	case *ast.CompositeLit:
		if _, ok := c.info.TypeOf(stmt).Underlying().(*types.Struct); ok {
			for _, elt := range stmt.Elts {
				if field, ok := elt.(*ast.KeyValueExpr); ok {
					c.tenant(c.fieldName(stmt, field.Key.(*ast.Ident).Name), field.Value)
				}
			}
		}
	case *ast.CallExpr:
		c.arguments(stmt)
	}
}

func (c *checker) assignment(stmt *ast.AssignStmt, lhs, rhs []ast.Expr) {
	// A statement that discards every result of a single call can be
	// rewritten mechanically; anything else keeps a diagnostic only.
	var fixable ast.Stmt
	if stmt != nil && len(rhs) == 1 && allBlank(lhs) {
		fixable = stmt
	}
	// All guarded contracts return error last, including (decision, error).
	if len(rhs) == 1 && len(lhs) > 1 {
		lhs = lhs[len(lhs)-1:]
	}
	for i, value := range rhs {
		switch name := ast.Unparen(lhs[i]).(type) {
		case *ast.Ident:
			if name.Name == "_" {
				c.discard(fixable, value)
			} else {
				c.tenant(name.Name, value)
				// Follow only a local declaration with a single use. A guard,
				// reassignment or address escape disqualifies a later read.
				obj := c.info.Defs[name]
				if obj != nil && c.uses[obj] == 1 && obj.Parent() != obj.Pkg().Scope() && !tenantName(name.Name) {
					c.aliases[obj] = value
				}
			}
		case *ast.SelectorExpr:
			c.tenant(c.fieldName(name.X, name.Sel.Name), value)
		}
	}
}

// A local's initializer cannot refer back to the same declaration. Resolve by
// object identity so shadowed names do not affect one another.
func (c *checker) original(expr ast.Expr) ast.Expr {
	for {
		expr = ast.Unparen(expr)
		id, ok := expr.(*ast.Ident)
		if !ok {
			return expr
		}
		next := c.aliases[c.info.Uses[id]]
		if next == nil {
			return expr
		}
		expr = next
	}
}

// Selector identifiers refer to the declared method even through type aliases,
// embedded interfaces, pointer receivers and renamed imports.
func (c *checker) callee(call *ast.CallExpr) *types.Func {
	var id *ast.Ident
	switch x := c.original(call.Fun).(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	}
	fn, _ := c.info.Uses[id].(*types.Func)
	return fn
}

func allBlank(exprs []ast.Expr) bool {
	for _, e := range exprs {
		if id, ok := ast.Unparen(e).(*ast.Ident); !ok || id.Name != "_" {
			return false
		}
	}
	return true
}

// discard checks a call whose error result is dropped. stmt, when non-nil, is
// the statement that drops it and is eligible for a suggested fix.
func (c *checker) discard(stmt ast.Stmt, expr ast.Expr) {
	call, ok := c.original(expr).(*ast.CallExpr)
	if !ok {
		return
	}
	fn := c.callee(call)
	if fn == nil || fn.Pkg() == nil || fn.Signature().Recv() == nil {
		return
	}
	results := fn.Signature().Results()
	if results.Len() == 0 || !types.Identical(results.At(results.Len()-1).Type(), types.Universe.Lookup("error").Type()) {
		return
	}
	// The fix rewrites the statement in place, so it applies only when the
	// statement's own expression is the call (not a local alias of it).
	if stmt != nil && ast.Unparen(expr) != call {
		stmt = nil
	}
	fix := func() *analysis.SuggestedFix { return c.propagate(stmt, call, results.Len()) }
	if sandboxWrite(fn) {
		c.reportFix(call.Pos(), fmt.Sprintf("SANDBOX001 handle the error from %s before assuming the sandbox decision succeeded", fn.Name()), fix())
	}
	path := strings.TrimPrefix(fn.Pkg().Path(), module)
	switch path {
	case "pkg/a2aprotocol":
		if fn.Name() == "Bind" {
			c.reportFix(call.Pos(), "STORE001 confirm task ownership was recorded before returning a task", fix())
		}
	case "pkg/accounting", "pkg/execution", "pkg/enforcement", "pkg/quotaplex", "pkg/egresscallout", "pkg/egresscallout/extproc":
		switch fn.Name() {
		case "Admit", "BeforeDispatch", "ClaimDispatch", "Observe", "Resource", "RecordProviderResource",
			"Enqueue", "Cancel", "BeginSettle", "CompleteSettle", "EnqueueTerminal", "ProcessTerminal", "CompleteTerminal", "Settle", "SettleTerminal",
			"SettleTerminalWithModelVersion", "MarkUnknown", "Finish", "Complete", "Abort":
			c.reportFix(call.Pos(), fmt.Sprintf("QUOTA002 handle the error from %s.%s before continuing", path, fn.Name()), fix())
		}
	}
	switch path {
	case "pkg/quotaplex", "pkg/resources", "pkg/egresscallout", "pkg/usageledger", "pkg/audit", "internal/registry", "internal/registry/sqlstore":
		switch fn.Name() {
		case "Create", "Put", "PutBatch", "Update", "Delete", "Append", "AppendUsage",
			"AppendPolicyDenial", "AppendOperatorAudit", "AppendExecutionEvent", "QuarantineExecutionEvent", "UpsertExecutionRun",
			"AppendHistory", "AppendDelegation", "UpdateDelegation", "AppendSkillInvocation", "DeleteExecutionRun",
			"PutRoleBinding", "SetUserScopes", "PutAgent", "PutTemplate", "PutInstance", "DeleteInstance", "DeleteRoleBinding",
			"DeleteAgent", "DeleteRouteConfig", "PutRouteConfig", "PutProviderConfig":
			c.reportFix(call.Pos(), fmt.Sprintf("STORE001 handle the durable write error from %s.%s", path, fn.Name()), fix())
		}
	}
}

func (c *checker) arguments(call *ast.CallExpr) {
	fn := c.callee(call)
	if fn == nil || fn.Pkg() == nil || !InModule(fn.Pkg().Path()) {
		return
	}
	c.sandboxRequest(fn, call)
	sig, ok := c.info.TypeOf(call.Fun).(*types.Signature)
	if !ok || len(call.Args) != sig.Params().Len() {
		return
	}
	for i, arg := range call.Args {
		c.tenant(sig.Params().At(i).Name(), arg)
	}
}

// TenantBinding.ID is the resolved tenant. A model, connection or other
// record's ID is not itself a tenant selection.
func (c *checker) fieldName(owner ast.Expr, name string) string {
	if name == "ID" {
		typ := types.Unalias(c.info.TypeOf(owner))
		if ptr, ok := typ.(*types.Pointer); ok {
			typ = types.Unalias(ptr.Elem())
		}
		if t, ok := typ.(*types.Named); ok && t.Obj().Pkg() != nil && t.Obj().Pkg().Path() == module+"internal/auth" && t.Obj().Name() == "TenantBinding" {
			return "TenantID"
		}
	}
	return name
}

func tenantName(name string) bool {
	switch strings.ToLower(name) {
	case "tenantid", "tenant", "verifiedtenant", "federatedtenantid":
		return true
	default:
		return false
	}
}

// Filters on authorized reads, comparisons, and verified identity resolvers
// are deliberately outside this rule.
func (c *checker) tenant(name string, value ast.Expr) {
	if !tenantName(name) {
		return
	}
	for expr := value; ; {
		call, ok := c.original(expr).(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return
		}
		fn := c.callee(call)
		if fn == nil {
			return
		}
		switch fn.FullName() {
		case "strings.TrimSpace", "strings.ToLower", "strings.ToUpper":
			expr = call.Args[0]
			continue
		case "(net/http.Header).Get", "(net/url.Values).Get", "(*net/http.Request).FormValue",
			"(*net/http.Request).PostFormValue", "(*net/http.Request).PathValue":
			c.report(value.Pos(), "TENANT001 derive the tenant from verified identity instead of HTTP input")
		}
		return
	}
}

// propagate returns the fix that turns a discarded call into an early return
// of its error: `if _, err := call(); err != nil { return <zeros>, err }`.
// It is offered only when the enclosing function returns error last and every
// other result has a literal zero value (nil, 0, "" or false).
func (c *checker) propagate(stmt ast.Stmt, call *ast.CallExpr, results int) *analysis.SuggestedFix {
	if stmt == nil {
		return nil
	}
	var sig *types.Signature
	for i := len(c.stack) - 1; i >= 0 && sig == nil; i-- {
		switch fn := c.stack[i].(type) {
		case *ast.FuncDecl:
			if obj, ok := c.info.Defs[fn.Name].(*types.Func); ok {
				sig = obj.Signature()
			} else {
				return nil
			}
		case *ast.FuncLit:
			if sig, _ = c.info.TypeOf(fn).(*types.Signature); sig == nil {
				return nil
			}
		}
	}
	if sig == nil || sig.Results().Len() == 0 {
		return nil
	}
	out := sig.Results()
	if !types.Identical(out.At(out.Len()-1).Type(), types.Universe.Lookup("error").Type()) {
		return nil
	}
	var values []string
	for i := 0; i < out.Len()-1; i++ {
		zero := zeroLiteral(out.At(i).Type())
		if zero == "" {
			return nil
		}
		values = append(values, zero)
	}
	values = append(values, "err")
	var text bytes.Buffer
	if err := printer.Fprint(&text, c.fset, call); err != nil {
		return nil
	}
	names := strings.Repeat("_, ", results-1) + "err"
	indent := strings.Repeat("\t", max(c.fset.Position(stmt.Pos()).Column-1, 0))
	replacement := fmt.Sprintf("if %s := %s; err != nil {\n%s\treturn %s\n%s}",
		names, text.String(), indent, strings.Join(values, ", "), indent)
	return &analysis.SuggestedFix{
		Message:   "Return the error to the caller",
		TextEdits: []analysis.TextEdit{{Pos: stmt.Pos(), End: stmt.End(), NewText: []byte(replacement)}},
	}
}

func zeroLiteral(t types.Type) string {
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsBoolean != 0:
			return "false"
		case u.Info()&types.IsString != 0:
			return `""`
		case u.Info()&types.IsNumeric != 0:
			return "0"
		case u.Kind() == types.UnsafePointer:
			return "nil"
		}
	case *types.Pointer, *types.Slice, *types.Map, *types.Chan, *types.Signature, *types.Interface:
		return "nil"
	}
	return ""
}
