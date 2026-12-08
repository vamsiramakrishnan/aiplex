// Package hygiene implements repository-wide static checks for test hygiene
// (no new fixed time.Sleep calls in tests or swallowed store write errors) and
// a shrinking allowlist of first-party non-test os/exec imports.
package hygiene

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Baseline records the upper-bound ratchet counts in tools/hygiene/baseline.json.
// Counts may only fall; introducing a new sleep, swallowed store error, or
// swallowed Finish error fails CI.
type Baseline struct {
	TestSleeps            int `json:"test_sleeps"`
	SwallowedStoreErrors  int `json:"swallowed_store_errors"`
	SwallowedFinishErrors int `json:"swallowed_finish_errors"`
}

// Finding identifies a single file:line hygiene hit.
type Finding struct {
	File   string
	Line   int
	Detail string
}

// Report holds the findings from Scan.
type Report struct {
	TestSleeps            []Finding
	SwallowedStoreErrors  []Finding
	SwallowedFinishErrors []Finding
}

// ExecAllowlistEntry documents one first-party non-test file permitted to
// import os/exec.
type ExecAllowlistEntry struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ExecAllowlist is the JSON shape of tools/hygiene/exec_allowlist.json.
type ExecAllowlist struct {
	Allowlist []ExecAllowlistEntry `json:"allowlist"`
}

var skipDirs = map[string]bool{
	".git":         true,
	"vendor":       true,
	"node_modules": true,
	"console":      true,
	"docs-site":    true,
	"authz":        true,
	"formal":       true,
	"bin":          true,
	"dist":         true,
}

var storeWriteMethods = map[string]bool{
	"Put":                      true,
	"Append":                   true,
	"Create":                   true,
	"Update":                   true,
	"Delete":                   true,
	"Upsert":                   true,
	"Save":                     true,
	"AppendUsage":              true,
	"AppendAudit":              true,
	"AppendPolicyDenial":       true,
	"AppendOperatorAudit":      true,
	"QuarantineExecutionEvent": true,
	"UpsertExecutionRun":       true,
}

// Scan walks Go source files under repoRoot and counts time.Sleep calls in
// *_test.go files and bare `_ = ...` discarded store write errors in non-test
// Go files.
func Scan(repoRoot string) (Report, error) {
	var rep Report
	fset := token.NewFileSet()

	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != repoRoot && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", rel, err)
		}

		if strings.HasSuffix(d.Name(), "_test.go") {
			timeAliases := importAliases(file, "time")
			if len(timeAliases) > 0 {
				ast.Inspect(file, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "Sleep" {
						return true
					}
					if id, ok := sel.X.(*ast.Ident); ok && timeAliases[id.Name] {
						pos := fset.Position(call.Pos())
						rep.TestSleeps = append(rep.TestSleeps, Finding{
							File:   rel,
							Line:   pos.Line,
							Detail: id.Name + ".Sleep",
						})
					}
					return true
				})
			}
			return nil
		}

		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.AssignStmt:
				if node.Tok != token.ASSIGN || len(node.Rhs) != 1 || len(node.Lhs) == 0 {
					return true
				}
				for _, lhs := range node.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok || id.Name != "_" {
						return true
					}
				}
				call, ok := node.Rhs[0].(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if sel.Sel.Name == "Finish" {
					pos := fset.Position(node.Pos())
					rep.SwallowedFinishErrors = append(rep.SwallowedFinishErrors, Finding{
						File:   rel,
						Line:   pos.Line,
						Detail: "Finish",
					})
				}
				if storeWriteMethods[sel.Sel.Name] && looksLikeStoreReceiver(sel.X) {
					pos := fset.Position(node.Pos())
					rep.SwallowedStoreErrors = append(rep.SwallowedStoreErrors, Finding{
						File:   rel,
						Line:   pos.Line,
						Detail: sel.Sel.Name,
					})
				}
			case *ast.ExprStmt:
				call, ok := node.X.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if ok && sel.Sel.Name == "Finish" {
					pos := fset.Position(node.Pos())
					rep.SwallowedFinishErrors = append(rep.SwallowedFinishErrors, Finding{
						File:   rel,
						Line:   pos.Line,
						Detail: "Finish",
					})
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		return Report{}, err
	}
	sortFindings(rep.TestSleeps)
	sortFindings(rep.SwallowedStoreErrors)
	sortFindings(rep.SwallowedFinishErrors)
	return rep, nil
}

func importAliases(file *ast.File, target string) map[string]bool {
	aliases := map[string]bool{}
	for _, imp := range file.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != target {
			continue
		}
		if imp.Name != nil {
			if imp.Name.Name != "_" && imp.Name.Name != "." {
				aliases[imp.Name.Name] = true
			}
		} else {
			aliases[filepath.Base(target)] = true
		}
	}
	return aliases
}

func looksLikeStoreReceiver(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return isStoreName(e.Name)
	case *ast.SelectorExpr:
		return isStoreName(e.Sel.Name) || looksLikeStoreReceiver(e.X)
	case *ast.CallExpr:
		return looksLikeStoreReceiver(e.Fun)
	}
	return false
}

func isStoreName(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "store", "ledger", "resources", "feedback", "audit", "db", "tx":
		return true
	}
	return strings.HasSuffix(lower, "store") || strings.HasSuffix(lower, "ledger")
}

func sortFindings(fs []Finding) {
	sort.Slice(fs, func(i, j int) bool {
		if fs[i].File != fs[j].File {
			return fs[i].File < fs[j].File
		}
		return fs[i].Line < fs[j].Line
	})
}

