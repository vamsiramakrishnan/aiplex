package apiserver

import (
	"net/http"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
)

const clientVerificationRoute = "/api/v1/clients/registrations/{id}/verification"

func TestClientVerificationRoutePolicy(t *testing.T) {
	rule := api.RoutePolicyConfig{Rules: routeRules}.Lookup(http.MethodPost, clientVerificationRoute)
	if rule.Access != api.RouteOperator || !rule.TenantScoped {
		t.Errorf("access %v, tenant scoped %v; want operator and tenant scoped", rule.Access, rule.TenantScoped)
	}
	if rule.Pattern != clientVerificationRoute || rule.Prefix {
		t.Errorf("rule %q (prefix %v); want the exact route", rule.Pattern, rule.Prefix)
	}
}

func TestClientVerificationRouteMounted(t *testing.T) {
	server := newAuthzServer(t)
	mounted := false
	for _, route := range walkRoutes(t, server.handler) {
		mounted = mounted || route.key() == "POST "+clientVerificationRoute
	}
	if !mounted {
		t.Fatalf("POST %s is not mounted", clientVerificationRoute)
	}
	// Without a usage ledger the handler answers 503 before it looks for the
	// registration, so 404 shows the server gave it one.
	rec := server.do(t, http.MethodPost, "/api/v1/clients/registrations/missing/verification",
		string(callerAdmin), `{"request_id":"req-1","registration_revision":1}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", rec.Code, rec.Body)
	}
}
