package modelapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

// FuzzSSEFrameReader checks the framing contract the relays rely on: frames
// are the exact native bytes (their concatenation is a prefix of the input),
// every frame respects the bound, and the result does not depend on how the
// upstream connection delivered the bytes.
func FuzzSSEFrameReader(f *testing.F) {
	for _, s := range []string{
		"data: a\n\ndata: b\r\n\r\n",
		"event: x\nid: 1\ndata: one\ndata: two\n\n: comment\n\n",
		"data: unterminated",
		"\n\n\n",
		"data: " + string(bytes.Repeat([]byte("z"), 300)) + "\n\n",
	} {
		f.Add([]byte(s), uint16(256))
	}
	f.Fuzz(func(t *testing.T, input []byte, bound uint16) {
		if len(input) > 1<<15 {
			return
		}
		max := int(bound)%4096 + 1
		read := func(r io.Reader) ([][]byte, error) {
			reader := newSSEFrameReader(r, max)
			var frames [][]byte
			for i := 0; i <= len(input)+1; i++ {
				frame, err := reader.Next(context.Background(), 0)
				if frame != nil {
					frames = append(frames, append([]byte(nil), frame...))
				}
				if err != nil {
					return frames, err
				}
			}
			t.Fatalf("reader did not terminate on %d bytes", len(input))
			return nil, nil
		}
		frames, err := read(bytes.NewReader(input))
		slow, slowErr := read(iotest.OneByteReader(bytes.NewReader(input)))

		if !errors.Is(err, slowErr) && !(err == nil && slowErr == nil) {
			t.Fatalf("error depends on delivery: whole=%v one-byte=%v", err, slowErr)
		}
		if len(frames) != len(slow) {
			t.Fatalf("frame count depends on delivery: %d vs %d", len(frames), len(slow))
		}
		var joined []byte
		for i, frame := range frames {
			if !bytes.Equal(frame, slow[i]) {
				t.Fatalf("frame %d depends on delivery: %q vs %q", i, frame, slow[i])
			}
			if len(frame) > max {
				t.Fatalf("frame %d is %d bytes, bound %d", i, len(frame), max)
			}
			joined = append(joined, frame...)
		}
		if !bytes.HasPrefix(input, joined) {
			t.Fatalf("frames are not the native bytes: %q is not a prefix of %q", joined, input)
		}
		if err == io.EOF && !bytes.Equal(joined, input) {
			t.Fatalf("clean EOF but %d trailing bytes were dropped", len(input)-len(joined))
		}
	})
}
