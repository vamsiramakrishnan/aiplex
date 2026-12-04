//go:build linux

package mdm

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestWriteReadableFileUserACLReadBack(t *testing.T) {
	userReader, _ := currentReaders(t)
	path := filepath.Join(t.TempDir(), "f")
	if err := WriteReadableFile(path, []byte("x"), userReader); err != nil {
		t.Skipf("the filesystem cannot set the access (%v)", err)
	}
	buf := make([]byte, 256)
	n, err := unix.Getxattr(path, aclXattr, buf)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := parseACL(buf[:n])
	if err != nil {
		t.Fatal(err)
	}
	uid := uint32(os.Getuid())
	want := []posixACLEntry{{aclUserObj, 6, aclUndef}, {aclUser, 4, uid}, {aclGroupOb, 0, aclUndef}, {aclMask, 4, aclUndef}, {aclOther, 0, aclUndef}}
	if len(entries) != len(want) {
		t.Fatalf("entries = %+v, want %+v", entries, want)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Fatalf("entry %d = %+v, want %+v", i, entries[i], want[i])
		}
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %04o, want 0640 (group bits are the mask)", info.Mode().Perm())
	}
}

func TestUnsupportedACLErrorsAreRecognized(t *testing.T) {
	for _, e := range []error{unix.ENOTSUP, unix.EOPNOTSUPP, unix.ENODATA} {
		if !aclAbsent(e) {
			t.Fatalf("%v is not treated as an absent or unsupported access list", e)
		}
	}
}

// TestTwoLocalUsersLinux needs root. It writes the file for one reader and has
// the kernel decide for two other accounts.
func TestTwoLocalUsersLinux(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to run processes as two other users")
	}
	const uidA, uidB, gidA = 61001, 61002, 61003
	root, err := os.MkdirTemp("", "aiplex-readable-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	// The other accounts must be able to reach the directory; this test never
	// changes the permissions of anything above it.
	for d := root; ; d = filepath.Dir(d) {
		info, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o001 == 0 {
			t.Skipf("%s is not traversable by other accounts; set TMPDIR to a traversable directory", d)
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	cat := func(path string, uid, gid uint32, groups []uint32) (string, error) {
		cmd := exec.Command("/bin/cat", path)
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: groups}}
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		if err := cmd.Run(); err != nil {
			return errb.String(), err
		}
		return out.String(), nil
	}

	t.Run("user", func(t *testing.T) {
		path := filepath.Join(root, "user.json")
		if err := WriteReadableFile(path, []byte("code-A"), FileReader{User: "61001"}); err != nil {
			t.Skipf("the filesystem cannot set the access (%v)", err)
		}
		if err := CheckReadableFile(path, FileReader{User: "61001"}); err != nil {
			t.Fatal(err)
		}
		if got, err := cat(path, uidA, uidA, nil); err != nil || got != "code-A" {
			t.Fatalf("assigned user: %q, %v", got, err)
		}
		if msg, err := cat(path, uidB, uidB, nil); err == nil || !strings.Contains(msg, "Permission denied") {
			t.Fatalf("other user read the file: %q, %v", msg, err)
		}
		if msg, err := cat(path, uidB, gidA, []uint32{gidA}); err == nil || !strings.Contains(msg, "Permission denied") {
			t.Fatalf("other user in another group read the file: %q, %v", msg, err)
		}
		if st, err := os.Stat(path); err != nil || st.Sys().(*syscall.Stat_t).Uid != 0 {
			t.Fatalf("owner must stay root: %v", err)
		}
	})
	t.Run("group", func(t *testing.T) {
		path := filepath.Join(root, "group.json")
		if err := WriteReadableFile(path, []byte("code-G"), FileReader{Group: "61003"}); err != nil {
			t.Fatal(err)
		}
		if err := CheckReadableFile(path, FileReader{Group: "61003"}); err != nil {
			t.Fatal(err)
		}
		if got, err := cat(path, uidB, uidB, []uint32{gidA}); err != nil || got != "code-G" {
			t.Fatalf("member of the group: %q, %v", got, err)
		}
		if msg, err := cat(path, uidA, uidA, nil); err == nil || !strings.Contains(msg, "Permission denied") {
			t.Fatalf("non-member read the file: %q, %v", msg, err)
		}
	})
}
