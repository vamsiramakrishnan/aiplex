// Package upstream holds shared, configurable fakes of the services AIPlex
// calls: OpenAI (Chat Completions and Responses), Anthropic (Messages),
// Gemini and Vertex (generateContent and streamGenerateContent), an OAuth 2.0
// / OIDC provider (discovery, JWKS and token endpoint) and an MCP server
// (Streamable HTTP).
//
// Every fake is an http.Handler built on Fake, which adds:
//
//   - request capture (Requests, Last) for assertions;
//   - fault injection: provider-shaped error statuses, dropped connections,
//     mid-stream disconnects and malformed frames (FailNext, FailAlways);
//   - a Hook that runs before each answer, so a test can delay a response
//     deterministically by blocking on a channel instead of sleeping;
//   - route overrides (Handle) and recorded exchanges (Cassette).
//
// Default responses are the provider usage fixtures in
// pkg/modelapi/testdata/usage-formats, so a fake answers with the same shapes
// the usage observers are verified against. Start serves a fake on a loopback
// httptest server and closes it when the test ends.
//
// The package does not import "testing"; devstack (aiplex dev) reuses the MCP
// fake and the connection helpers at run time.
package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
)

// TB is the part of testing.TB the helpers need.
type TB interface {
	Helper()
	Cleanup(func())
	Fatalf(format string, args ...any)
}

// Start serves h on a loopback httptest server that is closed when the test
// ends.
func Start(tb TB, h http.Handler) *httptest.Server {
	tb.Helper()
	srv := httptest.NewServer(h)
	tb.Cleanup(srv.Close)
	return srv
}

// Request is one captured request.
type Request struct {
	Method   string
	Path     string
	RawQuery string
	Header   http.Header
	Body     []byte
}

// Decode unmarshals the captured JSON body into v.
func (r Request) Decode(v any) error { return json.Unmarshal(r.Body, v) }

// Reply is what a route answers. Frames, when set, are written in order and
// flushed one by one (a streamed reply); otherwise Body is written whole.
type Reply struct {
	Status int
	Header http.Header
	Body   []byte
	Frames [][]byte
}

// Responder computes the reply to one request. body is the request body,
// already read and captured.
type Responder func(r *http.Request, body []byte) Reply

// Fault is a failure injected into one answer.
type Fault struct {
	// Status, when non-zero, answers with this status instead of calling the
	// route. Body defaults to the provider's own error shape for the status;
	// Header is added to the response (for example Retry-After).
	Status int
	Header http.Header
	Body   string
	// Drop closes the connection before any response byte is written.
	Drop bool
	// DisconnectAfter closes the connection after this many frames of a
	// streamed reply, or after this many bytes of a whole body, without
	// completing the response.
	DisconnectAfter int
	// Malformed replaces frame number Malformed (1-based) of a streamed reply
	// with a frame whose data is not valid JSON.
	Malformed int
}

// Fake is a configurable upstream. The zero value answers 404 to everything;
// use the provider constructors or Handle to add routes.
type Fake struct {
	// Hook, when set, runs for each request after it is captured and before
	// it is answered. Block on a channel in it to hold a response for as long
	// as a test needs; it must return when the request context is done.
	Hook func(*http.Request)
	// ErrorBody shapes the body of an injected error status.
	ErrorBody func(status int) []byte
	// MaxBody bounds the captured request body (default 64 MiB).
	MaxBody int64

	mu       sync.Mutex
	mux      *http.ServeMux
	routes   map[string]Responder
	fallback http.HandlerFunc
	requests []Request
	queue    []Fault
	always   *Fault
}

// Handle sets the responder for a net/http ServeMux pattern such as
// "POST /v1/chat/completions" or "POST /v1beta/models/{action}". Setting a
// pattern again replaces its responder. The pattern "/" is a catch-all that
// bypasses ServeMux entirely, so request paths reach it exactly as sent
// (no cleaning or redirects); it answers whatever no other pattern matches.
func (f *Fake) Handle(pattern string, fn Responder) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if pattern == "/" {
		f.fallback = func(w http.ResponseWriter, r *http.Request) { f.respond(w, r, fn) }
		return
	}
	f.init()
	if _, ok := f.routes[pattern]; !ok {
		f.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			fn := f.routes[pattern]
			f.mu.Unlock()
			f.respond(w, r, fn)
		})
	}
	f.routes[pattern] = fn
}

func (f *Fake) init() {
	if f.mux == nil {
		f.mux = http.NewServeMux()
		f.routes = make(map[string]Responder)
	}
}

func (f *Fake) respond(w http.ResponseWriter, r *http.Request, fn Responder) {
	body, _ := r.Context().Value(bodyKey{}).([]byte)
	fault, _ := r.Context().Value(faultKey{}).(*Fault)
	write(w, fn(r, body), fault)
}

// HandleHTTP routes pattern to an ordinary handler. The captured body is
// replayed to it; injected status and drop faults and the Hook still apply.
// As with Handle, "/" is a catch-all that bypasses ServeMux.
func (f *Fake) HandleHTTP(pattern string, h http.Handler) {
	f.mu.Lock()
	defer f.mu.Unlock()
	serve := func(w http.ResponseWriter, r *http.Request) {
		body, _ := r.Context().Value(bodyKey{}).([]byte)
		r.Body = io.NopCloser(bytes.NewReader(body))
		h.ServeHTTP(w, r)
	}
	if pattern == "/" {
		f.fallback = serve
		return
	}
	f.init()
	f.mux.HandleFunc(pattern, serve)
}

