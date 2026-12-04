package auth

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

// A group's bare label is not a global identity: dynamically configured user
// providers are separate identity domains even with zero or one static source.
func TestFederatedGroupsRequireIssuerAndPoolBinding(t *testing.T) {
	f := newUserFixture(t)
	token := f.token(t, nil)
	for _, staticSources := range []int{0, 1, 2} {
		for _, binding := range []struct {
			name     string
			provider string
			pool     string
			allowed  bool
		}{
			{name: "bare group"},
			{name: "issuer only", provider: userIssuer},
			{name: "pool only", pool: UserFederationPoolID("tenant-a")},
			{name: "matching domain", provider: userIssuer, pool: UserFederationPoolID("tenant-a"), allowed: true},
			{name: "different issuer", provider: "https://other.test", pool: UserFederationPoolID("tenant-a")},
			{name: "different tenant pool", provider: userIssuer, pool: UserFederationPoolID("tenant-b")},
		} {
			t.Run(fmt.Sprintf("%d static/%s", staticSources, binding.name), func(t *testing.T) {
				ctx := context.Background()
				store := registry.NewMemoryStore()
				if err := store.PutRoleBinding(ctx, &models.RoleBinding{ID: "admins", Group: "admins", Role: models.RoleAdmin, Provider: binding.provider, PoolID: binding.pool, Scopes: []string{"llm:model:private"}}); err != nil {
					t.Fatal(err)
				}
				var sources []IdentitySource
				for i := 0; i < staticSources; i++ {
					sources = append(sources, IdentitySource{Issuer: fmt.Sprintf("https://static-%d.test", i), Audience: "static-api", PoolID: fmt.Sprintf("static-%d", i), Verifier: staticStub{}})
				}
				v := NewWIFValidator(store, WIFConfig{Sources: sources}).WithUserFederation(f.users)
				identity, err := v.ExtractIdentity(bearer(token))
				if err != nil {
					t.Fatal(err)
				}
				// Rejecting an ambiguous group binding must not discard an explicit
				// grant tied to this exact canonical principal.
				if err := store.SetUserScopes(ctx, identity.PrincipalID, []string{"mcp:tools:manual"}); err != nil {
					t.Fatal(err)
				}
				access, err := v.SyncUserScopes(ctx, identity)
				if err != nil {
					t.Fatal(err)
				}
				wantScopes := []string{"mcp:tools:manual"}
				if binding.allowed {
					wantScopes = []string{"llm:model:private", "mcp:tools:manual"}
					if !reflect.DeepEqual(access.Roles, []models.IAMRole{models.RoleAdmin}) || !reflect.DeepEqual(access.MatchedBindings, []string{"admins"}) {
						t.Fatalf("matching binding denied: %+v", access)
					}
				} else if len(access.Roles) != 0 || len(access.MatchedBindings) != 0 {
					t.Fatalf("group label crossed identity domains: roles=%v bindings=%v", access.Roles, access.MatchedBindings)
				}
				if !reflect.DeepEqual(access.Scopes, wantScopes) {
					t.Fatalf("scopes=%v, want %v", access.Scopes, wantScopes)
				}
			})
		}
	}
}

func TestSingleSourceUnscopedBindingsRemainCompatibleWithoutFederation(t *testing.T) {
	store := &bindingStore{bindings: []models.RoleBinding{{ID: "admins", Group: "admins", Role: models.RoleAdmin}}}
	identity := &models.WIFIdentity{Subject: "u", Provider: "https://static.test", PoolID: "static", Groups: []string{"admins"}}
	v := NewWIFValidator(store, WIFConfig{Sources: []IdentitySource{{Issuer: identity.Provider, PoolID: identity.PoolID, Verifier: staticStub{}}}})
	access, err := v.ResolveAccess(context.Background(), identity)
	if err != nil || !reflect.DeepEqual(access.Roles, []models.IAMRole{models.RoleAdmin}) {
		t.Fatalf("single-source compatibility: %+v, %v", access, err)
	}
}
