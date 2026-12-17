package sse

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

type got struct {
	events    []Event
	err       error
	closeErr  error
	oversized bool
	overCalls int
	retry     time.Duration
	hasRetry  bool
}

func decodeChunks(opts Options, chunks ...[]byte) got {
	var g got
	if opts.Oversize == nil {
		opts.Oversize = func() { g.overCalls++ }
	}
	d := NewDecoder(opts, func(ev Event) error {
		ev.Data = append([]byte{}, ev.Data...)
		g.events = append(g.events, ev)
		return nil
	})
	for _, c := range chunks {
		if err := d.Feed(c); err != nil {
			g.err = err
			break
		}
	}
	g.closeErr = d.Close()
	g.oversized = d.Oversized()
	g.retry, g.hasRetry = d.Retry()
	return g
}

func decodeString(opts Options, s string) got { return decodeChunks(opts, []byte(s)) }

func eventsEqual(a, b []Event) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type || a[i].ID != b[i].ID || !bytes.Equal(a[i].Data, b[i].Data) {
			return false
		}
	}
	return true
}

func TestDecoderWHATWGParsing(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []Event
	}{
		{"lf", "data: a\n\ndata: b\n\n", []Event{{Data: []byte("a")}, {Data: []byte("b")}}},
		{"crlf", "data: a\r\n\r\n", []Event{{Data: []byte("a")}}},
		{"cr", "data: a\r\rdata: b\r\r", []Event{{Data: []byte("a")}, {Data: []byte("b")}}},
		{"multiline data", "data: one\ndata:two\ndata:  three\n\n", []Event{{Data: []byte("one\ntwo\n three")}}},
		{"empty data dispatches", "data:\n\n", []Event{{Data: []byte{}}}},
		{"field without colon", "data\ndata\n\n", []Event{{Data: []byte("\n")}}},
		{"no data no dispatch", "event: ping\n\nid: 7\n\n", nil},
		{"type and id", "event: delta\nid: 42\ndata: x\n\n", []Event{{Type: "delta", ID: "42", Data: []byte("x")}}},
		{"type resets, id persists", "event: a\nid: 1\ndata: x\n\ndata: y\n\n", []Event{{Type: "a", ID: "1", Data: []byte("x")}, {ID: "1", Data: []byte("y")}}},
		{"type reset by blank without data", "event: a\n\ndata: y\n\n", []Event{{Data: []byte("y")}}},
		{"id with NUL ignored", "id: 1\ndata: x\n\nid: 2\x00\ndata: y\n\n", []Event{{ID: "1", Data: []byte("x")}, {ID: "1", Data: []byte("y")}}},
		{"empty id resets", "id: 1\ndata: x\n\nid\ndata: y\n\n", []Event{{ID: "1", Data: []byte("x")}, {Data: []byte("y")}}},
		{"comments and unknown fields", ": hello\nfoo: bar\ndata: x\n\n", []Event{{Data: []byte("x")}}},
		{"bom stripped once", "\xef\xbb\xbfdata: x\n\n\xef\xbb\xbfdata: y\n\n", []Event{{Data: []byte("x")}}},
		{"only one space removed", "data:   x \n\n", []Event{{Data: []byte("  x ")}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := decodeString(Options{}, tc.in)
			if g.err != nil || g.closeErr != nil {
				t.Fatalf("errors: %v %v", g.err, g.closeErr)
			}
			if !eventsEqual(g.events, tc.want) {
				t.Fatalf("events %+v, want %+v", g.events, tc.want)
			}
		})
	}
}

func TestDecoderRetryField(t *testing.T) {
	g := decodeString(Options{}, "retry: 1500\n\nretry: 12x\n\n")
	if !g.hasRetry || g.retry != 1500*time.Millisecond {
		t.Fatalf("retry = %v %v", g.retry, g.hasRetry)
	}
	g = decodeString(Options{}, "retry: -1\n\nretry:\n\n")
	if g.hasRetry {
		t.Fatal("invalid retry accepted")
	}
	g = decodeString(Options{}, "retry: 99999999999999999999999\n\n")
	if !g.hasRetry || g.retry <= 0 {
		t.Fatalf("huge retry = %v %v", g.retry, g.hasRetry)
	}
}

func TestDecoderCRLFSplitAcrossChunks(t *testing.T) {
	g := decodeChunks(Options{}, []byte("data: a\r"), []byte("\ndata: b\r"), []byte("\n\r"), []byte("\n"))
	if !eventsEqual(g.events, []Event{{Data: []byte("a\nb")}}) || g.closeErr != nil {
		t.Fatalf("%+v %v", g.events, g.closeErr)
	}
	// An empty chunk between CR and LF keeps the pairing.
	g = decodeChunks(Options{}, []byte("data: a\r"), nil, []byte("\n\r\n"))
	if !eventsEqual(g.events, []Event{{Data: []byte("a")}}) {
		t.Fatalf("%+v", g.events)
	}
}

func TestDecoderIncompleteEnd(t *testing.T) {
	for _, in := range []string{"data: x", "data: x\n", "data: x\n\n: trailing comment\n", "event: y\n"} {
		g := decodeString(Options{}, in)
		if !errors.Is(g.closeErr, ErrIncomplete) {
			t.Fatalf("%q: Close = %v", in, g.closeErr)
		}
		if strings.HasPrefix(in, "data: x\n\n") != (len(g.events) == 1) {
			t.Fatalf("%q: dispatched %d events", in, len(g.events))
		}
	}
	g := decodeString(Options{DispatchIncomplete: true}, "data: a\n\ndata: x")
	if g.closeErr != nil || !eventsEqual(g.events, []Event{{Data: []byte("a")}, {Data: []byte("x")}}) {
		t.Fatalf("dispatch incomplete: %+v %v", g.events, g.closeErr)
	}
	d := NewDecoder(Options{}, func(Event) error { return nil })
	// Close is idempotent: a second call reports the same completeness.
	first, second := d.Close(), d.Close()
	if first != nil || second != nil {
		t.Fatal("empty stream is complete")
	}
	if !errors.Is(d.Feed([]byte("data: x\n\n")), ErrClosed) {
		t.Fatal("Feed after Close accepted")
	}
}

