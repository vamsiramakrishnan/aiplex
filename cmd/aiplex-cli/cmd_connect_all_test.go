package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/harness"
)

// connectAllTwoClients makes claude-code and gemini-cli detected and returns
// their config files.
func connectAllTwoClients(t *testing.T, home string) []string {
	t.Helper()
	paths := []string{filepath.Join(home, ".claude.json"), filepath.Join(home, ".gemini", "settings.json")}
	for _, p := range paths {
		connectAllWrite(t, p, "{}")
	}
	return paths
}

func connectAllWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// connectAllUnwritten checks that no client file changed and no backup was made.
// A write command may still create an empty ~/.aiplex when it loads the config.
func connectAllUnwritten(t *testing.T, home string, paths []string) {
	t.Helper()
	for _, p := range paths {
		if b, err := os.ReadFile(p); err != nil || string(b) != "{}" {
			t.Errorf("%s changed: %q %v", p, b, err)
		}
	}
	if _, err := os.Stat(harness.BackupRoot(home)); !os.IsNotExist(err) {
		t.Errorf("unexpected backup directory: %v", err)
	}
}

func connectAllUntouched(t *testing.T, home string, paths []string) {
	t.Helper()
	connectAllUnwritten(t, home, paths)
	if _, err := os.Stat(filepath.Join(home, ".aiplex")); !os.IsNotExist(err) {
		t.Errorf("unexpected ~/.aiplex: %v", err)
	}
}

func TestConnectAllDryRunPlansEveryDetectedClient(t *testing.T) {
	home := discoveryEnv(t)
	plans := discoveryServer(t, oneVisibleAP)
	paths := connectAllTwoClients(t, home)
	for _, args := range [][]string{{"connect", "--all", "--dry-run"}, {"connect", "ide", "--all", "--dry-run"}} {
		out, errs, err := runCLI(t, args...)
		if err != nil {
			t.Fatal(out, errs, err)
		}
		for _, want := range []string{"Client: claude-code  Access point: ide", "Client: gemini-cli  Access point: ide", "Dry run: nothing was written."} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: missing %q:\n%s", args, want, out)
			}
		}
	}
	if plans.Load() != 4 {
		t.Errorf("connect requests = %d, want 4", plans.Load())
	}
	connectAllUntouched(t, home, paths)
}

func TestConnectAllRefusesWithoutClients(t *testing.T) {
	discoveryEnv(t)
	plans := discoveryServer(t, oneVisibleAP)
	out, errs, err := runCLI(t, "connect", "ide", "--all", "--dry-run")
	if exitCodeOf(err) != exitUsage || !strings.Contains(errs, "no supported client detected") || plans.Load() != 0 {
		t.Fatal(out, errs, err)
	}
}

func TestConnectAllRefusesBadFlags(t *testing.T) {
	home := discoveryEnv(t)
	plans := discoveryServer(t, oneVisibleAP)
	paths := connectAllTwoClients(t, home)
	for _, c := range []struct {
		want string
		args []string
	}{
		{"exactly one of", []string{"ide"}},
		{"exactly one of", []string{"ide", "--dry-run", "--write"}},
		{"--check cannot be combined", []string{"ide", "--dry-run", "--check"}},
		{"--undo", []string{"--dry-run", "--undo"}},
		{"--group", []string{"ide", "--dry-run", "--group", "interns"}},
		{"--client", []string{"ide", "--dry-run", "--client", "codex"}},
		{"--model", []string{"ide", "--dry-run", "--model", "m"}},
		{"--file", []string{"ide", "--dry-run", "--file", "x.toml"}},
		{"--auth", []string{"ide", "--dry-run", "--auth", "key"}},
		{"--audience", []string{"ide", "--dry-run", "--audience", "a"}},
		{"--with-skills", []string{"ide", "--dry-run", "--with-skills"}},
		{"--request-id", []string{"ide", "--check", "--request-id", "req-0123456789abcdef"}},
		{"cannot be empty", []string{"", "--dry-run"}},
		{"explicit access point", []string{"--dry-run", "--yes"}},
	} {
		out, errs, err := runCLI(t, append([]string{"connect", "--all"}, c.args...)...)
		output = "table"
		if exitCodeOf(err) != exitUsage || !strings.Contains(errs, c.want) {
			t.Errorf("%v: want %q, got %s %s %v", c.args, c.want, out, errs, err)
		}
	}
	if plans.Load() != 0 {
		t.Errorf("connect requests = %d, want 0", plans.Load())
	}
	connectAllUntouched(t, home, paths)
}

