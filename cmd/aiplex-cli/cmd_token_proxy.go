package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sync/singleflight"

	"github.com/vamsiramakrishnan/aiplex/internal/harness"
	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

const (
	defaultTokenProxyListen = harness.DefaultTokenProxyAddr
	storedTokenRefreshSkew  = 5 * time.Minute
	maxOAuthRefreshBytes    = 1 << 20
)

type proxyTokenCtxKey struct{}

var (
	accessPointSlugRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	corsHostLabelRe   = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

func validTCPPort(port string) bool {
	if port == "" || len(port) > 5 || port[0] == '0' {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func validateCORSOrigin(raw string) (string, error) {
	if raw == "" || len(raw) > 2048 || strings.ContainsAny(raw, "*\\ \t\r\n?,#@") {
		return "", fmt.Errorf("invalid --cors-origin %q: must be an exact scheme://host[:port] origin without wildcards, path, query, or fragment", raw)
	}
	if !strings.HasPrefix(raw, "https://") && !strings.HasPrefix(raw, "http://") {
		return "", fmt.Errorf("invalid --cors-origin %q: scheme must be https or loopback http", raw)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", fmt.Errorf("invalid --cors-origin %q: must be an exact scheme://host[:port] origin without path, query, fragment, or userinfo", raw)
	}
	if strings.Contains(u.Host, "%") || strings.HasSuffix(u.Host, ":") {
		return "", fmt.Errorf("invalid --cors-origin %q: invalid host", raw)
	}
	if port := u.Port(); port != "" && !validTCPPort(port) {
		return "", fmt.Errorf("invalid --cors-origin %q: invalid port", raw)
	}
	host := u.Hostname()
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return "", fmt.Errorf("invalid --cors-origin %q: invalid hostname", raw)
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return "", fmt.Errorf("invalid --cors-origin %q: IP address is not allowed", raw)
		}
	} else {
		for _, label := range strings.Split(host, ".") {
			if !corsHostLabelRe.MatchString(label) {
				return "", fmt.Errorf("invalid --cors-origin %q: invalid hostname", raw)
			}
		}
	}
	switch u.Scheme {
	case "https":
	case "http":
		if host != "127.0.0.1" && host != "::1" && !strings.EqualFold(host, "localhost") {
			return "", fmt.Errorf("invalid --cors-origin %q: plain http is allowed only for literal loopback hosts (127.0.0.1, [::1], localhost)", raw)
		}
	default:
		return "", fmt.Errorf("invalid --cors-origin %q: scheme must be https or loopback http", raw)
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

func computeNextRefreshDelay(refreshInterval time.Duration, explicitRefresh bool, exp time.Time) time.Duration {
	return computeNextRefreshDelayAt(refreshInterval, explicitRefresh, exp, time.Now())
}

func computeNextRefreshDelayAt(refreshInterval time.Duration, explicitRefresh bool, exp, now time.Time) time.Duration {
	delay := refreshInterval
	if !exp.IsZero() {
		half := exp.Sub(now) / 2
		if half < 1*time.Second {
			half = 1 * time.Second
		}
		if !explicitRefresh {
			if half > 4*time.Minute {
				half = 4 * time.Minute
			}
			if half < delay || refreshInterval == 4*time.Minute {
				delay = half
			}
		} else if half < delay {
			delay = half
		}
	}
	if delay < 1*time.Second {
		delay = 1 * time.Second
	}
	return delay
}

func validateProxyTargetURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(raw, "\r\n\\") || strings.Contains(u.Host, "%") {
		return nil, fmt.Errorf("invalid target URL %q", raw)
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("invalid target URL %q", raw)
	}
	ip, ipErr := netip.ParseAddr(host)
	isLoopback := host == "localhost" || (ipErr == nil && ip.Unmap().IsLoopback())
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback {
			return nil, fmt.Errorf("refusing non-loopback plaintext HTTP target URL %q: HTTPS is required", raw)
		}
	default:
		return nil, fmt.Errorf("unsupported target URL scheme %q: must be https or loopback http", u.Scheme)
	}
	return u, nil
}

func validateProxyRequestPath(r *http.Request, ap string) (int, string) {
	escaped := r.URL.EscapedPath()
	rawTarget := r.RequestURI
	if idx := strings.IndexByte(rawTarget, '?'); idx >= 0 {
		rawTarget = rawTarget[:idx]
	}
	if strings.HasPrefix(rawTarget, "/") && !strings.HasPrefix(rawTarget, "//") {
		if escaped == "" {
			escaped = rawTarget
		}
	} else if rawTarget != "" && !strings.HasPrefix(rawTarget, "http://") && !strings.HasPrefix(rawTarget, "https://") {
		return http.StatusNotFound, "Not Found"
	}
	if strings.Contains(rawTarget, "\\") || strings.Contains(escaped, "\\") || strings.Contains(r.URL.Path, "\\") {
		return http.StatusNotFound, "Not Found"
	}
	if strings.Contains(escaped, "//") || strings.Contains(r.URL.Path, "//") {
		return http.StatusNotFound, "Not Found"
	}
	// Reject dot segments on raw/escaped path and on a single URL-unescape pass
	// (while preserving %2F inside single segments like Bedrock ARN IDs).
	for _, seg := range strings.Split(escaped, "/") {
		unescapedSeg, err := url.PathUnescape(seg)
		if err != nil {
			return http.StatusBadRequest, "Bad Request"
		}
		if strings.Contains(unescapedSeg, "\\") {
			return http.StatusNotFound, "Not Found"
		}
		if seg == "." || seg == ".." || unescapedSeg == "." || unescapedSeg == ".." {
			return http.StatusNotFound, "Not Found"
		}
	}
	unescapedPath, err := url.PathUnescape(escaped)
	if err != nil {
		return http.StatusBadRequest, "Bad Request"
	}
	if strings.Contains(unescapedPath, "\\") || strings.Contains(unescapedPath, "//") {
		return http.StatusNotFound, "Not Found"
	}
	for _, seg := range strings.Split(unescapedPath, "/") {
		if seg == "." || seg == ".." {
			return http.StatusNotFound, "Not Found"
		}
	}
	allowed := unescapedPath == "/ap/"+ap || strings.HasPrefix(unescapedPath, "/ap/"+ap+"/") || strings.HasPrefix(unescapedPath, "/otlp/v1/")
	if !allowed {
		return http.StatusNotFound, "Not Found"
	}
	// Also ensure the literal escaped path did not smuggle traversal outside the prefix.
	escapedAllowed := escaped == "/ap/"+ap || strings.HasPrefix(escaped, "/ap/"+ap+"/") || strings.HasPrefix(escaped, "/otlp/v1/")
	if !escapedAllowed {
		return http.StatusNotFound, "Not Found"
	}
	return 0, ""
}

func validateLoopbackListen(listen string) (string, string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", "", usageError(fmt.Sprintf("invalid --listen %q: expected host:port", listen), "For example: "+defaultTokenProxyListen)
	}
	ip := net.ParseIP(host)
	isLoopback := ip != nil && ip.IsLoopback()
	if !isLoopback {
		if host != "localhost" {
			return "", "", usageError(fmt.Sprintf("refusing non-loopback listen address %q: token-proxy must be loopback-only", listen), "Use 127.0.0.1 or localhost")
		}
		addrs, err := net.LookupIP("localhost")
		if err != nil || len(addrs) == 0 {
			return "", "", usageError(fmt.Sprintf("cannot resolve localhost for listen address %q", listen))
		}
		for _, addr := range addrs {
			if !addr.IsLoopback() {
				return "", "", usageError(fmt.Sprintf("localhost resolves to non-loopback IP %s; refusing non-loopback listener", addr))
			}
		}
	}
	return host, port, nil
}

