package modelapi

import (
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// WebSocketLiveness notices a WebSocket peer that has stopped answering.
//
// A half-open TCP connection (a sleeping laptop, a dropped NAT entry, a
// crashed process behind a proxy) produces no read error on its own, so a
// session relay would otherwise hold its upstream session, and the quota
// that admitted it, until an application timer or the stream duration
// bound ends it. A heartbeat pings the peer every PingInterval and keeps a
// rolling read deadline of PongWait. Every pong and every message the
// caller reads (Heartbeat.Alive) extends the deadline. A peer that sends
// nothing and answers no ping is cut off once PongWait has passed since it
// last did either; the blocked read then fails with a timeout.
//
// RFC 6455 requires an endpoint to answer each ping with a pong, and
// browsers and gorilla/websocket do so without application code.
type WebSocketLiveness struct {
	// PingInterval is how often a ping is sent. Zero means the default.
	PingInterval time.Duration
	// PongWait is how long the peer may stay silent, with no pong and no
	// message, before the connection is closed. Zero means the default. A
	// value not greater than PingInterval is raised to three intervals, so
	// a responsive peer is never cut off between two pings.
	PongWait time.Duration
	// WriteWait bounds the write of one ping. A ping that cannot be
	// written in time (the peer stopped reading) closes the connection.
	// Zero means the default.
	WriteWait time.Duration
}

// DefaultWebSocketLiveness pings every 15 seconds and closes a connection
// whose peer has been silent for 45 seconds.
var DefaultWebSocketLiveness = WebSocketLiveness{PingInterval: 15 * time.Second, PongWait: 45 * time.Second, WriteWait: 5 * time.Second}

// Resolved returns l with every zero field set to its default and PongWait
// raised above PingInterval.
func (l WebSocketLiveness) Resolved() WebSocketLiveness {
	if l.PingInterval <= 0 {
		l.PingInterval = DefaultWebSocketLiveness.PingInterval
	}
	if l.PongWait <= 0 {
		l.PongWait = DefaultWebSocketLiveness.PongWait
	}
	if l.WriteWait <= 0 {
		l.WriteWait = DefaultWebSocketLiveness.WriteWait
	}
	if l.PongWait <= l.PingInterval {
		l.PongWait = 3 * l.PingInterval
	}
	return l
}

// heartbeatConn is the part of *websocket.Conn a heartbeat uses.
// WriteControl and Close may be called concurrently with a reader and a
// writer (gorilla/websocket's documented concurrency contract).
type heartbeatConn interface {
	SetReadDeadline(time.Time) error
	SetPongHandler(func(string) error)
	WriteControl(int, []byte, time.Time) error
	Close() error
}

// Heartbeat is one connection's ping ticker and rolling read deadline.
type Heartbeat struct {
	conn heartbeatConn
	l    WebSocketLiveness
	now  func() time.Time
	stop chan struct{}
	done chan struct{}
	once sync.Once
}

// Start arms conn's read deadline, installs a pong handler that extends
// it, and pings conn from a new goroutine until Stop. Call Start before the
// connection's reader starts and call Alive after each message it reads.
// The reader must keep reading: pongs are only seen by a reader.
func (l WebSocketLiveness) Start(conn *websocket.Conn) *Heartbeat {
	ticker := time.NewTicker(l.Resolved().PingInterval)
	h := l.start(conn, time.Now, ticker.C)
	go func() {
		<-h.done
		ticker.Stop()
	}()
	return h
}

func (l WebSocketLiveness) start(conn heartbeatConn, now func() time.Time, tick <-chan time.Time) *Heartbeat {
	h := &Heartbeat{conn: conn, l: l.Resolved(), now: now, stop: make(chan struct{}), done: make(chan struct{})}
	h.Alive()
	conn.SetPongHandler(func(string) error {
		h.Alive()
		return nil
	})
	go h.ping(tick)
	return h
}

// Alive extends the read deadline by PongWait from now. A reader calls it
// after each message, so a peer that is streaming data is never cut off
// because its pong is queued behind that data.
func (h *Heartbeat) Alive() {
	_ = h.conn.SetReadDeadline(h.now().Add(h.l.PongWait))
}

// Stop ends the pings. It does not close the connection and is safe to
// call more than once.
func (h *Heartbeat) Stop() {
	h.once.Do(func() { close(h.stop) })
	<-h.done
}

func (h *Heartbeat) ping(tick <-chan time.Time) {
	defer close(h.done)
	for {
		select {
		case <-h.stop:
			return
		case <-tick:
			if err := h.conn.WriteControl(websocket.PingMessage, nil, h.now().Add(h.l.WriteWait)); err != nil {
				// The peer stopped reading or the connection is gone. Closing
				// it unblocks the reader and any writer stuck on it.
				_ = h.conn.Close()
				return
			}
		}
	}
}
