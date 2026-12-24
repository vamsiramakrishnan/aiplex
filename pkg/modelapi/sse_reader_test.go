package modelapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

func TestSSEFrameStorageBounds(t *testing.T) {
	const small = "data: hello\n\n"
	large := "data: " + strings.Repeat("x", sseReaderBuffer*3) + "\n\n"
	input := newSSEFrameReader(strings.NewReader(small+small+large+small), len(large))
	ctx := context.Background()
	first, err := input.Next(ctx, 0)
	if err != nil || string(first) != small {
		t.Fatal("first event", err)
	}
	second, err := input.Next(ctx, 0)
	if err != nil || string(second) != small || &first[0] != &second[0] {
		t.Fatal("ordinary frame storage was not reused")
	}
	for _, want := range []string{large, small} {
		raw, err := input.Next(ctx, 0)
		if err != nil || string(raw) != want || cap(input.scratch) > sseReaderBuffer {
			t.Fatalf("frame length %d, retained capacity %d, error %v", len(raw), cap(input.scratch), err)
		}
	}
}

func TestSSEFieldOwnership(t *testing.T) {
	const first = ": ping\r\nid: first\r\nevent: start\r\ndata: one\r\n\r\n"
	const second = ": ping\r\nid: other\r\nevent: final\r\ndata: two\r\n\r\n"
	input := newSSEFrameReader(strings.NewReader(first+second), 1024)
	raw, err := input.Next(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	data, id, event := sseFields(raw)
	if string(data) != "one" || &data[0] != &raw[bytes.Index(raw, data)] || cap(data) != len(data) {
		t.Fatal("single-line data must be a capacity-limited slice of the frame")
	}
	if _, err := input.Next(t.Context(), 0); err != nil || id != "first" || event != "start" {
		t.Fatal("retained event metadata changed on the next read")
	}
	const multi = "data: lo\r\n: comment\r\ndata:  ng\r\ndata:\r\ndata:last\r\n\r\n"
	frame := []byte(multi)
	data, _, _ = sseFields(frame)
	if string(data) != "lo\n ng\n\nlast" || string(frame) != multi {
		t.Fatal("multiline decode changed native bytes or line joining")
	}
}

func TestSSEReaderPreservesFramesAcrossReadBoundaries(t *testing.T) {
	first := ": heartbeat\r\nid: event-1\r\ndata: first\r\ndata: second\r\n\r\n"
	// A last ReadSlice fragment containing only '\n' is not a blank line.
	long := "data: " + strings.Repeat("x", (32<<10)-6) + "\ndata: continuation\n\n"
	for _, reader := range []io.Reader{strings.NewReader(first + long), iotest.OneByteReader(strings.NewReader(first + long))} {
		input := newSSEFrameReader(reader, 64<<10)
		for _, want := range []string{first, long} {
			got, err := input.Next(context.Background(), 0)
			if err != nil || string(got) != want {
				t.Fatalf("frame changed or split: len=%d want=%d err=%v", len(got), len(want), err)
			}
		}
		if got, err := input.Next(context.Background(), 0); len(got) != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("unclean ending: %q %v", got, err)
		}
	}
}

func TestSSEReaderBoundsFramesTogetherWithRetainedTerminalTail(t *testing.T) {
	frame := "data: final\n\n"
	for _, test := range []struct {
		max, retained int
		wantBound     bool
	}{
		{len(frame), 0, false}, {len(frame) - 1, 0, true}, {len(frame) + 5, 5, false},
		{len(frame) + 5, 6, true}, {len(frame), -1, true}, {0, 0, true},
	} {
		_, err := newSSEFrameReader(strings.NewReader(frame), test.max).Next(context.Background(), test.retained)
		if errors.Is(err, errSSEFrameBound) != test.wantBound {
			t.Fatalf("bounds=%+v err=%v", test, err)
		}
	}
	if _, err := newSSEFrameReader(strings.NewReader(strings.Repeat(": comment\n", 100)), 128).Next(context.Background(), 0); !errors.Is(err, errSSEFrameBound) {
		t.Fatalf("unterminated hostile frame escaped the bound: %v", err)
	}
}

type cancelSSEReader struct {
	cancel context.CancelFunc
	read   bool
}

func (r *cancelSSEReader) Read(p []byte) (int, error) {
	if r.read {
		return 0, io.EOF
	}
	r.read = true
	r.cancel()
	return copy(p, "\n"), nil
}

func TestSSEReaderPartialEOFAndCancellationCannotCompleteAFrame(t *testing.T) {
	partial := "data: partial\n"
	raw, err := newSSEFrameReader(strings.NewReader(partial), 128).Next(context.Background(), 0)
	if string(raw) != partial || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("partial EOF: %q %v", raw, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	reader := io.MultiReader(strings.NewReader("data: final\n"), &cancelSSEReader{cancel: cancel})
	raw, err = newSSEFrameReader(reader, 128).Next(ctx, 0)
	if len(raw) != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled frame released: %q %v", raw, err)
	}
	failed := iotest.ErrReader(io.ErrClosedPipe)
	if raw, err = newSSEFrameReader(failed, 128).Next(context.Background(), 0); len(raw) != 0 || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("I/O failure changed: %q %v", raw, err)
	}
}

func TestControlledSSEMultilineJSONSplitAtReaderBoundary(t *testing.T) {
	// Both data lines form one valid JSON event. Treating the newline-only
	// fragment as a delimiter would expose an invalid first event to the reducer.
	first := "data: {" + strings.Repeat(" ", (32<<10)-7) + "\n"
	frame := first + "data: " + strings.TrimPrefix(controlledResponse, "{") + "\n\n"
	lease := &modelLease{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, frame)
	}))
	defer upstream.Close()
	opts := options(t, upstream.URL, nil)
	opts.Execution = ExecutionPreparerFunc(func(context.Context, ExecutionRequest) (execution.Lease, error) { return lease, nil })
	g, err := NewGateway(surface(t, upstream.URL, "models.streamGenerateContent"), opts)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, controlledStreamPath+"?alt=sse", strings.NewReader(controlledBody))
	r.Header.Set("Content-Type", "application/json")
	w := modelAckWriter{ResponseRecorder: httptest.NewRecorder(), onWrite: func([]byte) {
		if !lease.isSettled() {
			t.Error("terminal native bytes preceded durable acknowledgement")
		}
	}}
	g.ServeHTTP(w, r)
	if w.Code != 200 || w.Body.String() != frame || !lease.isSettled() {
		t.Fatalf("multiline terminal event failed: status=%d bytes=%d want=%d results=%+v", w.Code, w.Body.Len(), len(frame), lease.results)
	}
}
