package execution

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
)

func TestDispatchTracePhases(t *testing.T) {
	type want struct {
		phase                        Phase
		notSent, timedOut, callLimit bool
		status                       int
		dispatch, kind               string
	}
	check := func(t *testing.T, got *UpstreamError, want want) {
		t.Helper()
		if got == nil {
			t.Fatal("the call did not fail")
		}
		if got.Phase != want.phase || got.NotSent != want.notSent || got.TimedOut != want.timedOut || got.CallLimit != want.callLimit || got.Status != want.status {
			t.Errorf("got %+v (cause %v), want %+v", got, got.Err, want)
		}
		if got.Dispatch() != want.dispatch || got.Kind() != want.kind {
			t.Errorf("dispatch %q and kind %q, want %q and %q", got.Dispatch(), got.Kind(), want.dispatch, want.kind)
		}
	}
	// call sends one request and returns how it failed. answered runs between the
	// response head and the body.
	call := func(ctx context.Context, transport *http.Transport, target string, answered ...func()) *UpstreamError {
		defer transport.CloseIdleConnections()
		traced, trace := TraceDispatch(ctx)
		request, err := http.NewRequestWithContext(traced, http.MethodPost, target, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		response, err := (&http.Client{Transport: transport}).Do(request)
		if err != nil {
			return trace.SendFailed(ctx, err)
		}
		for _, run := range answered {
			run()
		}
		body := trace.Body(ctx, response)
		defer body.Close()
		var failure *UpstreamError
		_, err = io.ReadAll(body)
		errors.As(err, &failure)
		return failure
	}
	serve := func(t *testing.T, handler http.HandlerFunc) (*http.Transport, string) {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		return server.Client().Transport.(*http.Transport).Clone(), server.URL
	}
	silent := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		<-r.Context().Done()
	}
	dialFails := func(err error) *http.Transport {
		return &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: err}
		}}
	}

	t.Run("refused", func(t *testing.T) {
		check(t, call(t.Context(), dialFails(errors.New("connection refused")), "http://upstream.example"),
			want{phase: PhaseConnect, notSent: true, dispatch: "not_sent", kind: "transport"})
	})
	t.Run("connect limit", func(t *testing.T) {
		check(t, call(t.Context(), dialFails(os.ErrDeadlineExceeded), "http://upstream.example"),
			want{phase: PhaseConnect, notSent: true, timedOut: true, dispatch: "not_sent", kind: "timeout"})
	})
	t.Run("handshake limit", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		check(t, call(t.Context(), &http.Transport{TLSHandshakeTimeout: 20 * time.Millisecond}, "https://"+listener.Addr().String()),
			want{phase: PhaseTLS, notSent: true, timedOut: true, dispatch: "not_sent", kind: "timeout"})
	})
	t.Run("header limit over HTTP/1.1", func(t *testing.T) {
		transport, target := serve(t, silent)
		transport.ResponseHeaderTimeout = 20 * time.Millisecond
		check(t, call(t.Context(), transport, target),
			want{phase: PhaseHeaders, timedOut: true, dispatch: "unknown", kind: "timeout"})
	})
	t.Run("header limit over HTTP/2", func(t *testing.T) {
		server := httptest.NewUnstartedServer(http.HandlerFunc(silent))
		server.EnableHTTP2 = true
		server.StartTLS()
		defer server.Close()
		transport := server.Client().Transport.(*http.Transport).Clone()
		transport.ResponseHeaderTimeout = 20 * time.Millisecond
		check(t, call(t.Context(), transport, server.URL),
			want{phase: PhaseHeaders, timedOut: true, dispatch: "unknown", kind: "timeout"})
	})
	t.Run("limit of the call before the headers", func(t *testing.T) {
		ctx, pass := wait.Deadline(t.Context())
		transport, target := serve(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			pass()
			<-r.Context().Done()
		})
		check(t, call(ctx, transport, target),
			want{phase: PhaseHeaders, timedOut: true, callLimit: true, dispatch: "unknown", kind: "timeout"})
	})
	t.Run("lost before the headers", func(t *testing.T) {
		transport, target := serve(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
		check(t, call(t.Context(), transport, target),
			want{phase: PhaseHeaders, dispatch: "unknown", kind: "transport"})
	})
	t.Run("limit of the call in the body", func(t *testing.T) {
		ctx, pass := wait.Deadline(t.Context())
		transport, target := serve(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		})
		check(t, call(ctx, transport, target, pass),
			want{phase: PhaseBody, timedOut: true, callLimit: true, status: 200, dispatch: "responded", kind: "timeout"})
	})
	t.Run("cut body", func(t *testing.T) {
		transport, target := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "10")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "part")
		})
		check(t, call(t.Context(), transport, target),
			want{phase: PhaseBody, status: 503, dispatch: "responded", kind: "incomplete"})
	})
	t.Run("a dial for later use leaves the phase alone", func(t *testing.T) {
		traced, trace := TraceDispatch(t.Context())
		hooks := httptrace.ContextClientTrace(traced)
		hooks.GetConn("upstream.example:443")
		hooks.GotConn(httptrace.GotConnInfo{Reused: true})
		hooks.TLSHandshakeStart()
		check(t, trace.SendFailed(t.Context(), io.EOF),
			want{phase: PhaseHeaders, dispatch: "unknown", kind: "transport"})
	})
	t.Run("a later try cannot take back the first", func(t *testing.T) {
		traced, trace := TraceDispatch(t.Context())
		hooks := httptrace.ContextClientTrace(traced)
		hooks.GetConn("upstream.example:443")
		hooks.GotConn(httptrace.GotConnInfo{})
		hooks.GetConn("upstream.example:443")
		check(t, trace.SendFailed(t.Context(), errors.New("connection refused")),
			want{phase: PhaseConnect, dispatch: "unknown", kind: "transport"})
	})
}

