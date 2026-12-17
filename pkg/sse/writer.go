package sse

import (
	"bytes"
	"errors"
	"io"
)

// ErrInvalidField reports an event type or ID that cannot be written without
// changing how a client parses the stream: it contains CR or LF (which would
// start a new field) or, for an ID, NUL (which clients ignore).
var ErrInvalidField = errors.New("sse: event type or id cannot be encoded")

// AppendEvent appends ev to dst as one event frame: an "event" line when Type
// is set, an "id" line when ID is set, one "data" line per line of Data (split
// at CR, LF or CRLF, so a client rejoins them with LF), and a blank line. A
// nil or empty Data is written as a single empty data line, so the event is
// still dispatched.
func AppendEvent(dst []byte, ev Event) ([]byte, error) {
	if bytes.ContainsAny([]byte(ev.Type), "\r\n") || bytes.ContainsAny([]byte(ev.ID), "\r\n\x00") {
		return dst, ErrInvalidField
	}
	if ev.Type != "" {
		dst = append(dst, "event: "...)
		dst = append(dst, ev.Type...)
		dst = append(dst, '\n')
	}
	if ev.ID != "" {
		dst = append(dst, "id: "...)
		dst = append(dst, ev.ID...)
		dst = append(dst, '\n')
	}
	data := ev.Data
	for {
		i := bytes.IndexAny(data, "\r\n")
		if i < 0 {
			break
		}
		dst = appendDataLine(dst, data[:i])
		if data[i] == '\r' && i+1 < len(data) && data[i+1] == '\n' {
			i++
		}
		data = data[i+1:]
	}
	dst = appendDataLine(dst, data)
	return append(dst, '\n'), nil
}

func appendDataLine(dst, line []byte) []byte {
	dst = append(dst, "data: "...)
	dst = append(dst, line...)
	return append(dst, '\n')
}

// WriteEvent writes ev to w with a single Write call (see AppendEvent). A
// short write is reported as io.ErrShortWrite.
func WriteEvent(w io.Writer, ev Event) error {
	frame, err := AppendEvent(nil, ev)
	if err != nil {
		return err
	}
	n, err := w.Write(frame)
	if err != nil {
		return err
	}
	if n != len(frame) {
		return io.ErrShortWrite
	}
	return nil
}
