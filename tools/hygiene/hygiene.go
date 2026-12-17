// Package hygiene implements repository-wide static checks for test hygiene
// (no new fixed time.Sleep calls or wall-clock time.Now reads in tests, and no
// swallowed store write errors) and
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
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Baseline records the upper-bound ratchet counts in tools/hygiene/baseline.json.
// Counts may only fall; introducing a new sleep, wall-clock read in a test,
// swallowed store error, or swallowed Finish error fails CI.
type Baseline struct {
	TestSleeps            int `json:"test_sleeps"`
	TestTimeNows          int `json:"test_time_nows"`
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
	TestTimeNows          []Finding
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
	".claude":      true, // local agent worktrees are copies of the repository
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

// Scan walks Go source files under repoRoot and counts time.Sleep calls and
// time.Now references (calls or function values) in *_test.go files, and bare `_ = ...` discarded store write errors in non-test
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
			scanTestFile(fset, file, rel, &rep)
			return nil
		}
		scanNonTestFile(fset, file, rel, &rep)
		return nil
	})
	if err != nil {
		return Report{}, err
	}
	sortFindings(rep.TestSleeps)
	sortFindings(rep.TestTimeNows)
	sortFindings(rep.SwallowedStoreErrors)
	sortFindings(rep.SwallowedFinishErrors)
	return rep, nil
}

func scanTestFile(fset *token.FileSet, file *ast.File, rel string, rep *Report) {
	timeAliases := importAliases(file, "time")
	if len(timeAliases) == 0 {
		return
	}
	ast.Inspect(file, func(n ast.Node) bool {
		// time.Now, called or passed as a clock, reads the wall clock; tests
		// should inject a fixed or fake clock instead.
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Now" {
			if id, ok := sel.X.(*ast.Ident); ok && timeAliases[id.Name] {
				pos := fset.Position(sel.Pos())
				rep.TestTimeNows = append(rep.TestTimeNows, Finding{File: rel, Line: pos.Line, Detail: id.Name + ".Now"})
			}
			return true
		}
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

func scanNonTestFile(fset *token.FileSet, file *ast.File, rel string, rep *Report) {
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			scanSwallowedAssign(fset, node, rel, rep)
		case *ast.ExprStmt:
			if sel, ok := selectorCall(node.X); ok && sel.Sel.Name == "Finish" {
				pos := fset.Position(node.Pos())
				rep.SwallowedFinishErrors = append(rep.SwallowedFinishErrors, Finding{
					File:   rel,
					Line:   pos.Line,
					Detail: "Finish",
				})
			}
		case *ast.DeferStmt:
			if sel, ok := selectorCall(node.Call); ok && sel.Sel.Name == "Finish" {
				pos := fset.Position(node.Pos())
				rep.SwallowedFinishErrors = append(rep.SwallowedFinishErrors, Finding{
					File:   rel,
					Line:   pos.Line,
					Detail: "defer Finish",
				})
			}
		}
		return true
	})
}

