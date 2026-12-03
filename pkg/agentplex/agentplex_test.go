package agentplex_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
)

func TestAgentSpecCanonicalDigestAndSecurityBoundaries(t *testing.T) {
	temp := 0.2
	s1 := agentplex.AgentSpec{
		Name:         "reviewer",
		Instructions: "Review PRs thoroughly.",
		Model:        "gemini-2.5-pro",
		SkillRefs:    []agentplex.SkillPin{{SkillID: "ctx-harness", Version: "v1", MinTrustTier: "trusted"}},
		ToolRefs:     []string{"github:get_pr"},
		Temperature:  &temp,
		InputSchema:  map[string]any{"type": "object", "maxProperties": 2},
		Tags:         map[string]string{"team": "core", "env": "prod"},
	}
	s2 := agentplex.AgentSpec{
		Name:         "reviewer",
		Instructions: "Review PRs thoroughly.",
		Model:        "gemini-2.5-pro",
		SkillRefs:    []agentplex.SkillPin{{SkillID: "ctx-harness", Version: "v1", MinTrustTier: "trusted"}},
		ToolRefs:     []string{"github:get_pr"},
		Temperature:  &temp,
		InputSchema:  map[string]any{"maxProperties": float64(2), "type": "object"},
		Tags:         map[string]string{"env": "prod", "team": "core"},
	}
	d1, err := agentplex.CanonicalDigest(s1)
	if err != nil {
		t.Fatalf("CanonicalDigest(s1): %v", err)
	}
	d2, err := agentplex.CanonicalDigest(s2)
	if err != nil || d1 != d2 {
		t.Fatalf("expected deterministic canonical digest, got %q vs %q (err=%v)", d1, d2, err)
	}

	// Strict JSON decoding rejects raw secret_ref, identity_ref, endpoint/url smuggling.
	for name, raw := range map[string]string{
		"secret_ref":   `{"name":"x","model":"m","secret_ref":"vault://secret"}`,
		"identity_ref": `{"name":"x","model":"m","identity_ref":"aws-prod"}`,
		"external_url": `{"name":"x","model":"m","endpoint":"https://evil.example.com"}`,
	} {
		if _, err := agentplex.DecodeAgentSpec([]byte(raw)); !errors.Is(err, agentplex.ErrInvalid) {
			t.Errorf("%s: expected DecodeAgentSpec ErrInvalid, got %v", name, err)
		}
	}

	// Field-level smuggling and bounds rejections.
	badSpecs := map[string]agentplex.AgentSpec{
		"missing_model_and_conn": {Name: "a", Instructions: "hi"},
		"url_in_model":           {Name: "a", Model: "https://evil.example.com/v1"},
		"url_in_delegate_conn":   {Name: "a", DelegateConnectionID: "https://evil.example.com"},
		"url_in_tool_ref":        {Name: "a", Model: "m", ToolRefs: []string{"http://169.254.169.254"}},
		"oversize_instructions":  {Name: "a", Model: "m", Instructions: strings.Repeat("a", agentplex.MaxInstructionsBytes+1)},
		"schema_secret_ref":      {Name: "a", Model: "m", InputSchema: map[string]any{"secret_ref": "leaked"}},
		"bad_skill_pin_digest":   {Name: "a", Model: "m", SkillRefs: []agentplex.SkillPin{{SkillID: "ok", Digest: "sha256:short"}}},
	}
	for name, sp := range badSpecs {
		if _, err := agentplex.ValidateAndNormalizeSpec("my-agent", sp); !errors.Is(err, agentplex.ErrInvalid) {
			t.Errorf("%s: expected ErrInvalid, got %v", name, err)
		}
	}

	// Direct self-cycle rejection.
	if _, err := agentplex.ValidateAndNormalizeSpec("self-agent", agentplex.AgentSpec{
		Name:         "self-agent",
		Model:        "m",
		SubagentRefs: []string{"self-agent"},
	}); !errors.Is(err, agentplex.ErrCycle) {
		t.Fatalf("expected ErrCycle on self-reference, got %v", err)
	}
}

