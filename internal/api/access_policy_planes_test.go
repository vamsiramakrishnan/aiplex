package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func putTenantAccessPolicy(t *testing.T, store resources.Store, tenantID string, p accesspolicy.Policy) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var rev uint64
	if existing, err := store.Get(context.Background(), tenantID, AccessPolicyKind, p.ID); err == nil {
		rev = existing.Revision
	}
	if _, err := store.Put(context.Background(), resources.Record{
		TenantID: tenantID,
		Kind:     AccessPolicyKind,
		ID:       p.ID,
		Spec:     raw,
	}, rev); err != nil {
		t.Fatalf("Put policy %q: %v", p.ID, err)
	}
}

func deleteTenantAccessPolicy(t *testing.T, store resources.Store, tenantID, id string) {
	t.Helper()
	if existing, err := store.Get(context.Background(), tenantID, AccessPolicyKind, id); err == nil {
		_ = store.Delete(context.Background(), tenantID, AccessPolicyKind, id, existing.Revision)
	}
}

func TestAccessPolicyPlanes_MCPlexDenyHideAndAudit(t *testing.T) {
	f := newRuleFixture(t, nil)
	src := auth.MembershipSource("https://identity.example", "people")

	putTenantAccessPolicy(t, f.store, "tenant", accesspolicy.Policy{
		ID:     "mcp-guard",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneTool},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{
			{
				ID:       "no-delete-interns",
				Planes:   []string{accesspolicy.PlaneTool},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: src, ID: "interns"}}},
				Targets:  accesspolicy.TargetSpec{Tools: []string{"delete"}},
				Message:  "interns cannot invoke delete",
			},
			{
				ID:       "no-prod-search-contractors",
				Planes:   []string{accesspolicy.PlaneTool},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: src, ID: "contractors"}}},
				Targets:  accesspolicy.TargetSpec{Tools: []string{"search"}},
				When:     `has(args.env) && args.env == "prod"`,
				Message:  "contractors cannot search prod",
			},
		},
	})
	putTenantAccessPolicy(t, f.store, "tenant", accesspolicy.Policy{
		ID:     "mcp-audit",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneTool},
		Mode:   accesspolicy.ModeAudit,
		Rules: []accesspolicy.Rule{
			{
				ID:       "audit-files",
				Planes:   []string{accesspolicy.PlaneTool},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Any: true},
				Targets:  accesspolicy.TargetSpec{Tools: []string{"files.read"}},
			},
		},
	})

	intern := ruleCaller{groups: []string{"interns"}}
	visibleIntern := f.list(intern)
	if slices.Contains(visibleIntern, "delete") {
		t.Fatalf("expected delete tool hidden for interns, got %v", visibleIntern)
	}
	if !slices.Contains(visibleIntern, "search") || !slices.Contains(visibleIntern, "files.read") {
		t.Fatalf("expected search and files.read visible for interns, got %v", visibleIntern)
	}

	// Args-conditional rule keeps search discoverable in tools/list for contractors.
	contractor := ruleCaller{groups: []string{"contractors"}}
	visibleContractor := f.list(contractor)
	if !slices.Contains(visibleContractor, "search") {
		t.Fatalf("expected args-conditional tool search to remain visible in tools/list, got %v", visibleContractor)
	}

	// Intern calling delete fails closed via access policy with ledger PolicyID/PolicyRule.
	type rpcError struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Data    struct {
				Reason string `json:"reason"`
				Rule   string `json:"rule"`
			} `json:"data"`
		} `json:"error"`
	}
	w := f.call("delete", `{}`, intern)
	var rpcResp rpcError
	_ = json.Unmarshal(w.Body.Bytes(), &rpcResp)
	if rpcResp.Error == nil || rpcResp.Error.Data.Reason != "access_policy_denied" || rpcResp.Error.Data.Rule != "no-delete-interns" {
		t.Fatalf("expected RPC access_policy_denied for no-delete-interns, got status=%d body=%s", w.Code, w.Body.String())
	}

	// Contractor calling search on prod fails closed; staging succeeds.
	wProd := f.call("search", `{"env":"prod"}`, contractor)
	rpcResp.Error = nil
	_ = json.Unmarshal(wProd.Body.Bytes(), &rpcResp)
	if rpcResp.Error == nil || rpcResp.Error.Data.Reason != "access_policy_denied" || rpcResp.Error.Data.Rule != "no-prod-search-contractors" {
		t.Fatalf("expected prod search deny for contractors, got %s", wProd.Body.String())
	}
	wStage := f.call("search", `{"env":"staging"}`, contractor)
	if wStage.Code != http.StatusOK {
		t.Fatalf("expected staging search allowed, got %d %s", wStage.Code, wStage.Body.String())
	}

	// Audit-mode policy allows files.read while recording AuditPolicyRules on ledger.
	wAudit := f.call("files.read", `{}`, intern)
	if wAudit.Code != http.StatusOK {
		t.Fatalf("expected audit-only policy to allow files.read, got %d %s", wAudit.Code, wAudit.Body.String())
	}

	f.h.flushLedger()
	recs := f.records()
	var sawDeny, sawAudit bool
	for _, rec := range recs {
		if rec.PolicyID == "mcp-guard" && rec.PolicyRule == "no-delete-interns" {
			sawDeny = true
		}
		if slices.Contains(rec.AuditPolicyRules, "mcp-audit/audit-files") {
			sawAudit = true
		}
	}
	if !sawDeny {
		t.Fatalf("expected ledger record with PolicyID=mcp-guard PolicyRule=no-delete-interns, got %+v", recs)
	}
	if !sawAudit {
		t.Fatalf("expected ledger record with AuditPolicyRules containing mcp-audit/audit-files, got %+v", recs)
	}

	// Corrupt stored policy fails closed with access_policy_unavailable and hides tools.
	if _, putErr := f.store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: AccessPolicyKind, ID: "broken", Spec: []byte(`{"id":"broken","mode":"bad_mode"}`)}, 0); putErr != nil {
		t.Fatalf("Put broken policy: %v", putErr)
	}
	if got := f.list(intern); len(got) != 0 {
		t.Fatalf("corrupt policy must hide all tools, got %v", got)
	}
	wBroken := f.call("files.read", `{}`, intern)
	rpcResp.Error = nil
	_ = json.Unmarshal(wBroken.Body.Bytes(), &rpcResp)
	if rpcResp.Error == nil || rpcResp.Error.Data.Reason != "access_policy_unavailable" {
		t.Fatalf("corrupt policy must fail closed with access_policy_unavailable, got %s", wBroken.Body.String())
	}
	deleteTenantAccessPolicy(t, f.store, "tenant", "broken")
}

