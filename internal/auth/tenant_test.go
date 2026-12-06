package auth

import (
	"errors"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

func TestTenantPolicyPrecedenceAndTrust(t *testing.T) {
	policy, err := NewTenantPolicy("home", "corp.example=division,corp.example=division,amb.example=one,amb.example=two")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		access    *models.ResolvedAccess
		id        string
		source    TenantSource
		wantError error
	}{
		{name: "unauthenticated cannot inherit home", wantError: ErrTenantRequired},
		{name: "verified default", access: &models.ResolvedAccess{}, id: "home", source: TenantSourceHome},
		{name: "workforce domain", access: &models.ResolvedAccess{Identity: models.WIFIdentity{IsWorkforce: true, Domain: "corp.example"}}, id: "division", source: TenantSourceDomain},
		{name: "workload domain cannot select tenant", access: &models.ResolvedAccess{Identity: models.WIFIdentity{Domain: "corp.example"}}, id: "home", source: TenantSourceHome},
		{name: "explicit grant wins", access: &models.ResolvedAccess{Identity: models.WIFIdentity{IsWorkforce: true, Domain: "amb.example"}, Scopes: []string{"aiplex:tenant:selected", "aiplex:tenant:selected"}}, id: "selected", source: TenantSourceGrant},
		{name: "ambiguous domain", access: &models.ResolvedAccess{Identity: models.WIFIdentity{IsWorkforce: true, Domain: "amb.example"}}, wantError: ErrAmbiguousTenant},
		{name: "ambiguous grants", access: &models.ResolvedAccess{Scopes: []string{"aiplex:tenant:one", "aiplex:tenant:two", "aiplex:runs:read:cross_tenant"}}, wantError: ErrAmbiguousTenant},
		{name: "reverse ambiguous grants", access: &models.ResolvedAccess{Scopes: []string{"aiplex:tenant:two", "aiplex:tenant:one"}}, wantError: ErrAmbiguousTenant},
		{name: "agent federation pool selects tenant", access: &models.ResolvedAccess{Identity: models.WIFIdentity{PoolID: FederationPoolID("acme")}}, id: "acme", source: TenantSourceFederation},
		{name: "user federation pool selects tenant", access: &models.ResolvedAccess{Identity: models.WIFIdentity{PoolID: UserFederationPoolID("beta"), IsWorkforce: true}}, id: "beta", source: TenantSourceFederation},
		{name: "invalid federation pool falls back to home", access: &models.ResolvedAccess{Identity: models.WIFIdentity{PoolID: "agent-federation/__platform__"}}, id: "home", source: TenantSourceHome},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binding, err := policy.Resolve(tc.access)
			if !errors.Is(err, tc.wantError) || binding.ID != tc.id || binding.Source != tc.source {
				t.Fatalf("binding=%+v err=%v; want id=%q source=%q err=%v", binding, err, tc.id, tc.source, tc.wantError)
			}
		})
	}
}

func TestTenantPolicyRejectsMalformedGrantsWithoutFallback(t *testing.T) {
	policy, err := NewTenantPolicy("home", "corp.example=division")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", " ", "division ", "Division", "*", "../division", "__platform__", "division:other", "division/other"} {
		t.Run(id, func(t *testing.T) {
			binding, err := policy.Resolve(&models.ResolvedAccess{Identity: models.WIFIdentity{IsWorkforce: true, Domain: "corp.example"}, Scopes: []string{"aiplex:tenant:" + id}})
			if !errors.Is(err, ErrInvalidTenant) || binding.ID != "" {
				t.Fatalf("malformed grant fell through to a default: binding=%+v err=%v", binding, err)
			}
		})
	}
}

func TestTenantPolicyValidatesOperatorConfiguration(t *testing.T) {
	for _, tc := range []struct{ home, domains string }{
		{"tenant ", ""}, {"__platform__", ""}, {"home", "corp.example"},
		{"home", "corp.example=UPPER"}, {"home", "=tenant"}, {"home", "corp.example=one=two"},
	} {
		if _, err := NewTenantPolicy(tc.home, tc.domains); !errors.Is(err, ErrInvalidTenant) {
			t.Fatalf("accepted invalid operator policy: %+v err=%v", tc, err)
		}
	}
	policy, err := NewTenantPolicy("", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.Resolve(&models.ResolvedAccess{}); !errors.Is(err, ErrTenantRequired) {
		t.Fatalf("tenantless identity acquired an implicit tenant: %v", err)
	}
}
