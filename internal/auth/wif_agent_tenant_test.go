package auth

import (
	"context"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

type getOnlyAgentStore struct {
	agents map[string]*models.Agent
}

func (s getOnlyAgentStore) GetAgent(_ context.Context, id string) (*models.Agent, error) {
	ag, ok := s.agents[id]
	if !ok {
		return nil, registry.ErrNotFound
	}
	cp := *ag
	return &cp, nil
}

type listOnlyAgentStore struct {
	agents []models.Agent
}

func (s listOnlyAgentStore) ListAgents(context.Context) ([]models.Agent, error) {
	out := make([]models.Agent, len(s.agents))
	copy(out, s.agents)
	return out, nil
}

func TestLookupDelegatedAgentTenantScoping(t *testing.T) {
	ctx := context.Background()
	issuer := "https://issuer.test"

	agentA := &models.Agent{
		ClientID:      "agent-a",
		DisplayName:   "Agent A",
		TenantID:      "tenant-a",
		SpiffeID:      "spiffe://aiplex.test/sa/agent-a",
		Status:        models.AgentStatusActive,
		AllowedScopes: []string{"mcp:tools:a"},
	}
	legacyAgent := &models.Agent{
		ClientID:      "legacy-agent",
		DisplayName:   "Legacy Agent",
		TenantID:      "",
		SpiffeID:      "spiffe://aiplex.test/sa/legacy",
		Status:        models.AgentStatusActive,
		AllowedScopes: []string{"mcp:tools:legacy"},
	}

	memStore := registry.NewMemoryStore()
	if err := memStore.PutAgent(ctx, agentA); err != nil {
		t.Fatal(err)
	}
	if err := memStore.PutAgent(ctx, legacyAgent); err != nil {
		t.Fatal(err)
	}
	getOnly := &getOnlyAgentStore{agents: map[string]*models.Agent{
		agentA.ClientID: agentA,
		CanonicalPrincipalID(issuer, FederationPoolID("tenant-a"), agentA.SpiffeID): agentA,
		CanonicalPrincipalID(issuer, FederationPoolID("tenant-b"), agentA.SpiffeID): agentA,
		legacyAgent.ClientID: legacyAgent,
	}}
	listOnly := &listOnlyAgentStore{agents: []models.Agent{*agentA, *legacyAgent}}

	idFor := func(pool, actorSub string) *models.WIFIdentity {
		return &models.WIFIdentity{
			Provider:     issuer,
			PoolID:       pool,
			Subject:      "workload-1",
			PrincipalID:  CanonicalPrincipalID(issuer, pool, "workload-1"),
			ActorSubject: actorSub,
			ActorID:      CanonicalPrincipalID(issuer, pool, actorSub),
		}
	}

	t.Run("same federated tenant allowed via fast-path and fallback", func(t *testing.T) {
		for _, store := range []any{memStore, listOnly} {
			got, err := LookupDelegatedAgent(ctx, store, idFor(FederationPoolID("tenant-a"), agentA.SpiffeID))
			if err != nil || got == nil || got.ClientID != "agent-a" {
				t.Fatalf("store %T by SPIFFE: got=%+v err=%v", store, got, err)
			}
		}
		for _, store := range []any{memStore, getOnly} {
			got, err := LookupDelegatedAgent(ctx, store, idFor(FederationPoolID("tenant-a"), agentA.ClientID))
			if err != nil || got == nil || got.ClientID != "agent-a" {
				t.Fatalf("store %T by ClientID: got=%+v err=%v", store, got, err)
			}
		}
	})

	t.Run("cross-tenant federated pool refused across all paths", func(t *testing.T) {
		for _, store := range []any{memStore, getOnly, listOnly} {
			for _, actorSub := range []string{agentA.ClientID, agentA.SpiffeID} {
				got, err := LookupDelegatedAgent(ctx, store, idFor(FederationPoolID("tenant-b"), actorSub))
				if err != nil {
					t.Fatalf("store %T (%s): unexpected error %v", store, actorSub, err)
				}
				if got != nil {
					t.Fatalf("store %T (%s): leaked cross-tenant agent %+v", store, actorSub, got)
				}
			}
			// Direct ActorID match via GetAgent fast-path
			directID := idFor(FederationPoolID("tenant-b"), agentA.SpiffeID)
			got, err := LookupDelegatedAgent(ctx, store, directID)
			if err != nil || got != nil {
				t.Fatalf("store %T direct ActorID: got=%+v err=%v", store, got, err)
			}
		}
	})

	t.Run("legacy empty TenantID fails closed without HomeTenant in federated pool", func(t *testing.T) {
		got, err := LookupDelegatedAgent(ctx, memStore, idFor(FederationPoolID("tenant-b"), legacyAgent.SpiffeID))
		if err != nil || got != nil {
			t.Fatalf("legacy agent in federated pool without HomeTenant must fail closed, got=%+v err=%v", got, err)
		}
	})

	t.Run("empty federated pool tenant fails closed", func(t *testing.T) {
		got, err := LookupDelegatedAgent(ctx, memStore, idFor("agent-federation/", legacyAgent.ClientID))
		if err != nil || got != nil {
			t.Fatalf("empty federated pool tenant must fail closed, got=%+v err=%v", got, err)
		}
	})

	t.Run("user federation and FederatedTenantID reject cross-tenant agent", func(t *testing.T) {
		got, err := LookupDelegatedAgent(ctx, memStore, idFor(UserFederationPoolID("tenant-b"), agentA.ClientID))
		if err != nil || got != nil {
			t.Fatalf("user-federation/tenant-b leaked tenant-a agent: got=%+v err=%v", got, err)
		}
		custom := idFor("custom-pool", agentA.ClientID)
		custom.FederatedTenantID = "tenant-b"
		got, err = LookupDelegatedAgent(ctx, memStore, custom)
		if err != nil || got != nil {
			t.Fatalf("FederatedTenantID=tenant-b leaked tenant-a agent: got=%+v err=%v", got, err)
		}
	})

	t.Run("static non-federated pool preserves legacy compatibility", func(t *testing.T) {
		got, err := LookupDelegatedAgent(ctx, memStore, idFor("people", agentA.ClientID))
		if err != nil || got == nil || got.ClientID != "agent-a" {
			t.Fatalf("static pool compatibility: got=%+v err=%v", got, err)
		}
	})

	t.Run("LookupDelegatedAgentForHome scopes legacy agent to homeTenant", func(t *testing.T) {
		got, err := LookupDelegatedAgentForHome(ctx, memStore, idFor(FederationPoolID("acme"), legacyAgent.SpiffeID), "acme")
		if err != nil || got == nil || got.ClientID != "legacy-agent" {
			t.Fatalf("homeTenant acme should allow legacy agent: got=%+v err=%v", got, err)
		}
		got, err = LookupDelegatedAgentForHome(ctx, memStore, idFor(FederationPoolID("tenant-b"), legacyAgent.SpiffeID), "acme")
		if err != nil || got != nil {
			t.Fatalf("homeTenant acme must deny tenant-b for legacy agent: got=%+v err=%v", got, err)
		}
	})
}

func TestSyncUserScopesFederatedAgentCrossTenantFailsClosed(t *testing.T) {
	ctx := context.Background()
	issuer := "https://issuer.test"
	store := registry.NewMemoryStore()
	if err := store.PutAgent(ctx, &models.Agent{
		ClientID:      "agent-a",
		DisplayName:   "Agent A",
		TenantID:      "tenant-a",
		SpiffeID:      "spiffe://aiplex.test/sa/agent-a",
		Status:        models.AgentStatusActive,
		AllowedScopes: []string{"mcp:tools:a"},
	}); err != nil {
		t.Fatal(err)
	}

	v := NewWIFValidator(store, WIFConfig{TrustedIssuers: []string{issuer}})

	// Same tenant retains intersected agent scope.
	poolA := FederationPoolID("tenant-a")
	principalA := CanonicalPrincipalID(issuer, poolA, "wl-a")
	if err := store.SetUserScopes(ctx, principalA, []string{"mcp:tools:a", "llm:model:gpt-4o"}); err != nil {
		t.Fatal(err)
	}
	accA, err := v.SyncUserScopes(ctx, &models.WIFIdentity{
		Provider:     issuer,
		PoolID:       poolA,
		Subject:      "wl-a",
		PrincipalID:  principalA,
		ActorSubject: "spiffe://aiplex.test/sa/agent-a",
		ActorID:      CanonicalPrincipalID(issuer, poolA, "spiffe://aiplex.test/sa/agent-a"),
	})
	if err != nil {
		t.Fatalf("same-tenant SyncUserScopes: %v", err)
	}
	if len(accA.Scopes) != 1 || accA.Scopes[0] != "mcp:tools:a" {
		t.Fatalf("same-tenant scopes = %v, want [mcp:tools:a]", accA.Scopes)
	}

	// Cross-tenant federated pool gets 0 capability scopes (fail-closed).
	poolB := FederationPoolID("tenant-b")
	principalB := CanonicalPrincipalID(issuer, poolB, "wl-b")
	if err := store.SetUserScopes(ctx, principalB, []string{"mcp:tools:a", "llm:model:gpt-4o"}); err != nil {
		t.Fatal(err)
	}
	accB, err := v.SyncUserScopes(ctx, &models.WIFIdentity{
		Provider:     issuer,
		PoolID:       poolB,
		Subject:      "wl-b",
		PrincipalID:  principalB,
		ActorSubject: "spiffe://aiplex.test/sa/agent-a",
		ActorID:      CanonicalPrincipalID(issuer, poolB, "spiffe://aiplex.test/sa/agent-a"),
	})
	if err != nil {
		t.Fatalf("cross-tenant SyncUserScopes: %v", err)
	}
	if len(accB.Scopes) != 0 {
		t.Fatalf("cross-tenant delegated agent escalated scopes: %v", accB.Scopes)
	}
}
