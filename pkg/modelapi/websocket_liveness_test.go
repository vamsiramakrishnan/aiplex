package modelapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// fakeHeartbeatConn records what a heartbeat does to its connection.
type fakeHeartbeatConn struct {
	mu        sync.Mutex
	deadlines []time.Time
	pong      func(string) error
	pings     chan time.Time // write deadline of each ping
	closed    chan struct{}
	failPing  error
}

func newFakeHeartbeatConn() *fakeHeartbeatConn {
	return &fakeHeartbeatConn{pings: make(chan time.Time, 8), closed: make(chan struct{})}
}

func (c *fakeHeartbeatConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadlines = append(c.deadlines, t)
	return nil
}

func (c *fakeHeartbeatConn) SetPongHandler(h func(string) error) { c.pong = h }

func (c *fakeHeartbeatConn) WriteControl(kind int, _ []byte, deadline time.Time) error {
	if kind != websocket.PingMessage {
		return errors.New("unexpected control frame")
	}
	c.pings <- deadline
	return c.failPing
}

func (c *fakeHeartbeatConn) Close() error {
	close(c.closed)
	return nil
}

func (c *fakeHeartbeatConn) lastDeadline() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadlines[len(c.deadlines)-1]
}

func (c *fakeHeartbeatConn) deadlineCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.deadlines)
}

// A heartbeat on an injected clock: only a pong or a read message moves the
// read deadline, and a ping never does. A silent peer therefore meets the
// deadline PongWait after it last answered.
func TestHeartbeatRollingDeadline(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := t0
	now := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clock
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		defer clockMu.Unlock()
		clock = clock.Add(d)
	}
	conn := newFakeHeartbeatConn()
	tick := make(chan time.Time)
	l := WebSocketLiveness{PingInterval: 10 * time.Second, PongWait: 30 * time.Second, WriteWait: 2 * time.Second}
	h := l.start(conn, now, tick)
	defer h.Stop()
	if got := conn.lastDeadline(); !got.Equal(t0.Add(30 * time.Second)) {
		t.Fatalf("initial deadline %v", got)
	}

	advance(10 * time.Second)
	tick <- now()
	if got := <-conn.pings; !got.Equal(t0.Add(12 * time.Second)) {
		t.Fatalf("ping write deadline %v", got)
	}
	if conn.deadlineCount() != 1 {
		t.Fatal("a ping alone extended the read deadline")
	}

	advance(time.Second)
	if err := conn.pong(""); err != nil {
		t.Fatal(err)
	}
	if got := conn.lastDeadline(); !got.Equal(t0.Add(41 * time.Second)) {
		t.Fatalf("pong did not extend the deadline: %v", got)
	}

	advance(5 * time.Second)
	h.Alive()
	if got := conn.lastDeadline(); !got.Equal(t0.Add(46 * time.Second)) {
		t.Fatalf("a read message did not extend the deadline: %v", got)
	}

	// Silence: further pings go unanswered and the deadline stays put.
	for range 4 {
		advance(10 * time.Second)
		tick <- now()
		<-conn.pings
	}
	if got := conn.lastDeadline(); !got.Equal(t0.Add(46*time.Second)) || !now().After(got) {
		t.Fatalf("an unanswered ping moved the deadline to %v at %v", got, now())
	}
}

func TestHeartbeatClosesWhenPingCannotBeWritten(t *testing.T) {
	conn := newFakeHeartbeatConn()
	conn.failPing = errors.New("write timeout")
	tick := make(chan time.Time)
	h := WebSocketLiveness{}.start(conn, time.Now, tick)
	tick <- time.Now()
	<-conn.pings
	<-conn.closed
	h.Stop() // returns once the ping loop has ended
}

func TestWebSocketLivenessResolved(t *testing.T) {
	if got := (WebSocketLiveness{}).Resolved(); got != DefaultWebSocketLiveness {
		t.Fatalf("zero value resolved to %+v", got)
	}
	if got := (WebSocketLiveness{PingInterval: time.Second, PongWait: time.Second}).Resolved(); got.PongWait != 3*time.Second {
		t.Fatalf("PongWait not raised above PingInterval: %+v", got)
	}
}

