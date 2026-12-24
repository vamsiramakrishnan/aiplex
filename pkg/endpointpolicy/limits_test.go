package endpointpolicy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestLimitsDefaultsLegacyAndNamed(t *testing.T) {
	origins := []string{"https://example.com"}
	for name, test := range map[string]struct {
		cfg  Config
		want Limits
	}{
		"defaults": {
			Config{},
			Limits{Connect: 10 * time.Second, TLSHandshake: 10 * time.Second, ResponseHeader: 5 * time.Minute, Request: 15 * time.Second},
		},
		"timeout sets all three": {
			Config{Timeout: time.Minute},
			Limits{Connect: time.Minute, TLSHandshake: 10 * time.Second, ResponseHeader: time.Minute, Request: time.Minute},
		},
		"timeout sets those not named": {
			Config{Timeout: time.Minute, ConnectTimeout: 3 * time.Second},
			Limits{Connect: 3 * time.Second, TLSHandshake: 10 * time.Second, ResponseHeader: time.Minute, Request: time.Minute},
		},
		"all named": {
			Config{Timeout: time.Minute, ConnectTimeout: time.Second, ResponseHeaderTimeout: 2 * time.Second, RequestTimeout: 3 * time.Second},
			Limits{Connect: time.Second, TLSHandshake: 10 * time.Second, ResponseHeader: 2 * time.Second, Request: 3 * time.Second},
		},
	} {
		test.cfg.AllowedOrigins = origins
		p, err := New(test.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Limits(); got != test.want {
			t.Errorf("%s: %+v, want %+v", name, got, test.want)
		}
	}
	for _, cfg := range []Config{{Timeout: -1}, {ConnectTimeout: -1}, {ResponseHeaderTimeout: -1}, {RequestTimeout: -1}} {
		cfg.AllowedOrigins = origins
		if _, err := New(cfg); err == nil {
			t.Errorf("negative limit accepted: %+v", cfg)
		}
	}
	var none *Policy
	if got := none.Limits(); got != (Limits{}) {
		t.Errorf("nil policy: %+v", got)
	}
}

// memoryNetwork carries connections without sockets, so that a client and a
// server can run in the fake time of synctest. Once cut is closed, everything
// sent is lost, in both directions and without an error.
type memoryNetwork struct {
	conns  chan net.Conn
	cut    chan struct{}
	closed chan struct{}
	close  sync.Once
}

func newMemoryNetwork() *memoryNetwork {
	return &memoryNetwork{conns: make(chan net.Conn), cut: make(chan struct{}), closed: make(chan struct{})}
}

func (n *memoryNetwork) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 443}
}
func (n *memoryNetwork) Close() error { n.close.Do(func() { close(n.closed) }); return nil }

func (n *memoryNetwork) Accept() (net.Conn, error) {
	select {
	case conn := <-n.conns:
		return conn, nil
	case <-n.closed:
		return nil, net.ErrClosed
	}
}

// dial puts a goroutine between two pipes for each direction. Its buffer lets
// both sides write at the same time, as they do in a TLS handshake.
func (n *memoryNetwork) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, near := net.Pipe()
	far, server := net.Pipe()
	select {
	case n.conns <- server:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	go n.carry(far, near)
	go n.carry(near, far)
	go func() {
		<-n.closed
		client.Close()
		server.Close()
	}()
	return client, nil
}

func (n *memoryNetwork) carry(to, from net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		size, err := from.Read(buf)
		select {
		case <-n.cut:
			io.Copy(io.Discard, from)
			return
		default:
		}
		if err == nil {
			_, err = to.Write(buf[:size])
		}
		if err != nil {
			to.Close()
			from.Close()
			return
		}
	}
}

// serve starts a TLS server and returns its URL and the policy's client for it.
func (n *memoryNetwork) serve(t *testing.T, http2 bool, client func(*Policy) *http.Client, handler http.HandlerFunc) (string, *http.Client) {
	t.Helper()
	s := httptest.NewUnstartedServer(handler)
	s.Listener.Close()
	s.Listener = n
	s.EnableHTTP2 = http2
	s.StartTLS()
	t.Cleanup(s.Close)
	p, err := New(Config{AllowedOrigins: []string{s.URL}, AllowLoopback: true, TLSConfig: s.Client().Transport.(*http.Transport).TLSClientConfig})
	if err != nil {
		t.Fatal(err)
	}
	c := client(p)
	c.Transport.(transport).next.(*http.Transport).DialContext = n.dial
	return s.URL, c
}

// elapsed returns how long f takes.
func elapsed(t *testing.T, f func()) time.Duration {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	deadline, _ := ctx.Deadline()
	f()
	return time.Hour - time.Until(deadline)
}

func TestStreamingClientWaitsForSlowHeaders(t *testing.T) {
	for protocol, http2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2.0": true} {
		t.Run(protocol, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				url, client := newMemoryNetwork().serve(t, http2, (*Policy).StreamingClient, func(w http.ResponseWriter, _ *http.Request) {
					<-time.After(299 * time.Second)
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
					<-time.After(10 * time.Minute)
					io.WriteString(w, "answer")
				})
				resp, err := client.Get(url)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if body, err := io.ReadAll(resp.Body); err != nil || string(body) != "answer" || resp.Proto != protocol {
					t.Fatalf("%s %q %v", resp.Proto, body, err)
				}
			})
			for name, test := range map[string]struct {
				client func(*Policy) *http.Client
				limit  time.Duration
			}{
				"streaming": {(*Policy).StreamingClient, 5 * time.Minute},
				"ordinary":  {(*Policy).Client, 15 * time.Second},
			} {
				synctest.Test(t, func(t *testing.T) {
					url, client := newMemoryNetwork().serve(t, http2, test.client, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
					var err error
					took := elapsed(t, func() { _, err = client.Get(url) })
					var timeout net.Error
					if !errors.As(err, &timeout) || !timeout.Timeout() || took != test.limit {
						t.Errorf("%s client: %v after %s, want a timeout after %s", name, err, took, test.limit)
					}
				})
			}
		})
	}
}

