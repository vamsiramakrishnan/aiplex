package linuxpeer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func post(t *testing.T) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), "POST", "https://businessaicode.googleapis.com/v1beta:test?x=%2f", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer synthetic")
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestTransportFrame(t *testing.T) {
	r := post(t)
	r.ContentLength = -1
	raw, err := requestFrame(r)
	if err != nil || !bytes.HasPrefix(raw, []byte("POST /v1beta:test?x=%2f HTTP/1.1\r\nHost: businessaicode.googleapis.com\r\n")) ||
		!bytes.Contains(raw, []byte("\r\nContent-Length: 2\r\n")) || bytes.Contains(raw, []byte("Transfer-Encoding")) ||
		!bytes.HasSuffix(raw, []byte("\r\n\r\n{}")) {
		t.Fatalf("bad frame: %q, %v", raw, err)
	}
	for _, bad := range []func(*http.Request){
		func(r *http.Request) { r.URL.Scheme = "http" },
		func(r *http.Request) { r.Host = "other.invalid" },
		func(r *http.Request) { r.Header.Add("Authorization", "Bearer other") },
		func(r *http.Request) { r.Header.Set("Cookie", "secret") },
		func(r *http.Request) { r.Header.Set("User-Agent", "a\r\nb") },
		func(r *http.Request) {
			r.Body = io.NopCloser(bytes.NewReader(make([]byte, MaxRequestBytes)))
			r.ContentLength = -1
		},
		func(r *http.Request) { r.TransferEncoding = []string{"chunked"} },
	} {
		r := post(t)
		bad(r)
		if _, err := requestFrame(r); !errors.Is(err, errFrame) {
			t.Fatalf("expected rejected frame: %v", err)
		}
	}
}

func TestTransportPath(t *testing.T) {
	const path = "/run/aiplex-broker.sock"
	stat := func(p string, st *unix.Stat_t) error {
		st.Mode = unix.S_IFDIR | 0o755
		if p == path {
			st.Mode = unix.S_IFSOCK | 0o660
			st.Nlink = 1
		}
		return nil
	}
	if !protectedSocket(path, stat) {
		t.Fatal("rejected protected fixture")
	}
	for _, change := range []func(string, *unix.Stat_t){
		func(p string, st *unix.Stat_t) {
			if p == "/run" {
				st.Mode |= 0o020
			}
		},
		func(p string, st *unix.Stat_t) {
			if p == path {
				st.Uid = 12
			}
		},
		func(p string, st *unix.Stat_t) {
			if p == path {
				st.Mode = unix.S_IFREG | 0o660
			}
		},
		func(p string, st *unix.Stat_t) {
			if p == "/run" {
				st.Mode = unix.S_IFLNK | 0o755
			}
		},
	} {
		if protectedSocket(path, func(p string, st *unix.Stat_t) error { _ = stat(p, st); change(p, st); return nil }) {
			t.Fatal("trusted wrong socket")
		}
	}
	t.Setenv("HTTPS_PROXY", "https://proxy.invalid")
	r := post(t)
	if _, err := (Transport{SocketPath: "relative.sock"}).RoundTrip(r); !errors.Is(err, errBroker) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (Transport{SocketPath: path}).RoundTrip(post(t).WithContext(ctx)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestTransportExchange(t *testing.T) {
	uid := uint32(os.Getuid())
	for _, code := range []string{"200 OK", "307 Temporary Redirect"} {
		server, client := pair(t, unix.SOCK_SEQPACKET)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		r := post(t).WithContext(ctx)
		frame, err := requestFrame(r)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			nonce := make([]byte, challengeSize)
			if _, err := server.Write(nonce); err != nil {
				done <- err
				return
			}
			b := make([]byte, MaxRequestBytes)
			n, err := server.Read(b)
			if err != nil || !bytes.Equal(b[:n], append(nonce, frame...)) {
				done <- errFrame
				return
			}
			_, err = server.Write([]byte("HTTP/1.1 " + code + "\r\nContent-Type: text/event-stream\r\n\r\ndata: hi\n\n"))
			done <- err
		}()
		res, err := exchange(r, client, frame, uid)
		if serverErr := <-done; serverErr != nil {
			cancel()
			t.Fatal(serverErr)
		}
		if code != "200 OK" {
			cancel()
			if !errors.Is(err, errBroker) || res != nil {
				t.Fatal("accepted redirect")
			}
			continue
		}
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		buf := make([]byte, 10)
		n, err := io.ReadFull(res.Body, buf)
		cancel()
		if err != nil || string(buf[:n]) != "data: hi\n\n" {
			t.Fatalf("stream failed %q %v", buf[:n], err)
		}
		if _, err := res.Body.Read(buf); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation: %v", err)
		}
		res.Body.Close()
	}
}

func TestTransportRejectsWrongServerBeforeSend(t *testing.T) {
	server, client := pair(t, unix.SOCK_SEQPACKET)
	if _, err := server.Write(make([]byte, challengeSize)); err != nil {
		t.Fatal(err)
	}
	if _, err := exchange(post(t), client, []byte("Authorization: Bearer synthetic"), uint32(os.Getuid())+1); !errors.Is(err, errBroker) {
		t.Fatal(err)
	}
	if n, err := server.Read(make([]byte, 1024)); n != 0 || err == nil {
		t.Fatalf("sent %d bytes to wrong peer", n)
	}
}
