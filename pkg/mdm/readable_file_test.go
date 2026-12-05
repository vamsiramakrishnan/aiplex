package mdm

import (
	"errors"
	"testing"
)

func TestFileReaderMustNameExactlyOne(t *testing.T) {
	dir := t.TempDir()
	for name, r := range map[string]FileReader{
		"none": {},
		"both": {User: "a", Group: "b"},
	} {
		if err := WriteReadableFile(dir+"/f", []byte("x"), r); !errors.Is(err, ErrFileReader) {
			t.Errorf("%s: err = %v, want ErrFileReader", name, err)
		}
		if err := ValidateFileReader(r); !errors.Is(err, ErrFileReader) {
			t.Errorf("%s: validate err = %v, want ErrFileReader", name, err)
		}
		if err := CheckReadableFile(dir+"/f", r); !errors.Is(err, ErrFileReader) {
			t.Errorf("%s: check err = %v, want ErrFileReader", name, err)
		}
	}
}

func TestFileReaderUnknownWritesNothing(t *testing.T) {
	dir := t.TempDir()
	for _, r := range []FileReader{{User: "no-such-user-aiplex"}, {Group: "no-such-group-aiplex"}} {
		if err := WriteReadableFile(dir+"/f", []byte("x"), r); !errors.Is(err, ErrFileReader) {
			t.Errorf("%+v: err = %v, want ErrFileReader", r, err)
		}
	}
	assertNoFiles(t, dir)
}
