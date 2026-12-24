package endpointpolicy

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCauseKeepsCredentialsOut(t *testing.T) {
	const secret = "s3cr3t"
	for name, tc := range map[string]struct{ answer, want string }{
		"no connection":    {"", "connection refused"},
		"no HTTP":          {secret + "\r\n\r\n", "malformed HTTP response"},
		"no status code":   {"HTTP/1.1 " + secret + "\r\n\r\n", "malformed HTTP status code"},
		"no header":        {"HTTP/1.1 200 OK\r\nX-Token " + secret + "\r\n\r\n", "malformed MIME header"},
		"escaped quote":    {"HTTP/1.1 200 OK\r\nX-Token \"" + secret + "\r\n\r\n", "malformed MIME header"},
		"unknown encoding": {"HTTP/1.1 200 OK\r\nTransfer-Encoding: " + secret + "\r\n\r\n", "unsupported transfer encoding"},
	} {
		t.Run(name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := "http://" + listener.Addr().String() + "/" + secret + "?key=" + secret
			if tc.answer == "" {
				_ = listener.Close()
			} else {
				defer func() { _ = listener.Close() }()
				go func() {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					defer func() { _ = conn.Close() }()
					_, _ = http.ReadRequest(bufio.NewReader(conn))
					_, _ = conn.Write([]byte(tc.answer))
				}()
			}
			response, err := (&http.Client{Transport: &http.Transport{}}).Get(address)
			if err == nil {
				_ = response.Body.Close()
				t.Fatal("the request did not fail")
			}
			if text := Cause(err); !strings.Contains(text, tc.want) || strings.Contains(text, secret) {
				t.Fatalf("%q\nfrom %v", text, err)
			}
		})
	}
	if text := Cause(errors.New("x" + strings.Repeat("ü", 200))); len(text) > maxCauseBytes || !utf8.ValidString(text) {
		t.Fatalf("%d bytes: %q", len(text), text)
	}
}
