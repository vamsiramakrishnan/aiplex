package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// A refusal added to prepare or to ModelExecutionPreparer instead of plan or
// modelInvocation would be invisible to simulations.
func TestAdmissionRefusesOnlyWhereSimulationsLook(t *testing.T) {
	for file, name := range map[string]string{"quota_host_service.go": "prepare", "quota_host_model.go": "ModelExecutionPreparer"} {
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name {
				continue
			}
			found = true
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if assign, ok := n.(*ast.AssignStmt); ok && len(assign.Lhs) == 1 {
					if id, ok := assign.Lhs[0].(*ast.Ident); ok && id.Name == "authorize" {
						return false // checks of the last moment before dispatch
					}
				}
				if call, ok := n.(*ast.CallExpr); ok {
					if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "quotaStatus" {
						t.Errorf("%s refuses in %s: move it to plan or modelInvocation", file, name)
					}
				}
				return true
			})
		}
		if !found {
			t.Errorf("%s has no %s", file, name)
		}
	}
}
