// Package guides gives tests the documentation that people edit, so that they
// can hold its commands, routes, settings and numbers to the product.
package guides

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

// A dated report describes the release it was written for.
var dated = regexp.MustCompile(`-\d{4}-\d{2}-\d{2}\.md$`)

// notEdited are checked where they are made. The usage formats quote the fields
// of providers.
var notEdited = []string{"docs-site/docs/library", "docs-site/docs/reference/cli", "docs/reference/usage-formats"}

// Pages returns the text of every guide by its path in the repository.
func Pages(t testing.TB) map[string]string {
	t.Helper()
	pages := map[string]string{}
	repository := os.DirFS(root(t))
	for _, dir := range []string{"README.md", "docs", "docs-site/docs", "deploy", "examples", "integrations"} {
		err := fs.WalkDir(repository, dir, func(path string, d fs.DirEntry, err error) error {
			switch ext := filepath.Ext(path); {
			case err != nil:
				return err
			case d.IsDir() && (d.Name() == "node_modules" || slices.Contains(notEdited, path)):
				return fs.SkipDir
			case d.IsDir() || ext != ".md" && ext != ".mdx" || dated.MatchString(path):
				return nil
			}
			text, err := fs.ReadFile(repository, path)
			pages[path] = string(text)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(pages) < 100 {
		t.Fatalf("found %d guides; the documentation moved", len(pages))
	}
	return pages
}

// root returns the directory of the module that the test belongs to.
func root(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	for err == nil {
		if _, err = os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		if parent := filepath.Dir(dir); parent != dir {
			dir, err = parent, nil
		}
	}
	t.Fatal(err)
	return ""
}
