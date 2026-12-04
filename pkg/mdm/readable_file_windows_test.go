//go:build windows

package mdm

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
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

// remoteDesktopUsers is BUILTIN\Remote Desktop Users, a local group present on
// every Windows installation that has no entry of its own on the file. Naming it
// by SID keeps the test independent of the system language.
const remoteDesktopUsers = "S-1-5-32-555"

func TestWriteReadableFileDACL(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	for name, r := range map[string]FileReader{
		"user":  {User: u.Username},
		"group": {Group: remoteDesktopUsers},
	} {
		path := filepath.Join(dir, name+".json")
		if err := WriteReadableFile(path, []byte("old"), r); err != nil {
			if errors.Is(err, windows.ERROR_INVALID_OWNER) {
				t.Skip("the process cannot create files owned by Administrators; run elevated")
			}
			t.Fatalf("%s: %v", name, err)
		}
		if err := WriteReadableFile(path, []byte("new"), r); err != nil {
			t.Fatalf("%s: replace: %v", name, err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != "new" {
			t.Fatalf("%s: %q, %v", name, got, err)
		}
		if err := CheckReadableFile(path, r); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		if control, _, _ := sd.Control(); control&windows.SE_DACL_PROTECTED == 0 {
			t.Fatalf("%s: DACL is not protected", name)
		}
		acl, _, _ := sd.DACL()
		if acl.AceCount != 3 {
			t.Fatalf("%s: %d ACEs, want 3 (SYSTEM, Administrators, the reader)", name, acl.AceCount)
		}
	}
}

func TestWindowsReaderRefusesBroadGroups(t *testing.T) {
	for _, n := range []string{`BUILTIN\Users`, "Everyone", `NT AUTHORITY\Authenticated Users`} {
		if err := ValidateFileReader(FileReader{Group: n}); err == nil {
			t.Errorf("%s accepted as the reader", n)
		}
	}
}

// The accounts that already have full control of the file are refused as the
// reader, as root is on Linux and macOS. A file written for one of them would
// fail CheckReadableFile, which finds no separate read entry for the reader.
func TestWindowsReaderRefusesTheAdministrators(t *testing.T) {
	for _, n := range []string{`BUILTIN\Administrators`, "S-1-5-32-544", `NT AUTHORITY\SYSTEM`, "S-1-5-18", `NT SERVICE\TrustedInstaller`} {
		err := ValidateFileReader(FileReader{Group: n})
		if !errors.Is(err, ErrFileReader) {
			t.Errorf("%s accepted as the reader: %v", n, err)
		}
		dir := t.TempDir()
		if err := WriteReadableFile(filepath.Join(dir, "f.json"), []byte("x"), FileReader{Group: n}); !errors.Is(err, ErrFileReader) {
			t.Errorf("%s: write: %v", n, err)
		}
		assertNoFiles(t, dir)
	}
}

// A user reader must be a user account and a group reader a group, so a
// group named as the assigned user does not silently widen the file.
func TestWindowsReaderKindMatchesTheFlag(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	if err := ValidateFileReader(FileReader{User: remoteDesktopUsers}); err == nil {
		t.Error("a group accepted as the assigned user")
	}
	if err := ValidateFileReader(FileReader{Group: remoteDesktopUsers}); err != nil {
		t.Errorf("a local group refused: %v", err)
	}
	if err := ValidateFileReader(FileReader{Group: u.Username}); err == nil {
		t.Error("a user account accepted as the group")
	}
	if err := ValidateFileReader(FileReader{User: u.Username}); err != nil {
		t.Errorf("the current user refused: %v", err)
	}
}

// TestTwoLocalUsersWindows would need a second local account to log on as.
func TestTwoLocalUsersWindows(t *testing.T) {
	t.Skip("hosted Windows runners have no second local account; TestWriteReadableFileDACL reads the DACL back to show that only SYSTEM, Administrators and the reader have entries")
}