func loadProxyRootCAs(caFile string) (*x509.CertPool, error) {
	trimmed := strings.TrimSpace(caFile)
	if trimmed == "" {
		return nil, nil
	}
	pemBytes, err := os.ReadFile(trimmed)
	if err != nil {
		return nil, usageError(fmt.Sprintf("cannot read --ca-file %q: %v", caFile, err))
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemBytes) {
		return nil, usageError(fmt.Sprintf("--ca-file %q contains no PEM certificates", caFile))
	}
	return pool, nil
}

func newProxyAuthHTTPClient(timeout time.Duration, rootCAs *x509.CertPool) *http.Client {
	client := aiplex.NewNoRedirectHTTPClient(timeout)
	if rootCAs != nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    rootCAs,
		}
		client.Transport = tr
	}
	return client
}

func discoverOIDCRefreshProvider(ctx context.Context, client *http.Client, baseURL string) (*identityplex.LoginProviderMethod, bool) {
	u := strings.TrimRight(baseURL, "/") + "/.well-known/aiplex-auth"
	if _, err := validateLoginEndpointURL(u, "discovery"); err != nil {
		return nil, false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, false
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()
	if aiplex.RefusedRedirect(req.URL, resp) != nil || resp.StatusCode != http.StatusOK {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthRefreshBytes+1))
	if err != nil || len(raw) > maxOAuthRefreshBytes {
		return nil, false
	}
	var disc identityplex.LoginDiscovery
	if err := json.Unmarshal(raw, &disc); err != nil {
		return nil, false
	}
	selected, err := selectInteractiveLoginProvider(disc, "")
	if err != nil || selected == nil {
		return nil, false
	}
	return selected, true
}

