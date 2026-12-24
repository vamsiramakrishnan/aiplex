package broker

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/processproof"
)

const (
	host    = "businessaicode.googleapis.com"
	native  = "/v1beta/projects/test/locations/global:streamGenerateContent"
	managed = "/ap/ide/v1beta/models/gemini:generateContent"
	data    = `{ "aicode": { "experience":"gemini" }, "b":1e+2, "c":"\u003c" }`
	proof   = "mock.proof.bytes"
)

var build = processproof.Digest([]byte("binary"))

func frame(host, path, body string) []byte {
	return []byte(fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer mock-token\r\nContent-Type: application/json; charset=UTF-8\r\nContent-Length: %d\r\n\r\n%s", path, host, len(body), body))
}

func nativeConfig(origin string) Config {
	return Config{Origin: origin, Host: host, Channel: "egress", Proxy: "west", AccessPoint: "ide"}
}

func mockSign(context.Context, processproof.Route, string) (string, error) { return proof, nil }

func TestPinnedRouteAndStreaming(t *testing.T) {
	const query = "x=%2f&alt=sse"
	for _, channel := range []string{"managed", "egress"} {
		t.Run(channel, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			// The server cannot finish until the local caller has seen the first event.
			read := make(chan struct{})
			type observed struct{ host, target, auth, proof, body string }
			got := make(chan observed, 1)
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				got <- observed{r.Host, r.RequestURI, r.Header.Get("Authorization"), r.Header.Get(egresscallout.ProcessAssertionHeader), string(body)}
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set(egresscallout.ProcessAssertionHeader, proof)
				w.Header().Set("Set-Cookie", "secret")
				_, _ = io.WriteString(w, "event1\n")
				w.(http.Flusher).Flush()
				select {
				case <-read:
					_, _ = io.WriteString(w, "event2\n")
				case <-ctx.Done():
				}
			}))
			defer srv.Close()
			cfg, target, expectedHost := nativeConfig(srv.URL), native+"?"+query, host
			want := processproof.Route{Channel: "egress", Method: "POST", Target: "https://" + host + native, Proxy: "west", AccessPoint: "ide",
				QuerySHA256: processproof.Digest([]byte(query)), BodySHA256: processproof.Digest([]byte(`{"aicode":{"experience":"gemini"},"b":1e+2,"c":"\u003c"}`))}
			if channel == "managed" {
				cfg = Config{Origin: srv.URL, Channel: "managed", AccessPoint: "ide"}
				expectedHost = strings.TrimPrefix(srv.URL, "https://")
				target = managed + "?" + query
				want = processproof.Route{Channel: "managed", Method: "POST", Target: target, BodySHA256: processproof.Digest([]byte(data))}
			}
			raw := frame(expectedHost, target, data)
			f, err := New(cfg, srv.Client(), func(_ context.Context, route processproof.Route, sha string) (string, error) {
				if route != want || sha != build {
					t.Fatalf("bad binding %+v", route)
				}
				clear(raw) // Caller memory must no longer back the forwarded body.
				return proof, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			res, err := f.Forward(ctx, raw, build)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if v := <-got; v != (observed{expectedHost, target, "Bearer mock-token", proof, data}) {
				t.Fatalf("forwarding mismatch %+v", v)
			}
			if res.Request != nil || res.TLS != nil || len(res.Header) != 1 || res.Header.Get("Content-Type") != "text/event-stream" {
				t.Fatal("upstream metadata leaked")
			}
			var first [7]byte
			if _, err := io.ReadFull(res.Body, first[:]); err != nil || string(first[:]) != "event1\n" {
				t.Fatalf("first event: %v", err)
			}
			close(read)
			if last, err := io.ReadAll(res.Body); err != nil || string(last) != "event2\n" {
				t.Fatalf("second event: %v", err)
			}
		})
	}
}

func TestBrokerRejectsBeforeSigning(t *testing.T) {
	origin := "https://edge.example"
	denySign := func(context.Context, processproof.Route, string) (string, error) {
		t.Fatal("unexpected signing attempt")
		return "", nil
	}
	f, err := New(nativeConfig(origin), nil, denySign)
	if err != nil {
		t.Fatal(err)
	}
	valid := string(frame(host, native, data))
	replace := func(a, b string) string { return strings.Replace(valid, a, b, 1) }
	header := func(h string) string { return replace("Host: ", h+"\r\nHost: ") }
	for _, raw := range []string{
		replace("POST", "CONNECT"), replace("POST", "GET"), replace("POST", "PUT"), replace("HTTP/1.1", "HTTP/1.0"),
		replace(host, "unknown.example"), replace(native, "https://"+host+native), replace(native, "/v1/admin"),
		replace(native, native+"?a=1&A=2"), replace(native, native+"?key=secret"), replace(native, native+"?k=%ff"), replace(native, native+"?x=%xx"),
		replace("projects", "%70rojects"), replace("projects", "../projects"),
		replace("HTTP/1.1", "HTTP/1.1\nX-Aiplex-Process-Assertion: fake"),
		replace("Bearer mock-token", "Basic bad"), replace("mock-token", "mock, Bearer other"), replace("application/json", "text/plain"),
		header("Host: " + host), header("Authorization: Bearer other"), header(fmt.Sprintf("content-length: %d", len(data))),
		header("X-Aiplex-Process-Assertion: fake"), header("X-Aiplex-Destination-Query-Sha256: fake"),
		header(" X-Folded: fake"), header("X-Forwarded-Host: fake"), header("Proxy-Authorization: fake"), header("Connection: close"),
		header("Content-Encoding: gzip"), header("Transfer-Encoding: chunked"), header("Trailer: foo"), header("Expect: 100-continue"),
		valid + valid, valid[:len(valid)-1], strings.Repeat(" ", 128<<10) + valid,
		string(frame(host, native, `{"aicode":{"experience":"a"},"aicode":{"experience":"b"}}`)),
		string(frame(host, native, `{"aicode":{"experience":"a"}} {}`)),
	} {
		if _, err := f.Forward(t.Context(), []byte(raw), build); !errors.Is(err, ErrDenied) {
			t.Errorf("unexpected result %v", err)
		}
	}
	if _, err := f.Forward(t.Context(), []byte(valid), "bad"); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	m, err := New(Config{Origin: origin, Channel: "managed", AccessPoint: "ide"}, nil, denySign)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Forward(t.Context(), frame("edge.example", managed, `{"contents":[{"text":"a","text":"b"}]}`), build); !errors.Is(err, ErrDenied) {
		t.Fatal("nested duplicate reached managed signing")
	}
	for _, path := range []string{"/ap/ide2/v1beta/models/gemini:generateContent", "/ap/ide/mcp", "/ap/ide/../admin", "/api/v1/llm/gateway/baic"} {
		if _, err := m.Forward(t.Context(), frame("edge.example", path, data), build); !errors.Is(err, ErrDenied) {
			t.Fatal(err)
		}
	}
}

