package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
)

func startInterrogateTokenProxy(t *testing.T, upstreamURL string, extraArgs ...string) (baseRoot string, cancel context.CancelFunc, errCh chan error) {
	t.Helper()
	t.Setenv("AIPLEX_URL", upstreamURL)
	ctx, cancel := context.WithCancel(context.Background())

	cmd := authTokenProxyCmd()
	cmd.SetContext(ctx)
	args := []string{"local", "--listen", "127.0.0.1:0", "--token-command", "echo interrogate-token", "--refresh-interval", "30s"}
	args = append(args, extraArgs...)
	cmd.SetArgs(args)

	outBuf := &lockedBuffer{}
	cmd.SetOut(outBuf)
	errCh = make(chan error, 1)
	go func() {
		errCh <- cmd.Execute()
	}()

	var proxyURL string
	wait.Until(t, 5*time.Second, "token-proxy listening address", func() bool {
		out := outBuf.String()
		if idx := strings.Index(out, "Listening on "); idx >= 0 {
			line := out[idx+len("Listening on "):]
			if nl := strings.Index(line, "\n"); nl >= 0 {
				proxyURL = strings.TrimSpace(line[:nl])
				return proxyURL != ""
			}
		}
		return false
	})
	if proxyURL == "" {
		cancel()
		t.Fatalf("token-proxy failed to start, output=%s", outBuf.String())
	}
	return strings.TrimSuffix(proxyURL, "/ap/local"), cancel, errCh
}

