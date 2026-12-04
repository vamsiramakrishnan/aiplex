//go:build !linux && !darwin && !windows

package mdm

import (
	"errors"
	"fmt"
)

var errReadableUnsupported = fmt.Errorf("%w: a file readable by one user or group is not supported on this operating system", ErrFileReader)

func resolveReaderCheck(FileReader) error { return errReadableUnsupported }

func writeReadableFile(string, []byte, FileReader) error { return errReadableUnsupported }

func checkReadableFile(string, FileReader) error { return errors.Join(errReadableUnsupported) }
