// Command plexlint checks AIPlex invariants using the compiler's package graph.
// Run tools/plexlint/check.sh [package patterns] from the checkout.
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
	"strings"
)

const module = "github.com/vamsiramakrishnan/aiplex/"

func inModule(path string) bool {
	return path == strings.TrimSuffix(module, "/") || strings.HasPrefix(path, module)
}

type listedPackage struct {
	ImportPath, Dir, Export string
	CompiledGoFiles         []string
	DepOnly, Incomplete     bool
}

func main() {
	if err := check(os.Stdin, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "plexlint:", err)
		os.Exit(1)
	}
}

func check(in io.Reader, out io.Writer) error {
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
	count := 0
	report := func(pos token.Pos, message string) {
		if err == nil {
			_, err = fmt.Fprintf(out, "%s: %s\n", fset.PositionFor(pos, false), message)
		}
		count++
	}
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
		if err := analyze(fset, cfg, p.ImportPath, files, report); err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	if count != 0 {
		return fmt.Errorf("%d findings in %d packages", count, len(targets))
	}
	_, err = fmt.Fprintf(out, "plexlint: checked %d production packages\n", len(targets))
	return err
}
