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

// Replay the same native bytes through both gateway paths. Advisory observation
// may suppress evidence but must preserve the relay. A lease controls the tail.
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
		output               int64 // positive for a complete stream
	}{
		{"messages", messages, start + delta + stop, "message_delta", 4},
		{"missing stop", messages, start + delta, "message_delta", 0},
		{"reordered messages", messages, delta + start + stop, "message_delta", 0},
		{"late content", messages, start + delta + "data: {\"type\":\"content_block_delta\"}\n\n" + stop, "message_delta", 0},
		{"duplicate start", messages, start + start + delta + stop, "message_delta", 0},
		{"chat and heartbeat", chat, openAIStream + ": ping\r\n\r\n", "finish_reason\":\"stop", 7},
		{"data after done", chat, openAIStream + "data: {}\n\n", "[DONE]", 0},
		{"partial done", chat, strings.TrimSuffix(openAIStream, "\n"), "[DONE]", 0},
		{"malformed tail", generate, gemini + "data: {\n\n", "finishReason", 0},
		{"provider error", generate, gemini + "event: error\ndata: {\"code\":503}\n\n", "finishReason", 0},
		{"typed error", generate, gemini + "data: {\"type\":\"error\"}\n\n", "finishReason", 0},
		{"malformed usage", generate, gemini + "data: {\"usageMetadata\":{\"totalTokenCount\":\"bad\"}}\n\n", "finishReason", 0},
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
						run := &executionRun{ctx: r.Context(), lease: lease}
						_ = g.copyControlledSSE(w, r, reader, Owner{}, op, run, 200, nil)
						if len(lease.results) != 1 || lease.isSettled() != success || (lease.results[0].Err == nil) != success || len(lease.terminalObservations()) != len(terminal) {
							t.Errorf("invalid lease result %+v, terminal observations %d", lease.results, len(lease.terminalObservations()))
						}
						if !success && len(lease.results) == 1 && lease.results[0].Evidence.Protocol != execution.ProtocolIncomplete {
							t.Errorf("incomplete protocol reported as %+v", lease.results[0].Evidence)
						}
						if !success && strings.Contains(w.Body.String(), tc.held) {
							t.Errorf("exposed uncertain tail %q", tc.held)
						}
					} else {
						g.copySSE(w, r, reader, Owner{}, op)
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
		complete      bool
	}{
		{"nested error", `{"delta":{"error":true},"error":null}`, true},
		{"escaped error key", `{"\u0065rror":{"code":502}}`, false},
		{"escaped error type", `{"type":"err\u006fr"}`, false},
		{"duplicate", `{"delta":"a","d\u0065lta":"b"}`, false},
		{"conflicting envelope", `{"usage":{"input_tokens":3},"response":{"usage":{"input_tokens":4}}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := final + "data: " + tc.payload + "\n\n"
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
				want := wire
				if controlled {
					lease := &modelLease{}
					_ = g.copyControlledSSE(w, r, strings.NewReader(wire), Owner{}, op, &executionRun{ctx: r.Context(), lease: lease}, 200, nil)
					if lease.isSettled() != tc.complete || len(lease.results) != 1 {
						t.Fatal("invalid terminal settlement")
					}
					if !tc.complete {
						want = ""
					}
				} else {
					g.copySSE(w, r, strings.NewReader(wire), Owner{}, op)
				}
				if w.Body.String() != want || (tc.complete && terminal != 1) || (!tc.complete && terminal != 0) {
					t.Fatalf("controlled=%v: %d bytes, %d terminal observations", controlled, w.Body.Len(), terminal)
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
		_ = g.copyControlledSSE(w, r, io.MultiReader(strings.NewReader(first), rest), Owner{}, Operation{ID: "openai.v1.chat-completions"}, &executionRun{ctx: r.Context(), lease: lease}, 200, nil)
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
				_ = g.copyControlledSSE(w, r, reader, Owner{}, op, &executionRun{ctx: r.Context(), lease: lease}, 200, nil)
				want := io.ErrClosedPipe
				if short {
					want = io.ErrShortWrite
				}
				if len(lease.results) != 1 || !errors.Is(lease.results[0].Err, want) || lease.isSettled() {
					t.Errorf("short write=%v: lost downstream failure %+v", short, lease.results)
				}
			} else {
				g.copySSE(w, r, reader, Owner{}, op)
			}
			if rest.Len() != len(openAIStream) {
				t.Errorf("controlled=%v short write=%v: continued reading after disconnect", controlled, short)
			}
		}
	}
}

type cancelStreamAtEOF struct{ cancel context.CancelFunc }

func (r cancelStreamAtEOF) Read([]byte) (int, error) { r.cancel(); return 0, io.EOF }

func TestBedrockStreamTerminalEvidence(t *testing.T) {
	stop := bedrockFrame("messageStop", `{"stopReason":"end_turn"}`)
	metadata := bedrockFrame("metadata", `{"usage":{"inputTokens":13,"outputTokens":52,"totalTokens":65}}`)
	exception := encodeEventMessage([][2]string{{":message-type", "exception"}}, []byte(`{}`))
	for _, tc := range []struct {
		name   string
		frames [][]byte
		cancel bool
	}{
		{"missing stop", [][]byte{metadata}, false},
		{"empty stop", [][]byte{bedrockFrame("messageStop", `{}`), metadata}, false},
		{"duplicate metadata", [][]byte{stop, metadata, metadata}, false},
		{"exception in tail", [][]byte{stop, metadata, exception}, false},
		{"cancel at EOF", [][]byte{stop, metadata}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
			w := httptest.NewRecorder()
			var wire io.Reader = iotest.OneByteReader(bytes.NewReader(bytes.Join(tc.frames, nil)))
			if tc.cancel {
				wire = io.MultiReader(wire, cancelStreamAtEOF{cancel})
			}
			lease := &modelLease{}
			g := &Gateway{}
			g.copyEventStream(w, r, wire, Owner{}, Operation{ID: "bedrock.converse-stream"}, &executionRun{ctx: ctx, lease: lease}, 200)
			if len(lease.results) != 1 || lease.results[0].Err == nil || len(lease.terminalObservations()) != 0 || bytes.Contains(w.Body.Bytes(), stop) || bytes.Contains(w.Body.Bytes(), metadata) {
				t.Errorf("released or settled incomplete tail: bytes=%d results=%+v", w.Body.Len(), lease.results)
			}
		})
	}
}

// The provider can send full frames with an impossible event sequence.
// Do not bill an extra image or promote a transcript event on an image route.
func TestMediaStreamTerminalEvidence(t *testing.T) {
	const image = "data: {\"type\":\"image_generation.completed\",\"b64_json\":\"B\"}\n\n"
	const done = "data: [DONE]\n\n"
	for name, stream := range map[string]string{
		"more images than requested": image + image,
		"error after completion":     image + "event: error\ndata: {}\n\n",
		"wrong media type":           "data: {\"type\":\"transcript.text.done\"}\n\n",
		"premature marker":           done + image,
		"late data":                  image + done + "data: {}\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			g, lease := mediaGateway(t, []string{"openai.v1.images-generations"}, []string{"fixture-image"}, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, stream)
			}, nil)
			w := serve(t, g, "POST", "/v1/images/generations", `{"model":"fixture-image","prompt":"x","n":1,"stream":true}`, "")
			if w.Body.Len() != 0 || len(lease.results) != 1 || lease.results[0].Err == nil || len(lease.terminalObservations()) != 0 {
				t.Errorf("released or settled invalid media sequence: bytes=%d results=%+v", w.Body.Len(), lease.results)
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
