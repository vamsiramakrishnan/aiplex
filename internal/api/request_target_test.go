package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestTargetRefusesTextADatabaseCannotStore(t *testing.T) {
	for target, want := range map[string]int{
		"/api/v1/agents/one":                                        http.StatusOK,
		"/api/v1/agents/caf%C3%A9?q=caf%C3%A9&q=a+b":                http.StatusOK,
		"/api/v1/agents/arn%3Aaws%2Fmodel?limit=5%":                 http.StatusOK, // handlers drop the malformed pair
		"/api/v1/agents/one%00":                                     http.StatusBadRequest,
		"/api/v1/agents/one%FF":                                     http.StatusBadRequest,
		"/api/v1/audit?principal_id=a%00b":                          http.StatusBadRequest,
		"/api/v1/audit?principal_id=a&principal_id=%ff":             http.StatusBadRequest,
		"/api/v1/audit?principal%00=a":                              http.StatusBadRequest,
		"/api/v1/audit?q=%C3&q=%A9":                                 http.StatusBadRequest,
		"/ap/team/v1beta/models/gemini%00:generateContent?alt=sse":  http.StatusBadRequest,
		"/ap/team/v1beta/models/gemini:generateContent?alt=sse%C3x": http.StatusBadRequest,
	} {
		reached := false
		h := RequestTarget(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, target, nil))
		if w.Code != want || reached != (want == http.StatusOK) {
			t.Errorf("%s = %d, reached the handler %t; want %d", target, w.Code, reached, want)
		}
		if native := strings.Contains(w.Body.String(), `"status":"INVALID_ARGUMENT"`); native != (want != http.StatusOK && strings.HasPrefix(target, "/ap/")) {
			t.Errorf("%s: %s", target, w.Body)
		}
	}
}
