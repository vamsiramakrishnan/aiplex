package apiserver

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/exportbundle"
)

// storedRoutes names, for every route that replaces or deletes something
// stored, the section or omission of an export bundle that accounts for it.
var storedRoutes = map[string]string{
	"/api/v1/network/profiles/{id}":           "network_profiles",
	"/api/v1/identity/oauth-profiles/{id}":    "oauth_profiles",
	"/api/v1/llm/surfaces/{id}":               "model_surfaces",
	"/api/v1/mcp/connections/{id}":            "tool_connections",
	"/api/v1/a2a/connections/{id}":            "agent_connections",
	"/api/v1/clients/destinations/{id}":       "client_destinations",
	"/api/v1/iam/native/bindings/{id}":        "agent_bindings",
	"/api/v1/clients/registrations/{id}":      "client_registrations",
	"/api/v1/network/deployment-intents/{id}": "deployment_intents",
	"/api/v1/access-points/{id}":              "access_points",
	"/api/v1/budgets/{id}":                    "budgets",
	"/api/v1/usage/prices/{id}":               "model_prices",
	"/api/v1/usage/discounts/{id}":            "contract_discounts",
	"/api/v1/usage/licensed-seats":            "licensed_seats",
	"/api/v1/usage/licensed-seats/{id}":       "licensed_seats",
	"/api/v1/policies/{id}":                   "access_policies",
	"/api/v1/hooks/policies/{id}":             "hook_policies",
	"/api/v1/alerts/webhooks/{id}":            "alert_webhooks",
	"/api/v1/iam/role-bindings/{id}":          "role_bindings",

	"/api/v1/agents/{clientId}":                                                     "agents",
	"/api/v1/agents/{clientId}/identities/{id}":                                     "agents",
	"/api/v1/budgets/{id}/adjustments":                                              "budget_adjustments",
	"/api/v1/budgets/{id}/adjustments/{adj_id}":                                     "budget_adjustments",
	"/api/v1/budgets/{id}/adjustments/{adj_prefix}/{adj_digest}":                    "budget_adjustments",
	"/api/v1/budgets/override-groups/{group}/adjustments":                           "budget_adjustments",
	"/api/v1/budgets/override-groups/{group}/adjustments/{adj_id}":                  "budget_adjustments",
	"/api/v1/budgets/override-groups/{group}/adjustments/{adj_prefix}/{adj_digest}": "budget_adjustments",
	"/api/v1/identity/oauth-profiles/{id}/session":                                  "credentials",
	"/api/v1/mcp/connections/{id}/authorization":                                    "credentials",
	"/api/v1/instances/{id}":                                                        "deployments",
	"/api/v1/fleet/devices/{id}":                                                    "fleet",
	"/api/v1/fleet/rings/{id}":                                                      "fleet",
	"/api/v1/fleet/rollouts/{id}":                                                   "fleet",
	"/api/v1/usage/licensed-roster/{roster_id}":                                     "licensed_rosters",
	"/api/v1/llm/providers/{provider}":                                              "llm_routes",
	"/api/v1/llm/routes/{modelId}":                                                  "llm_routes",
	"/api/v1/quota/organization/allocations/{tenant}":                               "organization_allocations",
	"/api/v1/sandboxes/policy":                                                      "sandbox_policy",
	"/api/v1/billing/price-mapping":                                                 "price_mapping",
	"/api/v1/a2a/connections/{id}/shares":                                           "sharing",
	"/api/v1/a2a/shared/{id}/shares":                                                "sharing",
	"/api/v1/memory/namespaces/{id}/shares":                                         "sharing",
	"/api/v1/skills/{id}/shares":                                                    "sharing",
	"/api/v1/a2a/connections/{id}/quarantine":                                       "skills_agents_memory",
	"/api/v1/a2a/shared/{id}/attest":                                                "skills_agents_memory",
	"/api/v1/a2a/shared/{id}/quarantine":                                            "skills_agents_memory",
	"/api/v1/memory/namespaces/{id}":                                                "skills_agents_memory",
	"/api/v1/memory/namespaces/{id}/entries/*":                                      "skills_agents_memory",
	"/api/v1/skills/{id}/attest":                                                    "skills_agents_memory",
	"/api/v1/skills/{id}/quarantine":                                                "skills_agents_memory",
	"/api/v1/tenants/{id}":                                                          "tenants",
	"/api/v1/identity/user-providers/{id}":                                          "user_identity_providers",
	"/auth/users/{userId}/scopes":                                                   "user_scopes",
}

// Something new to store must reach the export bundle or be named as left out.
func TestExportBundleAccountsForEverythingStored(t *testing.T) {
	names := slices.Clone(exportbundle.Sections)
	for _, o := range exportbundle.Omissions {
		names = append(names, o.Name)
	}
	mounted := map[string]bool{}
	for _, r := range walkRoutes(t, newAuthzServer(t).handler) {
		if r.Method != http.MethodPut && r.Method != http.MethodDelete {
			continue
		}
		// Calls passed on to a team's access point, a provider or OPA.
		if strings.HasPrefix(r.Pattern, "/ap/") || strings.HasPrefix(r.Pattern, "/internal/") ||
			strings.HasPrefix(r.Pattern, "/api/v1/llm/gateway/") || strings.HasPrefix(r.Pattern, "/api/v1/llm/native/") {
			continue
		}
		mounted[r.Pattern] = true
		if name := storedRoutes[r.Pattern]; !slices.Contains(names, name) {
			t.Errorf("%s stores something that aiplex export neither holds nor names. Add it to a section or to exportbundle.Omissions, and here", r.key())
		}
	}
	for pattern := range storedRoutes {
		if !mounted[pattern] {
			t.Errorf("%s is not a route any more", pattern)
		}
	}
}

// aiplex export needs the admin role and nothing else. It leaves out what the
// administrator of another tenant may not read because it applies to all.
func TestAdministratorsReadEveryExportedSection(t *testing.T) {
	s := newAuthzServer(t)
	for pattern, name := range storedRoutes {
		if !slices.Contains(exportbundle.Sections, name) || !strings.HasSuffix(pattern, "/{id}") {
			continue
		}
		for _, caller := range []authzCaller{callerAdmin, callerForeign} {
			w := httptest.NewRecorder()
			s.handler.ServeHTTP(w, authzRequest(http.MethodGet, strings.TrimSuffix(pattern, "/{id}"), string(caller), ""))
			shared := caller == callerForeign && name == "role_bindings"
			if shared && authzErrorCode(w.Body.Bytes()) == "DEPLOYMENT_SCOPE_REQUIRED" {
				continue
			}
			if shared || w.Code != http.StatusOK {
				t.Errorf("%s as %s: %d %s", name, caller, w.Code, w.Body)
			}
		}
	}
	// The grant still protects agent bindings from everyone else.
	for _, caller := range []authzCaller{callerDeployer, callerViewer, callerNoRole, callerAgent} {
		w := httptest.NewRecorder()
		s.handler.ServeHTTP(w, authzRequest(http.MethodGet, "/api/v1/iam/native/bindings", string(caller), ""))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", caller, w.Code, w.Body)
		}
	}
}