func exchangeRefreshToken(ctx context.Context, client *http.Client, tokenEndpoint, clientID, refreshTok, tokenUse string, now time.Time) (accessTok, keptRefresh string, expiresIn int, err error) {
	if _, err := validateLoginEndpointURL(tokenEndpoint, "token_endpoint"); err != nil {
		return "", "", 0, err
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
		"client_id":     {clientID},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", 0, fmt.Errorf("construct token refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return "", "", 0, fmt.Errorf("token refresh request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if rerr := aiplex.RefusedRedirect(req.URL, resp); rerr != nil {
		return "", "", 0, rerr
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxOAuthRefreshBytes+1))
	if err != nil || len(body) > maxOAuthRefreshBytes {
		return "", "", 0, errors.New("token refresh response unreadable or exceeded size limit")
	}

	var tr struct {
		AccessToken  string `json:"access_token"`
		IDToken      string `json:"id_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int    `json:"expires_in"`
		Error        string `json:"error"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&tr); err != nil || dec.Decode(new(any)) != io.EOF {
		if resp.StatusCode != http.StatusOK {
			return "", "", 0, fmt.Errorf("token refresh endpoint returned HTTP %d", resp.StatusCode)
		}
		return "", "", 0, errors.New("malformed token refresh response")
	}
	if resp.StatusCode != http.StatusOK || tr.Error != "" {
		if tr.Error != "" {
			return "", "", 0, fmt.Errorf("token refresh rejected: %s", sanitizeOAuthErrorParam(tr.Error))
		}
		return "", "", 0, fmt.Errorf("token refresh endpoint returned HTTP %d", resp.StatusCode)
	}
	if tr.TokenType != "" && !strings.EqualFold(tr.TokenType, "Bearer") {
		return "", "", 0, errors.New("token refresh endpoint did not return a Bearer token")
	}
	if tr.ExpiresIn < 0 || tr.ExpiresIn > 365*24*3600 {
		return "", "", 0, errors.New("token refresh response contained invalid expires_in")
	}

	chosen := tr.AccessToken
	if tokenUse == "id_token" {
		chosen = tr.IDToken
	}
	if strings.TrimSpace(chosen) == "" || strings.ContainsAny(chosen, "\x00\r\n") {
		return "", "", 0, errors.New("token refresh response missing required token")
	}
	if exp, ok := jwtExpiry(chosen); ok && !exp.After(now) {
		return "", "", 0, errors.New("token refresh endpoint returned an already-expired JWT")
	}

	keptRefresh = tr.RefreshToken
	if keptRefresh == "" {
		keptRefresh = refreshTok
	}
	return chosen, keptRefresh, tr.ExpiresIn, nil
}

func storedEntryExpiry(entry *cliconfig.TokenEntry) time.Time {
	var exp time.Time
	if entry.ExpiresAt != "" {
		if parsed, err := time.Parse(time.RFC3339, entry.ExpiresAt); err == nil {
			exp = parsed
		}
	}
	if jwtExp, ok := jwtExpiry(entry.AccessToken); ok {
		if exp.IsZero() || jwtExp.Before(exp) {
			exp = jwtExp
		}
	}
	return exp
}

