package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestBrowserPolicyValidation(t *testing.T) {
	f := newAPFixture(t)
	f.as(apUser("alice"), "llm:surface:chat:*", "llm:model:chat-model")

	putSpec := func(id string, bp *AccessPointBrowserPolicy) error {
		ap := AccessPoint{
			ID:            id,
			CallerKinds:   []string{CallerUser},
			Models:        []AccessPointModel{{Name: "chat-model", SurfaceRef: "chat", NativeModel: "chat-model"}},
			BrowserPolicy: bp,
		}
		raw, err := json.Marshal(ap)
		if err != nil {
			return err
		}
		_, err = f.h.validateAccessPoint(context.Background(), "tenant", id, raw)
		return err
	}

	valid := []struct {
		name string
		bp   AccessPointBrowserPolicy
	}{
		{"https_origin", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://app.example.com"}}},
		{"https_with_port_and_creds", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://app.example.com:8443"}, AllowCredentials: true, MaxAgeSeconds: 86400}},
		{"loopback_ipv4", AccessPointBrowserPolicy{AllowedOrigins: []string{"http://127.0.0.1", "http://127.0.0.1:5173"}}},
		{"loopback_localhost", AccessPointBrowserPolicy{AllowedOrigins: []string{"http://localhost", "http://localhost:3000"}}},
		{"loopback_ipv6", AccessPointBrowserPolicy{AllowedOrigins: []string{"http://[::1]", "http://[::1]:4321"}}},
	}
	for _, tc := range valid {
		if err := putSpec("valid-"+tc.name, &tc.bp); err != nil {
			t.Errorf("valid case %s unexpectedly rejected: %v", tc.name, err)
		}
	}

	tooMany := make([]string, 65)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("https://app%d.example.com", i)
	}

	invalid := []struct {
		name string
		bp   AccessPointBrowserPolicy
	}{
		{"wildcard", AccessPointBrowserPolicy{AllowedOrigins: []string{"*"}}},
		{"wildcard_https", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://*.example.com"}}},
		{"non_loopback_http", AccessPointBrowserPolicy{AllowedOrigins: []string{"http://app.example.com"}}},
		{"non_literal_loopback_http", AccessPointBrowserPolicy{AllowedOrigins: []string{"http://127.0.0.2"}}},
		{"path", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://app.example.com/api"}}},
		{"trailing_slash", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://app.example.com/"}}},
		{"query", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://app.example.com?a=1"}}},
		{"fragment", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://app.example.com#x"}}},
		{"userinfo", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://user@app.example.com"}}},
		{"empty_port_colon", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://app.example.com:"}}},
		{"control_char", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://app.example.com\n"}}},
		{"uppercase_scheme", AccessPointBrowserPolicy{AllowedOrigins: []string{"HTTPS://app.example.com"}}},
		{"null_origin", AccessPointBrowserPolicy{AllowedOrigins: []string{"null"}}},
		{"duplicate", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://app.example.com", "https://app.example.com"}}},
		{"too_many_origins", AccessPointBrowserPolicy{AllowedOrigins: tooMany}},
		{"negative_max_age", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://app.example.com"}, MaxAgeSeconds: -1}},
		{"oversized_max_age", AccessPointBrowserPolicy{AllowedOrigins: []string{"https://app.example.com"}, MaxAgeSeconds: 86401}},
	}
	for _, tc := range invalid {
		if err := putSpec("bad-"+tc.name, &tc.bp); err == nil {
			t.Errorf("invalid case %s unexpectedly accepted: %+v", tc.name, tc.bp)
		}
	}
}

func TestAccessPointBrowserCORSMiddleware(t *testing.T) {
	f := newAPFixture(t)
	f.put(AccessPointKind, "web", AccessPoint{
		ID:          "web",
		CallerKinds: []string{CallerUser},
		Models:      []AccessPointModel{{Name: "chat-model", SurfaceRef: "chat", NativeModel: "chat-model"}},
		BrowserPolicy: &AccessPointBrowserPolicy{
			AllowedOrigins:   []string{"https://app.example.com", "http://localhost:5173"},
			AllowCredentials: true,
			MaxAgeSeconds:    600,
		},
	})
	f.put(AccessPointKind, "nocreds", AccessPoint{
		ID:          "nocreds",
		CallerKinds: []string{CallerUser},
		Models:      []AccessPointModel{{Name: "chat-model", SurfaceRef: "chat", NativeModel: "chat-model"}},
		BrowserPolicy: &AccessPointBrowserPolicy{
			AllowedOrigins: []string{"https://spa.example.com"},
		},
	})
	f.put(AccessPointKind, "plain", AccessPoint{
		ID:          "plain",
		CallerKinds: []string{CallerUser},
		Models:      []AccessPointModel{{Name: "chat-model", SurfaceRef: "chat", NativeModel: "chat-model"}},
	})

	// 1. Allowed preflight OPTIONS without auth returns 204 with exact Origin, Vary, max-age, and credentials.
	w := f.do(http.MethodOptions, "/ap/web/v1/chat/completions", "", "Origin", "https://app.example.com")
	if w.Code != http.StatusNoContent {
		t.Fatalf("allowed OPTIONS expected 204, got %d %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("expected exact Allow-Origin, got %q", got)
	}
	if got := w.Header().Get("Vary"); !strings.Contains(got, "Origin") {
		t.Fatalf("expected Vary: Origin, got %q", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("expected Allow-Credentials=true, got %q", got)
	}
	if got := w.Header().Get("Access-Control-Max-Age"); got != "600" {
		t.Fatalf("expected Max-Age=600, got %q", got)
	}
	allowHeaders := w.Header().Get("Access-Control-Allow-Headers")
	for _, want := range []string{"Authorization", "X-Goog-Api-Key", "Anthropic-Version", "X-AIPlex-Tags", "Traceparent"} {
		if !strings.Contains(allowHeaders, want) {
			t.Fatalf("expected Allow-Headers to contain %q, got %q", want, allowHeaders)
		}
	}
	exposeHeaders := w.Header().Get("Access-Control-Expose-Headers")
	for _, want := range []string{"X-Request-Id", "X-Aiplex-Request-Id", "X-Aiplex-Error-Code", "Retry-After", "ETag"} {
		if !strings.Contains(exposeHeaders, want) {
			t.Fatalf("expected Expose-Headers to contain %q, got %q", want, exposeHeaders)
		}
	}

	// Default MaxAgeSeconds=3600 and AllowCredentials omitted when false.
	wNoCreds := f.do(http.MethodOptions, "/ap/nocreds/v1/chat/completions", "", "Origin", "https://spa.example.com")
	if wNoCreds.Code != http.StatusNoContent || wNoCreds.Header().Get("Access-Control-Allow-Credentials") != "" || wNoCreds.Header().Get("Access-Control-Max-Age") != "3600" {
		t.Fatalf("unexpected nocreds preflight response: %d creds=%q max-age=%q", wNoCreds.Code, wNoCreds.Header().Get("Access-Control-Allow-Credentials"), wNoCreds.Header().Get("Access-Control-Max-Age"))
	}

	// 2. Disallowed origin, wrong case, duplicate Origin header, missing BrowserPolicy -> 403 and NO Allow-Origin.
	for _, tc := range []struct {
		name    string
		path    string
		origins []string
	}{
		{"disallowed_origin", "/ap/web/v1/chat/completions", []string{"https://evil.example.com"}},
		{"case_mismatch", "/ap/web/v1/chat/completions", []string{"https://APP.example.com"}},
		{"no_origin", "/ap/web/v1/chat/completions", nil},
		{"no_policy", "/ap/plain/v1/chat/completions", []string{"https://app.example.com"}},
		{"multi_origin_spoof", "/ap/web/v1/chat/completions", []string{"https://app.example.com", "https://evil.example.com"}},
	} {
		req := httptest.NewRequest(http.MethodOptions, tc.path, nil)
		for _, o := range tc.origins {
			req.Header.Add("Origin", o)
		}
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: expected 403, got %d %s", tc.name, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s: expected empty Allow-Origin, got %q", tc.name, rec.Header().Get("Access-Control-Allow-Origin"))
		}
		if !strings.Contains(rec.Header().Get("Vary"), "Origin") {
			t.Errorf("%s: expected Vary: Origin, got %q", tc.name, rec.Header().Get("Vary"))
		}
	}

	// 3. Non-OPTIONS with allowed Origin NEVER bypasses auth/admission, yet carries CORS headers.
	f.as(nil) // unauthenticated
	wUnauth := f.do(http.MethodPost, "/ap/web/v1/chat/completions", `{"model":"chat-model","messages":[{"role":"user","content":"hi"}]}`, "Origin", "https://app.example.com", "Content-Type", "application/json")
	if wUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("allowed Origin must still require auth on POST, got %d %s", wUnauth.Code, wUnauth.Body.String())
	}
	if wUnauth.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Fatalf("expected Allow-Origin on unauthenticated POST failure, got %q", wUnauth.Header().Get("Access-Control-Allow-Origin"))
	}

	// Authorized POST succeeds with exact Allow-Origin, and disallowed POST runs normally without Allow-Origin.
	f.as(apUser("alice"), "llm:surface:chat:*", "llm:model:chat-model")
	wAuth := f.do(http.MethodPost, "/ap/web/v1/chat/completions", `{"model":"chat-model","messages":[{"role":"user","content":"hi"}]}`, "Origin", "http://localhost:5173", "Content-Type", "application/json")
	if wAuth.Code != http.StatusOK || wAuth.Header().Get("Access-Control-Allow-Origin") != "http://localhost:5173" {
		t.Fatalf("authorized POST with allowed origin failed: %d allow=%q body=%s", wAuth.Code, wAuth.Header().Get("Access-Control-Allow-Origin"), wAuth.Body.String())
	}
	wBadPost := f.do(http.MethodPost, "/ap/web/v1/chat/completions", `{"model":"chat-model","messages":[{"role":"user","content":"hi"}]}`, "Origin", "https://evil.example.com", "Content-Type", "application/json")
	if wBadPost.Code != http.StatusOK || wBadPost.Header().Get("Access-Control-Allow-Origin") != "" || !strings.Contains(wBadPost.Header().Get("Vary"), "Origin") {
		t.Fatalf("unexpected disallowed-origin POST: %d allow=%q vary=%q", wBadPost.Code, wBadPost.Header().Get("Access-Control-Allow-Origin"), wBadPost.Header().Get("Vary"))
	}

	// 4. Multi-tenant strict unauthenticated OPTIONS never trusts spoofed X-Aiplex-Tenant header.
	mtStore := resources.NewMemoryStore()
	mtPolicy, err := auth.NewTenantPolicy("", "")
	if err != nil {
		t.Fatal(err)
	}
	mtAP, _ := json.Marshal(AccessPoint{
		ID:          "shared",
		CallerKinds: []string{CallerUser},
		Models:      []AccessPointModel{{Name: "m", SurfaceRef: "s", NativeModel: "m"}},
		BrowserPolicy: &AccessPointBrowserPolicy{
			AllowedOrigins: []string{"https://acme.example.com"},
		},
	})
	if _, err := mtStore.Put(context.Background(), resources.Record{TenantID: "acme", Kind: AccessPointKind, ID: "shared", Spec: mtAP}, 0); err != nil {
		t.Fatal(err)
	}
	mtHandler := &ConnectedHandler{
		Store:        mtStore,
		TenantPolicy: mtPolicy,
		Tenant: func(r *http.Request) (string, error) {
			return "", auth.ErrTenantRequired
		},
	}
	mtRouter := chi.NewRouter()
	mtHandler.MountAccessPointEndpoints(mtRouter)

	reqSpoof := httptest.NewRequest(http.MethodOptions, "/ap/shared/v1/chat/completions", nil)
	reqSpoof.Header.Set("Origin", "https://acme.example.com")
	reqSpoof.Header.Set("X-Aiplex-Tenant", "acme")
	wSpoof := httptest.NewRecorder()
	mtRouter.ServeHTTP(wSpoof, reqSpoof)
	if wSpoof.Code != http.StatusForbidden || wSpoof.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("multi-tenant unauthenticated preflight must fail closed despite X-Aiplex-Tenant, got %d allow=%q", wSpoof.Code, wSpoof.Header().Get("Access-Control-Allow-Origin"))
	}

	// 5. MCP AccessPointOptions.AllowedOrigins preflight compatibility on /mcp*.
	f.h.AccessPoint.AllowedOrigins = []string{"https://mcp-inspector.example"}
	wMCP := f.do(http.MethodOptions, "/ap/plain/mcp", "", "Origin", "https://mcp-inspector.example")
	if wMCP.Code != http.StatusNoContent || wMCP.Header().Get("Access-Control-Allow-Origin") != "https://mcp-inspector.example" {
		t.Fatalf("MCP OPTIONS preflight compatibility failed: %d allow=%q", wMCP.Code, wMCP.Header().Get("Access-Control-Allow-Origin"))
	}
}
