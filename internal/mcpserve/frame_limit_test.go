package mcpserve

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

func TestInboundFrameLimitAcrossReadsAndMultipleFrames(t *testing.T) {
	for name, input := range map[string]string{
		"exact LF":        "1234\n",
		"exact CRLF":      "123\r\n",
		"valid pipeline":  "1234\n1234\nx\n",
		"oversized":       "12345\n",
		"oversized later": "x\n12345\n",
	} {
		for _, tinyReads := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/whole", true: "/one-byte"}[tinyReads], func(t *testing.T) {
				var inputReader io.Reader = strings.NewReader(input)
				if tinyReads {
					inputReader = iotest.OneByteReader(inputReader)
				}
				r := &frameLimitReader{ReadCloser: io.NopCloser(inputReader), limit: 5}
				got, err := io.ReadAll(r)
				oversized := strings.HasPrefix(name, "oversized")
				if oversized {
					if !errors.Is(err, errInboundFrameLimit) {
						t.Fatalf("oversized frame accepted: got=%q err=%v", got, err)
					}
					if n, again := r.Read(make([]byte, 8)); n != 0 || !errors.Is(again, errInboundFrameLimit) {
						t.Fatalf("reader resumed after a bound violation: n=%d err=%v", n, again)
					}
				} else if err != nil || string(got) != input {
					t.Fatalf("valid native frame changed: got=%q err=%v", got, err)
				}
			})
		}
	}
}

func TestInboundFrameReaderForwardsInputClosure(t *testing.T) {
	in, sender := io.Pipe()
	defer sender.Close()
	r := &frameLimitReader{ReadCloser: in, limit: 5}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := sender.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("closing bounded input left its underlying pipe open: %v", err)
	}
}
