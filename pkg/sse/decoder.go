// Package sse reads and writes server-sent event streams (the WHATWG HTML
// "event stream" format) within fixed memory bounds.
//
// Decoder is an incremental, push-style parser: callers feed it network
// chunks of any size and it dispatches complete events. It follows the
// WHATWG parsing rules: a line ends at CR, LF or CRLF (also when CR and LF
// arrive in different chunks), a leading byte-order mark is skipped, lines
// starting with a colon are comments, a field without a colon has an empty
// value, one space after the colon is removed, data lines are joined with LF,
// an event is dispatched at a blank line only when it has data, "id" values
// containing NUL are ignored, and "retry" values that are not all ASCII
// digits are ignored.
//
// Relays that must forward the exact native bytes of each event frame use
// the byte-exact frame reader in pkg/modelapi instead; Decoder yields parsed
// events, not bytes.
//
// WriteEvent and AppendEvent encode an event so that a conforming client
// parses back exactly the event that was written.
package sse

import (
	"bytes"
	"errors"
	"io"
	"strconv"
	"time"
)

const (
	// DefaultMaxLineBytes bounds one line (field name, colon and value,
	// without the terminator) when Options.MaxLineBytes is not set.
	DefaultMaxLineBytes = 256 << 10
	// DefaultMaxEventBytes bounds one event's data, joining newlines
	// included, when Options.MaxEventBytes is not set.
	DefaultMaxEventBytes = 512 << 10
)

var (
	// ErrLineTooLong reports a line longer than Options.MaxLineBytes.
	ErrLineTooLong = errors.New("sse: line exceeds the size bound")
	// ErrEventTooLarge reports event data larger than Options.MaxEventBytes.
	ErrEventTooLarge = errors.New("sse: event data exceeds the size bound")
	// ErrIncomplete reports a stream that ended inside an event: after the
	// last blank line there was a partial line or at least one more line.
	ErrIncomplete = errors.New("sse: stream ended inside an event")
	// ErrClosed reports a Feed after Close.
	ErrClosed = errors.New("sse: decoder is closed")
)

var bom = []byte{0xef, 0xbb, 0xbf}

// Event is one dispatched event.
type Event struct {
	// Type is the value of the event's last "event" field, or "" when it had
	// none (clients then treat it as "message").
	Type string
	// Data is the event's data lines joined with LF. It is borrowed: it is
	// valid only until the handler returns. An event whose only data line
	// was "data:" has empty, non-nil Data.
	Data []byte
	// ID is the stream's last event ID when the event was dispatched. Per the
	// WHATWG rules it persists across events until another "id" field sets it.
	ID string
}

// Options bound and adjust a Decoder. The zero value is the WHATWG parser
// with the default bounds, failing on an oversized line or event.
type Options struct {
	// MaxLineBytes bounds one line, terminator excluded. <= 0 uses
	// DefaultMaxLineBytes.
	MaxLineBytes int
	// MaxEventBytes bounds one event's data, joining newlines included.
	// <= 0 uses DefaultMaxEventBytes.
	MaxEventBytes int
	// SkipOversized discards an event with an oversized line or data and
	// continues at the next blank line, calling Oversize. Without it, Feed
	// returns ErrLineTooLong or ErrEventTooLarge and the decoder stops.
	SkipOversized bool
	// Oversize, if set, is called when an event is discarded because of a
	// bound, at the moment the bound is exceeded.
	Oversize func()
	// DispatchIncomplete makes Close process a final unterminated line and
	// dispatch a final event that is not followed by a blank line. The WHATWG
	// rules discard it; some upstreams omit the last blank line.
	DispatchIncomplete bool
	// Field, if set, sees every field line (not comments) before it is
	// applied, with the colon and the optional space removed. An error stops
	// the decoder and is returned from Feed. Strict consumers use it to
	// refuse fields a protocol does not allow. name and value are borrowed.
	Field func(name, value []byte) error
}

// Decoder parses an event stream incrementally. It is not safe for
// concurrent use.
type Decoder struct {
	opts     Options
	dispatch func(Event) error

	line      []byte
	data      []byte
	eventType []byte
	lastID    string
	retry     time.Duration
	hasRetry  bool

	hasData   bool // the data buffer is non-empty (even "data:" makes it so)
	pending   bool // a line arrived since the last blank line
	skipLine  bool // the current line exceeded the bound; discard to its end
	skipEvent bool // the current event is discarded up to the next blank line
	prevCR    bool // the last chunk ended in CR; a leading LF completes CRLF
	started   bool // the first line (and its optional BOM) has been seen
	oversized bool
	closed    bool
	err       error
}

// NewDecoder returns a Decoder that calls dispatch for each complete event.
// An error from dispatch stops the decoder and is returned from Feed.
func NewDecoder(opts Options, dispatch func(Event) error) *Decoder {
	if opts.MaxLineBytes <= 0 {
		opts.MaxLineBytes = DefaultMaxLineBytes
	}
	if opts.MaxEventBytes <= 0 {
		opts.MaxEventBytes = DefaultMaxEventBytes
	}
	return &Decoder{opts: opts, dispatch: dispatch}
}

// Oversized reports whether any event was discarded because of a bound.
func (d *Decoder) Oversized() bool { return d.oversized }

