//go:build darwin

package mdm

import (
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// The POSIX group of a macOS account is usually staff, shared by every local
// user, so access goes through an ACL entry that names the reader. The rights
// are inside the read-only allow list of bootstrap/macos-acl.sh, so the managed
// path check accepts the file.
const macosReadRights = "read,readattr,readextattr,readsecurity"

var macosACLName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// resolveMacOSReader returns the ACL subject, "user:name" or "group:name".
func resolveMacOSReader(reader FileReader) (string, error) {
	if reader.User != "" {
		var u *user.User
		var err error
		if isNumericID(reader.User) {
			u, err = user.LookupId(reader.User)
		} else {
			u, err = user.Lookup(reader.User)
		}
		if err != nil {
			return "", fmt.Errorf("%w: unknown user %q", ErrFileReader, reader.User)
		}
		if u.Uid == "0" || !macosACLName.MatchString(u.Username) {
			return "", fmt.Errorf("%w: user %q cannot be the reader", ErrFileReader, reader.User)
		}
		return "user:" + u.Username, nil
	}
	var g *user.Group
	var err error
	if isNumericID(reader.Group) {
		g, err = user.LookupGroupId(reader.Group)
	} else {
		g, err = user.LookupGroup(reader.Group)
	}
	if err != nil {
		return "", fmt.Errorf("%w: unknown group %q", ErrFileReader, reader.Group)
	}
	if g.Gid == "0" || !macosACLName.MatchString(g.Name) {
		return "", fmt.Errorf("%w: group %q cannot be the reader", ErrFileReader, reader.Group)
	}
	return "group:" + g.Name, nil
}

func resolveReaderCheck(reader FileReader) error {
	_, err := resolveMacOSReader(reader)
	return err
}

func writeReadableFile(path string, data []byte, reader FileReader) error {
	subject, err := resolveMacOSReader(reader)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".aiplex-readable-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if out, err := exec.Command("/bin/chmod", "-N", name).CombinedOutput(); err != nil {
		return fmt.Errorf("clear inherited ACL: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if out, err := exec.Command("/bin/chmod", "+a", subject+" allow "+macosReadRights, name).CombinedOutput(); err != nil {
		return fmt.Errorf("set ACL for the reader: %w: %s", err, strings.TrimSpace(string(out)))
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

var macosACLLine = regexp.MustCompile(`^\s*\d+:\s+(user|group):(\S+)\s+(allow|deny)\s+(\S+)\s*$`)

func checkReadableFile(path string, reader FileReader) error {
	subject, err := resolveMacOSReader(reader)
	if err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return accessErr("not a regular file")
	}
	if _, ok := info.Sys().(*syscall.Stat_t); !ok {
		return accessErr("no ownership information")
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return accessErr("mode %04o lets other accounts access the file", perm)
	}
	cmd := exec.Command("/bin/ls", "-lde", path)
	cmd.Env = []string{"LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("read ACL: %w", err)
	}
	// Without -n, ls names each ACL subject user:<name> or group:<name>. With -n
	// it prints the subject's UUID instead, which the reader's name cannot be
	// compared with. A subject ls cannot resolve to a name stays a UUID and is
	// refused as not recognized.
	granted := false
	for _, line := range strings.Split(string(out), "\n")[1:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := macosACLLine.FindStringSubmatch(line)
		if m == nil {
			return accessErr("an ACL entry that is not recognized: %q", strings.TrimSpace(line))
		}
		if m[3] == "deny" {
			continue
		}
		if m[1]+":"+m[2] != subject || granted {
			return accessErr("an allow entry for %s:%s other than the reader", m[1], m[2])
		}
		for _, r := range strings.Split(m[4], ",") {
			switch r {
			case "read", "readattr", "readextattr", "readsecurity":
			default:
				return accessErr("the reader's ACL entry grants %q", r)
			}
		}
		if !strings.Contains(","+m[4]+",", ",read,") {
			return accessErr("the reader's ACL entry does not grant read")
		}
		granted = true
	}
	if !granted {
		return accessErr("no ACL entry grants the reader read access")
	}
	return nil
}
