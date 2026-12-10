package marketplace_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/marketplace"
	"github.com/vamsiramakrishnan/aiplex/pkg/memplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/pagination"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestCatalogTenantIsolationVisibilityGrantsAndDelegation(t *testing.T) {
	ctx := context.Background()
	curTime := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	store := resources.NewMemoryStore()

	clock := func() time.Time { return curTime }
	skSvc := skillsplex.NewService(store, skillsplex.WithClock(clock), skillsplex.WithTierRank(trust.TierRank))
	agSvc := agentplex.NewService(store, agentplex.WithClock(clock), agentplex.WithTierRank(trust.TierRank))

	aliceT1 := sharing.Caller{
		TenantID:    "t1",
		PrincipalID: "p-alice",
		CallerKind:  sharing.CallerUser,
		IsWorkforce: true,
		Groups:      []string{"eng"},
		GroupsKnown: true,
	}
	bobT1 := sharing.Caller{
		TenantID:    "t1",
		PrincipalID: "p-bob",
		CallerKind:  sharing.CallerUser,
		IsWorkforce: true,
		Groups:      []string{"eng"},
		GroupsKnown: false, // unverified group membership must fail closed!
	}
	bobKnownGroups := bobT1
	bobKnownGroups.GroupsKnown = true

	carolT1 := sharing.Caller{
		TenantID:    "t1",
		PrincipalID: "p-carol",
		CallerKind:  sharing.CallerUser,
		IsWorkforce: true,
	}
	opsT1 := sharing.Caller{
		TenantID:    "t1",
		PrincipalID: "p-ops",
		CallerKind:  sharing.CallerUser,
		IsAdmin:     true,
	}
	aliceT2 := sharing.Caller{
		TenantID:    "t2",
		PrincipalID: "p-alice",
		CallerKind:  sharing.CallerUser,
		IsAdmin:     true,
	}

	// Private skill owned by Alice.
	if _, _, err := skSvc.Create(ctx, aliceT1, skillsplex.CreateInput{
		ID:          "priv-skill",
		Name:        "priv-skill",
		Description: "Private skill",
		Visibility:  sharing.VisibilityPrivate,
		Files:       []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Priv\n"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Group-owned skill for "eng" (private to group).
	if _, _, err := skSvc.Create(ctx, aliceT1, skillsplex.CreateInput{
		ID:          "eng-skill",
		Name:        "eng-skill",
		Description: "Engineering group skill",
		Owner:       sharing.Owner{PrincipalID: "p-alice", Group: "eng"},
		Visibility:  sharing.VisibilityPrivate,
		Files:       []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Eng\n"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Shared skill with expiring grant to Carol.
	expAt := curTime.Add(10 * time.Minute)
	if _, _, err := skSvc.Create(ctx, aliceT1, skillsplex.CreateInput{
		ID:          "expiring-skill",
		Name:        "expiring-skill",
		Description: "Shared until expiry",
		Visibility:  sharing.VisibilityShared,
		Grants: []sharing.Grant{{
			SubjectKind: sharing.SubjectPrincipal,
			Subject:     "p-carol",
			Verbs:       []sharing.Verb{sharing.VerbRead},
			ExpiresAt:   &expAt,
		}},
		Files: []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Exp\n"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Tenant-wide shared agent in t1.
	if _, _, err := agSvc.Create(ctx, aliceT1, agentplex.CreateInput{
		ID:         "tenant-agent",
		Visibility: sharing.VisibilityTenant,
		Spec:       agentplex.AgentSpec{Name: "tenant-agent", Model: "gemini-2.5-flash"},
	}); err != nil {
		t.Fatal(err)
	}

	// Foreign tenant t2 asset (must never appear in t1 queries).
	if _, _, err := skSvc.Create(ctx, aliceT2, skillsplex.CreateInput{
		ID:         "foreign-skill",
		Name:       "foreign-skill",
		Visibility: sharing.VisibilityTenant,
		Files:      []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Foreign\n"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Tool connection without sharing metadata (operator-only) and with ACL grant for Carol.
	privToolRaw, _ := json.Marshal(map[string]any{
		"id":           "priv-tool",
		"resource_url": "https://priv.example.com/mcp",
	})
	if _, err := store.Put(ctx, resources.Record{TenantID: "t1", Kind: marketplace.KindToolConnection, ID: "priv-tool", Spec: privToolRaw}, 0); err != nil {
		t.Fatal(err)
	}
	sharedToolRaw, _ := json.Marshal(map[string]any{
		"id":           "shared-tool",
		"resource_url": "https://shared.example.com/mcp",
	})
	if _, err := store.Put(ctx, resources.Record{TenantID: "t1", Kind: marketplace.KindToolConnection, ID: "shared-tool", Spec: sharedToolRaw}, 0); err != nil {
		t.Fatal(err)
	}
	aclRaw, _ := json.Marshal(map[string]any{
		"connection_id": "shared-tool",
		"tenant_id":     "t1",
		"owner":         sharing.Owner{PrincipalID: "p-ops"},
		"visibility":    sharing.VisibilityShared,
		"grants": []sharing.Grant{{
			ID:          "gr_carol_tool",
			SubjectKind: sharing.SubjectPrincipal,
			Subject:     "p-carol",
			Verbs:       []sharing.Verb{sharing.VerbUse},
		}},
	})
	if _, err := store.Put(ctx, resources.Record{TenantID: "t1", Kind: marketplace.KindToolConnectionACL, ID: "shared-tool", Spec: aclRaw}, 0); err != nil {
		t.Fatal(err)
	}

	// Foreign tool connection in t2.
	if _, err := store.Put(ctx, resources.Record{TenantID: "t2", Kind: marketplace.KindToolConnection, ID: "t2-tool", Spec: privToolRaw}, 0); err != nil {
		t.Fatal(err)
	}

	cat := marketplace.NewCatalogService(store,
		marketplace.WithSkillsService(skSvc),
		marketplace.WithAgentsService(agSvc),
		marketplace.WithClock(clock),
	)

	// Fail closed on missing or mismatched tenant.
	if _, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "", Caller: aliceT1}); err == nil {
		t.Fatalf("expected error on empty TenantID")
	}
	if _, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: sharing.Caller{TenantID: "", PrincipalID: "p-ops", IsAdmin: true}, IsOperator: true}); err == nil {
		t.Fatalf("expected fail-closed error when Caller.TenantID is empty")
	}
	if _, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: aliceT2, IsOperator: true}); err == nil {
		t.Fatalf("expected fail-closed error on cross-tenant caller")
	}

	entryIDs := func(p marketplace.CatalogPage) []string {
		ids := make([]string, len(p.Entries))
		for i, e := range p.Entries {
			ids[i] = e.ID
		}
		slices.Sort(ids)
		return ids
	}

	// Bob with GroupsKnown=false cannot see group-owned "eng-skill" or private resources!
	bobPageUnknown, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: bobT1})
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDs(bobPageUnknown); !slices.Equal(got, []string{"tenant-agent"}) {
		t.Fatalf("Bob (GroupsKnown=false) saw unexpected entries: %v", got)
	}

	// Bob with GroupsKnown=true CAN see "eng-skill".
	bobPageKnown, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: bobKnownGroups})
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDs(bobPageKnown); !slices.Equal(got, []string{"eng-skill", "tenant-agent"}) {
		t.Fatalf("Bob (GroupsKnown=true) saw %v, want [eng-skill tenant-agent]", got)
	}

	// Carol sees expiring-skill, shared-tool (via VerbUse grant), and tenant-agent before expiry.
	carolPage, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: carolT1})
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDs(carolPage); !slices.Equal(got, []string{"expiring-skill", "shared-tool", "tenant-agent"}) {
		t.Fatalf("Carol saw %v, want [expiring-skill shared-tool tenant-agent]", got)
	}

	// Advance deterministic clock past expiry -> expiring-skill disappears for Carol!
	curTime = expAt.Add(time.Second)
	carolAfterExpiry, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: carolT1})
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDs(carolAfterExpiry); !slices.Equal(got, []string{"shared-tool", "tenant-agent"}) {
		t.Fatalf("Carol after grant expiry saw %v, want [shared-tool tenant-agent]", got)
	}

	// Operator in t1 sees all t1 entries including priv-skill and priv-tool, never t2!
	opsPage, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: opsT1, IsOperator: true})
	if err != nil {
		t.Fatal(err)
	}
	wantOps := []string{"eng-skill", "expiring-skill", "priv-skill", "priv-tool", "shared-tool", "tenant-agent"}
	if got := entryIDs(opsPage); !slices.Equal(got, wantOps) {
		t.Fatalf("Operator saw %v, want %v", got, wantOps)
	}

	// Unknown-is-never-zero without trust.Service: pointers MUST be nil and omitted from JSON!
	rawJSON, err := json.Marshal(opsPage)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"trust_score"`, `"sample_count"`, `"distinct_groups"`} {
		if strings.Contains(string(rawJSON), forbidden) {
			t.Errorf("uncomputed trust field %s leaked into JSON without trust.Service: %s", forbidden, rawJSON)
		}
	}
	for _, e := range opsPage.Entries {
		if e.TrustTier != trust.TierUnverified || e.TrustScore != nil || e.SampleCount != nil || e.DistinctGroups != nil {
			t.Errorf("entry %s has unexpected non-nil trust fields without trust.Service: %+v", e.ID, e)
		}
	}
}

func TestCatalogZeroSecretLeakageFromConnections(t *testing.T) {
	ctx := context.Background()
	store := resources.NewMemoryStore()
	user := sharing.Caller{TenantID: "t1", PrincipalID: "p-user", CallerKind: sharing.CallerUser}

	// Tool connection carrying sensitive auth/secret_ref/identity_ref/client_secret_ref and denied tool.
	toolSpec := map[string]any{
		"id":           "github-mcp",
		"name":         "GitHub MCP",
		"description":  "Hosted GitHub tools",
		"resource_url": "https://secret-internal.mcp.local/v1",
		"visibility":   "tenant",
		"tags": map[string]string{
			"domain":          "devtools",
			"secret_ref":      "should-be-stripped-tag-secret",
			"identity_ref":    "should-be-stripped-tag-id",
			"api_key_backup":  "should-be-stripped-apikey",
			"my_password_tag": "should-be-stripped-pwd",
		},
		"execution": map[string]any{
			"id":               "github-mcp",
			"endpoint":         "https://secret-internal.mcp.local/v1",
			"identity_ref":     "host-secret-identity-999",
			"credential_mode":  toolexec.ConnectionAuth,
			"allowed_tools":    []string{"search_code", "create_issue", "delete_repo"},
			"protocol_version": "2025-11-25",
			"mode":             toolexec.StatelessJSON,
		},
		"auth": map[string]any{
			"type":              "oauth_client_credentials",
			"secret_ref":        "sec-tool-bearer-topsecret",
			"client_id":         "oauth-client-id-123",
			"client_secret_ref": "sec-oauth-client-secret-456",
			"token_endpoint":    "https://idp.secret.local/token",
			"identity_ref":      "gcp-adc-secret-id",
		},
		"tools": map[string]any{
			"deny": []string{"delete_repo"},
		},
	}
	rawTool, _ := json.Marshal(toolSpec)
	if _, err := store.Put(ctx, resources.Record{TenantID: "t1", Kind: marketplace.KindToolConnection, ID: "github-mcp", Spec: rawTool}, 0); err != nil {
		t.Fatal(err)
	}

	// Agent connection carrying identity_ref, endpoint, governance_binding_ref, and sensitive tags.
	agentSpec := map[string]any{
		"id":                     "bedrock-helper",
		"tenant_id":              "t1",
		"name":                   "Bedrock Helper",
		"description":            "Managed Bedrock agent",
		"provider":               cloudagents.AgentCoreRuntime,
		"endpoint":               "https://bedrock-agentcore.us-east-1.amazonaws.com",
		"resource_id":            "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/agent1",
		"region":                 "us-east-1",
		"identity_ref":           "aws-iam-secret-role-777",
		"governance_binding_ref": "gov-bind-secret",
		"api_version":            "v1",
		"governance_mode":        "invocation",
		"visibility":             "tenant",
		"tags": map[string]string{
			"cloud":        "aws",
			"secret_token": "leak-if-present",
		},
	}
	rawAgent, _ := json.Marshal(agentSpec)
	if _, err := store.Put(ctx, resources.Record{TenantID: "t1", Kind: agentplex.KindAgentConnection, ID: "bedrock-helper", Spec: rawAgent}, 0); err != nil {
		t.Fatal(err)
	}

	cat := marketplace.NewCatalogService(store)
	page, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: user})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %d: %+v", len(page.Entries), page.Entries)
	}

	wireBytes, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	wire := string(wireBytes)

	leaks := []string{
		"sec-tool-bearer-topsecret",
		"sec-oauth-client-secret-456",
		"host-secret-identity-999",
		"gcp-adc-secret-id",
		"aws-iam-secret-role-777",
		"oauth-client-id-123",
		"secret-internal.mcp.local",
		"bedrock-agentcore.us-east-1.amazonaws.com",
		"should-be-stripped",
		"leak-if-present",
		"secret_ref",
		"client_secret_ref",
		"identity_ref",
		"token_endpoint",
		"delete_repo",
	}
	for _, needle := range leaks {
		if strings.Contains(wire, needle) {
			t.Fatalf("secret or sensitive field %q leaked in CatalogPage JSON: %s", needle, wire)
		}
	}

	byID := map[string]marketplace.CatalogEntry{}
	for _, e := range page.Entries {
		byID[e.ID] = e
	}
	toolEntry := byID["github-mcp"]
	if !slices.Equal(toolEntry.Capabilities, []string{"search_code", "create_issue"}) {
		t.Errorf("tool capabilities = %v, want [search_code create_issue]", toolEntry.Capabilities)
	}
	if toolEntry.Tags["domain"] != "devtools" || len(toolEntry.Tags) != 1 {
		t.Errorf("tool tags not sanitized properly: %+v", toolEntry.Tags)
	}
	agentEntry := byID["bedrock-helper"]
	if !slices.Equal(agentEntry.Capabilities, []string{"invoke"}) {
		t.Errorf("agent capabilities = %v, want [invoke]", agentEntry.Capabilities)
	}
	if agentEntry.Tags["cloud"] != "aws" || len(agentEntry.Tags) != 1 {
		t.Errorf("agent tags not sanitized properly: %+v", agentEntry.Tags)
	}
}

func TestCatalogPolicyFailClosedUnadmittedTrustSortAndPagination(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	store := resources.NewMemoryStore()
	ledger := usageledger.NewMemoryStore()
	trustSvc := trust.NewService(ledger, store, trust.WithClock(func() time.Time { return now }))
	skSvc := skillsplex.NewService(store, skillsplex.WithClock(func() time.Time { return now }), skillsplex.WithTierRank(trust.TierRank))

	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true}
	ops := sharing.Caller{TenantID: "t1", PrincipalID: "p-ops", CallerKind: sharing.CallerUser, IsAdmin: true}
	agentCaller := sharing.Caller{TenantID: "t1", PrincipalID: "p-ops", CallerKind: sharing.CallerAgent, AgentID: "bot-ops", IsAdmin: true}

	// 1. Create skills across trust tiers: verified, trusted, emerging, unverified, quarantined.
	createSkill := func(id, name, desc string, tags map[string]string) string {
		_, ver, err := skSvc.Create(ctx, alice, skillsplex.CreateInput{
			ID:          id,
			Name:        name,
			Description: desc,
			Tags:        tags,
			Visibility:  sharing.VisibilityTenant,
			Files:       []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# " + name + "\n"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return ver.Digest
	}

	dVerified := createSkill("alpha-verified", "alpha-verified", "verified skill", map[string]string{"env": "prod"})
	dTrusted := createSkill("zeta-trusted", "zeta-trusted", "trusted skill", map[string]string{"env": "prod"})
	dEmerging := createSkill("beta-emerging", "beta-emerging", "emerging skill", map[string]string{"env": "staging"})
	_ = createSkill("gamma-unverified", "gamma-unverified", "fresh skill", nil)
	dQuarantined := createSkill("bad-quarantined", "bad-quarantined", "broken skill", nil)
	_ = createSkill("policy-blocked", "policy-blocked", "blocked by policy", nil)

	// Attest alpha-verified -> verified.
	if _, err := trustSvc.Attest(ctx, ops, usageledger.PlaneSkills, "alpha-verified", dVerified, "reviewed"); err != nil {
		t.Fatal(err)
	}
	// Quarantine bad-quarantined -> quarantined.
	if _, err := trustSvc.Quarantine(ctx, ops, usageledger.PlaneSkills, "bad-quarantined", dQuarantined, "unsafe"); err != nil {
		t.Fatal(err)
	}
	// Seed 20 peer uses across 5 principals for zeta-trusted -> trusted.
	for p := 0; p < 5; p++ {
		for u := 0; u < 4; u++ {
			ts := now.Add(time.Duration(p*10+u) * time.Second)
			if err := ledger.Append(ctx, usageledger.Record{
				ID:             fmt.Sprintf("tr_%d_%d", p, u),
				TenantID:       "t1",
				StartedAt:      ts,
				FinishedAt:     ts.Add(5 * time.Millisecond),
				LatencyMS:      5,
				LatencyKnown:   true,
				Plane:          usageledger.PlaneSkills,
				ResourceID:     "zeta-trusted",
				ResourceDigest: dTrusted,
				PrincipalID:    fmt.Sprintf("p-peer-%d", p),
				CallerKind:     sharing.CallerUser,
				CallerGroups:   []string{fmt.Sprintf("team-%d", p%3)},
				Status:         usageledger.StatusOK,
				Source:         usageledger.SourceManaged,
				Requests:       1,
				Cost:           usageledger.UnknownCost(),
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Seed 6 peer uses across 2 principals for beta-emerging -> emerging.
	for p := 0; p < 2; p++ {
		for u := 0; u < 3; u++ {
			ts := now.Add(time.Duration(p*10+u) * time.Second)
			if err := ledger.Append(ctx, usageledger.Record{
				ID:             fmt.Sprintf("em_%d_%d", p, u),
				TenantID:       "t1",
				StartedAt:      ts,
				FinishedAt:     ts.Add(3 * time.Millisecond),
				LatencyMS:      3,
				LatencyKnown:   true,
				Plane:          usageledger.PlaneSkills,
				ResourceID:     "beta-emerging",
				ResourceDigest: dEmerging,
				PrincipalID:    fmt.Sprintf("p-em-%d", p),
				CallerKind:     sharing.CallerUser,
				Status:         usageledger.StatusOK,
				Source:         usageledger.SourceManaged,
				Requests:       1,
				Cost:           usageledger.UnknownCost(),
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	policyErr := errors.New("policy service unreachable")
	admitPolicy := func(_ context.Context, _ string, id string, _ string) (bool, error) {
		if id == "policy-blocked" {
			return false, nil
		}
		return true, nil
	}

	cat := marketplace.NewCatalogService(store,
		marketplace.WithSkillsService(skSvc),
		marketplace.WithTrustService(trustSvc),
		marketplace.WithPolicyChecker(admitPolicy),
		marketplace.WithClock(func() time.Time { return now }),
	)

	// Fail closed if PolicyFilter returns error.
	if _, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID: "t1",
		Caller:   alice,
		PolicyFilter: func(context.Context, string, string, string) (bool, error) {
			return true, policyErr
		},
	}); !errors.Is(err, policyErr) {
		t.Fatalf("expected fail-closed policyErr, got %v", err)
	}

	// Regular user with IncludeUnadmitted=true MUST NOT see quarantined or policy-blocked!
	userPage, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID:          "t1",
		Caller:            alice,
		IncludeUnadmitted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{"alpha-verified", "zeta-trusted", "beta-emerging", "gamma-unverified"}
	gotOrder := make([]string, len(userPage.Entries))
	for i, e := range userPage.Entries {
		gotOrder[i] = e.ID
	}
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("sort order = %v, want %v", gotOrder, wantOrder)
	}
	if userPage.Entries[0].TrustScore == nil || *userPage.Entries[0].TrustScore != 1.0 {
		t.Errorf("verified skill TrustScore = %v, want 1.0", userPage.Entries[0].TrustScore)
	}
	if userPage.Entries[1].DistinctGroups == nil || *userPage.Entries[1].DistinctGroups != 3 {
		t.Errorf("zeta-trusted DistinctGroups = %v, want 3", userPage.Entries[1].DistinctGroups)
	}
	if userPage.Entries[3].TrustScore != nil || userPage.Entries[3].DistinctGroups != nil {
		t.Errorf("unverified 0-use skill must keep nil TrustScore and DistinctGroups: %+v", userPage.Entries[3])
	}

	// Delegated agent claiming IsOperator=true + IncludeUnadmitted=true MUST NOT see unadmitted!
	agentPage, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID:          "t1",
		Caller:            agentCaller,
		IsOperator:        true,
		IncludeUnadmitted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if agentPage.Total != len(wantOrder) {
		t.Fatalf("delegated agent must not escalate to IncludeUnadmitted: got total=%d want=%d", agentPage.Total, len(wantOrder))
	}

	// Human operator with IncludeUnadmitted=true sees quarantined and policy-blocked too!
	opsUnadmitted, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID:          "t1",
		Caller:            ops,
		IsOperator:        true,
		IncludeUnadmitted: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantOpsOrder := []string{"alpha-verified", "zeta-trusted", "beta-emerging", "gamma-unverified", "policy-blocked", "bad-quarantined"}
	gotOpsOrder := make([]string, len(opsUnadmitted.Entries))
	for i, e := range opsUnadmitted.Entries {
		gotOpsOrder[i] = e.ID
	}
	if !slices.Equal(gotOpsOrder, wantOpsOrder) {
		t.Fatalf("operator IncludeUnadmitted order = %v, want %v", gotOpsOrder, wantOpsOrder)
	}

	// MinTrustTier=trusted excludes emerging/unverified/quarantined; MinTrustTier=unverified excludes quarantined even with IncludeUnadmitted=true!
	trustedOnly, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID:     "t1",
		Caller:       alice,
		MinTrustTier: trust.TierTrusted,
	})
	if err != nil {
		t.Fatal(err)
	}
	if trustedOnly.Total != 2 || trustedOnly.Entries[0].ID != "alpha-verified" || trustedOnly.Entries[1].ID != "zeta-trusted" {
		t.Fatalf("MinTrustTier=trusted returned %+v", trustedOnly.Entries)
	}
	unverifiedPlus, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID:          "t1",
		Caller:            ops,
		IsOperator:        true,
		IncludeUnadmitted: true,
		MinTrustTier:      trust.TierUnverified,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range unverifiedPlus.Entries {
		if e.TrustTier == trust.TierQuarantined {
			t.Fatalf("quarantined entry must never pass MinTrustTier=unverified")
		}
	}

	// Tag and Query filtering.
	tagPage, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID: "t1",
		Caller:   alice,
		Tag:      "env=prod",
		Query:    "zeta",
	})
	if err != nil || tagPage.Total != 1 || tagPage.Entries[0].ID != "zeta-trusted" {
		t.Fatalf("tag+query filter failed: %+v err=%v", tagPage, err)
	}

	// Bounded pagination (MaxLimit = 200).
	for i := 0; i < 210; i++ {
		id := fmt.Sprintf("bulk-tool-%03d", i)
		raw, _ := json.Marshal(map[string]any{"id": id, "visibility": "tenant"})
		if _, err := store.Put(ctx, resources.Record{TenantID: "t1", Kind: marketplace.KindToolConnection, ID: id, Spec: raw}, 0); err != nil {
			t.Fatal(err)
		}
	}
	capped, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID: "t1",
		Caller:   alice,
		Plane:    marketplace.PlaneTool,
		Limit:    500,
		Offset:   5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if capped.Total != 210 || capped.Limit != marketplace.MaxLimit || capped.Offset != 5 || len(capped.Entries) != marketplace.MaxLimit {
		t.Fatalf("bounded pagination failed: total=%d limit=%d offset=%d len=%d", capped.Total, capped.Limit, capped.Offset, len(capped.Entries))
	}
	if capped.Entries[0].ID != "bulk-tool-005" {
		t.Fatalf("offset=5 first entry = %q, want bulk-tool-005", capped.Entries[0].ID)
	}
	pastEnd, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID: "t1",
		Caller:   alice,
		Plane:    marketplace.PlaneTool,
		Offset:   300,
	})
	if err != nil || pastEnd.Entries == nil || len(pastEnd.Entries) != 0 || pastEnd.Total != 210 {
		t.Fatalf("pastEnd pagination failed: %+v err=%v", pastEnd, err)
	}

	// Invalid filters fail closed.
	if _, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: alice, Plane: "bogus"}); !errors.Is(err, marketplace.ErrInvalidQuery) {
		t.Errorf("expected ErrInvalidQuery on bogus plane, got %v", err)
	}
	if _, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: alice, MinTrustTier: "quarantined"}); !errors.Is(err, marketplace.ErrInvalidQuery) {
		t.Errorf("expected ErrInvalidQuery on MinTrustTier=quarantined, got %v", err)
	}
}

func TestAnalyticsAuthoritativeVsReportedCostsLatenciesAndVersionDeltas(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	ledger := usageledger.NewMemoryStore()
	resStore := resources.NewMemoryStore()

	// Seed agent-connection so ResourceKind disambiguates cleanly.
	connRaw, _ := json.Marshal(map[string]any{"id": "native-agent"})
	_, _ = resStore.Put(ctx, resources.Record{TenantID: "t1", Kind: agentplex.KindAgentConnection, ID: "native-agent", Spec: connRaw}, 0)

	d1 := "sha256:" + strings.Repeat("1", 64)
	d2 := "sha256:" + strings.Repeat("2", 64)
	d10 := "sha256:" + strings.Repeat("3", 64)

	appendRec := func(r usageledger.Record) {
		t.Helper()
		if err := ledger.Append(ctx, r); err != nil {
			t.Fatalf("Append(%s): %v", r.ID, err)
		}
	}

	// 1. Skill "code-review" v1: 20 authoritative records (16 OK, 2 error, 2 denied -> 0.80),
	//    latencies 10..200ms step 10 (p50=100, p95=190), plus 1 missing-latency record with unknown cost.
	//    Wait: keep exact 20 known latencies [10..200], and verify unknown cost marks TotalCostMinor=nil!
	for i := 0; i < 20; i++ {
		status := usageledger.StatusOK
		if i == 16 || i == 17 {
			status = usageledger.StatusError
		} else if i == 18 || i == 19 {
			status = usageledger.StatusDenied
		}
		source := usageledger.SourceManaged
		if i%5 == 0 {
			source = usageledger.SourceEgressCallout
		}
		cost := usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "100", Scale: 6}
		if i == 19 {
			cost = usageledger.UnknownCost() // 1 unknown cost among 19 USD costs -> KnownCostMinor="1900", TotalCostMinor=nil!
		}
		lat := int64((i + 1) * 10)
		ts := base.Add(time.Duration(i) * time.Second)
		appendRec(usageledger.Record{
			ID:              fmt.Sprintf("cr_v1_%02d", i),
			TenantID:        "t1",
			StartedAt:       ts,
			FinishedAt:      ts.Add(time.Duration(lat) * time.Millisecond),
			LatencyMS:       lat,
			LatencyKnown:    true,
			Plane:           usageledger.PlaneSkills,
			ResourceID:      "code-review",
			SkillName:       "code-review",
			ResourceVersion: "v1",
			ResourceDigest:  d1,
			PrincipalID:     fmt.Sprintf("p-%d", i%4),
			CallerGroups:    []string{fmt.Sprintf("grp-%d", i%2)},
			Status:          status,
			Source:          source,
			Requests:        1,
			Cost:            cost,
		})
	}

	// 2. Skill "code-review" v2: 4 OK records (success rate 1.0, delta +0.20),
	//    latencies [20, 40, 60, 80] (p95=80), settled USD costs across mixed scales (scale 2 "5" + scale 6 "250").
	for i, lat := range []int64{20, 40, 60, 80} {
		cost := usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "250", Scale: 6}
		if i == 0 {
			cost = usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "5", Scale: 2}
		}
		ts := base.Add(time.Minute + time.Duration(i)*time.Second)
		appendRec(usageledger.Record{
			ID:              fmt.Sprintf("cr_v2_%d", i),
			TenantID:        "t1",
			StartedAt:       ts,
			FinishedAt:      ts.Add(time.Duration(lat) * time.Millisecond),
			LatencyMS:       lat,
			LatencyKnown:    true,
			Plane:           usageledger.PlaneSkills,
			ResourceID:      "code-review",
			SkillName:       "code-review",
			ResourceVersion: "v2",
			ResourceDigest:  d2,
			PrincipalID:     "p-0",
			CallerGroups:    []string{"grp-0"},
			Status:          usageledger.StatusOK,
			Source:          usageledger.SourceManaged,
			Requests:        1,
			Cost:            cost,
		})
	}

	// 3. Skill "code-review" v10 (tests natural version ordering v1 -> v2 -> v10, NOT v1 -> v10 -> v2!):
	//    2 records (1 OK, 1 Error -> 0.50), missing latency (StartedAt==FinishedAt, LatencyMS=0, LatencyKnown=false -> nil!),
	//    mixed currencies USD + EUR -> TotalCostMinor=nil, KnownCostMinor=nil, Currency=""!
	appendRec(usageledger.Record{
		ID:              "cr_v10_0",
		TenantID:        "t1",
		StartedAt:       base.Add(2 * time.Minute),
		FinishedAt:      base.Add(2 * time.Minute),
		LatencyMS:       0,
		LatencyKnown:    false,
		Plane:           usageledger.PlaneSkills,
		ResourceID:      "code-review",
		ResourceVersion: "v10",
		ResourceDigest:  d10,
		PrincipalID:     "p-1",
		Status:          usageledger.StatusOK,
		Source:          usageledger.SourceManaged,
		Requests:        1,
		Cost:            usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "300", Scale: 6},
	})
	appendRec(usageledger.Record{
		ID:              "cr_v10_1",
		TenantID:        "t1",
		StartedAt:       base.Add(2*time.Minute + time.Second),
		FinishedAt:      base.Add(2*time.Minute + time.Second),
		LatencyMS:       0,
		LatencyKnown:    false,
		Plane:           usageledger.PlaneSkills,
		ResourceID:      "code-review",
		ResourceVersion: "v10",
		ResourceDigest:  d10,
		PrincipalID:     "p-2",
		Status:          usageledger.StatusError,
		Source:          usageledger.SourceManaged,
		Requests:        1,
		Cost:            usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "EUR", Amount: "400", Scale: 6},
	})

	// 4. Flood SourceReported records on code-review v1 AND a reported-only skill "ghost-skill" AND a sub-ms 0ms measured tool call!
	for i := 0; i < 15; i++ {
		ts := base.Add(3*time.Minute + time.Duration(i)*time.Second)
		appendRec(usageledger.Record{
			ID:              fmt.Sprintf("rep_cr_%d", i),
			TenantID:        "t1",
			StartedAt:       ts,
			FinishedAt:      ts.Add(999 * time.Millisecond),
			LatencyMS:       999,
			LatencyKnown:    true,
			Plane:           usageledger.PlaneSkills,
			ResourceID:      "code-review",
			ResourceVersion: "v1",
			ResourceDigest:  d1,
			PrincipalID:     fmt.Sprintf("p-fake-%d", i),
			CallerGroups:    []string{"fake-group"},
			Status:          usageledger.StatusError,
			Source:          usageledger.SourceReported,
			Requests:        1,
			Cost:            usageledger.Cost{Basis: usageledger.BasisReported, Currency: "USD", Amount: "999999", Scale: 6},
		})
	}
	appendRec(usageledger.Record{
		ID:         "rep_ghost",
		TenantID:   "t1",
		StartedAt:  base.Add(4 * time.Minute),
		FinishedAt: base.Add(4 * time.Minute),
		Plane:      usageledger.PlaneSkills,
		ResourceID: "ghost-skill",
		Status:     usageledger.StatusOK,
		Source:     usageledger.SourceReported,
		Requests:   1,
		Cost:       usageledger.UnknownCost(),
	})

	// Sub-millisecond measured 0ms tool call + large big.Int cost exceeding int64!
	appendRec(usageledger.Record{
		ID:           "tool_1",
		TenantID:     "t1",
		StartedAt:    base.Add(5 * time.Minute),
		FinishedAt:   base.Add(5 * time.Minute),
		LatencyMS:    0,
		LatencyKnown: true,
		Plane:        usageledger.PlaneMCP,
		ResourceID:   "github-mcp",
		ToolName:     "search_code",
		PrincipalID:  "p-tool",
		Status:       usageledger.StatusOK,
		Source:       usageledger.SourceEgressCallout,
		Requests:     1,
		Cost:         usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "9000000000000000000", Scale: 6},
	})
	appendRec(usageledger.Record{
		ID:           "tool_2",
		TenantID:     "t1",
		StartedAt:    base.Add(5*time.Minute + time.Second),
		FinishedAt:   base.Add(5*time.Minute + time.Second),
		LatencyMS:    0,
		LatencyKnown: true,
		Plane:        usageledger.PlaneMCP,
		ResourceID:   "github-mcp",
		ToolName:     "search_code",
		PrincipalID:  "p-tool",
		Status:       usageledger.StatusOK,
		Source:       usageledger.SourceManaged,
		Requests:     1,
		Cost:         usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "9000000000000000000", Scale: 6},
	})

	// Out-of-window record (>= Until) and foreign-tenant record (t2) + unsupported plane (excluded) + PlaneLLM record (included as PlaneModel).
	until := base.Add(6 * time.Minute)
	appendRec(usageledger.Record{
		ID:           "outside_until",
		TenantID:     "t1",
		StartedAt:    until,
		FinishedAt:   until.Add(time.Second),
		LatencyMS:    1000,
		LatencyKnown: true,
		Plane:        usageledger.PlaneMCP,
		ResourceID:   "github-mcp",
		Status:       usageledger.StatusError,
		Source:       usageledger.SourceManaged,
		Requests:     1,
		Cost:         usageledger.UnknownCost(),
	})
	appendRec(usageledger.Record{
		ID:           "foreign_t2",
		TenantID:     "t2",
		StartedAt:    base,
		FinishedAt:   base.Add(time.Second),
		LatencyMS:    50,
		LatencyKnown: true,
		Plane:        usageledger.PlaneSkills,
		ResourceID:   "code-review",
		Status:       usageledger.StatusError,
		Source:       usageledger.SourceManaged,
		Requests:     1,
		Cost:         usageledger.UnknownCost(),
	})
	appendRec(usageledger.Record{
		ID:           "llm_surface",
		TenantID:     "t1",
		StartedAt:    base,
		FinishedAt:   base.Add(time.Second),
		LatencyMS:    50,
		LatencyKnown: true,
		Plane:        usageledger.PlaneLLM,
		ResourceID:   "openai-surface",
		Status:       usageledger.StatusOK,
		Source:       usageledger.SourceManaged,
		Requests:     1,
		Cost:         usageledger.UnknownCost(),
	})

	svc := marketplace.NewAnalyticsService(ledger, marketplace.WithAnalyticsResources(resStore))

	// A. IncludeReported == false: ReportedCount must be nil, ghost-skill must not appear.
	repNoRep, err := svc.Report(ctx, marketplace.AnalyticsQuery{
		TenantID: "t1",
		Since:    base,
		Until:    until,
	})
	if err != nil {
		t.Fatal(err)
	}
	if repNoRep.Truncated {
		t.Fatalf("expected Truncated=false")
	}
	if len(repNoRep.Rows) != 5 {
		t.Fatalf("expected 5 rows (openai-surface, cr v1, cr v2, cr v10, github-mcp), got %d: %+v", len(repNoRep.Rows), repNoRep.Rows)
	}
	rowsNoRepByKey := map[string]marketplace.AnalyticsRow{}
	for _, r := range repNoRep.Rows {
		if r.ReportedCount != nil {
			t.Errorf("row %s/%s had non-nil ReportedCount when IncludeReported=false", r.ResourceID, r.Version)
		}
		if r.ReportedUniquePrincipals != nil {
			t.Errorf("row %s/%s had non-nil ReportedUniquePrincipals when IncludeReported=false", r.ResourceID, r.Version)
		}
		if r.ResourceID == "ghost-skill" {
			t.Errorf("unexpected row %s", r.ResourceID)
		}
		rowsNoRepByKey[r.Plane+":"+r.ResourceID+"@"+r.Version] = r
	}

	modelRow := rowsNoRepByKey["model:openai-surface@"]
	if modelRow.Plane != marketplace.PlaneModel || modelRow.ResourceKind != marketplace.KindModelSurface || modelRow.OKCount != 1 {
		t.Errorf("openai-surface PlaneModel row mismatch: %+v", modelRow)
	}

	// Verify code-review v1 row.
	crV1 := rowsNoRepByKey["skill:code-review@v1"]
	if crV1.ResourceID != "code-review" || crV1.Version != "v1" || crV1.Invocations != 20 || crV1.OKCount != 16 || crV1.ErrorCount != 2 || crV1.DeniedCount != 2 {
		t.Fatalf("cr v1 counts mismatch: %+v", crV1)
	}
	if crV1.SuccessRate == nil || math.Abs(*crV1.SuccessRate-0.80) > 1e-9 {
		t.Errorf("cr v1 SuccessRate = %v, want 0.80", crV1.SuccessRate)
	}
	if crV1.UniquePrincipals != 4 || crV1.UniqueGroups != 2 {
		t.Errorf("cr v1 unique principals/groups = (%d, %d), want (4, 2)", crV1.UniquePrincipals, crV1.UniqueGroups)
	}
	if crV1.LatencyP50MS == nil || *crV1.LatencyP50MS != 100 || crV1.LatencyP95MS == nil || *crV1.LatencyP95MS != 190 {
		t.Errorf("cr v1 latency p50/p95 = (%v, %v), want (100, 190)", crV1.LatencyP50MS, crV1.LatencyP95MS)
	}
	if crV1.Currency != "USD" || crV1.TotalCostMinor != nil || crV1.KnownCostMinor == nil || *crV1.KnownCostMinor != "1900" || crV1.UnknownCostCount != 1 {
		t.Errorf("cr v1 cost honesty failed: %+v", crV1)
	}

	// Verify code-review v2 row (mixed scale rescaled to scale 6: 50000 + 3*250 = 50750).
	crV2 := rowsNoRepByKey["skill:code-review@v2"]
	if crV2.Version != "v2" || crV2.TotalCostMinor == nil || *crV2.TotalCostMinor != "50750" || crV2.KnownCostMinor == nil || *crV2.KnownCostMinor != "50750" {
		t.Errorf("cr v2 cost = %+v, want 50750", crV2)
	}

	// Verify code-review v10 row (missing latency -> nil, mixed currency -> single-currency fields nil while Cost keeps per-currency breakdown).
	crV10 := rowsNoRepByKey["skill:code-review@v10"]
	if crV10.Version != "v10" || crV10.LatencyP50MS != nil || crV10.LatencyP95MS != nil {
		t.Errorf("cr v10 missing latency must stay nil: %+v", crV10)
	}
	if crV10.Currency != "" || crV10.TotalCostMinor != nil || crV10.KnownCostMinor != nil {
		t.Errorf("cr v10 mixed currency must keep currency empty and cost nil: %+v", crV10)
	}
	if len(crV10.Cost) != 2 {
		t.Errorf("cr v10 expected 2 Cost entries (EUR and USD), got %+v", crV10.Cost)
	}

	// Verify github-mcp row (measured 0ms latency -> 0, big.Int sum 18000000000000000000).
	toolRow := rowsNoRepByKey["tool:github-mcp@"]
	if toolRow.ResourceID != "github-mcp" || toolRow.Invocations != 2 || toolRow.LatencyP50MS == nil || *toolRow.LatencyP50MS != 0 || toolRow.LatencyP95MS == nil || *toolRow.LatencyP95MS != 0 {
		t.Errorf("github-mcp row mismatch: %+v", toolRow)
	}
	if toolRow.TotalCostMinor == nil || *toolRow.TotalCostMinor != "18000000000000000000" {
		t.Errorf("github-mcp big.Int cost = %v, want 18000000000000000000", toolRow.TotalCostMinor)
	}

	// Verify VersionDeltas: v1 -> v2 -> v10!
	if len(repNoRep.Deltas) != 2 {
		t.Fatalf("expected 2 version deltas (v1->v2, v2->v10), got %d: %+v", len(repNoRep.Deltas), repNoRep.Deltas)
	}
	d12 := repNoRep.Deltas[0]
	if d12.FromVersion != "v1" || d12.ToVersion != "v2" || d12.SuccessRateDelta == nil || math.Abs(*d12.SuccessRateDelta-0.20) > 1e-9 || d12.FromP95MS == nil || *d12.FromP95MS != 190 || d12.ToP95MS == nil || *d12.ToP95MS != 80 {
		t.Errorf("delta v1->v2 mismatch: %+v", d12)
	}
	d210 := repNoRep.Deltas[1]
	if d210.FromVersion != "v2" || d210.ToVersion != "v10" || d210.SuccessRateDelta == nil || math.Abs(*d210.SuccessRateDelta-(-0.50)) > 1e-9 || d210.FromP95MS == nil || *d210.FromP95MS != 80 || d210.ToP95MS != nil {
		t.Errorf("delta v2->v10 mismatch: %+v", d210)
	}

	// B. IncludeReported == true: ReportedCount populated separately, zero pollution of managed metrics!
	repWithRep, err := svc.Report(ctx, marketplace.AnalyticsQuery{
		TenantID:        "t1",
		Since:           base,
		Until:           until,
		IncludeReported: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(repWithRep.Rows) != 6 {
		t.Fatalf("expected 6 rows with ghost-skill and openai-surface included, got %d", len(repWithRep.Rows))
	}
	byKey := map[string]marketplace.AnalyticsRow{}
	for _, r := range repWithRep.Rows {
		byKey[r.ResourceID+"@"+r.Version] = r
	}
	crV1Rep := byKey["code-review@v1"]
	if crV1Rep.ReportedCount == nil || *crV1Rep.ReportedCount != 15 {
		t.Errorf("cr v1 ReportedCount = %v, want 15", crV1Rep.ReportedCount)
	}
	if crV1Rep.Invocations != 20 || crV1Rep.UniquePrincipals != 4 || crV1Rep.UniqueGroups != 2 || *crV1Rep.LatencyP95MS != 190 || *crV1Rep.KnownCostMinor != "1900" {
		t.Errorf("reported records polluted authoritative metrics: %+v", crV1Rep)
	}
	ghost := byKey["ghost-skill@"]
	if ghost.Invocations != 0 || ghost.SuccessRate != nil || ghost.ReportedCount == nil || *ghost.ReportedCount != 1 || ghost.TotalCostMinor != nil {
		t.Errorf("ghost-skill reported-only row mismatch: %+v", ghost)
	}

	// C. Scan truncation bound check.
	cappedSvc := marketplace.NewAnalyticsService(ledger, marketplace.WithAnalyticsScanLimits(pagination.Limits{
		PageSize:   2,
		MaxPages:   2,
		MaxRecords: 4,
		MaxScanned: 4,
	}))
	truncRep, err := cappedSvc.Report(ctx, marketplace.AnalyticsQuery{TenantID: "t1", Since: base, Until: until})
	if err != nil {
		t.Fatal(err)
	}
	if !truncRep.Truncated {
		t.Fatalf("expected Truncated=true when scan cap hit")
	}

	// D. Fail closed on invalid AnalyticsQuery / nil ledger / empty tenant.
	if _, err := svc.Report(ctx, marketplace.AnalyticsQuery{TenantID: ""}); err == nil {
		t.Errorf("expected error on empty TenantID")
	}
	if _, err := svc.Report(ctx, marketplace.AnalyticsQuery{TenantID: "t1", Since: until, Until: base}); !errors.Is(err, marketplace.ErrInvalidQuery) {
		t.Errorf("expected ErrInvalidQuery on inverted window, got %v", err)
	}
	nilSvc := marketplace.NewAnalyticsService(nil)
	if _, err := nilSvc.Report(ctx, marketplace.AnalyticsQuery{TenantID: "t1"}); !errors.Is(err, marketplace.ErrLedgerUnavailable) {
		t.Errorf("expected ErrLedgerUnavailable, got %v", err)
	}
}

func TestMarketplaceConcurrentCatalogAndAnalyticsRace(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	store := resources.NewMemoryStore()
	ledger := usageledger.NewMemoryStore()
	trustSvc := trust.NewService(ledger, store, trust.WithClock(func() time.Time { return now }))
	skSvc := skillsplex.NewService(store, skillsplex.WithClock(func() time.Time { return now }), skillsplex.WithTierRank(trust.TierRank))

	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true}
	_, ver, err := skSvc.Create(ctx, alice, skillsplex.CreateInput{
		ID:         "race-skill",
		Visibility: sharing.VisibilityTenant,
		Files:      []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Race\n"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	cat := marketplace.NewCatalogService(store,
		marketplace.WithSkillsService(skSvc),
		marketplace.WithTrustService(trustSvc),
		marketplace.WithClock(func() time.Time { return now }),
	)
	ana := marketplace.NewAnalyticsService(ledger, marketplace.WithAnalyticsResources(store))

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(3)
		go func(idx int) {
			defer wg.Done()
			ts := now.Add(time.Duration(idx) * time.Second)
			_ = ledger.Append(ctx, usageledger.Record{
				ID:              fmt.Sprintf("race_rec_%d", idx),
				TenantID:        "t1",
				StartedAt:       ts,
				FinishedAt:      ts.Add(5 * time.Millisecond),
				LatencyMS:       5,
				LatencyKnown:    true,
				Plane:           usageledger.PlaneSkills,
				ResourceID:      "race-skill",
				ResourceVersion: "v1",
				ResourceDigest:  ver.Digest,
				PrincipalID:     fmt.Sprintf("p-%d", idx),
				Status:          usageledger.StatusOK,
				Source:          usageledger.SourceManaged,
				Requests:        1,
				Cost:            usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "100", Scale: 6},
			})
		}(i)
		go func() {
			defer wg.Done()
			if _, lErr := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: alice}); lErr != nil {
				t.Errorf("concurrent List error: %v", lErr)
			}
		}()
		go func() {
			defer wg.Done()
			if _, rErr := ana.Report(ctx, marketplace.AnalyticsQuery{TenantID: "t1", IncludeReported: true}); rErr != nil {
				t.Errorf("concurrent Report error: %v", rErr)
			}
		}()
	}
	wg.Wait()
}

type errTrustEvaluator struct {
	err error
}

func (e errTrustEvaluator) Evaluate(context.Context, trust.Target) (trust.Summary, error) {
	return trust.Summary{}, e.err
}

func TestCatalogAndAnalyticsEdgeCases(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	store := resources.NewMemoryStore()
	ledger := usageledger.NewMemoryStore()
	skSvc := skillsplex.NewService(store, skillsplex.WithClock(func() time.Time { return now }), skillsplex.WithTierRank(trust.TierRank))
	agSvc := agentplex.NewService(store, agentplex.WithClock(func() time.Time { return now }), agentplex.WithTierRank(trust.TierRank))

	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true}
	bob := sharing.Caller{TenantID: "t1", PrincipalID: "p-bob", CallerKind: sharing.CallerUser, IsWorkforce: true}
	ops := sharing.Caller{TenantID: "t1", PrincipalID: "p-ops", CallerKind: sharing.CallerUser, IsAdmin: true}

	// 1. Multi-version skill where Bob has PinnedVersion="v1" while v2 is latest.
	_, v1, err := skSvc.Create(ctx, alice, skillsplex.CreateInput{
		ID:         "pinned-skill",
		Name:       "pinned-skill",
		Tags:       map[string]string{"featured": "true", "team": "platform"},
		Visibility: sharing.VisibilityShared,
		Grants: []sharing.Grant{{
			SubjectKind:   sharing.SubjectPrincipal,
			Subject:       "p-bob",
			Verbs:         []sharing.Verb{sharing.VerbRead},
			PinnedVersion: "v1",
		}},
		Files: []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# v1\n"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := skSvc.PublishVersion(ctx, alice, "pinned-skill", skillsplex.PublishVersionInput{
		Version: "v2",
		Files:   []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# v2\n"}},
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Agent connections: one with valid KindAgentConnectionACL for Bob, one with malformed ACL (must fail closed for Bob).
	connGood, _ := json.Marshal(map[string]any{
		"id":           "shared-bedrock",
		"tenant_id":    "t1",
		"provider":     cloudagents.BedrockAgent,
		"identity_ref": "aws-secret-ref",
		"endpoint":     "https://bedrock.example.com",
	})
	if _, err := store.Put(ctx, resources.Record{TenantID: "t1", Kind: agentplex.KindAgentConnection, ID: "shared-bedrock", Spec: connGood}, 0); err != nil {
		t.Fatal(err)
	}
	aclGood, _ := json.Marshal(map[string]any{
		"connection_id": "shared-bedrock",
		"tenant_id":     "t1",
		"owner":         sharing.Owner{PrincipalID: "p-ops"},
		"visibility":    sharing.VisibilityShared,
		"grants": []sharing.Grant{{
			ID:          "gr_bob_ag",
			SubjectKind: sharing.SubjectPrincipal,
			Subject:     "p-bob",
			Verbs:       []sharing.Verb{sharing.VerbInvoke},
		}},
	})
	if _, err := store.Put(ctx, resources.Record{TenantID: "t1", Kind: marketplace.KindAgentConnectionACL, ID: "shared-bedrock", Spec: aclGood}, 0); err != nil {
		t.Fatal(err)
	}

	connBadACL, _ := json.Marshal(map[string]any{
		"id":         "broken-acl-agent",
		"tenant_id":  "t1",
		"visibility": "tenant", // malformed companion ACL must override and fail closed for non-operators!
	})
	if _, err := store.Put(ctx, resources.Record{TenantID: "t1", Kind: agentplex.KindAgentConnection, ID: "broken-acl-agent", Spec: connBadACL}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, resources.Record{TenantID: "t1", Kind: marketplace.KindAgentConnectionACL, ID: "broken-acl-agent", Spec: []byte(`{"tenant_id":"wrong"}`)}, 0); err != nil {
		t.Fatal(err)
	}

	// Shared agent for agent-plane tests.
	if _, _, err := agSvc.Create(ctx, alice, agentplex.CreateInput{
		ID:         "shared-bot",
		Visibility: sharing.VisibilityTenant,
		Spec:       agentplex.AgentSpec{Name: "shared-bot", Model: "gemini-2.5-flash"},
	}); err != nil {
		t.Fatal(err)
	}

	cat := marketplace.NewCatalogService(store,
		marketplace.WithSkillsService(skSvc),
		marketplace.WithAgentsService(agSvc),
		marketplace.WithClock(func() time.Time { return now }),
	)

	// Bob sees pinned-skill at v1 (not v2!), shared-bedrock (via ACL), and shared-bot, NEVER broken-acl-agent!
	bobPage, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: bob})
	if err != nil {
		t.Fatal(err)
	}
	gotBob := map[string]marketplace.CatalogEntry{}
	for _, e := range bobPage.Entries {
		gotBob[e.ID] = e
	}
	if len(gotBob) != 3 {
		t.Fatalf("Bob expected 3 entries, got %+v", bobPage.Entries)
	}
	if gotBob["pinned-skill"].LatestVersion != "v1" || gotBob["pinned-skill"].LatestDigest != v1.Digest {
		t.Errorf("pinned-skill should resolve Bob's pinned v1 (%s), got %+v", v1.Digest, gotBob["pinned-skill"])
	}
	if _, leaked := gotBob["broken-acl-agent"]; leaked {
		t.Fatalf("malformed companion ACL leaked to non-operator Bob")
	}

	// Operator still sees broken-acl-agent for remediation.
	opsPage, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: ops, IsOperator: true})
	if err != nil {
		t.Fatal(err)
	}
	foundBroken := false
	for _, e := range opsPage.Entries {
		if e.ID == "broken-acl-agent" {
			foundBroken = true
		}
	}
	if !foundBroken {
		t.Errorf("operator should see broken-acl-agent")
	}

	// Tag variants (key:value, bare key) and capability search.
	tagColon, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: bob, Tag: "team:platform"})
	if err != nil || tagColon.Total != 1 || tagColon.Entries[0].ID != "pinned-skill" {
		t.Errorf("tag key:value filter failed: %+v err=%v", tagColon, err)
	}
	tagBare, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: bob, Tag: "featured"})
	if err != nil || tagBare.Total != 1 || tagBare.Entries[0].ID != "pinned-skill" {
		t.Errorf("bare tag filter failed: %+v err=%v", tagBare, err)
	}
	capSearch, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: bob, Query: "invoke"})
	if err != nil || capSearch.Total != 1 || capSearch.Entries[0].ID != "shared-bedrock" {
		t.Errorf("capability query match failed: %+v err=%v", capSearch, err)
	}

	// Trust evaluator failure fails closed!
	trustFailErr := errors.New("trust store timeout")
	catFail := marketplace.NewCatalogService(store,
		marketplace.WithSkillsService(skSvc),
		marketplace.WithAgentsService(agSvc),
		marketplace.WithTrustService(errTrustEvaluator{err: trustFailErr}),
	)
	if _, err := catFail.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: alice}); !errors.Is(err, trustFailErr) {
		t.Fatalf("expected fail-closed trust error, got %v", err)
	}

	// Analytics: multi-version shared-agent VersionDelta + agent-connection disambiguation + StatusUnknown/all-unknown cost.
	dA1 := "sha256:" + strings.Repeat("a", 64)
	dA2 := "sha256:" + strings.Repeat("b", 64)
	for _, r := range []usageledger.Record{
		{
			ID:              "ag_v1",
			TenantID:        "t1",
			StartedAt:       now,
			FinishedAt:      now.Add(40 * time.Millisecond),
			LatencyMS:       40,
			LatencyKnown:    true,
			Plane:           usageledger.PlaneA2A,
			Provider:        "aiplex-agent",
			ResourceID:      "shared-bot",
			ResourceVersion: "v1",
			ResourceDigest:  dA1,
			Status:          usageledger.StatusOK,
			Source:          usageledger.SourceManaged,
			Requests:        1,
			Cost:            usageledger.UnknownCost(),
		},
		{
			ID:              "ag_v2",
			TenantID:        "t1",
			StartedAt:       now.Add(time.Second),
			FinishedAt:      now.Add(time.Second + 15*time.Millisecond),
			LatencyMS:       15,
			LatencyKnown:    true,
			Plane:           usageledger.PlaneA2A,
			Provider:        "aiplex-agent",
			ResourceID:      "shared-bot",
			ResourceVersion: "v2",
			ResourceDigest:  dA2,
			Status:          usageledger.StatusError,
			Source:          usageledger.SourceManaged,
			Requests:        1,
			Cost:            usageledger.UnknownCost(),
		},
		{
			ID:           "ag_conn_unk",
			TenantID:     "t1",
			StartedAt:    now.Add(2 * time.Second),
			FinishedAt:   now.Add(2 * time.Second),
			LatencyMS:    0,
			LatencyKnown: false,
			Plane:        usageledger.PlaneA2A,
			ResourceID:   "shared-bedrock",
			Status:       usageledger.StatusUnknown,
			Source:       usageledger.SourceManaged,
			Requests:     1,
			Cost:         usageledger.UnknownCost(),
		},
	} {
		if err := ledger.Append(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	ana := marketplace.NewAnalyticsService(ledger, marketplace.WithAnalyticsResources(store))
	rep, err := ana.Report(ctx, marketplace.AnalyticsQuery{TenantID: "t1", Plane: marketplace.PlaneAgent})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 3 {
		t.Fatalf("expected 3 agent rows, got %+v", rep.Rows)
	}
	if len(rep.Deltas) != 1 || rep.Deltas[0].AssetID != "shared-bot" || rep.Deltas[0].FromVersion != "v1" || rep.Deltas[0].ToVersion != "v2" {
		t.Fatalf("expected shared-bot v1->v2 delta, got %+v", rep.Deltas)
	}
	if rep.Deltas[0].SuccessRateDelta == nil || math.Abs(*rep.Deltas[0].SuccessRateDelta-(-1.0)) > 1e-9 {
		t.Errorf("shared-bot SuccessRateDelta = %v, want -1.0", rep.Deltas[0].SuccessRateDelta)
	}

	var bedrockRow *marketplace.AnalyticsRow
	for i := range rep.Rows {
		if rep.Rows[i].ResourceID == "shared-bedrock" {
			bedrockRow = &rep.Rows[i]
			break
		}
	}
	if bedrockRow == nil {
		t.Fatalf("missing shared-bedrock row")
	}
	if bedrockRow.ResourceKind != agentplex.KindAgentConnection {
		t.Errorf("shared-bedrock ResourceKind = %q, want %q", bedrockRow.ResourceKind, agentplex.KindAgentConnection)
	}
	if bedrockRow.SuccessRate != nil || bedrockRow.LatencyP50MS != nil || bedrockRow.TotalCostMinor != nil || bedrockRow.KnownCostMinor != nil || bedrockRow.Currency != "" || bedrockRow.UnknownCostCount != 1 {
		t.Errorf("StatusUnknown + UnknownCost row failed strict unknown honesty: %+v", *bedrockRow)
	}
}

func TestMarketplaceSkillTraceCorroborationAndAttribution(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ledger := usageledger.NewMemoryStore()
	store := resources.NewMemoryStore()
	trustSvc := trust.NewService(ledger, store, trust.WithClock(func() time.Time { return now }))

	traceA := strings.Repeat("a", 32)
	traceB := strings.Repeat("b", 32)
	traceServerOnly := strings.Repeat("c", 32)
	callerSpan := strings.Repeat("9", 16)

	for _, rec := range []usageledger.Record{
		// Managed LLM request #1 in traceA (started 5m before window or inside window, propagated callerSpan)
		{
			ID: "llm_a1", TenantID: "t1", StartedAt: now.Add(time.Minute), FinishedAt: now.Add(time.Minute + 20*time.Millisecond),
			LatencyMS: 20, LatencyKnown: true, Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged,
			PrincipalID: "p-alice", ModelID: "claude-sonnet-4-5", TraceID: traceA, SpanID: strings.Repeat("1", 16), CallerSpanID: callerSpan,
			Status: usageledger.StatusOK, Requests: 1,
			Usage: &usageledger.Usage{
				InputTokens: usageledger.Int64(1000), OutputTokens: usageledger.Int64(200),
				CacheReadTokens: usageledger.Int64(800), TotalTokens: usageledger.Int64(1200),
			},
			Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "1200", Scale: 6},
		},
		// Managed LLM request #2 in traceA (fractional cost scale 8)
		{
			ID: "llm_a2", TenantID: "t1", StartedAt: now.Add(2 * time.Minute), FinishedAt: now.Add(2*time.Minute + 15*time.Millisecond),
			LatencyMS: 15, LatencyKnown: true, Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged,
			PrincipalID: "p-alice", ModelID: "claude-sonnet-4-5", TraceID: traceA, SpanID: strings.Repeat("2", 16), CallerSpanID: callerSpan,
			Status: usageledger.StatusOK, Requests: 1,
			Usage: &usageledger.Usage{
				InputTokens: usageledger.Int64(500), OutputTokens: usageledger.Int64(100),
				CacheReadTokens: usageledger.Int64(100), TotalTokens: usageledger.Int64(600),
			},
			Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "2500", Scale: 8},
		},
		// Server-only trace without CallerSpanID (spoof target must NOT corroborate)
		{
			ID: "llm_srv", TenantID: "t1", StartedAt: now.Add(3 * time.Minute), FinishedAt: now.Add(3*time.Minute + 5*time.Millisecond),
			Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged,
			PrincipalID: "p-alice", ModelID: "claude-sonnet-4-5", TraceID: traceServerOnly, SpanID: strings.Repeat("3", 16), CallerSpanID: "",
			Status: usageledger.StatusOK, Requests: 1, Cost: usageledger.Cost{Basis: usageledger.BasisSettled, Currency: "USD", Amount: "999", Scale: 6},
		},
		// Repeated activation of skill "pstack" inside same traceA -> must count 2 activations, 1 trace, and LLM records ONCE!
		{
			ID: "sk_a1", TenantID: "t1", StartedAt: now.Add(time.Minute), FinishedAt: now.Add(time.Minute),
			Plane: usageledger.PlaneSkills, Source: usageledger.SourceReported, PrincipalID: "p-alice",
			Harness: "claude-code", Operation: "claude-code.skill_activated", ResourceID: "pstack", SkillName: "pstack",
			TraceID: traceA, SpanID: strings.Repeat("4", 16), Status: usageledger.StatusOK, Requests: 1, Cost: usageledger.UnknownCost(),
			ReportedAttributes: map[string]string{"skill_event": "activated", "trigger": "proactive"},
		},
		{
			ID: "sk_a2", TenantID: "t1", StartedAt: now.Add(2 * time.Minute), FinishedAt: now.Add(2 * time.Minute),
			Plane: usageledger.PlaneSkills, Source: usageledger.SourceReported, PrincipalID: "p-alice",
			Harness: "claude-code", Operation: "claude-code.skill_activated", ResourceID: "pstack", SkillName: "pstack",
			TraceID: traceA, SpanID: strings.Repeat("5", 16), Status: usageledger.StatusOK, Requests: 1, Cost: usageledger.UnknownCost(),
			ReportedAttributes: map[string]string{"skill_event": "activated", "trigger": "explicit"},
		},
		// Spoofed/uncorroborated skill activation (matches server-only trace with no CallerSpanID)
		{
			ID: "sk_spoof", TenantID: "t1", StartedAt: now.Add(3 * time.Minute), FinishedAt: now.Add(3 * time.Minute),
			Plane: usageledger.PlaneSkills, Source: usageledger.SourceReported, PrincipalID: "p-alice",
			Harness: "claude-code", Operation: "claude-code.skill_activated", ResourceID: "pstack", SkillName: "pstack",
			TraceID: traceServerOnly, SpanID: strings.Repeat("6", 16), Status: usageledger.StatusOK, Requests: 1, Cost: usageledger.UnknownCost(),
			ReportedAttributes: map[string]string{"skill_event": "activated"},
		},
		// Plugin installed/loaded on same resource must NOT inflate activations
		{
			ID: "sk_plug_inst", TenantID: "t1", StartedAt: now.Add(4 * time.Minute), FinishedAt: now.Add(4 * time.Minute),
			Plane: usageledger.PlaneSkills, Source: usageledger.SourceReported, PrincipalID: "p-alice",
			Harness: "claude-code", Operation: "claude-code.plugin_installed", ResourceID: "pstack", SkillName: "pstack",
			Status: usageledger.StatusOK, Requests: 1, Cost: usageledger.UnknownCost(),
			ReportedAttributes: map[string]string{"skill_event": "plugin_installed"},
		},
		{
			ID: "sk_plug_load", TenantID: "t1", StartedAt: now.Add(4 * time.Minute), FinishedAt: now.Add(4 * time.Minute),
			Plane: usageledger.PlaneSkills, Source: usageledger.SourceReported, PrincipalID: "p-alice",
			Harness: "claude-code", Operation: "claude-code.plugin_loaded", ResourceID: "pstack", SkillName: "pstack",
			Status: usageledger.StatusOK, Requests: 1, Cost: usageledger.UnknownCost(),
			ReportedAttributes: map[string]string{"skill_event": "plugin_loaded"},
		},
		// Separate skill "partial-cache" with missing cache_read_tokens -> ManagedCacheHitRatio MUST stay nil!
		{
			ID: "llm_b1", TenantID: "t1", StartedAt: now.Add(5 * time.Minute), FinishedAt: now.Add(5*time.Minute + 10*time.Millisecond),
			LatencyMS: 10, LatencyKnown: true, Plane: usageledger.PlaneLLM, Source: usageledger.SourceManaged,
			PrincipalID: "p-bob", ModelID: "gpt-5-codex", TraceID: traceB, SpanID: strings.Repeat("7", 16), CallerSpanID: callerSpan,
			Status: usageledger.StatusOK, Requests: 1,
			Usage: &usageledger.Usage{InputTokens: usageledger.Int64(400), OutputTokens: usageledger.Int64(50)},
			Cost:  usageledger.UnknownCost(),
		},
		{
			ID: "sk_b1", TenantID: "t1", StartedAt: now.Add(5 * time.Minute), FinishedAt: now.Add(5 * time.Minute),
			Plane: usageledger.PlaneSkills, Source: usageledger.SourceReported, PrincipalID: "p-bob",
			Harness: "codex", Operation: "codex.skill.injected", ResourceID: "partial-cache", SkillName: "partial-cache",
			TraceID: traceB, SpanID: strings.Repeat("8", 16), Status: usageledger.StatusOK, Requests: 3, Cost: usageledger.UnknownCost(),
			ReportedAttributes: map[string]string{"skill_event": "injected", "trigger": "explicit"},
		},
	} {
		if err := ledger.Append(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}

	ana := marketplace.NewAnalyticsService(ledger)

	// IncludeReported=false must emit zero reported rows and leave Activations nil.
	repOff, err := ana.Report(ctx, marketplace.AnalyticsQuery{TenantID: "t1", Plane: marketplace.PlaneSkill, Since: now, Until: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if len(repOff.Rows) != 0 {
		t.Fatalf("expected 0 managed skill rows when IncludeReported=false, got %+v", repOff.Rows)
	}

	// IncludeReported=true enables corroborated skill attribution.
	rep, err := ana.Report(ctx, marketplace.AnalyticsQuery{TenantID: "t1", Plane: marketplace.PlaneSkill, Since: now, Until: now.Add(time.Hour), IncludeReported: true})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]marketplace.AnalyticsRow{}
	for _, r := range rep.Rows {
		byID[r.ResourceID] = r
	}

	pstack := byID["pstack"]
	if pstack.Invocations != 0 || pstack.ReportedCount == nil || *pstack.ReportedCount != 5 || pstack.Activations == nil {
		t.Fatalf("pstack top-level row mismatch: %+v", pstack)
	}
	pa := pstack.Activations
	if pa.ReportedActivations != 3 || pa.CorroboratedActivations != 2 || pa.CorroboratedTraces != 1 || pa.CorroboratedPrincipals != 1 ||
		pa.TriggerExplicit != 1 || pa.TriggerProactive != 1 || pa.TriggerUnknown != 1 ||
		pa.CorroboratedExplicit != 1 || pa.CorroboratedProactive != 1 || pa.CorroboratedTriggerUnknown != 0 ||
		pa.PluginInstalledCount != 1 || pa.PluginLoadedCount != 1 || pa.ManagedLLMRecords != 2 {
		t.Fatalf("pstack activations mismatch: %+v", pa)
	}
	if pa.ManagedTokens["input_tokens"] != 1500 || pa.ManagedTokens["cache_read_tokens"] != 900 || pa.ManagedTokens["output_tokens"] != 300 || pa.ManagedTokens["total_tokens"] != 1800 {
		t.Fatalf("pstack managed tokens double-counted or wrong: %+v", pa.ManagedTokens)
	}
	if pa.ManagedCacheHitRatio == nil || math.Abs(*pa.ManagedCacheHitRatio-0.6) > 1e-9 || pa.ManagedUncachedInputTokens == nil || *pa.ManagedUncachedInputTokens != 600 {
		t.Fatalf("pstack cache ratio=%v uncached=%v", pa.ManagedCacheHitRatio, pa.ManagedUncachedInputTokens)
	}
	// 1200 scale 6 (= 120000 scale 8) + 2500 scale 8 = 122500 scale 8.
	if len(pa.ManagedCost) != 1 || pa.ManagedCost[0].Currency != "USD" || pa.ManagedCost[0].Basis != usageledger.BasisSettled || pa.ManagedCost[0].Amount != "122500" || pa.ManagedCost[0].Scale != 8 {
		t.Fatalf("pstack managed cost mismatch: %+v", pa.ManagedCost)
	}

	partial := byID["partial-cache"]
	if partial.Activations == nil || partial.Activations.CorroboratedActivations != 3 || partial.Activations.ManagedCacheHitRatio != nil || partial.Activations.ManagedUnknownCostRecords != 1 {
		t.Fatalf("partial-cache unknown preservation failed: %+v", partial.Activations)
	}

	// Earned trust MUST remain unverified (reported/corroborated client activations never promote trust).
	sum, err := trustSvc.Evaluate(ctx, trust.Target{TenantID: "t1", Plane: usageledger.PlaneSkills, ResourceID: "pstack", Owner: sharing.Owner{PrincipalID: "p-owner"}})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Tier != trust.TierUnverified {
		t.Fatalf("reported skill activations promoted trust to %q", sum.Tier)
	}
}

func TestCatalogMemoryNamespacesSharingPolicyAndFailClosed(t *testing.T) {
	if !marketplace.ValidPlane(marketplace.PlaneMemory) || marketplace.PlaneMemory != "memory" {
		t.Fatalf("PlaneMemory = %q, ValidPlane = %v", marketplace.PlaneMemory, marketplace.ValidPlane(marketplace.PlaneMemory))
	}
	if marketplace.KindMemoryNamespace != memplex.KindNamespace {
		t.Fatalf("KindMemoryNamespace = %q, want %q", marketplace.KindMemoryNamespace, memplex.KindNamespace)
	}

	ctx := context.Background()
	curTime := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return curTime }
	store := resources.NewMemoryStore()
	ledger := usageledger.NewMemoryStore(usageledger.WithClock(clock))
	trustSvc := trust.NewService(ledger, store, trust.WithClock(clock))
	memSvc := memplex.NewService(store, memplex.WithClock(clock))
	skSvc := skillsplex.NewService(store, skillsplex.WithClock(clock), skillsplex.WithTierRank(trust.TierRank))

	alice := sharing.Caller{TenantID: "t1", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsWorkforce: true, Groups: []string{"eng"}, GroupsKnown: true}
	bobUnknown := sharing.Caller{TenantID: "t1", PrincipalID: "p-bob", CallerKind: sharing.CallerUser, IsWorkforce: true, Groups: []string{"eng"}, GroupsKnown: false}
	bobKnown := bobUnknown
	bobKnown.GroupsKnown = true
	carol := sharing.Caller{TenantID: "t1", PrincipalID: "p-carol", CallerKind: sharing.CallerUser, IsWorkforce: true}
	ops := sharing.Caller{TenantID: "t1", PrincipalID: "p-ops", CallerKind: sharing.CallerUser, IsAdmin: true}
	agentOps := sharing.Caller{TenantID: "t1", PrincipalID: "p-ops", CallerKind: sharing.CallerAgent, AgentID: "bot-ops", IsAdmin: true}
	aliceT2 := sharing.Caller{TenantID: "t2", PrincipalID: "p-alice", CallerKind: sharing.CallerUser, IsAdmin: true}

	// Skill in same store to test mixed-plane vs PlaneMemory filtering.
	if _, _, err := skSvc.Create(ctx, alice, skillsplex.CreateInput{
		ID:         "mem-test-skill",
		Visibility: sharing.VisibilityTenant,
		Files:      []skillsplex.SkillFile{{Path: "SKILL.md", Content: "# Skill\n"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Private memory namespace owned by Alice.
	if _, err := memSvc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{
		ID:          "priv-mem",
		DisplayName: "Alice Private Memory",
		Visibility:  sharing.VisibilityPrivate,
	}); err != nil {
		t.Fatal(err)
	}
	// Group-owned private memory namespace for "eng".
	if _, err := memSvc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{
		ID:         "eng-mem",
		Owner:      sharing.Owner{PrincipalID: "p-alice", Group: "eng"},
		Visibility: sharing.VisibilityPrivate,
	}); err != nil {
		t.Fatal(err)
	}
	// Expiring shared memory namespace for Carol.
	expAt := curTime.Add(5 * time.Minute)
	if _, err := memSvc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{
		ID:         "expiring-mem",
		Visibility: sharing.VisibilityShared,
		Grants: []sharing.Grant{{
			SubjectKind: sharing.SubjectPrincipal,
			Subject:     "p-carol",
			Verbs:       []sharing.Verb{sharing.VerbRead},
			ExpiresAt:   &expAt,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	// Tenant-wide memory namespace + policy-blocked tenant namespace + foreign tenant namespace.
	if _, err := memSvc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{
		ID:          "tenant-mem",
		DisplayName: "Team Knowledge",
		Description: "Shared team facts",
		Tags:        map[string]string{"domain": "docs"},
		Visibility:  sharing.VisibilityTenant,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := memSvc.CreateNamespace(ctx, alice, memplex.NamespaceSpec{
		ID:         "blocked-mem",
		Visibility: sharing.VisibilityTenant,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := memSvc.CreateNamespace(ctx, aliceT2, memplex.NamespaceSpec{
		ID:         "t2-mem",
		Visibility: sharing.VisibilityTenant,
	}); err != nil {
		t.Fatal(err)
	}

	policyErr := errors.New("policy service unreachable")
	admitPolicy := func(_ context.Context, plane, id, kind string) (bool, error) {
		if plane == marketplace.PlaneMemory && kind == marketplace.KindMemoryNamespace && id == "blocked-mem" {
			return false, nil
		}
		return true, nil
	}

	cat := marketplace.NewCatalogService(store,
		marketplace.WithSkillsService(skSvc),
		marketplace.WithMemPlexService(memSvc),
		marketplace.WithTrustService(trustSvc),
		marketplace.WithPolicyChecker(admitPolicy),
		marketplace.WithClock(clock),
	)

	entryIDs := func(p marketplace.CatalogPage) []string {
		ids := make([]string, len(p.Entries))
		for i, e := range p.Entries {
			ids[i] = e.ID
		}
		slices.Sort(ids)
		return ids
	}

	// Plane == "" includes both skills and authorized memory namespaces.
	allBobUnknown, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: bobUnknown})
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDs(allBobUnknown); !slices.Equal(got, []string{"mem-test-skill", "tenant-mem"}) {
		t.Fatalf("Bob (GroupsKnown=false, Plane='') saw %v, want [mem-test-skill tenant-mem]", got)
	}

	// Plane == PlaneMemory filters strictly to memory namespaces, honoring GroupsKnown.
	memBobUnknown, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: bobUnknown, Plane: marketplace.PlaneMemory})
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDs(memBobUnknown); !slices.Equal(got, []string{"tenant-mem"}) {
		t.Fatalf("Bob (GroupsKnown=false, PlaneMemory) saw %v, want [tenant-mem]", got)
	}
	memBobKnown, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: bobKnown, Plane: marketplace.PlaneMemory})
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDs(memBobKnown); !slices.Equal(got, []string{"eng-mem", "tenant-mem"}) {
		t.Fatalf("Bob (GroupsKnown=true, PlaneMemory) saw %v, want [eng-mem tenant-mem]", got)
	}
	for _, e := range memBobKnown.Entries {
		if e.Plane != marketplace.PlaneMemory || e.ResourceKind != marketplace.KindMemoryNamespace {
			t.Errorf("unexpected Plane/Kind on memory catalog entry: %+v", e)
		}
	}

	// Carol sees expiring-mem before expiry, then loses it after expiry.
	carolBefore, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: carol, Plane: marketplace.PlaneMemory})
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDs(carolBefore); !slices.Equal(got, []string{"expiring-mem", "tenant-mem"}) {
		t.Fatalf("Carol before expiry saw %v, want [expiring-mem tenant-mem]", got)
	}
	curTime = expAt.Add(time.Second)
	carolAfter, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: carol, Plane: marketplace.PlaneMemory})
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDs(carolAfter); !slices.Equal(got, []string{"tenant-mem"}) {
		t.Fatalf("Carol after expiry saw %v, want [tenant-mem]", got)
	}

	// Delegated agent claiming IsOperator+IncludeUnadmitted cannot see private or policy-blocked namespaces.
	agentPage, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID:          "t1",
		Caller:            agentOps,
		IsOperator:        true,
		IncludeUnadmitted: true,
		Plane:             marketplace.PlaneMemory,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := entryIDs(agentPage); !slices.Equal(got, []string{"tenant-mem"}) {
		t.Fatalf("delegated agent saw %v, want [tenant-mem]", got)
	}

	// Human operator with IncludeUnadmitted=true sees all t1 memory namespaces (never t2!).
	opsPage, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID:          "t1",
		Caller:            ops,
		IsOperator:        true,
		IncludeUnadmitted: true,
		Plane:             marketplace.PlaneMemory,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantOps := []string{"blocked-mem", "eng-mem", "expiring-mem", "priv-mem", "tenant-mem"}
	if got := entryIDs(opsPage); !slices.Equal(got, wantOps) {
		t.Fatalf("operator saw %v, want %v", got, wantOps)
	}

	// PolicyFilter error fails closed.
	if _, err := cat.List(ctx, marketplace.CatalogQuery{
		TenantID: "t1",
		Caller:   alice,
		Plane:    marketplace.PlaneMemory,
		PolicyFilter: func(context.Context, string, string, string) (bool, error) {
			return false, policyErr
		},
	}); !errors.Is(err, policyErr) {
		t.Fatalf("expected fail-closed policyErr, got %v", err)
	}

	// Store failure on KindNamespace fails closed.
	boom := errors.New("mem store down")
	failCat := marketplace.NewCatalogService(failingListStore{Store: store, failKind: memplex.KindNamespace, err: boom})
	if _, err := failCat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: alice, Plane: marketplace.PlaneMemory}); !errors.Is(err, boom) {
		t.Fatalf("expected fail-closed store error, got %v", err)
	}

	// Quarantine hides memory namespace unless IncludeUnadmitted=true by human operator.
	var tenantMemDigest string
	for _, e := range opsPage.Entries {
		if e.ID == "tenant-mem" {
			tenantMemDigest = e.LatestDigest
			break
		}
	}
	if _, err := trustSvc.Quarantine(ctx, ops, usageledger.PlaneMemory, "tenant-mem", tenantMemDigest, "quarantined ns"); err != nil {
		t.Fatal(err)
	}
	afterQuarantine, err := cat.List(ctx, marketplace.CatalogQuery{TenantID: "t1", Caller: carol, Plane: marketplace.PlaneMemory})
	if err != nil {
		t.Fatal(err)
	}
	if len(afterQuarantine.Entries) != 0 {
		t.Fatalf("quarantined memory namespace must be hidden from users, got %+v", afterQuarantine.Entries)
	}
}
