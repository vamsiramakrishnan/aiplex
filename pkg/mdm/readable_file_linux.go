//go:build linux

package mdm

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	aclXattr   = "system.posix_acl_access"
	aclVersion = 2
	aclUserObj = 0x01
	aclUser    = 0x02
	aclGroupOb = 0x04
	aclGroup   = 0x08
	aclMask    = 0x10
	aclOther   = 0x20
	aclUndef   = 0xFFFFFFFF
	aclRead    = 4
	aclWrite   = 2
)

type posixACLEntry struct {
	tag, perm uint16
	id        uint32
}

func marshalACL(entries []posixACLEntry) []byte {
	b := make([]byte, 4+8*len(entries))
	binary.LittleEndian.PutUint32(b, aclVersion)
	for i, e := range entries {
		o := 4 + 8*i
		binary.LittleEndian.PutUint16(b[o:], e.tag)
		binary.LittleEndian.PutUint16(b[o+2:], e.perm)
		binary.LittleEndian.PutUint32(b[o+4:], e.id)
	}
	return b
}

func parseACL(b []byte) ([]posixACLEntry, error) {
	if len(b) < 4 || (len(b)-4)%8 != 0 || binary.LittleEndian.Uint32(b) != aclVersion {
		return nil, errors.New("unrecognized access list")
	}
	var out []posixACLEntry
	for o := 4; o < len(b); o += 8 {
		out = append(out, posixACLEntry{
			tag:  binary.LittleEndian.Uint16(b[o:]),
			perm: binary.LittleEndian.Uint16(b[o+2:]),
			id:   binary.LittleEndian.Uint32(b[o+4:]),
		})
	}
	return out, nil
}

// resolveID returns the numeric uid or gid for a name. A numeric ID is accepted
// as it is. The root account and group are refused: they can read anything and
// are not an assigned developer.
func resolveReaderID(reader FileReader) (uint32, error) {
	var raw string
	var err error
	if reader.User != "" {
		if isNumericID(reader.User) {
			raw = reader.User
		} else {
			var u *user.User
			if u, err = user.Lookup(reader.User); err != nil {
				return 0, fmt.Errorf("%w: unknown user %q", ErrFileReader, reader.User)
			}
			raw = u.Uid
		}
	} else {
		if isNumericID(reader.Group) {
			raw = reader.Group
		} else {
			var g *user.Group
			if g, err = user.LookupGroup(reader.Group); err != nil {
				return 0, fmt.Errorf("%w: unknown group %q", ErrFileReader, reader.Group)
			}
			raw = g.Gid
		}
	}
	id, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("%w: unusable ID for the reader", ErrFileReader)
	}
	if id == 0 {
		return 0, fmt.Errorf("%w: the reader cannot be root", ErrFileReader)
	}
	return uint32(id), nil
}

func resolveReaderCheck(reader FileReader) error {
	_, err := resolveReaderID(reader)
	return err
}

func writeReadableFile(path string, data []byte, reader FileReader) error {
	id, err := resolveReaderID(reader)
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
	fd := int(tmp.Fd())
	// The temporary file is 0600. Drop any access list a default ACL on the
	// directory gave it, then set the final access before any content.
	if err := unix.Fremovexattr(fd, aclXattr); err != nil && !aclAbsent(err) {
		return fmt.Errorf("clear inherited access list: %w", err)
	}
	if reader.Group != "" {
		if err := unix.Fchown(fd, -1, int(id)); err != nil {
			return fmt.Errorf("set group of the file: %w", err)
		}
		if err := unix.Fchmod(fd, 0o640); err != nil {
			return err
		}
	} else {
		if err := unix.Fchmod(fd, 0o600); err != nil {
			return err
		}
		acl := marshalACL([]posixACLEntry{
			{aclUserObj, aclRead | aclWrite, aclUndef},
			{aclUser, aclRead, id},
			{aclGroupOb, 0, aclUndef},
			{aclMask, aclRead, aclUndef},
			{aclOther, 0, aclUndef},
		})
		if err := unix.Fsetxattr(fd, aclXattr, acl, 0); err != nil {
			if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EOPNOTSUPP) {
				return fmt.Errorf("this filesystem has no POSIX access lists, so the file cannot be limited to one user; use --presence-group with a group that holds only the intended users: %w", err)
			}
			return fmt.Errorf("set access list: %w", err)
		}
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

func aclAbsent(err error) bool {
	return errors.Is(err, unix.ENODATA) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOSYS)
}

func checkReadableFile(path string, reader FileReader) error {
	id, err := resolveReaderID(reader)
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
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return accessErr("no ownership information")
	}
	perm := info.Mode().Perm()
	if perm&0o007 != 0 {
		return accessErr("mode %04o lets other accounts access the file", perm)
	}
	buf := make([]byte, 512)
	n, err := unix.Getxattr(path, aclXattr, buf)
	hasACL := err == nil
	if err != nil && !aclAbsent(err) {
		return fmt.Errorf("read access list: %w", err)
	}
	if reader.Group != "" {
		if hasACL {
			return accessErr("the file has an access list; a group reader uses the mode only")
		}
		if st.Gid != id || perm != 0o640 {
			return accessErr("want group %d with mode 0640, found group %d with mode %04o", id, st.Gid, perm)
		}
		return nil
	}
	if !hasACL {
		return accessErr("the file has no access list naming the user")
	}
	entries, err := parseACL(buf[:n])
	if err != nil {
		return accessErr("%v", err)
	}
	named := false
	for _, e := range entries {
		switch e.tag {
		case aclUserObj:
			if e.perm&1 != 0 {
				return accessErr("the owner can execute the file")
			}
		case aclUser:
			if e.id != id || e.perm != aclRead || named {
				return accessErr("a named user entry other than read for the reader")
			}
			named = true
		case aclGroupOb, aclOther:
			if e.perm != 0 {
				return accessErr("group or other access in the access list")
			}
		case aclMask:
			if e.perm&^aclRead != 0 {
				return accessErr("the access list mask allows more than read")
			}
		default:
			return accessErr("a group entry in the access list")
		}
	}
	if !named {
		return accessErr("the access list does not name the reader")
	}
	return nil
}
