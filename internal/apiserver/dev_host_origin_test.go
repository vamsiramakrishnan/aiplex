package apiserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

func TestDevelopmentModeRefusesForgedHostAndOriginAndDropsWildcardCORS(t *testing.T) {
	devNoOrigins := newAuthzServer(t, func(cfg *config.Config) {
		cfg.DevelopmentMode = true
		cfg.Host = "127.0.0.1"
		cfg.AllowedOrigins = nil
	})

	decodeErr := func(t *testing.T, rec *httptest.ResponseRecorder) models.APIError {
		t.Helper()
		var out models.APIError
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode APIError from %d %q: %v", rec.Code, rec.Body.String(), err)
		}
		return out
	}

	t.Run("forged Host refused on GET and OPTIONS", func(t *testing.T) {
		for _, method := range []string{http.MethodGet, http.MethodOptions} {
			req := httptest.NewRequest(method, "/api/v1/access-points", nil)
			req.Host = "rebind.evil.example:8080"
			rec := devNoOrigins.do2(req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s forged Host status = %d, want 403 (%s)", method, rec.Code, rec.Body.String())
			}
			if apiErr := decodeErr(t, rec); apiErr.Code != "DEV_HOST_REFUSED" {
				t.Fatalf("%s forged Host code = %q, want DEV_HOST_REFUSED", method, apiErr.Code)
			}
			if rec.Header().Get("Access-Control-Allow-Origin") == "*" {
				t.Fatalf("%s forged Host emitted wildcard CORS header", method)
			}
		}
	})

	t.Run("forged Origin refused on GET and OPTIONS with no wildcard CORS", func(t *testing.T) {
		for _, method := range []string{http.MethodGet, http.MethodOptions} {
			for _, origin := range []string{"https://evil.example", "http://evil.example:5173", "null"} {
				req := httptest.NewRequest(method, "/api/v1/access-points", nil)
				req.Host = "127.0.0.1:8080"
				req.Header.Set("Origin", origin)
				rec := devNoOrigins.do2(req)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("%s forged Origin %q status = %d, want 403 (%s)", method, origin, rec.Code, rec.Body.String())
				}
				if apiErr := decodeErr(t, rec); apiErr.Code != "DEV_ORIGIN_REFUSED" {
					t.Fatalf("%s forged Origin %q code = %q, want DEV_ORIGIN_REFUSED", method, origin, apiErr.Code)
				}
				if acao := rec.Header().Get("Access-Control-Allow-Origin"); acao != "" {
					t.Fatalf("%s forged Origin %q set Access-Control-Allow-Origin=%q", method, origin, acao)
				}
			}
		}
	})

	t.Run("loopback Origin on another port allowed without wildcard", func(t *testing.T) {
		for _, origin := range []string{"http://localhost:5173", "http://127.0.0.1:4173", "http://[::1]:5173"} {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/access-points", nil)
			req.Host = "localhost:8080"
			req.Header.Set("Origin", origin)
			rec := devNoOrigins.do2(req)
			if rec.Code != http.StatusOK {
				t.Fatalf("loopback Origin %q GET status = %d (%s)", origin, rec.Code, rec.Body.String())
			}
			if acao := rec.Header().Get("Access-Control-Allow-Origin"); acao != origin {
				t.Fatalf("loopback Origin %q GET ACAO = %q, want %q", origin, acao, origin)
			}

			pre := httptest.NewRequest(http.MethodOptions, "/api/v1/access-points", nil)
			pre.Host = "127.0.0.1:8080"
			pre.Header.Set("Origin", origin)
			preRec := devNoOrigins.do2(pre)
			if preRec.Code != http.StatusNoContent || preRec.Header().Get("Access-Control-Allow-Origin") != origin {
				t.Fatalf("loopback Origin %q OPTIONS: status=%d ACAO=%q", origin, preRec.Code, preRec.Header().Get("Access-Control-Allow-Origin"))
			}
		}
	})

	t.Run("explicitly configured Origin allowed", func(t *testing.T) {
		const configured = "https://console.authz.test"
		devConfigured := newAuthzServer(t, func(cfg *config.Config) {
			cfg.DevelopmentMode = true
			cfg.Host = "127.0.0.1"
			cfg.AllowedOrigins = []string{configured}
		})

		req := httptest.NewRequest(http.MethodGet, "/api/v1/access-points", nil)
		req.Host = "127.0.0.1:8080"
		req.Header.Set("Origin", configured)
		rec := devConfigured.do2(req)
		if rec.Code != http.StatusOK || rec.Header().Get("Access-Control-Allow-Origin") != configured {
			t.Fatalf("configured Origin: status=%d ACAO=%q body=%s", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"), rec.Body.String())
		}

		// Forged origin is still refused even when CONSOLE_ORIGINS is configured.
		bad := httptest.NewRequest(http.MethodGet, "/api/v1/access-points", nil)
		bad.Host = "127.0.0.1:8080"
		bad.Header.Set("Origin", "https://evil.example")
		badRec := devConfigured.do2(bad)
		if badRec.Code != http.StatusForbidden || decodeErr(t, badRec).Code != "DEV_ORIGIN_REFUSED" {
			t.Fatalf("forged Origin alongside configured: %d %s", badRec.Code, badRec.Body.String())
		}
	})

	t.Run("non-browser and bearer-token clients remain unaffected", func(t *testing.T) {
		direct := httptest.NewRequest(http.MethodGet, "/api/v1/access-points", nil)
		direct.Host = "[::1]:8080"
		if rec := devNoOrigins.do2(direct); rec.Code != http.StatusOK {
			t.Fatalf("non-browser loopback request: %d %s", rec.Code, rec.Body.String())
		}
		if acao := direct.Header.Get("Access-Control-Allow-Origin"); acao != "" {
			t.Fatalf("unexpected header on request")
		}

		// Verified bearer token succeeds even with non-loopback Host and unlisted Origin.
		req := authzRequest(http.MethodGet, "/api/v1/access-points", string(callerAdmin), "")
		req.Host = "tunnel.example:8080"
		req.Header.Set("Origin", "https://other.example")
		rec := devNoOrigins.do2(req)
		if rec.Code != http.StatusOK {
			t.Fatalf("bearer-token request in dev mode: %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("production mode unaffected by dev host/origin guard", func(t *testing.T) {
		prod := newAuthzServer(t)
		req := authzRequest(http.MethodGet, "/api/v1/access-points", string(callerAdmin), "")
		req.Host = "api.prod.example"
		req.Header.Set("Origin", "https://console.authz.test")
		rec := prod.do2(req)
		if rec.Code != http.StatusOK {
			t.Fatalf("production request: %d %s", rec.Code, rec.Body.String())
		}
	})
}
