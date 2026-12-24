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

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// relayStream runs the relay of an upstream that has answered with a stream, and
// gives the caller what a broken one is answered with.
func relayStream(g *Gateway, w http.ResponseWriter, r *http.Request, op Operation, lease execution.Lease, media string, body io.Reader) {
	_, trace := execution.TraceDispatch(r.Context())
	x := &exchange{g: g, w: w, r: r, op: op, trace: trace, response: &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {media}}, Body: io.NopCloser(body),
	}}
	if lease != nil {
		x.run = &executionRun{ctx: r.Context(), lease: lease}
	}
	x.endBroken(x.relayEvents())
}

const sseMedia = "text/event-stream"

// Replay the same native bytes through both gateway paths. Advisory observation
// may suppress evidence but must preserve the relay. A lease controls the tail,
// and a tail that it refuses is replaced by an error.
func TestStreamTerminalEvidence(t *testing.T) {
	const start = "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude\",\"usage\":{\"input_tokens\":3,\"cache_read_input_tokens\":0,\"cache_creation_input_tokens\":0}}}\r\n\r\n"
	const delta = "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n"
	const stop = "data: {\"type\":\"message_stop\"}\n\n"
	const gemini = "data: " + controlledResponse + "\n\n"
	const messages = "anthropic.messages"
	const chat = "openai.v1.chat-completions"
	const generate = "models.streamGenerateContent"
	for _, tc := range []struct {
		name, op, wire, held string
		output               int64  // positive for a complete stream
		code                 string // of the error that ends a leased stream that is not
	}{
		{"messages", messages, start + delta + stop, "message_delta", 4, ""},
		{"missing stop", messages, start + delta, "message_delta", 0, "UPSTREAM_RESPONSE_INCOMPLETE"},
		{"stop without a reason", messages, start + stop, "message_stop", 0, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"reordered messages", messages, delta + start + stop, "message_delta", 0, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"late content", messages, start + delta + "data: {\"type\":\"content_block_delta\"}\n\n" + stop, "message_delta", 0, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"duplicate start", messages, start + start + delta + stop, "message_delta", 0, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"chat and heartbeat", chat, openAIStream + ": ping\r\n\r\n", "finish_reason\":\"stop", 7, ""},
		{"data after done", chat, openAIStream + "data: {}\n\n", "[DONE]", 0, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"partial done", chat, strings.TrimSuffix(openAIStream, "\n"), "[DONE]", 0, "UPSTREAM_RESPONSE_INCOMPLETE"},
		{"malformed tail", generate, gemini + "data: {\n\n", "finishReason", 0, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"provider error", generate, gemini + "event: error\ndata: {\"code\":503}\n\n", "finishReason", 0, "UPSTREAM_STREAM_ERROR"},
		{"typed error", generate, gemini + "data: {\"type\":\"error\"}\n\n", "finishReason", 0, "UPSTREAM_STREAM_ERROR"},
		{"malformed usage", generate, gemini + "data: {\"usageMetadata\":{\"totalTokenCount\":\"bad\"}}\n\n", "finishReason", 0, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := Operation{ID: tc.op}
			for _, controlled := range []bool{false, true} {
				for _, reader := range []io.Reader{strings.NewReader(tc.wire), iotest.OneByteReader(strings.NewReader(tc.wire))} {
					g := &Gateway{}
					var terminal []UsageObservation
					g.options.Observe = func(_ context.Context, _ Owner, v UsageObservation) {
						if v.Terminal {
							terminal = append(terminal, v)
						}
					}
					r := httptest.NewRequest(http.MethodPost, "/", nil)
					w := httptest.NewRecorder()
					lease := &modelLease{}
					success := tc.output > 0
					if controlled {
						relayStream(g, w, r, op, lease, sseMedia, reader)
						if len(lease.results) != 1 || lease.isSettled() != success || (lease.results[0].Err == nil) != success || len(lease.terminalObservations()) != len(terminal) {
							t.Errorf("invalid lease result %+v, terminal observations %d", lease.results, len(lease.terminalObservations()))
						}
						protocol := execution.ProtocolIncomplete
						if success || tc.code == "UPSTREAM_STREAM_ERROR" {
							protocol = execution.ProtocolComplete // nothing follows an error of the provider
						}
						if len(lease.results) == 1 && lease.results[0].Evidence.Protocol != protocol {
							t.Errorf("protocol reported as %+v, want %s", lease.results[0].Evidence, protocol)
						}
						if !success && strings.Contains(w.Body.String(), tc.held) {
							t.Errorf("exposed uncertain tail %q", tc.held)
						}
						event := strings.Contains(w.Body.String(), strings.ToLower(tc.code))
						if !success && w.Header().Get(errorcode.Header) != tc.code && !event {
							t.Errorf("a refused tail ends as %d %v %q", w.Code, w.Header(), w.Body)
						}
					} else {
						relayStream(g, w, r, op, nil, sseMedia, reader)
					}
					if (!controlled || success) && w.Body.String() != tc.wire {
						t.Errorf("controlled=%v: changed native bytes", controlled)
					}
					if success && (len(terminal) != 1 || terminal[0].Counters["output_tokens"] != tc.output) || !success && len(terminal) != 0 {
						t.Errorf("controlled=%v: invalid terminal evidence %+v", controlled, terminal)
					}
				}
			}
		})
	}
}

