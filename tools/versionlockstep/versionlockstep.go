// Package versionlockstep verifies that versioned deployment and component
// manifests stay in lockstep with each other, with CHANGELOG.md, and with
// release tags when GITHUB_REF_NAME identifies a release tag.
package versionlockstep

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Versions holds the parsed versions across all lockstepped files.
type Versions struct {
	ChartVersion    string
	ChartAppVersion string
	ConsoleVersion  string
	AuthzVersion    string
}

// Options configures optional release-tag checking (typically from GitHub
// Actions environment variables).
type Options struct {
	GitHubRef     string
	GitHubRefType string
	GitHubRefName string
}

// ReadVersions parses Chart.yaml, console/package.json, and authz/Cargo.toml
// under repoRoot.
func ReadVersions(repoRoot string) (Versions, error) {
	var out Versions

	chartBytes, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "helm", "aiplex", "Chart.yaml"))
	if err != nil {
		return out, fmt.Errorf("read Chart.yaml: %w", err)
	}
	var chart struct {
		Version    string `yaml:"version"`
		AppVersion string `yaml:"appVersion"`
	}
	if err := yaml.Unmarshal(chartBytes, &chart); err != nil {
		return out, fmt.Errorf("parse Chart.yaml: %w", err)
	}
	out.ChartVersion = strings.TrimSpace(chart.Version)
	out.ChartAppVersion = strings.TrimSpace(chart.AppVersion)

	pkgBytes, err := os.ReadFile(filepath.Join(repoRoot, "console", "package.json"))
	if err != nil {
		return out, fmt.Errorf("read console/package.json: %w", err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(pkgBytes, &pkg); err != nil {
		return out, fmt.Errorf("parse console/package.json: %w", err)
	}
	out.ConsoleVersion = strings.TrimSpace(pkg.Version)

	cargoVer, err := readCargoPackageVersion(filepath.Join(repoRoot, "authz", "Cargo.toml"))
	if err != nil {
		return out, err
	}
	out.AuthzVersion = cargoVer

	return out, nil
}

func readCargoPackageVersion(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	defer f.Close()

	inPackage := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inPackage = line == "[package]"
			continue
		}
		if !inPackage {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) != "version" {
			continue
		}
		val = strings.TrimSpace(val)
		if idx := strings.IndexByte(val, '#'); idx >= 0 {
			val = strings.TrimSpace(val[:idx])
		}
		val = strings.Trim(val, `"'`)
		if val != "" {
			return val, nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("scan %s: %w", path, err)
	}
	return "", fmt.Errorf("%s: missing [package] version", path)
}

// Check verifies that Chart.yaml (version and appVersion), console/package.json,
// and authz/Cargo.toml all agree, that CHANGELOG.md contains a dated heading
// for that version ("## [<version>] - YYYY-MM-DD"), and—when opts represents a
// release tag or bare GITHUB_REF_NAME override—that the stripped tag matches.
func Check(repoRoot string, opts Options) (string, error) {
	v, err := ReadVersions(repoRoot)
	if err != nil {
		return "", err
	}
	if v.ChartVersion == "" {
		return "", fmt.Errorf("deploy/helm/aiplex/Chart.yaml version is empty")
	}
	if v.ChartAppVersion != v.ChartVersion {
		return "", fmt.Errorf("version mismatch: Chart.yaml version=%q != appVersion=%q", v.ChartVersion, v.ChartAppVersion)
	}
	if v.ConsoleVersion != v.ChartVersion {
		return "", fmt.Errorf("version mismatch: console/package.json version=%q != Chart.yaml version=%q", v.ConsoleVersion, v.ChartVersion)
	}
	if v.AuthzVersion != v.ChartVersion {
		return "", fmt.Errorf("version mismatch: authz/Cargo.toml version=%q != Chart.yaml version=%q", v.AuthzVersion, v.ChartVersion)
	}

	version := v.ChartVersion

	if shouldCheckTag(opts) {
		tagVer := strings.TrimPrefix(strings.TrimSpace(opts.GitHubRefName), "v")
		if tagVer != version {
			return "", fmt.Errorf("release tag mismatch: GITHUB_REF_NAME=%q (stripped %q) != lockstep version %q", opts.GitHubRefName, tagVer, version)
		}
	}

	changelogPath := filepath.Join(repoRoot, "CHANGELOG.md")
	clBytes, err := os.ReadFile(changelogPath)
	if err != nil {
		return "", fmt.Errorf("read CHANGELOG.md: %w", err)
	}
	reHeading := regexp.MustCompile(`(?m)^## \[` + regexp.QuoteMeta(version) + `\] - \d{4}-\d{2}-\d{2}\s*$`)
	if !reHeading.Match(clBytes) {
		return "", fmt.Errorf("CHANGELOG.md is missing heading '## [%s] - YYYY-MM-DD'", version)
	}

	return version, nil
}

func shouldCheckTag(opts Options) bool {
	refName := strings.TrimSpace(opts.GitHubRefName)
	if refName == "" {
		return false
	}
	ref := strings.TrimSpace(opts.GitHubRef)
	refType := strings.TrimSpace(opts.GitHubRefType)
	if refType == "tag" || strings.HasPrefix(ref, "refs/tags/") {
		return true
	}
	if refType == "branch" || strings.HasPrefix(ref, "refs/heads/") || strings.HasPrefix(ref, "refs/pull/") {
		return false
	}
	// Bare GITHUB_REF_NAME set without branch/PR metadata (e.g. local or
	// direct release check).
	return true
}
