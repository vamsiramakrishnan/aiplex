package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

// The auth package tests real ES256 signatures. This adapter isolates HTTP
// middleware ordering, required-edge behavior and independent route guards.
type middlewareIAPVerifier struct {
	token  string
	claims map[string]any
}

func (v middlewareIAPVerifier) Verify(_ context.Context, token string) (map[string]any, error) {
	if token != v.token {
		return nil, fmt.Errorf("invalid test assertion")
	}
	return v.claims, nil
}

func TestRequiredIAPMiddlewareProtectsPublicAndAuthenticatedRoutes(t *testing.T) {
	const issuer = "https://cloud.google.com/iap"
	const audience = "/projects/123/global/backendServices/456"
	claims := map[string]any{"iss": issuer, "aud": audience, "sub": "alice", "exp": time.Now().Add(time.Hour).Unix()}
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	token := "eyJhbGciOiJFUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(raw) + ".test-signature"
	v := auth.NewWIFValidator(registry.NewMemoryStore(), auth.WIFConfig{
		Sources:             []auth.IdentitySource{{Issuer: issuer, Audience: audience, PoolID: "edge", IsWorkforce: true, Verifier: middlewareIAPVerifier{token: token, claims: claims}}},
		RequiredIAPAudience: audience,
	})
	for _, development := range []bool{false, true} {
		t.Run(fmt.Sprint("development=", development), func(t *testing.T) {
			called := 0
			handler := WIFAuthMode(v, development)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called++
				if _, _, ok := auth.RawBearerFromContext(r.Context()); ok {
					t.Error("edge assertion leaked into outbound bearer context")
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			for _, path := range []string{
				"/", "/api/v1/iam/whoami", "/api/v1/llm/native/model/v1/responses",
				"/api/v1/mcp/connections/tool/invoke", "/ap/team/v1/messages",
				"/.well-known/oauth-protected-resource/ap/team/mcp", "/events/stream",
				EnvoyAuthorizationPath, EnvoyAuthorizationPath + "/ap/team/v1/messages",
			} {
				r := httptest.NewRequest(http.MethodGet, path, nil)
				r.Header.Set("Authorization", "Bearer "+token)
				r.Header.Set("X-Goog-Authenticated-User-Email", "accounts.google.com:alice@example.com")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "IAP_ASSERTION_REQUIRED") {
					t.Fatalf("bearer-only request crossed required edge: %s: %d %s", path, w.Code, w.Body.String())
				}
			}
			if called != 0 {
				t.Fatalf("refused edge requests invoked %d handlers", called)
			}
			r := httptest.NewRequest(http.MethodPost, "/ap/team/v1/messages", nil)
			r.Header.Set("X-Goog-Iap-Jwt-Assertion", token)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusNoContent || called != 1 {
				t.Fatalf("verified IAP request failed: %d %s", w.Code, w.Body.String())
			}
		})
	}
	// Probes remain usable and internal callbacks still require their own
	// secrets; opting into IAP cannot open an internal credential bypass.
	t.Setenv("TEST_REQUIRED_IAP_INTERNAL_TOKEN", "internal-secret")
	router := chi.NewRouter()
	router.Use(WIFAuthMode(v, false))
	router.Get("/healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	router.Get("/readyz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	router.With(BearerToken("TEST_REQUIRED_IAP_INTERNAL_TOKEN")).Post("/internal/policy-denials", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, path := range []string{"/healthz", "/readyz"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("probe blocked by required edge: %s: %d", path, w.Code)
		}
	}
	for _, valid := range []bool{false, true} {
		r := httptest.NewRequest(http.MethodPost, "/internal/policy-denials", nil)
		if valid {
			r.Header.Set("Authorization", "Bearer internal-secret")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		want := http.StatusUnauthorized
		if valid {
			want = http.StatusNoContent
		}
		if w.Code != want {
			t.Fatalf("independent callback authentication changed: valid=%v got=%d body=%s", valid, w.Code, w.Body.String())
		}
	}
}
