package execution

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"runtime"
	"testing"
	"weak"
)

func TestReadOnceLetsGoOfItsContent(t *testing.T) {
	const size = 1 << 16
	for _, tc := range []struct {
		name  string
		end   func(io.ReadCloser) (int, error) // returns the bytes that were read
		bytes int
		then  error // of the next Read
	}{
		{"read to the end", func(b io.ReadCloser) (int, error) { data, err := io.ReadAll(b); return len(data), err }, size, io.EOF},
		{"closed on the way", func(b io.ReadCloser) (int, error) {
			n, err := b.Read(make([]byte, 10))
			return n, errors.Join(err, b.Close())
		}, 10, http.ErrBodyReadAfterClose},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, content := func() (io.ReadCloser, weak.Pointer[byte]) {
				content := make([]byte, size)
				return ReadOnce(bytes.NewReader(content)), weak.Make(&content[0])
			}()
			if runtime.GC(); content.Value() == nil {
				t.Fatal("the content is gone before it was read")
			}
			if n, err := tc.end(body); n != tc.bytes || err != nil {
				t.Fatalf("read %d bytes, %v", n, err)
			}
			if runtime.GC(); content.Value() != nil {
				t.Error("the body still holds its content")
			}
			if n, err := body.Read(make([]byte, 10)); n != 0 || !errors.Is(err, tc.then) {
				t.Errorf("the next read: %d bytes, %v", n, err)
			}
		})
	}
}

// net/http closes the body of a request that it gives up, also while another goroutine
// still sends it.
func TestReadOnceCanBeClosedWhileItIsRead(t *testing.T) {
	body, sent := ReadOnce(bytes.NewReader(make([]byte, 1<<20))), make(chan error)
	go func() {
		_, err := io.Copy(io.Discard, body)
		sent <- err
	}()
	if err := body.Close(); err != nil {
		t.Error(err)
	}
	if err := <-sent; err != nil && !errors.Is(err, http.ErrBodyReadAfterClose) {
		t.Error(err)
	}
}
