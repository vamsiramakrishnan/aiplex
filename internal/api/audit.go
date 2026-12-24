package api

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
)

// AuditEvent records a mutation for compliance and debugging.
type AuditEvent struct {
	Timestamp  time.Time `json:"timestamp"`
	RequestID  string    `json:"request_id"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	UserID     string    `json:"user_id"`
	StatusCode int       `json:"status_code"`
	DurationMs int64     `json:"duration_ms"`
	Resource   string    `json:"resource,omitempty"`
	Action     string    `json:"action,omitempty"`
}

// statusCallerLeft stands for the status of a request whose caller left before an
// answer. nginx and Google's APIs use the same number for it. It is never sent.
const statusCallerLeft = 499

// responseCapture wraps http.ResponseWriter to capture the status code.
type responseCapture struct {
	http.ResponseWriter
	statusCode  int
	wroteHeader bool
}

// unanswered reports whether the caller has left before anything was written.
func (r *responseCapture) unanswered(ctx context.Context) bool {
	return !r.wroteHeader && execution.CallerGone(ctx)
}

// status is the one to record for the request that ctx belongs to. If a handler writes
// nothing, net/http sends 200, but only to a caller that is still there.
func (r *responseCapture) status(ctx context.Context) int {
	switch {
	case r.statusCode != 0:
		return r.statusCode
	case r.unanswered(ctx):
		return statusCallerLeft
	}
	return http.StatusOK
}

func (r *responseCapture) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	r.wroteHeader = true
	r.statusCode = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *responseCapture) Write(b []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(b)
}
func (r *responseCapture) Unwrap() http.ResponseWriter { return r.ResponseWriter }
func (r *responseCapture) Flush()                      { _ = r.FlushError() }

func (r *responseCapture) FlushError() error {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(r.ResponseWriter).Flush()
}
func (r *responseCapture) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("hijacking unsupported")
	}
	conn, rw, err := h.Hijack()
	if err == nil {
		r.wroteHeader = true // the connection is no longer the server's to write to
	}
	return conn, rw, err
}

// AuditLog middleware logs all mutations (POST, PUT, PATCH, DELETE) to
// structured JSON logs. Read operations (GET, HEAD, OPTIONS) are not audited
// to avoid log volume explosion.
func AuditLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only audit mutations
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}

		start := time.Now()
		rc := &responseCapture{ResponseWriter: w}
		next.ServeHTTP(rc, r)

		event := AuditEvent{
			Timestamp:  start,
			RequestID:  GetRequestID(r.Context()),
			Method:     r.Method,
			Path:       r.URL.Path,
			UserID:     extractOwner(r),
			StatusCode: rc.status(r.Context()),
			DurationMs: time.Since(start).Milliseconds(),
		}

		// Classify the resource and action from path
		event.Resource, event.Action = classifyMutation(r.Method, r.URL.Path)

		log.Info().
			Str("audit", "mutation").
			Str("request_id", event.RequestID).
			Str("method", event.Method).
			Str("path", event.Path).
			Str("user_id", event.UserID).
			Int("status", event.StatusCode).
			Int64("duration_ms", event.DurationMs).
			Str("resource", event.Resource).
			Str("action", event.Action).
			Msg("audit event")
	})
}

func classifyMutation(method, path string) (resource, action string) {
	switch {
	case strings.Contains(path, "/instances"):
		resource = "instance"
	case strings.Contains(path, "/agents"):
		resource = "agent"
	case strings.Contains(path, "/llm/routes"):
		resource = "llm_route"
	case strings.Contains(path, "/llm/providers"):
		resource = "llm_provider"
	case strings.Contains(path, "/a2a/delegations"):
		resource = "delegation"
	case strings.Contains(path, "/iam/role-bindings"):
		resource = "role_binding"
	case strings.Contains(path, "/auth/consent"):
		resource = "consent"
	case strings.Contains(path, "/auth/users"):
		resource = "user_scopes"
	default:
		resource = "unknown"
	}

	switch method {
	case http.MethodPost:
		action = "create"
	case http.MethodPut:
		action = "update"
	case http.MethodPatch:
		action = "patch"
	case http.MethodDelete:
		action = "delete"
	}
	return
}
