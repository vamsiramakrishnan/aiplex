package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestEnvoyAuthorizeAcceptsOriginalMethodsAndPrefixedPaths(t *testing.T) {
	// Ext-authz forwards the caller token. A separate shared secret must not
	// compete for that same Authorization header, even if an older deployment
	// still sets this otherwise-unused environment variable.
	t.Setenv("ENVOY_AUTHZ_TOKEN", "obsolete-independent-secret")
	s := newAuthzServer(t)
	if _, err := s.resources.Put(context.Background(), resources.Record{TenantID: authzHomeTenant, Kind: api.AccessPointKind, ID: "kept", Spec: json.RawMessage(`{"id":"kept"}`)}, 0); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ method, path, header string }{
		{http.MethodGet, "/internal/envoy/authorize", "Authorization"},
		{http.MethodPost, "/internal/envoy/authorize", "Authorization"},
		{http.MethodPost, "/internal/envoy/authorize/ap/engineering/v1/messages", "Authorization"},
		{http.MethodGet, "/internal/envoy/authorize/ap/engineering/v1/models", "Authorization"},
		{http.MethodDelete, "/internal/envoy/authorize/api/v1/access-points/kept", "Authorization"},
		{http.MethodPatch, "/internal/envoy/authorize/ap/engineering/v1beta/cachedContents/cached-1", "Authorization"},
		{http.MethodPost, "/internal/envoy/authorize/ap/engineering/v1/messages", "X-Api-Key"},
		{http.MethodPost, "/internal/envoy/authorize/ap/engineering/v1beta/models/model:generateContent", "X-Goog-Api-Key"},
		{http.MethodPost, "/internal/envoy/authorize/ap/engineering/openai/v1/chat/completions", "Api-Key"},
	} {
		t.Run(tc.method+" "+tc.path+" "+tc.header, func(t *testing.T) {
			r := authzRequest(tc.method, tc.path, "", "")
			value := string(callerNoRole)
			if tc.header == "Authorization" {
				value = "Bearer " + value
			}
			r.Header.Set(tc.header, value)
			r.Header.Set("X-Jwt-Sub", "spoofed-principal")
			r.Header.Set("X-Aiplex-Tenant", "spoofed-tenant")
			w := httptest.NewRecorder()
			s.handler.ServeHTTP(w, r)
			var result struct {
				Allowed     bool   `json:"allowed"`
				PrincipalID string `json:"principal_id"`
				TenantID    string `json:"tenant_id"`
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || !result.Allowed || result.PrincipalID == "" || result.PrincipalID == "spoofed-principal" || result.TenantID != authzHomeTenant || w.Header().Get("X-Aiplex-Tenant") != authzHomeTenant {
				t.Fatalf("identity-only ext_authz failed: %d %s", w.Code, w.Body.String())
			}
		})
	}
	if _, err := s.resources.Get(context.Background(), authzHomeTenant, api.AccessPointKind, "kept"); err != nil {
		t.Fatalf("authorization route executed its original DELETE suffix: %v", err)
	}
}

func TestEnvoyAuthorizeRefusesMissingAmbiguousAndWrongWireCredentials(t *testing.T) {
	s := newAuthzServer(t)
	const prefix = "/internal/envoy/authorize"
	for _, tc := range []struct {
		name, path string
		headers    http.Header
	}{
		{"missing", prefix + "/ap/engineering/v1/messages", nil},
		{"invalid", prefix + "/ap/engineering/v1/messages", http.Header{"Authorization": {"Bearer rejected"}}},
		{"duplicate bearer", prefix + "/ap/engineering/v1/messages", http.Header{"Authorization": {"Bearer no-role", "Bearer no-role"}}},
		{"conflicting native key", prefix + "/ap/engineering/v1/messages", http.Header{"Authorization": {"Bearer no-role"}, "X-Api-Key": {"other"}}},
		{"wrong native wire", prefix + "/ap/engineering/v1/messages", http.Header{"X-Goog-Api-Key": {"no-role"}}},
		{"native key on operator route", prefix + "/api/v1/instances", http.Header{"X-Api-Key": {"no-role"}}},
		{"query key", prefix + "/ap/engineering/v1beta/models/model:generateContent?key=secret", http.Header{"Authorization": {"Bearer no-role"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := authzRequest(http.MethodPost, tc.path, "", "")
			if tc.headers != nil {
				r.Header = tc.headers
			}
			w := httptest.NewRecorder()
			s.handler.ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized || w.Header().Get("X-Jwt-Sub") != "" {
				t.Fatalf("invalid credential admitted: %d %s", w.Code, w.Body.String())
			}
		})
	}
}
