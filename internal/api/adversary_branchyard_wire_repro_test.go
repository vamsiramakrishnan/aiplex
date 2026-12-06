package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
)

// Contract 1: Branchyard Rust & Python post verified branch outcome feedback to
// POST /api/v1/usage/records/{request_id}/feedback using the `request_id` ("req-...")
// returned by GET /ap/{apid}/skills/{id}/bundle and X-Aiplex-Request-Id, and
// UsageHandler.PostFeedback resolves external `req-...` IDs as well as Record.ID ("ul_...").
func TestBranchyardWire_PostFeedbackByRequestID(t *testing.T) {
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})

	env.asUser("alice", nil, []string{"eng"})
	wCreate := env.do(http.MethodPost, "/ap/team-ap/skills", `{
		"id": "rust-lint",
		"name": "rust-lint",
		"description": "Rust linter skill",
		"version": "0.1.0",
		"visibility": "tenant",
		"files": [{"path": "SKILL.md", "content": "---\nname: rust-lint\ndescription: Rust linter skill\n---\n# Rust Lint\n"}]
	}`)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create skill failed: %d %s", wCreate.Code, wCreate.Body.String())
	}

	wPull := env.do(http.MethodGet, "/ap/team-ap/skills/rust-lint/bundle", "")
	if wPull.Code != http.StatusOK {
		t.Fatalf("pull bundle failed: %d %s", wPull.Code, wPull.Body.String())
	}
	var bundle struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(wPull.Body.Bytes(), &bundle); err != nil || bundle.RequestID == "" {
		t.Fatalf("missing request_id in bundle response: %v %s", err, wPull.Body.String())
	}

	// Exact request sent by Branchyard `AiplexClient::post_feedback` / Python `report_outcome`:
	wFB := env.do(http.MethodPost, "/api/v1/usage/records/"+bundle.RequestID+"/feedback", `{"score":1.0,"label":"merged"}`)
	if wFB.Code != http.StatusCreated {
		t.Fatalf("EXPECTED POST /api/v1/usage/records/%s/feedback to return 201 Created; OBSERVED %d %s", bundle.RequestID, wFB.Code, wFB.Body.String())
	}
}

// Contract 2: Branchyard `publish_skill` / `publish_skill_version` sends PublishSkillRequest
// (containing `id`, `name`, `visibility`, `version`, `description`, `files`) to
// POST /ap/{apid}/skills/{id}/versions, which accepts that request shape,
// and POST /ap/{apid}/skills returns top-level `version` and `digest` alongside `skill`.
func TestBranchyardWire_PublishSkillVersionAndCreateReturnVersionDigest(t *testing.T) {
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})
	env.asUser("alice", nil, []string{"eng"})

	wCreate := env.do(http.MethodPost, "/ap/team-ap/skills", `{
		"id": "my-skill",
		"name": "my-skill",
		"description": "v1",
		"version": "0.1.0",
		"visibility": "private",
		"files": [{"path": "SKILL.md", "content": "---\nname: my-skill\ndescription: v1\n---\n# v1\n"}]
	}`)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", wCreate.Code, wCreate.Body.String())
	}
	var createDoc map[string]any
	_ = json.Unmarshal(wCreate.Body.Bytes(), &createDoc)

	// Branchyard retries 409 Conflict by posting PublishSkillRequest to /skills/{id}/versions:
	wVer := env.do(http.MethodPost, "/ap/team-ap/skills/my-skill/versions", `{
		"id": "my-skill",
		"name": "my-skill",
		"description": "v2",
		"version": "0.2.0",
		"visibility": "private",
		"files": [{"path": "SKILL.md", "content": "---\nname: my-skill\ndescription: v2\n---\n# v2\n"}]
	}`)
	if wVer.Code != http.StatusCreated || createDoc["version"] != "0.1.0" || createDoc["digest"] == nil {
		t.Fatalf("EXPECTED POST /ap/team-ap/skills/my-skill/versions=201 and create response to carry top-level version/digest; OBSERVED versions=%d (%s), create.version=%v create.digest=%v",
			wVer.Code, wVer.Body.String(), createDoc["version"], createDoc["digest"])
	}
}

