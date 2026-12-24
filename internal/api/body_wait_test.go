package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
)

// The product's defaults: the grace, and the listener's ReadTimeout with the
// queue timeout added.
const (
	testGrace       = 10 * time.Second
	testReadTimeout = 12 * time.Second
)

// bubbleStart is when the fake clock of every synctest bubble starts.
var bubbleStart = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// clock reads the fake time, and pass lets some go by.
func clock() time.Duration    { return time.Since(bubbleStart) }
func pass(fake time.Duration) { <-time.After(fake) }

// pipeListener gives the server one end of a net.Pipe for every dial, so that
// client and server run in one synctest bubble, in fake time.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
	dials atomic.Int64
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 80} }

func (l *pipeListener) dial(context.Context, string, string) (net.Conn, error) {
	l.dials.Add(1)
	server, client := net.Pipe()
	l.conns <- server
	return client, nil
}

type bodyWaitServer struct {
	*pipeListener
	client *http.Client
	http2  bool
}

// eachProtocol runs f in fake time against LimitBodyWait(testGrace)(h), over
// HTTP/1.1 and over HTTP/2.
func eachProtocol(t *testing.T, h http.HandlerFunc, f func(t *testing.T, s bodyWaitServer)) {
	t.Helper()
	for name, http2 := range map[string]bool{"HTTP1": false, "HTTP2": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				protocols := new(http.Protocols)
				protocols.SetHTTP1(!http2)
				protocols.SetUnencryptedHTTP2(http2)
				l := &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
				srv := &http.Server{Handler: LimitBodyWait(testGrace)(h), ReadHeaderTimeout: testGrace, ReadTimeout: testReadTimeout, Protocols: protocols}
				go func() { _ = srv.Serve(l) }()
				transport := &http.Transport{DialContext: l.dial, Protocols: protocols}
				defer func() {
					transport.CloseIdleConnections()
					_ = srv.Close()
					pass(time.Minute) // net/http and slow senders end
				}()
				f(t, bodyWaitServer{l, &http.Client{Transport: transport}, http2})
			})
		})
	}
}

func (s bodyWaitServer) post(t *testing.T, path string, body io.Reader) (*http.Response, string, time.Duration) {
	t.Helper()
	if c, ok := body.(io.Closer); ok {
		defer c.Close() // ends the wait for the rest of the body, on both sides
	}
	req, err := http.NewRequest(http.MethodPost, "http://api"+path, body)
	if err != nil {
		t.Fatal(err)
	}
	start := clock()
	res, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return res, string(b), clock() - start
}

// paced sends chunk every interval, n times; then the body ends.
func paced(chunk string, interval time.Duration, n int) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		for range n {
			if _, err := io.WriteString(pw, chunk); err != nil {
				return
			}
			pass(interval)
		}
		_ = pw.Close()
	}()
	return pr
}

// stalled sends head and then nothing.
func stalled(head string) io.Reader {
	pr, pw := io.Pipe()
	go func() { _, _ = io.WriteString(pw, head) }()
	return pr
}

func readAll(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		Error(w, r, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", err.Error())
		return
	}
	JSON(w, http.StatusOK, map[string]int{"bytes": len(b)})
}

func TestBodyWaitAnswers408ForAStalledBody(t *testing.T) {
	eachProtocol(t, readAll, func(t *testing.T, s bodyWaitServer) {
		res, body, took := s.post(t, "/api/v1/things", stalled(`{"a":`))
		var e struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		}
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		if res.StatusCode != http.StatusRequestTimeout || e.Code != CodeRequestBodyTimeout || e.Details["retryable"] != true ||
			res.Header.Get(errorcode.Header) != CodeRequestBodyTimeout || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d headers %v body %s", res.StatusCode, res.Header, body)
		}
		if took.Round(time.Second) != testGrace {
			t.Fatalf("answered after %s, want %s", took, testGrace)
		}
		if !s.http2 && !res.Close {
			t.Fatal("an HTTP/1.1 connection with half a request on it must be closed")
		}
	})
}

