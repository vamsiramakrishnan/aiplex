package mdm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// FileReader names the one account or group that may read an administrator-owned
// file. Exactly one of User and Group is set. The name is an operating system
// account or group name; on Linux a numeric ID is also accepted.
type FileReader struct {
	User  string
	Group string
}

// ErrFileReader marks a reader that is missing, ambiguous or unknown, or that the
// platform cannot grant read access to. Nothing is written when it is returned.
var ErrFileReader = errors.New("invalid file reader")

// ErrFileAccess marks a file whose owner, mode or access list differs from what
// WriteReadableFile sets.
var ErrFileAccess = errors.New("file access differs from the requested reader")

func (r FileReader) validate() error {
	switch {
	case r.User == "" && r.Group == "":
		return fmt.Errorf("%w: name a user or a group", ErrFileReader)
	case r.User != "" && r.Group != "":
		return fmt.Errorf("%w: name a user or a group, not both", ErrFileReader)
	}
	return nil
}

// ValidateFileReader reports whether the reader can be resolved on this device and
// granted read access, without touching any file. A caller that records
// something remotely resolves the reader first, so a misconfigured step records
// nothing.
func ValidateFileReader(reader FileReader) error {
	if err := reader.validate(); err != nil {
		return err
	}
	return resolveReaderCheck(reader)
}

// WriteReadableFile replaces path with data so that only the writing account (root
// or SYSTEM under MDM) can change it and only the named user or group can read
// it. It creates a temporary file in the destination directory, gives it its
// final owner, mode and access list before any content is written, writes and
// syncs it, then atomically replaces the destination. The file's owner is the
// writing process; it is never changed to the reader. If the platform cannot
// set the access list, it returns an error and never falls back to a wider mode.
func WriteReadableFile(path string, data []byte, reader FileReader) error {
	if err := reader.validate(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return writeReadableFile(path, data, reader)
}

// CheckReadableFile verifies the state WriteReadableFile leaves: the reader can
// read the file, nobody else can read it, and nobody but the owner and the
// administrators can write it.
func CheckReadableFile(path string, reader FileReader) error {
	if err := reader.validate(); err != nil {
		return err
	}
	return checkReadableFile(path, reader)
}

func isNumericID(s string) bool {
	if s == "" {
		return false
	}
	_, err := strconv.ParseUint(s, 10, 32)
	return err == nil
}

func accessErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrFileAccess, fmt.Sprintf(format, args...))
}
