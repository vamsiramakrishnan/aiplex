package upstream

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// FixtureDir is the provider usage fixture directory, resolved from this
// source file so it works from any test working directory.
func FixtureDir() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return ""
	}
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "pkg", "modelapi", "testdata", "usage-formats")
}

// Fixture returns a provider usage fixture, for example
// Fixture("openai/chat.sse"). It panics when the file is missing: fixtures
// are part of the checkout and a missing one is a broken test, not a fault
// to inject.
func Fixture(name string) []byte {
	b, err := os.ReadFile(filepath.Join(FixtureDir(), filepath.FromSlash(name)))
	if err != nil {
		panic(fmt.Sprintf("upstream: fixture %s: %v", name, err))
	}
	return b
}

// Frames splits raw server-sent events into frames, one per event, each
// ending in a blank line, exactly as an upstream writes them.
func Frames(raw []byte) [][]byte {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	var frames [][]byte
	for _, block := range strings.Split(text, "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		frames = append(frames, []byte(strings.Trim(block, "\n")+"\n\n"))
	}
	return frames
}

// FixtureReply answers with a fixture: .sse files stream frame by frame,
// anything else is a whole JSON body.
func FixtureReply(name string) Reply {
	b := Fixture(name)
	if strings.HasSuffix(name, ".sse") {
		return Reply{Header: http.Header{"Content-Type": {"text/event-stream"}}, Frames: Frames(b)}
	}
	return Reply{Header: http.Header{"Content-Type": {"application/json"}}, Body: b}
}

// Exchange is one recorded request and its response.
type Exchange struct {
	Method string            `json:"method"`
	Path   string            `json:"path"`
	Status int               `json:"status"`
	Header map[string]string `json:"header,omitempty"`
	// Body is the whole response body; Frames, when set, is a streamed
	// response, one server-sent event per element.
	Body   string   `json:"body,omitempty"`
	Frames []string `json:"frames,omitempty"`
}

// Cassette is a list of recorded exchanges, stored as testdata/*.json.
type Cassette struct {
	Exchanges []Exchange `json:"exchanges"`
}

// LoadCassette reads a cassette file.
func LoadCassette(path string) (*Cassette, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Cassette
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("cassette %s: %w", path, err)
	}
	return &c, nil
}

// Save writes the cassette as indented JSON.
func (c *Cassette) Save(path string) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// Replay returns a fake that answers each method and path with its recorded
// exchanges in order, repeating the last one once they are used up.
func Replay(c *Cassette) *Fake {
	f := &Fake{}
	byRoute := make(map[string][]Exchange)
	var order []string
	for _, e := range c.Exchanges {
		key := e.Method + " " + e.Path
		if _, ok := byRoute[key]; !ok {
			order = append(order, key)
		}
		byRoute[key] = append(byRoute[key], e)
	}
	for _, key := range order {
		exchanges := byRoute[key]
		var mu sync.Mutex
		next := 0
		f.Handle(key, func(*http.Request, []byte) Reply {
			mu.Lock()
			e := exchanges[min(next, len(exchanges)-1)]
			next++
			mu.Unlock()
			return e.reply()
		})
	}
	return f
}

func (e Exchange) reply() Reply {
	r := Reply{Status: e.Status, Header: http.Header{}}
	for k, v := range e.Header {
		r.Header.Set(k, v)
	}
	if e.Frames != nil {
		for _, frame := range e.Frames {
			r.Frames = append(r.Frames, []byte(frame))
		}
		return r
	}
	r.Body = []byte(e.Body)
	return r
}

// Recorder wraps a handler (for example a reverse proxy to a real provider)
// and records each exchange into a cassette that Replay can serve later.
type Recorder struct {
	Next http.Handler
	// Headers lists the response headers to keep. Credentials never belong
	// in a cassette, so nothing is kept unless listed.
	Headers []string

	mu       sync.Mutex
	cassette Cassette
}

func (rec *Recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	capture := httptest.NewRecorder()
	rec.Next.ServeHTTP(capture, r)
	res := capture.Result()
	e := Exchange{Method: r.Method, Path: r.URL.Path, Status: res.StatusCode}
	for _, h := range rec.Headers {
		if v := res.Header.Get(h); v != "" {
			if e.Header == nil {
				e.Header = make(map[string]string)
			}
			e.Header[http.CanonicalHeaderKey(h)] = v
		}
	}
	body := capture.Body.Bytes()
	if strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		for _, frame := range Frames(body) {
			e.Frames = append(e.Frames, string(frame))
		}
	} else {
		e.Body = string(bytes.TrimRight(body, "\n"))
	}
	rec.mu.Lock()
	rec.cassette.Exchanges = append(rec.cassette.Exchanges, e)
	rec.mu.Unlock()
	for k, vs := range res.Header {
		w.Header()[k] = vs
	}
	w.WriteHeader(res.StatusCode)
	_, _ = w.Write(body)
}

// Cassette returns a copy of what has been recorded so far.
func (rec *Recorder) Cassette() *Cassette {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return &Cassette{Exchanges: append([]Exchange(nil), rec.cassette.Exchanges...)}
}
