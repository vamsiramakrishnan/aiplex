//go:build darwin

package mdm

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Execute the generated bootstrap in a temporary deployment tree. The fixture
// owner substitutes for root so a developer or the macOS CI user can exercise
// real Darwin extended ACLs without installing a system executable.
func TestMacOSBootstrapRejectsWritableACLs(t *testing.T) {
	bundle, err := Render(Request{AccessPointID: "corp", BaseURL: "https://example.test", Clients: []string{ClientGeminiCLI}, MDMTarget: TargetJamf, OS: OSMacOS})
	if err != nil {
		t.Fatal(err)
	}
	installer := findArtifact(t, bundle, "mdm/deploy-corp-macos.sh").Content
	for _, tc := range []struct {
		name, permission string
		onDir            bool
		exit             int
	}{
		{"approved", "", false, 23},
		{"read allow", "everyone allow read", false, 23},
		{"deny", "everyone deny write", false, 23},
		{"write allow on binary", "everyone allow write", false, 1},
		{"add file on parent", "everyone allow add_file", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bin := filepath.Join(root, "bin")
			if err := os.Mkdir(bin, 0755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(bin, "aiplex")
			if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 23\n"), 0755); err != nil {
				t.Fatal(err)
			}
			if tc.permission != "" {
				target := path
				if tc.onDir {
					target = bin
				}
				if out, err := exec.Command("/bin/chmod", "+a", tc.permission, target).CombinedOutput(); err != nil {
					t.Fatalf("set native ACL: %v %s", err, out)
				}
			}
			idx := strings.Index(installer, "<<'AIPLEX_ENROLLMENT'")
			if idx < 0 {
				t.Fatal("missing heredoc marker in bootstrap installer")
			}
			script := strings.NewReplacer(
				"cli=/opt/aiplex/bin/aiplex", "cli=\"$FIXTURE/bin/aiplex\"",
				"for item in / /opt /opt/aiplex /opt/aiplex/bin", "for item in \"$FIXTURE\" \"$FIXTURE/bin\"",
				`[ "$owner" != 0 ]`, `[ "$owner" != `+strconv.Itoa(os.Getuid())+` ]`,
			).Replace(installer[:idx])
			if strings.Contains(script, "/opt/aiplex") {
				t.Fatal("bootstrap fixture did not replace system paths")
			}
			cmd := exec.Command("/bin/sh")
			cmd.Env = []string{"FIXTURE=" + root, "LC_ALL=C"}
			cmd.Stdin = strings.NewReader(script)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != tc.exit {
				t.Fatalf("bootstrap exit %v, want %d: %s", err, tc.exit, out)
			}
			if tc.exit == 1 && !strings.Contains(string(out), "Untrusted management path ACL:") {
				t.Fatalf("bootstrap failed for another reason: %s", out)
			}
		})
	}
}