func TestPingDetectsDeadConnection(t *testing.T) {
	for name, size := range map[string]int{"waiting for headers": 0, "body in flight": 8 << 20} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				network := newMemoryNetwork()
				url, client := network.serve(t, true, (*Policy).StreamingClient, func(_ http.ResponseWriter, r *http.Request) {
					close(network.cut)
					<-r.Context().Done()
				})
				var err error
				took := elapsed(t, func() { _, err = client.Post(url, "application/json", bytes.NewReader(make([]byte, size))) })
				if err == nil || took != 45*time.Second {
					t.Errorf("%v after %s, want a failure after 45s", err, took)
				}
			})
		})
	}
}

// A Kubernetes Service chooses a pod for each connection, so the guide for
// in-cluster upstreams rests on how many connections carry the calls.
func TestHTTP2StreamsFollowServerLimit(t *testing.T) {
	for name, test := range map[string]struct {
		http2                bool
		streams              int // the limit the server announces, 0 for its default
		connections, busiest int
	}{
		"HTTP/2":                {http2: true, connections: 1, busiest: 20},
		"HTTP/2 with a limit":   {http2: true, streams: 5, connections: 4, busiest: 5},
		"HTTP/1.1 and no other": {connections: 20, busiest: 1},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			calls := map[string]int{} // by connection
			release := make(chan struct{})
			s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				calls[r.RemoteAddr]++
				mu.Unlock()
				w.(http.Flusher).Flush()
				<-release
			}))
			s.EnableHTTP2 = test.http2
			s.Config.HTTP2 = &http.HTTP2Config{MaxConcurrentStreams: test.streams}
			s.StartTLS()
			defer s.Close()
			defer close(release)
			p, err := New(Config{AllowedOrigins: []string{s.URL}, AllowLoopback: true, TLSConfig: s.Client().Transport.(*http.Transport).TLSClientConfig})
			if err != nil {
				t.Fatal(err)
			}
			client := p.StreamingClient()
			for range 20 {
				resp, err := client.Post(s.URL, "application/json", strings.NewReader("{}"))
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close() // until then the answer is still streaming
			}
			mu.Lock()
			defer mu.Unlock()
			busiest := 0
			for _, n := range calls {
				busiest = max(busiest, n)
			}
			if len(calls) != test.connections || busiest != test.busiest {
				t.Errorf("%d connections, the busiest with %d calls; want %d and %d", len(calls), busiest, test.connections, test.busiest)
			}
		})
	}
}

type dnsFunc func(context.Context) ([]netip.Addr, error)

func (f dnsFunc) LookupNetIP(ctx context.Context, _, _ string) ([]netip.Addr, error) { return f(ctx) }

func TestConnectLimitCoversDNSAndAllAddresses(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	for name, test := range map[string]struct {
		limit   time.Duration
		dns     time.Duration // how long the resolver takes; negative: it never answers
		answers []string      // all silent but 127.0.0.1
		shares  []time.Duration
		took    time.Duration
		ok      bool
	}{
		"DNS never answers":              {dns: -1, took: 10 * time.Second},
		"equal shares":                   {answers: []string{"127.0.0.2", "127.0.0.3"}, shares: []time.Duration{5 * time.Second, 5 * time.Second}, took: 10 * time.Second},
		"DNS uses part of the limit":     {dns: 4 * time.Second, answers: []string{"127.0.0.2", "127.0.0.3"}, shares: []time.Duration{3 * time.Second, 3 * time.Second}, took: 10 * time.Second},
		"at least 2s for one address":    {limit: 3 * time.Second, answers: []string{"127.0.0.2", "127.0.0.3", "127.0.0.4"}, shares: []time.Duration{2 * time.Second, time.Second}, took: 3 * time.Second},
		"the next address still gets on": {answers: []string{"127.0.0.2", "127.0.0.1"}, shares: []time.Duration{5 * time.Second}, took: 5 * time.Second, ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				resolver := dnsFunc(func(ctx context.Context) ([]netip.Addr, error) {
					var answer <-chan time.Time
					if test.dns >= 0 {
						answer = time.After(test.dns)
					}
					select {
					case <-answer:
						return stubDNS(test.answers).LookupNetIP(ctx, "", "")
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				})
				p, err := New(Config{AllowedOrigins: []string{"https://example.com:" + port}, AllowLoopback: true, ConnectTimeout: test.limit, Resolver: resolver})
				if err != nil {
					t.Fatal(err)
				}
				var shares []time.Duration
				p.dialer.ControlContext = func(ctx context.Context, _, address string, _ syscall.RawConn) error {
					if strings.HasPrefix(address, "127.0.0.1:") {
						return nil
					}
					deadline, _ := ctx.Deadline()
					shares = append(shares, time.Until(deadline))
					<-ctx.Done()
					return ctx.Err()
				}
				var conn net.Conn
				took := elapsed(t, func() { conn, err = p.DialContext(t.Context(), "tcp", "example.com:"+port) })
				if (err == nil) != test.ok || took != test.took || !slices.Equal(shares, test.shares) {
					t.Errorf("%v after %s with shares %s, want ok=%t after %s with %s", err, took, shares, test.ok, test.took, test.shares)
				}
				if conn != nil {
					conn.Close()
				} else if n := len(shares); n > 0 && !strings.Contains(err.Error(), test.answers[n-1]+":") {
					t.Errorf("%v does not name the last address that was tried, %s", err, test.answers[n-1])
				}
			})
		})
	}
}