func TestBodyWaitAnswersInTheNativeWireShape(t *testing.T) {
	eachProtocol(t, readAll, func(t *testing.T, s bodyWaitServer) {
		for path, want := range map[string]string{
			"/ap/team/v1internal:streamGenerateContent": `"status":"DEADLINE_EXCEEDED"`,
			"/ap/team/v1/chat/completions":              `"code":"request_body_timeout"`,
			"/ap/team/v1/messages":                      `"type":"timeout_error"`,
			"/ap/team/model/m/converse":                 `"code":"request_body_timeout"`,
			"/ap/team/mcp":                              `"code":"REQUEST_BODY_TIMEOUT"`,
		} {
			res, body, _ := s.post(t, path, stalled(`{`))
			if res.StatusCode != http.StatusRequestTimeout || !strings.Contains(body, want) || res.Header.Get(errorcode.Header) != CodeRequestBodyTimeout {
				t.Errorf("%s: %d %s", path, res.StatusCode, body)
			}
		}
	})
}

func TestBodyWaitAllowsSlowUploads(t *testing.T) {
	eachProtocol(t, readAll, func(t *testing.T, s bodyWaitServer) {
		for name, tc := range map[string]struct {
			chunk    int
			interval time.Duration
			n        int
		}{
			"8 MiB at 20 KiB/s":         {20 << 10, time.Second, 410},
			"1 MiB in bursts with gaps": {160 << 10, 9 * time.Second, 7},
			"a small body, late":        {100, 9 * time.Second, 1},
		} {
			res, body, took := s.post(t, "/ap/team/v1/messages", paced(strings.Repeat("x", tc.chunk), tc.interval, tc.n))
			if res.StatusCode != http.StatusOK {
				t.Errorf("%s: %d %s after %s", name, res.StatusCode, body, took)
			}
		}
	})
}

func TestBodyWaitRefusesATrickle(t *testing.T) {
	eachProtocol(t, readAll, func(t *testing.T, s bodyWaitServer) {
		res, _, took := s.post(t, "/", paced("x", time.Second, 3600))
		if res.StatusCode != http.StatusRequestTimeout || took > testGrace+time.Second {
			t.Fatalf("%d after %s", res.StatusCode, took)
		}
	})
}

// A burst earns no more than the grace: a client that dies near the end of a
// fast upload is given up as soon as one that never started.
func TestBodyWaitCapsWhatABurstEarns(t *testing.T) {
	eachProtocol(t, readAll, func(t *testing.T, s bodyWaitServer) {
		res, _, took := s.post(t, "/", stalled(strings.Repeat("x", 1<<20)))
		if res.StatusCode != http.StatusRequestTimeout || took > testGrace+time.Second {
			t.Fatalf("%d after %s", res.StatusCode, took)
		}
	})
}

// The client does not pay for the time a handler works before or between its
// reads.
func TestBodyWaitDoesNotChargeForTheHandler(t *testing.T) {
	slow := func(w http.ResponseWriter, r *http.Request) {
		pass(time.Minute)
		_, _ = io.ReadFull(r.Body, make([]byte, 100<<10))
		pass(time.Minute)
		readAll(w, r)
	}
	eachProtocol(t, slow, func(t *testing.T, s bodyWaitServer) {
		if res, body, _ := s.post(t, "/", paced(strings.Repeat("x", 20<<10), time.Second, 300)); res.StatusCode != http.StatusOK {
			t.Fatalf("%d %s", res.StatusCode, body)
		}
	})
}

// The response has no deadline: a model call may take many minutes after the
// body is in, however the handler left the body.
func TestBodyWaitLeavesTheResponseAlone(t *testing.T) {
	for name, read := range map[string]func(*http.Request) error{
		"read to EOF": func(r *http.Request) error { _, err := io.ReadAll(r.Body); return err },
		"read past EOF": func(r *http.Request) error {
			_, err := io.ReadAll(r.Body)
			_, _ = r.Body.Read(make([]byte, 1))
			return err
		},
		"decoder stops early": func(r *http.Request) error { var v any; return json.NewDecoder(r.Body).Decode(&v) },
		"never read":          func(*http.Request) error { return nil },
		"closed unread":       func(r *http.Request) error { return r.Body.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			h := func(w http.ResponseWriter, r *http.Request) {
				if err := read(r); err != nil {
					Error(w, r, http.StatusBadRequest, "BAD", err.Error())
					return
				}
				for range 30 {
					select {
					case <-r.Context().Done():
						t.Errorf("the request ended during its response: %v", r.Context().Err())
						return
					case <-time.After(time.Minute):
					}
					_, _ = io.WriteString(w, ".")
					_ = http.NewResponseController(w).Flush()
				}
			}
			eachProtocol(t, h, func(t *testing.T, s bodyWaitServer) {
				for _, chunked := range []bool{false, true} {
					var body io.Reader = strings.NewReader(`{"model":"m"}`)
					if chunked {
						body = io.MultiReader(body) // hides the length
					}
					if res, got, took := s.post(t, "/", body); res.StatusCode != http.StatusOK || len(got) != 30 {
						t.Fatalf("chunked=%v: %d %q after %s", chunked, res.StatusCode, got, took)
					}
				}
			})
		})
	}
}

