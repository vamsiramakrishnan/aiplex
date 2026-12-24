package api

import (
	"net/http"
	"strings"
	"unicode/utf8"
)

// RequestTarget refuses a path or query that does not decode to UTF-8 without
// NUL. PostgreSQL stores no other text: an id, a filter or an audit entry with
// such bytes would come back as a failing database.
func RequestTarget(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if storableText(r.URL.Path) && storableQuery(r) {
			next.ServeHTTP(w, r)
			return
		}
		const message = "the request path and query must be UTF-8 text without NUL"
		if !WriteNativeAccessPointError(w, r.URL.Path, http.StatusBadRequest, "INVALID_REQUEST", message, nil) {
			Error(w, r, http.StatusBadRequest, "INVALID_REQUEST", message)
		}
	})
}

func storableText(s string) bool { return utf8.ValidString(s) && !strings.Contains(s, "\x00") }

func storableQuery(r *http.Request) bool {
	if !strings.Contains(r.URL.RawQuery, "%") {
		return storableText(r.URL.RawQuery)
	}
	for key, values := range r.URL.Query() {
		if !storableText(key) || !storableText(strings.Join(values, "&")) {
			return false
		}
	}
	return true
}
