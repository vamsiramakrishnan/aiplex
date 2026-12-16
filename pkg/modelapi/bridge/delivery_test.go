package bridge

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

type interruptedDelivery struct {
	*httptest.ResponseRecorder
	writes, flushes, failAt int
	short                   bool
}

func (w *interruptedDelivery) Write(p []byte) (int, error) {
	w.writes++
	if w.short {
		return len(p) - 1, nil
	}
	return w.ResponseRecorder.Write(p)
}

func (w *interruptedDelivery) FlushError() error {
	w.flushes++
	if w.flushes == w.failAt {
		return io.ErrClosedPipe
	}
	return nil
}

func TestBridgeStopsAfterFailedDelivery(t *testing.T) {
	const stream = "data: {\"choices\":[{\"delta\":{\"content\":\"first\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	for _, tc := range []struct {
		fault  int
		short  bool
		want   error
		writes int
	}{
		{1, false, io.ErrClosedPipe, 0}, // failure publishing headers
		{2, false, io.ErrClosedPipe, 1}, // first translated frame
		{0, true, io.ErrShortWrite, 1},
	} {
		client := &interruptedDelivery{ResponseRecorder: httptest.NewRecorder(), failAt: tc.fault, short: tc.short}
		w := NewResponseWriter(client, AnthropicToOpenAIChat, "test-model", true)
		w.WriteHeader(http.StatusOK)
		_, first := w.Write([]byte(stream))
		_, retry := w.Write([]byte(stream))
		flush := http.NewResponseController(w).Flush()
		end, again := w.Finish(), w.Finish()
		for _, err := range []error{first, retry, flush, end, again} {
			if !errors.Is(err, tc.want) {
				t.Fatalf("bridge lost first delivery failure: expected %v, got %v, writes=%d", tc.want, err, client.writes)
			}
		}
		if client.writes != tc.writes || client.flushes > 2 {
			t.Fatalf("bridge continued after failure: %d writes, %d flushes", client.writes, client.flushes)
		}
	}
}