// Retry returns the reconnection time set by the stream's last valid
// "retry" field, if any.
func (d *Decoder) Retry() (time.Duration, bool) { return d.retry, d.hasRetry }

// Feed parses the next chunk of the stream. The result does not depend on
// how the stream is split into chunks. After an error every later call
// returns the same error.
func (d *Decoder) Feed(chunk []byte) error {
	if d.err != nil {
		return d.err
	}
	if d.closed {
		return ErrClosed
	}
	i := 0
	if d.prevCR && len(chunk) > 0 {
		d.prevCR = false
		if chunk[0] == '\n' {
			i = 1
		}
	}
	for i < len(chunk) {
		rel := bytes.IndexAny(chunk[i:], "\r\n")
		if rel < 0 {
			d.appendLine(chunk[i:])
			return d.err
		}
		d.appendLine(chunk[i : i+rel])
		sep := chunk[i+rel]
		i += rel + 1
		if sep == '\r' {
			if i < len(chunk) {
				if chunk[i] == '\n' {
					i++
				}
			} else {
				d.prevCR = true
			}
		}
		if d.err != nil {
			return d.err
		}
		d.endLine()
		if d.err != nil {
			return d.err
		}
	}
	return d.err
}

// Close ends the stream. It returns ErrIncomplete when the stream ended
// inside an event (unless DispatchIncomplete is set, in which case that event
// is processed and dispatched as if a blank line followed), or the error that
// stopped the decoder. Close is idempotent.
func (d *Decoder) Close() error {
	if d.err != nil || d.closed {
		return d.err
	}
	d.closed = true
	partial := len(d.line) > 0 || d.skipLine
	if !d.opts.DispatchIncomplete {
		if partial || d.pending {
			d.err = ErrIncomplete
		}
		return d.err
	}
	if partial {
		d.endLine()
		if d.err != nil {
			return d.err
		}
	}
	if d.pending {
		d.endEvent()
	}
	return d.err
}

func (d *Decoder) appendLine(b []byte) {
	if d.skipLine || len(b) == 0 {
		return
	}
	if len(d.line)+len(b) > d.opts.MaxLineBytes {
		d.line = d.line[:0]
		d.skipLine = true
		d.exceeded(ErrLineTooLong)
		return
	}
	d.line = append(d.line, b...)
}

func (d *Decoder) exceeded(err error) {
	if !d.opts.SkipOversized {
		d.err = err
		return
	}
	d.oversized = true
	d.skipEvent = true
	d.hasData = false
	d.data = d.data[:0]
	if d.opts.Oversize != nil {
		d.opts.Oversize()
	}
}

func (d *Decoder) endLine() {
	line := d.line
	d.line = d.line[:0]
	if d.skipLine {
		d.skipLine = false
		d.pending = true
		return
	}
	if !d.started {
		d.started = true
		line = bytes.TrimPrefix(line, bom)
	}
	if len(line) == 0 {
		d.endEvent()
		return
	}
	d.pending = true
	if line[0] == ':' || d.skipEvent {
		return
	}
	name, value, found := bytes.Cut(line, []byte(":"))
	if found && len(value) > 0 && value[0] == ' ' {
		value = value[1:]
	}
	if d.opts.Field != nil {
		if err := d.opts.Field(name, value); err != nil {
			d.err = err
			return
		}
	}
	switch string(name) {
	case "data":
		needed := len(value)
		if d.hasData {
			needed++
		}
		if len(d.data)+needed > d.opts.MaxEventBytes {
			d.exceeded(ErrEventTooLarge)
			return
		}
		if d.hasData {
			d.data = append(d.data, '\n')
		}
		d.data = append(d.data, value...)
		d.hasData = true
	case "event":
		d.eventType = append(d.eventType[:0], value...)
	case "id":
		if bytes.IndexByte(value, 0) < 0 {
			d.lastID = string(value)
		}
	case "retry":
		if ms, ok := digits(value); ok {
			d.retry, d.hasRetry = ms, true
		}
	}
}

// digits parses an all-ASCII-digit retry value as milliseconds, saturating
// instead of overflowing.
func digits(v []byte) (time.Duration, bool) {
	if len(v) == 0 {
		return 0, false
	}
	for _, c := range v {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(string(v), 10, 64)
	if err != nil || n > int64(1<<63-1)/int64(time.Millisecond) {
		return 1<<63 - 1, true
	}
	return time.Duration(n) * time.Millisecond, true
}

func (d *Decoder) endEvent() {
	skip, hasData := d.skipEvent, d.hasData
	d.skipEvent, d.hasData, d.pending = false, false, false
	eventType := d.eventType
	d.eventType = d.eventType[:0]
	data := d.data
	d.data = d.data[:0]
	if skip || !hasData {
		return
	}
	if data == nil {
		data = []byte{}
	}
	if err := d.dispatch(Event{Type: string(eventType), Data: data, ID: d.lastID}); err != nil {
		d.err = err
	}
}

// Decode feeds everything read from r to a new Decoder and closes it at EOF.
// It returns the first error from reading, parsing or dispatch.
func Decode(r io.Reader, opts Options, dispatch func(Event) error) error {
	d := NewDecoder(opts, dispatch)
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if ferr := d.Feed(buf[:n]); ferr != nil {
				return ferr
			}
		}
		if errors.Is(err, io.EOF) {
			return d.Close()
		}
		if err != nil {
			return err
		}
	}
}
