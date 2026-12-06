package quotaplex

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestEveryDenialReasonConstantIsMapped(t *testing.T) {
	t.Parallel()

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "reasons.go", nil, 0)
	if err != nil {
		t.Fatalf("parse reasons.go: %v", err)
	}

	nonDenial := map[string]bool{
		"ReasonAllowed":        true,
		"ReasonAborted":        true,
		"ReasonSettled":        true,
		"ReasonSettledOverrun": true,
	}

	declared := map[string]string{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if !strings.HasPrefix(name.Name, "Reason") || nonDenial[name.Name] {
					continue
				}
				if i >= len(vs.Values) {
					t.Fatalf("constant %s has no explicit literal value", name.Name)
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("constant %s is not a string literal", name.Name)
				}
				val, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("unquote %s: %v", name.Name, err)
				}
				declared[name.Name] = val
			}
		}
	}

	if len(declared) == 0 {
		t.Fatal("found no denial Reason* constants in reasons.go")
	}

	validCategories := map[ReasonCategory]bool{
		CategoryFunding:      true,
		CategoryBudget:       true,
		CategoryRate:         true,
		CategoryConcurrency:  true,
		CategoryMembership:   true,
		CategoryUnknownCost:  true,
		CategoryMeter:        true,
		CategoryPolicy:       true,
		CategoryOrganization: true,
		CategoryLoan:         true,
	}

	seenValues := map[string]bool{}
	for constName, val := range declared {
		info, ok := LookupDenialReason(val)
		if !ok {
			t.Errorf("denial constant %s (%q) is missing from denialReasons map", constName, val)
			continue
		}
		if info.Reason != val {
			t.Errorf("%s: info.Reason=%q, want %q", constName, info.Reason, val)
		}
		if !validCategories[info.Category] {
			t.Errorf("%s: invalid category %q", constName, info.Category)
		}
		if info.HTTPStatus != http.StatusForbidden && info.HTTPStatus != http.StatusTooManyRequests {
			t.Errorf("%s: unexpected HTTP status %d", constName, info.HTTPStatus)
		}
		if wantCode := "QUOTA_" + strings.ToUpper(val); info.WireCode != wantCode {
			t.Errorf("%s: WireCode=%q, want %q", constName, info.WireCode, wantCode)
		}
		if wantRPC := "quota_" + val; info.RPCReason != wantRPC {
			t.Errorf("%s: RPCReason=%q, want %q", constName, info.RPCReason, wantRPC)
		}
		if got, ok := LookupRPCReason(info.RPCReason); !ok || got != info {
			t.Errorf("%s: LookupRPCReason(%q) = (%+v, %v), want %+v", constName, info.RPCReason, got, ok, info)
		}
		seenValues[val] = true
	}

	// Bidirectional check: no extra entries in denialReasons without a constant.
	for _, info := range AllDenialReasons() {
		if !seenValues[info.Reason] {
			t.Errorf("denialReasons contains unexported/undeclared reason %q", info.Reason)
		}
	}
}

func TestQuotaplexUsesConstantsForDenials(t *testing.T) {
	t.Parallel()

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read pkg/quotaplex: %v", err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "reasons.go" {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			ident, ok := call.Fun.(*ast.Ident)
			if !ok {
				return true
			}
			switch ident.Name {
			case "policyDenied", "drawDenied", "persistDenial", "persistDenialFor":
				if len(call.Args) > 0 {
					if lit, isLit := call.Args[0].(*ast.BasicLit); isLit {
						pos := fset.Position(lit.Pos())
						t.Errorf("%s:%d: %s uses bare string literal %s instead of a Reason* constant", filepath.Base(pos.Filename), pos.Line, ident.Name, lit.Value)
					}
				}
			}
			return true
		})
	}
}
