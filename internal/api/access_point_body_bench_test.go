package api

import (
	"strings"
	"testing"
)

// routedBodies are a short chat body, a chat body whose long prompt sits in an
// array, and a body whose long prompt is a top-level string.
func routedBodies() []struct {
	name string
	body []byte
} {
	chat := func(prompt int) []byte {
		return []byte(`{"model":"m","messages":[{"role":"user","content":"` + strings.Repeat("a", prompt) + `"}],"max_completion_tokens":5}`)
	}
	return []struct {
		name string
		body []byte
	}{
		{"small", chat(16)},
		{"64KiB", chat(64 << 10)},
		{"64KiBString", []byte(`{"model":"m","input":"` + strings.Repeat("a", 64<<10) + `","max_output_tokens":5}`)},
	}
}

// BenchmarkRoutedBodyRead is what the router reads from a routed chat body
// before dispatch: the model, and whether the request is stateful.
func BenchmarkRoutedBodyRead(b *testing.B) {
	for _, c := range routedBodies() {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				name, top, err := decodeRequestBody(c.body)
				if err != nil || name != "m" || statefulBody(WireOpenAIChat, c.body, top) {
					b.Fatal(name, err)
				}
			}
		})
	}
}

// BenchmarkBodyModel is the read of callers that need only the model.
func BenchmarkBodyModel(b *testing.B) {
	for _, c := range routedBodies() {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if name, err := bodyModel(c.body); err != nil || name != "m" {
					b.Fatal(name, err)
				}
			}
		})
	}
}
