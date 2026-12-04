package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

func TestTenantContextPinsOperatorPolicyAcrossSurfaces(t *testing.T) {
	policy, err := auth.NewTenantPolicy("home", "corp.example=division")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIPLEX_DOMAIN_TENANT_MAP", "corp.example=changed")
	access := &models.ResolvedAccess{Identity: models.WIFIdentity{IsWorkforce: true, Domain: "corp.example"}}
	ctx := context.WithValue(WithTenantPolicy(context.Background(), policy), keyWIFAccess, access)
	r := httptest.NewRequest(http.MethodPost, "/ap/team/v1/chat/completions?tenant=attacker", strings.NewReader(`{"tenant_id":"attacker"}`)).WithContext(ctx)
	r.Header.Set("X-Aiplex-Tenant", "attacker")
	r.Header.Set("X-Tenant-Id", "attacker")
	binding, err := TenantBindingFromContext(r.Context())
	if err != nil || binding.ID != "division" || binding.Source != auth.TenantSourceDomain {
		t.Fatalf("pinned tenant policy was overridden: %+v %v", binding, err)
	}
	tenant, crossTenant, err := TenantFromContext(r.Context())
	if err != nil || crossTenant || tenant != binding.ID {
		t.Fatalf("runs/execution tenant selection diverged: %q %v %v", tenant, crossTenant, err)
	}
}

func TestTenantContextHomeRequiresVerifiedAccessOrExplicitDevelopment(t *testing.T) {
	policy, err := auth.NewTenantPolicy("home", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithTenantPolicy(context.Background(), policy)
	if _, err := TenantBindingFromContext(ctx); !errors.Is(err, auth.ErrTenantRequired) {
		t.Fatalf("anonymous production selected home: %v", err)
	}
	for _, allowed := range []context.Context{
		context.WithValue(ctx, keyDevelopment, true),
		context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{}),
	} {
		binding, err := TenantBindingFromContext(allowed)
		if err != nil || binding.ID != "home" || binding.Source != auth.TenantSourceHome {
			t.Fatalf("explicit home fallback rejected: %+v %v", binding, err)
		}
	}
}
