package apiserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/config"
)

// Drive production middleware and wiring, including the administrator's recovery
// path. The missing surface distinguishes lifecycle admission from later routing.
func TestTenantAuthorityRegistrationSuspensionAndRecovery(t *testing.T) {
	for _, required := range []bool{false, true} {
		name := "home-compatibility"
		if required {
			name = "registered-home-required"
		}
		t.Run(name, func(t *testing.T) {
			s := newAuthzServer(t, func(cfg *config.Config) { cfg.RequireRegisteredTenant = required })
			call := func(method, path, token, body, etag string) *httptest.ResponseRecorder {
				r := authzRequest(method, path, token, body)
				if etag != "" {
					r.Header.Set("If-Match", etag)
				}
				w := httptest.NewRecorder()
				s.handler.ServeHTTP(w, r)
				return w
			}
			assert := func(w *httptest.ResponseRecorder, status int, code string) {
				t.Helper()
				if w.Code != status || code != "" && !strings.Contains(w.Body.String(), code) {
					t.Fatalf("want %d %s, got %d %s", status, code, w.Code, w.Body.String())
				}
			}
			const invoke = "/api/v1/llm/native/missing/v1/models/model:generateContent"
			initial := call(http.MethodPost, invoke, "admin", `{}`, "")
			if required {
				assert(initial, http.StatusForbidden, "TENANT_NOT_REGISTERED")
			} else {
				assert(initial, http.StatusNotFound, "")
			}
			// A foreign grant cannot inherit the home tenant's missing-record exception.
			assert(call(http.MethodPost, invoke, "foreign-admin", `{}`, ""), http.StatusForbidden, "TENANT_NOT_REGISTERED")
			const directory = "/api/v1/tenants/tenant"
			created := call(http.MethodPut, directory, "admin", `{"status":"active"}`, "")
			assert(created, http.StatusOK, "")
			assert(call(http.MethodPost, invoke, "admin", `{}`, ""), http.StatusNotFound, "")
			suspended := call(http.MethodPut, directory, "admin", `{"status":"suspended"}`, created.Header().Get("ETag"))
			assert(suspended, http.StatusOK, "")
			assert(call(http.MethodPost, invoke, "admin", `{}`, ""), http.StatusForbidden, "TENANT_SUSPENDED")
			assert(call(http.MethodGet, "/api/v1/tenant", "admin", "", ""), http.StatusOK, "suspended")
			assert(call(http.MethodDelete, directory, "admin", "", suspended.Header().Get("ETag")), http.StatusConflict, "HOME_TENANT_PROTECTED")
			reactivated := call(http.MethodPut, directory, "admin", `{"status":"active"}`, suspended.Header().Get("ETag"))
			assert(reactivated, http.StatusOK, "")
			assert(call(http.MethodPost, invoke, "admin", `{}`, ""), http.StatusNotFound, "")
		})
	}
}
