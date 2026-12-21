package api

import (
	"encoding/json"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/telemetry"
)

// JSON writes a JSON response with the given status code.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// Error writes a structured API error response.
func Error(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	ErrorWithDetails(w, r, status, code, message, nil)
}

// ErrorWithDetails writes a structured API error response carrying optional
// machine-readable details.
func ErrorWithDetails(w http.ResponseWriter, r *http.Request, status int, code, message string, details map[string]any) {
	if accessPointRequest(r) {
		errorcode.Set(w.Header(), code)
	}
	var reqID, traceID string
	if r != nil {
		reqID = GetRequestID(r.Context())
		traceID = telemetry.TraceID(r.Context())
	}
	JSON(w, status, models.APIError{
		Code:      code,
		Message:   message,
		Details:   details,
		RequestID: reqID,
		TraceID:   traceID,
	})
}