func TestBodyWaitStillSeesAClientDisconnect(t *testing.T) {
	gone := make(chan error, 1)
	h := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		select {
		case <-r.Context().Done():
			gone <- r.Context().Err()
		case <-time.After(time.Hour):
			gone <- errors.New("disconnect not seen")
		}
	}
	eachProtocol(t, h, func(t *testing.T, s bodyWaitServer) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://api/", strings.NewReader("{}"))
		res, err := s.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		pass(3 * testReadTimeout) // past every deadline
		cancel()
		if err := <-gone; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

// A handler that ignores the read error cannot act on half a body, and its
// answer is replaced.
func TestBodyWaitStopsAHandlerThatIgnoresTheReadError(t *testing.T) {
	for name, answer := range map[string]func(http.ResponseWriter){
		"answers": func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "2")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ok")
		},
		"says nothing": func(http.ResponseWriter) {},
	} {
		t.Run(name, func(t *testing.T) {
			var acted atomic.Bool
			h := func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				if r.Context().Err() == nil {
					acted.Store(true)
				}
				answer(w)
			}
			eachProtocol(t, h, func(t *testing.T, s bodyWaitServer) {
				res, body, _ := s.post(t, "/", stalled("{"))
				if acted.Load() || res.StatusCode != http.StatusRequestTimeout || !strings.Contains(body, CodeRequestBodyTimeout) {
					t.Fatalf("acted=%v %d %s", acted.Load(), res.StatusCode, body)
				}
			})
		})
	}
}

func TestBodyWaitDoesNotRewriteAResponseUnderWay(t *testing.T) {
	var readErr error
	h := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = io.WriteString(w, "started ")
		_, readErr = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, "finished")
	}
	eachProtocol(t, h, func(t *testing.T, s bodyWaitServer) {
		res, body, _ := s.post(t, "/", stalled("{"))
		if !errors.Is(readErr, os.ErrDeadlineExceeded) || res.StatusCode != http.StatusAccepted || body != "started finished" {
			t.Fatalf("%v %d %q", readErr, res.StatusCode, body)
		}
	})
}

// A stalled HTTP/2 stream ends alone: other requests on its connection go on.
func TestBodyWaitEndsOnlyTheStalledStream(t *testing.T) {
	eachProtocol(t, readAll, func(t *testing.T, s bodyWaitServer) {
		if !s.http2 {
			return
		}
		steady := make(chan int, 1)
		go func() {
			res, _, _ := s.post(t, "/", paced(strings.Repeat("x", 20<<10), time.Second, 60))
			steady <- res.StatusCode
		}()
		synctest.Wait()
		if res, _, _ := s.post(t, "/", stalled("{")); res.StatusCode != http.StatusRequestTimeout {
			t.Fatal(res.StatusCode)
		}
		if code := <-steady; code != http.StatusOK || s.dials.Load() != 1 {
			t.Fatalf("a slow upload beside it got %d over %d connections", code, s.dials.Load())
		}
	})
}

