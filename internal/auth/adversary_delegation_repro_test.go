package auth

import (
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

type adversaryAuthStore struct {
	bindings []models.RoleBinding
	manual   map[string][]string
	agents   map[string]*models.Agent
}

func (s *adversaryAuthStore) ListRoleBindings(context.Context) ([]models.RoleBinding, error) {
	return append([]models.RoleBinding(nil), s.bindings...), nil
}

func (s *adversaryAuthStore) GetUserScopes(_ context.Context, principalID string) ([]string, error) {
	return append([]string(nil), s.manual[principalID]...), nil
}

func (s *adversaryAuthStore) GetAgent(_ context.Context, clientID string) (*models.Agent, error) {
	if ag, ok := s.agents[clientID]; ok {
		cp := *ag
		return &cp, nil
	}
	return nil, nil
}

func (s *adversaryAuthStore) ListAgents(context.Context) ([]models.Agent, error) {
	out := make([]models.Agent, 0, len(s.agents))
	for _, ag := range s.agents {
		out = append(out, *ag)
	}
	return out, nil
}

type staticClaimsVerifier map[string]any

func (v staticClaimsVerifier) Verify(context.Context, string) (map[string]any, error) {
	return map[string]any(v), nil
}

// Repro 1: A delegated agent (even a SUSPENDED one!) acting on behalf of a human
// administrator inherits access.Roles == [admin], granting IsAdmin: true in
// sharingCaller and admitting the untrusted agent to RouteAdmin / Attest endpoints.
func TestAdversary_DelegatedAgentInheritsAdminRolesEvenWhenSuspended(t *testing.T) {
	store := &adversaryAuthStore{
		bindings: []models.RoleBinding{{
			ID:    "rb-admin",
			Group: "platform-admins",
			Role:  models.RoleAdmin,
		}},
		agents: map[string]*models.Agent{
			"untrusted-bot": {
				ClientID:      "untrusted-bot",
				Status:        "suspended",
				AllowedScopes: []string{"llm:model:haiku"},
			},
		},
	}
	v := NewWIFValidator(store, WIFConfig{
		WorkforcePoolID: "people",
		IsWorkforce:     true,
		TrustedIssuers:  []string{"https://idp.example"},
	})
	identity := &models.WIFIdentity{
		Provider:     "https://idp.example",
		PoolID:       "people",
		Subject:      "alice",
		PrincipalID:  CanonicalPrincipalID("https://idp.example", "people", "alice"),
		IsWorkforce:  true,
		Groups:       []string{"platform-admins"},
		GroupsKnown:  true,
		ActorSubject: "untrusted-bot",
		ActorID:      CanonicalPrincipalID("https://idp.example", "people", "untrusted-bot"),
	}
	access, err := v.SyncUserScopes(context.Background(), identity)
	if err != nil {
		t.Fatalf("SyncUserScopes error: %v", err)
	}
	if len(access.Roles) != 0 {
		t.Fatalf("EXPECTED delegated/suspended agent ActorID=%q to hold 0 operator roles; OBSERVED Roles=%v", identity.ActorSubject, access.Roles)
	}
}

// Repro 2: Registering an agent with AllowedScopes: [] (zero capabilities, which
// consent.go and auth.go treat as allowing NO scopes) fails OPEN in SyncUserScopes
// and returns 100% of the delegating user's scopes.
func TestAdversary_DelegatedAgentWithEmptyAllowedScopesFailsOpen(t *testing.T) {
	alicePrincipal := CanonicalPrincipalID("https://idp.example", "people", "alice")
	store := &adversaryAuthStore{
		manual: map[string][]string{
			alicePrincipal: {"llm:model:*", "mcp:tools:*", "aiplex:tenant:acme"},
		},
		agents: map[string]*models.Agent{
			"zero-scope-bot": {
				ClientID:      "zero-scope-bot",
				Status:        "active",
				AllowedScopes: []string{},
			},
		},
	}
	v := NewWIFValidator(store, WIFConfig{
		WorkforcePoolID: "people",
		IsWorkforce:     true,
		TrustedIssuers:  []string{"https://idp.example"},
	})
	identity := &models.WIFIdentity{
		Provider:     "https://idp.example",
		PoolID:       "people",
		Subject:      "alice",
		PrincipalID:  alicePrincipal,
		IsWorkforce:  true,
		GroupsKnown:  true,
		ActorSubject: "zero-scope-bot",
		ActorID:      CanonicalPrincipalID("https://idp.example", "people", "zero-scope-bot"),
	}
	access, err := v.SyncUserScopes(context.Background(), identity)
	if err != nil {
		t.Fatalf("SyncUserScopes error: %v", err)
	}
	if slices.Contains(access.Scopes, "llm:model:*") || slices.Contains(access.Scopes, "mcp:tools:*") {
		t.Fatalf("EXPECTED AllowedScopes=[] agent ceiling to strip capability scopes; OBSERVED Scopes=%v", access.Scopes)
	}
}

// Repro 3: IntersectScopePatterns injects aiplex:tenant:<other> from the agent's
// AllowedScopes ceiling when the user holds aiplex:* (default admin role scope),
// hijacking or breaking tenant resolution.
func TestAdversary_IntersectScopePatterns_TenancyScopeInjectionFromAgentCeiling(t *testing.T) {
	userScopes := []string{"aiplex:*", "llm:model:*"}
	agentCeiling := []string{"aiplex:tenant:foreign-tenant", "llm:model:gpt-4o"}

	got := IntersectScopePatterns(userScopes, agentCeiling)
	if slices.Contains(got, "aiplex:tenant:foreign-tenant") {
		t.Fatalf("EXPECTED IntersectScopePatterns never to inject aiplex:tenant:* from agent ceiling; OBSERVED %v", got)
	}
}

// Repro 4: ExtractIdentity sets GroupsKnown=false on Entra overage tokens
// ("hasgroups": true), yet resolveBindings still grants RoleAdmin from the
// unverified partial groups slice.
func TestAdversary_ResolveBindings_GrantsAdminWhenGroupsKnownFalse(t *testing.T) {
	store := &adversaryAuthStore{
		bindings: []models.RoleBinding{{
			ID:    "rb-admin",
			Group: "platform-admins",
			Role:  models.RoleAdmin,
		}},
	}
	v := NewWIFValidator(store, WIFConfig{
		WorkforcePoolID: "people",
		IsWorkforce:     true,
		TrustedIssuers:  []string{"https://idp.example"},
		Verifier: staticClaimsVerifier{
			"iss":       "https://idp.example",
			"sub":       "alice",
			"groups":    []any{"platform-admins"},
			"hasgroups": true, // Entra group overage marker -> GroupsValid=false
		},
	})
	req := httptest.NewRequest("GET", "/api/v1/skills", nil)
	req.Header.Set("Authorization", "Bearer header.payload.sig")

	identity, err := v.ExtractIdentity(req)
	if err != nil {
		t.Fatalf("ExtractIdentity error: %v", err)
	}
	if identity.HasKnownGroups() {
		t.Fatalf("precondition failed: expected GroupsKnown=false on overage token")
	}
	access, err := v.SyncUserScopes(context.Background(), identity)
	if err != nil {
		t.Fatalf("SyncUserScopes error: %v", err)
	}
	if len(access.Roles) != 0 {
		t.Fatalf("EXPECTED 0 roles when identity.HasKnownGroups()==false; OBSERVED Roles=%v", access.Roles)
	}
}

// Repro 5: Deleting an agent (or presenting an unregistered ActorID where LookupDelegatedAgent
// returns nil) fails OPEN in SyncUserScopes — revoking/deleting a restricted agent ESCALATES
// its live delegated tokens to 100% of the delegating user's scopes!
func TestAdversary_DeletedDelegatedAgentFailsOpenEscalatingScopes(t *testing.T) {
	alicePrincipal := CanonicalPrincipalID("https://idp.example", "people", "alice")
	store := &adversaryAuthStore{
		manual: map[string][]string{
			alicePrincipal: {"llm:model:*", "mcp:tools:*", "a2a:agent:*"},
		},
		agents: map[string]*models.Agent{
			"narrow-bot": {
				ClientID:      "narrow-bot",
				Status:        "active",
				AllowedScopes: []string{"llm:model:cheap-haiku"},
			},
		},
	}
	v := NewWIFValidator(store, WIFConfig{
		WorkforcePoolID: "people",
		IsWorkforce:     true,
		TrustedIssuers:  []string{"https://idp.example"},
	})
	identity := &models.WIFIdentity{
		Provider:     "https://idp.example",
		PoolID:       "people",
		Subject:      "alice",
		PrincipalID:  alicePrincipal,
		IsWorkforce:  true,
		GroupsKnown:  true,
		ActorSubject: "narrow-bot",
		ActorID:      CanonicalPrincipalID("https://idp.example", "people", "narrow-bot"),
	}

	// Admin deletes "narrow-bot" to revoke it:
	delete(store.agents, "narrow-bot")

	afterDelete, err := v.SyncUserScopes(context.Background(), identity)
	if err != nil {
		t.Fatalf("SyncUserScopes: %v", err)
	}
	if slices.Contains(afterDelete.Scopes, "mcp:tools:*") || slices.Contains(afterDelete.Scopes, "a2a:agent:*") {
		t.Fatalf("EXPECTED deleted/unregistered ActorID=%q to receive 0 capability scopes (not escalate!); OBSERVED Scopes=%v", identity.ActorSubject, afterDelete.Scopes)
	}
}

type failingAgentAuthStore struct {
	*adversaryAuthStore
	getErr error
}

func (s *failingAgentAuthStore) GetAgent(context.Context, string) (*models.Agent, error) {
	return nil, s.getErr
}

func TestDelegatedWorkloadActorAndStoreErrorFailClosed(t *testing.T) {
	ctx := context.Background()
	userPrincipal := CanonicalPrincipalID("https://idp.example", "machines", "svc-user")
	store := &adversaryAuthStore{
		bindings: []models.RoleBinding{{
			ID:       "rb-admin",
			Group:    "platform-admins",
			Provider: "https://idp.example",
			PoolID:   "machines",
			Role:     models.RoleAdmin,
			Scopes:   []string{"mcp:tools:*"},
		}},
		manual: map[string][]string{
			userPrincipal: {"llm:model:mock-gpt"},
		},
	}
	v := NewWIFValidator(store, WIFConfig{
		WorkloadPoolID: "machines",
		IsWorkforce:    false,
		TrustedIssuers: []string{"https://idp.example"},
	})
	identity := &models.WIFIdentity{
		Provider:     "https://idp.example",
		PoolID:       "machines",
		Subject:      "svc-user",
		PrincipalID:  userPrincipal,
		IsWorkforce:  false,
		Groups:       []string{"platform-admins"},
		GroupsKnown:  true,
		ActorSubject: "unregistered-workload-actor",
		ActorID:      CanonicalPrincipalID("https://idp.example", "machines", "unregistered-workload-actor"),
	}

	resolved, err := v.ResolveAccess(ctx, identity)
	if err != nil {
		t.Fatalf("ResolveAccess: %v", err)
	}
	if len(resolved.Roles) != 0 {
		t.Fatalf("ResolveAccess preserved Roles %v on delegated identity", resolved.Roles)
	}

	access, err := v.SyncUserScopes(ctx, identity)
	if err != nil {
		t.Fatalf("SyncUserScopes: %v", err)
	}
	if len(access.Roles) != 0 {
		t.Fatalf("SyncUserScopes preserved Roles %v on delegated workload identity", access.Roles)
	}
	if len(access.Scopes) != 0 {
		t.Fatalf("unregistered delegated workload actor retained scopes %v", access.Scopes)
	}

	storeErr := errors.New("agent store down")
	failingValidator := NewWIFValidator(&failingAgentAuthStore{adversaryAuthStore: store, getErr: storeErr}, WIFConfig{
		WorkloadPoolID: "machines",
		IsWorkforce:    false,
		TrustedIssuers: []string{"https://idp.example"},
	})
	if _, err := failingValidator.SyncUserScopes(ctx, identity); !errors.Is(err, storeErr) {
		t.Fatalf("expected LookupDelegatedAgent store error to propagate, got %v", err)
	}
}
