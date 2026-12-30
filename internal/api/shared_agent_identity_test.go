package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// A shared agent's model call is the caller's call, not the agent owner's. These
// tests pin that down from the usage ledger: the child record carries the same
// verified identity as the agent exchange and points back to it.

const innerCallActor = "helper-bot"

var innerCallScopes = []string{"llm:surface:openai-surf:*", "llm:model:mock-gpt"}

// newInnerCallEnv has alice own a tenant-visible, model-backed shared agent with
// no skills, on an access point that admits users and agents.
func newInnerCallEnv(t *testing.T) *sharingTrustEnv {
	t.Helper()
	env := newSharingTrustEnv(t)
	env.putAccessPoint(AccessPoint{
		ID:          "agent-ap",
		CallerKinds: []string{CallerUser, CallerAgent},
		Models:      []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	})
	// A delegated call keeps only the scopes its registered agent is allowed.
	if err := env.regStore.PutAgent(context.Background(), &models.Agent{
		ClientID:      innerCallActor,
		DisplayName:   "Helper Bot",
		Status:        models.AgentStatusActive,
		AllowedScopes: innerCallScopes,
	}); err != nil {
		t.Fatal(err)
	}
	env.asUser("alice", nil, []string{"eng"}, innerCallScopes...)
	w := env.do(http.MethodPost, "/ap/agent-ap/agents/shared", `{
		"id": "go-reviewer",
		"version": "v1",
		"visibility": "tenant",
		"spec": {"name": "Go Reviewer", "instructions": "Review patches concisely.", "model": "mock-gpt"}
	}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create shared agent: %d %s", w.Code, w.Body.String())
	}
	if n := len(env.mockLLM.Requests()); n != 0 {
		t.Fatalf("model requests before any invocation = %d, want 0", n)
	}
	return env
}

func innerCallBob(env *sharingTrustEnv) *models.WIFIdentity {
	return env.asUser("bob", nil, []string{"eng"}, innerCallScopes...)
}

// assertInnerCallRanAsCaller checks the one model record against the agent
// exchange that made it.
func assertInnerCallRanAsCaller(t *testing.T, env *sharingTrustEnv, parentRequestID, actorID, callerKind string) {
	t.Helper()
	if n := len(env.mockLLM.Requests()); n != 1 {
		t.Fatalf("model requests = %d, want 1", n)
	}
	env.h.Ledger.Flush()
	list := func(f usageledger.Filter) []usageledger.Record {
		page, err := env.ledger.List(context.Background(), "tenant-a", usageledger.Query{Filter: f, Limit: 10})
		if err != nil {
			t.Fatalf("list usage records: %v", err)
		}
		return page.Records
	}
	parents := list(usageledger.Filter{Plane: usageledger.PlaneA2A, RequestID: parentRequestID})
	if parentRequestID == "" || len(parents) != 1 {
		t.Fatalf("agent records for request %q = %d, want 1", parentRequestID, len(parents))
	}
	children := list(usageledger.Filter{Plane: usageledger.PlaneLLM})
	if len(children) != 1 {
		t.Fatalf("model records = %d, want 1: %+v", len(children), children)
	}
	p, c := parents[0], children[0]

	if c.ParentRequestID != p.RequestID {
		t.Errorf("child ParentRequestID = %q, want %q", c.ParentRequestID, p.RequestID)
	}
	if c.RequestID == "" || c.RequestID == p.RequestID {
		t.Errorf("child RequestID = %q, want a new ID (parent %q)", c.RequestID, p.RequestID)
	}
	if c.Source != usageledger.SourceManaged {
		t.Errorf("child Source = %q, want %q", c.Source, usageledger.SourceManaged)
	}
	for _, f := range []struct{ name, child, parent, want string }{
		{"TenantID", c.TenantID, p.TenantID, "tenant-a"},
		{"PrincipalID", c.PrincipalID, p.PrincipalID, auth.CanonicalPrincipalID(apIssuer, "people", "bob")},
		{"ActorID", c.ActorID, p.ActorID, actorID},
		{"CallerKind", c.CallerKind, p.CallerKind, callerKind},
		{"AccessPointID", c.AccessPointID, p.AccessPointID, "agent-ap"},
	} {
		if f.child != f.want || f.parent != f.want {
			t.Errorf("%s: child %q, parent %q, want both %q", f.name, f.child, f.parent, f.want)
		}
	}
	if c.PrincipalID == auth.CanonicalPrincipalID(apIssuer, "people", "alice") {
		t.Errorf("child ran as the agent owner: %q", c.PrincipalID)
	}
}

func TestSharedAgentInnerCallRunsAsTheCaller(t *testing.T) {
	cases := []struct {
		name, actorID, callerKind string
		become                    func(*sharingTrustEnv)
	}{
		{"user", "", CallerUser, func(env *sharingTrustEnv) { innerCallBob(env) }},
		{"delegated agent", innerCallActor, CallerAgent, func(env *sharingTrustEnv) {
			env.asDelegatedAgent("bob", innerCallActor, innerCallScopes...)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newInnerCallEnv(t)
			tc.become(env)
			w := env.do(http.MethodPost, "/ap/agent-ap/agents/go-reviewer/invoke", `{"input":"Review handler.go"}`)
			if w.Code != http.StatusOK {
				t.Fatalf("invoke shared agent: %d %s", w.Code, w.Body.String())
			}
			var resp SharedAgentInvokeResponse
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			assertInnerCallRanAsCaller(t, env, resp.RequestID, tc.actorID, tc.callerKind)
		})
	}
}

func TestSharedAgentViaA2ARouteKeepsTheChain(t *testing.T) {
	env := newInnerCallEnv(t)
	innerCallBob(env)
	w := env.do(http.MethodPost, "/ap/agent-ap/a2a/go-reviewer",
		`{"jsonrpc":"2.0","id":"1","method":"tasks/send","params":{"id":"task-1","message":{"role":"user","parts":[{"type":"text","text":"Review handler.go"}]}}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("tasks/send: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Result struct {
			Output SharedAgentInvokeResponse `json:"output"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	assertInnerCallRanAsCaller(t, env, resp.Result.Output.RequestID, "", CallerUser)
}

const innerCallBudgetID = "inner-model-cap"

// attachInnerCallQuota puts both the agent exchange and its model call behind a
// QuotaHost, with a one-request budget for member that counts only the model
// call: its provider is the model's, not the agent's. The model call's binding
// names the funding account "team"; agentAccount is the agent exchange's.
func attachInnerCallQuota(t *testing.T, env *sharingTrustEnv, now time.Time, member, agentAccount string) {
	t.Helper()
	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant-a",
		ID:          "inner-call-policy",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters:      map[string]quotaplex.Meter{"requests": {ID: "requests", Unit: "requests"}},
		Accounts: []quotaplex.Account{
			{ID: "team", Priority: 10, TenantWide: true},
			{ID: "other", Priority: 20, TenantWide: true},
		},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "tenant-cap", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 64}},
	}
	binding := func(id, plane, resource, operation, provider, account string) QuotaBinding {
		return QuotaBinding{
			ID: id, TenantID: "tenant-a", Plane: plane, ResourceID: resource, OperationID: operation,
			Model: "mock-gpt", Profile: quotaProfileRequests, FundingAccountID: account,
			Provider: provider, Meters: map[string]string{"requests": "requests"},
		}
	}
	cfg := QuotaHostConfig{
		MaxMembershipAge: time.Hour,
		Tenants:          []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{
			binding("openai-chat", "llmplex", "openai-surf", "compat.chat-completions", "openai-compatible", "team"),
			binding("go-reviewer-invoke", "a2aplex", "go-reviewer", "invoke", "aiplex-agent", agentAccount),
		},
	}
	qHost, err := NewQuotaHost(context.Background(), cfg, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
	if err != nil {
		t.Fatalf("NewQuotaHost: %v", err)
	}
	raw, err := json.Marshal(budgets.Budget{
		ID:      innerCallBudgetID,
		Limit:   budgets.Limit{Amount: "1", Unit: budgets.UnitRequests},
		Window:  budgets.Window{Kind: "rolling", Hours: 1},
		Members: budgets.Members{Principals: []string{member}, Providers: []string{"openai-compatible"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := resources.Record{TenantID: "tenant-a", Kind: budgets.Kind, ID: innerCallBudgetID, Spec: raw}
	if _, err := env.store.Put(context.Background(), rec, 0); err != nil {
		t.Fatal(err)
	}
	env.h.Quota = qHost
	env.h.authorizationClock = func() time.Time { return now }
	env.h.AttachBudgets()
	env.h.ResolveAccess = func(_ context.Context, id *models.WIFIdentity) (*models.ResolvedAccess, error) {
		env.mu.Lock()
		defer env.mu.Unlock()
		return &models.ResolvedAccess{
			Identity: *id,
			Roles:    append([]models.IAMRole(nil), env.roles...),
			Scopes:   append([]string(nil), env.scopes...),
		}, nil
	}
}

// The budget that stops the agent's model call is the invoking caller's: not the
// agent owner's, and not one that every user of the agent shares.
func TestSharedAgentInnerCallDrawsOnTheCallersBudget(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	env := newInnerCallEnv(t)
	attachInnerCallQuota(t, env, now, auth.CanonicalPrincipalID(apIssuer, "people", "bob"), "team")
	invoke := func(user string) (int, string, string) {
		asVerifiedQuotaUser(env, now, user, nil, []string{"eng"}, innerCallScopes...)
		w := env.do(http.MethodPost, "/ap/agent-ap/agents/go-reviewer/invoke", `{"input":"Review handler.go"}`)
		return w.Code, w.Header().Get(errorcode.Header), w.Body.String()
	}

	if status, _, body := invoke("bob"); status != http.StatusOK {
		t.Fatalf("bob's first invocation: %d %s", status, body)
	}
	env.h.Ledger.Flush()
	page, err := env.ledger.List(context.Background(), "tenant-a", usageledger.Query{
		Filter: usageledger.Filter{Plane: usageledger.PlaneLLM}, Limit: 10,
	})
	if err != nil {
		t.Fatalf("list usage records: %v", err)
	}
	if len(page.Records) != 1 {
		t.Fatalf("model records = %d, want 1: %+v", len(page.Records), page.Records)
	}
	child := page.Records[0]
	if child.QuotaAttemptID == "" || child.ParentRequestID == "" {
		t.Errorf("child QuotaAttemptID = %q, ParentRequestID = %q, want both set", child.QuotaAttemptID, child.ParentRequestID)
	}
	if len(child.BudgetIDs) != 1 || child.BudgetIDs[0] != innerCallBudgetID {
		t.Errorf("child BudgetIDs = %v, want [%s]", child.BudgetIDs, innerCallBudgetID)
	}

	before := len(env.mockLLM.Requests())
	status, code, body := invoke("bob")
	if status != http.StatusTooManyRequests || code != "QUOTA_BUDGET_EXHAUSTED" {
		t.Fatalf("bob's second invocation: %d %q %s, want 429 QUOTA_BUDGET_EXHAUSTED", status, code, body)
	}
	if n := len(env.mockLLM.Requests()); n != before {
		t.Fatalf("model requests after refusal = %d, want %d", n, before)
	}

	if status, _, body := invoke("carol"); status != http.StatusOK {
		t.Fatalf("carol's invocation: %d %s", status, body)
	}
	if n := len(env.mockLLM.Requests()); n != before+1 {
		t.Fatalf("model requests after carol = %d, want %d", n, before+1)
	}
}

const fundingHeader = "X-Aiplex-Funding-Account"

// Both ways of building a child request keep the headers that say who pays and
// which operation this is, on the caller's own verified context.
func TestSharedAgentChildRequestsKeepThePayer(t *testing.T) {
	env := newInnerCallEnv(t)
	identity := innerCallBob(env)
	base := httptest.NewRequest(http.MethodPost, "/ap/agent-ap/agents/go-reviewer/invoke", nil)
	base = base.WithContext(context.WithValue(base.Context(), keyWIFIdentity, identity))
	base.Header.Set(fundingHeader, "team")
	base.Header.Set("Idempotency-Key", "k1")
	childCtx, _ := newChildRequestContext(base.Context(), "parent-request")

	ap := AccessPoint{
		ID:     "agent-ap",
		Models: []AccessPointModel{{Name: "mock-gpt", SurfaceRef: "openai-surf", NativeModel: "mock-gpt"}},
	}
	_, model, status, code, msg, ok := env.h.buildInProcessModelRequest(base, childCtx, "tenant-a", ap,
		agentplex.AgentSpec{Model: "mock-gpt"}, "", []map[string]any{{"role": "user", "content": "hi"}})
	if !ok {
		t.Fatalf("buildInProcessModelRequest: %d %s %s", status, code, msg)
	}
	const delegatePath = "/api/v1/a2a/connections/peer/invoke"
	delegate := delegateRequest(base.WithContext(childCtx), &accessPointCall{}, delegatePath, "peer", []byte(`{}`))

	for _, tc := range []struct {
		name, path string
		req        *http.Request
	}{
		{"model", "/ap/agent-ap/v1/chat/completions", model},
		{"delegate", delegatePath, delegate},
	} {
		if got := tc.req.Header.Get(fundingHeader); got != "team" {
			t.Errorf("%s: %s = %q, want %q", tc.name, fundingHeader, got, "team")
		}
		if got := tc.req.Header.Get("Idempotency-Key"); got != "k1" {
			t.Errorf("%s: Idempotency-Key = %q, want %q", tc.name, got, "k1")
		}
		if tc.req.URL.Path != tc.path {
			t.Errorf("%s: path = %q, want %q", tc.name, tc.req.URL.Path, tc.path)
		}
		if got := GetWIFIdentity(tc.req.Context()); got != identity {
			t.Errorf("%s: identity = %+v, want the caller's", tc.name, got)
		}
	}
}

// The account the caller names is the one the agent's model call is charged to.
// The agent exchange is not pinned to an account here, and "other" is an account
// the policy defines, so only the model call's own binding can refuse the name.
func TestSharedAgentInnerCallUsesTheCallersFundingAccount(t *testing.T) {
	cases := []struct {
		account, code string
		status, calls int
	}{
		{"team", "", http.StatusOK, 1},
		{"other", "QUOTA_FUNDING_DENIED", http.StatusForbidden, 0},
	}
	for _, tc := range cases {
		t.Run(tc.account, func(t *testing.T) {
			now := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
			env := newInnerCallEnv(t)
			attachInnerCallQuota(t, env, now, auth.CanonicalPrincipalID(apIssuer, "people", "bob"), "")
			asVerifiedQuotaUser(env, now, "bob", nil, []string{"eng"}, innerCallScopes...)
			w := env.do(http.MethodPost, "/ap/agent-ap/agents/go-reviewer/invoke", `{"input":"Review handler.go"}`,
				fundingHeader, tc.account)
			if w.Code != tc.status || w.Header().Get(errorcode.Header) != tc.code {
				t.Fatalf("invoke: %d %q %s, want %d %q", w.Code, w.Header().Get(errorcode.Header), w.Body.String(), tc.status, tc.code)
			}
			if n := len(env.mockLLM.Requests()); n != tc.calls {
				t.Fatalf("model requests = %d, want %d", n, tc.calls)
			}
		})
	}
}