func TestInterrogate_TokenProxyCORSOriginsCSRFAndTraversal(t *testing.T) {
	clearTargetFlags(t)
	// 1. Invalid --cors-origin flags must fail startup.
	badCORS := []string{
		"*",
		"https://*",
		"https://*.example.com",
		"null",
		"https://app.example.com/foo",
		"https://app.example.com?q=1",
		"https://app.example.com#frag",
		"https://user:pass@app.example.com",
		"http://app.example.com",
		"http://127.0.0.2:3000",
		"http://localhost.evil.com:3000",
		"ftp://app.example.com",
	}
	for _, origin := range badCORS {
		t.Run("reject_cors_flag_"+origin, func(t *testing.T) {
			t.Setenv("AIPLEX_URL", "https://aiplex.example.com")
			cmd := authTokenProxyCmd()
			cmd.SetArgs([]string{"local", "--listen", "127.0.0.1:0", "--token-command", "echo tok", "--cors-origin", origin})
			if err := cmd.Execute(); err == nil {
				t.Fatalf("expected startup failure for invalid --cors-origin %q", origin)
			}
		})
	}

	var upstreamHits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("upstream-ok"))
	}))
	defer upstream.Close()

	baseRoot, cancel, errCh := startInterrogateTokenProxy(t, upstream.URL, "--cors-origin", "https://app.example.com")
	defer func() {
		cancel()
		if err := <-errCh; err != nil {
			t.Fatalf("proxy shutdown error: %v", err)
		}
	}()

	// Disable automatic redirect following so any 301/308 path-cleaning redirect is caught directly.
	client := &http.Client{
		Timeout: 2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// 2. Unlisted, multi-value, null, or empty Origin must be rejected 403 with NO Access-Control-Allow-Origin.
	for _, tc := range []struct {
		name    string
		method  string
		origins []string
	}{
		{"evil_post", http.MethodPost, []string{"https://evil.example.com"}},
		{"evil_get", http.MethodGet, []string{"https://evil.example.com"}},
		{"evil_options", http.MethodOptions, []string{"https://evil.example.com"}},
		{"null_origin", http.MethodPost, []string{"null"}},
		{"empty_origin", http.MethodPost, []string{""}},
		{"multi_origin", http.MethodPost, []string{"https://app.example.com", "https://evil.example.com"}},
	} {
		t.Run("origin_"+tc.name, func(t *testing.T) {
			before := upstreamHits.Load()
			req, _ := http.NewRequest(tc.method, baseRoot+"/ap/local/v1/chat/completions", strings.NewReader(`{}`))
			for _, o := range tc.origins {
				req.Header.Add("Origin", o)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("expected 403, got %d", resp.StatusCode)
			}
			if acao := resp.Header.Get("Access-Control-Allow-Origin"); acao != "" {
				t.Fatalf("disallowed origin leaked Access-Control-Allow-Origin=%q", acao)
			}
			if upstreamHits.Load() != before {
				t.Fatal("upstream hit on rejected origin")
			}
		})
	}

	// 3. Sec-Fetch-Site: cross-site without Origin (or multiple Sec-Fetch-Site headers) must fail 403.
	for _, tc := range []struct {
		name   string
		values []string
	}{
		{"cross_site", []string{"cross-site"}},
		{"multi_sec_fetch", []string{"same-origin", "cross-site"}},
	} {
		t.Run("csrf_"+tc.name, func(t *testing.T) {
			before := upstreamHits.Load()
			req, _ := http.NewRequest(http.MethodPost, baseRoot+"/ap/local/v1/chat/completions", strings.NewReader(`{}`))
			for _, v := range tc.values {
				req.Header.Add("Sec-Fetch-Site", v)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("expected 403 for %s, got %d", tc.name, resp.StatusCode)
			}
			if upstreamHits.Load() != before {
				t.Fatal("upstream hit on rejected CSRF request")
			}
		})
	}

	// 4. Path traversal and unexpected paths MUST return 404 (no 301 ServeMux normalization, no 204 on OPTIONS, no upstream hit).
	parsedBase, err := url.Parse(baseRoot)
	if err != nil {
		t.Fatal(err)
	}
	rawHTTPRequest := func(method, target string, origin string) (int, http.Header) {
		conn, dialErr := net.DialTimeout("tcp", parsedBase.Host, 2*time.Second)
		if dialErr != nil {
			t.Fatalf("dial %s: %v", parsedBase.Host, dialErr)
		}
		defer conn.Close()
		var hdrs strings.Builder
		if origin != "" {
			hdrs.WriteString("Origin: " + origin + "\r\n")
		}
		rawReq := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: %s\r\n%sConnection: close\r\n\r\n", method, target, parsedBase.Host, hdrs.String())
		if _, werr := io.WriteString(conn, rawReq); werr != nil {
			t.Fatalf("write raw request: %v", werr)
		}
		resp, rerr := http.ReadResponse(bufio.NewReader(conn), nil)
		if rerr != nil {
			t.Fatalf("read raw response for %s %s: %v", method, target, rerr)
		}
		resp.Body.Close()
		return resp.StatusCode, resp.Header
	}

	traversalTargets := []struct {
		method string
		path   string
		origin string
	}{
		{http.MethodGet, "/ap/local/../v1/models", ""},
		{http.MethodPost, "/ap/local/../api/v1/budgets", ""},
		{http.MethodGet, "/ap/local//v1/models", ""},
		{http.MethodGet, "/ap/local/%2e%2e/api/v1/budgets", ""},
		{http.MethodGet, "/ap/local/%2E%2E/%2e%2e/token", ""},
		{http.MethodGet, "/ap/local/foo%5c..%5csecret", ""},
		{http.MethodGet, `/ap/local/foo\..\bar`, ""},
		{http.MethodGet, "/token", ""},
		{http.MethodGet, "/healthz", ""},
		{http.MethodGet, "/api/v1/iam/whoami", ""},
		{http.MethodOptions, "/ap/local/../api/v1/budgets", "https://app.example.com"},
		{http.MethodOptions, "/api/v1/budgets", "https://app.example.com"},
	}
	for _, tc := range traversalTargets {
		t.Run("traversal_"+tc.method+"_"+tc.path, func(t *testing.T) {
			before := upstreamHits.Load()
			status, hdr := rawHTTPRequest(tc.method, tc.path, tc.origin)
			if status != http.StatusNotFound {
				t.Fatalf("%s %s (origin=%q) returned status %d (Location=%q ACAO=%q), want 404",
					tc.method, tc.path, tc.origin, status, hdr.Get("Location"), hdr.Get("Access-Control-Allow-Origin"))
			}
			if acao := hdr.Get("Access-Control-Allow-Origin"); acao != "" {
				t.Fatalf("%s %s leaked ACAO=%q on 404", tc.method, tc.path, acao)
			}
			if upstreamHits.Load() != before {
				t.Fatalf("upstream hit on traversal/unexpected path %s", tc.path)
			}
		})
	}
}