// A reader that comes second, behind a peek for example, must not take the part of a
// cut body for the whole. Go's client repeats the error of the first read.
func TestBodyKeepsItsFailure(t *testing.T) {
	for name, form := range map[string]struct {
		http2  bool
		length string
	}{"chunks": {}, "length": {length: "10"}, "HTTP2": {http2: true}} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if form.length != "" {
					w.Header().Set("Content-Length", form.length)
				}
				_, _ = io.WriteString(w, "part")
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}))
			server.EnableHTTP2 = form.http2
			server.StartTLS()
			defer server.Close()
			ctx, trace := TraceDispatch(t.Context())
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body := trace.Body(ctx, response)
			defer body.Close()
			for _, want := range []string{"part", ""} {
				data, err := io.ReadAll(body)
				var failure *UpstreamError
				if string(data) != want || !errors.As(err, &failure) || failure.Kind() != "incomplete" || !form.http2 && !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("read %q and %v, want %q and a cut body", data, err, want)
				}
			}
		})
	}
}

// At the limit of the call net/http closes an HTTP/1.1 connection, and an upstream that
// notices may end its answer. That is no end of a whole answer.
func TestNormalEndAfterTheLimit(t *testing.T) {
	for _, test := range []struct {
		name            string
		major           int
		length          int64
		passed, timeout bool
	}{
		{"before the limit", 1, -1, false, false},
		{"chunks", 1, -1, true, true},
		{"announced length", 1, 4, true, false},
		{"HTTP2", 2, -1, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, pass := wait.Deadline(t.Context())
			if test.passed {
				pass()
			}
			_, trace := TraceDispatch(ctx)
			data, err := io.ReadAll(trace.Body(ctx, &http.Response{
				StatusCode: 200, ProtoMajor: test.major, ContentLength: test.length, Body: io.NopCloser(strings.NewReader("part")),
			}))
			if string(data) != "part" || (err != nil) != test.timeout {
				t.Fatalf("read %q, %v", data, err)
			}
			var failure *UpstreamError
			if test.timeout && (!errors.As(err, &failure) || failure.Kind() != "timeout" || !failure.CallLimit || failure.Status != 200) {
				t.Fatalf("got %+v", err)
			}
		})
	}
}

