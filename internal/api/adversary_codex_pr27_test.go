package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func attachQuotaAndBudgetsToSharingEnv(t *testing.T, env *sharingTrustEnv, now time.Time, tenantBudgets ...budgets.Budget) *QuotaHost {
	t.Helper()
	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant-a",
		ID:          "skills-budget-policy",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests": {ID: "requests", Unit: "requests"},
			"usd":      {ID: "usd", Unit: "money", Currency: "USD", Scale: 6},
		},
		Accounts: []quotaplex.Account{{ID: "team", Priority: 10, TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{
			ID:    "tenant-active",
			Scope: quotaplex.Scope{Kind: "tenant"},
			Limit: 64,
		}},
	}
	cfg := QuotaHostConfig{
		MaxMembershipAge: time.Hour,
		Tenants:          []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{{
			ID:               "openai-chat",
			TenantID:         "tenant-a",
			Plane:            "llmplex",
			ResourceID:       "openai-surf",
			OperationID:      "compat.chat-completions",
			Model:            "mock-gpt",
			Profile:          quotaProfileRequests,
			FundingAccountID: "team",
			Provider:         "openai-compatible",
			Meters:           map[string]string{"requests": "requests"},
		}},
	}
	qHost, err := NewQuotaHost(context.Background(), cfg, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
	if err != nil {
		t.Fatalf("NewQuotaHost: %v", err)
	}
	for _, b := range tenantBudgets {
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := env.store.Put(context.Background(), resources.Record{
			TenantID: "tenant-a",
			Kind:     budgets.Kind,
			ID:       b.ID,
			Spec:     raw,
		}, 0); err != nil {
			t.Fatal(err)
		}
	}
	env.h.Quota = qHost
	env.h.AttachBudgets()
	env.h.ResolveAccess = func(_ context.Context, id *models.WIFIdentity) (*models.ResolvedAccess, error) {
		env.mu.Lock()
		roles := append([]models.IAMRole(nil), env.roles...)
		scopes := append([]string(nil), env.scopes...)
		env.mu.Unlock()
		return &models.ResolvedAccess{
			Identity: *id,
			Roles:    roles,
			Scopes:   scopes,
		}, nil
	}
	return qHost
}

func asVerifiedQuotaUser(env *sharingTrustEnv, now time.Time, sub string, roles []models.IAMRole, groups []string, scopes ...string) *models.WIFIdentity {
	id := env.asUser(sub, roles, groups, scopes...)
	evGroups := make([]string, len(groups))
	copy(evGroups, groups)
	id.VerifiedEvidence = &models.IdentityEvidence{
		Issuer:        apIssuer,
		PoolID:        "people",
		Subject:       sub,
		IssuedAt:      now.Add(-time.Minute),
		ExpiresAt:     now.Add(time.Hour),
		LifetimeValid: true,
		GroupsPresent: true,
		GroupsValid:   true,
		Groups:        evGroups,
	}
	env.mu.Lock()
	env.identity = id
	env.mu.Unlock()
	return id
}

