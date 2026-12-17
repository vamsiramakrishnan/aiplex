package hygiene

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTestSizeRatchet(t *testing.T) {
	t.Parallel()
	rep, err := CheckTestSizes(filepath.Join("..", ".."), "test_size_baseline.json")
	if err != nil {
		t.Fatalf("test size check failed:\n%v", err)
	}
	t.Logf("untagged subprocess tests: %d (may only fall)", len(rep.UntaggedSubprocess))
}

func TestTestSizeFailsOnPlantedViolations(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("tests/e2e/ok_test.go", "//go:build e2e\n\npackage e2e\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n")
	write("tests/e2e/untagged_test.go", "package e2e\n")
	write("pkg/a/sub_test.go", "package a\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n")
	write("pkg/a/linux_test.go", "//go:build linux && !e2e\n\npackage a\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n")
	write("pkg/a/tagged_test.go", "//go:build e2e && linux\n\npackage a\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n")
	write("pkg/a/either_test.go", "//go:build e2e || linux\n\npackage a\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n")
	write("pkg/a/testdata/x_test.go", "package x\n\nimport \"os/exec\"\n")
	write("pkg/a/prod.go", "package a\n\nimport \"os/exec\"\n\nvar _ = exec.Command\n")
	write("baseline.json", `{"untagged_subprocess_tests":[{"path":"pkg/a/linux_test.go","reason":"r"},{"path":"pkg/gone_test.go","reason":"r"}]}`)

	rep, err := CheckTestSizes(root, filepath.Join(root, "baseline.json"))
	if err == nil {
		t.Fatal("planted violations passed")
	}
	for _, want := range []string{
		"tests/e2e/untagged_test.go is a large test",
		"pkg/a/sub_test.go starts subprocesses",
		"pkg/a/either_test.go starts subprocesses",
		"stale test size baseline entry pkg/gone_test.go",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
	for _, unwanted := range []string{"ok_test.go", "pkg/a/tagged_test.go", "testdata", "prod.go", "linux_test.go starts"} {
		if strings.Contains(err.Error(), unwanted) {
			t.Errorf("unexpected %q in:\n%v", unwanted, err)
		}
	}
	if len(rep.UntaggedSubprocess) != 3 {
		t.Errorf("untagged subprocess tests: %v", rep.UntaggedSubprocess)
	}
}
