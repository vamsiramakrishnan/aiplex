package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"

	"golang.org/x/tools/go/analysis"

	"github.com/vamsiramakrishnan/aiplex/tools/plexlint/analyzers"
)

// diagnostic is a reported finding with the rule that produced it.
type diagnostic struct {
	analysis.Diagnostic
	Rule string
}

// run type-checks one package and runs every rule analyzer over it through a
// minimal analysis driver: the shared Findings pass first, then each rule.
// Diagnostics come back in the order of the shared traversal, which is the
// order the go/parser implementation printed them in.
func run(fset *token.FileSet, cfg types.Config, path string, files []*ast.File) ([]diagnostic, error) {
	info := &types.Info{
		Types:        make(map[ast.Expr]types.TypeAndValue),
		Instances:    make(map[*ast.Ident]types.Instance),
		Defs:         make(map[*ast.Ident]types.Object),
		Uses:         make(map[*ast.Ident]types.Object),
		Implicits:    make(map[ast.Node]types.Object),
		Selections:   make(map[*ast.SelectorExpr]*types.Selection),
		Scopes:       make(map[ast.Node]*types.Scope),
		FileVersions: make(map[*ast.File]string),
	}
	pkg, err := cfg.Check(path, fset, files, info)
	if err != nil {
		return nil, err
	}
	results := make(map[*analysis.Analyzer]any)
	newPass := func(a *analysis.Analyzer, report func(analysis.Diagnostic)) *analysis.Pass {
		return &analysis.Pass{
			Analyzer:          a,
			Fset:              fset,
			Files:             files,
			Pkg:               pkg,
			TypesInfo:         info,
			TypesSizes:        types.SizesFor("gc", "amd64"),
			ResultOf:          results,
			Report:            report,
			ReadFile:          os.ReadFile,
			ImportObjectFact:  func(types.Object, analysis.Fact) bool { return false },
			ExportObjectFact:  func(types.Object, analysis.Fact) {},
			ImportPackageFact: func(*types.Package, analysis.Fact) bool { return false },
			ExportPackageFact: func(analysis.Fact) {},
			AllObjectFacts:    func() []analysis.ObjectFact { return nil },
			AllPackageFacts:   func() []analysis.PackageFact { return nil },
		}
	}
	findings, err := analyzers.Findings.Run(newPass(analyzers.Findings, func(analysis.Diagnostic) {}))
	if err != nil {
		return nil, err
	}
	results[analyzers.Findings] = findings

	type key struct {
		pos     token.Pos
		message string
	}
	reported := make(map[key][]diagnostic)
	for _, rule := range analyzers.Rules {
		a := rule.Analyzer
		if _, err := a.Run(newPass(a, func(d analysis.Diagnostic) {
			k := key{d.Pos, d.Message}
			reported[k] = append(reported[k], diagnostic{d, rule.ID})
		})); err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
	}
	var out []diagnostic
	for _, f := range findings.([]analyzers.Finding) {
		k := key{f.Pos, f.Message}
		if len(reported[k]) == 0 {
			return nil, fmt.Errorf("finding %s at %s has no analyzer", f.Rule, fset.Position(f.Pos))
		}
		out = append(out, reported[k][0])
		reported[k] = reported[k][1:]
	}
	for k, rest := range reported {
		if len(rest) != 0 {
			return nil, fmt.Errorf("analyzer reported %q outside the shared traversal", k.message)
		}
	}
	return out, nil
}
