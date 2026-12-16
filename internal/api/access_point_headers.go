package api

import (
	"bufio"
	"net"
	"net/http"
	"strings"
)

// Response headers of an access point (docs/access-points.md, "Response
// headers"). A reverse proxy in front of an access point reads them:
//
//   - X-Aiplex-Request-Id is on every response from a route under /ap/{id}/. Its
//     value is the request_id of the ledger record of the call. X-Request-Id
//     cannot carry it, because on a model response the provider's own
//     X-Request-Id replaces it (pkg/modelapi copyResponseHeaders).
//   - X-Aiplex-Error-Code (pkg/errorcode) is on a refusal that AIPlex itself
//     produced, and never on an error relayed from a provider. The producer of
//     the refusal sets it, with its own code, where it writes the refusal.
const (
	// AccessPointRequestIDHeader carries AIPlex's request id.
	AccessPointRequestIDHeader = "X-Aiplex-Request-Id"
	// UpstreamRequestIDHeader carries an upstream provider/agent X-Request-Id
	// without replacing AIPlex's own request id.
	UpstreamRequestIDHeader = "X-Upstream-Request-Id"

	accessPointPathPrefix = "/ap/"
)

// accessPointRequest reports whether a request is served under an access
// point: the client-facing /ap/{id}/... path, or a managed request delegated
// from it (which carries the access point's call in its context).
func accessPointRequest(r *http.Request) bool {
	return r != nil && (strings.HasPrefix(r.URL.Path, accessPointPathPrefix) || accessPointCallFrom(r.Context()) != nil)
}

func isManagedDispatchPath(path string) bool {
	if strings.HasPrefix(path, accessPointPathPrefix) ||
		strings.HasPrefix(path, "/api/v1/llm/native/") ||
		strings.HasPrefix(path, "/api/v1/tools/native/") {
		return true
	}
	return (strings.HasPrefix(path, "/api/v1/mcp/connections/") && strings.HasSuffix(path, "/invoke")) ||
		(strings.HasPrefix(path, "/api/v1/agents/") && strings.HasSuffix(path, "/invoke")) ||
		(strings.HasPrefix(path, "/api/v1/a2a/connections/") && strings.HasSuffix(path, "/invoke")) ||
		(strings.HasPrefix(path, "/api/v1/a2a/shared/") && strings.HasSuffix(path, "/invoke")) ||
		(strings.HasPrefix(path, "/api/v1/skills/shared/") && strings.HasSuffix(path, "/bundle"))
}

type dispatchRequestIDWriter struct {
	http.ResponseWriter
	aiplexID     string
	initialReqID string
	wroteHeader  bool
}

func ensureDispatchResponseWriter(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, *http.Request, string) {
	if existing, ok := w.(*dispatchRequestIDWriter); ok {
		if existing.aiplexID != "" {
			if GetRequestID(r.Context()) == "" {
				r, _ = ensureRequestID(r)
			}
			w.Header().Set(AccessPointRequestIDHeader, existing.aiplexID)
			if existing.initialReqID == "" && w.Header().Get("X-Request-Id") == "" {
				w.Header().Set("X-Request-Id", existing.aiplexID)
				existing.initialReqID = existing.aiplexID
			}
			return existing, r, existing.aiplexID
		}
	}
	r, rid := ensureRequestID(r)
	initialReqID := w.Header().Get("X-Request-Id")
	prevAP := w.Header().Get(AccessPointRequestIDHeader)
	w.Header().Set(AccessPointRequestIDHeader, rid)
	if initialReqID == "" || (prevAP != "" && initialReqID == prevAP) {
		w.Header().Set("X-Request-Id", rid)
		initialReqID = rid
	}
	return &dispatchRequestIDWriter{ResponseWriter: w, aiplexID: rid, initialReqID: initialReqID}, r, rid
}

func (w *dispatchRequestIDWriter) syncHeaders() {
	if w.wroteHeader {
		return
	}
	if upstream := w.Header().Get("X-Request-Id"); upstream != "" && upstream != w.aiplexID && upstream != w.initialReqID && w.Header().Get(UpstreamRequestIDHeader) == "" {
		w.Header().Set(UpstreamRequestIDHeader, upstream)
	}
	w.Header().Set(AccessPointRequestIDHeader, w.aiplexID)
}

func (w *dispatchRequestIDWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.syncHeaders()
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *dispatchRequestIDWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *dispatchRequestIDWriter) Flush() { _ = w.FlushError() }

func (w *dispatchRequestIDWriter) FlushError() error {
	if !w.wroteHeader {
		w.syncHeaders()
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *dispatchRequestIDWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.syncHeaders()
	if hj, ok := w.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func (w *dispatchRequestIDWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