// FailNext queues faults; each request consumes one, in order.
func (f *Fake) FailNext(faults ...Fault) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, faults...)
}

// FailAlways applies fault to every request that has no queued fault.
func (f *Fake) FailAlways(fault Fault) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.always = &fault
}

// Heal removes queued and permanent faults.
func (f *Fake) Heal() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue, f.always = nil, nil
}

// Requests returns a copy of the captured requests, in arrival order.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Request(nil), f.requests...)
}

// Last returns the most recent captured request.
func (f *Fake) Last() (Request, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return Request{}, false
	}
	return f.requests[len(f.requests)-1], true
}

type bodyKey struct{}
type faultKey struct{}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	limit := f.MaxBody
	if limit <= 0 {
		limit = 64 << 20
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.requests = append(f.requests, Request{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, Header: r.Header.Clone(), Body: body})
	var fault *Fault
	if len(f.queue) > 0 {
		next := f.queue[0]
		f.queue = f.queue[1:]
		fault = &next
	} else if f.always != nil {
		copied := *f.always
		fault = &copied
	}
	mux, fallback := f.mux, f.fallback
	f.mu.Unlock()
	if f.Hook != nil {
		f.Hook(r)
		if r.Context().Err() != nil {
			return
		}
	}
	if fault != nil {
		switch {
		case fault.Drop:
			DropConnection(w)
			return
		case fault.Status != 0:
			for k, vs := range fault.Header {
				w.Header()[k] = vs
			}
			b := []byte(fault.Body)
			if fault.Body == "" {
				b = f.errorBody(fault.Status)
			}
			write(w, Reply{Status: fault.Status, Header: http.Header{"Content-Type": {"application/json"}}, Body: b}, &Fault{DisconnectAfter: fault.DisconnectAfter})
			return
		}
	}
	r = r.WithContext(context.WithValue(context.WithValue(r.Context(), bodyKey{}, body), faultKey{}, fault))
	if mux != nil && canonical(r.URL.Path) {
		if _, pattern := mux.Handler(r); pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
	}
	if fallback != nil {
		fallback(w, r)
		return
	}
	WriteJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{
		"message": "fake upstream has no route " + r.Method + " " + r.URL.Path, "type": "invalid_request_error"}})
}

// canonical reports whether ServeMux would serve p without redirecting.
func canonical(p string) bool {
	if p == "" || p[0] != '/' {
		return false
	}
	clean := path.Clean(p)
	return p == clean || p == clean+"/"
}

func (f *Fake) errorBody(status int) []byte {
	if f.ErrorBody != nil {
		return f.ErrorBody(status)
	}
	b, _ := json.Marshal(map[string]any{"error": map[string]any{"message": fmt.Sprintf("injected fault %d", status), "code": status}})
	return b
}

// write sends a reply, applying the streaming parts of fault.
func write(w http.ResponseWriter, reply Reply, fault *Fault) {
	for k, vs := range reply.Header {
		w.Header()[k] = vs
	}
	status := reply.Status
	if status == 0 {
		status = http.StatusOK
	}
	if reply.Frames == nil {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/json")
		}
		if fault != nil && fault.DisconnectAfter > 0 && fault.DisconnectAfter < len(reply.Body) {
			w.Header().Set("Content-Length", fmt.Sprint(len(reply.Body)))
			w.WriteHeader(status)
			_, _ = w.Write(reply.Body[:fault.DisconnectAfter])
			Flush(w)
			DropConnection(w)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write(reply.Body)
		return
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "text/event-stream")
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(status)
	Flush(w)
	for i, frame := range reply.Frames {
		if fault != nil && fault.DisconnectAfter > 0 && i == fault.DisconnectAfter {
			DropConnection(w)
			return
		}
		if fault != nil && fault.Malformed == i+1 {
			frame = malformed(frame)
		}
		if _, err := w.Write(frame); err != nil {
			return
		}
		Flush(w)
	}
}

// malformed keeps an SSE frame's event line and breaks its JSON data.
func malformed(frame []byte) []byte {
	var out bytes.Buffer
	for _, line := range strings.Split(strings.TrimRight(string(frame), "\n"), "\n") {
		if strings.HasPrefix(line, "data:") {
			out.WriteString("data: {\"truncated\": [\n")
			continue
		}
		out.WriteString(line + "\n")
	}
	if out.Len() == 0 {
		out.WriteString("data: {\"truncated\": [\n")
	}
	out.WriteString("\n")
	return out.Bytes()
}

// Flush flushes w if it supports it.
func Flush(w http.ResponseWriter) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// DropConnection closes the underlying connection without completing the
// response, as an upstream that crashed or a network reset would.
func DropConnection(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			_ = conn.Close()
		}
	}
}

// WriteJSON writes v as a JSON response with status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// JSON answers every request with status and v encoded as JSON.
func JSON(status int, v any) Responder {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return Static(Reply{Status: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: b})
}

// Static answers every request with reply.
func Static(reply Reply) Responder {
	return func(*http.Request, []byte) Reply { return reply }
}

// SSE builds a streamed reply from server-sent event data payloads; each
// payload becomes one `data: <payload>` frame.
func SSE(payloads ...string) Reply {
	frames := make([][]byte, len(payloads))
	for i, p := range payloads {
		frames[i] = []byte("data: " + p + "\n\n")
	}
	return Reply{Header: http.Header{"Content-Type": {"text/event-stream"}}, Frames: frames}
}
