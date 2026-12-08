package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
)

func TestInterrogate_AccessPointBrowserPreflightAndPathSmuggling(t *testing.T) {
	ctx := context.Background()
	resStore := resources.NewMemoryStore()

	surf := api.ModelConnection{
		Surface: modelapi.Surface{
			ID:       "oai-main",
			Protocol: modelapi.ProtocolOpenAIChat,
			Origin:   "https://api.openai.com",
			Models:   []string{"gpt-4o"},
			Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAI},
		},
		Auth: &toolcredential.Auth{Type: toolcredential.Bearer, SecretRef: "openai-key"},
	}
	surfRaw, err := json.Marshal(surf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: "model-surface", ID: "oai-main", Spec: surfRaw}, 0); err != nil {
		t.Fatal(err)
	}

	// web-ap allows https://antigravity.example.com.
	webAP := api.AccessPoint{
		ID:          "web-ap",
		DisplayName: "Web AP",
		CallerKinds: []string{api.CallerUser},
		Models:      []api.AccessPointModel{{Name: "gpt-4o", SurfaceRef: "oai-main", NativeModel: "gpt-4o"}},
		BrowserPolicy: &api.AccessPointBrowserPolicy{
			AllowedOrigins:   []string{"https://antigravity.example.com"},
			AllowCredentials: false,
			MaxAgeSeconds:    600,
		},
	}
	webAPRaw, _ := json.Marshal(webAP)
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: api.AccessPointKind, ID: "web-ap", Spec: webAPRaw}, 0); err != nil {
		t.Fatal(err)
	}

	// plain-ap has NO BrowserPolicy.
	plainAP := api.AccessPoint{
		ID:          "plain-ap",
		DisplayName: "Plain AP",
		CallerKinds: []string{api.CallerUser},
		Models:      []api.AccessPointModel{{Name: "gpt-4o", SurfaceRef: "oai-main", NativeModel: "gpt-4o"}},
	}
	plainAPRaw, _ := json.Marshal(plainAP)
	if _, err := resStore.Put(ctx, resources.Record{TenantID: authzHomeTenant, Kind: api.AccessPointKind, ID: "plain-ap", Spec: plainAPRaw}, 0); err != nil {
		t.Fatal(err)
	}

	srv := newAuthzServerWithResources(t, resStore)

	// 1. Unauthenticated non-OPTIONS methods with allowlisted Origin on /ap/web-ap/... MUST fail 401 (never preflight short-circuit).
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/ap/web-ap/v1/chat/completions", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`},
		{http.MethodGet, "/ap/web-ap/v1/models", ""},
		{http.MethodPut, "/ap/web-ap/v1/models", `{}`},
	} {
		t.Run("unauthenticated_"+tc.method, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Origin", "https://antigravity.example.com")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			srv.handler.ServeHTTP(rec, req)
			if tc.method == http.MethodPut {
				if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusMethodNotAllowed {
					t.Fatalf("unauthenticated %s = %d, want 401 or 405", tc.method, rec.Code)
				}
			} else if rec.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated %s with allowlisted Origin = %d, want 401 (body=%s)", tc.method, rec.Code, rec.Body.String())
			}
		})
	}

	// 2. OPTIONS with unlisted, multi, empty, or null Origin on AP with BrowserPolicy fails 403 with NO ACAO header.
	for _, tc := range []struct {
		name    string
		origins []string
	}{
		{"unlisted", []string{"https://evil.example.com"}},
		{"multi", []string{"https://antigravity.example.com", "https://evil.example.com"}},
		{"empty", []string{""}},
		{"null", []string{"null"}},
	} {
		t.Run("bad_origin_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodOptions, "/ap/web-ap/v1/chat/completions", nil)
			for _, o := range tc.origins {
				req.Header.Add("Origin", o)
			}
			req.Header.Set("Access-Control-Request-Method", "POST")
			rec := httptest.NewRecorder()
			srv.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("OPTIONS (%s) = %d, want 403 (%s)", tc.name, rec.Code, rec.Body.String())
			}
			if acao := rec.Header().Get("Access-Control-Allow-Origin"); acao != "" {
				t.Fatalf("OPTIONS (%s) leaked ACAO=%q", tc.name, acao)
			}
		})
	}

	// 3. OPTIONS on plain-ap (no BrowserPolicy) does NOT inherit web-ap's BrowserPolicy or emit ACAO unless CONSOLE_ORIGINS matches.
	t.Run("no_browser_policy_no_inheritance", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/ap/plain-ap/v1/chat/completions", nil)
		req.Header.Set("Origin", "https://antigravity.example.com")
		req.Header.Set("Access-Control-Request-Method", "POST")
		rec := httptest.NewRecorder()
		srv.handler.ServeHTTP(rec, req)
		if acao := rec.Header().Get("Access-Control-Allow-Origin"); acao != "" {
			t.Fatalf("plain-ap without BrowserPolicy emitted ACAO=%q (status=%d)", acao, rec.Code)
		}
	})

	// 4. Path smuggling on OPTIONS must not panic or leak web-ap's BrowserPolicy onto other/plain APs.
	for _, smuggled := range []string{
		"/ap//v1/chat/completions",
		"/ap/web-ap/../plain-ap/v1/models",
		"/ap/web-ap/%2e%2e/plain-ap/v1/models",
		"/ap/web-ap%2F..%2Fplain-ap/v1/models",
		"/ap/web-ap/..\\plain-ap/v1/models",
	} {
		t.Run("smuggle_"+smuggled, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodOptions, smuggled, nil)
			req.Header.Set("Origin", "https://antigravity.example.com")
			req.Header.Set("Access-Control-Request-Method", "POST")
			rec := httptest.NewRecorder()
			srv.handler.ServeHTTP(rec, req)
			if acao := rec.Header().Get("Access-Control-Allow-Origin"); acao != "" {
				t.Fatalf("smuggled OPTIONS %q leaked web-ap ACAO=%q (status=%d)", smuggled, acao, rec.Code)
			}
		})
	}
}