func TestUpstreamRefusalMapping(t *testing.T) {
	const billed = "; the upstream may still process the request, so a retry can run and be billed twice"
	for _, test := range []struct {
		failure UpstreamError
		status  int
		code    string
		message string
		retry   string
	}{
		{UpstreamError{Phase: PhaseConnect, NotSent: true, TimedOut: true, Elapsed: 10*time.Second + 3*time.Millisecond},
			504, "UPSTREAM_TIMEOUT", "upstream connection not established within 10s; the request was not sent", "true"},
		{UpstreamError{Phase: PhaseTLS, NotSent: true, TimedOut: true, Elapsed: 10 * time.Second},
			504, "UPSTREAM_TIMEOUT", "upstream TLS handshake not finished within 10s; the request was not sent", "true"},
		{UpstreamError{Phase: PhaseConnect, NotSent: true, Elapsed: time.Millisecond},
			502, "UPSTREAM_UNAVAILABLE", "upstream connection could not be established; the request was not sent", "true"},
		{UpstreamError{Phase: PhaseConnect, Elapsed: time.Second},
			502, "UPSTREAM_UNAVAILABLE", "upstream connection could not be established" + billed, "false"},
		{UpstreamError{Phase: PhaseHeaders, TimedOut: true, Elapsed: 300*time.Second + 20*time.Millisecond},
			504, "UPSTREAM_TIMEOUT", "upstream sent no response headers within 300s" + billed, "false"},
		{UpstreamError{Phase: PhaseHeaders, Elapsed: 1260 * time.Millisecond},
			502, "UPSTREAM_UNAVAILABLE", "upstream connection lost after 1.3s, before the response headers" + billed, "false"},
		{UpstreamError{Phase: PhaseBody, Status: 200, TimedOut: true, CallLimit: true, Elapsed: 30 * time.Minute},
			504, "UPSTREAM_TIMEOUT", "upstream did not finish its response within 1800s" + billed, "false"},
		{UpstreamError{Phase: PhaseBody, Status: 200, Elapsed: 42 * time.Millisecond},
			502, "UPSTREAM_RESPONSE_INCOMPLETE", "upstream response ended early after 42ms" + billed, "false"},
	} {
		got := test.failure.Refusal()
		if got.Status != test.status || got.Code != test.code || got.Message != test.message || got.Headers["X-Should-Retry"] != test.retry || got.RetryAfter != 0 {
			t.Errorf("%+v:\n got %d %s %q %v\nwant %d %s %q %s", test.failure, got.Status, got.Code, got.Message, got.Headers, test.status, test.code, test.message, test.retry)
		}
	}

	// net/http puts the URL into its errors, and an address stands in most causes.
	// The operator reads the cause without the URL, a caller neither of them.
	refused := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 1, 2, 3), Port: 443}, Err: errors.New("connection refused")}
	_, trace := TraceDispatch(t.Context())
	failure := trace.SendFailed(t.Context(), &url.Error{Op: "Post", URL: "https://upstream.example/v1?key=secret", Err: refused})
	if got := failure.Err.Error(); got != refused.Error() {
		t.Errorf("cause %q, want %q", got, refused)
	}
	for _, text := range []string{failure.Error(), failure.Refusal().Error()} {
		if strings.Contains(text, "10.1.2.3") || strings.Contains(text, "upstream.example") || strings.Contains(text, "secret") {
			t.Errorf("%q names the upstream", text)
		}
	}
	if !errors.Is(failure, refused) {
		t.Error("the cause is not reachable through the error")
	}
}
