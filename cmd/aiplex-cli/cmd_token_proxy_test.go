package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestTokenProxyValidation(t *testing.T) {
	for _, bad := range []string{"0.0.0.0:8080", "192.168.1.10:8080"} {
		cmd := authTokenProxyCmd()
		cmd.SetArgs([]string{"local", "--listen", bad})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "refusing non-loopback") {
			t.Fatalf("want non-loopback refusal for %s, got %v", bad, err)
		}
	}

	// Empty / failing initial token command must fail closed before opening listener.
	t.Setenv("AIPLEX_URL", "http://127.0.0.1:18590")
	cmd := authTokenProxyCmd()
	cmd.SetArgs([]string{"local", "--listen", "127.0.0.1:0", "--token-command", "false"})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected initial token failure to refuse startup")
	}
}

func TestTokenProxyForwardingAndAuthInjection(t *testing.T) {
	var headerMu sync.Mutex
	var receivedAuth string
	var receivedGoogKey string
	var receivedHeaderKey string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headerMu.Lock()
		receivedAuth = r.Header.Get("Authorization")
		receivedGoogKey = r.Header.Get("X-Goog-Api-Key")
		receivedHeaderKey = r.Header.Get("X-Api-Key")
		headerMu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/sse") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: chunk1\n\n"))
			w.(http.Flusher).Flush()
			_, _ = w.Write([]byte("data: chunk2\n\n"))
			w.(http.Flusher).Flush()
			return
		}
		if r.URL.Path == "/ap/local/chat" {
			_, _ = w.Write([]byte("ok-response"))
			return
		}
		if r.URL.Path == "/otlp/v1/logs" {
			_, _ = w.Write([]byte("ok-otlp"))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer upstream.Close()

	// Set API URL environment variable BEFORE starting the proxy.
	t.Setenv("AIPLEX_URL", upstream.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cmd := authTokenProxyCmd()
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"local", "--listen", "127.0.0.1:0", "--token-command", "echo fresh-token-123", "--refresh-interval", "10s"})

	errCh := make(chan error, 1)
	outBuf := &lockedBuffer{}
	cmd.SetOut(outBuf)

	go func() {
		errCh <- cmd.Execute()
	}()

	var proxyURL string
	for start := time.Now(); time.Since(start) < 5*time.Second; {
		out := outBuf.String()
		if idx := strings.Index(out, "Listening on "); idx >= 0 {
			line := out[idx+len("Listening on "):]
			if nl := strings.Index(line, "\n"); nl >= 0 {
				proxyURL = strings.TrimSpace(line[:nl])
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	if proxyURL == "" {
		cancel()
		t.Fatalf("proxy failed to start, output: %s", outBuf.String())
	}

	client := &http.Client{Timeout: 2 * time.Second}
	req, _ := http.NewRequest("GET", proxyURL+"/chat", nil)
	req.Header.Set("Authorization", "Bearer dummy-user-token")
	req.Header.Set("X-Goog-Api-Key", "dummy-google-key")
	req.Header.Set("X-Api-Key", "dummy-api-key")

	resp, err := client.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("proxy request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK || string(body) != "ok-response" {
		t.Fatalf("proxy response: status=%d body=%q", resp.StatusCode, string(body))
	}

	headerMu.Lock()
	gotAuth, gotGoog, gotAPIKey := receivedAuth, receivedGoogKey, receivedHeaderKey
	headerMu.Unlock()
	if gotAuth != "Bearer fresh-token-123" {
		t.Errorf("want Authorization: Bearer fresh-token-123, got %q", gotAuth)
	}
	if gotGoog != "" || gotAPIKey != "" {
		t.Errorf("dummy keys were not stripped: X-Goog-Api-Key=%q X-Api-Key=%q", gotGoog, gotAPIKey)
	}

	baseRoot := strings.TrimSuffix(proxyURL, "/ap/local")
	for _, blocked := range []string{"/other/path", "/ap/local2/chat", "/api/v1/iam/whoami"} {
		badReq, _ := http.NewRequest("GET", baseRoot+blocked, nil)
		badResp, err := client.Do(badReq)
		if err != nil {
			t.Fatalf("request %s failed: %v", blocked, err)
		}
		badResp.Body.Close()
		if badResp.StatusCode != http.StatusNotFound {
			t.Errorf("want 404 for %s, got %d", blocked, badResp.StatusCode)
		}
	}

	otlpReq, _ := http.NewRequest("POST", baseRoot+"/otlp/v1/logs", strings.NewReader("{}"))
	otlpResp, err := client.Do(otlpReq)
	if err != nil {
		t.Fatalf("otlp request failed: %v", err)
	}
	otlpResp.Body.Close()
	if otlpResp.StatusCode != http.StatusOK {
		t.Errorf("want 200 for /otlp/v1/logs, got %d", otlpResp.StatusCode)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("proxy shutdown error: %v", err)
	}
}

func TestTokenProxySecurityHardening(t *testing.T) {
	// F-04: Reject non-loopback HTTP, unsupported schemes, userinfo, query/fragment, and zone IDs.
	for _, badTarget := range []string{
		"http://203.0.113.10:8080",
		"ftp://evil.example:21",
		"http://user:pass@127.0.0.1:8080",
		"https://sts.example.com?token=secret",
		"https://sts.example.com#frag",
		"https://[::1%25eth0]:8443",
	} {
		t.Run("reject_target_"+badTarget, func(t *testing.T) {
			t.Setenv("AIPLEX_URL", badTarget)
			cmd := authTokenProxyCmd()
			cmd.SetArgs([]string{"local", "--listen", "127.0.0.1:0", "--token-command", "echo tok"})
			if err := cmd.Execute(); err == nil {
				t.Fatalf("expected target %q to be rejected", badTarget)
			}
		})
	}

	// F-03 & F-04 & F-05: IAP stripping, ambient HTTP_PROXY bypass, encoded traversal rejection,
	// Bedrock ARN %2F preservation, and fail-closed 503 on failed refresh.
	var proxyHits int
	evilHTTPProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits++
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer evilHTTPProxy.Close()
	t.Setenv("HTTP_PROXY", evilHTTPProxy.URL)
	t.Setenv("HTTPS_PROXY", evilHTTPProxy.URL)

	var headerMu sync.Mutex
	var seenIAP, seenAuth, seenEscapedPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headerMu.Lock()
		seenIAP = r.Header.Get("X-Goog-Iap-Jwt-Assertion")
		seenAuth = r.Header.Get("Authorization")
		seenEscapedPath = r.URL.EscapedPath()
		headerMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()
	t.Setenv("AIPLEX_URL", upstream.URL)

	flagFile := t.TempDir() + "/fail"
	script := "if [ -f " + flagFile + " ]; then exit 1; fi; touch " + flagFile + "; echo proxy-token-1"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := authTokenProxyCmd()
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"local", "--listen", "127.0.0.1:0", "--token-command", script, "--refresh-interval", "1s"})
	outBuf := &lockedBuffer{}
	cmd.SetOut(outBuf)
	errCh := make(chan error, 1)
	go func() { errCh <- cmd.Execute() }()

	var proxyURL string
	for start := time.Now(); time.Since(start) < 5*time.Second; {
		out := outBuf.String()
		if idx := strings.Index(out, "Listening on "); idx >= 0 {
			line := out[idx+len("Listening on "):]
			if nl := strings.Index(line, "\n"); nl >= 0 {
				proxyURL = strings.TrimSpace(line[:nl])
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if proxyURL == "" {
		cancel()
		t.Fatalf("proxy failed to start: %s", outBuf.String())
	}

	client := &http.Client{Timeout: 2 * time.Second}

	// F-03: X-Goog-Iap-Jwt-Assertion must be stripped.
	req, _ := http.NewRequest("GET", proxyURL+"/v1/models", nil)
	req.Header.Set("X-Goog-Iap-Jwt-Assertion", "spoofed-iap-jwt")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	headerMu.Lock()
	gotIAP, gotAuth := seenIAP, seenAuth
	headerMu.Unlock()
	if gotIAP != "" {
		t.Fatalf("expected X-Goog-Iap-Jwt-Assertion stripped, got %q", gotIAP)
	}
	if gotAuth != "Bearer proxy-token-1" {
		t.Fatalf("expected Bearer proxy-token-1, got %q", gotAuth)
	}

	// F-05: Encoded path traversal must be rejected (404), while %2F in a single Bedrock ARN segment is allowed.
	for _, trav := range []string{
		"/ap/local/%2e%2e/%2e%2e/api/v1/budgets",
		"/ap/local/foo%2f..%2f..%2fapi/v1/budgets",
		"/otlp/v1/%2e%2e/api/v1/budgets",
	} {
		baseRoot := strings.TrimSuffix(proxyURL, "/ap/local")
		tReq, _ := http.NewRequest("GET", baseRoot+trav, nil)
		tResp, err := client.Do(tReq)
		if err != nil {
			t.Fatal(err)
		}
		tResp.Body.Close()
		if tResp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected 404 for traversal path %q, got %d", trav, tResp.StatusCode)
		}
	}

	arnResp, err := client.Get(proxyURL + "/bedrock/model/arn%3Aaws%3Abedrock%3Aus-east-1%3A123%3Ainference-profile%2Fus.anthropic.claude/invoke")
	if err != nil {
		t.Fatal(err)
	}
	arnResp.Body.Close()
	if arnResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for legitimate %%2F Bedrock ARN path, got %d", arnResp.StatusCode)
	}
	headerMu.Lock()
	gotEscaped := seenEscapedPath
	headerMu.Unlock()
	if !strings.Contains(gotEscaped, "inference-profile%2Fus.anthropic.claude") {
		t.Fatalf("expected escaped ARN segment preserved, got %q", gotEscaped)
	}

	// F-05: After 1s refresh failure, proxy must fail closed with 503 instead of serving stale token.
	time.Sleep(1250 * time.Millisecond)
	staleResp, err := client.Get(proxyURL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	staleResp.Body.Close()
	if staleResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 after failed refresh, got %d", staleResp.StatusCode)
	}
	if proxyHits != 0 {
		t.Fatalf("ReverseProxy honored ambient HTTP_PROXY (%d hits)", proxyHits)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("proxy shutdown error: %v", err)
	}
}
