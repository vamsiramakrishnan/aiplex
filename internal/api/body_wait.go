package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"
)

// CodeRequestBodyTimeout is the retryable error code of a request whose body
// did not arrive in time.
const CodeRequestBodyTimeout = "REQUEST_BODY_TIMEOUT"

// minBodyRate is the slowest sustained upload the API waits for, in bytes per
// second (128 kbit/s). An 8 MiB model body may take almost nine minutes.
const minBodyRate = 16 << 10

// keptAnswer is how much of an answer net/http surely keeps back until the
// handler returns. It buffers 2 KiB.
const keptAnswer = 1 << 10

// LimitBodyWait bounds how long a handler waits for its request body. The
// client starts with grace of waiting time. Time a Read is blocked uses it up
// and every minBodyRate bytes received give one second back, up to grace
// again. So a client may pause for at most grace at any point, and a slow
// upload may take as long as it needs while it keeps minBodyRate. The
// handler's own work and the response are never charged.
//
// A body that does not arrive in time is answered 408 REQUEST_BODY_TIMEOUT in
// place of whatever the handler makes of the failed read, and the request
// context ends, so a handler that ignores the read error cannot act on half a
// body. Mount it last: only handlers may read bodies.
func LimitBodyWait(grace time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength == 0 { // no body; -1 is a body of unknown length
				next.ServeHTTP(w, r)
				return
			}
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			body := &timedBody{ReadCloser: r.Body, conn: http.NewResponseController(w), grace: grace, credit: grace, cancel: cancel}
			body.stopClock() // the listener's, which ran while the request queued
			defer body.leave()
			r = r.WithContext(ctx)
			r.Body = body
			tw := &bodyTimeoutWriter{ResponseWriter: w, r: r, body: body}
			next.ServeHTTP(tw, r)
			tw.refuse() // the handler may have returned without answering
		})
	}
}

// timedBody charges the client for the time its body keeps a handler waiting.
// The connection has a read deadline only while something waits for the
// client: a deadline that passes at any other time would end an HTTP/2 body
// that is still arriving, or an HTTP/1.1 request in the middle of its response.
type timedBody struct {
	io.ReadCloser
	conn     *http.ResponseController
	grace    time.Duration
	credit   time.Duration // waiting time the client has left
	cancel   context.CancelFunc
	done     atomic.Bool // read to its end, closed or timed out
	timedOut atomic.Bool
}

func (b *timedBody) Read(p []byte) (int, error) {
	if b.done.Load() {
		// From the end of an HTTP/1.1 body on, net/http reads the connection
		// to notice a disconnect. A deadline set now would be that read's.
		return b.ReadCloser.Read(p)
	}
	start := time.Now()
	_ = b.conn.SetReadDeadline(start.Add(b.credit))
	n, err := b.ReadCloser.Read(p)
	b.credit = min(b.grace, b.credit-time.Since(start)+time.Duration(n)*time.Second/minBodyRate)
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		b.timedOut.Store(true)
		b.done.Store(true)
		b.cancel()
	case err == io.EOF:
		b.done.Store(true)
	default:
		b.stopClock()
	}
	return n, err
}

// Close reads the rest of an HTTP/1.1 body, as net/http's does, for at most
// one more grace.
func (b *timedBody) Close() error {
	b.leave()
	b.done.Store(true)
	return b.ReadCloser.Close()
}

// leave gives the client one more grace for what the handler did not read:
// net/http reads that next, to keep the connection.
func (b *timedBody) leave() {
	if !b.done.Load() {
		_ = b.conn.SetReadDeadline(time.Now().Add(b.grace))
	}
}

func (b *timedBody) stopClock() { _ = b.conn.SetReadDeadline(time.Time{}) }

// bodyTimeoutWriter answers for a handler whose request body timed out before
// its response began. A response already under way is left alone.
type bodyTimeoutWriter struct {
	http.ResponseWriter
	r        *http.Request
	body     *timedBody
	started  bool // the handler's response is under way
	answered bool // the timeout was answered in its place
	written  int
}

func (w *bodyTimeoutWriter) refuse() bool {
	if !w.started && !w.answered && w.body.timedOut.Load() {
		w.answered = true
		RefuseRetryable(w.ResponseWriter, w.r, http.StatusRequestTimeout, CodeRequestBodyTimeout,
			"the request body did not arrive in time; send the request again", "")
	}
	return w.answered
}

// send is called before an answer outgrows net/http's buffer or is flushed. On
// HTTP/1.1 net/http would now read the rest of the body first, and the handler
// would wait for a client whose body it does not want.
func (w *bodyTimeoutWriter) send() {
	if !w.body.done.Load() {
		_ = w.body.conn.EnableFullDuplex()
	}
}

func (w *bodyTimeoutWriter) WriteHeader(status int) {
	if w.refuse() {
		return
	}
	w.started = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *bodyTimeoutWriter) Write(p []byte) (int, error) {
	if w.refuse() {
		return len(p), nil
	}
	w.started = true
	if w.written += len(p); w.written > keptAnswer {
		w.send()
	}
	return w.ResponseWriter.Write(p)
}

func (w *bodyTimeoutWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *bodyTimeoutWriter) Flush() { _ = w.FlushError() }

func (w *bodyTimeoutWriter) FlushError() error {
	if w.refuse() {
		return nil
	}
	w.started = true
	w.send()
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *bodyTimeoutWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("hijacking unsupported")
	}
	w.started = true
	return h.Hijack()
}
