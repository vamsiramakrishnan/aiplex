package endpointpolicy

import (
	"net"
	"syscall"
	"testing"
)

// The first probe follows 15s of silence and three go unanswered, 15s apart,
// so a dead idle connection is noticed after 60s.
func TestKeepAliveNoticesDeadConnectionWithinAMinute(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	p, err := New(Config{AllowedOrigins: []string{"http://" + listener.Addr().String()}, AllowLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := p.DialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	raw, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Control(func(fd uintptr) {
		for _, option := range []struct {
			name             string
			level, opt, want int
		}{
			{"SO_KEEPALIVE", syscall.SOL_SOCKET, syscall.SO_KEEPALIVE, 1},
			{"TCP_KEEPIDLE", syscall.IPPROTO_TCP, syscall.TCP_KEEPIDLE, 15},
			{"TCP_KEEPINTVL", syscall.IPPROTO_TCP, syscall.TCP_KEEPINTVL, 15},
			{"TCP_KEEPCNT", syscall.IPPROTO_TCP, syscall.TCP_KEEPCNT, 3},
		} {
			if got, err := syscall.GetsockoptInt(int(fd), option.level, option.opt); err != nil || got != option.want {
				t.Errorf("%s = %d, %v, want %d", option.name, got, err, option.want)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
}
