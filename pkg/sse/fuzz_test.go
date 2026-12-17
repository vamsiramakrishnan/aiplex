package sse

import (
	"bytes"
	"errors"
	"testing"
)

// FuzzDecoderChunking checks that what the decoder dispatches does not depend
// on how the network split the stream: one contiguous body, three pieces cut
// at arbitrary offsets (so CR and LF of one CRLF can land in different
// chunks) and one byte at a time must give the same events, errors, oversize
// flag and retry value. It also checks the bounds hold and that re-encoding
// each event and decoding it again yields the same event.
func FuzzDecoderChunking(f *testing.F) {
	for _, s := range []string{
		"data: a\n\ndata: b\r\n\r\n",
		"event: x\nid: 1\ndata: one\ndata: two\n\n: comment\n\n",
		"data: {\"usage\":{\"prompt_tokens\":3}}\r\rdata: [DONE]\r\r",
		"\xef\xbb\xbfretry: 100\ndata\n\n",
		"data: unterminated",
		"data: " + string(bytes.Repeat([]byte("z"), 300)) + "\n\n",
	} {
		f.Add([]byte(s), uint16(7), uint16(31), uint8(0))
	}
	f.Fuzz(func(t *testing.T, body []byte, cut1, cut2 uint16, mode uint8) {
		if len(body) > 1<<16 {
			return
		}
		opts := Options{
			MaxLineBytes:       64,
			MaxEventBytes:      128,
			SkipOversized:      mode&1 != 0,
			DispatchIncomplete: mode&2 != 0,
		}
		whole := decodeChunks(opts, body)

		a, b := int(cut1)%(len(body)+1), int(cut2)%(len(body)+1)
		if a > b {
			a, b = b, a
		}
		split := decodeChunks(opts, body[:a], body[a:b], body[b:])
		bytewise := make([][]byte, len(body))
		for i := range body {
			bytewise[i] = body[i : i+1]
		}
		slow := decodeChunks(opts, bytewise...)

		for name, other := range map[string]got{"split": split, "byte-at-a-time": slow} {
			if !eventsEqual(whole.events, other.events) {
				t.Fatalf("%s changed events: %+v vs %+v", name, whole.events, other.events)
			}
			if !errors.Is(other.err, whole.err) || !errors.Is(other.closeErr, whole.closeErr) {
				t.Fatalf("%s changed errors: (%v, %v) vs (%v, %v)", name, whole.err, whole.closeErr, other.err, other.closeErr)
			}
			if other.oversized != whole.oversized || other.retry != whole.retry || other.hasRetry != whole.hasRetry {
				t.Fatalf("%s changed oversize or retry", name)
			}
		}
		for _, ev := range whole.events {
			if len(ev.Data) > opts.MaxEventBytes {
				t.Fatalf("event data %d bytes over bound %d", len(ev.Data), opts.MaxEventBytes)
			}
			frame, err := AppendEvent(nil, ev)
			if err != nil {
				continue // an ID with CR/LF cannot be parsed; NUL is never kept
			}
			again := decodeChunks(Options{MaxLineBytes: 1 << 20, MaxEventBytes: 1 << 20}, frame)
			if again.closeErr != nil || !eventsEqual(again.events, []Event{ev}) {
				t.Fatalf("re-encoded %+v as %q, decoded %+v (%v)", ev, frame, again.events, again.closeErr)
			}
		}
	})
}