// A decoded map can hide duplicate keys or misleading nested fields. Validate
// the raw event before settling and apply provider errors only at the root.
func TestSSEDecodedPayloadContracts(t *testing.T) {
	const final = "data: " + controlledResponse + "\n\n"
	for _, tc := range []struct {
		name, payload string
		code          string // the refusal of a leased stream, or empty for a complete one
	}{
		{"nested error", `{"delta":{"error":true},"error":null}`, ""},
		{"escaped error key", `{"\u0065rror":{"code":502}}`, "UPSTREAM_STREAM_ERROR"},
		{"escaped error type", `{"type":"err\u006fr"}`, "UPSTREAM_STREAM_ERROR"},
		{"duplicate", `{"delta":"a","d\u0065lta":"b"}`, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"conflicting envelope", `{"usage":{"input_tokens":3},"response":{"usage":{"input_tokens":4}}}`, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := final + "data: " + tc.payload + "\n\n"
			complete := tc.code == ""
			for _, controlled := range []bool{true, false} {
				g := &Gateway{}
				terminal := 0
				g.options.Observe = func(_ context.Context, _ Owner, usage UsageObservation) {
					if usage.Terminal {
						terminal++
					}
				}
				w := httptest.NewRecorder()
				r := httptest.NewRequest(http.MethodPost, "/", nil)
				op := Operation{ID: "models.streamGenerateContent"}
				if controlled {
					lease := &modelLease{}
					relayStream(g, w, r, op, lease, sseMedia, strings.NewReader(wire))
					if lease.isSettled() != complete || len(lease.results) != 1 {
						t.Fatal("invalid terminal settlement")
					}
				} else {
					relayStream(g, w, r, op, nil, sseMedia, strings.NewReader(wire))
				}
				if controlled && !complete {
					// No event was delivered before the refused one, so there is still a status.
					wantRefusal(t, w, 502, tc.code, "false")
				} else if w.Body.String() != wire {
					t.Fatalf("controlled=%v: changed native bytes: %q", controlled, w.Body)
				}
				if (terminal == 1) != complete || terminal > 1 {
					t.Fatalf("controlled=%v: %d terminal observations", controlled, terminal)
				}
			}
		})
	}
}

type interruptedStreamWriter struct {
	*httptest.ResponseRecorder
	short bool
}

func (w interruptedStreamWriter) Write(p []byte) (int, error) {
	if w.short {
		return w.ResponseRecorder.Write(p[:len(p)-1])
	}
	return w.ResponseRecorder.Write(p)
}

func (w interruptedStreamWriter) FlushError() error { return io.ErrClosedPipe }

