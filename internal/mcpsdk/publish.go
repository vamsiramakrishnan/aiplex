package mcpsdk

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

// Publish stages a private file in the destination directory. Only files
// carrying the same generator marker can be replaced. An unchanged refresh
// keeps the inode and mtime, so clients can watch their SDK without churn.
func Publish(path string, src []byte) (bool, error) {
	marker, body, ok := bytes.Cut(src, []byte("\n"))
	if !ok || len(bytes.TrimSpace(body)) == 0 || len(src) > maxSource ||
		(string(marker)+"\n" != pythonHeader && string(marker)+"\n" != anvilHeader) {
		return false, errors.New("expected a generated Python or TypeScript SDK up to 32 MiB")
	}
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return false, fmt.Errorf("open SDK output directory: %w", err)
	}
	defer func() { _ = dir.Close() }()
	name := filepath.Base(path)
	before, err := dir.Lstat(name)
	if err == nil {
		if !before.Mode().IsRegular() || before.Size() > maxSource {
			return false, fmt.Errorf("refusing to replace %s: expected a regular generated file", path)
		}
		existing, err := readExisting(dir, name, before)
		if err != nil {
			return false, err
		}
		first, _, ok := bytes.Cut(existing, []byte("\n"))
		if !ok || !bytes.Equal(first, marker) {
			return false, fmt.Errorf("refusing to overwrite %s: choose a new path or a file from the same SDK generator", path)
		}
		if bytes.Equal(src, existing) && (runtime.GOOS == "windows" || before.Mode().Perm() == 0o600) {
			return false, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}

	temp := ".aiplex-sdk-" + rand.Text()
	file, err := dir.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Remove(temp) }()
	if _, err = file.Write(src); err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return false, err
	}
	if before == nil {
		// Link is create-if-absent, including when another writer raced us.
		err = dir.Link(temp, name)
	} else {
		after, statErr := dir.Lstat(name)
		if statErr != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
			return false, fmt.Errorf("SDK output %s changed during generation, retry", path)
		}
		err = dir.Rename(temp, name)
	}
	if err != nil {
		return false, fmt.Errorf("publish SDK %s: %w", path, err)
	}
	return true, nil
}

func readExisting(dir *os.Root, name string, before os.FileInfo) ([]byte, error) {
	f, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) {
		return nil, fmt.Errorf("SDK output %s changed while opening, retry", name)
	}
	return io.ReadAll(io.LimitReader(f, maxSource+1))
}