func selectorCall(expr ast.Expr) (*ast.SelectorExpr, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok || call == nil {
		return nil, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return sel, ok
}

func scanSwallowedAssign(fset *token.FileSet, node *ast.AssignStmt, rel string, rep *Report) {
	if node.Tok != token.ASSIGN || len(node.Rhs) != 1 || len(node.Lhs) == 0 {
		return
	}
	for _, lhs := range node.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok || id.Name != "_" {
			return
		}
	}
	sel, ok := selectorCall(node.Rhs[0])
	if !ok {
		return
	}
	pos := fset.Position(node.Pos())
	if sel.Sel.Name == "Finish" {
		rep.SwallowedFinishErrors = append(rep.SwallowedFinishErrors, Finding{
			File:   rel,
			Line:   pos.Line,
			Detail: "Finish",
		})
	}
	if storeWriteMethods[sel.Sel.Name] && looksLikeStoreReceiver(sel.X) {
		rep.SwallowedStoreErrors = append(rep.SwallowedStoreErrors, Finding{
			File:   rel,
			Line:   pos.Line,
			Detail: sel.Sel.Name,
		})
	}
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
	if len(rep.TestTimeNows) > base.TestTimeNows {
		errs = append(errs, fmt.Sprintf("test_time_nows grew from baseline %d to %d (inject a fixed clock instead of time.Now in tests)", base.TestTimeNows, len(rep.TestTimeNows)))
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

// PkgInternalAllowlistEntry documents one non-test file under pkg/ permitted
// to import a specific internal/ package.
type PkgInternalAllowlistEntry struct {
	Path   string `json:"path"`
	Import string `json:"import"`
	Reason string `json:"reason"`
}

// PkgInternalAllowlist is the JSON shape of tools/hygiene/pkg_internal_allowlist.json.
type PkgInternalAllowlist struct {
	Allowlist []PkgInternalAllowlistEntry `json:"allowlist"`
}

// PkgInternalImport identifies an actual non-test pkg/ -> internal/ import edge.
type PkgInternalImport struct {
	Path   string
	Import string
}

// ScanPkgInternalImporters walks <repoRoot>/pkg for non-test Go files and
// returns sorted (path, internal-import) pairs.
func ScanPkgInternalImporters(repoRoot string) ([]PkgInternalImport, error) {
	pkgRoot := filepath.Join(repoRoot, "pkg")
	if _, err := os.Stat(pkgRoot); os.IsNotExist(err) {
		return nil, nil
	}
	const internalPrefix = "github.com/vamsiramakrishnan/aiplex/internal/"
	var edges []PkgInternalImport
	fset := token.NewFileSet()

	err := filepath.WalkDir(pkgRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != pkgRoot && skipDirs[d.Name()] {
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
			if err == nil && strings.HasPrefix(p, internalPrefix) {
				edges = append(edges, PkgInternalImport{Path: rel, Import: p})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].Path != edges[j].Path {
			return edges[i].Path < edges[j].Path
		}
		return edges[i].Import < edges[j].Import
	})
	return edges, nil
}

// CheckPkgInternalAllowlist verifies that every non-test pkg/ -> internal/
// import matches allowlistPath (failing on unauthorized imports or stale entries).
func CheckPkgInternalAllowlist(repoRoot, allowlistPath string) ([]PkgInternalAllowlistEntry, error) {
	raw, err := os.ReadFile(allowlistPath)
	if err != nil {
		return nil, fmt.Errorf("read allowlist %s: %w", allowlistPath, err)
	}
	var cfg PkgInternalAllowlist
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse allowlist %s: %w", allowlistPath, err)
	}

	type edgeKey struct{ Path, Import string }
	allowed := make(map[edgeKey]string, len(cfg.Allowlist))
	var errs []string
	for _, entry := range cfg.Allowlist {
		p := filepath.ToSlash(strings.TrimSpace(entry.Path))
		imp := strings.TrimSpace(entry.Import)
		if p == "" || imp == "" {
			errs = append(errs, "allowlist entry is missing path or import")
			continue
		}
		if strings.TrimSpace(entry.Reason) == "" {
			errs = append(errs, fmt.Sprintf("allowlist entry %s -> %s is missing a reason", p, imp))
		}
		k := edgeKey{p, imp}
		if _, dup := allowed[k]; dup {
			errs = append(errs, fmt.Sprintf("duplicate allowlist entry %s -> %s", p, imp))
		}
		allowed[k] = entry.Reason
	}

	actualList, err := ScanPkgInternalImporters(repoRoot)
	if err != nil {
		return nil, err
	}
	actual := make(map[edgeKey]bool, len(actualList))
	for _, e := range actualList {
		k := edgeKey(e)
		actual[k] = true
		if _, ok := allowed[k]; !ok {
			errs = append(errs, fmt.Sprintf("unauthorized pkg -> internal import in %s: %s", e.Path, e.Import))
		}
	}
	for k := range allowed {
		if !actual[k] {
			errs = append(errs, fmt.Sprintf("stale pkg -> internal allowlist entry (%s -> %s); shrink the allowlist", k.Path, k.Import))
		}
	}

	if len(errs) > 0 {
		sort.Strings(errs)
		return cfg.Allowlist, fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return cfg.Allowlist, nil
}

var (
	workflowUsesPattern = regexp.MustCompile(`uses:\s*([^\s#]+)`)
	pinnedSHAPattern    = regexp.MustCompile(`@[0-9a-f]{40}$`)
	pinnedDigestPattern = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
)

// CheckWorkflowActionPinning ensures every external GitHub Action in
// .github/workflows/*.yml is pinned to a 40-character hexadecimal commit SHA.
func CheckWorkflowActionPinning(repoRoot string) error {
	wfDir := filepath.Join(repoRoot, ".github", "workflows")
	entries, err := os.ReadDir(wfDir)
	if err != nil {
		return fmt.Errorf("read workflows %s: %w", wfDir, err)
	}
	var errs []string
	for _, entry := range entries {
		if entry.IsDir() || (!strings.HasSuffix(entry.Name(), ".yml") && !strings.HasSuffix(entry.Name(), ".yaml")) {
			continue
		}
		rel := filepath.ToSlash(filepath.Join(".github", "workflows", entry.Name()))
		raw, err := os.ReadFile(filepath.Join(wfDir, entry.Name()))
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "#") {
				continue
			}
			m := workflowUsesPattern.FindStringSubmatch(trimmed)
			if m == nil {
				continue
			}
			ref := strings.Trim(m[1], `"'`)
			if strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "docker://") {
				continue
			}
			if !pinnedSHAPattern.MatchString(ref) {
				errs = append(errs, fmt.Sprintf("%s:%d: unpinned action %q (must pin 40-hex commit SHA)", rel, i+1, ref))
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return nil
}

// CheckDockerfileDigestPinning verifies every Dockerfile FROM instruction
// (other than scratch or prior stage aliases) pins an @sha256:<64-hex> digest.
func CheckDockerfileDigestPinning(repoRoot string) error {
	var errs []string
	ignoreDirs := map[string]bool{".git": true, ".claude": true, "vendor": true, "node_modules": true, "target": true, "bin": true, "dist": true}
	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != repoRoot && ignoreDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasPrefix(name, "Dockerfile") && !strings.HasSuffix(name, ".Dockerfile") {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		stages := map[string]bool{}
		for i, line := range strings.Split(string(raw), "\n") {
			fields := strings.Fields(strings.TrimSpace(line))
			if len(fields) < 2 || !strings.EqualFold(fields[0], "FROM") {
				continue
			}
			img := ""
			for j := 1; j < len(fields); j++ {
				if strings.HasPrefix(fields[j], "--") {
					continue
				}
				img = fields[j]
				for k := j + 1; k+1 < len(fields); k++ {
					if strings.EqualFold(fields[k], "AS") {
						stages[strings.ToLower(fields[k+1])] = true
					}
				}
				break
			}
			if img == "" || strings.EqualFold(img, "scratch") || stages[strings.ToLower(img)] {
				continue
			}
			if !pinnedDigestPattern.MatchString(img) {
				errs = append(errs, fmt.Sprintf("%s:%d: unpinned FROM %q (must pin @sha256:<digest>)", rel, i+1, img))
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return nil
}
