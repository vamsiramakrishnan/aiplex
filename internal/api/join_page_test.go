package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestJoinPage(t *testing.T) {
	get := func(publicURL, target string) *httptest.ResponseRecorder {
		r := chi.NewRouter()
		JoinPage{PublicURL: publicURL}.Mount(r)
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Host = "evil.example"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	const base = "https://gw.example.com"
	for target, command := range map[string]string{
		"/join":                   "aiplex join https://gw.example.com/join<",
		"/join/":                  "aiplex join https://gw.example.com/join<",
		"/join/ide/":              "aiplex join https://gw.example.com/join/ide<",
		"/join/ide":               "aiplex join https://gw.example.com/join/ide<",
		"/join/ide?provider=okta": "aiplex join &#34;https://gw.example.com/join/ide?provider=okta&#34;<",
	} {
		w := get(base, target)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), command) || strings.Contains(w.Body.String(), "evil.example") {
			t.Errorf("%s: %d, no %q in\n%s", target, w.Code, command, w.Body)
		}
		if csp := w.Header().Get("Content-Security-Policy"); !strings.HasPrefix(csp, "default-src 'none'") {
			t.Errorf("%s: policy %q", target, csp)
		}
	}
	// Whatever a shell could run must not get into the command.
	for _, target := range []string{"/join/$(id)", "/join/a;b", "/join/a/b", "/join/a%20b", "/join/ide?provider=%27;id", "/join/a%2Fb"} {
		if w := get(base, target); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d\n%s", target, w.Code, w.Body)
		}
	}
	if w := get("", "/join/ide"); w.Code != http.StatusConflict {
		t.Errorf("without a public URL: %d", w.Code)
	}
}
