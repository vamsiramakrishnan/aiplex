package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Detection reports evidence of a client, never a claim that it is installed,
// signed in or using a given provider. No executable is started or file read.
type Detection struct {
	ID          string `json:"id"`
	Command     string `json:"command"`
	OnPath      bool   `json:"on_path"`
	ConfigFound bool   `json:"config_found"`
	Scope       string `json:"scope"`
}

func codexPath(o Options) string {
	dir := os.Getenv("CODEX_HOME")
	if dir == "" {
		dir = filepath.Join(o.Home, ".codex")
	}
	return filepath.Join(dir, "config.toml")
}

func geminiPath(o Options) string {
	root := o.Home
	if o.scope() == "project" {
		root = o.Cwd
	}
	return filepath.Join(root, ".gemini", "settings.json")
}

func antigravityPath(o Options) string {
	if o.scope() == "project" {
		return filepath.Join(o.Cwd, ".agents", "mcp_config.json")
	}
	return filepath.Join(o.Home, ".gemini", "config", "mcp_config.json")
}

func claudeFiles(o Options) []string {
	settings, mcp := claudeCodePaths(o, strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")))
	return []string{settings, mcp}
}

func codexFiles(o Options) []string       { return []string{codexPath(o)} }
func geminiFiles(o Options) []string      { return []string{geminiPath(o)} }
func antigravityFiles(o Options) []string { return []string{antigravityPath(o)} }
func branchyardFiles(o Options) []string {
	if o.scope() == "user" {
		return []string{BranchyardUserConfigPath(o.Home)}
	}
	return []string{filepath.Join(o.Cwd, BranchyardFile)}
}

// Discover uses the same destinations as the writers. Keep ambiguous or
// unreadable paths from turning a partial scan into a single automatic choice.
func Discover(home, cwd, scope string, onPath func(string) bool) ([]Detection, error) {
	o := Options{Home: home, Cwd: cwd, Scope: scope}
	if err := o.validate(); err != nil {
		return nil, err
	}
	result := make([]Detection, 0, len(writableTargets))
	for _, t := range writableTargets {
		o.Scope = scope
		if t.ID == "codex" && scope == "project" {
			continue
		}
		if t.ID == "branchyard" && scope == "" {
			o.Scope = "project"
			if cwd == "" {
				return nil, fmt.Errorf("cannot inspect the Branchyard project without a working directory")
			}
		}
		d := Detection{ID: t.ID, Command: t.command, OnPath: onPath(t.command), Scope: o.scope()}
		for _, file := range t.paths(o) {
			info, err := os.Stat(file)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("inspect %s configuration: %w", t.ID, err)
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("expected a regular %s configuration file at %s", t.ID, file)
			}
			d.ConfigFound = true
		}
		result = append(result, d)
	}
	return result, nil
}
