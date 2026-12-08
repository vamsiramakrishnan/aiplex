package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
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
)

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
	delay := refreshInterval
	if !exp.IsZero() {
		half := time.Until(exp) / 2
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

func authTokenProxyCmd() *cobra.Command {
	var listen string
	var tokenCommand string
	var caFile string
	var corsOrigins []string
	var refreshInterval time.Duration
	var tokenTimeout time.Duration
	var readHeaderTimeout time.Duration

	cmd := &cobra.Command{
		Use:   "token-proxy <access-point>",
		Short: "Run a zero-MITM loopback-only WIF token-refresh reverse proxy",
		Long: `Runs a local loopback-only reverse proxy that injects a fresh AIPlex access token
into requests forwarded to an access point, refreshing the token periodically.
Designed for harnesses (like Antigravity and Gemini CLI) that lack native credential-helper commands.`,
		Example: "  aiplex auth token-proxy local --listen 127.0.0.1:8787",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ap := args[0]
			if !accessPointSlugRe.MatchString(ap) {
				return usageError(fmt.Sprintf("invalid access point ID %q: must be a safe slug", ap))
			}

			allowedCORSOrigins := make(map[string]bool, len(corsOrigins))
			for _, rawOrigin := range corsOrigins {
				normOrigin, oerr := validateCORSOrigin(rawOrigin)
				if oerr != nil {
					return usageError(oerr.Error())
				}
				allowedCORSOrigins[normOrigin] = true
			}

			// Validate --listen
			host, port, err := net.SplitHostPort(listen)
			if err != nil {
				return usageError(fmt.Sprintf("invalid --listen %q: expected host:port", listen), "For example: 127.0.0.1:8787")
			}
			ip := net.ParseIP(host)
			isLoopback := ip != nil && ip.IsLoopback()
			if !isLoopback {
				if host != "localhost" {
					return usageError(fmt.Sprintf("refusing non-loopback listen address %q: token-proxy must be loopback-only", listen), "Use 127.0.0.1 or localhost")
				}
				// Check if localhost resolves strictly to loopback
				addrs, err := net.LookupIP("localhost")
				if err != nil || len(addrs) == 0 {
					return usageError(fmt.Sprintf("cannot resolve localhost for listen address %q", listen))
				}
				for _, addr := range addrs {
					if !addr.IsLoopback() {
						return usageError(fmt.Sprintf("localhost resolves to non-loopback IP %s; refusing non-loopback listener", addr))
					}
				}
			}

			if tokenTimeout <= 0 {
				return usageError("--token-timeout must be positive")
			}
			if readHeaderTimeout <= 0 {
				return usageError("--read-header-timeout must be positive")
			}
			if refreshInterval <= 0 {
				return usageError("--refresh-interval must be positive")
			}
			if refreshInterval < 1*time.Second {
				refreshInterval = 1 * time.Second
			}
			explicitRefresh := cmd.Flags().Changed("refresh-interval")

			var rootCAs *x509.CertPool
			if strings.TrimSpace(caFile) != "" {
				pemBytes, err := os.ReadFile(strings.TrimSpace(caFile))
				if err != nil {
					return usageError(fmt.Sprintf("cannot read --ca-file %q: %v", caFile, err))
				}
				rootCAs = x509.NewCertPool()
				if !rootCAs.AppendCertsFromPEM(pemBytes) {
					return usageError(fmt.Sprintf("--ca-file %q contains no PEM certificates", caFile))
				}
			}

			// Resolve target base URL
			t := resolveTarget()
			targetBaseURL := t.URL
			parsedTarget, err := validateProxyTargetURL(targetBaseURL)
			if err != nil {
				return newCLIError(exitUsage, err.Error())
			}

			// Fetch token + optional expiry
			fetchToken := func(ctx context.Context) (string, time.Time, error) {
				if tokenCommand != "" {
					cCtx, cancel := context.WithTimeout(ctx, tokenTimeout)
					defer cancel()
					out, err := exec.CommandContext(cCtx, "sh", "-c", tokenCommand).Output()
					if err != nil {
						return "", time.Time{}, fmt.Errorf("token-command failed: %w", err)
					}
					tok := strings.TrimRight(string(out), "\r\n")
					if tok == "" {
						return "", time.Time{}, fmt.Errorf("token-command returned empty token")
					}
					exp, _ := jwtExpiry(tok)
					if !exp.IsZero() && !time.Now().Before(exp) {
						return "", time.Time{}, fmt.Errorf("token-command returned expired token")
					}
					return tok, exp, nil
				}
				// Default: resolve target token
				rt := resolveTargetOpts(true)
				if rt.Token == "" {
					return "", time.Time{}, fmt.Errorf("no access token available")
				}
				exp := rt.ExpiresAt
				if exp.IsZero() {
					exp, _ = jwtExpiry(rt.Token)
				}
				if !exp.IsZero() && !time.Now().Before(exp) {
					return "", time.Time{}, fmt.Errorf("access token expired")
				}
				return rt.Token, exp, nil
			}

			// Fetch one valid token BEFORE opening traffic (fail closed with exitAuth if empty/error!)
			initialCtx, initialCancel := context.WithTimeout(cmd.Context(), tokenTimeout)
			defer initialCancel()
			initialTok, initialExp, err := fetchToken(initialCtx)
			if err != nil || initialTok == "" {
				return newCLIError(exitAuth, fmt.Sprintf("failed to fetch initial access token: %v", err), "Sign in with: aiplex login")
			}

			var mu sync.RWMutex
			cachedToken := initialTok
			tokenExpiresAt := initialExp

			nextRefreshDelay := func(exp time.Time) time.Duration {
				return computeNextRefreshDelay(refreshInterval, explicitRefresh, exp)
			}

			// Background token refresher
			go func() {
				delay := nextRefreshDelay(initialExp)
				timer := time.NewTimer(delay)
				defer timer.Stop()
				for {
					select {
					case <-cmd.Context().Done():
						return
					case <-timer.C:
						rCtx, rCancel := context.WithTimeout(cmd.Context(), tokenTimeout)
						tok, exp, ferr := fetchToken(rCtx)
						rCancel()
						mu.Lock()
						if ferr == nil && tok != "" {
							cachedToken = tok
							tokenExpiresAt = exp
							delay = nextRefreshDelay(exp)
						} else {
							// If no explicit expiry is known (opaque token from token-command),
							// clear cachedToken so failed refreshes fail closed with 503 instead
							// of serving a stale/revoked token indefinitely.
							if tokenExpiresAt.IsZero() || !time.Now().Before(tokenExpiresAt) {
								cachedToken = ""
								tokenExpiresAt = time.Time{}
							}
							delay = nextRefreshDelay(tokenExpiresAt)
						}
						mu.Unlock()
						timer.Reset(delay)
					}
				}
			}()

			listener, err := net.Listen("tcp", net.JoinHostPort(host, port))
			if err != nil {
				return fmt.Errorf("failed to listen on %s: %w", listen, err)
			}
			defer listener.Close()

			addrStr := listener.Addr().String()

			baseTransport := http.DefaultTransport.(*http.Transport).Clone()
			baseTransport.Proxy = nil
			if rootCAs != nil {
				baseTransport.TLSClientConfig = &tls.Config{
					MinVersion: tls.VersionTLS12,
					RootCAs:    rootCAs,
				}
			}

			proxy := &httputil.ReverseProxy{
				Transport: baseTransport,
				Director: func(req *http.Request) {
					req.URL.Scheme = parsedTarget.Scheme
					req.URL.Host = parsedTarget.Host
					req.Host = parsedTarget.Host

					// Strip incoming placeholder keys, authorization, browser cookies, and IAP assertion headers
					req.Header.Del("Authorization")
					req.Header.Del("Cookie")
					req.Header.Del("X-Api-Key")
					req.Header.Del("X-Goog-Api-Key")
					req.Header.Del("Api-Key")
					req.Header.Del("X-Goog-Iap-Jwt-Assertion")

					mu.RLock()
					tok := cachedToken
					mu.RUnlock()
					if tok != "" {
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
				ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
					// Return a static message so upstream/request details (including headers) cannot leak.
					http.Error(w, "upstream request failed", http.StatusBadGateway)
				},
				FlushInterval: -1, // Immediate SSE streaming
			}

			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

				mu.RLock()
				tok := cachedToken
				exp := tokenExpiresAt
				mu.RUnlock()
				if tok == "" || (!exp.IsZero() && !time.Now().Before(exp)) {
					http.Error(w, "access token unavailable or expired", http.StatusServiceUnavailable)
					return
				}
				proxy.ServeHTTP(w, r)
			})

			server := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout}

			serverErrors := make(chan error, 1)
			go func() {
				if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
					serverErrors <- err
				}
			}()

			fmt.Fprintf(cmd.OutOrStdout(), "Listening on http://%s/ap/%s\n", addrStr, ap)

			select {
			case <-cmd.Context().Done():
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = server.Shutdown(shutdownCtx)
			case err := <-serverErrors:
				return fmt.Errorf("token proxy error: %w", err)
			}

			return nil
		},
	}

	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1:0", "Loopback listen address (host:port)")
	cmd.Flags().StringVar(&tokenCommand, "token-command", "", "Command to fetch token")
	cmd.Flags().DurationVar(&refreshInterval, "refresh-interval", 4*time.Minute, "Token refresh interval")
	cmd.Flags().DurationVar(&tokenTimeout, "token-timeout", 10*time.Second, "Timeout for each token fetch")
	cmd.Flags().StringVar(&caFile, "ca-file", "", "Custom PEM root CA bundle for TLS connections to the target AIPlex URL")
	cmd.Flags().DurationVar(&readHeaderTimeout, "read-header-timeout", 10*time.Second, "ReadHeaderTimeout on the loopback HTTP listener")
	cmd.Flags().StringArrayVar(&corsOrigins, "cors-origin", nil, "Allowed exact browser Origin (repeatable, https or literal loopback http)")

	return cmd
}
