package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// longChat is a chat request of at least size bytes, as a coding agent sends it:
// source code in many messages, the whole conversation in every request.
func longChat(model string, size int, stream bool) string {
	code, _ := json.Marshal(strings.Repeat("func main() {\n\tfmt.Println(\"hello, world\") // some source text\n}\n", 50))
	var b strings.Builder
	fmt.Fprintf(&b, `{"model":%q,"max_tokens":16,"stream":%v,"messages":[{"role":"system","content":"You write code."}`, model, stream)
	for i := 0; b.Len() < size; i++ {
		fmt.Fprintf(&b, `,{"role":%q,"content":%s}`, [...]string{"user", "assistant"}[i%2], code)
	}
	b.WriteString(`]}`)
	return b.String()
}

// drainingProvider answers a chat request without parsing it, so that the
// provider's own work does not hide the gateway's.
func drainingProvider(http.Handler) http.Handler {
	const usage = `"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		head := make([]byte, 32<<10)
		n, _ := io.ReadFull(r.Body, head)
		_, _ = io.Copy(io.Discard, r.Body)
		if !strings.Contains(string(head[:n]), `"stream":true`) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],`+usage+`}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"hi"},"finish_reason":"stop"}],"usage":null}`+"\n\n"+
			`data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[],`+usage+`}`+"\n\ndata: [DONE]\n\n")
	})
}

// BenchmarkLongPrompt is what a model call costs by the size of its prompt. An
// alias is a client-facing name that the gateway replaces by the native one; a
// streamed chat also gets stream_options.include_usage. "direct" sends the same
// bytes to the same provider without a gateway.
func BenchmarkLongPrompt(b *testing.B) {
	for _, size := range []int{1, 64 << 10, 512 << 10, 4 << 20} {
		for _, c := range []struct {
			name, model string
			stream      bool
		}{{"native", "m", false}, {"alias", "fast", false}, {"alias-stream", "fast", true}} {
			body := longChat(c.model, size, c.stream)
			b.Run(fmt.Sprintf("%s/%dKiB", c.name, size>>10), func(b *testing.B) {
				f := newRouteFixtureWithPrimary(b, drainingProvider)
				f.model(AccessPointModel{Name: c.model, Backends: backends("a/m")})
				b.SetBytes(int64(len(body)))
				b.ReportAllocs()
				for b.Loop() {
					if w := f.chat(body); w.Code != http.StatusOK {
						b.Fatalf("call: %d %.300s", w.Code, w.Body)
					}
				}
			})
		}
		body := longChat("m", size, false)
		b.Run(fmt.Sprintf("direct/%dKiB", size>>10), func(b *testing.B) {
			s := httptest.NewServer(drainingProvider(nil))
			defer s.Close()
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				response, err := s.Client().Post(s.URL, "application/json", strings.NewReader(body))
				if err != nil {
					b.Fatal(err)
				}
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
			}
		})
	}
}