type storedTokenFetcher struct {
	targetBaseURL    string
	httpClient       *http.Client
	now              func() time.Time
	mu               sync.Mutex
	cachedProvider   *identityplex.LoginProviderMethod
	discoveryChecked bool
	lastToken        string
}

func (f *storedTokenFetcher) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

func (f *storedTokenFetcher) resolveOIDCProvider(ctx context.Context, ctxURL string) *identityplex.LoginProviderMethod {
	f.mu.Lock()
	checked := f.discoveryChecked
	cached := f.cachedProvider
	f.mu.Unlock()
	if checked {
		return cached
	}
	prov, ok := discoverOIDCRefreshProvider(ctx, f.httpClient, ctxURL)
	f.mu.Lock()
	f.discoveryChecked = true
	if ok {
		f.cachedProvider = prov
	}
	f.mu.Unlock()
	return prov
}

func (f *storedTokenFetcher) refreshOAuth(ctx context.Context, ctxName, ctxURL, refreshTok string) (string, time.Time, error) {
	now := f.clock()
	tokenEndpoint := strings.TrimRight(ctxURL, "/") + "/oauth2/token"
	clientID := "aiplex-cli"
	tokenUse := ""
	if prov := f.resolveOIDCProvider(ctx, ctxURL); prov != nil {
		tokenEndpoint = prov.TokenEndpoint
		clientID = prov.ClientID
		tokenUse = prov.TokenUse
	}
	chosen, keptRefresh, expiresIn, err := exchangeRefreshToken(ctx, f.httpClient, tokenEndpoint, clientID, refreshTok, tokenUse, now)
	if err != nil {
		return "", time.Time{}, err
	}
	// Persist silently (no stdout output) with encrypted 0600 credentials file.
	_, _ = saveToken(ctxName, chosen, keptRefresh, expiresIn)
	f.mu.Lock()
	f.lastToken = chosen
	f.mu.Unlock()
	return chosen, tokenExpiry(chosen, expiresIn, now), nil
}

func (f *storedTokenFetcher) fetch(ctx context.Context, forceRefresh bool) (string, time.Time, error) {
	now := f.clock()
	if envTok := explicitTokenFromFlagsOrEnv(); envTok != "" {
		exp, _ := jwtExpiry(envTok)
		if !exp.IsZero() && !now.Before(exp) {
			return "", time.Time{}, errors.New("access token expired")
		}
		return envTok, exp, nil
	}
	cfg, err := cliconfig.Load()
	if err != nil || cfg == nil || cfg.CurrentContext == "" {
		return "", time.Time{}, errors.New("no access token available")
	}
	ctxName := cfg.CurrentContext
	cliCtx, _ := cfg.Current()
	if !matchesContextURL(cliCtx, f.targetBaseURL) {
		return "", time.Time{}, errors.New("token proxy URL differs from the current context; check with aiplex config check")
	}
	creds, err := cliconfig.LoadCredentials()
	if err != nil {
		return "", time.Time{}, errors.New("cannot load stored credentials")
	}
	entry := creds.GetToken(ctxName)
	if entry == nil || entry.AccessToken == "" {
		return "", time.Time{}, errors.New("no access token available")
	}
	exp := storedEntryExpiry(entry)
	expired := !exp.IsZero() && !now.Before(exp)
	withinSkew := !exp.IsZero() && now.After(exp.Add(-storedTokenRefreshSkew))

	f.mu.Lock()
	prev := f.lastToken
	f.mu.Unlock()

	if !expired && !withinSkew && (!forceRefresh || (prev != "" && entry.AccessToken != prev)) {
		f.mu.Lock()
		f.lastToken = entry.AccessToken
		f.mu.Unlock()
		return entry.AccessToken, exp, nil
	}
	if entry.RefreshToken != "" {
		tok, newExp, rerr := f.refreshOAuth(ctx, ctxName, cliCtx.URL, entry.RefreshToken)
		if rerr == nil {
			return tok, newExp, nil
		}
		if !expired && !forceRefresh {
			f.mu.Lock()
			f.lastToken = entry.AccessToken
			f.mu.Unlock()
			return entry.AccessToken, exp, nil
		}
		return "", time.Time{}, rerr
	}
	if expired {
		return "", time.Time{}, errors.New("access token expired")
	}
	f.mu.Lock()
	f.lastToken = entry.AccessToken
	f.mu.Unlock()
	return entry.AccessToken, exp, nil
}

