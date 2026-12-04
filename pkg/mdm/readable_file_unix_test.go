//go:build linux || darwin

package mdm

import (
	"os"
	"os/user"
	"path/filepath"
	"testing"
)

func assertNoFiles(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Fatalf("directory has %d entries, want none", len(ents))
	}
}

func currentReaders(t *testing.T) (FileReader, FileReader) {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Skip("no current user: " + err.Error())
	}
	g, err := user.LookupGroupId(u.Gid)
	if err != nil {
		t.Skip("no primary group name: " + err.Error())
	}
	if u.Uid == "0" {
		t.Skip("running as root; the reader cannot be root (TwoLocalUsers covers root)")
	}
	return FileReader{User: u.Username}, FileReader{Group: g.Name}
}

func TestWriteReadableFileUserAndGroup(t *testing.T) {
	userReader, groupReader := currentReaders(t)
	dir := t.TempDir()
	for name, r := range map[string]FileReader{"user": userReader, "group": groupReader} {
		path := filepath.Join(dir, name+".json")
		if err := WriteReadableFile(path, []byte("old"), r); err != nil {
			t.Skipf("%s: the filesystem cannot set the access (%v)", name, err)
		}
		if err := WriteReadableFile(path, []byte("new"), r); err != nil {
			t.Fatalf("%s: replace: %v", name, err)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != "new" {
			t.Fatalf("%s: content = %q, %v", name, got, err)
		}
		if err := CheckReadableFile(path, r); err != nil {
			t.Fatalf("%s: check: %v", name, err)
		}
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 2 {
		t.Fatalf("temporary files left behind: %v", ents)
	}
}

func TestCheckReadableFileRejectsWiderAccess(t *testing.T) {
	userReader, _ := currentReaders(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := WriteReadableFile(path, []byte("x"), userReader); err != nil {
		t.Skipf("the filesystem cannot set the access (%v)", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckReadableFile(path, userReader); err == nil {
		t.Fatal("a world-readable file passed the check")
	}
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckReadableFile(plain, userReader); err == nil {
		t.Fatal("a file with no access for the reader passed the check")
	}
}
