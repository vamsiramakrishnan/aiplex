package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/devstack"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type sharingTrustEnv struct {
	t         *testing.T
	h         *ConnectedHandler
	usageH    *UsageHandler
	store     resources.Store
	regStore  *registry.MemoryStore
	ledger    usageledger.Store
	feedback  usageledger.FeedbackStore
	mockLLM   *devstack.MockModels
	mockAgent *httptest.Server
	router    http.Handler

	mu       sync.Mutex
	identity *models.WIFIdentity
	roles    []models.IAMRole
	scopes   []string
	tenantID string
}

func newSharingTrustEnv(t *testing.T) *sharingTrustEnv {
	t.Helper()
	t.Setenv("TEST_AGENT_BEARER", "upstream-secret-token")
	mockLLM := &devstack.MockModels{}
	llmSrv := httptest.NewServer(mockLLM)
	t.Cleanup(llmSrv.Close)

	mockAgent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"output":"cloud-agent-ok"}`))
	}))
	t.Cleanup(mockAgent.Close)

	runtime, err := connections.New(connections.Config{
		Identities: []connections.Identity{{
			ID:             "agent-id",
			TenantID:       "tenant-a",
			Type:           "bearer-env",
			TokenEnv:       "TEST_AGENT_BEARER",
			AllowedOrigins: []string{mockAgent.URL},
		}},
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{llmSrv.URL, mockAgent.URL},
			AllowLoopback:  true,
			Timeout:        3 * time.Second,
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	resStore := resources.NewMemoryStore()
	regStore := registry.NewMemoryStore()
	ledger := usageledger.NewMemoryStore()
	feedback := usageledger.NewMemoryFeedbackStore(0)

	env := &sharingTrustEnv{
		t:         t,
		store:     resStore,
		regStore:  regStore,
		ledger:    ledger,
		feedback:  feedback,
		mockLLM:   mockLLM,
		mockAgent: mockAgent,
		tenantID:  "tenant-a",
	}

	tenantFn := func(_ *http.Request) (string, error) {
		env.mu.Lock()
		defer env.mu.Unlock()
		return env.tenantID, nil
	}

	h := NewConnectedHandler(resStore, runtime, tenantFn, nil, true)
	h.PublicURL = "https://gateway.example"
	h.AccessPoint = AccessPointOptions{Skills: regStore, Agents: regStore}
	h.Ledger = usageledger.NewRecorder(ledger, usageledger.WithErrorHandler(func(_ usageledger.Record, wErr error) {
		t.Errorf("ledger write failed: %v", wErr)
	}))
	h.ConfigureSharingAndTrust(ledger, feedback)
	credProvider, err := toolcredential.NewProvider(toolcredential.Config{
		HTTPClient: runtime.HTTP,
		Policy:     runtime.Policy,
		Secrets:    providerTestSecrets{"tenant-a/provider-key": providerTestSecret},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.ToolCredentials = credProvider

	surfaceConn := providerConnection(
		t,
		llmSrv.URL,
		modelapi.Provider{ID: modelapi.ProviderOpenAICompatible, UsageSemantics: modelapi.UsageSemanticsOpenAI},
		"openai-chat",
		bearerRef,
		"compat.chat-completions",
	)
	surfaceConn.Surface.ID = "openai-surf"
	surfaceConn.Surface.Models = []string{"mock-gpt", "mock-fault-s503"}
	rawSurf, err := json.Marshal(surfaceConn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resStore.Put(context.Background(), resources.Record{
		TenantID: "tenant-a",
		Kind:     "model-surface",
		ID:       "openai-surf",
		Spec:     rawSurf,
	}, 0); err != nil {
		t.Fatal(err)
	}

	usageH := NewUsageHandler(ledger, tenantFn, false)
	usageH.Feedback = feedback

	env.h = h
	env.usageH = usageH

	r := chi.NewRouter()
	r.Use(RequestID)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			env.mu.Lock()
			id := env.identity
			roles := append([]models.IAMRole(nil), env.roles...)
			scopes := append([]string(nil), env.scopes...)
			env.mu.Unlock()

			ctx := req.Context()
			if id != nil {
				idCopy := *id
				ctx = context.WithValue(ctx, keyWIFIdentity, &idCopy)
				ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{
					Identity: idCopy,
					Roles:    roles,
					Scopes:   scopes,
				})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	h.MountAccessPointEndpoints(r, NewA2AGatewayHandler(h, a2aprotocol.NewResourceTaskStore(resStore)).MountAP)
	r.Route("/api/v1", func(r chi.Router) {
		h.MountAccessPoints(r)
		NewMarketplaceHandler(h, ledger).MountAPI(r)
		r.Get("/skills", h.ListSharedSkills)
		r.Post("/skills", h.CreateSharedSkill)
		r.Get("/skills/{id}", h.GetSharedSkill)
		r.Post("/skills/{id}/versions", h.PublishSharedSkillVersion)
		r.Get("/skills/{id}/versions/{version}", h.GetSharedSkillBundle)
		r.Put("/skills/{id}/shares", h.UpdateSharedSkillShares)
		r.Post("/skills/{id}/fork", h.ForkSharedSkill)
		r.Get("/skills/{id}/trust", h.GetSharedSkillTrust)
		r.Post("/skills/{id}/attest", h.AttestSharedSkill)
		r.Delete("/skills/{id}/attest", h.RevokeSharedSkillAttestation)
		r.Post("/skills/{id}/quarantine", h.QuarantineSharedSkill)
		r.Delete("/skills/{id}/quarantine", h.ClearSharedSkillQuarantine)

		r.Put("/a2a/connections/{id}/shares", h.UpdateAgentConnectionShares)
		r.Get("/a2a/connections/{id}/trust", h.GetAgentConnectionTrust)
		r.Post("/a2a/connections/{id}/quarantine", h.QuarantineAgentConnection)
		r.Delete("/a2a/connections/{id}/quarantine", h.ClearAgentConnectionQuarantine)
		r.Post("/a2a/connections/{id}/invoke", h.InvokeAgent)

		r.Get("/a2a/shared", h.ListSharedAgents)
		r.Post("/a2a/shared", h.CreateSharedAgent)
		r.Get("/a2a/shared/{id}", h.GetSharedAgent)
		r.Post("/a2a/shared/{id}/versions", h.PublishSharedAgentVersion)
		r.Put("/a2a/shared/{id}/shares", h.UpdateSharedAgentShares)
		r.Post("/a2a/shared/{id}/fork", h.ForkSharedAgent)
		r.Get("/a2a/shared/{id}/trust", h.GetSharedAgentTrust)
		r.Post("/a2a/shared/{id}/attest", h.AttestSharedAgent)
		r.Delete("/a2a/shared/{id}/attest", h.RevokeSharedAgentAttestation)
		r.Post("/a2a/shared/{id}/quarantine", h.QuarantineSharedAgent)
		r.Delete("/a2a/shared/{id}/quarantine", h.ClearSharedAgentQuarantine)
		r.Post("/a2a/shared/{id}/invoke", h.InvokeSharedAgent)

		r.Get("/usage/records", usageH.ListRecords)
		r.Get("/usage/records/{id}", usageH.GetRecord)
		r.Post("/usage/records/{id}/feedback", usageH.PostFeedback)
		r.Get("/usage/summary", usageH.Summary)
	})
	env.router = r
	return env
}

func (e *sharingTrustEnv) asUser(subject string, roles []models.IAMRole, groups []string, scopes ...string) *models.WIFIdentity {
	id := &models.WIFIdentity{
		PrincipalID: auth.CanonicalPrincipalID(apIssuer, "people", subject),
		Subject:     subject,
		Provider:    apIssuer,
		PoolID:      "people",
		IsWorkforce: true,
		Groups:      groups,
		GroupsKnown: true,
	}
	e.mu.Lock()
	e.identity = id
	e.roles = roles
	e.scopes = scopes
	e.mu.Unlock()
	return id
}

func (e *sharingTrustEnv) asUserUnknownGroups(subject string, rawGroups []string, scopes ...string) *models.WIFIdentity {
	id := &models.WIFIdentity{
		PrincipalID: auth.CanonicalPrincipalID(apIssuer, "people", subject),
		Subject:     subject,
		Provider:    apIssuer,
		PoolID:      "people",
		IsWorkforce: true,
		Groups:      rawGroups,
		GroupsKnown: false,
		VerifiedEvidence: &models.IdentityEvidence{
			GroupsPresent: true,
			GroupsValid:   false,
		},
	}
	e.mu.Lock()
	e.identity = id
	e.roles = nil
	e.scopes = scopes
	e.mu.Unlock()
	return id
}

func (e *sharingTrustEnv) asDelegatedAgent(humanSubject, actorID string, scopes ...string) *models.WIFIdentity {
	id := &models.WIFIdentity{
		PrincipalID:  auth.CanonicalPrincipalID(apIssuer, "people", humanSubject),
		Subject:      humanSubject,
		Provider:     apIssuer,
		PoolID:       "people",
		IsWorkforce:  true,
		ActorID:      actorID,
		ActorSubject: "spiffe://tenant-a/agent/" + actorID,
		GroupsKnown:  true,
	}
	e.mu.Lock()
	e.identity = id
	e.roles = nil
	e.scopes = scopes
	e.mu.Unlock()
	return id
}

func (e *sharingTrustEnv) putAccessPoint(ap AccessPoint) {
	e.t.Helper()
	raw, err := json.Marshal(ap)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.h.validateAccessPoint(context.Background(), "tenant-a", ap.ID, raw); err != nil {
		e.t.Fatalf("validateAccessPoint(%s): %v", ap.ID, err)
	}
	var rev uint64
	if prev, gErr := e.store.Get(context.Background(), "tenant-a", AccessPointKind, ap.ID); gErr == nil {
		rev = prev.Revision
	}
	if _, err := e.store.Put(context.Background(), resources.Record{
		TenantID: "tenant-a",
		Kind:     AccessPointKind,
		ID:       ap.ID,
		Spec:     raw,
	}, rev); err != nil {
		e.t.Fatal(err)
	}
}

func (e *sharingTrustEnv) do(method, path, body string, headers ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)
	return w
}

func TestSharingAndTrust_SkillLifecycleGroupFailClosedAndDelegationGuard(t *testing.T) {
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{
		ID:          "team-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})

	alice := env.asUser("alice", nil, []string{"eng-platform"})
	createBody := `{
		"id": "code-review",
		"name": "code-review",
		"description": "Strict Go security review",
		"version": "v1",
		"files": [{"path": "SKILL.md", "content": "---\nname: code-review\ndescription: Review Go code\n---\nCheck tenant isolation and error propagation.\n"}]
	}`
	w := env.do(http.MethodPost, "/api/v1/skills", createBody)
	if w.Code != http.StatusCreated {
		t.Fatalf("create skill: %d %s", w.Code, w.Body.String())
	}
	var created SharedSkillView
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Trust.Tier != trust.TierUnverified || created.Trust.SuccessRate != nil || created.Trust.TrustScore != nil {
		t.Fatalf("initial trust must be unverified with nil unknown ratios, got %+v", created.Trust)
	}
	if created.Owner.PrincipalID != alice.PrincipalID {
		t.Fatalf("owner = %+v, want %s", created.Owner, alice.PrincipalID)
	}

	// Stranger Eve is denied on private skill across both /api and /ap (with SHARE_ACCESS_DENIED header).
	env.asUser("eve", nil, nil)
	w = env.do(http.MethodGet, "/ap/team-ap/skills/code-review/bundle", "")
	if w.Code != http.StatusForbidden || w.Header().Get("X-Aiplex-Error-Code") != "SHARE_ACCESS_DENIED" {
		t.Fatalf("stranger bundle fetch: status=%d hdr=%q body=%s", w.Code, w.Header().Get("X-Aiplex-Error-Code"), w.Body.String())
	}

	// Delegated agent acting on Alice's behalf WITHOUT explicit SubjectAgent VerbManage cannot re-share or publish versions.
	env.asDelegatedAgent("alice", "helper-bot")
	w = env.do(http.MethodPut, "/api/v1/skills/code-review/shares", `{"visibility":"tenant","grants":[]}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("delegated agent without explicit manage grant must be refused: %d %s", w.Code, w.Body.String())
	}
	w = env.do(http.MethodPost, "/api/v1/skills/code-review/versions", `{"version":"v2","files":[{"path":"SKILL.md","content":"# hijacked\n"}]}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("delegated agent publishing new version without manage grant must be refused: %d %s", w.Code, w.Body.String())
	}

	// Alice updates shares with If-Match CAS: wrong revision fails 409; valid revision grants group eng-sec (read,use,fork) and agent helper-bot (read,manage).
	bob := env.asUser("bob", nil, nil)
	env.asUser("alice", nil, []string{"eng-platform"})
	w = env.do(http.MethodPut, "/api/v1/skills/code-review/shares", `{"visibility":"shared","grants":[]}`, "If-Match", `"99"`)
	if w.Code != http.StatusConflict {
		t.Fatalf("wrong If-Match must return 409, got %d %s", w.Code, w.Body.String())
	}
	shareBody := fmt.Sprintf(`{
		"visibility": "shared",
		"grants": [
			{"subject_kind": "group", "subject": "eng-sec", "verbs": ["read", "use", "fork"]},
			{"subject_kind": "principal", "subject": %q, "verbs": ["read", "use"]},
			{"subject_kind": "agent", "subject": "helper-bot", "verbs": ["read", "manage"]}
		]
	}`, bob.PrincipalID)
	w = env.do(http.MethodPut, "/api/v1/skills/code-review/shares", shareBody, "If-Match", fmt.Sprintf("%q", fmt.Sprint(created.Revision)))
	if w.Code != http.StatusOK {
		t.Fatalf("update shares: %d %s", w.Code, w.Body.String())
	}

	// Even WITH VerbManage grant, non-owner delegated agent helper-bot is blocked from granting VerbManage to SubjectAgent (itself or another agent)!
	env.asDelegatedAgent("alice", "helper-bot")
	escalateBody := `{
		"visibility": "shared",
		"grants": [
			{"subject_kind": "group", "subject": "eng-sec", "verbs": ["read", "use", "fork"]},
			{"subject_kind": "agent", "subject": "rogue-bot", "verbs": ["read", "manage"]}
		]
	}`
	w = env.do(http.MethodPut, "/api/v1/skills/code-review/shares", escalateBody)
	if w.Code != http.StatusBadRequest && w.Code != http.StatusForbidden {
		t.Fatalf("non-owner delegated agent granting manage to another agent must fail, got %d %s", w.Code, w.Body.String())
	}

	// Dave has raw group "eng-sec" in claims, but GroupsKnown == false -> MUST fail closed!
	env.asUserUnknownGroups("dave", []string{"eng-sec"})
	w = env.do(http.MethodGet, "/ap/team-ap/skills/code-review/bundle", "")
	if w.Code != http.StatusForbidden || w.Header().Get("X-Aiplex-Error-Code") != "SHARE_ACCESS_DENIED" {
		t.Fatalf("GroupsKnown=false must fail closed on group grant: %d %s", w.Code, w.Body.String())
	}

	// Carol has verified group "eng-sec" (GroupsKnown == true) -> can fetch bundle AND fork into her own ownership!
	carol := env.asUser("carol", nil, []string{"eng-sec"})
	w = env.do(http.MethodGet, "/ap/team-ap/skills/code-review/bundle", "")
	if w.Code != http.StatusOK {
		t.Fatalf("carol verified group bundle fetch: %d %s", w.Code, w.Body.String())
	}
	var bundleResp SharedSkillBundleResponse
	if err := json.Unmarshal(w.Body.Bytes(), &bundleResp); err != nil {
		t.Fatal(err)
	}
	if bundleResp.Digest != created.LatestDigest || bundleResp.RequestID == "" {
		t.Fatalf("bundle response mismatch: %+v", bundleResp)
	}

	w = env.do(http.MethodPost, "/api/v1/skills/code-review/fork", `{"new_id":"carol-review","version":"v1","visibility":"private"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("carol fork: %d %s", w.Code, w.Body.String())
	}
	var forked SharedSkillView
	if err := json.Unmarshal(w.Body.Bytes(), &forked); err != nil {
		t.Fatal(err)
	}
	if forked.Owner.PrincipalID != carol.PrincipalID || forked.Provenance.ForkedFrom == nil || forked.Provenance.ForkedFrom.ResourceID != "code-review" || forked.Provenance.ForkedFrom.Digest != created.LatestDigest {
		t.Fatalf("fork lineage or owner wrong: %+v", forked)
	}
}