func TestConnectAllOnePlanErrorFailsAll(t *testing.T) {
	home := discoveryEnv(t)
	discoveryServer(t, oneVisibleAP)
	paths := connectAllTwoClients(t, home)
	connectAllWrite(t, paths[1], "{not json")
	out, errs, err := runCLI(t, "connect", "ide", "--all", "--dry-run")
	if err == nil || !strings.HasPrefix(err.Error(), "gemini-cli: ") || strings.Contains(out, "Dry run") || strings.Contains(out, "Client:") {
		t.Fatal(out, errs, err)
	}
}

func TestConnectAllRefusesTwoClientsOnOneFile(t *testing.T) {
	home := discoveryEnv(t)
	discoveryServer(t, oneVisibleAP)
	paths := connectAllTwoClients(t, home)
	if err := os.Remove(paths[1]); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(paths[0], paths[1]); err != nil {
		t.Skip(err)
	}
	out, errs, err := runCLI(t, "connect", "ide", "--all", "--dry-run")
	if exitCodeOf(err) != exitConflict || !strings.Contains(errs, "both change") || strings.Contains(out, "Dry run") {
		t.Fatal(out, errs, err)
	}
}

// connectAllConfigured detects two clients and writes each with the
// single-client writer, so both are current.
func connectAllConfigured(t *testing.T) []string {
	t.Helper()
	home := discoveryEnv(t)
	discoveryServer(t, oneVisibleAP)
	paths := connectAllTwoClients(t, home)
	for _, id := range []string{"claude-code", "gemini-cli"} {
		if out, errs, err := runCLI(t, "connect", "ide", "--client", id, "--write", "--yes"); err != nil {
			t.Fatal(id, out, errs, err)
		}
	}
	return paths
}

func TestConnectAllCheckCurrentExitsZero(t *testing.T) {
	connectAllConfigured(t)
	out, errs, err := runCLI(t, "connect", "ide", "--all", "--check")
	if err != nil {
		t.Fatal(out, errs, err)
	}
	for _, want := range []string{"claude-code via ide · client files", "gemini-cli via ide · client files", "unchanged"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "state: current") != 2 {
		t.Errorf("want two current clients:\n%s", out)
	}
}

func TestConnectAllCheckDriftExitsConflict(t *testing.T) {
	paths := connectAllConfigured(t)
	connectAllWrite(t, paths[1], geminiJSON)
	for _, format := range []string{"table", "json", "yaml"} {
		out, errs, err := runCLI(t, "connect", "ide", "--all", "--check", "-o", format)
		output = "table"
		if exitCodeOf(err) != exitConflict || !strings.HasSuffix(err.Error(), "cannot be verified: gemini-cli") {
			t.Fatal(format, out, errs, err)
		}
		if !strings.Contains(out, "current") || !strings.Contains(out, "changes_required") {
			t.Errorf("%s: want one current and one drifted client:\n%s", format, out)
		}
		assertNoMarkers(t, "stdout", out)
		assertNoMarkers(t, "stderr", errs)
	}
	if b, err := os.ReadFile(paths[1]); err != nil || string(b) != geminiJSON {
		t.Errorf("check changed the drifted file: %v", err)
	}
}

func TestConnectAllCheckManualIsNotCurrent(t *testing.T) {
	home := discoveryEnv(t)
	url, _ := byStub(t)
	t.Setenv("AIPLEX_URL", url)
	// Branchyard on PATH outside a project has no file to verify.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "by"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	out, errs, err := runCLI(t, "connect", "local", "--all", "--check")
	if exitCodeOf(err) != exitConflict || !strings.Contains(out, "state: manual") || !strings.HasSuffix(err.Error(), ": branchyard") {
		t.Fatal(out, errs, err)
	}
	connectAllUntouched(t, home, nil)
}

