package api

import (
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
)

// RefuseRetryable answers a request that was not executed and may be sent
// again unchanged. Access-point model paths get the refusal in their own wire
// protocol's error shape, every other path the API error envelope. reason is a
// bounded machine-readable detail; "" leaves it out.
func RefuseRetryable(w http.ResponseWriter, r *http.Request, status int, code, message, reason string) {
	details := map[string]any{"retryable": true}
	native := map[string]string{}
	if reason != "" {
		details["reason"] = reason
		native["reason"] = reason
	}
	w.Header().Del("Content-Length")
	w.Header().Set("Cache-Control", "no-store")
	if WriteNativeAccessPointError(w, r.URL.Path, status, code, message, native) {
		return
	}
	errorcode.Set(w.Header(), code)
	ErrorWithDetails(w, r, status, code, message, details)
}
