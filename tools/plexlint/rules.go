package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

type checker struct {
	info    types.Info
	report  func(token.Pos, string)
	uses    map[types.Object]int
	aliases map[types.Object]ast.Expr
}

func analyze(fset *token.FileSet, cfg types.Config, path string, files []*ast.File, report func(token.Pos, string)) error {
	c := checker{
		info: types.Info{
			Types: make(map[ast.Expr]types.TypeAndValue),
			Uses:  make(map[*ast.Ident]types.Object),
			Defs:  make(map[*ast.Ident]types.Object),
		},
		report:  report,
		uses:    make(map[types.Object]int),
		aliases: make(map[types.Object]ast.Expr),
	}
	if _, err := cfg.Check(path, fset, files, &c.info); err != nil {
		return err
	}
	for _, obj := range c.info.Uses {
		if v, ok := obj.(*types.Var); ok && !v.IsField() {
			c.uses[v]++
		}
	}
	for _, file := range files {
		for n := range ast.Preorder(file) {
			switch stmt := n.(type) {
			case *ast.AssignStmt:
				c.assignment(stmt.Lhs, stmt.Rhs)
			case *ast.ValueSpec:
				names := make([]ast.Expr, len(stmt.Names))
				for i, name := range stmt.Names {
					names[i] = name
				}
				c.assignment(names, stmt.Values)
			case *ast.ExprStmt:
				c.discard(stmt.X)
			case *ast.GoStmt:
				c.discard(stmt.Call)
			case *ast.DeferStmt:
				c.discard(stmt.Call)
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
	}
	return nil
}

func (c *checker) assignment(lhs, rhs []ast.Expr) {
	// All guarded contracts return error last, including (decision, error).
	if len(rhs) == 1 && len(lhs) > 1 {
		lhs = lhs[len(lhs)-1:]
	}
	for i, value := range rhs {
		switch name := ast.Unparen(lhs[i]).(type) {
		case *ast.Ident:
			if name.Name == "_" {
				c.discard(value)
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

func (c *checker) discard(expr ast.Expr) {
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
	if sandboxWrite(fn) {
		c.report(call.Pos(), fmt.Sprintf("SANDBOX001 handle the error from %s before assuming the sandbox decision succeeded", fn.Name()))
	}
	path := strings.TrimPrefix(fn.Pkg().Path(), module)
	switch path {
	case "pkg/a2aprotocol":
		if fn.Name() == "Bind" {
			c.report(call.Pos(), "STORE001 confirm task ownership was recorded before returning a task")
		}
	case "pkg/accounting", "pkg/execution", "pkg/enforcement", "pkg/quotaplex", "pkg/egresscallout", "pkg/egresscallout/extproc":
		switch fn.Name() {
		case "Admit", "BeforeDispatch", "ClaimDispatch", "Observe", "Resource", "RecordProviderResource",
			"Enqueue", "Cancel", "BeginSettle", "CompleteSettle", "EnqueueTerminal", "ProcessTerminal", "Settle", "SettleTerminal",
			"SettleTerminalWithModelVersion", "MarkUnknown", "Finish", "Complete", "Abort":
			c.report(call.Pos(), fmt.Sprintf("QUOTA002 handle the error from %s.%s before continuing", path, fn.Name()))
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
			c.report(call.Pos(), fmt.Sprintf("STORE001 handle the durable write error from %s.%s", path, fn.Name()))
		}
	}
}

func (c *checker) arguments(call *ast.CallExpr) {
	fn := c.callee(call)
	if fn == nil || fn.Pkg() == nil || !strings.HasPrefix(fn.Pkg().Path(), module) {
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
