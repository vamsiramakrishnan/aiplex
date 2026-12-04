package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestApplyRefusesStalePreviewBeforeWritingAnyFile(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "first.json")
	second := filepath.Join(dir, "second.json")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	changes := []Change{
		{Path: first, Existed: true, Before: []byte("before"), After: []byte("after"), Mode: 0o600},
		{Path: second, Existed: true, Before: []byte("before"), After: []byte("after"), Mode: 0o600},
	}
	if err := os.WriteFile(second, []byte("edited while confirmation was open"), 0o600); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "backups")
	_, err := Apply(backup, "claude-code", "local", changes, time.Now())
	if err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("stale preview was not refused: %v", err)
	}
	if got := read(t, first); got != "before" {
		t.Fatalf("an earlier file was partly applied: %q", got)
	}
	if got := read(t, second); got != "edited while confirmation was open" {
		t.Fatalf("concurrent edits were overwritten: %q", got)
	}
	if _, err := os.Stat(backup); !os.IsNotExist(err) {
		t.Fatalf("a stale plan created a backup: %v", err)
	}
}

func TestApplyRefusesFileCreatedAfterPreview(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	change := Change{Path: path, After: []byte("aiplex configuration"), Mode: 0o600}
	if err := os.WriteFile(path, []byte("new user configuration"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(filepath.Join(dir, "backups"), "codex", "local", []Change{change}, time.Now()); err == nil {
		t.Fatal("file created since preview was overwritten")
	}
	if got := read(t, path); got != "new user configuration" {
		t.Fatalf("got %q", got)
	}
}

func TestApplyUndoRefusesFileEditedAfterPreview(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	change := Change{Path: path, Existed: true, Before: []byte("original"), After: []byte("aiplex configuration"), Mode: 0o600}
	backup, err := Apply(filepath.Join(dir, "backups"), "codex", "local", []Change{change}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, manifest, err := LatestBackup(filepath.Join(dir, "backups"), "codex")
	if err != nil {
		t.Fatal(err)
	}
	changes, err := PlanUndo(backup, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("edited while undo confirmation was open"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ApplyUndo(backup, manifest, changes); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("stale undo preview was not refused: %v", err)
	}
	if manifest.Undone {
		t.Fatal("refused undo was marked complete")
	}
	if got := read(t, path); got != "edited while undo confirmation was open" {
		t.Fatalf("concurrent edit was lost: %q", got)
	}
}

func TestApplyUndoPreservesPreviewModeWhenRestoringOriginalMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	change := Change{Path: path, Existed: true, Before: []byte("original"), After: []byte("aiplex configuration"), Mode: 0o600}
	backup, err := Apply(filepath.Join(dir, "backups"), "codex", "local", []Change{change}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	_, manifest, err := LatestBackup(filepath.Join(dir, "backups"), "codex")
	if err != nil {
		t.Fatal(err)
	}
	changes, err := PlanUndo(backup, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyUndo(backup, manifest, changes); err != nil {
		t.Fatalf("preview was current; restoring original permissions must succeed: %v", err)
	}
	if got := read(t, path); got != "original" {
		t.Fatalf("contents not restored: %q", got)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("original permissions not restored: info=%v err=%v", info, err)
	}
}
