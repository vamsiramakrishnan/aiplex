package linuxpeer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// Transport sends HTTPS requests to an administrator-provisioned local broker.
// The broker pins the upstream origin and performs TLS. Each request uses a
// fresh unixpacket connection. There is no direct network fallback.
type Transport struct {
	SocketPath string
}

var errBroker = errors.New("unavailable or untrusted endpoint broker")

func (t Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		stop := context.AfterFunc(r.Context(), func() { _ = r.Body.Close() })
		defer func() {
			if stop() {
				_ = r.Body.Close()
			}
		}()
	}
	ctx := r.Context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !protectedSocket(t.SocketPath, unix.Lstat) {
		return nil, errBroker
	}
	frame, err := requestFrame(r)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unixpacket", t.SocketPath)
	if err != nil {
		return nil, err
	}
	return exchange(r, conn.(*net.UnixConn), frame, 0)
}

func protectedSocket(path string, stat func(string, *unix.Stat_t) error) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" || len(path) >= len(unix.RawSockaddrUnix{}.Path) {
		return false
	}
	dir := "/"
	for part := range strings.SplitSeq(path, "/") {
		dir = filepath.Join(dir, part)
		var st unix.Stat_t
		if stat(dir, &st) != nil || st.Uid != 0 {
			return false
		}
		if dir == path {
			return st.Mode == unix.S_IFSOCK|0o660 && st.Nlink == 1
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&0o022 != 0 {
			return false
		}
	}
	return false
}

func validRequest(r *http.Request) bool {
	u := r.URL
	if u == nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.Fragment != "" ||
		(r.Host != "" && r.Host != u.Host) || r.RequestURI != "" || (r.Method != "GET" && r.Method != "POST") ||
		len(r.TransferEncoding) > 0 || len(r.Trailer) > 0 || r.ContentLength > MaxRequestBytes ||
		len(u.Host)+len(u.Path)+len(u.RawPath)+len(u.RawQuery) > MaxRequestBytes {
		return false
	}
	for name, values := range r.Header {
		switch name {
		case "Authorization", "Accept", "Content-Type", "User-Agent", "X-Goog-Api-Client":
		default:
			return false
		}
		if len(values) != 1 || len(values[0]) > MaxRequestBytes || strings.ContainsAny(values[0], "\r\n\x00") {
			return false
		}
	}
	return true
}

// Build a fixed-size, HTTP/1.1 origin-form exchange. Send neither proxy
// headers nor a chunked request even when the original length is unknown.
func requestFrame(r *http.Request) ([]byte, error) {
	if !validRequest(r) {
		return nil, errFrame
	}
	req := r.Clone(r.Context())
	req.Close = false
	if req.Body != nil {
		body, err := io.ReadAll(io.LimitReader(req.Body, MaxRequestBytes+1))
		if err != nil || len(body) > MaxRequestBytes || (req.ContentLength > 0 && int64(len(body)) != req.ContentLength) {
			return nil, errFrame
		}
		req.Body = http.NoBody
		if len(body) > 0 {
			req.Body = io.NopCloser(bytes.NewReader(body))
		}
		req.ContentLength = int64(len(body))
	}
	var buf bytes.Buffer
	if req.Write(&buf) != nil || buf.Len() > MaxRequestBytes {
		return nil, errFrame
	}
	return buf.Bytes(), nil
}

func exchange(r *http.Request, conn *net.UnixConn, frame []byte, uid uint32) (*http.Response, error) {
	ctx := r.Context()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	closeConn := func() { stop(); _ = conn.Close() }
	if deadline, ok := ctx.Deadline(); ok {
		if conn.SetDeadline(deadline) != nil {
			closeConn()
			return nil, errBroker
		}
	}
	if ctx.Err() != nil || !brokerPeer(conn, uid) || Send(conn, frame) != nil {
		closeConn()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errBroker
	}
	response, err := http.ReadResponse(bufio.NewReader(ResponseReader(conn)), r)
	if err != nil || response.StatusCode < 200 || response.StatusCode/100 == 3 {
		closeConn()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errBroker
	}
	response.Body = &responseBody{ReadCloser: response.Body, closeConn: closeConn, ctx: ctx}
	return response, nil
}

func brokerPeer(conn *net.UnixConn, uid uint32) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	ok := false
	err = raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		ok = err == nil && cred.Pid > 0 && cred.Uid == uid
	})
	return err == nil && ok
}

type responseBody struct {
	io.ReadCloser
	closeConn func()
	ctx       context.Context
}

func (b *responseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && b.ctx.Err() != nil {
		err = b.ctx.Err()
	}
	return n, err
}

func (b *responseBody) Close() error {
	b.closeConn() // Interrupt long-running SSE before net/http can drain it.
	_ = b.ReadCloser.Close()
	return nil
}
