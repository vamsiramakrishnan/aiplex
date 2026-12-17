package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type lineNotifyWriter struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	lineCh   chan string
	notified bool
}

func newLineNotifyWriter() *lineNotifyWriter {
	return &lineNotifyWriter{
		lineCh: make(chan string, 1),
	}
}

func (w *lineNotifyWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buf.Write(p)
	if !w.notified {
		s := w.buf.String()
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			w.notified = true
			w.lineCh <- strings.TrimSpace(s[:idx])
			close(w.lineCh)
		}
	}
	return n, err
}

func startTestTokenProxy(t *testing.T, targetURL string, extraArgs ...string) (string, func()) {
	t.Helper()
	t.Setenv("AIPLEX_URL", targetURL)

	ctx, cancel := context.WithCancel(context.Background())
	outW := newLineNotifyWriter()
	var errBuf bytes.Buffer

	cmd := authTokenProxyCmd()
	cmd.SetOut(outW)
	cmd.SetErr(&errBuf)
	args := []string{
		"local",
		"--listen", "127.0.0.1:0",
		"--token-command", "printf secret-proxy-token",
	}
	args = append(args, extraArgs...)
	cmd.SetArgs(args)

	done := make(chan error, 1)
	go func() {
		done <- cmd.ExecuteContext(ctx)
	}()

	var listenLine string
	select {
	case line := <-outW.lineCh:
		listenLine = line
	case err := <-done:
		cancel()
		t.Fatalf("token-proxy exited early: err=%v stderr=%s", err, errBuf.String())
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatalf("timed out waiting for token-proxy listen line; stderr=%s", errBuf.String())
	}

	const prefix = "Listening on http://"
	if !strings.HasPrefix(listenLine, prefix) {
		cancel()
		<-done
		t.Fatalf("unexpected listen line %q", listenLine)
	}
	proxyBase := "http://" + strings.TrimSuffix(strings.TrimPrefix(listenLine, prefix), "/ap/local")

	cleanup := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("token-proxy did not shut down cleanly")
		}
	}
	t.Cleanup(cleanup)
	return proxyBase, cleanup
}

func TestTokenProxyCORSOriginValidation(t *testing.T) {
	clearTargetFlags(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	invalidOrigins := []string{
		"*",
		"null",
		"",
		"https://*.example.com",
		"https://example.com/",
		"https://example.com/path",
		"https://example.com?query=1",
		"https://example.com#frag",
		"https://user:pass@example.com",
		"http://example.com",
		"http://127.0.0.2:8080",
		"ftp://example.com",
		"https://example.com:99999",
		"https://[fe80::1]:8443",
	}

	for _, origin := range invalidOrigins {
		t.Run("reject/"+origin, func(t *testing.T) {
			t.Setenv("AIPLEX_URL", upstream.URL)
			cmd := authTokenProxyCmd()
			var out, errBuf bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&errBuf)
			cmd.SetArgs([]string{
				"local",
				"--listen", "127.0.0.1:0",
				"--token-command", "printf secret-proxy-token",
				"--cors-origin", origin,
			})
			err := cmd.Execute()
			if err == nil {
				t.Fatalf("expected startup rejection for --cors-origin %q, got nil", origin)
			}
			if !strings.Contains(err.Error(), "--cors-origin") {
				t.Fatalf("expected --cors-origin validation error, got: %v", err)
			}
		})
	}

	validOrigins := []string{
		"https://antigravity.google.com",
		"https://app.example.com:8443",
		"http://127.0.0.1:3000",
		"http://[::1]:5173",
		"http://localhost:8080",
	}
	for _, origin := range validOrigins {
		t.Run("accept/"+origin, func(t *testing.T) {
			norm, err := validateCORSOrigin(origin)
			if err != nil {
				t.Fatalf("expected valid --cors-origin %q, got error: %v", origin, err)
			}
			if norm != origin {
				t.Fatalf("expected normalized origin %q, got %q", origin, norm)
			}
		})
	}
}