// Codex PR #27 P1 #1: Managed skill bundle pulls and SharedAgent SkillRefs must
// admit and settle through QuotaHost so requests budgets and include_skill_calls
// budgets constrain skill pulls before returning bundle content.
func TestCodexPR27_SkillBundleAndAgentSkillRefsEnforceQuotaBudgets(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})

	bobID := auth.CanonicalPrincipalID(apIssuer, "people", "bob")
	carolID := auth.CanonicalPrincipalID(apIssuer, "people", "carol")

	reqBudget := budgets.Budget{
		ID: "bob-req-cap",
		Limit: budgets.Limit{
			Amount: "2",
			Unit:   budgets.UnitRequests,
		},
		Window: budgets.Window{
			Kind:  "rolling",
			Hours: 1,
		},
		Members: budgets.Members{
			Principals: []string{bobID},
		},
	}
	costBudget := budgets.Budget{
		ID:                "carol-cost-skill-cap",
		IncludeSkillCalls: true,
		OnUnknownCost:     "deny",
		Limit: budgets.Limit{
			Amount:   "5.00",
			Unit:     budgets.UnitCost,
			Currency: "USD",
		},
		Window: budgets.Window{
			Kind:  "rolling",
			Hours: 1,
		},
		Members: budgets.Members{
			Principals: []string{carolID},
		},
	}
	attachQuotaAndBudgetsToSharingEnv(t, env, now, reqBudget, costBudget)

	// Alice creates a tenant-visible skill and a SharedAgent pinning that skill.
	asVerifiedQuotaUser(env, now, "alice", nil, []string{"eng"}, "llm:surface:*", "llm:model:*")
	wSk := env.do(http.MethodPost, "/ap/team-ap/skills", `{
		"id": "go-review",
		"name": "go-review",
		"visibility": "tenant",
		"files": [{"path": "SKILL.md", "content": "---\nname: go-review\ndescription: review\n---\n# Go Review\n"}]
	}`)
	if wSk.Code != http.StatusCreated {
		t.Fatalf("create skill: %d %s", wSk.Code, wSk.Body.String())
	}
	wAg := env.do(http.MethodPost, "/ap/team-ap/agents/shared", `{
		"id": "review-bot",
		"name": "Review Bot",
		"visibility": "tenant",
		"model": "mock-gpt",
		"instructions": "Review code.",
		"skill_refs": [{"skill_id": "go-review"}]
	}`)
	if wAg.Code != http.StatusCreated {
		t.Fatalf("create shared agent: %d %s", wAg.Code, wAg.Body.String())
	}

	// Bob has a 2-request budget: first 2 pulls succeed and record attempt + budget_ids.
	asVerifiedQuotaUser(env, now, "bob", nil, []string{"peers"}, "llm:surface:*", "llm:model:*")
	for i := 1; i <= 2; i++ {
		w := env.do(http.MethodGet, "/ap/team-ap/skills/go-review/bundle", "")
		if w.Code != http.StatusOK {
			t.Fatalf("pull %d expected 200 OK, got %d %s", i, w.Code, w.Body.String())
		}
		if w.Header().Get(execution.AttemptHeader) == "" {
			t.Fatalf("pull %d missing %s header", i, execution.AttemptHeader)
		}
	}

	// 3rd direct pull by Bob must be refused with 429 QUOTA_BUDGET_EXHAUSTED before serving content.
	wDenied := env.do(http.MethodGet, "/ap/team-ap/skills/go-review/bundle", "")
	if wDenied.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 3rd pull after 2-request budget exhausted, got %d %s", wDenied.Code, wDenied.Body.String())
	}
	if gotCode := wDenied.Header().Get(errorcode.Header); gotCode != "QUOTA_BUDGET_EXHAUSTED" {
		t.Fatalf("expected error code QUOTA_BUDGET_EXHAUSTED, got %q (%s)", gotCode, wDenied.Body.String())
	}
	if wDenied.Header().Get("Retry-After") == "" {
		t.Fatalf("expected Retry-After header on 429 budget refusal")
	}
	if strings.Contains(wDenied.Body.String(), "# Go Review") {
		t.Fatalf("429 response leaked bundle content: %s", wDenied.Body.String())
	}

	// Invoking SharedAgent review-bot (which pulls go-review internally) as exhausted Bob must also fail with 429!
	wAgentDenied := env.do(http.MethodPost, "/ap/team-ap/agents/review-bot/invoke", `{"input": "check main.go"}`)
	if wAgentDenied.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when SharedAgent resolves exhausted skill budget, got %d %s", wAgentDenied.Code, wAgentDenied.Body.String())
	}

	// Carol has a USD cost budget with include_skill_calls=true and on_unknown_cost=deny (no skill price book):
	// her skill pull must be refused with 403 QUOTA_BUDGET_COST_UNKNOWN!
	asVerifiedQuotaUser(env, now, "carol", nil, []string{"peers"})
	wCarol := env.do(http.MethodGet, "/ap/team-ap/skills/go-review/bundle", "")
	if wCarol.Code != http.StatusForbidden || wCarol.Header().Get(errorcode.Header) != "QUOTA_BUDGET_COST_UNKNOWN" {
		t.Fatalf("expected 403 QUOTA_BUDGET_COST_UNKNOWN for unpriced include_skill_calls cost budget, got %d code=%q body=%s",
			wCarol.Code, wCarol.Header().Get(errorcode.Header), wCarol.Body.String())
	}

	// Verify ledger recorded BudgetIDs on Bob's settled pulls and quota denials did not quarantine go-review.
	env.h.flushLedger()
	page, err := env.ledger.List(context.Background(), "tenant-a", usageledger.Query{
		Filter: usageledger.Filter{Plane: usageledger.PlaneSkills, ResourceID: "go-review"},
		Limit:  20,
	})
	if err != nil {
		t.Fatal(err)
	}
	settledWithBudget := 0
	for _, rec := range page.Records {
		if rec.PrincipalID == bobID && rec.Status == usageledger.StatusOK {
			if rec.QuotaAttemptID != "" && len(rec.BudgetIDs) == 1 && rec.BudgetIDs[0] == "bob-req-cap" {
				settledWithBudget++
			}
		}
	}
	if settledWithBudget != 2 {
		t.Fatalf("expected 2 settled skill pulls with budget_ids=[bob-req-cap], got %d (records=%+v)", settledWithBudget, page.Records)
	}

	// Unrestricted Alice still pulls go-review cleanly (quota denials never quarantine the skill).
	asVerifiedQuotaUser(env, now, "alice", nil, []string{"eng"})
	wAlice := env.do(http.MethodGet, "/ap/team-ap/skills/go-review/bundle", "")
	if wAlice.Code != http.StatusOK {
		t.Fatalf("expected unrestricted Alice pull to succeed, got %d %s", wAlice.Code, wAlice.Body.String())
	}
}