func TestDecoderBoundsFail(t *testing.T) {
	g := decodeString(Options{MaxLineBytes: 8}, "data: 12345\n\n")
	if !errors.Is(g.err, ErrLineTooLong) || len(g.events) != 0 {
		t.Fatalf("line: %v %+v", g.err, g.events)
	}
	if !errors.Is(g.closeErr, ErrLineTooLong) {
		t.Fatalf("sticky error lost: %v", g.closeErr)
	}
	g = decodeString(Options{MaxEventBytes: 5}, "data: 123\ndata: 45\n\n")
	if !errors.Is(g.err, ErrEventTooLarge) {
		t.Fatalf("event: %v", g.err)
	}
	// Exactly at the bound is accepted: "123\n4" is five bytes.
	g = decodeString(Options{MaxEventBytes: 5}, "data: 123\ndata: 4\n\n")
	if g.err != nil || len(g.events) != 1 {
		t.Fatalf("at bound: %v %+v", g.err, g.events)
	}
}

func TestDecoderBoundsSkip(t *testing.T) {
	opts := Options{MaxLineBytes: 16, MaxEventBytes: 8, SkipOversized: true}
	g := decodeString(opts, "data: ok\n\ndata: "+strings.Repeat("x", 40)+"\ndata: tail\n\ndata: 12345\ndata: 6789\n\ndata: next\n\n")
	if g.err != nil || g.closeErr != nil {
		t.Fatalf("errors %v %v", g.err, g.closeErr)
	}
	if !eventsEqual(g.events, []Event{{Data: []byte("ok")}, {Data: []byte("next")}}) {
		t.Fatalf("events %+v", g.events)
	}
	if !g.oversized || g.overCalls != 2 {
		t.Fatalf("oversized=%v calls=%d", g.oversized, g.overCalls)
	}
}

func TestDecoderFieldHookAndDispatchError(t *testing.T) {
	refuse := errors.New("refused")
	opts := Options{Field: func(name, value []byte) error {
		if string(name) == "foo" {
			return refuse
		}
		return nil
	}}
	g := decodeString(opts, ": comments are not fields\ndata: x\n\nfoo: 1\ndata: y\n\n")
	if !errors.Is(g.err, refuse) || len(g.events) != 1 {
		t.Fatalf("%v %+v", g.err, g.events)
	}
	stop := errors.New("stop")
	d := NewDecoder(Options{}, func(Event) error { return stop })
	if err := d.Feed([]byte("data: a\n\ndata: b\n\n")); !errors.Is(err, stop) {
		t.Fatalf("dispatch error = %v", err)
	}
}

func TestDecodeReader(t *testing.T) {
	var events []string
	err := Decode(iotest.HalfReader(strings.NewReader("data: a\r\n\r\ndata: b\r\r")), Options{}, func(ev Event) error {
		events = append(events, string(ev.Data))
		return nil
	})
	if err != nil || strings.Join(events, ",") != "a,b" {
		t.Fatalf("%v %v", err, events)
	}
	readErr := errors.New("read")
	if err := Decode(iotest.ErrReader(readErr), Options{}, func(Event) error { return nil }); !errors.Is(err, readErr) {
		t.Fatalf("read error = %v", err)
	}
}

func TestAppendEventRoundTrip(t *testing.T) {
	for _, ev := range []Event{
		{Data: []byte("x")},
		{Data: nil},
		{Type: "delta", ID: "9", Data: []byte("a\nb\r\nc\rd")},
		{Data: []byte("\n")},
		{Data: []byte(" leading space")},
	} {
		frame, err := AppendEvent(nil, ev)
		if err != nil {
			t.Fatal(err)
		}
		g := decodeChunks(Options{}, frame)
		want := ev
		want.Data = bytes.ReplaceAll(bytes.ReplaceAll(ev.Data, []byte("\r\n"), []byte("\n")), []byte("\r"), []byte("\n"))
		if g.closeErr != nil || !eventsEqual(g.events, []Event{want}) {
			t.Fatalf("%q decoded as %+v (%v)", frame, g.events, g.closeErr)
		}
	}
	frame, _ := AppendEvent(nil, Event{Type: "message", Data: []byte("line1\nline2")})
	if string(frame) != "event: message\ndata: line1\ndata: line2\n\n" {
		t.Fatalf("frame %q", frame)
	}
	for _, bad := range []Event{{Type: "a\nb"}, {ID: "1\r"}, {ID: "1\x00"}} {
		if _, err := AppendEvent(nil, bad); !errors.Is(err, ErrInvalidField) {
			t.Fatalf("%+v accepted", bad)
		}
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestWriteEvent(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteEvent(&buf, Event{Type: "stats", Data: []byte("{}")}); err != nil || buf.String() != "event: stats\ndata: {}\n\n" {
		t.Fatalf("%v %q", err, buf.String())
	}
	if err := WriteEvent(shortWriter{}, Event{Data: []byte("x")}); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write = %v", err)
	}
	if err := WriteEvent(&buf, Event{Type: "a\nb"}); !errors.Is(err, ErrInvalidField) {
		t.Fatalf("invalid = %v", err)
	}
}
