package hygiene

import (
	"encoding/json"
	"fmt"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Test sizes (CONTRIBUTING.md, "Test sizes"):
//
//   - small: no network listener, no subprocess, no real time;
//   - medium: loopback listeners only (httptest, internal/testutil/upstream);
//   - large: real binaries, subprocesses or external services. Large tests
//     carry the e2e build tag so `go test ./...` never runs them.
//
// The checkable part is enforced here: every test file under tests/e2e
// carries the e2e tag, and a test file that imports os/exec (it starts a
// subprocess) carries the e2e tag unless it is listed in
// test_size_baseline.json. That list may only shrink.

// TestSizeBaseline is the JSON shape of tools/hygiene/test_size_baseline.json.
type TestSizeBaseline struct {
	UntaggedSubprocessTests []TestSizeEntry `json:"untagged_subprocess_tests"`
}

// TestSizeEntry is one test file allowed to start subprocesses without the
// e2e tag, with the reason it is not (yet) a large test.
type TestSizeEntry struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// TestSizeReport lists the size violations found by ScanTestSizes.
type TestSizeReport struct {
	// UntaggedE2E are test files under tests/e2e without the e2e tag.
	UntaggedE2E []string
	// UntaggedSubprocess are test files importing os/exec without the e2e tag.
	UntaggedSubprocess []string
}

// requiresTag reports whether a file's build constraint can only be satisfied
// with tag set.
func requiresTag(expr constraint.Expr, tag string) bool {
	if expr == nil {
		return false
	}
	return !expr.Eval(func(t string) bool { return t != tag })
}

func buildConstraint(fset *token.FileSet, path string) (constraint.Expr, []string, error) {
	file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return nil, nil, err
	}
	var imports []string
	for _, imp := range file.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err == nil {
			imports = append(imports, p)
		}
	}
	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}
		for _, c := range group.List {
			if constraint.IsGoBuild(c.Text) {
				expr, err := constraint.Parse(c.Text)
				if err != nil {
					return nil, nil, err
				}
				return expr, imports, nil
			}
		}
	}
	return nil, imports, nil
}

// ScanTestSizes walks the repository's Go test files for size violations.
func ScanTestSizes(repoRoot string) (TestSizeReport, error) {
	var rep TestSizeReport
	fset := token.NewFileSet()
	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != repoRoot && (skipDirs[d.Name()] || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		expr, imports, err := buildConstraint(fset, path)
		if err != nil {
			return fmt.Errorf("parse %s: %w", rel, err)
		}
		if requiresTag(expr, "e2e") {
			return nil
		}
		if strings.HasPrefix(rel, "tests/e2e/") {
			rep.UntaggedE2E = append(rep.UntaggedE2E, rel)
		}
		for _, p := range imports {
			if p == "os/exec" {
				rep.UntaggedSubprocess = append(rep.UntaggedSubprocess, rel)
				break
			}
		}
		return nil
	})
	sort.Strings(rep.UntaggedE2E)
	sort.Strings(rep.UntaggedSubprocess)
	return rep, err
}

// CheckTestSizes fails on an untagged tests/e2e file, on an untagged
// subprocess test missing from the baseline, and on a stale baseline entry.
func CheckTestSizes(repoRoot, baselinePath string) (TestSizeReport, error) {
	raw, err := os.ReadFile(baselinePath)
	if err != nil {
		return TestSizeReport{}, fmt.Errorf("read %s: %w", baselinePath, err)
	}
	var base TestSizeBaseline
	if err := json.Unmarshal(raw, &base); err != nil {
		return TestSizeReport{}, fmt.Errorf("parse %s: %w", baselinePath, err)
	}
	rep, err := ScanTestSizes(repoRoot)
	if err != nil {
		return rep, err
	}
	var errs []string
	for _, p := range rep.UntaggedE2E {
		errs = append(errs, fmt.Sprintf("%s is a large test (tests/e2e) without `//go:build e2e`", p))
	}
	allowed := make(map[string]bool)
	for _, e := range base.UntaggedSubprocessTests {
		if strings.TrimSpace(e.Reason) == "" {
			errs = append(errs, fmt.Sprintf("test size baseline entry %s is missing a reason", e.Path))
		}
		if allowed[e.Path] {
			errs = append(errs, fmt.Sprintf("duplicate test size baseline entry %s", e.Path))
		}
		allowed[e.Path] = true
	}
	actual := make(map[string]bool)
	for _, p := range rep.UntaggedSubprocess {
		actual[p] = true
		if !allowed[p] {
			errs = append(errs, fmt.Sprintf("%s starts subprocesses (imports os/exec), so it is a large test: add `//go:build e2e` or move it under tests/e2e", p))
		}
	}
	for p := range allowed {
		if !actual[p] {
			errs = append(errs, fmt.Sprintf("stale test size baseline entry %s no longer starts untagged subprocesses; shrink test_size_baseline.json", p))
		}
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return rep, fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return rep, nil
}
