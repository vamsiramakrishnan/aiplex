package modelapi

import (
	"bufio"
	"context"
	"errors"
	"io"
)

var errSSEFrameBound = errors.New("SSE observation bound exceeded")

// sseFrameReader is the framing layer shared by advisory, controlled and media
// streams. It returns exact native bytes, including delimiters, comments, IDs,
// CRLF and multi-line data. Provider terminal/usage semantics stay in reducers.
// The transport owns cancellation of the underlying I/O; Next also checks the
// context between reads and before releasing a frame, without reader goroutines.
type sseFrameReader struct {
	reader *bufio.Reader
	max    int
	ended  error
}

func newSSEFrameReader(reader io.Reader, max int) *sseFrameReader {
	return &sseFrameReader{reader: bufio.NewReaderSize(reader, 32<<10), max: max}
}

// Next bounds the current frame together with bytes retained by its consumer
// (the terminal tail). EOF at a frame boundary is clean; an unterminated final
// frame is returned with UnexpectedEOF for advisory relays only. Controlled
// consumers must never release that partial frame as an acknowledged ending.
func (r *sseFrameReader) Next(ctx context.Context, retained int) ([]byte, error) {
	if r.ended != nil {
		return nil, r.ended
	}
	if r.max <= 0 || retained < 0 || retained > r.max {
		r.ended = errSSEFrameBound
		return nil, r.ended
	}
	var frame []byte
	lineBytes := 0
	for {
		if err := ctx.Err(); err != nil {
			r.ended = err
			return nil, err
		}
		chunk, err := r.reader.ReadSlice('\n')
		if len(chunk) > r.max-retained-len(frame) {
			r.ended = errSSEFrameBound
			return nil, r.ended
		}
		frame = append(frame, chunk...)
		lineBytes += len(chunk)
		if cause := ctx.Err(); cause != nil {
			r.ended = cause
			return nil, cause
		}
		if err == nil {
			// ReadSlice may split a long line exactly before its newline. Only
			// the complete line, never a last fragment, can delimit an event.
			blank := lineBytes == 1 || (lineBytes == 2 && len(frame) >= 2 && frame[len(frame)-2] == '\r')
			lineBytes = 0
			if blank {
				return frame, nil
			}
			continue
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) && len(frame) > 0 {
			r.ended = io.ErrUnexpectedEOF
			return frame, r.ended
		}
		r.ended = err
		return nil, err
	}
}
