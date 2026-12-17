// Command plexlint checks AIPlex invariants using the compiler's package graph.
//
// It runs in two ways:
//
//   - tools/plexlint/check.sh [-sarif out.sarif] [package patterns] pipes
//     `go list -export -json` into plexlint, which type-checks production files
//     from compiler export data and prints `file:line:col: RULE message` lines
//     followed by a summary. CI and tools/analyze.py read this output.
//   - With package patterns or as a vet tool it is a go/analysis multichecker:
//     `go vet -vettool=$(command -v plexlint) ./...`, or
//     `plexlint -fix ./...` to apply suggested fixes.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/tools/go/analysis/multichecker"

	"github.com/vamsiramakrishnan/aiplex/tools/plexlint/analyzers"
)

const module = analyzers.Module

func inModule(path string) bool { return analyzers.InModule(path) }

type listedPackage struct {
	ImportPath, Dir, Export string
	CompiledGoFiles         []string
	DepOnly, Incomplete     bool
}

func main() {
	sarif, ok := listMode(os.Args[1:])
	if !ok {
		multichecker.Main(analyzers.All()...)
		return
	}
	if err := checkTo(os.Stdin, os.Stderr, sarif); err != nil {
		fmt.Fprintln(os.Stderr, "plexlint:", err)
		os.Exit(1)
	}
}

// listMode reports whether the arguments select the go list pipeline (no
// arguments, or only -sarif FILE) and returns the SARIF path, if any.
func listMode(args []string) (string, bool) {
	if len(args) == 0 {
		return "", true
	}
	fs := flag.NewFlagSet("plexlint", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sarif := fs.String("sarif", "", "")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *sarif == "" {
		return "", false
	}
	return *sarif, true
}

func check(in io.Reader, out io.Writer) error { return checkTo(in, out, "") }

func checkTo(in io.Reader, out io.Writer, sarifPath string) error {
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	exports := make(map[string]string)
	var targets []listedPackage
	dec := json.NewDecoder(in)
	for {
		var p listedPackage
		err := dec.Decode(&p)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if p.Incomplete || p.ImportPath == "" {
			return fmt.Errorf("incomplete package %q", p.ImportPath)
		}
		exports[p.ImportPath] = p.Export
		if !p.DepOnly && inModule(p.ImportPath) && len(p.CompiledGoFiles) != 0 {
			targets = append(targets, p)
		}
	}
	if len(targets) == 0 {
		return fmt.Errorf("no AIPlex production packages selected")
	}
	fset := token.NewFileSet()
	cfg := types.Config{Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		if exports[path] == "" {
			return nil, fmt.Errorf("no compiler export data for %q", path)
		}
		return os.Open(exports[path])
	})}
	var all []diagnostic
	for _, p := range targets {
		var files []*ast.File
		for _, name := range p.CompiledGoFiles {
			if !filepath.IsAbs(name) {
				name = filepath.Join(p.Dir, name)
			}
			rel, err := filepath.Rel(root, name)
			if err != nil {
				return err
			}
			file, err := parser.ParseFile(fset, rel, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			files = append(files, file)
		}
		found, err := run(fset, cfg, p.ImportPath, files)
		if err != nil {
			return err
		}
		all = append(all, found...)
	}
	for _, d := range all {
		if err == nil {
			_, err = fmt.Fprintf(out, "%s: %s\n", fset.PositionFor(d.Pos, false), d.Message)
		}
	}
	if err != nil {
		return err
	}
	if sarifPath != "" {
		if err := writeSARIF(sarifPath, fset, all); err != nil {
			return err
		}
	}
	if len(all) != 0 {
		return fmt.Errorf("%d findings in %d packages", len(all), len(targets))
	}
	_, err = fmt.Fprintf(out, "plexlint: checked %d production packages\n", len(targets))
	return err
}

// analyze type-checks one package and reports each finding's position and
// message, in source traversal order.
func analyze(fset *token.FileSet, cfg types.Config, path string, files []*ast.File, report func(token.Pos, string)) error {
	found, err := run(fset, cfg, path, files)
	if err != nil {
		return err
	}
	for _, d := range found {
		report(d.Pos, d.Message)
	}
	return nil
}