func TestStreamBackpressureAndDisconnect(t *testing.T) {
	t.Run("blocked write holds the next read", func(t *testing.T) {
		// The lease and provider read cursor cannot advance during Write.
		// Release synchronously to avoid a scheduler-dependent timing test.
		const first = ": heartbeat\n\n"
		rest := strings.NewReader(openAIStream)
		lease := &modelLease{}
		w := modelAckWriter{ResponseRecorder: httptest.NewRecorder(), onWrite: func(data []byte) {
			if string(data) == first && (rest.Len() != len(openAIStream) || len(lease.results) != 0) {
				t.Error("advanced upstream while the first frame was undelivered")
			}
			if bytes.Contains(data, []byte("[DONE]")) && !lease.isSettled() {
				t.Error("published a terminal marker before durable settlement")
			}
		}}
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		g := &Gateway{}
		relayStream(g, w, r, Operation{ID: "openai.v1.chat-completions"}, lease, sseMedia, io.MultiReader(strings.NewReader(first), rest))
		if w.Body.String() != first+openAIStream || !lease.isSettled() || len(lease.results) != 1 {
			t.Fatalf("stream did not resume cleanly: %+v", lease.results)
		}
	})
	const prefix = ": ready\n\n"
	for _, short := range []bool{false, true} {
		for _, controlled := range []bool{false, true} {
			// Make the next frame available only on the next upstream Read.
			// A failed downstream delivery must prevent even that read.
			rest := strings.NewReader(openAIStream)
			reader := io.MultiReader(strings.NewReader(prefix), rest)
			w := interruptedStreamWriter{httptest.NewRecorder(), short}
			r := httptest.NewRequest(http.MethodPost, "/", nil)
			g := &Gateway{}
			g.options.Observe = func(context.Context, Owner, UsageObservation) { t.Error("observed data beyond disconnect") }
			op := Operation{ID: "openai.v1.chat-completions"}
			if controlled {
				lease := &modelLease{}
				relayStream(g, w, r, op, lease, sseMedia, reader)
				want := io.ErrClosedPipe
				if short {
					want = io.ErrShortWrite
				}
				if len(lease.results) != 1 || !errors.Is(lease.results[0].Err, want) || lease.isSettled() {
					t.Errorf("short write=%v: lost downstream failure %+v", short, lease.results)
				}
			} else {
				relayStream(g, w, r, op, nil, sseMedia, reader)
			}
			if rest.Len() != len(openAIStream) {
				t.Errorf("controlled=%v short write=%v: continued reading after disconnect", controlled, short)
			}
		}
	}
}

func TestBedrockStreamTerminalEvidence(t *testing.T) {
	stop := bedrockFrame("messageStop", `{"stopReason":"end_turn"}`)
	metadata := bedrockFrame("metadata", `{"usage":{"inputTokens":13,"outputTokens":52,"totalTokens":65}}`)
	exception := encodeEventMessage([][2]string{{":message-type", "exception"}}, []byte(`{}`))
	for _, tc := range []struct {
		name   string
		frames [][]byte
		code   string
	}{
		{"missing stop", [][]byte{metadata}, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"empty stop", [][]byte{bedrockFrame("messageStop", `{}`), metadata}, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"duplicate metadata", [][]byte{stop, metadata, metadata}, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"metadata that is no object", [][]byte{stop, bedrockFrame("metadata", `null`)}, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"content after the stop", [][]byte{stop, bedrockFrame("contentBlockDelta", `{}`), metadata}, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"exception in tail", [][]byte{stop, metadata, exception}, "UPSTREAM_STREAM_ERROR"},
		{"cut in tail", [][]byte{stop, metadata[:len(metadata)-1]}, "UPSTREAM_RESPONSE_INCOMPLETE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", nil)
			w := httptest.NewRecorder()
			wire := iotest.OneByteReader(bytes.NewReader(bytes.Join(tc.frames, nil)))
			lease := &modelLease{}
			relayStream(&Gateway{}, w, r, Operation{ID: "bedrock.converse-stream"}, lease, eventStreamMedia, wire)
			if len(lease.results) != 1 || lease.results[0].Err == nil || len(lease.terminalObservations()) != 0 || bytes.Contains(w.Body.Bytes(), stop) || bytes.Contains(w.Body.Bytes(), metadata) {
				t.Errorf("released or settled incomplete tail: bytes=%d results=%+v", w.Body.Len(), lease.results)
			}
			if w.Header().Get(errorcode.Header) != tc.code {
				t.Errorf("ended with %d %v %q, want %s", w.Code, w.Header(), w.Body, tc.code)
			}
			// An exception is the provider's last message. A quota that counts requests
			// settles that exchange.
			if complete := tc.code == "UPSTREAM_STREAM_ERROR"; len(lease.results) == 1 && lease.results[0].ResponseComplete != complete {
				t.Errorf("settled as complete %t, want %t", !complete, complete)
			}
		})
	}
}

