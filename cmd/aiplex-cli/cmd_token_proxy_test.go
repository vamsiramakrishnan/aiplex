package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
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
	clearTargetFlags(t)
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
	var receivedTags string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headerMu.Lock()
		receivedAuth = r.Header.Get("Authorization")
		receivedGoogKey = r.Header.Get("X-Goog-Api-Key")
		receivedHeaderKey = r.Header.Get("X-Api-Key")
		receivedTags = r.Header.Get("X-AIPlex-Tags")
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
	clearTargetFlags(t)
	t.Setenv("AIPLEX_URL", upstream.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cmd := authTokenProxyCmd()
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"local", "--listen", "127.0.0.1:0", "--token-command", "echo fresh-token-123", "--refresh-interval", "10s", "--default-tag", "sj_run=demo", "--default-tag", "by_branch=ledger"})

	errCh := make(chan error, 1)
	outBuf := &lockedBuffer{}
	cmd.SetOut(outBuf)

	go func() {
		errCh <- cmd.Execute()
	}()

	var proxyURL string
	wait.Until(t, 5*time.Second, "token proxy listening", func() bool {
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
	gotAuth, gotGoog, gotAPIKey, tags := receivedAuth, receivedGoogKey, receivedHeaderKey, receivedTags
	headerMu.Unlock()
	if gotAuth != "Bearer fresh-token-123" {
		t.Errorf("want Authorization: Bearer fresh-token-123, got %q", gotAuth)
	}
	if gotGoog != "" || gotAPIKey != "" {
		t.Errorf("dummy keys were not stripped: X-Goog-Api-Key=%q X-Api-Key=%q", gotGoog, gotAPIKey)
	}

	if tags != "by_branch=ledger,sj_run=demo" {
		t.Errorf("untagged SDK request got %q", tags)
	}
	req.Header.Set("X-AIPlex-Tags", "by_branch=other,by_turn=2")
	tagged, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	tagged.Body.Close()
	headerMu.Lock()
	tags = receivedTags
	headerMu.Unlock()
	if tags != "by_branch=other,by_turn=2" {
		t.Errorf("overwrote the client's own correlation tags: %q", tags)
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

	headerMu.Lock()
	tags = receivedTags
	headerMu.Unlock()
	if tags != "" {
		t.Errorf("default tags leaked to telemetry: %q", tags)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("proxy shutdown error: %v", err)
	}
}

func TestTokenProxySecurityHardening(t *testing.T) {
	clearTargetFlags(t)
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
	wait.Until(t, 5*time.Second, "token proxy listening", func() bool {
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
	wait.Until(t, 5*time.Second, "failed refresh fails closed with 503", func() bool {
		resp, err := client.Get(proxyURL + "/v1/models")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable
	})
	if proxyHits != 0 {
		t.Fatalf("ReverseProxy honored ambient HTTP_PROXY (%d hits)", proxyHits)
	}

	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("proxy shutdown error: %v", err)
	}
}

func makeUnsignedTestJWT(t *testing.T, sub string, exp time.Time) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	payloadBytes, err := json.Marshal(map[string]any{
		"sub": sub,
		"exp": exp.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := base64.RawURLEncoding.EncodeToString(payloadBytes)
	return hdr + "." + payload + ".sig"
}

func TestTokenProxyDefaultListenAddress(t *testing.T) {
	cmd := authTokenProxyCmd()
	f := cmd.Flags().Lookup("listen")
	if f == nil {
		t.Fatal("missing --listen flag")
	}
	if f.DefValue != "127.0.0.1:8787" {
		t.Fatalf("default --listen = %q, want 127.0.0.1:8787", f.DefValue)
	}
}

func TestTokenProxyDynamicOIDCRefreshSingleflightAndPersistence(t *testing.T) {
	clearTargetFlags(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_TOKEN", "")
	t.Setenv("AIPLEX_URL", "")
	t.Setenv("AIPLEX_CONTEXT", "")

	baseNow := time.Now().UTC().Truncate(time.Second)
	var clockMu sync.Mutex
	curNow := baseNow
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	setNow := func(next time.Time) {
		clockMu.Lock()
		curNow = next
		clockMu.Unlock()
	}

	var refreshHits atomic.Int64
	var revokeRefresh atomic.Bool
	blockSecondRefresh := make(chan struct{})
	secondRefreshEntered := make(chan struct{}, 1)

	expiredTok := makeUnsignedTestJWT(t, "alice", baseNow.Add(-10*time.Minute))
	tok1 := makeUnsignedTestJWT(t, "alice-refreshed-1", baseNow.Add(30*time.Minute))
	tok2 := makeUnsignedTestJWT(t, "alice-refreshed-2", baseNow.Add(90*time.Minute))

	var mu sync.Mutex
	var lastAuth string
	var sawRefreshTokens []string
	var sawClientID string

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/aiplex-auth":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tenant": "corp",
				"providers": []map[string]any{
					{
						"provider_id":            "corp-oidc",
						"preset":                 "generic",
						"authorization_endpoint": srv.URL + "/oidc/authorize",
						"token_endpoint":         srv.URL + "/oidc/token",
						"client_id":              "corp-cli-client",
						"token_use":              "access_token",
					},
				},
			})
		case "/oidc/token":
			n := refreshHits.Add(1)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			mu.Lock()
			sawRefreshTokens = append(sawRefreshTokens, r.FormValue("refresh_token"))
			sawClientID = r.FormValue("client_id")
			mu.Unlock()
			if revokeRefresh.Load() {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			if n == 2 {
				select {
				case secondRefreshEntered <- struct{}{}:
				default:
				}
				<-blockSecondRefresh
			}
			w.Header().Set("Content-Type", "application/json")
			switch n {
			case 1:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  tok1,
					"refresh_token": "rt-rotated-1",
					"token_type":    "Bearer",
					"expires_in":    1800,
				})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  tok2,
					"refresh_token": "rt-rotated-2",
					"token_type":    "Bearer",
					"expires_in":    3600,
				})
			}
		case "/ap/local/v1/models":
			mu.Lock()
			lastAuth = r.Header.Get("Authorization")
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := &cliconfig.Config{
		CurrentContext: "corp",
		Contexts: map[string]*cliconfig.Context{
			"corp": {Name: "corp", URL: srv.URL},
		},
	}
	if err := cfg.Save(); err != nil {
		t.Fatalf("save config: %v", err)
	}
	creds := &cliconfig.Credentials{
		Tokens: map[string]*cliconfig.TokenEntry{
			"corp": {
				AccessToken:  expiredTok,
				RefreshToken: "rt-initial",
				TokenType:    "bearer",
				ExpiresAt:    baseNow.Add(-10 * time.Minute).Format(time.RFC3339),
			},
		},
	}
	if err := creds.Save(); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	// Phase 1: Full command startup refreshes an already-expired stored token
	// transparently without printing refresh output or secrets to stdout.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	outW := newLineNotifyWriter()
	var errBuf bytes.Buffer
	cmd := authTokenProxyCmd()
	cmd.SetOut(outW)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"local", "--listen", "127.0.0.1:0"})

	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx) }()

	var listenLine string
	select {
	case line := <-outW.lineCh:
		listenLine = line
	case err := <-done:
		t.Fatalf("token-proxy exited early: err=%v stderr=%s", err, errBuf.String())
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatalf("timed out waiting for proxy listen line")
	}
	if !strings.HasPrefix(listenLine, "Listening on http://") {
		cancel()
		t.Fatalf("unexpected stdout line: %q", listenLine)
	}
	if strings.Contains(listenLine, tok1) || strings.Contains(listenLine, "rt-initial") || strings.Contains(listenLine, "rt-rotated-1") {
		cancel()
		t.Fatalf("stdout leaked token material: %q", listenLine)
	}

	proxyURL := strings.TrimPrefix(listenLine, "Listening on ")
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(proxyURL + "/v1/models")
	if err != nil {
		cancel()
		t.Fatalf("request through token-proxy: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("want 200 after startup dynamic refresh, got %d", resp.StatusCode)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("proxy shutdown error: %v", err)
	}

	mu.Lock()
	gotAuth := lastAuth
	gotClientID := sawClientID
	mu.Unlock()
	if gotAuth != "Bearer "+tok1 {
		t.Fatalf("upstream got Authorization %q, want Bearer tok1", gotAuth)
	}
	if gotClientID != "corp-cli-client" {
		t.Fatalf("OIDC discovery client_id = %q, want corp-cli-client", gotClientID)
	}
	if refreshHits.Load() != 1 {
		t.Fatalf("expected 1 startup refresh hit, got %d", refreshHits.Load())
	}

	// Verify silent persistence updated encrypted credentials.json with mode 0600.
	dir, err := cliconfig.Dir()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "credentials.json"))
	if err != nil {
		t.Fatalf("stat credentials.json: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials.json mode = %o, want 0600", info.Mode().Perm())
	}
	reloaded, err := cliconfig.LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	entry := reloaded.GetToken("corp")
	if entry == nil || entry.AccessToken != tok1 || entry.RefreshToken != "rt-rotated-1" {
		t.Fatalf("persisted credentials = %+v, want tok1 / rt-rotated-1", entry)
	}

	// Phase 2: Concurrent mid-flight expiry triggers a single coalesced refresh
	// (singleflight) and forwards the newly rotated Bearer token to all callers.
	fetcher := &storedTokenFetcher{
		targetBaseURL: srv.URL,
		httpClient:    newProxyAuthHTTPClient(5*time.Second, nil),
		now:           nowFn,
	}
	cache := newProxyTokenCache(context.Background(), fetcher.fetch, 4*time.Minute, false, 5*time.Second)
	cache.now = nowFn
	if _, err := cache.init(context.Background()); err != nil {
		t.Fatalf("cache.init: %v", err)
	}
	parsedTarget, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	handler := newTokenProxyHandler("local", map[string]bool{}, cache, newTokenReverseProxy(parsedTarget, nil, ""))
	proxySrv := httptest.NewServer(handler)
	defer proxySrv.Close()

	// Advance fake clock past tok1's 30m expiry.
	setNow(baseNow.Add(35 * time.Minute))

	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := client.Get(proxySrv.URL + "/ap/local/v1/models")
			if err != nil {
				errs <- err
				return
			}
			_, _ = io.ReadAll(r.Body)
			r.Body.Close()
			if r.StatusCode != http.StatusOK {
				errs <- fmt.Errorf("status=%d", r.StatusCode)
			}
		}()
	}

	select {
	case <-secondRefreshEntered:
	case <-time.After(5 * time.Second):
		close(blockSecondRefresh)
		t.Fatal("timed out waiting for singleflight refresh to start")
	}
	close(blockSecondRefresh)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent request failed: %v", err)
	}
	if refreshHits.Load() != 2 {
		t.Fatalf("expected singleflight to coalesce %d callers into 1 refresh (total 2), got %d", callers, refreshHits.Load())
	}
	mu.Lock()
	gotAuth2 := lastAuth
	gotRefreshSeq := append([]string(nil), sawRefreshTokens...)
	mu.Unlock()
	if gotAuth2 != "Bearer "+tok2 {
		t.Fatalf("upstream got Authorization %q, want Bearer tok2", gotAuth2)
	}
	if len(gotRefreshSeq) != 2 || gotRefreshSeq[0] != "rt-initial" || gotRefreshSeq[1] != "rt-rotated-1" {
		t.Fatalf("refresh token rotation sequence = %v, want [rt-initial rt-rotated-1]", gotRefreshSeq)
	}

	// Phase 3: Revoked refresh token fails closed with 503 after expiry and leaks no secrets.
	revokeRefresh.Store(true)
	setNow(baseNow.Add(120 * time.Minute))
	revResp, err := client.Get(proxySrv.URL + "/ap/local/v1/models")
	if err != nil {
		t.Fatalf("revoked request failed: %v", err)
	}
	revBody, _ := io.ReadAll(revResp.Body)
	revResp.Body.Close()
	if revResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("want 503 after revoked refresh token on expiry, got %d", revResp.StatusCode)
	}
	if strings.Contains(string(revBody), tok2) || strings.Contains(string(revBody), "rt-rotated-2") {
		t.Fatalf("503 response leaked secret: %q", string(revBody))
	}
}

