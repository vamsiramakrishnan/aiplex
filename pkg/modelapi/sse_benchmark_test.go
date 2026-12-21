package modelapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const sseBenchmarkFrames = 256

// Each operation includes a fresh reader. No connection, pooled buffers or
// upstream latency hide the cost of processing a stream of small deltas.
func BenchmarkSSEFraming(b *testing.B) {
	delta, _, _ := strings.Cut(openAIStream, "\n\n")
	wire := strings.Repeat(delta+"\n\n", sseBenchmarkFrames)
	b.SetBytes(int64(len(wire)))
	b.ReportAllocs()
	for b.Loop() {
		reader := newSSEFrameReader(strings.NewReader(wire), int(DefaultMaxSSEFrameBytes))
		for range sseBenchmarkFrames {
			frame, err := reader.Next(b.Context(), 0)
			data, _, _ := sseFields(frame)
			if err != nil || len(data) != len(delta)-len("data: ") {
				b.Fatal("incomplete frame", err)
			}
		}
	}
}

type sseBenchmarkWriter struct{ written int }

func (*sseBenchmarkWriter) Header() http.Header { return nil }
func (*sseBenchmarkWriter) WriteHeader(int)     {}
func (*sseBenchmarkWriter) Flush()              {}
func (w *sseBenchmarkWriter) Write(data []byte) (int, error) {
	w.written += len(data)
	return len(data), nil
}

func BenchmarkSSEGateway(b *testing.B) {
	chat, tail, _ := strings.Cut(openAIStream, "\n\n")
	const gemini = `data: {"responseId":"native-response","modelVersion":"model-v1","candidates":[{"index":0,"content":{"parts":[{"text":"hello"}]}}]}`
	for _, tc := range []struct{ name, operation, delta, end string }{
		{"chat", "openai.v1.chat-completions", chat, tail},
		{"gemini", "models.streamGenerateContent", gemini, "data: " + controlledResponse + "\n\n"},
	} {
		wire := strings.Repeat(tc.delta+"\n\n", sseBenchmarkFrames) + tc.end
		for _, mode := range []string{"advisory", "controlled"} {
			b.Run(tc.name+"/"+mode, func(b *testing.B) {
				r := httptest.NewRequest(http.MethodPost, "/", nil)
				op := Operation{ID: tc.operation}
				g := &Gateway{}
				terminals := 0
				g.options.Observe = func(_ context.Context, _ Owner, obs UsageObservation) {
					if obs.Terminal {
						terminals++
					}
				}
				b.SetBytes(int64(len(wire)))
				b.ReportAllocs()
				for b.Loop() {
					terminals = 0
					var w sseBenchmarkWriter
					if mode == "controlled" {
						run := &executionRun{ctx: r.Context(), lease: &modelLease{}}
						_ = g.copyControlledSSE(&w, r, strings.NewReader(wire), Owner{}, op, run, 200, nil)
					} else {
						g.copySSE(&w, r, strings.NewReader(wire), Owner{}, op)
					}
					if w.written != len(wire) || terminals != 1 {
						b.Fatalf("incomplete stream: %d bytes, %d terminals", w.written, terminals)
					}
				}
			})
		}
	}
}
