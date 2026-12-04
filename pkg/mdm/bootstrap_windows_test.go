//go:build windows

package mdm

import (
	"encoding/base64"
	"errors"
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
		name, change, refusal string
	}{
		{"ordinary file", "", ""},
		{"writable executable", "file", "Untrusted management path permissions at "},
		{"writable parent", "dir", "Untrusted management path permissions at "},
		{"untrusted owner", "owner", "Untrusted management path owner or missing DACL at "},
		{"reparse point", "link", "Expected an ordinary management path at "},
		{"missing file diagnostic", "missing", "Unable to verify the management binary:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			anchor := filepath.Join(root, "Program Files")
			dir := filepath.Join(anchor, "AIPlex", "bin")
			binary := filepath.Join(dir, "aiplex.exe")
			if !windows.GetCurrentProcessToken().IsElevated() {
				if tc.change != "owner" && tc.change != "missing" {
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
			if tc.change == "missing" {
				if err := os.Remove(binary); err != nil {
					t.Fatal(err)
				}
			}
			// Run the embedded PowerShell preflight, changing only its two
			// host-specific anchors. The fixture executable never runs.
			script := strings.NewReplacer("[Environment]::GetFolderPath('ProgramFiles')", powerShellLiteral(anchor), "([IO.Path]::GetPathRoot($programFiles))", "$programFiles").Replace(windowsManagementCLI)
			script = "$ErrorActionPreference = 'Stop'\n$env:PSModulePath = " + powerShellLiteral(t.TempDir()) + "\ntry {\n" + script +
				"\n[Console]::WriteLine('approved fixture')\n} catch { [Console]::Error.WriteLine($_.Exception.Message); exit 72 }\n"
			codeUnits := utf16.Encode([]rune(script))
			data := make([]byte, 2*len(codeUnits))
			for i, u := range codeUnits {
				data[2*i], data[2*i+1] = byte(u), byte(u>>8)
			}
			encoded := base64.StdEncoding.EncodeToString(data)
			for _, shell := range []string{"powershell.exe", "pwsh.exe"} {
				t.Run(shell, func(t *testing.T) {
					if _, err := exec.LookPath(shell); err != nil && shell == "pwsh.exe" {
						t.Skip("PowerShell Core is optional")
					}
					out, err := exec.Command(shell, "-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", encoded).CombinedOutput()
					message := strings.TrimSpace(string(out))
					if tc.refusal == "" {
						if err != nil || message != "approved fixture" {
							t.Fatalf("approved file returned %v: %s", err, out)
						}
						return
					}
					path := binary
					if tc.change == "dir" {
						path = dir
					}
					var exit *exec.ExitError
					if tc.change == "missing" {
						if !errors.As(err, &exit) || exit.ExitCode() != 72 ||
							!strings.HasPrefix(message, tc.refusal) || !strings.Contains(message, "GetAttributes") ||
							!strings.Contains(message, "at Assert-AIPlexManagementBinary") {
							t.Fatalf("missing native failure location or stack: %v: %s", err, out)
						}
						return
					}
					if !errors.As(err, &exit) || exit.ExitCode() != 72 || message != tc.refusal+path {
						t.Fatalf("expected specific refusal %q, got %v: %s", tc.refusal+path, err, out)
					}
				})
			}
		})
	}
}