// Contract 3: GET /ap/{apid}/agents includes `id` on native connected `agents[]` entries
// (required by Branchyard Rust `AgentListResponse` deserialization),
// and includes `version` on `shared_agents[]` entries.
func TestBranchyardWire_ListAgentsIncludesConnectedIDAndSharedVersion(t *testing.T) {
	env := newSharingTrustEnv(t)
	seedNativeAgentConnection(t, env, "native-bot")
	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
		Agents:      []AccessPointAgent{{Name: "native-bot", ConnectionRef: "native-bot"}},
	})

	env.asUser("alice", nil, []string{"eng"}, "a2a:agent:*")
	wCreate := env.do(http.MethodPost, "/ap/team-ap/agents/shared", `{
		"id": "shared-reviewer",
		"name": "Shared Reviewer",
		"version": "1.0.0",
		"visibility": "tenant",
		"model": "mock-gpt",
		"instructions": "Review PRs."
	}`)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create shared agent: %d %s", wCreate.Code, wCreate.Body.String())
	}

	wList := env.do(http.MethodGet, "/ap/team-ap/agents", "")
	if wList.Code != http.StatusOK {
		t.Fatalf("list agents: %d %s", wList.Code, wList.Body.String())
	}
	var doc struct {
		Agents       []map[string]any `json:"agents"`
		SharedAgents []map[string]any `json:"shared_agents"`
	}
	if err := json.Unmarshal(wList.Body.Bytes(), &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(doc.Agents) != 1 || len(doc.SharedAgents) != 1 {
		t.Fatalf("unexpected counts: agents=%d shared=%d", len(doc.Agents), len(doc.SharedAgents))
	}
	if doc.Agents[0]["id"] == nil || doc.SharedAgents[0]["version"] == nil {
		t.Fatalf("EXPECTED agents[0].id and shared_agents[0].version to be present for Branchyard AgentListResponse; OBSERVED agents[0]=%v shared_agents[0][version]=%v (latest_version=%v)",
			doc.Agents[0], doc.SharedAgents[0]["version"], doc.SharedAgents[0]["latest_version"])
	}
}

// Contract 4: Branchyard ShareGrant uses verbs ["read", "use", "fork"], and
// AIPlex AgentPlex ResolveForInvoke allows invocation via VerbImplies("use", "invoke").
func TestBranchyardWire_ShareVerbUseInvokesSharedAgent(t *testing.T) {
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})

	env.asUser("alice", nil, []string{"eng"}, "llm:surface:*", "llm:model:*")
	wCreate := env.do(http.MethodPost, "/ap/team-ap/agents/shared", `{
		"id": "pr-helper",
		"name": "PR Helper",
		"version": "1.0.0",
		"visibility": "shared",
		"model": "mock-gpt",
		"instructions": "Summarize PR."
	}`)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create shared agent: %d %s", wCreate.Code, wCreate.Body.String())
	}

	// Branchyard `share_agent` sends grants with ["read", "use", "fork"] (cannot send "invoke"):
	wShare := env.do(http.MethodPut, "/ap/team-ap/agents/shared/pr-helper/shares", `{
		"visibility": "shared",
		"grants": [{"subject_kind": "group", "subject": "eng-peers", "verbs": ["read", "use", "fork"]}]
	}`)
	if wShare.Code != http.StatusOK {
		t.Fatalf("share agent: %d %s", wShare.Code, wShare.Body.String())
	}

	// Member of "eng-peers" invokes pr-helper:
	env.asUser("bob", nil, []string{"eng-peers"}, "llm:surface:*", "llm:model:*")
	wInv := env.do(http.MethodPost, "/ap/team-ap/agents/pr-helper/invoke", `{"input":"hello"}`)
	if wInv.Code != http.StatusOK {
		t.Fatalf("EXPECTED grantee with Branchyard's max allowed verbs [read,use,fork] to invoke shared agent (or Branchyard/AIPlex verbs to align); OBSERVED %d %s", wInv.Code, wInv.Body.String())
	}
}

