package modelapi

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

var errSSEFrameBound = errors.New("SSE observation bound exceeded")

const sseReaderBuffer = 32 << 10

// sseFrameReader is the framing layer shared by advisory, controlled and media
// streams. It returns exact native bytes, including delimiters, comments, IDs,
// CRLF and multi-line data. Provider terminal/usage semantics stay in reducers.
// The transport owns cancellation of the underlying I/O; Next also stops for a
// caller that has gone, between reads and before releasing a frame, without reader
// goroutines. A passed deadline is an error of the response body, which knows how
// long the call took.
type sseFrameReader struct {
	reader  *bufio.Reader
	scratch []byte
	max     int
	ended   error
}

func newSSEFrameReader(reader io.Reader, max int) *sseFrameReader {
	return &sseFrameReader{reader: bufio.NewReaderSize(reader, sseReaderBuffer), max: max}
}

// Next bounds the current frame together with bytes retained by its consumer
// (the terminal tail). EOF at a frame boundary is clean; an unterminated final
// frame is returned with UnexpectedEOF for advisory relays only. Controlled
// consumers must never release that partial frame as an acknowledged ending.
// The returned bytes are valid until the next call. Writers consume them
// synchronously and terminal tails copy them into their own bounded storage.
func (r *sseFrameReader) Next(ctx context.Context, retained int) ([]byte, error) {
	if r.ended != nil {
		return nil, r.ended
	}
	if r.max <= 0 || retained < 0 || retained > r.max {
		r.ended = errSSEFrameBound
		return nil, r.ended
	}
	frame := r.scratch[:0]
	lineBytes := 0
	for {
		if execution.CallerGone(ctx) {
			r.ended = context.Canceled
			return nil, r.ended
		}
		chunk, err := r.reader.ReadSlice('\n')
		if len(chunk) > r.max-retained-len(frame) {
			r.ended = errSSEFrameBound
			return nil, r.ended
		}
		frame = append(frame, chunk...)
		lineBytes += len(chunk)
		if execution.CallerGone(ctx) {
			r.ended = context.Canceled
			return nil, r.ended
		}
		if err == nil {
			// ReadSlice may split a long line exactly before its newline. Only
			// the complete line, never a last fragment, can delimit an event.
			blank := lineBytes == 1 || (lineBytes == 2 && len(frame) >= 2 && frame[len(frame)-2] == '\r')
			lineBytes = 0
			if blank {
				// Reuse small frames within this stream only. One large media
				// event must not pin a frame-sized buffer for the entire stream.
				if cap(frame) <= sseReaderBuffer {
					r.scratch = frame[:0]
				}
				return frame, nil
			}
			continue
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err == io.EOF && len(frame) > 0 {
			r.ended = io.ErrUnexpectedEOF
			return frame, r.ended
		}
		r.ended = err
		return nil, err
	}
}

// sseFields borrows a single data line from the native frame. Cap the slice
// at its end so a multiline append cannot overwrite bytes being relayed. IDs
// and event names remain independent strings, safe to retain across reads.
func sseFields(frame []byte) (data []byte, eventID, event string) {
	for line := range bytes.SplitSeq(frame, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		switch {
		case bytes.HasPrefix(line, []byte("event:")):
			event = string(bytes.TrimPrefix(line[len("event:"):], []byte(" ")))
		case bytes.HasPrefix(line, []byte("id:")):
			eventID = string(bytes.TrimPrefix(line[len("id:"):], []byte(" ")))
		case bytes.HasPrefix(line, []byte("data:")):
			part := bytes.TrimPrefix(line[len("data:"):], []byte(" "))
			if len(data) == 0 {
				data = part[:len(part):len(part)]
				continue
			}
			data = append(data, '\n')
			data = append(data, part...)
		}
	}
	return
}
