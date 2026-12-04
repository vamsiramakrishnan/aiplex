//go:build darwin

package mdm

import (
	"io/fs"
	"os/exec"
	"syscall"
)

// macOS ACLs can grant write access independently of POSIX mode bits. The
// system ls decodes ACLs using libc even in the statically built CLI. Accept
// deny entries and read-only grants, including the standard everyone deny
// delete entry on system directories. Unrecognized access falls closed.
func adminOwned(path string, info fs.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != 0 || info.Mode().Perm()&0002 != 0 {
		return false
	}
	if info.Mode().Perm()&0020 != 0 && stat.Gid != 0 && stat.Gid != 80 { // wheel and admin
		return false
	}
	cmd := exec.Command("/bin/sh", "-c", macosReadOnlyACL+"\naiplex_read_only_acl \"$1\"", "aiplex-acl", path)
	cmd.Env = []string{"LC_ALL=C"}
	return cmd.Run() == nil
}