func TestConnectAllDryRunJSONHasNoContents(t *testing.T) {
	home := discoveryEnv(t)
	discoveryServer(t, oneVisibleAP)
	paths := connectAllTwoClients(t, home)
	out, errs, err := runCLI(t, "connect", "ide", "--all", "--dry-run", "-o", "json")
	if err != nil {
		t.Fatal(out, errs, err)
	}
	var report struct {
		AccessPoint string         `json:"access_point"`
		Clients     []clientReport `json:"clients"`
	}
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&report); err != nil {
		t.Fatal(err, out)
	}
	if report.AccessPoint != "ide" || len(report.Clients) != 2 || report.Clients[0].Client != "claude-code" || report.Clients[1].Client != "gemini-cli" {
		t.Fatalf("report: %+v", report)
	}
	for _, c := range report.Clients {
		if c.State != "changes_required" || len(c.Files) == 0 {
			t.Errorf("client: %+v", c)
		}
	}
	for _, leak := range []string{"https://g/ap/ide", "mcpServers", "Dry run"} {
		if strings.Contains(out, leak) {
			t.Errorf("report carries file contents (%q):\n%s", leak, out)
		}
	}
	connectAllUntouched(t, home, paths)
}

func TestConnectAllWriteThenCheckIsCurrent(t *testing.T) {
	home := discoveryEnv(t)
	discoveryServer(t, oneVisibleAP)
	connectAllTwoClients(t, home)
	out, errs, err := runCLI(t, "connect", "ide", "--all", "--write", "--yes")
	if err != nil {
		t.Fatal(out, errs, err)
	}
	for _, want := range []string{"claude-code: Wrote ", "gemini-cli: Wrote ", "Undo: aiplex connect --undo --client claude-code", "Undo: aiplex connect --undo --client gemini-cli"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if out, errs, err = runCLI(t, "connect", "ide", "--all", "--check"); err != nil {
		t.Fatal(out, errs, err)
	}
	out, errs, err = runCLI(t, "connect", "ide", "--all", "--write")
	if err != nil || !strings.Contains(out, "Nothing to change.") || strings.Contains(out, "Wrote ") {
		t.Fatal("second write needs no confirmation:", out, errs, err)
	}
}

func TestConnectAllWriteNeedsYesWithoutTerminal(t *testing.T) {
	home := discoveryEnv(t)
	discoveryServer(t, oneVisibleAP)
	paths := connectAllTwoClients(t, home)
	out, errs, err := runCLI(t, "connect", "ide", "--all", "--write")
	if exitCodeOf(err) != exitUsage || !strings.Contains(errs, "for claude-code, gemini-cli via ide") || strings.Contains(out, "Wrote ") {
		t.Fatal(out, errs, err)
	}
	connectAllUnwritten(t, home, paths)
}

func TestConnectAllWriteYesNeedsAccessPoint(t *testing.T) {
	home := discoveryEnv(t)
	plans := discoveryServer(t, oneVisibleAP)
	paths := connectAllTwoClients(t, home)
	out, errs, err := runCLI(t, "connect", "--all", "--write", "--yes")
	if exitCodeOf(err) != exitUsage || !strings.Contains(errs, "explicit access point") || plans.Load() != 0 {
		t.Fatal(out, errs, err)
	}
	connectAllUntouched(t, home, paths)
}

func TestConnectAllWritePlanErrorWritesNothing(t *testing.T) {
	home := discoveryEnv(t)
	discoveryServer(t, oneVisibleAP)
	paths := connectAllTwoClients(t, home)
	connectAllWrite(t, paths[1], "{not json")
	out, errs, err := runCLI(t, "connect", "ide", "--all", "--write", "--yes")
	if err == nil || !strings.HasPrefix(err.Error(), "gemini-cli: ") {
		t.Fatal(out, errs, err)
	}
	connectAllUnwritten(t, home, paths[:1])
}

func TestConnectAllWriteUndoPerClient(t *testing.T) {
	home := discoveryEnv(t)
	discoveryServer(t, oneVisibleAP)
	paths := connectAllTwoClients(t, home)
	if out, errs, err := runCLI(t, "connect", "ide", "--all", "--write", "--yes"); err != nil {
		t.Fatal(out, errs, err)
	}
	gemini, err := os.ReadFile(paths[1])
	if err != nil {
		t.Fatal(err)
	}
	if out, errs, err := runCLI(t, "connect", "--undo", "--client", "claude-code", "--yes"); err != nil {
		t.Fatal(out, errs, err)
	}
	if b, err := os.ReadFile(paths[0]); err != nil || string(b) != "{}" {
		t.Errorf("claude-code not restored: %q %v", b, err)
	}
	if b, err := os.ReadFile(paths[1]); err != nil || string(b) != string(gemini) {
		t.Errorf("gemini-cli changed by the other client's undo: %v", err)
	}
}

func TestConnectAllWriteStopsAtFirstFailure(t *testing.T) {
	dir := t.TempDir()
	plan := func(id, onDisk, previewed string) clientPlan {
		path := filepath.Join(dir, id)
		connectAllWrite(t, path, onDisk)
		change := harness.Change{Path: path, Existed: true, Before: []byte(previewed), After: []byte("new"), Mode: 0o600}
		return clientPlan{ID: id, Plan: &harness.Plan{Changes: []harness.Change{change}}}
	}
	plans := []clientPlan{plan("first", "a", "a"), plan("second", "edited", "a"), plan("third", "a", "a")}
	root := filepath.Join(dir, "backups")
	written, err := applyAll(root, "ide", plans)
	var ce *cliError
	if written != nil || !errors.As(err, &ce) || ce.code != exitError || !strings.HasPrefix(ce.msg, "second: ") {
		t.Fatal(written, err)
	}
	hints := strings.Join(ce.hints, "\n")
	for _, want := range []string{"aiplex connect --undo --client first", root} {
		if !strings.Contains(hints, want) {
			t.Errorf("missing %q:\n%s", want, hints)
		}
	}
	// second failed before any backup, so undo would restore an older one.
	if strings.Contains(hints, "--undo --client second") {
		t.Errorf("undo offered without a backup:\n%s", hints)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "third")); err != nil || string(b) != "a" {
		t.Errorf("third was written after a failure: %q %v", b, err)
	}
}