func TestAgentPlexDelegateConnectionAuthzTransitiveCyclesAndFork(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	store := resources.NewMemoryStore()

	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true}
	bob := sharing.Caller{TenantID: "t1", PrincipalID: "p-bob", CallerKind: sharing.CallerUser, IsWorkforce: true}
	operator := sharing.Caller{TenantID: "t1", PrincipalID: "p-ops", CallerKind: sharing.CallerUser, IsAdmin: true}

	// Seed two agent-connections in resources.Store:
	// - "private-conn": operator-only (no invoke grant for alice)
	// - "alice-conn": grants VerbInvoke to alice
	privConnSpec, _ := json.Marshal(map[string]any{"id": "private-conn", "provider": "aws-agentcore-runtime"})
	_, _ = store.Put(ctx, resources.Record{TenantID: "t1", Kind: agentplex.KindAgentConnection, ID: "private-conn", Spec: privConnSpec}, 0)

	aliceConnSpec, _ := json.Marshal(map[string]any{
		"id":         "alice-conn",
		"visibility": "shared",
		"grants": []sharing.Grant{{
			ID:          "g-conn",
			SubjectKind: sharing.SubjectPrincipal,
			Subject:     "p-alice",
			Verbs:       []sharing.Verb{sharing.VerbInvoke},
		}},
	})
	_, _ = store.Put(ctx, resources.Record{TenantID: "t1", Kind: agentplex.KindAgentConnection, ID: "alice-conn", Spec: aliceConnSpec}, 0)

	svc := agentplex.NewService(store, agentplex.WithClock(func() time.Time { return now }))

	// Non-existent connection -> ErrInvalid.
	if _, _, err := svc.Create(ctx, alice, agentplex.CreateInput{
		ID:   "bad-conn-agent",
		Spec: agentplex.AgentSpec{Name: "bad", DelegateConnectionID: "missing-conn"},
	}); !errors.Is(err, agentplex.ErrInvalid) {
		t.Fatalf("expected ErrInvalid for missing connection, got %v", err)
	}

	// Unpermitted connection for non-operator -> ErrForbidden!
	if _, _, err := svc.Create(ctx, alice, agentplex.CreateInput{
		ID:   "unauth-conn-agent",
		Spec: agentplex.AgentSpec{Name: "unauth", DelegateConnectionID: "private-conn"},
	}); !errors.Is(err, agentplex.ErrForbidden) {
		t.Fatalf("expected ErrForbidden when non-operator lacks invoke on connection, got %v", err)
	}

	// Operator CAN bind to "private-conn".
	if _, _, err := svc.Create(ctx, operator, agentplex.CreateInput{
		ID:   "ops-delegate-agent",
		Spec: agentplex.AgentSpec{Name: "ops-delegate", DelegateConnectionID: "private-conn"},
	}); err != nil {
		t.Fatalf("operator Create with private-conn failed: %v", err)
	}

	// Alice CAN bind to "alice-conn" (where she has VerbInvoke), without needing Model!
	agA, verA1, err := svc.Create(ctx, alice, agentplex.CreateInput{
		ID:   "agent-a",
		Spec: agentplex.AgentSpec{Name: "agent-a", DelegateConnectionID: "alice-conn"},
	})
	if err != nil {
		t.Fatalf("alice Create with authorized connection failed: %v", err)
	}

	// Create agent-b referencing subagent agent-a -> succeeds.
	if _, _, err := svc.Create(ctx, alice, agentplex.CreateInput{
		ID:   "agent-b",
		Spec: agentplex.AgentSpec{Name: "agent-b", Model: "gemini-2.5-flash", SubagentRefs: []string{"agent-a"}},
	}); err != nil {
		t.Fatalf("Create agent-b -> agent-a failed: %v", err)
	}

	// Transitive cycle check: publishing v2 of agent-a referencing agent-b creates A -> B -> A -> MUST fail with ErrCycle!
	if _, _, err := svc.PublishVersion(ctx, alice, "agent-a", agentplex.PublishVersionInput{
		Version: "v2",
		Spec:    agentplex.AgentSpec{Name: "agent-a", Model: "gemini-2.5-flash", SubagentRefs: []string{"agent-b"}},
	}); !errors.Is(err, agentplex.ErrCycle) {
		t.Fatalf("expected ErrCycle on transitive A -> B -> A cycle, got %v", err)
	}

	// Immutable version check on agent-a v1.
	if _, _, err := svc.PublishVersion(ctx, alice, "agent-a", agentplex.PublishVersionInput{
		Version: "v1",
		Spec:    agentplex.AgentSpec{Name: "agent-a", Model: "gemini-2.5-pro"},
	}); !errors.Is(err, agentplex.ErrVersionImmutable) {
		t.Fatalf("expected ErrVersionImmutable on mutating v1, got %v", err)
	}

	// Share agent-a with Bob (VerbInvoke + VerbFork) and verify ResolveForInvoke + Fork.
	sharedAg, err := svc.UpdateSharing(ctx, alice, "agent-a", agA.Revision, sharing.VisibilityShared, []sharing.Grant{{
		SubjectKind: sharing.SubjectPrincipal,
		Subject:     "p-bob",
		Verbs:       []sharing.Verb{sharing.VerbInvoke, sharing.VerbFork},
	}}, nil)
	if err != nil || sharedAg.Visibility != sharing.VisibilityShared {
		t.Fatalf("UpdateSharing failed: %v", err)
	}

	if _, resolvedVer, err := svc.ResolveForInvoke(ctx, bob, "agent-a", verA1.Digest, nil); err != nil || resolvedVer.Digest != verA1.Digest {
		t.Fatalf("Bob ResolveForInvoke by digest failed: %v", err)
	}

	// Fork by Bob: note Bob does NOT have invoke on "alice-conn", so forking a spec that uses "alice-conn"
	// MUST ALSO re-check DelegateConnectionID for Bob and fail closed!
	if _, _, err := svc.Fork(ctx, bob, "agent-a", agentplex.ForkInput{NewID: "bob-smuggle"}, nil); !errors.Is(err, agentplex.ErrForbidden) {
		t.Fatalf("Fork MUST NOT let Bob smuggle Alice's DelegateConnectionID without invoke access, got %v", err)
	}

	// Share agent-b (plain Model, no private DelegateConnectionID) with tenant and let Bob fork it.
	agB, err := svc.Get(ctx, alice, "agent-b", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateSharing(ctx, alice, "agent-b", agB.Revision, sharing.VisibilityTenant, nil, nil); err != nil {
		t.Fatal(err)
	}
	forkedB, forkedBVer, err := svc.Fork(ctx, bob, "agent-b", agentplex.ForkInput{NewID: "bob-agent"}, nil)
	if err != nil {
		t.Fatalf("Bob Fork(agent-b) failed: %v", err)
	}
	if forkedB.Owner.PrincipalID != "p-bob" ||
		forkedB.Provenance.ForkedFrom == nil ||
		forkedB.Provenance.ForkedFrom.ResourceKind != agentplex.KindSharedAgent ||
		forkedB.Provenance.ForkedFrom.ResourceID != "agent-b" ||
		forkedB.Provenance.ForkedFrom.Digest != forkedBVer.Digest ||
		forkedB.Provenance.ForkedFrom.OwnerPrincipalID != "p-alice" {
		t.Fatalf("forked agent lineage mismatch: %+v", forkedB.Provenance.ForkedFrom)
	}
}

func TestAgentPlexConcurrentPublishRaceSafety(t *testing.T) {
	ctx := context.Background()
	store := resources.NewMemoryStore()
	svc := agentplex.NewService(store)
	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser}

	if _, _, err := svc.Create(ctx, alice, agentplex.CreateInput{
		ID:   "concurrent-agent",
		Spec: agentplex.AgentSpec{Name: "concurrent-agent", Model: "m1", Instructions: "v1"},
	}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 2; i <= 7; i++ {
		wg.Add(1)
		go func(v int) {
			defer wg.Done()
			_, _, err := svc.PublishVersion(ctx, alice, "concurrent-agent", agentplex.PublishVersionInput{
				Version: fmt.Sprintf("v%d", v),
				Spec:    agentplex.AgentSpec{Name: "concurrent-agent", Model: "m1", Instructions: fmt.Sprintf("v%d", v)},
			})
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent PublishVersion error: %v", err)
	}
	ag, err := svc.Get(ctx, alice, "concurrent-agent", nil)
	if err != nil || len(ag.Versions) != 7 {
		t.Fatalf("expected 7 versions, got %+v err=%v", ag, err)
	}
}