func explicitTokenFromFlagsOrEnv() string {
	if token != "" {
		return token
	}
	return os.Getenv("AIPLEX_TOKEN")
}

func commandTokenFetcher(tokenCommand string, tokenTimeout time.Duration) func(context.Context, bool) (string, time.Time, error) {
	return func(ctx context.Context, _ bool) (string, time.Time, error) {
		cCtx, cancel := context.WithTimeout(ctx, tokenTimeout)
		defer cancel()
		out, err := exec.CommandContext(cCtx, "sh", "-c", tokenCommand).Output()
		if err != nil {
			return "", time.Time{}, fmt.Errorf("token-command failed: %w", err)
		}
		tok := strings.TrimRight(string(out), "\r\n")
		if tok == "" {
			return "", time.Time{}, errors.New("token-command returned empty token")
		}
		exp, _ := jwtExpiry(tok)
		if !exp.IsZero() && !time.Now().Before(exp) {
			return "", time.Time{}, errors.New("token-command returned expired token")
		}
		return tok, exp, nil
	}
}

// proxyTokenCache holds the active bearer token and coordinates on-demand and
// background refreshes through a singleflight group so concurrent requests
// never stampede the token endpoint and failed refreshes fail closed.
type proxyTokenCache struct {
	mu              sync.Mutex
	token           string
	expiresAt       time.Time
	refreshAt       time.Time
	refreshes       singleflight.Group // one fetch at a time; callers share its result
	lastErr         error
	fetch           func(ctx context.Context, forceRefresh bool) (string, time.Time, error)
	refreshInterval time.Duration
	explicitRefresh bool
	tokenTimeout    time.Duration
	baseCtx         context.Context
	now             func() time.Time
}

func newProxyTokenCache(baseCtx context.Context, fetch func(context.Context, bool) (string, time.Time, error), refreshInterval time.Duration, explicitRefresh bool, tokenTimeout time.Duration) *proxyTokenCache {
	return &proxyTokenCache{
		fetch:           fetch,
		refreshInterval: refreshInterval,
		explicitRefresh: explicitRefresh,
		tokenTimeout:    tokenTimeout,
		baseCtx:         baseCtx,
		now:             time.Now,
	}
}

func (c *proxyTokenCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *proxyTokenCache) init(ctx context.Context) (time.Time, error) {
	rCtx, cancel := context.WithTimeout(ctx, c.tokenTimeout)
	defer cancel()
	tok, exp, err := c.fetch(rCtx, false)
	if err != nil || tok == "" {
		if err == nil {
			err = errors.New("empty access token")
		}
		return time.Time{}, err
	}
	now := c.clock()
	c.mu.Lock()
	c.token = tok
	c.expiresAt = exp
	if !exp.IsZero() {
		c.refreshAt = now.Add(computeNextRefreshDelayAt(c.refreshInterval, c.explicitRefresh, exp, now))
	}
	c.lastErr = nil
	c.mu.Unlock()
	return exp, nil
}

func (c *proxyTokenCache) getToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	now := c.clock()
	expiredOrEmpty := c.token == "" || (!c.expiresAt.IsZero() && !now.Before(c.expiresAt))
	expiringSoon := !c.refreshAt.IsZero() && !now.Before(c.refreshAt)
	if !expiredOrEmpty && !expiringSoon {
		tok := c.token
		c.mu.Unlock()
		return tok, nil
	}
	return c.refreshLocked(ctx)
}

func (c *proxyTokenCache) refresh(ctx context.Context) (string, time.Time, error) {
	c.mu.Lock()
	tok, err := c.refreshLocked(ctx)
	c.mu.Lock()
	exp := c.expiresAt
	c.mu.Unlock()
	return tok, exp, err
}

