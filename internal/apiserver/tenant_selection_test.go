package apiserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

func TestTenantSelectionAgreesAcrossAuthenticatedSurfaces(t *testing.T) {
	s := newRunsTenantServer(t)
	s.put(t, tenants.PlatformNamespace, tenants.Kind, runsTenantB, `{"id":"`+runsTenantB+`","status":"active"}`)
	for _, tenant := range []string{runsTenantA, runsTenantB} {
		id := "point-" + tenant
		s.put(t, tenant, "access-point", id, `{"id":"`+id+`","caller_kinds":["user"]}`)
	}
	for _, tc := range []struct{ name, token, tenant string }{
		{"home fallback", rtNone, runsTenantA},
		{"explicit home", rtA, runsTenantA},
		{"mapped home", rtDomA, runsTenantA},
		{"explicit foreign", rtB, runsTenantB},
		{"mapped foreign", rtDomB, runsTenantB},
		{"grant wins over foreign domain", "group.rt-a@b.example", runsTenantA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			whoami := s.do(t, http.MethodGet, "/api/v1/iam/whoami", tc.token, "")
			var access models.ResolvedAccess
			if whoami.Code != http.StatusOK || json.Unmarshal(whoami.Body.Bytes(), &access) != nil || access.TenantID != tc.tenant || access.DeploymentScoped != (tc.tenant == runsTenantA) {
				t.Fatalf("whoami tenant selection: %d %s", whoami.Code, whoami.Body)
			}
			tenant := s.do2(hostileRunsRequest(http.MethodGet, "/api/v1/tenant", tc.token, "attacker"))
			var current struct {
				Tenant struct {
					ID string `json:"id"`
				} `json:"tenant"`
			}
			if tenant.Code != http.StatusOK || json.Unmarshal(tenant.Body.Bytes(), &current) != nil || current.Tenant.ID != tc.tenant {
				t.Fatalf("current tenant selection: %d %s", tenant.Code, tenant.Body)
			}
			authz := s.do2(hostileRunsRequest(http.MethodGet, "/internal/envoy/authorize/ap/team/v1/models", tc.token, "attacker"))
			var edge struct {
				TenantID string `json:"tenant_id"`
			}
			if authz.Code != http.StatusOK || json.Unmarshal(authz.Body.Bytes(), &edge) != nil || edge.TenantID != tc.tenant || authz.Header().Get("X-Aiplex-Tenant") != tc.tenant {
				t.Fatalf("edge tenant selection: %d %s", authz.Code, authz.Body)
			}
			points := s.do2(hostileRunsRequest(http.MethodGet, "/api/v1/access-points", tc.token, "attacker"))
			otherTenant := runsTenantB
			if tc.tenant == runsTenantB {
				otherTenant = runsTenantA
			}
			if points.Code != http.StatusOK || !strings.Contains(points.Body.String(), `"point-`+tc.tenant+`"`) || strings.Contains(points.Body.String(), `"point-`+otherTenant+`"`) {
				t.Fatalf("access point partition selection: %d %s", points.Code, points.Body)
			}
		})
	}
}