// Codex PR #27 P1 #2: Verified callers with 129..1024 groups must be recorded in
// the usage ledger and earned-trust history, and oversized (>1024) unverified
// group slices must degrade to nil (unknown, never truncated) so group-owner
// exclusion fails closed without dropping the exchange record.
func TestCodexPR27_VerifiedCallerWith200GroupsPreservesLedgerAndTrust(t *testing.T) {
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})

	env.asUser("alice", nil, []string{"owner-grp"})
	wCreate := env.do(http.MethodPost, "/ap/team-ap/skills", `{
		"id": "group-owned-skill",
		"name": "group-owned-skill",
		"visibility": "tenant",
		"owner": {"group": "owner-grp"},
		"files": [{"path": "SKILL.md", "content": "---\nname: group-owned-skill\ndescription: d\n---\n# Body\n"}]
	}`)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create skill: %d %s", wCreate.Code, wCreate.Body.String())
	}

	// Carol belongs to 200 distinct groups (between old 128 cap and WIF 1024 cap), NOT including owner-grp.
	groups200 := make([]string, 200)
	for i := range groups200 {
		groups200[i] = fmt.Sprintf("eng-team-%04d", i)
	}
	carol := env.asUser("carol", nil, groups200)
	wCarol := env.do(http.MethodGet, "/ap/team-ap/skills/group-owned-skill/bundle", "")
	if wCarol.Code != http.StatusOK {
		t.Fatalf("carol pull failed: %d %s", wCarol.Code, wCarol.Body.String())
	}

	// Synthetic custom adapter with 1025 groups where group #1024 IS "owner-grp":
	// Must NOT drop the ledger record AND must NOT truncate away "owner-grp" to qualify as a peer!
	groups1025 := make([]string, 1025)
	for i := 0; i < 1024; i++ {
		groups1025[i] = fmt.Sprintf("oversized-team-%04d", i)
	}
	groups1025[1024] = "owner-grp"
	dave := env.asUser("dave", nil, groups1025)
	wDave := env.do(http.MethodGet, "/ap/team-ap/skills/group-owned-skill/bundle", "")
	if wDave.Code != http.StatusOK {
		t.Fatalf("dave pull failed: %d %s", wDave.Code, wDave.Body.String())
	}

	env.h.flushLedger()
	page, err := env.ledger.List(context.Background(), "tenant-a", usageledger.Query{
		Filter: usageledger.Filter{Plane: usageledger.PlaneSkills, ResourceID: "group-owned-skill"},
		Limit:  20,
	})
	if err != nil {
		t.Fatal(err)
	}
	var carolRec, daveRec *usageledger.Record
	for i := range page.Records {
		switch page.Records[i].PrincipalID {
		case carol.PrincipalID:
			carolRec = &page.Records[i]
		case dave.PrincipalID:
			daveRec = &page.Records[i]
		}
	}
	if carolRec == nil {
		t.Fatalf("expected 200-group caller Carol's exchange to be persisted in ledger")
	}
	if len(carolRec.CallerGroups) != 200 {
		t.Fatalf("expected Carol CallerGroups len=200, got %d", len(carolRec.CallerGroups))
	}
	if daveRec == nil {
		t.Fatalf("expected 1025-group caller Dave's exchange to be persisted in ledger (not dropped)")
	}
	if daveRec.CallerGroups != nil {
		t.Fatalf("expected oversized 1025-group membership to be recorded as nil (unknown, never truncated), got len=%d", len(daveRec.CallerGroups))
	}

	// Trust summary: Carol counts as 1 non-owner peer; Dave (unknown groups on group-owned skill) does NOT!
	wTrust := env.do(http.MethodGet, "/ap/team-ap/skills/group-owned-skill/trust", "")
	if wTrust.Code != http.StatusOK {
		t.Fatalf("get trust: %d %s", wTrust.Code, wTrust.Body.String())
	}
	var sum struct {
		DistinctNonOwnerPrincipals int64 `json:"distinct_non_owner_principals"`
		TotalManagedUses           int64 `json:"total_managed_uses"`
	}
	if err := json.Unmarshal(wTrust.Body.Bytes(), &sum); err != nil {
		t.Fatal(err)
	}
	if sum.TotalManagedUses != 2 || sum.DistinctNonOwnerPrincipals != 1 {
		t.Fatalf("expected TotalManagedUses=2 and DistinctNonOwnerPrincipals=1 (Carol only), got %+v", sum)
	}
}