func TestTokenProxyCORSPreflightAndCSRFEnforcement(t *testing.T) {
	t.Run("with allowlisted origins", func(t *testing.T) {
		var upstreamHits atomic.Int64
		var sawCookieHeader atomic.Bool
		var sawAuthHeader string
		var mu sync.Mutex

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upstreamHits.Add(1)
			if r.Header.Get("Cookie") != "" {
				sawCookieHeader.Store(true)
			}
			mu.Lock()
			sawAuthHeader = r.Header.Get("Authorization")
			mu.Unlock()

			// Attempt to inject overly permissive CORS headers from upstream; proxy must strip them.
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer upstream.Close()

		proxyBase, _ := startTestTokenProxy(
			t,
			upstream.URL,
			"--cors-origin", "https://antigravity.google.com",
			"--cors-origin", "http://127.0.0.1:3000",
		)

		client := &http.Client{Timeout: 5 * time.Second}

		// 1. OPTIONS preflight with allowlisted Origin + Sec-Fetch-Site: cross-site succeeds locally with 204.
		req, err := http.NewRequest(http.MethodOptions, proxyBase+"/ap/local/v1/chat/completions", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", "https://antigravity.google.com")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Access-Control-Request-Method", "POST")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("expected 204 preflight, got %d", resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "https://antigravity.google.com" {
			t.Fatalf("unexpected Access-Control-Allow-Origin: %q", got)
		}
		if got := resp.Header.Get("Access-Control-Allow-Credentials"); got != "" {
			t.Fatalf("Access-Control-Allow-Credentials must not be set, got %q", got)
		}
		if got := resp.Header.Get("Access-Control-Allow-Methods"); got != "GET, POST, OPTIONS" {
			t.Fatalf("unexpected Access-Control-Allow-Methods: %q", got)
		}
		if got := resp.Header.Get("Access-Control-Max-Age"); got != "3600" {
			t.Fatalf("unexpected Access-Control-Max-Age: %q", got)
		}
		if !strings.Contains(strings.Join(resp.Header.Values("Vary"), ","), "Origin") {
			t.Fatalf("expected Vary: Origin on preflight, got %v", resp.Header.Values("Vary"))
		}
		if upstreamHits.Load() != 0 {
			t.Fatalf("preflight should not reach upstream, got %d hits", upstreamHits.Load())
		}

		// 2. OPTIONS preflight with disallowed or null Origin is rejected with 403.
		for _, badOrigin := range []string{"https://evil.example", "null"} {
			req, err := http.NewRequest(http.MethodOptions, proxyBase+"/ap/local/v1/chat/completions", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Origin", badOrigin)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("Origin %q expected 403, got %d", badOrigin, resp.StatusCode)
			}
			if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
				t.Fatalf("disallowed Origin %q got ACAO=%q", badOrigin, got)
			}
		}

		// 3. POST with allowlisted Origin, Sec-Fetch-Site: cross-site, and browser Cookie strips Cookie and sets exact ACAO.
		req, err = http.NewRequest(http.MethodPost, proxyBase+"/ap/local/v1/chat/completions", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", "https://antigravity.google.com")
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Cookie", "session=browser-secret")
		req.Header.Set("Authorization", "Bearer placeholder")
		resp, err = client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for allowlisted Origin POST, got %d body=%s", resp.StatusCode, string(body))
		}
		if sawCookieHeader.Load() {
			t.Fatalf("browser Cookie header must be stripped before upstream")
		}
		mu.Lock()
		gotAuth := sawAuthHeader
		mu.Unlock()
		if gotAuth != "Bearer secret-proxy-token" {
			t.Fatalf("expected injected proxy bearer token, got %q", gotAuth)
		}
		if acaoVals := resp.Header.Values("Access-Control-Allow-Origin"); len(acaoVals) != 1 || acaoVals[0] != "https://antigravity.google.com" {
			t.Fatalf("expected single exact Access-Control-Allow-Origin, got %v", acaoVals)
		}
		if got := resp.Header.Get("Access-Control-Allow-Credentials"); got != "" {
			t.Fatalf("upstream Access-Control-Allow-Credentials must be stripped, got %q", got)
		}
		if !strings.Contains(strings.Join(resp.Header.Values("Vary"), ","), "Origin") {
			t.Fatalf("expected Vary: Origin, got %v", resp.Header.Values("Vary"))
		}

		// 4. POST with disallowed Origin, cross-site without Origin, or duplicate Origin -> 403 without token/cookie leaks.
		hitsBefore := upstreamHits.Load()

		reqBadOrigin, _ := http.NewRequest(http.MethodPost, proxyBase+"/ap/local/v1/chat/completions", strings.NewReader(`{}`))
		reqBadOrigin.Header.Set("Origin", "https://evil.example")
		reqBadOrigin.Header.Set("Cookie", "session=secret-cookie")
		resp, err = client.Do(reqBadOrigin)
		if err != nil {
			t.Fatal(err)
		}
		errBody1, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for disallowed Origin POST, got %d", resp.StatusCode)
		}
		if strings.Contains(string(errBody1), "secret-proxy-token") || strings.Contains(string(errBody1), "secret-cookie") || strings.Contains(string(errBody1), "Authorization") {
			t.Fatalf("error response leaked sensitive strings: %q", string(errBody1))
		}

		reqCrossSiteNoOrigin, _ := http.NewRequest(http.MethodPost, proxyBase+"/ap/local/v1/chat/completions", strings.NewReader(`{}`))
		reqCrossSiteNoOrigin.Header.Set("Sec-Fetch-Site", "cross-site")
		resp, err = client.Do(reqCrossSiteNoOrigin)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for Sec-Fetch-Site: cross-site without Origin, got %d", resp.StatusCode)
		}

		reqMultiOrigin, _ := http.NewRequest(http.MethodPost, proxyBase+"/ap/local/v1/chat/completions", strings.NewReader(`{}`))
		reqMultiOrigin.Header["Origin"] = []string{"https://antigravity.google.com", "https://evil.example"}
		resp, err = client.Do(reqMultiOrigin)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for duplicate Origin headers, got %d", resp.StatusCode)
		}

		if upstreamHits.Load() != hitsBefore {
			t.Fatalf("rejected browser requests reached upstream: before=%d after=%d", hitsBefore, upstreamHits.Load())
		}

		// 5. Non-browser CLI/SDK request without Origin or Sec-Fetch-Site passes cleanly.
		reqCLI, _ := http.NewRequest(http.MethodPost, proxyBase+"/ap/local/v1/chat/completions", strings.NewReader(`{}`))
		resp, err = client.Do(reqCLI)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for non-browser CLI request, got %d", resp.StatusCode)
		}
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("expected empty ACAO for non-Origin request, got %q", got)
		}

		// 6. Upstream outage returns static 502 with zero credential/cookie leakage.
		upstream.Close()
		reqDown, _ := http.NewRequest(http.MethodPost, proxyBase+"/ap/local/v1/chat/completions", strings.NewReader(`{}`))
		reqDown.Header.Set("Origin", "http://127.0.0.1:3000")
		reqDown.Header.Set("Cookie", "session=browser-secret")
		resp, err = client.Do(reqDown)
		if err != nil {
			t.Fatal(err)
		}
		downBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("expected 502 on upstream failure, got %d", resp.StatusCode)
		}
		if strings.Contains(string(downBody), "secret-proxy-token") || strings.Contains(string(downBody), "browser-secret") {
			t.Fatalf("502 error leaked token or cookie: %q", string(downBody))
		}
	})

	t.Run("without cors-origin configured", func(t *testing.T) {
		var upstreamHits atomic.Int64
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upstreamHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		proxyBase, _ := startTestTokenProxy(t, upstream.URL)
		client := &http.Client{Timeout: 5 * time.Second}

		reqOpt, _ := http.NewRequest(http.MethodOptions, proxyBase+"/ap/local/v1/chat/completions", nil)
		reqOpt.Header.Set("Origin", "http://127.0.0.1:3000")
		resp, err := client.Do(reqOpt)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for OPTIONS Origin without --cors-origin, got %d", resp.StatusCode)
		}

		reqPost, _ := http.NewRequest(http.MethodPost, proxyBase+"/ap/local/v1/chat/completions", strings.NewReader(`{}`))
		reqPost.Header.Set("Origin", "https://antigravity.google.com")
		resp, err = client.Do(reqPost)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for POST Origin without --cors-origin, got %d", resp.StatusCode)
		}

		reqCSRF, _ := http.NewRequest(http.MethodPost, proxyBase+"/ap/local/v1/chat/completions", strings.NewReader(`{}`))
		reqCSRF.Header.Set("Sec-Fetch-Site", "cross-site")
		resp, err = client.Do(reqCSRF)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for Sec-Fetch-Site: cross-site without --cors-origin, got %d", resp.StatusCode)
		}

		if upstreamHits.Load() != 0 {
			t.Fatalf("rejected requests should not hit upstream, got %d", upstreamHits.Load())
		}

		// Non-browser request still succeeds.
		reqOK, _ := http.NewRequest(http.MethodPost, proxyBase+"/ap/local/v1/chat/completions", strings.NewReader(`{}`))
		resp, err = client.Do(reqOK)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for non-browser request, got %d", resp.StatusCode)
		}
	})
}