func TestAccessPolicyPlanes_SkillsPlexDenyAndHide(t *testing.T) {
	env := newSharingTrustEnv(t)
	src := auth.MembershipSource(apIssuer, "people")

	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})

	env.asUser("alice", []models.IAMRole{models.RoleAdmin}, []string{"seniors"})
	w := env.do(http.MethodPost, "/api/v1/skills", `{
		"id": "prod-runbook",
		"name": "prod-runbook",
		"description": "Prod ops",
		"visibility": "tenant",
		"version": "v1",
		"files": [{"path": "SKILL.md", "content": "# prod\n"}]
	}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create skill: %d %s", w.Code, w.Body.String())
	}

	putTenantAccessPolicy(t, env.store, "tenant-a", accesspolicy.Policy{
		ID:     "skill-guard",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneSkill},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{
			{
				ID:       "deny-prod-runbook-interns",
				Planes:   []string{accesspolicy.PlaneSkill},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: src, ID: "interns"}}},
				Targets:  accesspolicy.TargetSpec{Skills: []string{"prod-runbook"}},
				Message:  "interns cannot access prod-runbook",
			},
		},
	})

	// Intern sees 0 skills on both AP discovery and direct /api/v1/skills, and gets 403 ACCESS_POLICY_DENIED on bundle pull.
	env.asUser("intern-bob", []models.IAMRole{models.RoleAdmin}, []string{"interns"})
	wAP := env.do(http.MethodGet, "/ap/team-ap/skills", "")
	if wAP.Code != http.StatusOK {
		t.Fatalf("AP skills status=%d body=%s", wAP.Code, wAP.Body.String())
	}
	var apDoc struct {
		SharedSkills []SharedSkillView `json:"shared_skills"`
	}
	_ = json.Unmarshal(wAP.Body.Bytes(), &apDoc)
	if len(apDoc.SharedSkills) != 0 {
		t.Fatalf("expected prod-runbook hidden in /ap/team-ap/skills for interns, got %+v", apDoc.SharedSkills)
	}

	wDirectList := env.do(http.MethodGet, "/api/v1/skills", "")
	if wDirectList.Code != http.StatusOK {
		t.Fatalf("direct skills list status=%d body=%s", wDirectList.Code, wDirectList.Body.String())
	}
	var directDoc struct {
		SharedSkills []SharedSkillView `json:"shared_skills"`
	}
	_ = json.Unmarshal(wDirectList.Body.Bytes(), &directDoc)
	if len(directDoc.SharedSkills) != 0 {
		t.Fatalf("expected prod-runbook hidden in direct /api/v1/skills for interns, got %+v", directDoc.SharedSkills)
	}

	wAPPull := env.do(http.MethodGet, "/ap/team-ap/skills/prod-runbook/bundle", "")
	if wAPPull.Code != http.StatusForbidden || wAPPull.Header().Get("X-Aiplex-Error-Code") != "ACCESS_POLICY_DENIED" {
		t.Fatalf("expected 403 ACCESS_POLICY_DENIED on AP skill pull, got %d %q %s", wAPPull.Code, wAPPull.Header().Get("X-Aiplex-Error-Code"), wAPPull.Body.String())
	}

	wDirectPull := env.do(http.MethodGet, "/api/v1/skills/prod-runbook/versions/v1", "")
	var directErr struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(wDirectPull.Body.Bytes(), &directErr)
	if wDirectPull.Code != http.StatusForbidden || directErr.Code != "ACCESS_POLICY_DENIED" {
		t.Fatalf("expected 403 ACCESS_POLICY_DENIED on direct skill pull, got %d %s", wDirectPull.Code, wDirectPull.Body.String())
	}

	// Senior discovers and pulls the skill cleanly.
	env.asUser("alice", []models.IAMRole{models.RoleAdmin}, []string{"seniors"})
	wSenior := env.do(http.MethodGet, "/ap/team-ap/skills/prod-runbook/bundle", "")
	if wSenior.Code != http.StatusOK {
		t.Fatalf("expected seniors skill bundle 200 OK, got %d %s", wSenior.Code, wSenior.Body.String())
	}
}

func TestAccessPolicyPlanes_A2APlexDenyHideAndAudit(t *testing.T) {
	env := newSharingTrustEnv(t)
	src := auth.MembershipSource(apIssuer, "people")

	conn := cloudagents.Connection{
		ID:             "cloud-helper",
		TenantID:       "tenant-a",
		Provider:       cloudagents.GoogleRuntime,
		Endpoint:       env.mockAgent.URL,
		ResourceID:     "projects/p1/locations/us-central1/reasoningEngines/re1",
		IdentityRef:    "agent-id",
		GovernanceMode: "invocation",
	}
	rawConn, err := json.Marshal(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Put(context.Background(), resources.Record{
		TenantID: "tenant-a",
		Kind:     "agent-connection",
		ID:       "cloud-helper",
		Spec:     rawConn,
	}, 0); err != nil {
		t.Fatal(err)
	}

	env.putAccessPoint(AccessPoint{
		ID:          "agent-ap",
		CallerKinds: []string{CallerUser},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
		Agents:      []AccessPointAgent{{Name: "cloud-helper", ConnectionRef: "cloud-helper"}},
	})

	env.asUser("alice", []models.IAMRole{models.RoleAdmin}, []string{"seniors"}, "a2a:agent:cloud-helper:query")
	w := env.do(http.MethodPost, "/ap/agent-ap/agents/shared", `{
		"id": "go-reviewer",
		"version": "v1",
		"visibility": "tenant",
		"spec": {
			"name": "Go Reviewer",
			"instructions": "Review concisely.",
			"model": "mock-gpt"
		}
	}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create shared agent: %d %s", w.Code, w.Body.String())
	}

	putTenantAccessPolicy(t, env.store, "tenant-a", accesspolicy.Policy{
		ID:     "agent-guard",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneAgent},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{
			{
				ID:       "deny-cloud-helper-interns",
				Planes:   []string{accesspolicy.PlaneAgent},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: src, ID: "interns"}}},
				Targets:  accesspolicy.TargetSpec{Agents: []string{"cloud-helper"}},
			},
			{
				ID:       "deny-go-reviewer-interns",
				Planes:   []string{accesspolicy.PlaneAgent},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: src, ID: "interns"}}},
				Targets:  accesspolicy.TargetSpec{Agents: []string{"go-reviewer"}},
			},
		},
	})
	putTenantAccessPolicy(t, env.store, "tenant-a", accesspolicy.Policy{
		ID:     "agent-audit",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneAgent},
		Mode:   accesspolicy.ModeAudit,
		Rules: []accesspolicy.Rule{
			{
				ID:       "audit-cloud-helper",
				Planes:   []string{accesspolicy.PlaneAgent},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: src, ID: "seniors"}}},
				Targets:  accesspolicy.TargetSpec{Agents: []string{"cloud-helper"}},
			},
		},
	})

	// Intern sees neither static nor shared agent and is denied across AP and direct endpoints.
	env.asUser("intern-bob", nil, []string{"interns"}, "a2a:agent:cloud-helper:query")
	wList := env.do(http.MethodGet, "/ap/agent-ap/agents", "")
	if wList.Code != http.StatusOK {
		t.Fatalf("list ap agents: %d %s", wList.Code, wList.Body.String())
	}
	var listResp struct {
		Agents       []map[string]any  `json:"agents"`
		SharedAgents []SharedAgentView `json:"shared_agents"`
	}
	_ = json.Unmarshal(wList.Body.Bytes(), &listResp)
	if len(listResp.Agents) != 0 || len(listResp.SharedAgents) != 0 {
		t.Fatalf("expected both cloud-helper and go-reviewer hidden for interns, got %+v", listResp)
	}

	wSharedList := env.do(http.MethodGet, "/api/v1/a2a/shared", "")
	var sharedListResp struct {
		SharedAgents []SharedAgentView `json:"shared_agents"`
	}
	_ = json.Unmarshal(wSharedList.Body.Bytes(), &sharedListResp)
	if len(sharedListResp.SharedAgents) != 0 {
		t.Fatalf("expected go-reviewer hidden on /api/v1/a2a/shared for interns, got %+v", sharedListResp.SharedAgents)
	}

	wAPStatic := env.do(http.MethodPost, "/ap/agent-ap/agents/cloud-helper/invoke", `{"operation":"query","payload":{"input":"hi"}}`)
	if wAPStatic.Code != http.StatusForbidden || wAPStatic.Header().Get("X-Aiplex-Error-Code") != "ACCESS_POLICY_DENIED" {
		t.Fatalf("expected 403 ACCESS_POLICY_DENIED on AP static agent invoke, got %d %q %s", wAPStatic.Code, wAPStatic.Header().Get("X-Aiplex-Error-Code"), wAPStatic.Body.String())
	}

	wAPShared := env.do(http.MethodPost, "/ap/agent-ap/agents/go-reviewer/invoke", `{"prompt":"review"}`)
	if wAPShared.Code != http.StatusForbidden || wAPShared.Header().Get("X-Aiplex-Error-Code") != "ACCESS_POLICY_DENIED" {
		t.Fatalf("expected 403 ACCESS_POLICY_DENIED on AP shared agent invoke, got %d %q %s", wAPShared.Code, wAPShared.Header().Get("X-Aiplex-Error-Code"), wAPShared.Body.String())
	}

	wDirect := env.do(http.MethodPost, "/api/v1/a2a/connections/cloud-helper/invoke", `{"operation":"query","payload":{"input":"hi"}}`)
	var directAgentErr struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(wDirect.Body.Bytes(), &directAgentErr)
	if wDirect.Code != http.StatusForbidden || directAgentErr.Code != "ACCESS_POLICY_DENIED" {
		t.Fatalf("expected 403 ACCESS_POLICY_DENIED on direct agent invoke, got %d %s", wDirect.Code, wDirect.Body.String())
	}

	// Senior sees agents and succeeds with audit recording on ledger.
	env.asUser("alice", []models.IAMRole{models.RoleAdmin}, []string{"seniors"}, "a2a:agent:cloud-helper:query")
	wSeniorList := env.do(http.MethodGet, "/ap/agent-ap/agents", "")
	var seniorResp struct {
		Agents       []map[string]any  `json:"agents"`
		SharedAgents []SharedAgentView `json:"shared_agents"`
	}
	_ = json.Unmarshal(wSeniorList.Body.Bytes(), &seniorResp)
	if len(seniorResp.Agents) != 1 || len(seniorResp.SharedAgents) != 1 {
		t.Fatalf("expected both agents visible for seniors, got %+v", seniorResp)
	}
	wSeniorInvoke := env.do(http.MethodPost, "/api/v1/a2a/connections/cloud-helper/invoke", `{"operation":"query","payload":{"input":"hi"}}`)
	if wSeniorInvoke.Code != http.StatusOK {
		t.Fatalf("expected direct agent invoke 200 OK for seniors, got %d %s", wSeniorInvoke.Code, wSeniorInvoke.Body.String())
	}

	env.h.flushLedger()
	page, err := env.ledger.List(context.Background(), "tenant-a", usageledger.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var sawDirectDeny, sawDirectAudit bool
	for _, rec := range page.Records {
		if rec.PolicyID == "agent-guard" && rec.PolicyRule == "deny-cloud-helper-interns" {
			sawDirectDeny = true
		}
		if slices.Contains(rec.AuditPolicyRules, "agent-audit/audit-cloud-helper") {
			sawDirectAudit = true
		}
	}
	if !sawDirectDeny {
		t.Fatalf("expected ledger record with PolicyID=agent-guard PolicyRule=deny-cloud-helper-interns, got %+v", page.Records)
	}
	if !sawDirectAudit {
		t.Fatalf("expected ledger record with AuditPolicyRules agent-audit/audit-cloud-helper, got %+v", page.Records)
	}
}
