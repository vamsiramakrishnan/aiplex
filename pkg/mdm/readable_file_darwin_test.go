//go:build darwin

package mdm

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteReadableFileACLReadBack(t *testing.T) {
	userReader, groupReader := currentReaders(t)
	dir := t.TempDir()
	for name, r := range map[string]FileReader{"user": userReader, "group": groupReader} {
		path := filepath.Join(dir, name)
		if err := WriteReadableFile(path, []byte("x"), r); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out, err := exec.Command("/bin/ls", "-lde", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		subject := name + ":" + map[string]string{"user": r.User, "group": r.Group}[name]
		if !strings.Contains(string(out), subject+" allow read") {
			t.Fatalf("%s: ACL missing in %q", name, out)
		}
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: mode = %04o, want 0600", name, info.Mode().Perm())
		}
		if !readOnlyACLAccepts(path) {
			t.Fatalf("%s: the managed-path ACL check rejects the file", name)
		}
	}
}

// readOnlyACLAccepts runs the read-only ACL check of the managed-path trust
// test without its root-owner test, since this test is unprivileged.
func readOnlyACLAccepts(path string) bool {
	cmd := exec.Command("/bin/sh", "-c", macosReadOnlyACL+"\naiplex_read_only_acl \"$1\"", "aiplex-acl", path)
	cmd.Env = []string{"LC_ALL=C"}
	return cmd.Run() == nil
}

// TestTwoLocalUsersDarwin would need root and two standard local accounts to
// run processes as. Hosted macOS runners have no such second account.
func TestTwoLocalUsersDarwin(t *testing.T) {
	t.Skip("no two standard local accounts to run as; TestWriteReadableFileACLReadBack reads the ACL back, and the Linux test lets the kernel decide for two users")
}
