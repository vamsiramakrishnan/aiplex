package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

type whoamiSnapshotVerifier struct{ calls int }

func (v *whoamiSnapshotVerifier) Verify(context.Context, string) (map[string]any, error) {
	v.calls++
	return map[string]any{"iss": "https://identity.example", "sub": "alice", "exp": time.Now().Add(time.Hour).Unix()}, nil
}

func TestWhoamiRetainsOneAuthoritySnapshot(t *testing.T) {
	for _, middleware := range []bool{true, false} {
		name := "middleware snapshot"
		if !middleware {
			name = "direct adapter fallback"
		}
		t.Run(name, func(t *testing.T) {
			store := registry.NewMemoryStore()
			principal := auth.CanonicalPrincipalID("https://identity.example", "people", "alice")
			if err := store.SetUserScopes(context.Background(), principal, []string{"aiplex:tenant:one"}); err != nil {
				t.Fatal(err)
			}
			verifier := &whoamiSnapshotVerifier{}
			validator := auth.NewWIFValidator(store, auth.WIFConfig{Verifier: verifier, WorkforcePoolID: "people", IsWorkforce: true})
			h := NewIAMHandler(store, validator)
			h.Tenant = func(r *http.Request) (string, error) {
				binding, err := TenantBindingFromContext(r.Context())
				return binding.ID, err
			}
			h.DeploymentScoped = func(r *http.Request) bool {
				tenant, err := h.Tenant(r)
				return err == nil && tenant == "one"
			}
			var endpoint http.Handler = http.HandlerFunc(h.ResolveIdentity)
			if middleware {
				endpoint = WIFAuthMode(validator, false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					// Rebind the trusted grant after ingress captured its coherent
					// snapshot but before whoami formats its response.
					if err := store.SetUserScopes(r.Context(), principal, []string{"aiplex:tenant:two"}); err != nil {
						t.Fatal(err)
					}
					h.ResolveIdentity(w, r)
				}))
			}
			policy, err := auth.NewTenantPolicy("", "")
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodGet, "/api/v1/iam/whoami", nil)
			r = r.WithContext(WithTenantPolicy(r.Context(), policy))
			r.Header.Set("Authorization", "Bearer test-verified-identity")
			w := httptest.NewRecorder()
			endpoint.ServeHTTP(w, r)
			var response models.ResolvedAccess
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil {
				t.Fatalf("whoami failed: %d %s", w.Code, w.Body)
			}
			if response.TenantID != "one" || len(response.Scopes) != 1 || response.Scopes[0] != "aiplex:tenant:one" || !response.DeploymentScoped || verifier.calls != 1 {
				t.Fatalf("whoami mixed authority snapshots: tenant=%q scopes=%v deployment=%v verifications=%d", response.TenantID, response.Scopes, response.DeploymentScoped, verifier.calls)
			}
		})
	}
}