// refreshLocked must be called with c.mu held and always releases c.mu.
// Concurrent callers share one fetch and its result; a caller whose context
// ends stops waiting, and the fetch, bounded by tokenTimeout, still completes
// for the others.
func (c *proxyTokenCache) refreshLocked(ctx context.Context) (string, error) {
	old := c.token
	c.mu.Unlock()
	ch := c.refreshes.DoChan("token", func() (any, error) {
		// Another fetch can have ended since the caller looked.
		c.mu.Lock()
		current := c.token
		c.mu.Unlock()
		if current != "" && current != old {
			return current, nil
		}
		return c.fetchAndStore()
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		return res.Val.(string), nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// fetchAndStore fetches a token and records the outcome. It runs once per
// singleflight call.
func (c *proxyTokenCache) fetchAndStore() (string, error) {
	parentCtx := c.baseCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	rCtx, cancel := context.WithTimeout(parentCtx, c.tokenTimeout)
	tok, exp, err := c.fetch(rCtx, true)
	cancel()

	c.mu.Lock()
	now := c.clock()
	var resultTok string
	var resultErr error
	if err == nil && tok != "" {
		c.token = tok
		c.expiresAt = exp
		if !exp.IsZero() {
			c.refreshAt = now.Add(computeNextRefreshDelayAt(c.refreshInterval, c.explicitRefresh, exp, now))
		} else {
			c.refreshAt = time.Time{}
		}
		c.lastErr = nil
		resultTok = tok
	} else {
		if err == nil {
			err = errors.New("empty access token")
		}
		c.lastErr = err
		if c.token != "" && !c.expiresAt.IsZero() && now.Before(c.expiresAt) {
			retry := 5 * time.Second
			if rem := c.expiresAt.Sub(now); rem < retry {
				retry = rem
			}
			c.refreshAt = now.Add(retry)
			resultTok = c.token
		} else {
			// Clear cached token when expired or opaque (no known expiry) so
			// failed refreshes fail closed with 503 instead of serving stale tokens.
			c.token = ""
			c.expiresAt = time.Time{}
			c.refreshAt = time.Time{}
			resultErr = err
		}
	}
	c.mu.Unlock()
	return resultTok, resultErr
}

func (c *proxyTokenCache) runBackground(ctx context.Context, initialExp time.Time) {
	delay := computeNextRefreshDelayAt(c.refreshInterval, c.explicitRefresh, initialExp, c.clock())
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			_, exp, _ := c.refresh(ctx)
			delay = computeNextRefreshDelayAt(c.refreshInterval, c.explicitRefresh, exp, c.clock())
			timer.Reset(delay)
		}
	}
}

func newTokenProxyHandler(ap string, allowedCORSOrigins map[string]bool, cache *proxyTokenCache, proxy *httputil.ReverseProxy) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originValues := r.Header.Values("Origin")
		secFetchValues := r.Header.Values("Sec-Fetch-Site")
		if len(originValues) > 1 || len(secFetchValues) > 1 {
			http.Error(w, "forbidden: ambiguous origin headers", http.StatusForbidden)
			return
		}

		hasOrigin := len(originValues) == 1
		origin := ""
		if hasOrigin {
			origin = originValues[0]
		}
		originAllowed := hasOrigin && origin != "" && allowedCORSOrigins[origin]

		secFetchSite := ""
		if len(secFetchValues) == 1 {
			secFetchSite = strings.TrimSpace(secFetchValues[0])
		}

		if hasOrigin && !originAllowed {
			http.Error(w, "forbidden: origin not allowed", http.StatusForbidden)
			return
		}
		if strings.EqualFold(secFetchSite, "cross-site") && !originAllowed {
			http.Error(w, "forbidden: cross-site request rejected", http.StatusForbidden)
			return
		}

		if status, msg := validateProxyRequestPath(r, ap); status != 0 {
			http.Error(w, msg, status)
			return
		}

		if r.Method == http.MethodOptions && hasOrigin {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Goog-Api-Key, X-Goog-Api-Client, Anthropic-Version, Anthropic-Beta, X-Request-Id, X-Client-Request-Id, X-AIPlex-Tags, Traceparent, Tracestate")
			w.Header().Set("Access-Control-Max-Age", "3600")
			w.WriteHeader(http.StatusNoContent)
			return
		}

		if originAllowed {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
		} else if len(allowedCORSOrigins) > 0 {
			w.Header().Add("Vary", "Origin")
		}

		tok, err := cache.getToken(r.Context())
		if err != nil || tok == "" {
			http.Error(w, "access token unavailable or expired", http.StatusServiceUnavailable)
			return
		}
		req := r.WithContext(context.WithValue(r.Context(), proxyTokenCtxKey{}, tok))
		proxy.ServeHTTP(w, req)
	})
}

