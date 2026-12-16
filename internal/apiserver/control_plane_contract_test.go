package apiserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/api"
)

// Exercise the real assembled router and the first-match authorization policy.
// This checks the deliberately published contract subset, not invented coverage
// of every administrative route. Describing an operation never grants access.
func TestControlPlaneContractMatchesMountedRoutesAndPolicy(t *testing.T) {
	raw, err := os.ReadFile("../../schemas/control-plane/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	server := newAuthzServer(t)
	mounted := map[string]bool{}
	for _, route := range walkRoutes(t, server.handler) {
		mounted[route.key()] = true
	}
	policy := api.RoutePolicyConfig{Rules: routeRules}
	seen := map[string]bool{}
	for path, methods := range document.Paths {
		for method, rawOperation := range methods {
			method = strings.ToUpper(method)
			if !slices.Contains([]string{http.MethodGet, http.MethodPut, http.MethodPost, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions}, method) {
				continue
			}
			var operation struct {
				ID                  string `json:"operationId"`
				Access              string `json:"x-aiplex-access"`
				TenantScoped        *bool  `json:"x-aiplex-tenant-scoped"`
				AllowBudgetAdjuster bool   `json:"x-aiplex-budget-adjuster"`
			}
			if err := json.Unmarshal(rawOperation, &operation); err != nil {
				t.Fatal(err)
			}
			if operation.ID == "" || seen[operation.ID] {
				t.Fatalf("empty or duplicate operation ID %q", operation.ID)
			}
			seen[operation.ID] = true
			t.Run(operation.ID, func(t *testing.T) {
				trimmed := strings.TrimSuffix(path, "/")
				wildcardTail := regexp.MustCompile(`/\{[^/]+\}$`).ReplaceAllString(trimmed, "/*")
				if !mounted[method+" "+trimmed] && !mounted[method+" "+wildcardTail] {
					t.Fatalf("contract operation is not mounted: %s %s", method, path)
				}
				requestPath := regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(path, "contract-fixture")
				pattern, found := api.MatchedRoutePattern(server.handler.(chi.Routes), httptest.NewRequest(method, requestPath, nil))
				if !found {
					t.Fatalf("contract URL does not dispatch: %s %s", method, path)
				}
				var matched bool
				for _, rule := range routeRules {
					if len(rule.Methods) > 0 && !slices.Contains(rule.Methods, method) {
						continue
					}
					if rule.Pattern == pattern || rule.Prefix && strings.HasPrefix(pattern, rule.Pattern) {
						matched = true
						break
					}
				}
				if !matched {
					t.Fatalf("operation relies on implicit fallback authorization: %s %s", method, path)
				}
				actual := policy.Lookup(method, pattern)
				if actual.AllowBudgetAdjuster != operation.AllowBudgetAdjuster {
					t.Fatalf("contract budget_adjuster=%v, mounted policy=%+v", operation.AllowBudgetAdjuster, actual)
				}
				if operation.TenantScoped == nil || actual.Access.String() != operation.Access || actual.TenantScoped != *operation.TenantScoped {
					t.Fatalf("contract access=%q tenant=%v, mounted policy=%+v", operation.Access, operation.TenantScoped, actual)
				}
			})
		}
	}
	if len(seen) == 0 {
		t.Fatal("empty control-plane operation inventory")
	}
	// Require full coverage of both public route families.
	described := map[string]bool{}
	for path, methods := range document.Paths {
		for method := range methods {
			described[strings.ToUpper(method)+" "+strings.TrimSuffix(path, "/")] = true
		}
	}
	for _, prefix := range []string{"/api/v1/fleet/", "/api/v1/sandboxes/"} {
		count := 0
		for _, route := range walkRoutes(t, server.handler) {
			if route.Method == http.MethodHead || route.Method == http.MethodOptions || !strings.HasPrefix(route.Pattern, prefix) {
				continue
			}
			count++
			if !described[route.key()] {
				t.Errorf("mounted route is not in the control-plane contract: %s", route.key())
			}
		}
		if count == 0 {
			t.Fatalf("no routes mounted under %s", prefix)
		}
	}
}