// livenessPair connects a client to a server handler over a real socket.
func livenessPair(t *testing.T, serve func(*websocket.Conn)) *websocket.Conn {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		serve(c)
	}))
	t.Cleanup(srv.Close)
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// A real peer that keeps its connection open but stops answering pings is
// closed by the read deadline. The wait is event-driven: the test blocks on
// the reader's error, which only the deadline can produce here.
func TestHeartbeatClosesSilentPeer(t *testing.T) {
	pinged := make(chan struct{}, 1)
	peerDone := make(chan error, 1)
	c := livenessPair(t, func(peer *websocket.Conn) {
		peer.SetPingHandler(func(string) error {
			select {
			case pinged <- struct{}{}:
			default:
			}
			return nil // no pong: a half-open peer
		})
		_, _, err := peer.ReadMessage()
		peerDone <- err
	})
	h := WebSocketLiveness{PingInterval: 5 * time.Millisecond, PongWait: 50 * time.Millisecond}.Start(c)
	defer h.Stop()
	_, _, err := c.ReadMessage()
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("silent peer ended with %v, want a read deadline timeout", err)
	}
	<-pinged
	_ = c.Close()
	if err := <-peerDone; err == nil {
		t.Fatal("silent peer still connected")
	}
}

// A peer that answers pings stays connected through many ping intervals
// with no data. Each tick is injected and each pong observed, so no timer
// decides the outcome.
func TestHeartbeatKeepsResponsivePeer(t *testing.T) {
	echo := make(chan string, 1)
	c := livenessPair(t, func(peer *websocket.Conn) {
		for {
			_, msg, err := peer.ReadMessage()
			if err != nil {
				return
			}
			if peer.WriteMessage(websocket.TextMessage, msg) != nil {
				return
			}
		}
	})
	pongs := make(chan struct{})
	tick := make(chan time.Time)
	h := WebSocketLiveness{PingInterval: time.Hour, PongWait: 2 * time.Hour}.start(&pongObserver{Conn: c, pongs: pongs}, time.Now, tick)
	defer h.Stop()
	read := make(chan error, 1)
	go func() {
		for {
			_, msg, err := c.ReadMessage()
			if err != nil {
				read <- err
				return
			}
			h.Alive()
			echo <- string(msg)
		}
	}()
	for range 5 {
		tick <- time.Now()
		<-pongs
	}
	if err := c.WriteMessage(websocket.TextMessage, []byte("still here")); err != nil {
		t.Fatal(err)
	}
	if got := <-echo; got != "still here" {
		t.Fatalf("echo %q", got)
	}
	select {
	case err := <-read:
		t.Fatalf("responsive peer was cut off: %v", err)
	default:
	}
}

// pongObserver reports each pong the heartbeat's handler receives.
type pongObserver struct {
	*websocket.Conn
	pongs chan<- struct{}
}

func (o *pongObserver) SetPongHandler(h func(string) error) {
	o.Conn.SetPongHandler(func(data string) error {
		err := h(data)
		o.pongs <- struct{}{}
		return err
	})
}

// A Live client that stops answering pings is cut off by the gateway, which
// ends the upstream session and settles it as a lower bound instead of
// holding it until MaxStreamDuration.
func TestGatewayClosesSilentLiveClient(t *testing.T) {
	script := &wsScript{readFirst: true, messages: []string{`{"setupComplete":{}}`}, waitClient: true}
	up := script.server(t)
	defer up.Close()
	opts := options(t, up.URL, newOwnership())
	opts.WebSocketLiveness = WebSocketLiveness{PingInterval: 5 * time.Millisecond, PongWait: 100 * time.Millisecond}
	ended := make(chan UsageObservation, 1)
	opts.Observe = func(_ context.Context, _ Owner, value UsageObservation) {
		if value.Terminal || value.Bound != "" {
			ended <- value
		}
	}
	g, err := NewGateway(surface(t, up.URL, "live.connect"), opts)
	if err != nil {
		t.Fatal(err)
	}
	conn, _, err := dialGateway(t, g, "/ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Pings are handled only while the client reads (drain below).
	conn.SetPingHandler(func(string) error { return nil }) // half-open: never answer
	if err = conn.WriteMessage(websocket.TextMessage, []byte(`{"setup":{"model":"model-a"}}`)); err != nil {
		t.Fatal(err)
	}
	if _, msg, err := conn.ReadMessage(); err != nil || string(msg) != `{"setupComplete":{}}` {
		t.Fatalf("setup not relayed: %s %v", msg, err)
	}
	if err = drain(conn); websocket.IsCloseError(err, websocket.CloseNormalClosure) {
		t.Fatalf("silent client closed as a clean end: %v", err)
	}
	if last := <-ended; last.Terminal || last.Bound != "lower_bound" {
		t.Fatalf("silent client's session settled as %+v, want a lower bound", last)
	}
}
