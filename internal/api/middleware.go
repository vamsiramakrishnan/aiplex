package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/singleflight"
	"golang.org/x/time/rate"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type contextKey string

const (
	keyRequestID   contextKey = "request_id"
	keyUserID      contextKey = "user_id"
	keyWIFIdentity contextKey = "wif_identity"
	keyWIFAccess   contextKey = "wif_access"
	keyDevelopment contextKey = "development"
)

// processRequestToken is read once when the process starts: 8 random bytes as
// hex. Generated request ids carry it, so two processes (replicas, or one
// process before and after a restart) writing to one ledger never answer with
// the same id.
var processRequestToken = func() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("request id token: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}()

// RequestID injects a request ID from the X-Request-Id header (or generates one
// as req-<token>-<n>).
func RequestID(next http.Handler) http.Handler {
	return requestIDHandler(next, processRequestToken, &processRequestCounter)
}

// processRequestCounter is shared by every RequestID in the process.
var processRequestCounter atomic.Uint64

func requestIDMiddleware(token string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		var counter atomic.Uint64
		return requestIDHandler(next, token, &counter)
	}
}

func requestIDHandler(next http.Handler, token string, counter *atomic.Uint64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rid := r.Header.Get("X-Request-Id")
		// An id of the generated form is never taken from a caller: it would pass
		// as server-generated, which the ledger never uses as a correlation key.
		if !requestIDPattern.MatchString(rid) || usageledger.IsServerRequestID(rid) {
			// Client ids reach logs and responses: accept only short tokens.
			rid = "req-" + token + "-" + formatUint(counter.Add(1))
		}
		ctx := context.WithValue(r.Context(), keyRequestID, rid)
		w.Header().Set("X-Request-Id", rid)
		if isManagedDispatchPath(r.URL.Path) {
			// Every managed dispatch response carries AIPlex's own request_id
			// matching the ledger record, independent of any upstream X-Request-Id.
			w.Header().Set(AccessPointRequestIDHeader, rid)
			if r.URL.Path == accessPointPathPrefix && r.Method != http.MethodOptions {
				// The prefix itself serves nothing, for any method: the router's
				// own 404 is AIPlex's answer, and is marked as such.
				errorcode.Set(w.Header(), "NOT_FOUND")
			}
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// Logger adds structured request logging. It runs inside the tracing
// middleware, so every request log line carries the request's trace_id.
func Logger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rid, _ := r.Context().Value(keyRequestID).(string)
		fields := log.With().Str("request_id", rid)
		if traceID := telemetry.TraceID(r.Context()); traceID != "" {
			fields = fields.Str("trace_id", traceID)
		}
		logger := fields.Str("method", r.Method).Str("path", r.URL.Path).Logger()
		ctx := logger.WithContext(r.Context())
		logger.Info().Msg("request started")
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Recover catches panics and returns 500.
func Recover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if err := recover(); err != nil {
				zerolog.Ctx(r.Context()).Error().Interface("panic", err).Msg("recovered from panic")
				Error(w, r, http.StatusInternalServerError, "INTERNAL", "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func formatUint(n uint64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// GetRequestID extracts the request ID from context.
func GetRequestID(ctx context.Context) string {
	rid, _ := ctx.Value(keyRequestID).(string)
	return rid
}

// CORS adds Cross-Origin Resource Sharing headers for the Console SPA.
// Origins come only from configuration. A configured "*" is answered with a
// literal "*" (never a reflected origin) and credentials are never allowed
// cross-origin; an empty list allows no cross-origin reads.
func CORS(allowedOrigins ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			allow := ""
			for _, o := range allowedOrigins {
				if o == "*" {
					allow = "*"
				} else if origin != "" && o == origin {
					allow = origin
					break
				}
			}
			// Even a wildcard policy emits different headers when Origin is absent
			// or when a named Console origin has additional request headers.
			w.Header().Add("Vary", "Origin")
			if origin != "" && allow != "" {
				w.Header().Set("Access-Control-Allow-Origin", allow)
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				headers := "Authorization, Content-Type, X-Request-Id, Idempotency-Key, X-Aiplex-Funding-Account, X-Aiplex-Operation-Id, MCP-Protocol-Version"
				if allow != "*" {
					// Named Console origins can send revision-checked edits and correlate
					// managed calls. Keep the development wildcard's request policy intact.
					headers += ", If-Match, X-Client-Request-Id, X-AIPlex-Tags, Traceparent, Tracestate"
				}
				w.Header().Set("Access-Control-Allow-Headers", headers)
				w.Header().Set("Access-Control-Expose-Headers", "X-Request-Id, "+AccessPointRequestIDHeader+", "+UpstreamRequestIDHeader+", "+errorcode.Header+", X-Aiplex-Attempt-ID, Retry-After, ETag")
				w.Header().Set("Access-Control-Max-Age", "86400")
			}
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func validPortNumber(port string) bool {
	if port == "" || len(port) > 5 || port[0] == '0' {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

// IsLoopbackHostHeader reports whether rawHost is a loopback Host header
// (localhost, 127.0.0.0/8, or ::1) with an optional valid TCP port.
func IsLoopbackHostHeader(rawHost string) bool {
	if rawHost == "" || strings.ContainsAny(rawHost, " \t\r\n/@?#") {
		return false
	}
	host := rawHost
	if strings.HasPrefix(rawHost, "[") {
		end := strings.IndexByte(rawHost, ']')
		if end < 0 {
			return false
		}
		host = rawHost[1:end]
		rest := rawHost[end+1:]
		if rest != "" {
			if len(rest) < 2 || rest[0] != ':' || !validPortNumber(rest[1:]) {
				return false
			}
		}
		addr, err := netip.ParseAddr(host)
		return err == nil && addr.Is6() && !addr.Is4In6() && addr.Zone() == "" && addr.IsLoopback()
	}
	if strings.Count(rawHost, ":") == 1 {
		h, p, err := net.SplitHostPort(rawHost)
		if err != nil || !validPortNumber(p) {
			return false
		}
		host = h
	} else if strings.Contains(rawHost, ":") {
		addr, err := netip.ParseAddr(rawHost)
		return err == nil && addr.Is6() && !addr.Is4In6() && addr.Zone() == "" && addr.IsLoopback()
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Is4() && addr.IsLoopback()
}

// IsLoopbackOrigin reports whether origin is an HTTP loopback origin
// (http://localhost[:port], http://127.0.0.1[:port], or http://[::1][:port]).
func IsLoopbackOrigin(origin string) bool {
	if origin == "" || strings.ContainsAny(origin, " \t\r\n?#@") {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return false
	}
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	if strings.HasPrefix(u.Host, "[") {
		end := strings.IndexByte(u.Host, ']')
		if end < 0 {
			return false
		}
		host := u.Host[1:end]
		rest := u.Host[end+1:]
		if rest != "" && (len(rest) < 2 || rest[0] != ':' || !validPortNumber(rest[1:])) {
			return false
		}
		return host == "::1"
	}
	host := u.Host
	if strings.Contains(u.Host, ":") {
		h, p, err := net.SplitHostPort(u.Host)
		if err != nil || !validPortNumber(p) {
			return false
		}
		host = h
	}
	return strings.EqualFold(host, "localhost") || host == "127.0.0.1"
}

func devOriginAllowed(origin string, allowedOrigins []string) bool {
	if origin == "" {
		return false
	}
	if IsLoopbackOrigin(origin) {
		return true
	}
	for _, o := range allowedOrigins {
		if o != "" && o != "*" && o == origin {
			return true
		}
	}
	return false
}

// DevelopmentCORS applies development-mode CORS policy without a wildcard
// default. It allows HTTP loopback origins (http://localhost:*,
// http://127.0.0.1:*, http://[::1]:*) and explicitly configured origins,
// echoing only the allowed origin (never "*"). Preflight OPTIONS requests
// with a non-loopback Host or disallowed Origin are refused with 403.
func DevelopmentCORS(allowedOrigins ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origins := r.Header.Values("Origin")
			w.Header().Add("Vary", "Origin")
			hasSingleOrigin := len(origins) == 1 && origins[0] != ""
			hostAllowed := IsLoopbackHostHeader(r.Host)
			hasBearer := strings.HasPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ")

			if hasSingleOrigin && devOriginAllowed(origins[0], allowedOrigins) && (hostAllowed || hasBearer) {
				w.Header().Set("Access-Control-Allow-Origin", origins[0])
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				headers := "Authorization, Content-Type, X-Request-Id, Idempotency-Key, X-Aiplex-Funding-Account, X-Aiplex-Operation-Id, MCP-Protocol-Version, If-Match, X-Client-Request-Id, X-AIPlex-Tags, Traceparent, Tracestate"
				w.Header().Set("Access-Control-Allow-Headers", headers)
				w.Header().Set("Access-Control-Expose-Headers", "X-Request-Id, "+AccessPointRequestIDHeader+", "+UpstreamRequestIDHeader+", "+errorcode.Header+", X-Aiplex-Attempt-ID, Retry-After, ETag")
				w.Header().Set("Access-Control-Max-Age", "86400")
			}
			if r.Method == http.MethodOptions {
				if !hostAllowed {
					Error(w, r, http.StatusForbidden, "DEV_HOST_REFUSED",
						"this development-mode API serves unauthenticated requests only for loopback Host headers (localhost, 127.0.0.1, or ::1)")
					return
				}
				if len(origins) > 1 || (len(origins) == 1 && !devOriginAllowed(origins[0], allowedOrigins)) {
					Error(w, r, http.StatusForbidden, "DEV_ORIGIN_REFUSED",
						"this development-mode API serves unauthenticated browser requests only from loopback HTTP origins or configured CONSOLE_ORIGINS")
					return
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func addVaryOrigin(h http.Header) {
	for _, existing := range h.Values("Vary") {
		for _, part := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "Origin") {
				return
			}
		}
	}
	h.Add("Vary", "Origin")
}

func isAccessPointMCPRequest(r *http.Request) bool {
	local, ok := accessPointLocalPath(r)
	if !ok {
		return false
	}
	return local == "/mcp" || strings.HasPrefix(local, "/mcp/")
}

func (h *ConnectedHandler) accessPointBrowserCORSTenant(r *http.Request) string {
	if h.Tenant != nil {
		if tenant, err := h.Tenant(r); err == nil && tenant != "" {
			return tenant
		}
	}
	if h.TenantPolicy != nil {
		if binding, err := h.TenantPolicy.Resolve(&models.ResolvedAccess{}); err == nil && binding.ID != "" {
			return binding.ID
		}
	}
	if h.Development {
		return "development"
	}
	return ""
}

func (h *ConnectedHandler) resolveAPBrowserPolicy(r *http.Request, apID string) *AccessPointBrowserPolicy {
	if h == nil || h.Store == nil || !accessPointIDPattern.MatchString(apID) {
		return nil
	}
	tenant := h.accessPointBrowserCORSTenant(r)
	if tenant == "" {
		return nil
	}
	_, ap, err := h.loadAccessPointRecord(r.Context(), tenant, apID)
	if err != nil {
		return nil
	}
	return ap.BrowserPolicy
}

func matchAndApplyAPBrowserCORS(w http.ResponseWriter, r *http.Request, policy *AccessPointBrowserPolicy) bool {
	const (
		allowMethods  = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
		allowHeaders  = "Authorization, Content-Type, X-Goog-Api-Key, X-Goog-Api-Client, Anthropic-Version, Anthropic-Beta, X-Request-Id, X-Client-Request-Id, X-AIPlex-Tags, Traceparent, Tracestate"
		exposeHeaders = "X-Request-Id, X-Aiplex-Request-Id, X-Aiplex-Error-Code, X-Aiplex-Attempt-ID, Retry-After, ETag"
	)
	if policy == nil {
		return false
	}
	origins := r.Header.Values("Origin")
	origin := ""
	if len(origins) == 1 && origins[0] != "" {
		origin = origins[0]
	}
	if origin == "" {
		return false
	}
	for _, allowed := range policy.AllowedOrigins {
		if allowed == origin {
			maxAge := policy.MaxAgeSeconds
			if maxAge <= 0 {
				maxAge = 3600
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", allowMethods)
			w.Header().Set("Access-Control-Allow-Headers", allowHeaders)
			w.Header().Set("Access-Control-Expose-Headers", exposeHeaders)
			w.Header().Set("Access-Control-Max-Age", strconv.Itoa(maxAge))
			if policy.AllowCredentials {
				w.Header().Set("Access-Control-Allow-Credentials", "true")
			}
			return true
		}
	}
	return false
}

// AccessPointBrowserPreflight handles OPTIONS CORS preflight requests for
// /ap/{apid}/... at the router root before global CORS/DevelopmentCORS middleware
// when the target access point explicitly configures BrowserPolicy. Non-OPTIONS
// requests and access points without BrowserPolicy pass through unchanged so
// authentication, admission, and global CORS behavior stay intact.
func accessPointPreflightPathSafe(r *http.Request, rest, apID string) bool {
	if r == nil || rest == "" || apID == "" {
		return false
	}
	if strings.HasPrefix(rest, "/") || strings.Contains(rest, "//") || strings.Contains(rest, "\\") {
		return false
	}
	if strings.Contains(r.URL.RawPath, "\\") || strings.Contains(r.RequestURI, "\\") {
		return false
	}
	lowerURI := strings.ToLower(r.RequestURI)
	if strings.Contains(lowerURI, "%2e") || strings.Contains(lowerURI, "%5c") {
		return false
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	if r.URL.RawPath != "" {
		if !strings.HasPrefix(r.URL.RawPath, accessPointPathPrefix) {
			return false
		}
		rawRest := strings.TrimPrefix(r.URL.RawPath, accessPointPathPrefix)
		rawAP, _, _ := strings.Cut(rawRest, "/")
		if rawAP != apID {
			return false
		}
	}
	return true
}

func isMCPSubPath(subPath string) bool {
	return subPath == "mcp" || strings.HasPrefix(subPath, "mcp/")
}

func (h *ConnectedHandler) tryHandleMCPPreflight(w http.ResponseWriter, r *http.Request) bool {
	if h == nil {
		return false
	}
	origins := r.Header.Values("Origin")
	origin := ""
	if len(origins) == 1 && origins[0] != "" {
		origin = origins[0]
	}
	if len(h.AccessPoint.AllowedOrigins) == 0 && (origin == "" || !h.originAllowed(origin)) {
		return false
	}
	addVaryOrigin(w.Header())
	if origin != "" && h.originAllowed(origin) {
		const (
			allowMethods  = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
			allowHeaders  = "Authorization, Content-Type, X-Goog-Api-Key, X-Goog-Api-Client, Anthropic-Version, Anthropic-Beta, X-Request-Id, X-Client-Request-Id, X-AIPlex-Tags, Traceparent, Tracestate"
			exposeHeaders = "X-Request-Id, X-Aiplex-Request-Id, X-Aiplex-Error-Code, X-Aiplex-Attempt-ID, Retry-After, ETag"
		)
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Methods", allowMethods)
		w.Header().Set("Access-Control-Allow-Headers", allowHeaders)
		w.Header().Set("Access-Control-Expose-Headers", exposeHeaders)
		w.Header().Set("Access-Control-Max-Age", "3600")
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	Error(w, r, http.StatusForbidden, "ORIGIN_NOT_ALLOWED", "origin is not allowed by this access point browser policy")
	return true
}

func (h *ConnectedHandler) AccessPointBrowserPreflight() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodOptions || !strings.HasPrefix(r.URL.Path, accessPointPathPrefix) {
				next.ServeHTTP(w, r)
				return
			}
			rest := strings.TrimPrefix(r.URL.Path, accessPointPathPrefix)
			apID, subPath, _ := strings.Cut(rest, "/")
			if !accessPointPreflightPathSafe(r, rest, apID) {
				Error(w, r, http.StatusForbidden, "ORIGIN_NOT_ALLOWED", "access point browser preflight path is invalid")
				return
			}
			policy := h.resolveAPBrowserPolicy(r, apID)
			if policy == nil {
				if isMCPSubPath(subPath) && h.tryHandleMCPPreflight(w, r) {
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			addVaryOrigin(w.Header())
			if matchAndApplyAPBrowserCORS(w, r, policy) {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			Error(w, r, http.StatusForbidden, "ORIGIN_NOT_ALLOWED", "origin is not allowed by this access point browser policy")
		})
	}
}

// accessPointBrowserCORS enforces explicit per-access-point browser CORS
// rules on /ap/{apid}/... endpoints without short-circuiting authentication,
// authorization, quota, or ledger recording on non-OPTIONS requests.
func (h *ConnectedHandler) accessPointBrowserCORS() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origins := r.Header.Values("Origin")
			if len(origins) == 0 && r.Method != http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}
			addVaryOrigin(w.Header())
			policy := h.resolveAPBrowserPolicy(r, chi.URLParam(r, "apid"))
			if matchAndApplyAPBrowserCORS(w, r, policy) {
				if r.Method == http.MethodOptions {
					w.WriteHeader(http.StatusNoContent)
					return
				}
			} else if r.Method == http.MethodOptions {
				if isAccessPointMCPRequest(r) && h.tryHandleMCPPreflight(w, r) {
					return
				}
				Error(w, r, http.StatusForbidden, "ORIGIN_NOT_ALLOWED", "origin is not allowed by this access point browser policy")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// MaxBody limits request body size. Returns 413 if exceeded.
func MaxBody(maxBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// extractOwner uses only identity established by a verifier. Direct handler
// tests and explicit local development may remain anonymous.
func extractOwner(r *http.Request) string {
	if identity := GetWIFIdentity(r.Context()); identity != nil {
		return identity.PrincipalID
	}
	return "anonymous"
}

// WIFAuth extracts the caller's WIF identity from the request token,
// resolves group→role mappings, and syncs Dimension B scopes.
// The resolved identity and access are stored in the request context.
// This middleware is non-blocking: if no WIF token is present, the request
// proceeds without WIF identity (for unauthenticated/dev endpoints).
func WIFAuth(wif *auth.WIFValidator) func(http.Handler) http.Handler { return WIFAuthMode(wif, false) }

// WIFAuthMode attaches the verified identity to the request. A request whose
// credential is missing or does not verify is passed on with no identity:
// routes that require one answer 401. In development mode a request that
// presents NO credential is served as the local developer, but one that
// presents a credential which fails verification (a mistyped, expired or
// foreign token) is refused with 401, so the caller is never silently given
// admin data under a token that does not work. Credentials for internal
// callbacks (/internal/, /auth/token-hook) use their independent route guard
// and are not verified here. Required-IAP mode instead rejects an absent or
// invalid edge assertion immediately, except for independent routes and probes.
func WIFAuthMode(wif *auth.WIFValidator, development bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var (
				identity *models.WIFIdentity
				tokenCtx context.Context
				err      error
			)
			if len(r.Header.Values("Authorization")) > 1 || len(r.Header.Values("X-Goog-Iap-Jwt-Assertion")) > 1 {
				err = errors.New("multiple credential headers")
			} else {
				identity, tokenCtx, err = wif.ExtractIdentityWithContext(r)
			}
			if err != nil {
				ctx := context.WithValue(r.Context(), keyDevelopment, development)
				if wif.RequiresIAPAssertion() && !iapIndependentRoute(r) {
					Error(w, r, http.StatusUnauthorized, "IAP_ASSERTION_REQUIRED", "a verified IAP edge assertion for this backend is required")
					return
				}
				if development && credentialPresented(r) && anonymousDeveloperPath(r.URL.Path) && !independentCredentialPath(r.URL.Path) {
					Error(w, r, http.StatusUnauthorized, "INVALID_CREDENTIAL",
						"the credential you sent was not accepted. Send a valid token, or send none to use the anonymous local developer. With aiplex dev, run: eval \"$(aiplex dev env)\"")
					return
				}
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			ctx := context.WithValue(tokenCtx, keyDevelopment, development)
			access, err := wif.SyncUserScopes(ctx, identity)
			if err != nil {
				Error(w, r, http.StatusServiceUnavailable, "IDENTITY_UNAVAILABLE", "identity policy unavailable")
				return
			}
			ctx = context.WithValue(ctx, keyWIFIdentity, identity)
			ctx = context.WithValue(ctx, keyWIFAccess, access)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// Health probes and independently authenticated internal callbacks must remain
// usable without passing through the public IAP edge. No execution or public
// discovery route is exempt; the internal routes keep their own secret guards.
func iapIndependentRoute(r *http.Request) bool {
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && (r.URL.Path == "/healthz" || r.URL.Path == "/readyz") {
		return true
	}
	return independentCredentialPath(r.URL.Path)
}

// credentialPresented reports whether the request carries any credential the
// identity extractor reads.
func credentialPresented(r *http.Request) bool {
	if len(r.Header.Values("Authorization")) > 1 || len(r.Header.Values("X-Goog-Iap-Jwt-Assertion")) > 1 {
		return true
	}
	for _, header := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Api-Key", "X-Goog-Iap-Jwt-Assertion"} {
		for _, v := range r.Header.Values(header) {
			if strings.TrimSpace(v) != "" {
				return true
			}
		}
	}
	return false
}

// independentCredentialPath lists routes whose Authorization header is a
// shared secret checked by the route's own guard, not an identity token.
func independentCredentialPath(path string) bool {
	if path == EnvoyAuthorizationPath || strings.HasPrefix(path, EnvoyAuthorizationPath+"/") {
		return false // ext_authz validates the caller identity, including required IAP
	}
	return strings.HasPrefix(path, "/internal/") || path == "/auth/token-hook" || path == "/metrics"
}

// MetricsTokenEnv names the shared secret a metrics scraper sends as a bearer
// token to GET /metrics.
const MetricsTokenEnv = "AIPLEX_METRICS_TOKEN"

// MetricsAuth guards GET /metrics with the AIPLEX_METRICS_TOKEN bearer
// secret, like the other shared-secret internal routes: unset, the route
// answers 503 (fail closed). Development mode without a token serves it to
// the local developer, as it serves everything else on its loopback-only
// listener.
func MetricsAuth(development bool) func(http.Handler) http.Handler {
	guard := BearerToken(MetricsTokenEnv)
	return func(next http.Handler) http.Handler {
		guarded := guard(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if development && os.Getenv(MetricsTokenEnv) == "" {
				next.ServeHTTP(w, r)
				return
			}
			guarded.ServeHTTP(w, r)
		})
	}
}

// anonymousDeveloperPath lists the routes development mode serves to a caller
// with no credential (the control API and its live stream). Everything else,
// including the /ap/ model and tool wires, never treated a missing credential
// as the developer: those answer their own wire-shaped 401, which a bad
// credential keeps getting.
func anonymousDeveloperPath(path string) bool {
	return strings.HasPrefix(path, "/api/") || path == "/events/stream"
}

// RequireIdentity protects user-facing endpoints independently of gateway
// deployment. Explicit local development is constrained to loopback at startup.
func RequireIdentity(development bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if GetWIFIdentity(r.Context()) == nil && !development {
				Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified identity required")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ControlPlaneAccess protects resource/permission mutation APIs. Individual
// modules may impose additional action-scoped authorization.
func ControlPlaneAccess(development bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if development {
				next.ServeHTTP(w, r)
				return
			}
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			roles := []models.IAMRole{models.RoleAdmin, models.RoleDeployer}
			if strings.HasPrefix(r.URL.Path, "/api/v1/iam/") || strings.HasPrefix(r.URL.Path, "/api/v1/llm/usage") || strings.HasPrefix(r.URL.Path, "/api/v1/usage/") || strings.HasPrefix(r.URL.Path, "/api/v1/dashboard/") {
				roles = []models.IAMRole{models.RoleAdmin}
			}
			RequireRole(roles...)(next).ServeHTTP(w, r)
		})
	}
}

// GetWIFIdentity extracts the WIF identity from context (set by WIFAuth middleware).
func GetWIFIdentity(ctx context.Context) *models.WIFIdentity {
	identity, _ := ctx.Value(keyWIFIdentity).(*models.WIFIdentity)
	return identity
}

// GetWIFAccess extracts the resolved WIF access from context (set by WIFAuth middleware).
func GetWIFAccess(ctx context.Context) *models.ResolvedAccess {
	access, _ := ctx.Value(keyWIFAccess).(*models.ResolvedAccess)
	return access
}

// RequireRole returns middleware that rejects requests from callers
// who don't have at least one of the specified AIPlex roles.
func RequireRole(roles ...models.IAMRole) func(http.Handler) http.Handler {
	roleSet := make(map[models.IAMRole]bool, len(roles))
	for _, r := range roles {
		roleSet[r] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			access := GetWIFAccess(r.Context())
			if access == nil {
				if dev, _ := r.Context().Value(keyDevelopment).(bool); dev {
					next.ServeHTTP(w, r)
					return
				}
				Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED", "verified role context required")
				return
			}
			if identity := GetWIFIdentity(r.Context()); identity == nil || identity.ActorID != "" || access.Identity.ActorID != "" {
				Error(w, r, http.StatusForbidden, "FORBIDDEN",
					"insufficient role; required one of: "+formatRoles(roles))
				return
			}
			for _, role := range access.Roles {
				if roleSet[role] {
					next.ServeHTTP(w, r)
					return
				}
			}
			Error(w, r, http.StatusForbidden, "FORBIDDEN",
				"insufficient role; required one of: "+formatRoles(roles))
		})
	}
}

func formatRoles(roles []models.IAMRole) string {
	parts := make([]string, len(roles))
	for i, r := range roles {
		parts[i] = string(r)
	}
	return strings.Join(parts, ", ")
}

// RateLimitStore backs multi-replica caller rate limiting when
// AIPLEX_RATE_LIMIT_BACKEND=store is enabled.
type RateLimitStore interface {
	Allow(ctx context.Context, bucketKey string, requestsPerMinute int, now time.Time) (bool, error)
}

// RateLimitConfig configures class-aware caller rate limiting.
type RateLimitConfig struct {
	// GatewayRPM limits /ap/*, /api/v1/egress/*, and /otlp/* requests per
	// principal (or peer IP for anonymous calls).
	GatewayRPM int
	// AdminRPM limits /api/v1/* control-plane and /auth/* routes separately
	// from gateway inference traffic. When <= 0, falls back to GatewayRPM.
	AdminRPM int
	// ExemptProbes exempts /healthz, /readyz, /metrics, and /internal/* routes
	// (which have dedicated IP limits).
	ExemptProbes bool
	// Store optionally enforces rate limits across replicas using a shared store.
	Store RateLimitStore
}

func rateLimitRouteClass(path string) (class string, exempt bool) {
	switch path {
	case "/healthz", "/readyz", "/metrics":
		return "", true
	}
	if strings.HasPrefix(path, "/internal/") || path == EnvoyAuthorizationPath {
		return "", true
	}
	if strings.HasPrefix(path, "/ap/") || strings.HasPrefix(path, "/api/v1/egress/") || strings.HasPrefix(path, "/otlp/") {
		return "gateway", false
	}
	return "admin", false
}

// RateLimit implements an in-process per-caller token-bucket rate limiter
// using a single limit across all routes.
func RateLimit(requestsPerMinute int) func(http.Handler) http.Handler {
	return RateLimitWithConfig(RateLimitConfig{
		GatewayRPM: requestsPerMinute,
		AdminRPM:   requestsPerMinute,
	})
}

// RateLimitWithConfig implements per-caller rate limiting with separate
// gateway and admin/control classes, optional probe exemption, optional shared
// multi-replica storage, and protocol-native 429 errors on /ap/* model paths.
func RateLimitWithConfig(cfg RateLimitConfig) func(http.Handler) http.Handler {
	if cfg.GatewayRPM <= 0 && cfg.AdminRPM <= 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	type bucket struct {
		tokens    int
		lastReset time.Time
	}
	var mu sync.Mutex
	buckets := make(map[string]*bucket)

	allowLocal := func(key string, limit int, now time.Time) bool {
		mu.Lock()
		defer mu.Unlock()
		if len(buckets) > 100000 {
			for k, old := range buckets {
				if now.Sub(old.lastReset) > time.Minute {
					delete(buckets, k)
				}
			}
		}
		b, ok := buckets[key]
		if !ok || now.Sub(b.lastReset) > time.Minute {
			b = &bucket{tokens: limit, lastReset: now}
			buckets[key] = b
		}
		if b.tokens <= 0 {
			return false
		}
		b.tokens--
		return true
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			class, exempt := rateLimitRouteClass(r.URL.Path)
			if cfg.ExemptProbes && exempt {
				next.ServeHTTP(w, r)
				return
			}
			limit := cfg.GatewayRPM
			if class == "admin" && cfg.AdminRPM > 0 {
				limit = cfg.AdminRPM
			}
			if limit <= 0 {
				next.ServeHTTP(w, r)
				return
			}
			owner := extractOwner(r)
			if owner == "anonymous" {
				// The peer address without its port: a new connection must not
				// get a fresh bucket. Forwarded headers are not trusted here.
				owner = "addr:" + r.RemoteAddr
				if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
					owner = "addr:" + host
				}
			}
			bucketKey := class + "\x00" + owner
			now := time.Now()
			allowed := false
			if cfg.Store != nil {
				ok, err := cfg.Store.Allow(r.Context(), bucketKey, limit, now)
				if err != nil {
					log.Warn().Err(err).Str("rate_limit_class", class).Msg("shared rate limit store unavailable; falling back to local per-replica bucket")
					allowed = allowLocal(bucketKey, limit, now)
				} else {
					allowed = ok
				}
			} else {
				allowed = allowLocal(bucketKey, limit, now)
			}
			if !allowed {
				w.Header().Set("Retry-After", "60")
				if WriteNativeAccessPointError(w, r.URL.Path, http.StatusTooManyRequests, "RATE_LIMITED",
					"rate limit exceeded; retry after 60 seconds", map[string]string{"reason": "rate_limited"}) {
					return
				}
				Error(w, r, http.StatusTooManyRequests, "RATE_LIMITED",
					"rate limit exceeded; retry after 60 seconds")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Compress adds gzip compression to responses.
func Compress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		// Set header indicating gzip is available but let the reverse proxy handle it.
		// In production, Envoy Gateway handles compression at the edge.
		w.Header().Add("Vary", "Accept-Encoding")
		next.ServeHTTP(w, r)
	})
}

// ValidatePlane checks that the plane query param is valid if provided.
func ValidatePlane(next http.Handler) http.Handler {
	validPlanes := map[string]bool{
		"":           true, // empty = all planes
		"mcplex":     true,
		"a2aplex":    true,
		"llmplex":    true,
		"skillsplex": true,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plane := strings.ToLower(r.URL.Query().Get("plane"))
		if !validPlanes[plane] {
			Error(w, r, http.StatusBadRequest, "INVALID_PLANE",
				"plane must be one of: mcplex, a2aplex, llmplex, skillsplex")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ── AIPlex ↔ Tape integration ────────────────────────────────────

// BearerToken is a strict bearer-token middleware for internal endpoints
// (currently /internal/tape/events and /internal/projections/*). Compares
// the Authorization header against `envVar`; missing or wrong token →
// 401. Empty `envVar` value at startup means the route is disabled
// rather than open (defence in depth — a misconfigured deploy fails
// closed, not open).
//
// Distinct from WIFAuth: that handles user JWTs and is non-blocking
// (proceeds without identity for dev paths). This one is strict and
// terminates the request on mismatch.
func BearerToken(envVar string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			expected := os.Getenv(envVar)
			if expected == "" {
				log.Ctx(r.Context()).Error().Str("env", envVar).
					Msg("bearer token env var is empty — route disabled")
				Error(w, r, http.StatusServiceUnavailable, "AUTH_DISABLED",
					"this endpoint is not configured (set "+envVar+")")
				return
			}
			authValues := r.Header.Values("Authorization")
			if len(authValues) != 1 {
				Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED",
					"Bearer token required")
				return
			}
			auth := authValues[0]
			const prefix = "Bearer "
			if !strings.HasPrefix(auth, prefix) {
				Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED",
					"Bearer token required")
				return
			}
			if subtle.ConstantTimeCompare([]byte(auth[len(prefix):]), []byte(expected)) != 1 {
				Error(w, r, http.StatusUnauthorized, "UNAUTHENTICATED",
					"invalid token")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// IPRateLimit is a token-bucket rate limiter keyed by source IP. Used
// on the high-volume ingestion endpoint where one busy Tape outbox
// could otherwise flood AIPlex's projection storage. Per-IP because
// internal endpoints are mesh-only — the source IP IS the caller
// identity. Production-grade: lazy creation, periodic GC of stale
// buckets, configurable via env (default 1000 ev/sec/IP).
func IPRateLimit(eventsPerSecond float64, burst int) func(http.Handler) http.Handler {
	mw, _ := IPRateLimitWithClose(eventsPerSecond, burst)
	return mw
}

// IPRateLimitWithClose constructs a per-IP token-bucket rate limiter together
// with an idempotent close function that terminates its background bucket-GC
// goroutine cleanly.
func IPRateLimitWithClose(eventsPerSecond float64, burst int) (func(http.Handler) http.Handler, func()) {
	if eventsPerSecond <= 0 {
		eventsPerSecond = 1000
	}
	if burst <= 0 {
		burst = int(eventsPerSecond)
	}
	type entry struct {
		limiter  *rate.Limiter
		lastUsed time.Time
	}
	var mu sync.Mutex
	buckets := make(map[string]*entry)

	stop := make(chan struct{})
	done := make(chan struct{})
	var stopOnce sync.Once
	closeFn := func() {
		stopOnce.Do(func() { close(stop) })
		<-done
	}

	// GC stale buckets every 5 minutes so a long-running server doesn't
	// accumulate one entry per source IP it's ever seen.
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				mu.Lock()
				cutoff := time.Now().Add(-10 * time.Minute)
				for k, e := range buckets {
					if e.lastUsed.Before(cutoff) {
						delete(buckets, k)
					}
				}
				mu.Unlock()
			}
		}
	}()

	mw := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ip := clientIP(r)
			mu.Lock()
			e, ok := buckets[ip]
			if !ok {
				e = &entry{limiter: rate.NewLimiter(rate.Limit(eventsPerSecond), burst)}
				buckets[ip] = e
			}
			e.lastUsed = time.Now()
			limiter := e.limiter
			mu.Unlock()

			if !limiter.Allow() {
				w.Header().Set("Retry-After", "1")
				Error(w, r, http.StatusTooManyRequests, "RATE_LIMITED",
					"events/sec per source IP exceeded; retry shortly")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	return mw, closeFn
}

// trustedProxyHops is how many reverse proxies in front of this server append
// to X-Forwarded-For (TRUSTED_PROXY_HOPS). Zero, the default, ignores the
// header: it is written by the client and cannot identify it.
var trustedProxyHops atomic.Int32

// SetTrustedProxyHops sets the number of trusted proxy hops (see clientIP).
func SetTrustedProxyHops(n int) {
	if n < 0 {
		n = 0
	}
	if n > 16 {
		n = 16
	}
	trustedProxyHops.Store(int32(n))
}

// maxForwardedFor bounds the X-Forwarded-For value that is parsed.
const maxForwardedFor = 2048

// clientIP returns the request's source address: the peer address, or, with
// N trusted proxy hops, the Nth X-Forwarded-For entry counted from the right
// (each trusted proxy appends the address it received the request from, so
// entries further left were written by the client and are never used). A
// malformed, oversized or too short header falls back to the peer address.
func clientIP(r *http.Request) string {
	return clientIPWithHops(r, int(trustedProxyHops.Load()))
}

func clientIPWithHops(r *http.Request, hops int) string {
	peer := r.RemoteAddr
	if host, _, err := net.SplitHostPort(peer); err == nil {
		peer = host
	}
	if hops <= 0 {
		return peer
	}
	values := r.Header.Values("X-Forwarded-For")
	joined := strings.Join(values, ",")
	if joined == "" || len(joined) > maxForwardedFor {
		return peer
	}
	parts := strings.Split(joined, ",")
	if len(parts) < hops {
		return peer
	}
	for i := range parts {
		addr, err := netip.ParseAddr(strings.TrimSpace(parts[i]))
		if err != nil {
			return peer
		}
		parts[i] = addr.String()
	}
	return parts[len(parts)-hops]
}

// forwardingHeaders are set by proxies, never by a direct local client.
var forwardingHeaders = []string{"X-Forwarded-For", "Forwarded", "X-Real-IP"}

// RefuseProxiedAnonymousInDevelopment refuses, in development mode only, a
// request without a verified identity that carries a forwarding header. A
// development API serves unauthenticated requests as the local developer;
// such a request reaching it through a proxy means the loopback-only API has
// been exposed. Outside development mode it does nothing.
func RefuseProxiedAnonymousInDevelopment(development bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if !development {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if GetWIFIdentity(r.Context()) == nil {
				for _, h := range forwardingHeaders {
					if r.Header.Get(h) != "" {
						Error(w, r, http.StatusForbidden, "PROXIED_DEVELOPMENT_REQUEST",
							"this development-mode API serves unauthenticated requests only to direct local clients, and this request came through a proxy ("+h+" is set); send a bearer token, or do not expose a development API through a proxy or tunnel")
						return
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RefuseUntrustedHostOrOriginInDevelopment refuses, in development mode only,
// unauthenticated requests with a non-loopback Host header (403
// DEV_HOST_REFUSED) or a browser Origin that is neither an HTTP loopback
// origin nor explicitly listed in CONSOLE_ORIGINS (403 DEV_ORIGIN_REFUSED).
// Non-browser clients (no Origin with a loopback Host) and requests carrying a
// verified identity (or a bearer token on independent-credential routes) are
// unaffected. Outside development mode it does nothing.
func RefuseUntrustedHostOrOriginInDevelopment(development bool, allowedOrigins ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if !development {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			bearerIndependent := independentCredentialPath(r.URL.Path) && strings.HasPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ")
			if GetWIFIdentity(r.Context()) == nil && !bearerIndependent {
				if !IsLoopbackHostHeader(r.Host) {
					Error(w, r, http.StatusForbidden, "DEV_HOST_REFUSED",
						"this development-mode API serves unauthenticated requests only for loopback Host headers (localhost, 127.0.0.1, or ::1); send a bearer token, or connect using a loopback Host")
					return
				}
				origins := r.Header.Values("Origin")
				if len(origins) > 1 || (len(origins) == 1 && !devOriginAllowed(origins[0], allowedOrigins)) {
					Error(w, r, http.StatusForbidden, "DEV_ORIGIN_REFUSED",
						"this development-mode API serves unauthenticated browser requests only from loopback HTTP origins or configured CONSOLE_ORIGINS; send a bearer token, or configure CONSOLE_ORIGINS")
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Default limits of the Idempotency middleware.
const (
	idempotencyTTL        = 5 * time.Minute
	idempotencyMaxEntries = 10000
)

// Idempotency dedupes operator-action requests keyed by the Idempotency-Key
// header or, when absent, by sha256 of the body; the key is always scoped to
// the verified caller, the run_id route parameter and the action, so a reply
// never crosses callers or targets. A double-clicked redrive drives Tape
// once:
//
//   - While a request is running, an identical request waits for it
//     (singleflight) and receives the same recorded response, whatever its
//     status, with X-Idempotent-Replay: true. It never runs the handler.
//   - After it completes, a 2xx response is kept for 5 minutes and replayed
//     to identical requests. A non-2xx response is not kept, so the
//     operator can retry once the first attempt has finished.
//
// The handler runs on a context detached from the first caller's
// cancellation (the deadline, if any, still applies): once an operator
// action starts it runs to completion even if that client disconnects, so
// waiters and a later retry see its real outcome rather than a cancellation
// error, and a retry is answered from the cache instead of acting twice.
// If the handler panics, the first caller re-panics with the original value
// and waiters get a 500 without the handler running again (fail closed).
func Idempotency(actionFromPath func(*http.Request) string) func(http.Handler) http.Handler {
	return IdempotencyWithLimits(actionFromPath, idempotencyMaxEntries, idempotencyTTL)
}

// IdempotencyWithLimits is Idempotency with an explicit cap on the number of
// cached replies and their lifetime.
//
// The cache is a size-capped expiring LRU. Lookups use Peek, so a replay does
// not refresh an entry and eviction is in insertion order: when the cap is
// reached the oldest reply is dropped before its TTL. That shortens replay
// protection for that key only: a repeat of it afterwards runs the handler
// again (in-flight dedupe is unaffected, it does not depend on the cache).
func IdempotencyWithLimits(actionFromPath func(*http.Request) string, maxEntries int, ttl time.Duration) func(http.Handler) http.Handler {
	if maxEntries < 1 {
		maxEntries = 1
	}
	cache := expirable.NewLRU[string, *idempotentReply](maxEntries, nil, ttl)
	var inflight singleflight.Group

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Read body once so we can hash + replay.
			body, err := io.ReadAll(r.Body)
			if err != nil {
				Error(w, r, http.StatusBadRequest, "READ_BODY_FAILED", err.Error())
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))

			// A cached reply is replayed only to the same caller for the same
			// run and action: a client key never crosses callers or targets.
			request := r.Header.Get("Idempotency-Key")
			if request == "" {
				h := sha256.Sum256(body)
				request = hex.EncodeToString(h[:])
			}
			keyed := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s", extractOwner(r), chi.URLParam(r, "run_id"), actionFromPath(r), request)))
			key := hex.EncodeToString(keyed[:])

			if c, ok := cache.Peek(key); ok {
				c.replay(w)
				return
			}

			leader := false
			var panicked any
			v, err, _ := inflight.Do(key, func() (any, error) {
				// A call that finished between the lookup above and Do has
				// already stored its reply; serve it rather than run again.
				if c, ok := cache.Peek(key); ok {
					return c, nil
				}
				leader = true
				rec := &responseRecorder{ResponseWriter: w, status: http.StatusOK, body: &bytes.Buffer{}}
				ctx := context.WithoutCancel(r.Context())
				if deadline, ok := r.Context().Deadline(); ok {
					var cancel context.CancelFunc
					ctx, cancel = context.WithDeadline(ctx, deadline)
					defer cancel()
				}
				func() {
					defer func() { panicked = recover() }()
					next.ServeHTTP(rec, r.WithContext(ctx))
				}()
				if panicked != nil {
					return nil, errIdempotentHandlerPanicked
				}
				c := &idempotentReply{status: rec.status, hdrs: rec.Header().Clone(), body: rec.body.Bytes()}
				// Cache only success-ish responses (2xx), before the in-flight
				// call is released so no identical request can slip between.
				// Errors fail loudly on each click so the operator can retry.
				if c.status >= 200 && c.status < 300 {
					cache.Add(key, c)
				}
				return c, nil
			})
			if leader {
				if panicked != nil {
					panic(panicked)
				}
				return // the response was written as the handler ran
			}
			if err != nil {
				Error(w, r, http.StatusInternalServerError, "IDEMPOTENT_REQUEST_FAILED",
					"an identical request was being processed and did not complete; it was not run again, check the run before retrying")
				return
			}
			v.(*idempotentReply).replay(w)
		})
	}
}

var errIdempotentHandlerPanicked = errors.New("idempotent handler panicked")

// idempotentReply is a recorded response, replayed bit-exact.
type idempotentReply struct {
	status int
	hdrs   http.Header
	body   []byte
}

func (c *idempotentReply) replay(w http.ResponseWriter) {
	for k, vv := range c.hdrs {
		w.Header()[k] = slices.Clone(vv)
	}
	w.Header().Set("X-Idempotent-Replay", "true")
	w.WriteHeader(c.status)
	_, _ = w.Write(c.body)
}

// responseRecorder tees the downstream handler's response into a
// buffer + the real writer simultaneously. Avoids the "buffer then
// flush" pattern that breaks SSE; the bytes are kept for the cache
// and for identical requests waiting on this one.
type responseRecorder struct {
	http.ResponseWriter
	status int
	body   *bytes.Buffer
	wrote  bool
}

func (r *responseRecorder) WriteHeader(code int) {
	if r.wrote {
		return
	}
	r.status = code
	r.ResponseWriter.WriteHeader(code)
	r.wrote = true
}

func (r *responseRecorder) Write(b []byte) (int, error) {
	if !r.wrote {
		r.WriteHeader(http.StatusOK)
	}
	r.body.Write(b)
	return r.ResponseWriter.Write(b)
}

// Unwrap lets http.NewResponseController reach the underlying writer.
func (r *responseRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

type tenantPolicyContextKey struct{}

// WithTenantPolicy pins the deployment's immutable selection policy to a request.
// It is installed by server wiring, never selected from request input.
func WithTenantPolicy(ctx context.Context, policy *auth.TenantPolicy) context.Context {
	return context.WithValue(ctx, tenantPolicyContextKey{}, policy)
}

// TenantBindingFromContext applies the shared grant > workforce-domain > home
// policy. Only explicit local development may select home without an identity.
func TenantBindingFromContext(ctx context.Context) (auth.TenantBinding, error) {
	policy, configured := ctx.Value(tenantPolicyContextKey{}).(*auth.TenantPolicy)
	if !configured {
		// Compatibility for standalone API adapters. Production server wiring
		// pins a startup-validated policy, including home, before authentication.
		var err error
		policy, err = auth.NewTenantPolicy("", os.Getenv("AIPLEX_DOMAIN_TENANT_MAP"))
		if err != nil {
			return auth.TenantBinding{}, err
		}
	}
	access := GetWIFAccess(ctx)
	if access == nil {
		if development, _ := ctx.Value(keyDevelopment).(bool); development {
			access = &models.ResolvedAccess{}
		}
	}
	return policy.Resolve(access)
}

// TenantFromContext retains the explicit cross-tenant runs-read flag while using
// the same tenant policy as execution. Only a missing binding may use the runs
// API's explicitly configured legacy tenantless behavior; invalid grants cannot.
func TenantFromContext(ctx context.Context) (tenantID string, crossTenant bool, err error) {
	if access := GetWIFAccess(ctx); access != nil {
		for _, scope := range access.Scopes {
			if scope == "aiplex:runs:read:cross_tenant" {
				crossTenant = true
			}
		}
	}
	binding, err := TenantBindingFromContext(ctx)
	if errors.Is(err, auth.ErrTenantRequired) {
		return "", crossTenant, nil
	}
	if errors.Is(err, auth.ErrAmbiguousTenant) {
		return "", crossTenant, ErrAmbiguousTenant
	}
	if err != nil {
		return "", crossTenant, err
	}
	return binding.ID, crossTenant, nil
}

// RequireTenant guards every /api/v1/runs route (wired in
// cmd/aiplex-api/server.go). It refuses an identity that names more than one
// tenant (403 TENANT_AMBIGUOUS) and, by default, a caller with neither a
// tenant nor the cross-tenant scope (403 TENANT_REQUIRED). The only opt-out
// for tenantless callers is AIPLEX_REQUIRE_TENANT=0; loopback-only
// development mode keeps serving the local developer every run.
func RequireTenant(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := runsTenant(w, r); !ok {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Tracing starts the request's SERVER span (see telemetry.Middleware). The
// span is named after the mounted chi route pattern, never the raw path.
func Tracing(next http.Handler) http.Handler {
	return telemetry.Middleware(func(r *http.Request) string {
		if rctx := chi.RouteContext(r.Context()); rctx != nil {
			return rctx.RoutePattern()
		}
		return ""
	})(next)
}
