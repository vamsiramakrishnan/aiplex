package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A write changes two files. A crash can leave any prefix restored and
// the backup still active. Recovery must validate the entire set first.
func TestConnectInterruptedUndoAndRetry(t *testing.T) {
	dir := t.TempDir()
	root := BackupRoot(dir)
	settings := filepath.Join(dir, "settings.json")
	servers := filepath.Join(dir, "servers.json")
	original := []byte(`{"theme":"dark"}`)
	proposed := []byte(`{"theme":"dark","enabled":true}`)
	put := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(settings, original)
	changes := []Change{
		{Path: settings, Existed: true, Before: original, After: proposed, Mode: 0600},
		{Path: servers, After: proposed, Mode: 0600},
	}
	backup, err := Apply(root, "claude-code", "team", changes, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, m, err := LatestBackup(root, "claude-code")
	if err != nil {
		t.Fatal(err)
	}
	// First file restored before interruption. The retry's preview now
	// shows the first file unchanged, and the second as a removal.
	put(settings, original)
	resume, err := PlanUndo(backup, m)
	if err != nil {
		t.Fatal(err)
	}
	put(settings, []byte(`{"theme":"light"}`))
	if err := ApplyUndo(backup, m, resume); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("accepted stale restore set: %v", err)
	}
	if m.Undone || read(t, servers) != string(proposed) {
		t.Fatal("part of stale undo was published")
	}
	put(settings, original)
	resume, err = PlanUndo(backup, m)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyUndo(backup, m, resume); err != nil {
		t.Fatal(err)
	}
	if !m.Undone || read(t, settings) != string(original) {
		t.Fatal("retry did not complete")
	}
	if _, err := os.Stat(servers); !os.IsNotExist(err) {
		t.Fatalf("new file still present: %v", err)
	}
	if _, _, err := LatestBackup(root, "claude-code"); err == nil {
		t.Fatal("restored backup is still pending")
	}
}

func TestConnectCorruptBackupCannotReplaceClientSettings(t *testing.T) {
	home := t.TempDir()
	root := BackupRoot(home)
	path := filepath.Join(home, "config.toml")
	before := []byte("setting=true")
	after := []byte("setting=false")
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	change := Change{Path: path, Existed: true, Before: before, After: after, Mode: 0600}
	dir, err := Apply(root, "codex", "team", []Change{change}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, m, err := LatestBackup(root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, m.Files[0].Backup)
	if err := os.WriteFile(backup, []byte("setting="), 0600); err != nil {
		t.Fatal(err)
	}
	if plan, err := PlanUndo(dir, m); err == nil || len(plan) != 0 || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("bad backup accepted for restore: %v", err)
	}
	if m.Undone || read(t, path) != string(after) {
		t.Fatal("failed recovery changed state")
	}
}

func TestConnectPreflightIncludesUnchangedFiles(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "settings.json")
	servers := filepath.Join(home, "servers.json")
	initial := []byte("{}")
	changes := []Change{
		{Path: path, After: initial, Mode: 0600},
		{Path: servers, Before: initial, After: initial, Mode: 0600, Existed: true},
	}
	if err := os.WriteFile(servers, []byte(`{"edited":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if dir, err := Apply(BackupRoot(home), "claude-code", "team", changes, time.Now()); err == nil || dir != "" {
		t.Fatalf("stale plan created a backup or succeeded: %q %v", dir, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("part of a stale plan written: %v", err)
	}
}

// Freeze the v1.5.0 manifest and bytes independently of today's writer.
// A full destination for the completion marker must leave a retryable backup.
func TestConnectV150BackupUpgrade(t *testing.T) {
	home := t.TempDir()
	root := BackupRoot(home)
	dir := filepath.Join(root, "20261204T120000.000000Z-codex")
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "config.toml")
	marker := filepath.Join(dir, "manifest.json")
	manifest := fmt.Sprintf(`{"version":1,"client":"codex","access_point":"team","created_at":"2026-12-04T12:00:00Z","files":[
		{"path":%q,"existed":true,"backup":"files/0.bak","mode":384,
		"sha256_before":"02d320f16c099507422af64898097281fae7a8d9177582404b53eef43fed126e",
		"sha256_after":"9901925722fefa8dfad10cc0be7609e5db6708452c38641b709193ef410ade1e"}]}`, path)
	const original = `model = "my-model"`
	for p, data := range map[string]string{
		path: `model = "new-model"`, marker: manifest, filepath.Join(dir, "files", "0.bak"): original,
	} {
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	_, m, err := LatestBackupForTarget(root, "codex", path)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := PlanUndo(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	// Block the rename exactly where the completion marker would be published.
	if err := os.Rename(marker, marker+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(marker, 0700); err != nil {
		t.Fatal(err)
	}
	if err := ApplyUndo(dir, m, plan); err == nil || m.Undone {
		t.Fatalf("reported completion despite failed publication: %v", err)
	}
	if read(t, path) != original {
		t.Fatal("v1.5.0 settings not restored")
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(marker+".saved", marker); err != nil {
		t.Fatal(err)
	}
	_, m, err = LatestBackup(root, "codex")
	if err != nil {
		t.Fatal(err)
	}
	plan, err = PlanUndo(dir, m)
	if err != nil || len(plan) != 1 || plan[0].Changed() {
		t.Fatalf("retry must only mark completion: %v", err)
	}
	if err := ApplyUndo(dir, m, plan); err != nil || !m.Undone {
		t.Fatalf("retry did not finish: %v", err)
	}
}

func TestConnectUndoCannotSkipDamagedLatestBackup(t *testing.T) {
	home := t.TempDir()
	root := BackupRoot(home)
	path := filepath.Join(home, "config.toml")
	write := func(client, file string, n int) string {
		t.Helper()
		ch := Change{Path: file, After: []byte(fmt.Sprintf("value=%d", n)), Mode: 0600}
		if n > 1 {
			ch.Existed, ch.Before = true, []byte("value=1")
		}
		dir, err := Apply(root, client, "team", []Change{ch}, time.Unix(int64(n), 0))
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	write("codex", path, 1)
	other := write("claude-code", filepath.Join(home, "settings.json"), 1)
	latest := write("codex", path, 2)
	raw, err := os.ReadFile(filepath.Join(latest, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	lostFlag := strings.Replace(string(raw), `"existed": true,`, "", 1)
	for _, damaged := range []string{`{"version":1`, `{"version":2,"client":"codex"}`, `{}`, lostFlag} {
		if err := os.WriteFile(filepath.Join(latest, "manifest.json"), []byte(damaged), 0600); err != nil {
			t.Fatal(err)
		}
		if got, _, err := LatestBackupForTarget(root, "codex", path); err == nil || !strings.Contains(err.Error(), latest) {
			t.Fatalf("could select older backup %q after damage: %v", got, err)
		}
		if got, _, err := LatestBackup(root, "claude-code"); err != nil || got != other {
			t.Fatalf("unrelated client blocked: %q %v", got, err)
		}
	}
}