// CheckBaseline compares Scan(repoRoot) against the committed baseline JSON and
// returns an error if either count exceeds the baseline.
func CheckBaseline(repoRoot, baselinePath string) (Report, Baseline, error) {
	raw, err := os.ReadFile(baselinePath)
	if err != nil {
		return Report{}, Baseline{}, fmt.Errorf("read baseline %s: %w", baselinePath, err)
	}
	var base Baseline
	if err := json.Unmarshal(raw, &base); err != nil {
		return Report{}, Baseline{}, fmt.Errorf("parse baseline %s: %w", baselinePath, err)
	}
	rep, err := Scan(repoRoot)
	if err != nil {
		return Report{}, base, err
	}
	var errs []string
	if len(rep.TestSleeps) > base.TestSleeps {
		errs = append(errs, fmt.Sprintf("test_sleeps grew from baseline %d to %d (use internal/testutil/wait instead of time.Sleep)", base.TestSleeps, len(rep.TestSleeps)))
	}
	if len(rep.SwallowedStoreErrors) > base.SwallowedStoreErrors {
		errs = append(errs, fmt.Sprintf("swallowed_store_errors grew from baseline %d to %d", base.SwallowedStoreErrors, len(rep.SwallowedStoreErrors)))
	}
	if len(rep.SwallowedFinishErrors) > base.SwallowedFinishErrors {
		errs = append(errs, fmt.Sprintf("swallowed_finish_errors grew from baseline %d to %d", base.SwallowedFinishErrors, len(rep.SwallowedFinishErrors)))
	}
	if len(errs) > 0 {
		return rep, base, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return rep, base, nil
}

// CheckFileComplexity parses path and verifies every top-level function stays
// within maxCyclo cyclomatic complexity and maxLines line length.
func CheckFileComplexity(path string, maxCyclo, maxLines int) error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	var violations []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		lines := fset.Position(fn.End()).Line - fset.Position(fn.Pos()).Line + 1
		cyclo := funcCyclomaticComplexity(fn)
		if maxCyclo > 0 && cyclo > maxCyclo {
			violations = append(violations, fmt.Sprintf("%s: cyclomatic complexity %d > %d", fn.Name.Name, cyclo, maxCyclo))
		}
		if maxLines > 0 && lines > maxLines {
			violations = append(violations, fmt.Sprintf("%s: line count %d > %d", fn.Name.Name, lines, maxLines))
		}
	}
	if len(violations) > 0 {
		sort.Strings(violations)
		return fmt.Errorf("%s exceeds complexity bounds:\n%s", path, strings.Join(violations, "\n"))
	}
	return nil
}

func funcCyclomaticComplexity(fn *ast.FuncDecl) int {
	complexity := 1
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt:
			complexity++
		case *ast.CaseClause:
			if len(node.List) > 0 {
				complexity++
			}
		case *ast.CommClause:
			if node.Comm != nil {
				complexity++
			}
		case *ast.BinaryExpr:
			if node.Op == token.LAND || node.Op == token.LOR {
				complexity++
			}
		}
		return true
	})
	return complexity
}

// ScanExecImporters parses every first-party, non-test .go file under repoRoot
// using parser.ImportsOnly and returns the sorted relative paths importing
// "os/exec".
func ScanExecImporters(repoRoot string) ([]string, error) {
	var importers []string
	fset := token.NewFileSet()

	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != repoRoot && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return fmt.Errorf("parse imports %s: %w", rel, err)
		}
		for _, imp := range file.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err == nil && p == "os/exec" {
				importers = append(importers, rel)
				break
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(importers)
	return importers, nil
}

// CheckExecAllowlist verifies that the exact set of first-party non-test files
// importing "os/exec" matches allowlistPath (failing on any unlisted importer
// or stale allowlist entry), and that every entry has a non-empty reason.
func CheckExecAllowlist(repoRoot, allowlistPath string) ([]ExecAllowlistEntry, error) {
	raw, err := os.ReadFile(allowlistPath)
	if err != nil {
		return nil, fmt.Errorf("read allowlist %s: %w", allowlistPath, err)
	}
	var cfg ExecAllowlist
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse allowlist %s: %w", allowlistPath, err)
	}

	allowed := make(map[string]string, len(cfg.Allowlist))
	var errs []string
	for _, entry := range cfg.Allowlist {
		p := filepath.ToSlash(strings.TrimSpace(entry.Path))
		if p == "" {
			errs = append(errs, "allowlist contains empty path")
			continue
		}
		if strings.TrimSpace(entry.Reason) == "" {
			errs = append(errs, fmt.Sprintf("allowlist entry %s is missing a reason", p))
		}
		if _, dup := allowed[p]; dup {
			errs = append(errs, fmt.Sprintf("duplicate allowlist entry %s", p))
		}
		allowed[p] = entry.Reason
	}

	actualList, err := ScanExecImporters(repoRoot)
	if err != nil {
		return nil, err
	}
	actual := make(map[string]bool, len(actualList))
	for _, p := range actualList {
		actual[p] = true
		if _, ok := allowed[p]; !ok {
			errs = append(errs, fmt.Sprintf("unauthorized first-party os/exec import in %s", p))
		}
	}
	for p := range allowed {
		if !actual[p] {
			errs = append(errs, fmt.Sprintf("stale os/exec allowlist entry %s no longer imports os/exec; shrink the allowlist", p))
		}
	}

	if len(errs) > 0 {
		sort.Strings(errs)
		return cfg.Allowlist, fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return cfg.Allowlist, nil
}