func newTokenReverseProxy(parsedTarget *url.URL, rootCAs *x509.CertPool, defaultTags string) *httputil.ReverseProxy {
	baseTransport := http.DefaultTransport.(*http.Transport).Clone()
	baseTransport.Proxy = nil
	if rootCAs != nil {
		baseTransport.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    rootCAs,
		}
	}
	// Rewrite (not the deprecated Director) runs after hop-by-hop headers are
	// removed, so a caller's Connection header cannot strip the Authorization
	// header set here. As with the Console proxy, no X-Forwarded-* headers are
	// added or passed on.
	return &httputil.ReverseProxy{
		Transport: baseTransport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			req := pr.Out
			req.URL.Scheme = parsedTarget.Scheme
			req.URL.Host = parsedTarget.Host
			req.Host = parsedTarget.Host

			// Strip incoming placeholder keys, authorization, browser cookies, and IAP assertion headers.
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			req.Header.Del("X-Api-Key")
			req.Header.Del("X-Goog-Api-Key")
			req.Header.Del("Api-Key")
			req.Header.Del("X-Goog-Iap-Jwt-Assertion")

			// Clients such as generated SDKs cannot always supply their own
			// correlation header. Leave native client and telemetry tags alone.
			if defaultTags != "" && strings.HasPrefix(req.URL.Path, "/ap/") && req.Header.Get(aiplex.HeaderTags) == "" {
				req.Header.Set(aiplex.HeaderTags, defaultTags)
			}

			if tok, ok := req.Context().Value(proxyTokenCtxKey{}).(string); ok && tok != "" {
				req.Header.Set("Authorization", "Bearer "+tok)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			// Never allow upstream responses to inject wildcard CORS or credentialed CORS headers.
			resp.Header.Del("Access-Control-Allow-Origin")
			resp.Header.Del("Access-Control-Allow-Credentials")
			resp.Header.Del("Access-Control-Allow-Methods")
			resp.Header.Del("Access-Control-Allow-Headers")
			resp.Header.Del("Access-Control-Expose-Headers")
			resp.Header.Del("Access-Control-Max-Age")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			// Return a static message so upstream/request details (including headers) cannot leak.
			http.Error(w, "upstream request failed", http.StatusBadGateway)
		},
		FlushInterval: -1, // Immediate SSE streaming
	}
}

type tokenProxyOpts struct {
	listen            string
	tokenCommand      string
	caFile            string
	corsOrigins       []string
	defaultTags       []string
	refreshInterval   time.Duration
	tokenTimeout      time.Duration
	readHeaderTimeout time.Duration
	explicitRefresh   bool
}

