package api

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type teamRequest struct{ name, method, path, body string }

// teamRequests is one request of every kind that asks for the trust of agents or skills.
var teamRequests = []teamRequest{
	{"agent call", "POST", "/ap/team-ap/agents/helper/invoke", `{"operation":"query","payload":{"class_method":"query","input":{}}}`},
	{"shared agent call", "POST", "/ap/team-ap/agents/outer/invoke", `{"operation":"query","payload":{"class_method":"query","input":{}}}`},
	{"A2A call", "POST", "/ap/team-ap/a2a/remote", `{"jsonrpc":"2.0","id":1,"method":"tasks/send","params":{"id":"task-1","message":{"role":"user","parts":[{"type":"text","text":"hi"}]}}}`},
	{"skill bundle", "GET", "/ap/team-ap/skills/style/bundle", ""},
	{"skill read over MCP", "POST", "/ap/team-ap/mcp", `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"skill://style/SKILL.md"}}`},
	{"agent card", "GET", "/ap/team-ap/.well-known/agent.json", ""},
	{"agents of the access point", "GET", "/ap/team-ap/agents", ""},
	{"skills of the access point", "GET", "/ap/team-ap/skills", ""},
	{"skills over MCP", "POST", "/ap/team-ap/mcp", `{"jsonrpc":"2.0","id":1,"method":"skills/list"}`},
	{"shared agents", "GET", "/api/v1/a2a/shared", ""},
	{"skills", "GET", "/api/v1/skills", ""},
	{"marketplace", "GET", "/api/v1/marketplace", ""},
	{"trust of an agent", "GET", "/api/v1/a2a/shared/outer/trust", ""},
}

// newTrustTeam is a team whose access point offers two saved agents, a shared agent
// that calls the first and a skill. agent answers for the saved agents.
func newTrustTeam(t *testing.T, agent http.HandlerFunc) *sharingTrustEnv {
	t.Helper()
	env := sharedAgent(t, sharedAgentKinds[0].spec, agent)
	seedA2AConn(t, env.store, "tenant-a", "remote", env.mockAgent.URL, "agent-id", "someone", sharing.VisibilityTenant, 0)
	env.putAccessPoint(AccessPoint{
		ID: "team-ap", CallerKinds: []string{CallerUser},
		Agents: []AccessPointAgent{{Name: "helper", ConnectionRef: "helper"}, {Name: "remote", ConnectionRef: "remote"}},
	})
	env.asUser("alice", nil, []string{"eng"}, "a2a:agent:helper:*", "a2a:agent:remote:*")
	if w := env.do("POST", "/api/v1/skills", `{"id":"style","name":"style","description":"d","version":"v1","visibility":"tenant",
		"files":[{"path":"SKILL.md","content":"---\nname: style\ndescription: d\n---\nBe brief.\n"}]}`); w.Code != http.StatusCreated {
		t.Fatal(w.Code, w.Body)
	}
	return env
}

