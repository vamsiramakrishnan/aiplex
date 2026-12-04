package mcpserve

import (
	"errors"
	"io"
)

var errInboundFrameLimit = errors.New("MCP inbound frame exceeds its byte limit")

// frameLimitReader applies AIPlex's NDJSON byte policy before the SDK decoder.
// It counts across Read calls and resets only at a newline, independently of
// how much of the following frame the decoder has read ahead. The delimiter is
// included in the bound. JSON parsing, IDs and protocol handling stay in the SDK.
// Close ownership is forwarded unchanged to the supplied input.
type frameLimitReader struct {
	io.ReadCloser
	limit    int
	count    int
	exceeded bool
}

func (r *frameLimitReader) Read(p []byte) (int, error) {
	if r.exceeded {
		return 0, errInboundFrameLimit
	}
	n, err := r.ReadCloser.Read(p)
	for i, b := range p[:n] {
		r.count++
		if r.count > r.limit {
			r.exceeded = true
			return i, errInboundFrameLimit
		}
		if b == '\n' {
			r.count = 0
		}
	}
	return n, err
}
