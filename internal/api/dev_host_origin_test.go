package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

func TestIsLoopbackHostHeader(t *testing.T) {
	valid := []string{
		"localhost",
		"localhost:8080",
		"LOCALHOST:3000",
		"127.0.0.1",
		"127.0.0.1:8080",
		"127.0.0.2:8080",
		"[::1]",
		"[::1]:8080",
		"::1",
	}
	for _, h := range valid {
		if !IsLoopbackHostHeader(h) {
			t.Errorf("IsLoopbackHostHeader(%q) = false, want true", h)
		}
	}
	invalid := []string{
		"",
		"example.com",
		"evil.example:8080",
		"evil.localhost:8080",
		"localhost.evil.com",
		"0.0.0.0:8080",
		"192.168.1.10:8080",
		"127.0.0.1:0",
		"127.0.0.1:abc",
		"127.0.0.1:70000",
		"[::ffff:127.0.0.1]:8080",
		"[::1",
		"localhost@evil.com",
		"localhost/path",
	}
	for _, h := range invalid {
		if IsLoopbackHostHeader(h) {
			t.Errorf("IsLoopbackHostHeader(%q) = true, want false", h)
		}
	}
}

func TestIsLoopbackOrigin(t *testing.T) {
	valid := []string{
		"http://localhost",
		"http://localhost:5173",
		"http://LOCALHOST:9090",
		"http://127.0.0.1",
		"http://127.0.0.1:9090",
		"http://[::1]",
		"http://[::1]:5173",
	}
	for _, o := range valid {
		if !IsLoopbackOrigin(o) {
			t.Errorf("IsLoopbackOrigin(%q) = false, want true", o)
		}
	}
	invalid := []string{
		"",
		"null",
		"*",
		"https://evil.example",
		"http://evil.example:5173",
		"http://evil.localhost:5173",
		"http://localhost.evil.com",
		"https://localhost:5173",
		"http://localhost:",
		"http://localhost:0",
		"http://localhost:5173/",
		"http://localhost:5173/app",
		"http://user@localhost:5173",
		"http://127.0.0.1:5173?x=1",
		"http://[::ffff:127.0.0.1]:5173",
	}
	for _, o := range invalid {
		if IsLoopbackOrigin(o) {
			t.Errorf("IsLoopbackOrigin(%q) = true, want false", o)
		}
	}
}

func TestDevelopmentCORSAndHostOriginMiddleware(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	const configured = "https://console.dev.example"
	h := DevelopmentCORS(configured, "*")(RefuseUntrustedHostOrOriginInDevelopment(true, configured, "*")(ok))

	t.Run("forged host refused", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/access-points", nil)
		r.Host = "evil.example:8080"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "DEV_HOST_REFUSED") {
			t.Fatalf("forged Host: %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("forged origin refused", func(t *testing.T) {
		for _, origin := range []string{"https://evil.example", "http://evil.example:3000", "null", ""} {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/access-points", nil)
			r.Host = "127.0.0.1:8080"
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "DEV_ORIGIN_REFUSED") {
				t.Fatalf("forged Origin %q: %d %s", origin, w.Code, w.Body.String())
			}
			if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
				t.Fatalf("forged Origin %q got Access-Control-Allow-Origin=%q", origin, got)
			}
		}
	})

	t.Run("loopback origin on another port allowed", func(t *testing.T) {
		for _, origin := range []string{"http://localhost:5173", "http://127.0.0.1:3000", "http://[::1]:5173"} {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/access-points", nil)
			r.Host = "127.0.0.1:8080"
			r.Header.Set("Origin", origin)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("loopback Origin %q: %d %s", origin, w.Code, w.Body.String())
			}
			if got := w.Header().Get("Access-Control-Allow-Origin"); got != origin {
				t.Fatalf("loopback Origin %q: ACAO=%q", origin, got)
			}
		}
	})

	t.Run("configured origin allowed", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/access-points", nil)
		r.Host = "localhost:8080"
		r.Header.Set("Origin", configured)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK || w.Header().Get("Access-Control-Allow-Origin") != configured {
			t.Fatalf("configured Origin: %d ACAO=%q %s", w.Code, w.Header().Get("Access-Control-Allow-Origin"), w.Body.String())
		}
	})

	t.Run("preflight refuses forged host or origin and allows loopback", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodOptions, "/api/v1/access-points", nil)
		r.Host = "evil.example:8080"
		r.Header.Set("Origin", "http://localhost:5173")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "DEV_HOST_REFUSED") {
			t.Fatalf("OPTIONS forged Host: %d %s", w.Code, w.Body.String())
		}

		r = httptest.NewRequest(http.MethodOptions, "/api/v1/access-points", nil)
		r.Host = "127.0.0.1:8080"
		r.Header.Set("Origin", "https://evil.example")
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "DEV_ORIGIN_REFUSED") {
			t.Fatalf("OPTIONS forged Origin: %d %s", w.Code, w.Body.String())
		}

		r = httptest.NewRequest(http.MethodOptions, "/api/v1/access-points", nil)
		r.Host = "127.0.0.1:8080"
		r.Header.Set("Origin", "http://localhost:5173")
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != "http://localhost:5173" {
			t.Fatalf("OPTIONS loopback Origin: %d ACAO=%q %s", w.Code, w.Header().Get("Access-Control-Allow-Origin"), w.Body.String())
		}
	})

	t.Run("non-browser and verified bearer unaffected", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/access-points", nil)
		r.Host = "127.0.0.1:8080"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("non-browser direct client: %d %s", w.Code, w.Body.String())
		}

		verified := httptest.NewRequest(http.MethodGet, "/api/v1/access-points", nil)
		verified.Host = "remote.dev.example:8080"
		verified.Header.Set("Origin", "https://evil.example")
		verified = verified.WithContext(context.WithValue(verified.Context(), keyWIFIdentity, &models.WIFIdentity{PrincipalID: "principal-x"}))
		w = httptest.NewRecorder()
		h.ServeHTTP(w, verified)
		if w.Code != http.StatusOK {
			t.Fatalf("verified caller: %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("outside development mode guard does nothing", func(t *testing.T) {
		prod := RefuseUntrustedHostOrOriginInDevelopment(false)(ok)
		r := httptest.NewRequest(http.MethodGet, "/api/v1/access-points", nil)
		r.Host = "api.prod.example"
		r.Header.Set("Origin", "https://console.prod.example")
		w := httptest.NewRecorder()
		prod.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("production mode: %d %s", w.Code, w.Body.String())
		}
	})
}
