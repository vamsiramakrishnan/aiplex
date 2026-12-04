//go:build windows

package mdm

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

func TestWindowsBootstrapChecksActualExecutableAndAncestors(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		wantOK       bool
	}{
		{"ordinary file", "", true},
		{"writable executable", "file", false},
		{"writable parent", "dir", false},
		{"untrusted owner", "owner", false},
		{"reparse point", "link", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			anchor := filepath.Join(root, "Program Files")
			dir := filepath.Join(anchor, "AIPlex", "bin")
			binary := filepath.Join(dir, "aiplex.exe")
			if !windows.GetCurrentProcessToken().IsElevated() {
				if tc.change != "owner" {
					t.Skip("protecting fixture ownership requires elevation")
				}
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(binary, []byte("fixture"), 0644); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := makeManagedDirs(dir, root); err != nil {
					t.Fatal(err)
				}
				f, err := createManagedFile(binary)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
				switch tc.change {
				case "file", "dir":
					path := binary
					if tc.change == "dir" {
						path = dir
					}
					sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;GRGW;;;BU)")
					if err != nil {
						t.Fatal(err)
					}
					dacl, _, err := sd.DACL()
					if err != nil {
						t.Fatal(err)
					}
					if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
						t.Fatal(err)
					}
				case "owner":
					tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
					if err != nil {
						t.Fatal(err)
					}
					if trustedTrustee(tokenUser.User.Sid) {
						t.Skip("the test runner itself is a trusted system identity")
					}
					if err := windows.SetNamedSecurityInfo(binary, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, tokenUser.User.Sid, nil, nil, nil); err != nil {
						t.Fatal(err)
					}
				case "link":
					dest := filepath.Join(dir, "other.exe")
					if err := os.Rename(binary, dest); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(dest, binary); err != nil {
						t.Fatalf("create native reparse-point fixture: %v", err)
					}
				}
			}
			// Run the embedded PowerShell preflight, changing only its two
			// host-specific anchors. The fixture executable never runs.
			script := strings.NewReplacer("[Environment]::GetFolderPath('ProgramFiles')", powerShellLiteral(anchor), "([IO.Path]::GetPathRoot($programFiles))", "$programFiles").Replace(windowsManagementCLI)
			script = "$ErrorActionPreference = 'Stop'\n" + script + "\nWrite-Output 'approved fixture'\n"
			codeUnits := utf16.Encode([]rune(script))
			data := make([]byte, 2*len(codeUnits))
			for i, u := range codeUnits {
				data[2*i], data[2*i+1] = byte(u), byte(u>>8)
			}
			out, err := exec.Command("powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(data)).CombinedOutput()
			if (err == nil) != tc.wantOK || strings.Contains(string(out), "approved fixture") != tc.wantOK {
				t.Fatalf("bootstrap returned %v (expected accepted=%t): %s", err, tc.wantOK, out)
			}
		})
	}
}
