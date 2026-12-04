//go:build windows

package mdm

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

func trustedTrustee(sid *windows.SID) bool {
	// Windows Resource Protection can leave a trusted installer service ACE
	// on vendor directories under Program Files.
	const trustedInstaller = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"
	return sid != nil && (sid.IsWellKnown(windows.WinLocalSystemSid) || sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) || sid.String() == trustedInstaller)
}

func rootOwnedLink(fs.FileInfo) bool { return false }

func adminOwned(path string, _ fs.FileInfo) bool { return trustedWindowsACL(path, false) }

func trustedWindowsACL(path string, sharedRoot bool) bool {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	attr, err := windows.GetFileAttributes(name)
	if err != nil || attr&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return false
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	owner, _, err := sd.Owner()
	if err != nil || !trustedTrustee(owner) {
		return false
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return false
	}
	mutating := windows.ACCESS_MASK(windows.GENERIC_WRITE | windows.GENERIC_ALL | windows.DELETE | windows.WRITE_DAC | windows.WRITE_OWNER | windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES | 0x40) // FILE_DELETE_CHILD
	if sharedRoot {
		// Windows gives Users WD, AD, WEA and WA on ProgramData itself.
		// New product directories use a protected DACL. Shared ancestors
		// must still forbid deleting children, taking ownership and ACL edits.
		mutating &^= windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA |
			windows.FILE_WRITE_EA | windows.FILE_WRITE_ATTRIBUTES
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			return false
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 || ace.Header.AceType == windows.ACCESS_DENIED_ACE_TYPE {
			continue
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			return false
		}
		if ace.Mask&mutating != 0 && !trustedTrustee((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
			return false
		}
	}
	return true
}

func windowsInstallLocation(target string) (installLocation, error) {
	var folder *windows.KNOWNFOLDERID
	var suffix string
	switch {
	case strings.HasPrefix(target, `C:\ProgramData\`):
		folder, suffix = windows.FOLDERID_ProgramData, strings.TrimPrefix(target, `C:\ProgramData\`)
	case strings.HasPrefix(target, `C:\Program Files\`):
		folder, suffix = windows.FOLDERID_ProgramFilesX64, strings.TrimPrefix(target, `C:\Program Files\`)
	default:
		return installLocation{}, errors.New("unknown Windows installation root")
	}
	base, err := windows.KnownFolderPath(folder, windows.KF_FLAG_DEFAULT)
	if err != nil && folder == windows.FOLDERID_ProgramFilesX64 {
		// The X64 known folder does not exist on a 32-bit OS.
		base, err = windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT)
	}
	if err != nil {
		return installLocation{}, fmt.Errorf("resolve Windows known folder: %w", err)
	}
	base = filepath.Clean(base)
	for current := base; ; current = filepath.Dir(current) {
		if !trustedWindowsACL(current, true) {
			return installLocation{}, wrapSentinel(ErrUntrustedPath, "untrusted Windows known-folder ancestor: %s", current)
		}
		if current == filepath.Dir(current) {
			break
		}
	}
	return installLocation{filepath.Join(base, suffix), base}, nil
}

// Create new objects with protected ACLs. Applying an ACL after creation leaves
// a window where inherited permissions govern developer-accessible files.
func managedAttributes(directory bool) (*windows.SecurityAttributes, error) {
	dacl := "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;GRGX;;;BU)"
	if directory {
		dacl = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;GRGX;;;BU)"
	}
	sd, err := windows.SecurityDescriptorFromString(dacl)
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

func makeManagedDirs(dir, boundary string) error {
	if strings.EqualFold(dir, boundary) {
		return nil
	}
	if dir == filepath.Dir(dir) {
		return errors.New("managed directory is outside its installation root")
	}
	info, err := os.Lstat(dir)
	if err == nil {
		if !info.IsDir() || !adminOwned(dir, info) {
			return wrapSentinel(ErrUntrustedPath, "untrusted managed directory: %s", dir)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := makeManagedDirs(filepath.Dir(dir), boundary); err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	sa, err := managedAttributes(true)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(name, sa); err != nil && err != windows.ERROR_ALREADY_EXISTS {
		return fmt.Errorf("create managed directory %s: %w", dir, err)
	}
	info, err = os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || !adminOwned(dir, info) {
		return wrapSentinel(ErrUntrustedPath, "untrusted managed directory: %s", dir)
	}
	return nil
}

func createManagedFile(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	sa, err := managedAttributes(false)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, sa,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func prepareLockFile(path string) error {
	f, err := createManagedFile(path)
	if errors.Is(err, windows.ERROR_FILE_EXISTS) || errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}

func newManagedTemp(dir string) (*os.File, error) {
	return createManagedFile(filepath.Join(dir, ".aiplex-enroll-"+rand.Text()))
}