func TestConnectAllWritePartialClientGetsUndo(t *testing.T) {
	dir := t.TempDir()
	// The second path is under the first, so it passes the preview check and
	// fails only after the first file is written.
	first := filepath.Join(dir, "first")
	changes := []harness.Change{
		{Path: first, After: []byte("new"), Mode: 0o600},
		{Path: filepath.Join(first, "second"), After: []byte("new"), Mode: 0o600},
	}
	plans := []clientPlan{{ID: "ide", Plan: &harness.Plan{Changes: changes}}}
	_, err := applyAll(filepath.Join(dir, "backups"), "ide", plans)
	var ce *cliError
	if !errors.As(err, &ce) {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(first); err != nil || string(b) != "new" {
		t.Fatalf("first file not written: %q %v", b, err)
	}
	hints := strings.Join(ce.hints, "\n")
	if want := "aiplex connect --undo --client ide"; !strings.Contains(hints, want) {
		t.Errorf("missing %q:\n%s", want, hints)
	}
}

func TestConnectAllWriteRefusesMachineOutput(t *testing.T) {
	home := discoveryEnv(t)
	plans := discoveryServer(t, oneVisibleAP)
	paths := connectAllTwoClients(t, home)
	for _, format := range []string{"json", "yaml"} {
		out, errs, err := runCLI(t, "connect", "ide", "--all", "--write", "--yes", "-o", format)
		output = "table"
		if exitCodeOf(err) != exitUsage || !strings.Contains(errs, "--write prints a diff") {
			t.Fatal(out, errs, err)
		}
	}
	if plans.Load() != 0 {
		t.Errorf("connect requests = %d, want 0", plans.Load())
	}
	connectAllUntouched(t, home, paths)
}
