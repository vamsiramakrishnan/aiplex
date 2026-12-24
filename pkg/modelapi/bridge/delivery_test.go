package bridge

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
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

// A stream that breaks off ends with an error event in the caller's wire. It has the
// code of the upstream's event, be it the provider's or the one with which the gateway
// ends a broken stream. No stop follows, although the answer was one event from it.
func TestBridgeErrorFramePerWire(t *testing.T) {
	const message = "what went wrong"
	const claude = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"m\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n"
	const claudeStop = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	const claudeError = "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"" + message + "\"}}\n\n"
	for _, tc := range []struct {
		bridge           string
		upstream, caller modelapi.StreamWire
		answer, stop     string
		failure, code    string // the provider's own error event
	}{
		{
			GenAIToAnthropic, modelapi.StreamMessages, modelapi.StreamGoogle,
			claude, claudeStop, claudeError, "overloaded_error",
		},
		{
			OpenAIChatToAnthropic, modelapi.StreamMessages, modelapi.StreamOpenAI,
			claude, claudeStop, claudeError, "overloaded_error",
		},
		{
			AnthropicToOpenAIChat, modelapi.StreamOpenAI, modelapi.StreamMessages,
			"data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}\n\n",
			"data: [DONE]\n\n",
			"data: {\"error\":{\"type\":\"server_error\",\"code\":\"engine_overloaded\",\"message\":\"" + message + "\"}}\n\n", "engine_overloaded",
		},
		{
			AnthropicToGenAI, modelapi.StreamGoogle, modelapi.StreamMessages,
			"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hello\"}]},\"finishReason\":\"STOP\"}],\"modelVersion\":\"m\"}\n\n",
			"",
			"data: {\"error\":{\"code\":503,\"status\":\"UNAVAILABLE\",\"message\":\"" + message + "\"}}\n\n", "UNAVAILABLE",
		},
	} {
		for _, end := range []struct {
			name, event, want string
			untranslatable    bool
		}{
			{
				name:  "cut",
				event: string(modelapi.StreamErrorEvent(tc.upstream, http.StatusBadGateway, "UPSTREAM_RESPONSE_INCOMPLETE", message)),
				want:  string(modelapi.StreamErrorEvent(tc.caller, http.StatusBadGateway, "UPSTREAM_RESPONSE_INCOMPLETE", message)),
			},
			{
				name:  "timeout",
				event: string(modelapi.StreamErrorEvent(tc.upstream, http.StatusGatewayTimeout, "UPSTREAM_TIMEOUT", message)),
				want:  string(modelapi.StreamErrorEvent(tc.caller, http.StatusGatewayTimeout, "UPSTREAM_TIMEOUT", message)),
			},
			{
				name:  "provider error",
				event: tc.failure,
				want:  string(modelapi.StreamErrorEvent(tc.caller, http.StatusBadGateway, tc.code, message)),
			},
			{
				name:  "provider error without a code",
				event: "event: error\ndata: {\"type\":\"error\",\"error\":\"" + message + "\"}\n\n",
				want:  string(modelapi.StreamErrorEvent(tc.caller, http.StatusBadGateway, "UPSTREAM_STREAM_ERROR", "upstream stream error")),
			},
			{
				name:           "event over the size bound",
				event:          "data: " + strings.Repeat("x", maxSSELineBytes) + "\n\n",
				want:           string(modelapi.StreamErrorEvent(tc.caller, http.StatusBadGateway, "bridge_error", "upstream response could not be translated")),
				untranslatable: true,
			},
			{
				name:           "damaged event",
				event:          "data: {\"type\":\"content_block_delta\",\"index\":0\n\n",
				want:           string(modelapi.StreamErrorEvent(tc.caller, http.StatusBadGateway, "bridge_error", "upstream response could not be translated")),
				untranslatable: true,
			},
		} {
			t.Run(tc.bridge+"/"+end.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				w := NewResponseWriter(rec, tc.bridge, "m", true)
				if _, err := io.WriteString(w, tc.answer); err != nil {
					t.Fatal(err)
				}
				answer := bytes.Clone(rec.Body.Bytes())
				if !bytes.Contains(answer, []byte("hello")) {
					t.Fatalf("the answer was not translated: %s", answer)
				}
				if _, err := io.WriteString(w, end.event); (err != nil) != end.untranslatable {
					t.Fatalf("write returned %v", err)
				}
				_, _ = io.WriteString(w, tc.answer+tc.stop) // comes too late
				if err := w.Finish(); (err != nil) != end.untranslatable {
					t.Fatalf("finish returned %v", err)
				}
				if got := strings.TrimPrefix(rec.Body.String(), string(answer)); got != end.want {
					t.Fatalf("the stream ended with\n%s\nwant\n%s", got, end.want)
				}
			})
		}
	}
}