func agentAnswers(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"id":"task-1","status":{"state":"completed"}}}`)
}

// One caller whose calls fail, are refused and are judged badly changes nothing for
// others, who need the tier that the agents and the skill have earned. Nor does an outage
// that everybody saw, once it is over.
func TestOneCallerChangesNothingForOthers(t *testing.T) {
	var down atomic.Bool
	env := newTrustTeam(t, func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		agentAnswers(w, r)
	})
	as := func(who string, times int, requests []teamRequest) (answers []string) {
		env.asUser(who, nil, []string{"eng"}, "a2a:agent:helper:*", "a2a:agent:remote:*")
		for _, request := range slices.Repeat(requests, times) {
			w := env.do(request.method, request.path, request.body)
			names := slices.DeleteFunc([]string{"helper", "outer", "style"}, func(name string) bool { return !strings.Contains(w.Body.String(), `"`+name+`"`) })
			answers = append(answers, fmt.Sprint(request.name, ": ", names, " ", w.Code))
			if times > 2 {
				env.do("POST", "/ap/team-ap/usage/records/"+w.Header().Get(AccessPointRequestIDHeader)+"/feedback", `{"score":-1}`)
			}
		}
		return answers
	}
	for _, who := range []string{"bob", "carol", "dave"} {
		as(who, 2, teamRequests)
	}
	env.asUser("ops", []models.IAMRole{models.RoleAdmin}, nil)
	for _, path := range []string{"/api/v1/a2a/connections/helper", "/api/v1/a2a/shared/outer", "/api/v1/skills/style"} {
		if w := env.do("PUT", path+"/shares", `{"owner":{"principal_id":"someone"},"visibility":"shared","grants":[{"subject_kind":"group","subject":"eng","verbs":["read","use","invoke"],"min_trust_tier":"emerging"}]}`); w.Code != http.StatusOK {
			t.Fatal(path, w.Code, w.Body)
		}
	}
	before := as("bob", 1, teamRequests)
	check := func(when string) {
		t.Helper()
		if after := as("bob", 1, teamRequests); !slices.Equal(after, before) {
			t.Errorf("%s:\nbefore %v\nafter  %v", when, before, after)
		}
	}
	if slices.ContainsFunc(before, func(answer string) bool { return !strings.HasSuffix(answer, "200") }) {
		t.Fatal(before)
	}

	as("mallory", 6, []teamRequest{
		{"unknown operation", "POST", "/ap/team-ap/agents/helper/invoke", `{"operation":"none","payload":{}}`},
		{"no input", "POST", "/ap/team-ap/agents/helper/invoke", `{"operation":"query","payload":{}}`},
		{"no input for the shared agent", "POST", "/ap/team-ap/agents/outer/invoke", `{"operation":"query","payload":{}}`},
		{"unknown file", "POST", "/ap/team-ap/mcp", `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"skill://style/none"}}`},
	})
	down.Store(true)
	as("mallory", 6, teamRequests)
	down.Store(false)
	check("after the failures of one caller")

	down.Store(true)
	for _, who := range []string{"bob", "carol", "dave", "erin", "frank", "grace"} {
		as(who, 2, teamRequests)
	}
	down.Store(false)
	check("after an outage")
}

// The classes in the records of agents and skills: failures of the agent or the skill, and
// those that say nothing about it, however many callers have them.
func TestOnlyFailuresOfAnAgentCountAgainstIt(t *testing.T) {
	failures := strings.Fields(`upstream_error timeout model_invocation_failed delegate_invocation_failed child_invocation_failed`)
	neutral := strings.Fields(`
		access_denied access_policy_denied access_policy_unavailable approval_invalid approval_required approval_unavailable
		client_disconnected client_error conflict delegated_oauth_required delegated_oauth_unavailable execution_admission_denied
		forbidden identity_error invalid_request model_not_found not_found rate_limited scope_denied
		server_error share_denied share_policy_unavailable stream_aborted task_forbidden task_not_found task_store_unavailable
		trust_quarantined trust_tier_denied trust_unavailable unauthenticated unavailable unsupported upstream_auth
		a_class_that_nobody_knows`)
	for _, class := range slices.Concat(failures, neutral) {
		if trust.ResourceFailure(class) != slices.Contains(failures, class) {
			t.Errorf("%s counts against the agent: %v", class, trust.ResourceFailure(class))
		}
	}

	now := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	ledger := usageledger.NewMemoryStore(usageledger.WithClock(func() time.Time { return now }))
	record := func(caller int, status, class string) {
		if err := ledger.Append(t.Context(), usageledger.Record{
			ID: usageledger.NewID(), TenantID: "t", StartedAt: now, FinishedAt: now, Plane: usageledger.PlaneA2A, ResourceID: "helper", ResourceDigest: "d",
			PrincipalID: fmt.Sprint("caller-", caller), Status: status, ErrorClass: class, Source: usageledger.SourceManaged, Requests: 1, Cost: usageledger.UnknownCost(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	evaluate := func() trust.Summary {
		sum, err := trust.NewService(ledger, nil).Evaluate(t.Context(), trust.Target{TenantID: "t", Plane: usageledger.PlaneA2A, ResourceID: "helper", TargetDigest: "d"})
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	for call := range 25 {
		record(call%5, usageledger.StatusOK, "")
	}
	want := evaluate()
	for _, class := range neutral {
		for caller := range 6 {
			record(caller, usageledger.StatusError, class)
			record(caller, usageledger.StatusDenied, class)
		}
	}
	got := evaluate()
	if got.Quarantined || got.Tier != trust.TierTrusted || *got.TrustScore != *want.TrustScore || *got.WilsonLowerBound != *want.WilsonLowerBound || *got.SuccessRate != 1 {
		t.Errorf("before %+v\nafter  %+v", want, got)
	}
}