// One of the callers can have looked at the cache just before another one stored the
// new token. It must not fetch again, however the callers are scheduled.
func TestProxyTokenCacheFetchesOncePerExpiry(t *testing.T) {
	start := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	now := start
	var fetches atomic.Int64
	cache := newProxyTokenCache(t.Context(), func(context.Context, bool) (string, time.Time, error) {
		n := fetches.Add(1)
		return fmt.Sprint("token-", n), start.Add(time.Duration(n) * time.Hour), nil
	}, 4*time.Minute, false, time.Minute)
	cache.now = func() time.Time { return now }
	for round := int64(1); round <= 2000; round++ {
		var callers sync.WaitGroup
		for range 8 {
			callers.Go(func() {
				if got, err := cache.getToken(t.Context()); err != nil || got != fmt.Sprint("token-", round) {
					t.Errorf("round %d: got %q, %v", round, got, err)
				}
			})
		}
		callers.Wait()
		if got := fetches.Load(); got != round || t.Failed() {
			t.Fatalf("round %d: %d fetches for one expired token", round, got-round+1)
		}
		now = now.Add(time.Hour)
	}
}

func TestTokenProxyDynamicOAuthFallbackRefresh(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_TOKEN", "")
	t.Setenv("AIPLEX_URL", "")
	t.Setenv("AIPLEX_CONTEXT", "")

	now := time.Now().UTC().Truncate(time.Second)
	expiredTok := makeUnsignedTestJWT(t, "bob", now.Add(-5*time.Minute))
	freshTok := makeUnsignedTestJWT(t, "bob-fresh", now.Add(45*time.Minute))

	var sawPath, sawClientID, sawGrant, sawRefresh string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/aiplex-auth":
			http.NotFound(w, r)
		case "/oauth2/token":
			_ = r.ParseForm()
			sawPath = r.URL.Path
			sawClientID = r.FormValue("client_id")
			sawGrant = r.FormValue("grant_type")
			sawRefresh = r.FormValue("refresh_token")
			w.Header().Set("Content-Type", "application/json")
			// Intentionally omit refresh_token to confirm unrotated refresh token preservation.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": freshTok,
				"token_type":   "Bearer",
				"expires_in":   2700,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := &cliconfig.Config{
		CurrentContext: "dev",
		Contexts: map[string]*cliconfig.Context{
			"dev": {Name: "dev", URL: srv.URL},
		},
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	creds := &cliconfig.Credentials{
		Tokens: map[string]*cliconfig.TokenEntry{
			"dev": {
				AccessToken:  expiredTok,
				RefreshToken: "rt-sticky",
				TokenType:    "bearer",
				ExpiresAt:    now.Add(-5 * time.Minute).Format(time.RFC3339),
			},
		},
	}
	if err := creds.Save(); err != nil {
		t.Fatal(err)
	}

	fetcher := &storedTokenFetcher{
		targetBaseURL: srv.URL,
		httpClient:    newProxyAuthHTTPClient(5*time.Second, nil),
		now:           func() time.Time { return now },
	}
	tok, exp, err := fetcher.fetch(context.Background(), false)
	if err != nil {
		t.Fatalf("fallback refresh failed: %v", err)
	}
	if tok != freshTok {
		t.Fatalf("got token %q, want freshTok", tok)
	}
	if !exp.Equal(now.Add(45 * time.Minute)) {
		t.Fatalf("got exp %v, want %v", exp, now.Add(45*time.Minute))
	}
	if sawPath != "/oauth2/token" || sawClientID != "aiplex-cli" || sawGrant != "refresh_token" || sawRefresh != "rt-sticky" {
		t.Fatalf("unexpected fallback refresh request: path=%q client_id=%q grant=%q refresh=%q", sawPath, sawClientID, sawGrant, sawRefresh)
	}

	reloaded, err := cliconfig.LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	entry := reloaded.GetToken("dev")
	if entry == nil || entry.AccessToken != freshTok || entry.RefreshToken != "rt-sticky" {
		t.Fatalf("persisted fallback entry = %+v, want freshTok and preserved rt-sticky", entry)
	}
}

// TestTokenReverseProxyConnectionHeaderCannotDropToken checks that the
// injected bearer token survives a caller's Connection header naming
// Authorization, and that caller credentials and forwarding headers do not
// reach the upstream.
func TestTokenReverseProxyConnectionHeaderCannotDropToken(t *testing.T) {
	seen := make(chan http.Header, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
	}))
	defer upstream.Close()
	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := newTokenReverseProxy(target, nil, "")
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), proxyTokenCtxKey{}, "minted-token")))
	}))
	defer front.Close()

	req, err := http.NewRequest(http.MethodGet, front.URL+"/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Connection", "Authorization")
	req.Header.Set("Authorization", "Bearer placeholder")
	req.Header.Set("Cookie", "session=browser")
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	got := <-seen
	if auth := got.Get("Authorization"); auth != "Bearer minted-token" {
		t.Fatalf("upstream Authorization = %q, want the minted token", auth)
	}
	for _, name := range []string{"Cookie", "X-Forwarded-For", "Forwarded"} {
		if v := got.Get(name); v != "" {
			t.Fatalf("upstream received %s = %q", name, v)
		}
	}
}

// clearTargetFlags clears the --url and --token globals for one test. They
// outrank AIPLEX_URL and AIPLEX_TOKEN, and an earlier test in a shuffled run
// can leave them pointing at a closed server.
func clearTargetFlags(t *testing.T) {
	t.Helper()
	oldURL, oldToken := apiURL, token
	apiURL, token = "", ""
	t.Cleanup(func() { apiURL, token = oldURL, oldToken })
}

func TestTokenProxyInvalidDefaultTagsFailBeforeLogin(t *testing.T) {
	clearTargetFlags(t)
	for _, flags := range [][]string{
		{"--default-tag", "sj_run"},
		{"--default-tag", "sj_run=first", "--default-tag", "sj_run=second"},
		{"--default-tag", "sj_run=run,role=admin"},
		{"--default-tag", "sj_run=" + strings.Repeat("a", 513)},
	} {
		cmd := authTokenProxyCmd()
		cmd.SetArgs(append([]string{"local"}, flags...))
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--default-tag") {
			t.Fatalf("expected invalid default tags, got %v", err)
		}
	}
}
