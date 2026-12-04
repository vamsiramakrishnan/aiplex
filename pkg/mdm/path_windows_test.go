//go:build windows

package mdm

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsKnownFoldersAndProtectedNewObjects(t *testing.T) {
	for _, key := range []string{"aiplex", ClientClaudeCode} {
		loc, err := windowsInstallLocation(systemPath(OSWindows, key))
		if err != nil || !filepath.IsAbs(loc.path) {
			t.Fatalf("resolve %s: %v", key, err)
		}
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("creating a BUILTIN\\Administrators-owned object requires elevation")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "aiplex", "bin")
	if err := makeManagedDirs(dir, root); err != nil {
		t.Fatal(err)
	}
	f, err := newManagedTemp(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Dir(dir), dir, f.Name()} {
		fi, err := os.Lstat(path)
		if err != nil || !adminOwned(path, fi) {
			t.Fatalf("untrusted created object %s: %v", path, err)
		}
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		control, _, err := sd.Control()
		if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
			t.Fatalf("object inherits permissions: %s", path)
		}
	}
}