func TestSharingAndTrust_DelegatedScopeCeilingDimensionA(t *testing.T) {
	env := newSharingTrustEnv(t)

	// Register OAuth/WIF agent "narrow-agent" in registry.AgentStore with narrow AllowedScopes ceiling.
	if err := env.regStore.PutAgent(context.Background(), &models.Agent{
		ClientID:      "narrow-agent",
		DisplayName:   "Narrow Agent",
		Status:        "active",
		AllowedScopes: []string{"llm:surface:openai-surf:*", "llm:model:allowed-only"},
	}); err != nil {
		t.Fatal(err)
	}

	// Verify auth.WIFValidator.SyncUserScopes intersects human user's wildcard scopes with Agent.AllowedScopes.
	aliceID := auth.CanonicalPrincipalID(apIssuer, "people", "alice")
	if err := env.regStore.SetUserScopes(context.Background(), aliceID, []string{"llm:surface:*:*", "llm:model:*", "aiplex:tenant:tenant-a"}); err != nil {
		t.Fatal(err)
	}
	validator := auth.NewWIFValidator(env.regStore, auth.WIFConfig{WorkforcePoolID: "people"})
	delegatedIdentity := &models.WIFIdentity{
		PrincipalID: aliceID,
		Subject:     "alice",
		Provider:    apIssuer,
		PoolID:      "people",
		IsWorkforce: true,
		ActorID:     "narrow-agent",
	}
	resolved, err := validator.SyncUserScopes(context.Background(), delegatedIdentity)
	if err != nil {
		t.Fatal(err)
	}
	if scopeAllowed(resolved.Scopes, "llm:model:mock-gpt") {
		t.Fatalf("delegated token escaped Agent.AllowedScopes ceiling: scopes=%v", resolved.Scopes)
	}
	if !scopeAllowed(resolved.Scopes, "llm:model:allowed-only") || !scopeAllowed(resolved.Scopes, "aiplex:tenant:tenant-a") {
		t.Fatalf("delegated token lost allowed or tenancy scopes: scopes=%v", resolved.Scopes)
	}

	// Verify ConnectedHandler also enforces effectiveScopes even if broad scopes were injected on context.
	env.putAccessPoint(AccessPoint{
		ID:          "ceil-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})
	env.asDelegatedAgent("alice", "narrow-agent", "llm:surface:*:*", "llm:model:*")
	w := env.do(http.MethodPost, "/ap/ceil-ap/v1/chat/completions", `{"model":"mock-gpt","messages":[{"role":"user","content":"hi"}]}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("ConnectedHandler must enforce Agent.AllowedScopes ceiling on model call: got %d %s", w.Code, w.Body.String())
	}
}

func TestSharingAndTrust_GraduatedTrustSybilResistanceAntiRugPullAndCELGates(t *testing.T) {
	env := newSharingTrustEnv(t)

	// AccessPoint open-ap allows unverified skills so peers can adopt and build real usage;
	// prod-ap requires MinSkillTrustTier="trusted" AND CEL rule trust.distinct_non_owner_principals >= 5.
	env.putAccessPoint(AccessPoint{
		ID:          "open-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})
	env.putAccessPoint(AccessPoint{
		ID:                "prod-ap",
		CallerKinds:       []string{CallerUser, CallerAgent},
		MinSkillTrustTier: trust.TierTrusted,
		SkillRules: []toolpolicy.Rule{{
			ID:      "require-five-peers",
			Effect:  toolpolicy.Allow,
			When:    "!trust.quarantined && trust.distinct_non_owner_principals >= 5",
			Message: "production skills need at least 5 distinct non-owner principals",
		}},
		Models: []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})

	// 1. Alice creates tenant-visible skill.
	env.asUser("alice", nil, []string{"team-alpha"})
	w := env.do(http.MethodPost, "/ap/open-ap/skills", `{
		"id": "sql-guard",
		"name": "sql-guard",
		"version": "v1",
		"visibility": "tenant",
		"files": [{"path": "SKILL.md", "content": "---\nname: sql-guard\ndescription: Parameterize queries\n---\nNever concatenate SQL.\n"}]
	}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create sql-guard: %d %s", w.Code, w.Body.String())
	}
	var sk SharedSkillView
	_ = json.Unmarshal(w.Body.Bytes(), &sk)
	v1Digest := sk.LatestDigest

	// prod-ap hides sql-guard on GET /ap/prod-ap/skills while keeping servers & unavailable intact, and denies bundle fetch with TRUST_POLICY_DENIED.
	env.asUser("bob", nil, []string{"team-beta"})
	w = env.do(http.MethodGet, "/ap/prod-ap/skills", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /ap/prod-ap/skills: %d %s", w.Code, w.Body.String())
	}
	var apSkillsDoc map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &apSkillsDoc)
	if _, hasServers := apSkillsDoc["servers"]; !hasServers {
		t.Fatalf("GET /ap/{apid}/skills lost backward-compatible 'servers' field: %v", apSkillsDoc)
	}
	if _, hasUnavail := apSkillsDoc["unavailable"]; !hasUnavail {
		t.Fatalf("GET /ap/{apid}/skills lost backward-compatible 'unavailable' field: %v", apSkillsDoc)
	}
	if sharedArr, _ := apSkillsDoc["shared_skills"].([]any); len(sharedArr) != 0 {
		t.Fatalf("unverified skill must be hidden on prod-ap discovery, got %v", sharedArr)
	}

	w = env.do(http.MethodGet, "/ap/prod-ap/skills/sql-guard/bundle", "")
	if w.Code != http.StatusForbidden || w.Header().Get("X-Aiplex-Error-Code") != "TRUST_POLICY_DENIED" {
		t.Fatalf("prod-ap must deny unverified skill with TRUST_POLICY_DENIED: status=%d hdr=%q body=%s", w.Code, w.Header().Get("X-Aiplex-Error-Code"), w.Body.String())
	}

	// 2. Sybil resistance checks:
	// (a) Owner Alice fetching 25 times never increments DistinctNonOwnerPrincipals.
	env.asUser("alice", nil, []string{"team-alpha"})
	for i := 0; i < 25; i++ {
		if rw := env.do(http.MethodGet, "/ap/open-ap/skills/sql-guard/bundle", ""); rw.Code != http.StatusOK {
			t.Fatalf("alice fetch %d: %d", i, rw.Code)
		}
	}
	// (b) Single peer Bob looping 30 times in one day is capped at 5/day and 1 non-owner principal -> stays unverified!
	env.asUser("bob", nil, []string{"team-beta"})
	for i := 0; i < 30; i++ {
		if rw := env.do(http.MethodGet, "/ap/open-ap/skills/sql-guard/bundle", ""); rw.Code != http.StatusOK {
			t.Fatalf("bob fetch %d: %d", i, rw.Code)
		}
	}
	// (c) Injecting 50 caller-reported (OTLP) records for sql-guard@v1Digest NEVER promotes trust!
	now := time.Now().UTC()
	for i := 0; i < 50; i++ {
		if err := env.ledger.Append(context.Background(), usageledger.Record{
			ID:              fmt.Sprintf("ul_rep_%03d", i),
			TenantID:        "tenant-a",
			Plane:           usageledger.PlaneSkills,
			Source:          usageledger.SourceReported,
			Harness:         "claude-code",
			Provider:        "harness",
			Operation:       "invoke_skill",
			ResourceID:      "sql-guard",
			SkillName:       "sql-guard",
			ResourceVersion: "v1",
			ResourceDigest:  v1Digest,
			PrincipalID:     fmt.Sprintf("principal-spoof-%03d", i),
			CallerKind:      CallerUser,
			Status:          usageledger.StatusOK,
			Requests:        1,
			StartedAt:       now,
			FinishedAt:      now,
			Cost:            usageledger.Cost{Basis: usageledger.BasisUnknown},
		}); err != nil {
			t.Fatal(err)
		}
	}

	w = env.do(http.MethodGet, "/api/v1/skills/sql-guard/trust", "")
	var trustAfterSybil trust.Summary
	_ = json.Unmarshal(w.Body.Bytes(), &trustAfterSybil)
	if trustAfterSybil.Tier != trust.TierUnverified {
		t.Fatalf("Sybil + OTLP reported flood must NEVER unlock emerging/trusted: got %+v", trustAfterSybil)
	}
	if trustAfterSybil.ReportedUsesAdvisory != 50 {
		t.Fatalf("expected 50 advisory reported uses, got %d", trustAfterSybil.ReportedUsesAdvisory)
	}

	// 3. Second distinct non-owner workforce user Carol fetches -> crosses Emerging (>=5 deduplicated uses, >=2 non-owner principals)!
	env.asUser("carol", nil, []string{"team-gamma"})
	w = env.do(http.MethodGet, "/ap/open-ap/skills/sql-guard/bundle", "")
	if w.Code != http.StatusOK {
		t.Fatalf("carol fetch: %d", w.Code)
	}
	w = env.do(http.MethodGet, "/api/v1/skills/sql-guard/trust", "")
	var trustEmerging trust.Summary
	_ = json.Unmarshal(w.Body.Bytes(), &trustEmerging)
	if trustEmerging.Tier != trust.TierEmerging {
		t.Fatalf("expected emerging tier after 2nd non-owner principal, got %+v", trustEmerging)
	}

	// 4. Three more distinct non-owner workforce users (p3, p4, p5) use it 5 times each -> >=20 deduplicated uses across 5 non-owner principals -> Trusted!
	for idx, subj := range []string{"peer3", "peer4", "peer5"} {
		env.asUser(subj, nil, []string{fmt.Sprintf("team-%d", idx)})
		for use := 0; use < 5; use++ {
			if rw := env.do(http.MethodGet, "/ap/open-ap/skills/sql-guard/bundle", ""); rw.Code != http.StatusOK {
				t.Fatalf("%s use %d: %d", subj, use, rw.Code)
			}
		}
	}
	w = env.do(http.MethodGet, "/api/v1/skills/sql-guard/trust", "")
	var trustTrusted trust.Summary
	_ = json.Unmarshal(w.Body.Bytes(), &trustTrusted)
	if trustTrusted.Tier != trust.TierTrusted || trustTrusted.DistinctNonOwnerPrincipals < 5 {
		t.Fatalf("expected trusted tier with >=5 non-owner principals, got %+v", trustTrusted)
	}

	// Now prod-ap both lists sql-guard AND serves its bundle!
	env.asUser("bob", nil, []string{"team-beta"})
	w = env.do(http.MethodGet, "/ap/prod-ap/skills", "")
	_ = json.Unmarshal(w.Body.Bytes(), &apSkillsDoc)
	if sharedArr, _ := apSkillsDoc["shared_skills"].([]any); len(sharedArr) != 1 {
		t.Fatalf("trusted skill must be visible on prod-ap, got %v", sharedArr)
	}
	w = env.do(http.MethodGet, "/ap/prod-ap/skills/sql-guard/bundle", "")
	if w.Code != http.StatusOK {
		t.Fatalf("prod-ap bundle fetch of trusted skill failed: %d %s", w.Code, w.Body.String())
	}

	// 5. Operator attestation -> Verified (deployer refused, admin succeeds).
	env.asUser("deployer-dan", []models.IAMRole{models.RoleDeployer}, nil)
	if rw := env.do(http.MethodPost, "/api/v1/skills/sql-guard/attest", `{"notes":"audited"}`); rw.Code != http.StatusForbidden {
		t.Fatalf("deployer must not attest skills: %d", rw.Code)
	}
	env.asUser("admin-ada", []models.IAMRole{models.RoleAdmin}, nil)
	w = env.do(http.MethodPost, "/api/v1/skills/sql-guard/attest", `{"notes":"security-reviewed"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("admin attest: %d %s", w.Code, w.Body.String())
	}
	w = env.do(http.MethodGet, "/api/v1/skills/sql-guard/trust", "")
	var trustVerified trust.Summary
	_ = json.Unmarshal(w.Body.Bytes(), &trustVerified)
	if trustVerified.Tier != trust.TierVerified || !trustVerified.Attested {
		t.Fatalf("expected verified after attestation, got %+v", trustVerified)
	}

	// 6. Anti-rug-pull: Alice publishes v2 with new content -> v2 starts unverified (blocked on prod-ap!), while v1 stays verified!
	env.asUser("alice", nil, []string{"team-alpha"})
	w = env.do(http.MethodPost, "/api/v1/skills/sql-guard/versions", `{
		"version": "v2",
		"files": [{"path": "SKILL.md", "content": "---\nname: sql-guard\ndescription: Updated\n---\nNew unreviewed instructions.\n"}]
	}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("publish v2: %d %s", w.Code, w.Body.String())
	}
	var pubResp SharedSkillPublishResponse
	_ = json.Unmarshal(w.Body.Bytes(), &pubResp)
	if pubResp.Trust.Tier != trust.TierUnverified || pubResp.Trust.PriorLineageUses == 0 {
		t.Fatalf("v2 must reset to unverified while surfacing prior_lineage_uses: %+v", pubResp.Trust)
	}

	env.asUser("bob", nil, []string{"team-beta"})
	// Unpinned bundle fetch on prod-ap resolves latest (v2) -> blocked by TRUST_POLICY_DENIED!
	w = env.do(http.MethodGet, "/ap/prod-ap/skills/sql-guard/bundle", "")
	if w.Code != http.StatusForbidden || w.Header().Get("X-Aiplex-Error-Code") != "TRUST_POLICY_DENIED" {
		t.Fatalf("unreviewed v2 must be blocked on prod-ap: %d %s", w.Code, w.Body.String())
	}
	// Version-pinned ?version=v1 still succeeds on prod-ap because v1 digest is verified!
	w = env.do(http.MethodGet, "/ap/prod-ap/skills/sql-guard/bundle?version=v1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("pinned v1 must remain allowed on prod-ap: %d %s", w.Code, w.Body.String())
	}
}

func TestSharingAndTrust_SharedAgentInvokeParentRequestIDConnectionSharingAndAutoQuarantine(t *testing.T) {
	env := newSharingTrustEnv(t)

	// Save a native cloud agent-connection in store.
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
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
		Agents:      []AccessPointAgent{{Name: "cloud-helper", ConnectionRef: "cloud-helper"}},
	})

	// 1. Share native agent-connection via companion ACL to Bob (who has NO a2a:agent:* scope!).
	bob := env.asUser("bob", nil, []string{"eng"}, "llm:surface:openai-surf:*", "llm:model:mock-gpt")
	env.asUser("admin-ada", []models.IAMRole{models.RoleAdmin}, nil)
	w := env.do(http.MethodPut, "/api/v1/a2a/connections/cloud-helper/shares", fmt.Sprintf(`{
		"visibility": "shared",
		"grants": [{"subject_kind": "principal", "subject": %q, "verbs": ["read", "invoke"]}]
	}`, bob.PrincipalID))
	if w.Code != http.StatusOK {
		t.Fatalf("share agent-connection: %d %s", w.Code, w.Body.String())
	}

	// Bob sees cloud-helper in GET /ap/agent-ap/agents and inspects GET /api/v1/a2a/connections/cloud-helper/trust!
	env.asUser("bob", nil, []string{"eng"}, "llm:surface:openai-surf:*", "llm:model:mock-gpt")
	w = env.do(http.MethodGet, "/ap/agent-ap/agents", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list ap agents: %d %s", w.Code, w.Body.String())
	}
	var agentsList struct {
		Agents       []map[string]any  `json:"agents"`
		SharedAgents []SharedAgentView `json:"shared_agents"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &agentsList)
	if len(agentsList.Agents) != 1 || agentsList.Agents[0]["name"] != "cloud-helper" {
		t.Fatalf("bob should see shared cloud-helper in /ap/agent-ap/agents: %+v", agentsList)
	}
	w = env.do(http.MethodGet, "/api/v1/a2a/connections/cloud-helper/trust", "")
	if w.Code != http.StatusOK {
		t.Fatalf("bob inspect connection trust: %d %s", w.Code, w.Body.String())
	}

	// 2. Alice creates a skill AND a declarative SharedAgent referencing that skill, shared across the tenant.
	env.asUser("alice", nil, []string{"eng"}, "llm:surface:openai-surf:*", "llm:model:mock-gpt")
	w = env.do(http.MethodPost, "/ap/agent-ap/skills", `{
		"id": "go-style",
		"name": "go-style",
		"version": "v1",
		"visibility": "tenant",
		"files": [{"path": "SKILL.md", "content": "---\nname: go-style\ndescription: Go conventions\n---\nPropagate errors with ? or explicit checks.\n"}]
	}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create go-style: %d %s", w.Code, w.Body.String())
	}
	var sk SharedSkillView
	_ = json.Unmarshal(w.Body.Bytes(), &sk)

	w = env.do(http.MethodPost, "/ap/agent-ap/agents/shared", fmt.Sprintf(`{
		"id": "go-reviewer",
		"version": "v1",
		"visibility": "tenant",
		"spec": {
			"name": "Go Reviewer",
			"instructions": "Review patches concisely.",
			"model": "mock-gpt",
			"skill_refs": [{"skill_id": "go-style", "version": "v1", "digest": %q}]
		}
	}`, sk.LatestDigest))
	if w.Code != http.StatusCreated {
		t.Fatalf("create shared agent: %d %s", w.Code, w.Body.String())
	}

	// 3. Bob invokes go-reviewer through /ap/agent-ap/agents/go-reviewer/invoke!
	env.asUser("bob", nil, []string{"eng"}, "llm:surface:openai-surf:*", "llm:model:mock-gpt")
	w = env.do(http.MethodPost, "/ap/agent-ap/agents/go-reviewer/invoke", `{"input":"Review handler.go"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("invoke shared agent: %d %s", w.Code, w.Body.String())
	}
	var invResp SharedAgentInvokeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &invResp); err != nil {
		t.Fatal(err)
	}
	if invResp.Output == "" || invResp.RequestID == "" || invResp.SkillDigests["go-style"] != sk.LatestDigest {
		t.Fatalf("unexpected shared agent invoke response: %+v", invResp)
	}
	if invResp.Trust.TotalManagedUses != 1 || invResp.Trust.DistinctNonOwnerPrincipals != 1 {
		t.Fatalf("expected updated trust with 1 non-owner use on invoke response: %+v", invResp.Trust)
	}
	// Verify system prompt delivered to mock LLM included SKILL.md!
	llmReqs := env.mockLLM.Requests()
	if len(llmReqs) == 0 || !strings.Contains(string(llmReqs[len(llmReqs)-1].Body), "Propagate errors") {
		t.Fatalf("expected resolved SKILL.md content in child LLM request body")
	}

	// 4. Verify ParentRequestID correlation across child skillsplex and llmplex usage records, and usage summary group-by!
	env.asUser("admin-ada", []models.IAMRole{models.RoleAdmin}, nil)
	w = env.do(http.MethodGet, "/api/v1/usage/records?parent_request_id="+invResp.RequestID, "")
	if w.Code != http.StatusOK {
		t.Fatalf("query child usage records by parent_request_id: %d %s", w.Code, w.Body.String())
	}
	var childPage usageledger.Page
	_ = json.Unmarshal(w.Body.Bytes(), &childPage)
	if len(childPage.Records) != 2 {
		t.Fatalf("expected 2 child records (skillsplex + llmplex) correlated to parent %s, got %d: %+v", invResp.RequestID, len(childPage.Records), childPage.Records)
	}
	seenPlanes := map[string]bool{}
	for _, r := range childPage.Records {
		seenPlanes[r.Plane] = true
		if r.ParentRequestID != invResp.RequestID {
			t.Fatalf("child record ParentRequestID = %q, want %q", r.ParentRequestID, invResp.RequestID)
		}
	}
	if !seenPlanes[usageledger.PlaneSkills] || !seenPlanes[usageledger.PlaneLLM] {
		t.Fatalf("expected both skillsplex and llmplex child records, got %v", seenPlanes)
	}

	w = env.do(http.MethodGet, "/api/v1/usage/summary?plane=skillsplex&by=skill,resource_digest", "")
	if w.Code != http.StatusOK {
		t.Fatalf("usage summary plane=skillsplex: %d %s", w.Code, w.Body.String())
	}

	// 5. Auto-quarantine on negative feedback from 3 distinct principals, then operator ClearQuarantine!
	var agentRecordIDs []string
	for _, subj := range []string{"peer-a", "peer-b", "peer-c"} {
		p := env.asUser(subj, nil, []string{"eng"}, "llm:surface:openai-surf:*", "llm:model:mock-gpt")
		rw := env.do(http.MethodPost, "/ap/agent-ap/agents/go-reviewer/invoke", `{"input":"test run"}`)
		if rw.Code != http.StatusOK {
			t.Fatalf("%s invoke: %d %s", subj, rw.Code, rw.Body.String())
		}
		var ir SharedAgentInvokeResponse
		_ = json.Unmarshal(rw.Body.Bytes(), &ir)
		// Find parent a2aplex record for ir.RequestID and post -1 feedback as this principal!
		page, lErr := env.ledger.List(context.Background(), "tenant-a", usageledger.Query{
			Filter: usageledger.Filter{Plane: usageledger.PlaneA2A, RequestID: ir.RequestID, PrincipalID: p.PrincipalID},
			Limit:  10,
		})
		if lErr != nil || len(page.Records) != 1 {
			t.Fatalf("lookup parent a2aplex record for %s: err=%v count=%d", subj, lErr, len(page.Records))
		}
		agentRecordIDs = append(agentRecordIDs, page.Records[0].ID)
		fw := env.do(http.MethodPost, "/api/v1/usage/records/"+page.Records[0].ID+"/feedback", `{"score":-1,"label":"bad"}`)
		if fw.Code != http.StatusCreated && fw.Code != http.StatusOK {
			t.Fatalf("post negative feedback: %d %s", fw.Code, fw.Body.String())
		}
	}
	_ = agentRecordIDs

	// Now go-reviewer must auto-quarantine and block subsequent invocations with 403 TRUST_POLICY_DENIED!
	env.asUser("bob", nil, []string{"eng"}, "llm:surface:openai-surf:*", "llm:model:mock-gpt")
	w = env.do(http.MethodPost, "/ap/agent-ap/agents/go-reviewer/invoke", `{"input":"should be blocked"}`)
	if w.Code != http.StatusForbidden || w.Header().Get("X-Aiplex-Error-Code") != "TRUST_POLICY_DENIED" {
		t.Fatalf("expected auto-quarantine 403 TRUST_POLICY_DENIED after 3 negative feedback principals, got %d hdr=%q body=%s", w.Code, w.Header().Get("X-Aiplex-Error-Code"), w.Body.String())
	}

	// Operator (deployer role) clears quarantine via DELETE /api/v1/a2a/shared/go-reviewer/quarantine -> invocation works again!
	env.asUser("deployer-dan", []models.IAMRole{models.RoleDeployer}, nil)
	w = env.do(http.MethodDelete, "/api/v1/a2a/shared/go-reviewer/quarantine", `{"reason":"false alarm resolved"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("clear quarantine: %d %s", w.Code, w.Body.String())
	}

	env.asUser("bob", nil, []string{"eng"}, "llm:surface:openai-surf:*", "llm:model:mock-gpt")
	w = env.do(http.MethodPost, "/ap/agent-ap/agents/go-reviewer/invoke", `{"input":"restored"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("invoke after clearing quarantine failed: %d %s", w.Code, w.Body.String())
	}
}
