package hygiene

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBaselineRatchet(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..")
	rep, base, err := CheckBaseline(repoRoot, "baseline.json")
	if err != nil {
		t.Fatalf("hygiene baseline exceeded: %v\n  test_sleeps (%d/%d): %+v\n  test_time_nows (%d/%d)\n  swallowed_store_errors (%d/%d): %+v\n  swallowed_finish_errors (%d/%d): %+v",
			err,
			len(rep.TestSleeps), base.TestSleeps, rep.TestSleeps,
			len(rep.TestTimeNows), base.TestTimeNows,
			len(rep.SwallowedStoreErrors), base.SwallowedStoreErrors, rep.SwallowedStoreErrors,
			len(rep.SwallowedFinishErrors), base.SwallowedFinishErrors, rep.SwallowedFinishErrors,
		)
	}
	if len(rep.TestTimeNows) < base.TestTimeNows {
		t.Logf("test_time_nows fell to %d; lower test_time_nows in baseline.json to lock it in", len(rep.TestTimeNows))
	}
	t.Logf("hygiene counts within baseline: test_sleeps=%d/%d test_time_nows=%d/%d swallowed_store_errors=%d/%d swallowed_finish_errors=%d/%d",
		len(rep.TestSleeps), base.TestSleeps,
		len(rep.TestTimeNows), base.TestTimeNows,
		len(rep.SwallowedStoreErrors), base.SwallowedStoreErrors,
		len(rep.SwallowedFinishErrors), base.SwallowedFinishErrors,
	)
}

func TestExecImportAllowlist(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..")
	entries, err := CheckExecAllowlist(repoRoot, "exec_allowlist.json")
	if err != nil {
		t.Fatalf("os/exec allowlist check failed:\n%v", err)
	}

	// Verify that among files compiled into the Linux API server binary
	// (`GOOS=linux go list -deps -json ./cmd/aiplex-api`), ONLY
	// pkg/deployment/runner*.go directly import os/exec.
	// Note: pkg/mdm is imported by the API for MDM rendering, but its
	// os/exec files (pkg/mdm/*_darwin.go) carry `//go:build darwin` and are
	// excluded from Linux server builds.
	cmd := exec.Command("go", "list", "-deps", "-json", "./cmd/aiplex-api")
	cmd.Dir = repoRoot
	cmd.Env = append(os.Environ(), "GOOS=linux")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/aiplex-api: %v", err)
	}

	const modulePrefix = "github.com/vamsiramakrishnan/aiplex/"
	compiledAPIFiles := map[string]bool{}
	firstPartyExecPkgs := map[string]bool{}

	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg struct {
			ImportPath string   `json:"ImportPath"`
			GoFiles    []string `json:"GoFiles"`
			Imports    []string `json:"Imports"`
		}
		err := dec.Decode(&pkg)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("decode go list output: %v", err)
		}
		if !strings.HasPrefix(pkg.ImportPath, modulePrefix) {
			continue
		}
		relPkg := strings.TrimPrefix(pkg.ImportPath, modulePrefix)
		for _, f := range pkg.GoFiles {
			compiledAPIFiles[relPkg+"/"+f] = true
		}
		for _, imp := range pkg.Imports {
			if imp == "os/exec" {
				firstPartyExecPkgs[pkg.ImportPath] = true
			}
		}
	}

	for _, entry := range entries {
		if compiledAPIFiles[entry.Path] && !strings.HasPrefix(entry.Path, "pkg/deployment/runner") {
			t.Errorf("allowlisted os/exec importer %s is compiled into ./cmd/aiplex-api (only pkg/deployment/runner*.go is allowed)", entry.Path)
		}
	}
	for pkgPath := range firstPartyExecPkgs {
		if pkgPath != modulePrefix+"pkg/deployment" {
			t.Errorf("first-party package %s directly imports os/exec in ./cmd/aiplex-api dependency graph (only pkg/deployment is allowed)", pkgPath)
		}
	}
}

