package versionlockstep

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersionLockstep(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join("..", "..")
	ver, err := Check(repoRoot, Options{
		GitHubRef:     os.Getenv("GITHUB_REF"),
		GitHubRefType: os.Getenv("GITHUB_REF_TYPE"),
		GitHubRefName: os.Getenv("GITHUB_REF_NAME"),
	})
	if err != nil {
		t.Fatalf("version lockstep failed: %v", err)
	}
	// The quickstart downloads a release asset. An older chart can silently
	// ignore verifier settings even when all component versions agree.
	guide, err := os.ReadFile(filepath.Join(repoRoot, "docs", "kubernetes.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, shell, ok := strings.Cut(string(guide), "```bash\n")
	install, _, closed := strings.Cut(shell, "\n```")
	if !ok || !closed || !strings.Contains("\n"+install+"\n", "\nversion="+ver+"\n") {
		t.Fatalf("set version=%s in the docs/kubernetes.md chart download example", ver)
	}
	t.Logf("version lockstep verified: %s", ver)
}

func writeFixtureRepo(t *testing.T, chartVer, appVer, consoleVer, cargoVer, changelog string) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("deploy/helm/aiplex/Chart.yaml", "apiVersion: v2\nname: aiplex\nversion: "+chartVer+"\nappVersion: \""+appVer+"\"\n")
	mustWrite("console/package.json", `{"name":"aiplex-console","version":"`+consoleVer+`"}`+"\n")
	mustWrite("authz/Cargo.toml", "[package]\nname = \"aiplex-authz\"\nversion = \""+cargoVer+"\"\n\n[dependencies]\naxum = \"0.8\"\n")
	mustWrite("CHANGELOG.md", changelog)
	return dir
}

func TestVersionLockstepChecksTagAndDrift(t *testing.T) {
	t.Parallel()

	cl := "# Changelog\n\n## [Unreleased]\n\n## [0.2.0] - 2026-12-06\n\n- Release.\n"

	// Matching manifests + matching tag passes.
	dir := writeFixtureRepo(t, "0.2.0", "0.2.0", "0.2.0", "0.2.0", cl)
	if ver, err := Check(dir, Options{GitHubRefName: "v0.2.0"}); err != nil || ver != "0.2.0" {
		t.Fatalf("matching tag failed: ver=%q err=%v", ver, err)
	}

	// Branch ref in CI does not fail on branch name.
	if _, err := Check(dir, Options{GitHubRef: "refs/heads/main", GitHubRefType: "branch", GitHubRefName: "main"}); err != nil {
		t.Fatalf("branch ref failed unexpectedly: %v", err)
	}

	// Mismatched tag fails.
	if _, err := Check(dir, Options{GitHubRef: "refs/tags/v0.3.0", GitHubRefType: "tag", GitHubRefName: "v0.3.0"}); err == nil || !strings.Contains(err.Error(), "release tag mismatch") {
		t.Fatalf("expected tag mismatch error, got %v", err)
	}

	// Missing CHANGELOG heading fails.
	dirMissingCL := writeFixtureRepo(t, "0.2.0", "0.2.0", "0.2.0", "0.2.0", "# Changelog\n\n## [Unreleased]\n")
	if _, err := Check(dirMissingCL, Options{}); err == nil || !strings.Contains(err.Error(), "CHANGELOG.md") {
		t.Fatalf("expected CHANGELOG error, got %v", err)
	}

	// Drifted Cargo.toml fails.
	dirDrift := writeFixtureRepo(t, "0.2.0", "0.2.0", "0.2.0", "0.1.0", cl)
	if _, err := Check(dirDrift, Options{}); err == nil || !strings.Contains(err.Error(), "Cargo.toml") {
		t.Fatalf("expected Cargo.toml mismatch error, got %v", err)
	}

	// Drifted Chart appVersion fails.
	dirAppDrift := writeFixtureRepo(t, "0.2.0", "0.1.0", "0.2.0", "0.2.0", cl)
	if _, err := Check(dirAppDrift, Options{}); err == nil || !strings.Contains(err.Error(), "appVersion") {
		t.Fatalf("expected appVersion mismatch error, got %v", err)
	}
}