// Codex PR #27 P1 #4: When 5 distinct callers can invoke a SharedAgent and its
// access point but lack underlying model grants (403), their authorization
// failures must be classified as caller-eligibility denials and must NOT
// quarantine the SharedAgent (even an operator-attested one).
func TestCodexPR27_ChildModelMissingGrantsDoNotQuarantineAttestedSharedAgent(t *testing.T) {
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})

	// Alice creates a tenant-visible SharedAgent backed by mock-gpt.
	env.asUser("alice", nil, []string{"eng"}, "llm:surface:*", "llm:model:*")
	wCreate := env.do(http.MethodPost, "/ap/team-ap/agents/shared", `{
		"id": "attested-helper",
		"name": "Attested Helper",
		"visibility": "tenant",
		"model": "mock-gpt",
		"instructions": "Answer concisely."
	}`)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create shared agent: %d %s", wCreate.Code, wCreate.Body.String())
	}

	// Admin attests the SharedAgent.
	env.asUser("admin-user", []models.IAMRole{models.RoleAdmin}, []string{"admins"})
	if wAtt := env.do(http.MethodPost, "/api/v1/a2a/shared/attested-helper/attest", `{}`); wAtt.Code != http.StatusOK {
		t.Fatalf("attest shared agent: %d %s", wAtt.Code, wAtt.Body.String())
	}

	// 5 distinct callers who CAN access team-ap and attested-helper, but LACK llm:model:* grants:
	for i := 1; i <= 5; i++ {
		env.asUser(fmt.Sprintf("no-model-grant-%d", i), nil, []string{"peers"})
		w := env.do(http.MethodPost, "/ap/team-ap/agents/attested-helper/invoke", `{"input": "hello"}`)
		if w.Code != http.StatusForbidden {
			t.Fatalf("caller %d expected 403 missing model grant, got %d %s", i, w.Code, w.Body.String())
		}
	}

	// Verify attested-helper was NOT quarantined and authorized Alice succeeds with 200 OK!
	env.asUser("alice", nil, []string{"eng"}, "llm:surface:*", "llm:model:*")
	wTrust := env.do(http.MethodGet, "/ap/team-ap/agents/attested-helper/trust", "")
	if wTrust.Code != http.StatusOK {
		t.Fatalf("get agent trust: %d %s", wTrust.Code, wTrust.Body.String())
	}
	if strings.Contains(wTrust.Body.String(), `"quarantined":true`) || !strings.Contains(wTrust.Body.String(), `"tier":"verified"`) {
		t.Fatalf("expected attested-helper to remain verified and unquarantined after 5 caller model-grant 403s, got %s", wTrust.Body.String())
	}

	wAlice := env.do(http.MethodPost, "/ap/team-ap/agents/attested-helper/invoke", `{"input": "hello from authorized caller"}`)
	if wAlice.Code != http.StatusOK {
		t.Fatalf("expected authorized Alice invocation to succeed with 200 OK, got %d %s", wAlice.Code, wAlice.Body.String())
	}
}