func TestFixedOriginAndVerifiedTLS(t *testing.T) {
	for _, origin := range []string{"", "http://edge", "https://user@edge", "https://edge?a", "https://edge/v1", "https://edge#frag", "https://" + host, "https://" + host + ".:443"} {
		if _, err := New(nativeConfig(origin), nil, mockSign); err == nil {
			t.Errorf("accepted %s", origin)
		}
	}
	cfg := nativeConfig("https://edge.example")
	if _, err := New(cfg, &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}, mockSign); err == nil {
		t.Fatal("accepted disabled TLS verification")
	}
	f, err := New(cfg, nil, mockSign)
	if err != nil || f.transport.TLSClientConfig.ServerName != "edge.example" || f.cfg.Host != host {
		t.Fatal("TLS verification must bind the private listener independently of the Google authority")
	}
	if _, err := New(cfg, &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{ServerName: host}}}, mockSign); err == nil {
		t.Fatal("accepted conflicting TLS name")
	}
	cfg.Host = "other.googleapis.com"
	if _, err := New(cfg, nil, mockSign); err == nil {
		t.Fatal("unmanaged destination")
	}
}

func TestNoRedirectOrErrorDisclosure(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Location", "/other")
		w.Header().Set(errorcode.Header, "QUOTA_DENIED")
		w.Header().Set("Retry-After", "42")
		w.Header().Set("Set-Cookie", "secret")
		if r.URL.ForceQuery {
			w.WriteHeader(http.StatusTemporaryRedirect)
		} else {
			w.WriteHeader(http.StatusTooManyRequests)
		}
		_, _ = io.WriteString(w, proof)
	}))
	defer srv.Close()
	client := srv.Client()
	client.Transport.(*http.Transport).Proxy = func(*http.Request) (*url.URL, error) { t.Error("used proxy"); return nil, nil }
	digests := []string{processproof.Digest(nil), ""}
	f, err := New(nativeConfig(srv.URL), client, func(_ context.Context, route processproof.Route, _ string) (string, error) {
		if route.QuerySHA256 != digests[0] {
			t.Fatal("query binding")
		}
		digests = digests[1:]
		return proof, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	get := func(suffix string) []byte {
		return []byte("GET /v1beta:fetchLicenses" + suffix + " HTTP/1.1\r\nHost: " + host + "\r\nAuthorization: Bearer x\r\n\r\n")
	}
	if _, err := f.Forward(t.Context(), get("?"), build); err != ErrUnavailable || calls.Load() != 1 {
		t.Fatalf("redirect: %v", err)
	}
	res, err := f.Forward(t.Context(), get(""), build)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := res.Write(&b); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 429 || !strings.Contains(b.String(), "QUOTA_DENIED") || res.Header.Get("Retry-After") != "42" || strings.Contains(b.String(), "secret") || strings.Contains(b.String(), proof) {
		t.Fatal("unsafe error response")
	}
	broken, err := New(nativeConfig(srv.URL), client, func(context.Context, processproof.Route, string) (string, error) { return "", errors.New("sensitive") })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := broken.Forward(t.Context(), get(""), build); err != ErrUnavailable || calls.Load() != 2 {
		t.Fatalf("signing failure: %v", err)
	}
}

// The caller's ten minutes are the only limit on a model that sends nothing
// until its whole answer is ready.
func TestForwardWaitsForLateHeaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, err := New(nativeConfig("https://edge.example"), nil, mockSign)
		if err != nil {
			t.Fatal(err)
		}
		f.transport.DialTLSContext = func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go func() {
				defer server.Close()
				req, err := http.ReadRequest(bufio.NewReader(server))
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = io.Copy(io.Discard, req.Body)
				<-time.After(9 * time.Minute)
				_, _ = io.WriteString(server, "HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\nanswer")
			}()
			return client, nil
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
		defer cancel()
		res, err := f.Forward(ctx, frame(host, native, data), build)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if body, err := io.ReadAll(res.Body); err != nil || string(body) != "answer" {
			t.Fatalf("%q %v", body, err)
		}
	})
}