// Contract 5: X-AIPlex-Tags retains `by_skill_set` and `by_skills` under AIPlex's standard
// devstack tag allowlist (`by_branch,by_turn,by_harness,by_dag,by_skill_set,by_skills,sj_run`),
// and `usageledger.MaxTags` (16) retains Branchyard/Straitjacket tags alongside
// federated `by_tenant` and AccessPoint labels.
func TestBranchyardWire_SkillTagsRetainedByDefaultAllowlistAndMaxTagsCap(t *testing.T) {
	// 1. Default devstack allowlist (internal/devstack/stack.go):
	defaultDevstackKeys := strings.Split(devstack.DefaultTagKeysAllowed, ",")
	polDefault, err := NewTagPolicy(defaultDevstackKeys, 0)
	if err != nil {
		t.Fatalf("NewTagPolicy: %v", err)
	}
	req := httptestNewTagReq("by_branch=main,by_turn=1,by_harness=claude-code,by_skill_set=a1b2c3d4e5f6,by_skills=aiplex:go-review+aiplex:sec")
	resolvedDefault := polDefault.requestTags(req, "tenant-a", nil)

	// 2. With all 7 keys allowlisted, 2 AP labels + federated by_tenant stays within
	// usageledger.MaxTags (16) and retains both by_skills and sj_run.
	polExpanded, err := NewTagPolicy([]string{"by_branch", "by_turn", "by_harness", "by_dag", "by_skill_set", "by_skills", "sj_run"}, 0)
	if err != nil {
		t.Fatalf("NewTagPolicy expanded: %v", err)
	}
	fedID := federatedBranchyardIdentityForTagsTest()
	reqFull := httptestNewTagReq("by_harness=claude-code,by_dag=dag-1,by_skill_set=a1b2c3d4e5f6,by_skills=aiplex:go-review,sj_run=run-9")
	resolvedCap := polExpanded.requestTagsForIdentity(reqFull, "tenant-a", map[string]string{"env": "prod", "team": "core"}, fedID)

	if resolvedDefault["by_skill_set"] == "" || resolvedDefault["by_skills"] == "" || resolvedCap["by_skills"] == "" || resolvedCap["sj_run"] == "" {
		t.Fatalf("EXPECTED by_skill_set & by_skills retained in default devstack policy and under 2 AP labels + federated turn token; OBSERVED default=%v, capped=%v", resolvedDefault, resolvedCap)
	}
}

// Contract 6: Branchyard CreateSharedAgentRequest sends top-level `name`, `description`, and
// optional `spec: {...}`; when `spec` is non-null, AIPlex extractAgentSpecFromEnvelope
// preserves top-level `env.Name` and `env.Description` when `spec` omits them.
func TestBranchyardWire_CreateSharedAgentEnvelopePreservesTopLevelNameAndDescription(t *testing.T) {
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})
	env.asUser("alice", nil, []string{"eng"})

	w := env.do(http.MethodPost, "/ap/team-ap/agents/shared", `{
		"id": "review-agent",
		"name": "PR Security Reviewer",
		"description": "Checks diffs for auth bypasses",
		"version": "0.1.0",
		"visibility": "tenant",
		"spec": {"model": "mock-gpt", "instructions": "Audit diffs."}
	}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create shared agent: %d %s", w.Code, w.Body.String())
	}
	var got struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Name != "PR Security Reviewer" || got.Description != "Checks diffs for auth bypasses" {
		t.Fatalf("EXPECTED top-level name='PR Security Reviewer' and description='Checks diffs for auth bypasses' to be preserved when spec is supplied; OBSERVED name=%q description=%q",
			got.Name, got.Description)
	}
}

// Contract 7: Forking a skill on AIPlex rewrites `name: <forkID>` inside SKILL.md frontmatter
// (so subsequent `by skills pull <new_id>` passes frontmatter name validation),
// and SharedSkillBundleResponse includes `visibility`.
func TestBranchyardWire_ForkSkillRewritesFrontmatterNameAndBundleIncludesVisibility(t *testing.T) {
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})
	env.asUser("alice", nil, []string{"eng"})
	if w := env.do(http.MethodPost, "/ap/team-ap/skills", `{
		"id": "orig-skill",
		"name": "orig-skill",
		"description": "Original",
		"version": "0.1.0",
		"visibility": "tenant",
		"files": [{"path": "SKILL.md", "content": "---\nname: orig-skill\ndescription: Original\n---\n# Body\n"}]
	}`); w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}

	env.asUser("bob", nil, []string{"eng"})
	if wFork := env.do(http.MethodPost, "/ap/team-ap/skills/orig-skill/fork", `{"new_id":"bob-fork","visibility":"shared"}`); wFork.Code != http.StatusCreated {
		t.Fatalf("fork: %d %s", wFork.Code, wFork.Body.String())
	}
	wBundle := env.do(http.MethodGet, "/ap/team-ap/skills/bob-fork/bundle", "")
	if wBundle.Code != http.StatusOK {
		t.Fatalf("bundle: %d %s", wBundle.Code, wBundle.Body.String())
	}
	var raw map[string]any
	_ = json.Unmarshal(wBundle.Body.Bytes(), &raw)
	files, _ := raw["files"].([]any)
	firstFile, _ := files[0].(map[string]any)
	content, _ := firstFile["content"].(string)

	if raw["visibility"] == nil || content == "---\nname: orig-skill\ndescription: Original\n---\n# Body\n" {
		t.Fatalf("EXPECTED bundle response to include visibility='shared' and forked SKILL.md frontmatter name='bob-fork'; OBSERVED visibility=%v SKILL.md=%q",
			raw["visibility"], content)
	}
}