func TestBaselineFailsOnPlantedSleepAndSwallowedStoreError(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	basePath := filepath.Join(dir, "baseline.json")
	if err := os.WriteFile(basePath, []byte(`{"test_sleeps": 0, "swallowed_store_errors": 0}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Clean tree passes.
	if _, _, err := CheckBaseline(dir, basePath); err != nil {
		t.Fatalf("expected clean tree to pass baseline, got %v", err)
	}

	// Plant a fixed time.Sleep in a test file -> must fail.
	sleepFile := filepath.Join(dir, "sample_test.go")
	if err := os.WriteFile(sleepFile, []byte("package sample\nimport (\n\t\"testing\"\n\t\"time\"\n)\nfunc TestX(t *testing.T) { time.Sleep(time.Millisecond) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CheckBaseline(dir, basePath); err == nil || !strings.Contains(err.Error(), "test_sleeps") {
		t.Fatalf("expected planted time.Sleep to fail baseline, got %v", err)
	}
	if err := os.Remove(sleepFile); err != nil {
		t.Fatal(err)
	}

	// Plant a wall-clock read in a test file, as a call and as a clock value -> must fail.
	for _, body := range []string{"_ = time.Now()", "clock := time.Now; _ = clock"} {
		nowFile := filepath.Join(dir, "now_test.go")
		src := "package sample\nimport (\n\t\"testing\"\n\t\"time\"\n)\nfunc TestX(t *testing.T) { " + body + " }\n"
		if err := os.WriteFile(nowFile, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := CheckBaseline(dir, basePath); err == nil || !strings.Contains(err.Error(), "test_time_nows") {
			t.Fatalf("expected planted %q to fail baseline, got %v", body, err)
		}
		if err := os.Remove(nowFile); err != nil {
			t.Fatal(err)
		}
	}

	// Plant a swallowed store write error -> must fail.
	storeFile := filepath.Join(dir, "sample.go")
	if err := os.WriteFile(storeFile, []byte("package sample\ntype S struct{}\nfunc (S) Put() error { return nil }\nfunc f(store S) { _ = store.Put() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CheckBaseline(dir, basePath); err == nil || !strings.Contains(err.Error(), "swallowed_store_errors") {
		t.Fatalf("expected planted swallowed store error to fail baseline, got %v", err)
	}
	if err := os.Remove(storeFile); err != nil {
		t.Fatal(err)
	}

	// Plant a swallowed Finish error -> must fail.
	finishFile := filepath.Join(dir, "lease.go")
	if err := os.WriteFile(finishFile, []byte("package sample\ntype L struct{}\nfunc (L) Finish() error { return nil }\nfunc f(lease L) { _ = lease.Finish() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CheckBaseline(dir, basePath); err == nil || !strings.Contains(err.Error(), "swallowed_finish_errors") {
		t.Fatalf("expected planted swallowed Finish error to fail baseline, got %v", err)
	}
	if err := os.WriteFile(finishFile, []byte("package sample\ntype L struct{}\nfunc (L) Finish() error { return nil }\nfunc f(lease L) { defer lease.Finish() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CheckBaseline(dir, basePath); err == nil || !strings.Contains(err.Error(), "swallowed_finish_errors") {
		t.Fatalf("expected planted defer Finish error to fail baseline, got %v", err)
	}
}

func TestExecAllowlistFailsOnPlantedImport(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	allowPath := filepath.Join(dir, "exec_allowlist.json")
	if err := os.WriteFile(allowPath, []byte(`{"allowlist": []}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Clean tree passes.
	if _, err := CheckExecAllowlist(dir, allowPath); err != nil {
		t.Fatalf("expected clean tree to pass allowlist, got %v", err)
	}

	// Plant a first-party non-test os/exec import -> must fail.
	planted := filepath.Join(dir, "sneaky.go")
	if err := os.WriteFile(planted, []byte("package sample\nimport \"os/exec\"\nvar _ = exec.Command\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckExecAllowlist(dir, allowPath); err == nil || !strings.Contains(err.Error(), "sneaky.go") {
		t.Fatalf("expected planted os/exec import to fail allowlist, got %v", err)
	}
}

func TestCheckFileComplexityDetectsComplexOrLongFunctions(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	okPath := filepath.Join(dir, "ok.go")
	if err := os.WriteFile(okPath, []byte("package sample\nfunc ok(x int) int {\n\tif x > 0 {\n\t\treturn x\n\t}\n\treturn 0\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckFileComplexity(okPath, 5, 20); err != nil {
		t.Fatalf("expected simple function to pass complexity check, got %v", err)
	}

	badPath := filepath.Join(dir, "bad.go")
	if err := os.WriteFile(badPath, []byte("package sample\nfunc complexFn(a, b, c bool) int {\n\tif a && b || c {\n\t\treturn 1\n\t}\n\treturn 0\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckFileComplexity(badPath, 2, 20); err == nil || !strings.Contains(err.Error(), "complexFn") {
		t.Fatalf("expected CheckFileComplexity to reject complexFn, got %v", err)
	}
}

func checkNonTestGlobComplexity(t *testing.T, pattern string, maxCyclo, maxLines int) {
	t.Helper()

	matches, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatalf("glob %s: %v", pattern, err)
	}
	matched := 0
	for _, path := range matches {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		matched++
		if err := CheckFileComplexity(path, maxCyclo, maxLines); err != nil {
			t.Errorf("complexity ratchet failed for %s: %v", path, err)
		}
	}
	if matched == 0 {
		t.Fatalf("glob %s matched 0 non-test files", pattern)
	}
}

func TestServerComplexityRatchet(t *testing.T) {
	t.Parallel()

	pattern := filepath.Join("..", "..", "internal", "apiserver", "server*.go")
	checkNonTestGlobComplexity(t, pattern, 25, 120)
}

func TestConnectedComplexityRatchet(t *testing.T) {
	t.Parallel()

	pattern := filepath.Join("..", "..", "internal", "api", "connected*.go")
	checkNonTestGlobComplexity(t, pattern, 25, 120)
}

func TestPkgInternalImportAllowlist(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..")
	if _, err := CheckPkgInternalAllowlist(repoRoot, "pkg_internal_allowlist.json"); err != nil {
		t.Fatalf("pkg -> internal boundary check failed:\n%v", err)
	}
}

func TestPkgInternalAllowlistFailsOnPlantedImport(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	allowPath := filepath.Join(dir, "pkg_internal_allowlist.json")
	if err := os.WriteFile(allowPath, []byte(`{"allowlist": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckPkgInternalAllowlist(dir, allowPath); err != nil {
		t.Fatalf("expected clean tree to pass pkg -> internal check, got %v", err)
	}

	pkgDir := filepath.Join(dir, "pkg", "sample")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(pkgDir, "leak.go")
	if err := os.WriteFile(planted, []byte("package sample\nimport _ \"github.com/vamsiramakrishnan/aiplex/internal/auth\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckPkgInternalAllowlist(dir, allowPath); err == nil || !strings.Contains(err.Error(), "pkg/sample/leak.go") {
		t.Fatalf("expected planted pkg -> internal import to fail, got %v", err)
	}
}

func TestWorkflowActionsPinnedToSHAs(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..")
	if err := CheckWorkflowActionPinning(repoRoot); err != nil {
		t.Fatalf("workflow action pinning check failed:\n%v", err)
	}
}

func TestDockerfilesPinnedToDigests(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..")
	if err := CheckDockerfileDigestPinning(repoRoot); err != nil {
		t.Fatalf("dockerfile digest pinning check failed:\n%v", err)
	}
}