func runTokenProxy(cmd *cobra.Command, ap string, opts tokenProxyOpts) error {
	if !accessPointSlugRe.MatchString(ap) {
		return usageError(fmt.Sprintf("invalid access point ID %q: must be a safe slug", ap))
	}
	tags, err := parseKeyValueTags(opts.defaultTags)
	if err != nil || len(tags) != len(opts.defaultTags) {
		return usageError("--default-tag requires unique key=value pairs")
	}
	defaultTags, err := aiplex.FormatTags(tags)
	if err != nil {
		return usageError("--default-tag: " + err.Error())
	}
	allowedCORSOrigins := make(map[string]bool, len(opts.corsOrigins))
	for _, rawOrigin := range opts.corsOrigins {
		normOrigin, oerr := validateCORSOrigin(rawOrigin)
		if oerr != nil {
			return usageError(oerr.Error())
		}
		allowedCORSOrigins[normOrigin] = true
	}

	host, port, err := validateLoopbackListen(opts.listen)
	if err != nil {
		return err
	}
	if opts.tokenTimeout <= 0 {
		return usageError("--token-timeout must be positive")
	}
	if opts.readHeaderTimeout <= 0 {
		return usageError("--read-header-timeout must be positive")
	}
	if opts.refreshInterval <= 0 {
		return usageError("--refresh-interval must be positive")
	}
	if opts.refreshInterval < 1*time.Second {
		opts.refreshInterval = 1 * time.Second
	}

	rootCAs, err := loadProxyRootCAs(opts.caFile)
	if err != nil {
		return err
	}

	// Resolve target base URL without mutating credentials before proxy cache init.
	t := resolveTargetOpts(false)
	parsedTarget, err := validateProxyTargetURL(t.URL)
	if err != nil {
		return newCLIError(exitUsage, err.Error())
	}

	var fetch func(context.Context, bool) (string, time.Time, error)
	if opts.tokenCommand != "" {
		fetch = commandTokenFetcher(opts.tokenCommand, opts.tokenTimeout)
	} else {
		fetcher := &storedTokenFetcher{
			targetBaseURL: t.URL,
			httpClient:    newProxyAuthHTTPClient(opts.tokenTimeout, rootCAs),
		}
		fetch = fetcher.fetch
	}

	cache := newProxyTokenCache(cmd.Context(), fetch, opts.refreshInterval, opts.explicitRefresh, opts.tokenTimeout)
	initialExp, err := cache.init(cmd.Context())
	if err != nil {
		return newCLIError(exitAuth, fmt.Sprintf("failed to fetch initial access token: %v", err), "Sign in with: aiplex login")
	}
	go cache.runBackground(cmd.Context(), initialExp)

	listener, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return fmt.Errorf("failed to listen on %s: %w", opts.listen, err)
	}
	defer func() { _ = listener.Close() }()

	proxy := newTokenReverseProxy(parsedTarget, rootCAs, defaultTags)
	server := &http.Server{
		Handler:           newTokenProxyHandler(ap, allowedCORSOrigins, cache, proxy),
		ReadHeaderTimeout: opts.readHeaderTimeout,
	}

	serverErrors := make(chan error, 1)
	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			serverErrors <- err
		}
	}()

	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Listening on http://%s/ap/%s\n", listener.Addr().String(), ap)

	select {
	case <-cmd.Context().Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	case err := <-serverErrors:
		return fmt.Errorf("token proxy error: %w", err)
	}
	return nil
}

func authTokenProxyCmd() *cobra.Command {
	var opts tokenProxyOpts

	cmd := &cobra.Command{
		Use:   "token-proxy <access-point>",
		Short: "Run a zero-MITM loopback-only WIF token-refresh reverse proxy",
		Long: `Runs a local loopback-only reverse proxy that injects a fresh AIPlex access token
into requests forwarded to an access point, refreshing stored OAuth/OIDC tokens
automatically on demand and in the background.
Designed for harnesses (like Antigravity and Gemini CLI) that lack native credential-helper commands.`,
		Example: "  aiplex auth token-proxy local --listen " + defaultTokenProxyListen,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.explicitRefresh = cmd.Flags().Changed("refresh-interval")
			return runTokenProxy(cmd, args[0], opts)
		},
	}

	cmd.Flags().StringVar(&opts.listen, "listen", defaultTokenProxyListen, "Loopback listen address (host:port)")
	cmd.Flags().StringVar(&opts.tokenCommand, "token-command", "", "Command to fetch token")
	cmd.Flags().DurationVar(&opts.refreshInterval, "refresh-interval", 4*time.Minute, "Token refresh interval")
	cmd.Flags().DurationVar(&opts.tokenTimeout, "token-timeout", 10*time.Second, "Timeout for each token fetch")
	cmd.Flags().StringVar(&opts.caFile, "ca-file", "", "Custom PEM root CA bundle for TLS connections to the target AIPlex URL")
	cmd.Flags().DurationVar(&opts.readHeaderTimeout, "read-header-timeout", 10*time.Second, "ReadHeaderTimeout on the loopback HTTP listener")
	cmd.Flags().StringArrayVar(&opts.defaultTags, "default-tag", nil, "Correlation key=value for access-point requests without X-AIPlex-Tags (repeatable)")
	cmd.Flags().StringArrayVar(&opts.corsOrigins, "cors-origin", nil, "Allowed exact browser Origin (repeatable, https or literal loopback http)")

	return cmd
}
