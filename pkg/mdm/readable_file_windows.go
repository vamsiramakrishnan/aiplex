//go:build windows

package mdm

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// resolveWindowsReader returns the SID of the named account or group. A user
// reader must resolve to a user account and a group reader to a group, so a
// group given as the assigned user is refused. SYSTEM, Administrators and
// TrustedInstaller are refused, as root is on Linux and macOS: they already have
// full control of the file and are not an assigned developer. The broad
// well-known groups are refused: a file readable by Everyone, Users or
// Authenticated Users is not readable by one reader.
func resolveWindowsReader(reader FileReader) (*windows.SID, error) {
	name := reader.User
	if name == "" {
		name = reader.Group
	}
	var sid *windows.SID
	var err error
	if strings.HasPrefix(name, "S-1-") {
		sid, err = windows.StringToSid(name)
	} else {
		sid, _, _, err = windows.LookupSID("", name)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: unknown account or group %q", ErrFileReader, name)
	}
	_, _, kind, err := sid.LookupAccount("")
	if err != nil {
		return nil, fmt.Errorf("%w: unknown account or group %q", ErrFileReader, name)
	}
	if reader.User != "" && kind != windows.SidTypeUser {
		return nil, fmt.Errorf("%w: %q is not a user account; name a shared group with the group reader", ErrFileReader, name)
	}
	if reader.User == "" && kind != windows.SidTypeGroup && kind != windows.SidTypeAlias && kind != windows.SidTypeWellKnownGroup {
		return nil, fmt.Errorf("%w: %q is not a group", ErrFileReader, name)
	}
	if trustedTrustee(sid) {
		return nil, fmt.Errorf("%w: %q already has full control of the file and cannot be the reader", ErrFileReader, name)
	}
	for _, wk := range []windows.WELL_KNOWN_SID_TYPE{windows.WinWorldSid, windows.WinBuiltinUsersSid, windows.WinAuthenticatedUserSid} {
		if sid.IsWellKnown(wk) {
			return nil, fmt.Errorf("%w: %q is too broad to be the reader", ErrFileReader, name)
		}
	}
	return sid, nil
}

func resolveReaderCheck(reader FileReader) error {
	_, err := resolveWindowsReader(reader)
	return err
}

// readableAttributes builds the protected security descriptor at creation: owner
// Administrators, SYSTEM and Administrators with full access, the reader with
// read access, and no inherited entries.
func readableAttributes(sid *windows.SID) (*windows.SecurityAttributes, error) {
	sd, err := windows.SecurityDescriptorFromString("O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;" + sid.String() + ")")
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

func writeReadableFile(path string, data []byte, reader FileReader) error {
	sid, err := resolveWindowsReader(reader)
	if err != nil {
		return err
	}
	sa, err := readableAttributes(sid)
	if err != nil {
		return err
	}
	name := filepath.Join(filepath.Dir(path), ".aiplex-readable-"+rand.Text())
	u16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(u16, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, sa,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(h), name)
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(name)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(u16, dst, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return err
	}
	ok = true
	return nil
}

func checkReadableFile(path string, reader FileReader) error {
	want, err := resolveWindowsReader(reader)
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil || !trustedTrustee(owner) {
		return accessErr("the owner is not SYSTEM or Administrators")
	}
	control, _, err := sd.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return accessErr("the DACL inherits entries")
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return accessErr("the file has no DACL")
	}
	const readData = windows.FILE_READ_DATA
	mutating := windows.ACCESS_MASK(windows.GENERIC_WRITE | windows.GENERIC_ALL | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES)
	readerRead := false
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			return err
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return accessErr("an ACE that is not an allow entry")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		switch {
		case trustedTrustee(sid):
		case sid.Equals(want):
			if ace.Mask&mutating != 0 {
				return accessErr("the reader can change the file")
			}
			if ace.Mask&readData != 0 {
				readerRead = true
			}
		default:
			return accessErr("an entry for %s other than the reader", sid.String())
		}
	}
	if !readerRead {
		return accessErr("the reader has no read entry")
	}
	return nil
}
