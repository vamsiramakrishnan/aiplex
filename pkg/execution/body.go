package execution

import (
	"io"
	"net/http"
	"sync/atomic"
)

// ReadOnce makes a request body of content in memory, and lets go of the content at its
// end and when the body is closed. net/http and the handlers refer to a request until its
// answer has ended, which can be minutes after its body was read.
func ReadOnce(content io.Reader) io.ReadCloser {
	body := new(readOnce)
	body.rest.Store(&content)
	return body
}

// readOnce is safe for a Close beside a running Read: net/http closes the body of a
// request that it gives up while another goroutine still sends it.
type readOnce struct {
	rest atomic.Pointer[io.Reader] // nil once closed
}

var ended io.Reader = http.NoBody

func (b *readOnce) Read(p []byte) (int, error) {
	rest := b.rest.Load()
	if rest == nil {
		return 0, http.ErrBodyReadAfterClose
	}
	n, err := (*rest).Read(p)
	if err == io.EOF {
		b.rest.CompareAndSwap(rest, &ended)
	}
	return n, err
}

func (b *readOnce) Close() error {
	b.rest.Store(nil)
	return nil
}
