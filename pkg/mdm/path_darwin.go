//go:build darwin

package mdm

import (
	"io/fs"
	"os/exec"
	"strings"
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
	cmd := exec.Command("/bin/ls", "-ldne", path)
	cmd.Env = []string{"LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	_, entries, ok := strings.Cut(string(out), "\n")
	if !ok {
		return false
	}
	for _, entry := range strings.Split(strings.TrimSpace(entries), "\n") {
		if entry == "" {
			continue
		}
		allow, deny := strings.LastIndex(entry, " allow "), strings.LastIndex(entry, " deny ")
		if deny > allow {
			continue
		}
		if allow < 0 {
			return false
		}
		for _, right := range strings.Split(entry[allow+len(" allow "):], ",") {
			switch strings.TrimSpace(right) {
			case "list", "read", "search", "execute", "readattr", "readextattr", "readsecurity",
				"file_inherit", "directory_inherit", "limit_inherit", "only_inherit", "inherited":
			default:
				return false
			}
		}
	}
	return true
}