// The end of an answer that waits for its settlement is bounded as a whole, not only
// event by event.
func TestWithheldEndIsBounded(t *testing.T) {
	for _, test := range []struct {
		op, media string
		bound     int
		end       func(half string) string
	}{
		{"openai.v1.chat-completions", sseMedia, int(DefaultMaxSSEFrameBytes), func(half string) string {
			return `data: {"choices":[{"finish_reason":"stop"}],"x":"` + half + "\"}\n\n: " + half + "\n\n"
		}},
		{"bedrock.converse-stream", eventStreamMedia, maxEventMessage, func(half string) string {
			return string(bedrockFrame("messageStop", `{"stopReason":"end_turn","x":"`+half+`"}`)) +
				string(bedrockFrame("metadata", `{"usage":{"inputTokens":1,"outputTokens":1,"totalTokens":2},"x":"`+half+`"}`))
		}},
	} {
		t.Run(test.op, func(t *testing.T) {
			lease := &modelLease{}
			w := httptest.NewRecorder()
			wire := test.end(strings.Repeat("x", test.bound/2))
			relayStream(&Gateway{}, w, httptest.NewRequest(http.MethodPost, "/", nil), Operation{ID: test.op}, lease, test.media, strings.NewReader(wire))
			wantRefusal(t, w, 502, "UPSTREAM_RESPONSE_TOO_LARGE", "false")
			if len(lease.results) != 1 || lease.results[0].Err == nil || len(lease.terminalObservations()) != 0 {
				t.Errorf("settled as %+v", lease.results)
			}
		})
	}
}

// The provider can send full frames with an impossible event sequence.
// Do not bill an extra image or promote a transcript event on an image route.
func TestMediaStreamTerminalEvidence(t *testing.T) {
	const image = "data: {\"type\":\"image_generation.completed\",\"b64_json\":\"B\"}\n\n"
	const done = "data: [DONE]\n\n"
	for _, tc := range []struct{ name, stream, code string }{
		{"more images than requested", image + image, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"error after completion", image + "event: error\ndata: {}\n\n", "UPSTREAM_STREAM_ERROR"},
		{"wrong media type", "data: {\"type\":\"transcript.text.done\"}\n\n", "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"premature marker", done + image, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"marker without an image", done, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"late data", image + done + "data: {}\n\n", "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
		{"malformed event", "data: {\n\n" + image, "UPSTREAM_RESPONSE_UNACKNOWLEDGED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, lease := mediaGateway(t, []string{"openai.v1.images-generations"}, []string{"fixture-image"}, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.stream)
			}, nil)
			w := serve(t, g, "POST", "/v1/images/generations", `{"model":"fixture-image","prompt":"x","n":1,"stream":true}`, "")
			wantRefusal(t, w, 502, tc.code, "false")
			if len(lease.results) != 1 || lease.results[0].Err == nil || len(lease.terminalObservations()) != 0 {
				t.Errorf("settled invalid media sequence: results=%+v", lease.results)
			}
		})
	}
}

func TestSpeechOptionalSentinelPreserved(t *testing.T) {
	const stream = "data: {\"type\":\"speech.audio.delta\",\"audio\":\"QQ==\"}\n\ndata: [DONE]\n\n"
	g, lease := mediaGateway(t, []string{"openai.v1.audio-speech"}, []string{"fixture-tts"}, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	}, nil)
	w := serve(t, g, "POST", "/v1/audio/speech", `{"model":"fixture-tts","input":"hi","voice":"alloy","stream_format":"sse"}`, "")
	if w.Body.String() != stream || len(lease.results) != 1 || !lease.results[0].ResponseComplete || lease.results[0].Terminal {
		t.Errorf("speech stream changed: bytes=%d results=%+v", w.Body.Len(), lease.results)
	}
}