// A handler that answers without its body never waits for it. On HTTP/1.1 a
// short answer still follows the end of the request, as clients and proxies
// expect, but no later than the grace; a long one goes out at once.
func TestAnUnreadBodyDoesNotHoldTheHandler(t *testing.T) {
	const long = 64 << 10
	for name, tc := range map[string]struct {
		size  int
		body  func() io.Reader
		http1 time.Duration
	}{
		"short, body stalls":  {100, func() io.Reader { return stalled("{") }, testGrace},
		"short, body is slow": {100, func() io.Reader { return paced("{", 5*time.Second, 1) }, 5 * time.Second},
		"long, body stalls":   {long, func() io.Reader { return stalled("{") }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var held time.Duration
			h := func(w http.ResponseWriter, _ *http.Request) {
				start := clock()
				for range tc.size / 100 {
					_, _ = io.WriteString(w, strings.Repeat("x", 100))
				}
				held = clock() - start
			}
			eachProtocol(t, h, func(t *testing.T, s bodyWaitServer) {
				want := tc.http1
				if s.http2 {
					want = 0
				}
				res, body, took := s.post(t, "/", tc.body())
				if res.StatusCode != http.StatusOK || len(body) != tc.size/100*100 || held != 0 || took.Round(time.Second) != want {
					t.Fatalf("%d with %d bytes after %s, want %s; the handler was held for %s", res.StatusCode, len(body), took, want, held)
				}
			})
		})
	}
}

// Closing an HTTP/1.1 body reads the rest of it.
func TestBodyWaitBoundsClose(t *testing.T) {
	var held time.Duration
	h := func(w http.ResponseWriter, r *http.Request) {
		start := clock()
		_ = r.Body.Close()
		held = clock() - start
		w.WriteHeader(http.StatusNoContent)
	}
	eachProtocol(t, h, func(t *testing.T, s bodyWaitServer) {
		if res, _, _ := s.post(t, "/", stalled("{")); res.StatusCode != http.StatusNoContent || held > testGrace {
			t.Fatalf("%d; the handler was held for %s", res.StatusCode, held)
		}
	})
}

// The end of a chunked body may arrive after the headers and go unread for a
// long time. That must not cost the client its connection.
func TestBodyWaitKeepsTheConnection(t *testing.T) {
	h := func(w http.ResponseWriter, r *http.Request) {
		var v any
		_ = json.NewDecoder(r.Body).Decode(&v)
		pass(time.Minute)
		_, _ = io.WriteString(w, "done")
	}
	eachProtocol(t, h, func(t *testing.T, s bodyWaitServer) {
		for range 3 {
			if res, body, _ := s.post(t, "/", paced("{}", 0, 1)); res.StatusCode != http.StatusOK || body != "done" {
				t.Fatalf("%d %s", res.StatusCode, body)
			}
			pass(time.Second)
		}
		if n := s.dials.Load(); n != 1 {
			t.Fatalf("%d connections for three requests", n)
		}
	})
}

func TestBodyWaitBoundsExpectContinue(t *testing.T) {
	eachProtocol(t, readAll, func(t *testing.T, s bodyWaitServer) {
		if s.http2 {
			return
		}
		c, _ := s.dial(t.Context(), "", "")
		defer c.Close()
		if _, err := io.WriteString(c, "POST / HTTP/1.1\r\nHost: api\r\nContent-Length: 5\r\nExpect: 100-continue\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		br := bufio.NewReader(c)
		for _, want := range []int{http.StatusContinue, http.StatusRequestTimeout} {
			if res, err := http.ReadResponse(br, nil); err != nil || res.StatusCode != want {
				t.Fatalf("%v %v, want %d", res, err, want)
			}
		}
	})
}

func TestWebSocketOutlivesTheBodyDeadline(t *testing.T) {
	echo := func(w http.ResponseWriter, r *http.Request) {
		c, err := new(websocket.Upgrader).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		for {
			kind, p, err := c.ReadMessage()
			if err != nil || c.WriteMessage(kind, p) != nil {
				return
			}
		}
	}
	eachProtocol(t, echo, func(t *testing.T, s bodyWaitServer) {
		if s.http2 {
			return
		}
		c, _, err := (&websocket.Dialer{NetDialContext: s.dial}).DialContext(t.Context(), "ws://api/", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		for range 3 {
			pass(10 * time.Minute)
			if err := c.WriteMessage(websocket.TextMessage, []byte("hi")); err != nil {
				t.Fatal(err)
			}
			if _, p, err := c.ReadMessage(); err != nil || string(p) != "hi" {
				t.Fatalf("%q %v", p, err)
			}
		}
	})
}
