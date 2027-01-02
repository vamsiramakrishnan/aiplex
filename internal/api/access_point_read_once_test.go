package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
)

// A long prompt is in memory once, and once more when an alias is replaced by
// the native name. Losing the document on its way to the model gateway, or a
// decode that copies the prompt, costs at least one more.
func TestModelCallHoldsALongPromptOnce(t *testing.T) {
	const size = 900 << 10
	for _, c := range []struct {
		name, model string
		stream      bool
		copies      float64
	}{{"native name", "m", false, 1}, {"alias", "fast", false, 2}, {"alias, usage injected", "fast", true, 3}} {
		f := newRouteFixtureWithPrimary(t, drainingProvider)
		f.model(AccessPointModel{Name: c.model, Backends: backends("a/m")})
		body := longChat(c.model, size, c.stream)
		call := func() {
			if w := f.chat(body); w.Code != http.StatusOK {
				t.Fatalf("%s: %d %.300s", c.name, w.Code, w.Body)
			}
		}
		call() // fills the caches
		const calls = 8
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for range calls {
			call()
		}
		runtime.ReadMemStats(&after)
		copies := float64(after.TotalAlloc-before.TotalAlloc) / calls / float64(len(body))
		if t.Logf("%s: %.2f times the body allocated", c.name, copies); copies > c.copies+0.8 {
			t.Errorf("%s: a call allocates %.2f times its body, want about %v", c.name, copies, c.copies)
		}
	}
}

// The document of a parsed body holds the prompt too. An open call must let go
// of both once the answer has begun: see TestAnsweredModelCallLetsGoOfItsPrompt,
// whose wires have no document.
func TestAnsweredModelCallLetsGoOfItsDocument(t *testing.T) {
	const calls, size = 2, 1 << 20
	for _, c := range []struct {
		name, model string
		backends    []string
	}{
		{"native name", "m", []string{"a/m"}},
		{"alias", "fast", []string{"a/m"}},
		{"alias after a failover", "fast", []string{"a/m-b", "a/m"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			release := make(chan struct{})
			finish := sync.OnceFunc(func() { close(release) })
			var busy atomic.Int32
			f := newRouteFixtureWithPrimary(t, func(http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					head := make([]byte, 1<<10)
					_, _ = io.ReadFull(r.Body, head)
					_, _ = io.Copy(io.Discard, r.Body)
					if strings.Contains(string(head), `"model":"m-b"`) {
						busy.Add(1)
						http.Error(w, `{"error":{"message":"busy"}}`, http.StatusServiceUnavailable)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, `data: {"id":"c","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"content":"hi"}}]}`+"\n\n")
					w.(http.Flusher).Flush()
					<-release
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
				})
			})
			f.model(AccessPointModel{Name: c.model, Backends: backends(c.backends...)})
			api := httptest.NewServer(f.router)
			t.Cleanup(api.Close)
			t.Cleanup(finish) // before the servers close
			body := longChat(c.model, size, true)

			before := liveHeap()
			for range calls {
				answer, err := http.Post(api.URL+"/ap/r/v1/chat/completions", "application/json", strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				defer answer.Body.Close()
				if answer.StatusCode != http.StatusOK {
					t.Fatalf("status %d", answer.StatusCode)
				}
			}
			if failovers := int32((len(c.backends) - 1) * calls); busy.Load() != failovers {
				t.Fatalf("%d attempts at the busy model, want %d", busy.Load(), failovers)
			}
			wait.Until(t, 5*time.Second, "the open calls to let go of their prompts", func() bool {
				return liveHeap()-before < calls*size/2
			})
			runtime.KeepAlive(body)
		})
	}
}

// A document stands for a whole body, so a body that was read in part has none.
func TestParsedBodyGivesItsDocumentOnce(t *testing.T) {
	const text = `{"model":"m"}`
	body := func() *parsedBody {
		_, parsed, err := decodeRequestBody([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		return &parsedBody{replacedBody: replacedBody{readCloser(parsed.data), http.NoBody}, doc: parsed.doc}
	}
	whole := body()
	if doc := whole.TakeJSONDocument(); doc == nil || string(doc.Bytes()) != text {
		t.Fatalf("document = %v", doc)
	}
	if rest, err := io.ReadAll(whole); err != nil || len(rest) != 0 || whole.TakeJSONDocument() != nil {
		t.Fatalf("a taken body still gives %q, %v", rest, err)
	}
	part := body()
	if n, err := part.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if part.TakeJSONDocument() != nil {
		t.Fatal("a body read in part gave its document")
	}
	if rest, err := io.ReadAll(part); err != nil || string(rest) != text[1:] {
		t.Fatalf("the rest = %q, %v", rest, err)
	}
}
