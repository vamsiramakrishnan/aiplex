//go:build !windows

package mdm

import (
	"errors"
	"os"
)

func windowsInstallLocation(string) (installLocation, error) {
	return installLocation{}, errors.New("Windows known-folder resolution requires Windows")
}

func makeManagedDirs(dir, _ string) error         { return os.MkdirAll(dir, 0755) }
func prepareLockFile(string) error                { return nil }
func newManagedTemp(dir string) (*os.File, error) { return os.CreateTemp(dir, ".aiplex-enroll-*") }
