package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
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

// Whatever quarantined an agent or a skill, its trust says why and an operator ends it.
func TestOperatorsQuarantineAndFreeEveryKind(t *testing.T) {
	env := newTrustTeam(t, agentAnswers)
	store := &fleetHookStore{Store: env.store}
	env.h.Store = store
	env.h.ConfigureSharingAndTrust(env.ledger, env.feedback)
	for path, content := range map[string]string{
		"/api/v1/a2a/shared/outer": `"delegate_connection_id":"helper","description":"second"`,
		"/api/v1/skills/style":     `"files":[{"path":"SKILL.md","content":"---\nname: style\ndescription: d\n---\nBe clear.\n"}]`,
	} {
		for _, version := range []string{"v2", "v3"} { // Both have one digest, because their content is the same.
			if w := env.do("POST", path+"/versions", `{"version":"`+version+`",`+content+`}`); w.Code != http.StatusCreated {
				t.Fatal(path, w.Code, w.Body)
			}
		}
	}
	call := func(who string, request teamRequest) (*httptest.ResponseRecorder, string) {
		env.asUser(who, nil, []string{"eng"}, "a2a:agent:helper:*")
		w := env.do(request.method, request.path, request.body)
		return w, w.Header().Get(errorcode.Header)
	}
	for _, kind := range []struct {
		plane, path string
		call        teamRequest // of the latest version
		older       []string    // versions
	}{
		{usageledger.PlaneA2A, "/api/v1/a2a/connections/helper", teamRequests[0], nil},
		{usageledger.PlaneA2A, "/api/v1/a2a/shared/outer", teamRequests[1], []string{"v1"}},
		{usageledger.PlaneSkills, "/api/v1/skills/style", teamRequests[3], []string{"v1"}},
	} {
		decide := func(method, body string, want int) string {
			t.Helper()
			env.asUser("ops", []models.IAMRole{models.RoleDeployer}, nil)
			w := env.do(method, kind.path+"/quarantine", body)
			if w.Code != want {
				t.Fatalf("%s %s %s: %d %s", method, kind.path, body, w.Code, w.Body)
			}
			return w.Body.String()
		}
		refused := func(why string) {
			t.Helper()
			if w, code := call("bob", kind.call); w.Code != http.StatusForbidden || code != "TRUST_POLICY_DENIED" {
				t.Errorf("%s with a quarantine: %d %s", kind.call.name, w.Code, w.Body)
			}
			if w := env.do("GET", kind.path+"/trust", ""); !strings.Contains(w.Body.String(), why) {
				t.Errorf("%s does not say why: %d %s", kind.path, w.Code, w.Body)
			}
		}
		freed := func(versions string) {
			t.Helper()
			decide("DELETE", versions, http.StatusOK)
			if w, _ := call("bob", kind.call); w.Code != http.StatusOK {
				t.Errorf("%s after the quarantine: %d %s", kind.call.name, w.Code, w.Body)
			}
		}
		people := []string{"bob", "carol", "dave"}
		used := map[string]string{} // the record of a call by each
		for _, who := range people {
			w, _ := call(who, kind.call)
			used[who] = w.Header().Get(AccessPointRequestIDHeader)
		}
		reject := func() {
			t.Helper()
			for _, who := range people {
				env.asUser(who, nil, []string{"eng"})
				if w := env.do("POST", "/ap/team-ap/usage/records/"+used[who]+"/feedback", `{"score":-1}`); w.Code >= 300 {
					t.Fatal(w.Code, w.Body)
				}
			}
		}

		decide("POST", `{"reason":"first look","all_versions":true}`, http.StatusOK)
		store.beforePut = func(resources.Record, uint64) error {
			store.beforePut = nil
			decide("POST", `{"reason":"under review","all_versions":true}`, http.StatusOK)
			return nil
		}
		if answer := decide("DELETE", `{"all_versions":true}`, http.StatusConflict); !strings.Contains(answer, `"QUARANTINE_CHANGED"`) || !strings.Contains(answer, "under review") {
			t.Errorf("clear of %s while another operator decides: %s", kind.path, answer)
		}
		for _, version := range kind.older {
			decide("POST", `{"version":"`+version+`"}`, http.StatusOK)
		}
		reject() // The operator who ends the quarantine has seen this too.
		refused("under review")
		freed(`{"all_versions":true}`)
		for _, version := range kind.older {
			if w, _ := call("bob", teamRequest{"", kind.call.method, kind.call.path + "?version=" + version, kind.call.body}); w.Code != http.StatusOK {
				t.Errorf("version %s of %s after the quarantine: %d %s", version, kind.path, w.Code, w.Body)
			}
		}
		// A replica of 2.2.0 looks that up in the record of the version.
		var version trust.Summary
		if err := json.Unmarshal(env.do("GET", kind.path+"/trust", "").Body.Bytes(), &version); err != nil {
			t.Fatal(err)
		}
		own, err := env.store.Get(t.Context(), "tenant-a", trust.KindTrustQuarantine, trust.RecordKey(kind.plane, path.Base(kind.path), version.Digest))
		if err != nil || !strings.Contains(string(own.Spec), `"cleared_negative_principals":3`) {
			t.Errorf("record of the version %q of %s: %s %v", version.Digest, kind.path, own.Spec, err)
		}

		reject()
		refused("negative feedback principals")
		freed("")
	}

	// A connection has no versions. A quarantine by an operator holds when its settings change.
	env.asUser("ops", []models.IAMRole{models.RoleDeployer}, nil)
	path := "/api/v1/a2a/connections/helper/quarantine"
	if w := env.do("POST", path, `{"version":"v1"}`); w.Code != http.StatusBadRequest {
		t.Error(w.Code, w.Body)
	}
	if w := env.do("POST", path, ""); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	saved, err := env.store.Get(t.Context(), "tenant-a", "agent-connection", "helper")
	if err == nil {
		saved.Spec = bytes.Replace(saved.Spec, []byte("reasoningEngines/re1"), []byte("reasoningEngines/re2"), 1)
		_, err = env.store.Put(t.Context(), saved, saved.Revision)
	}
	if err != nil {
		t.Fatal(err)
	}
	if w, _ := call("bob", teamRequests[0]); w.Code != http.StatusForbidden {
		t.Errorf("connection with other settings: %d %s", w.Code, w.Body)
	}
}

// A connection and a shared agent can have the same ID. They share the quarantine of all
// versions. Neither ends one that is for the other alone.
func TestConnectionAndSharedAgentWithOneID(t *testing.T) {
	env := newTrustTeam(t, agentAnswers)
	seedNativeAgentConnection(t, env, "outer")
	const connection, shared = "/api/v1/a2a/connections/outer", "/api/v1/a2a/shared/outer"
	call := func(who, path string) *httptest.ResponseRecorder {
		env.asUser(who, nil, []string{"eng"}, "a2a:agent:helper:*", "a2a:agent:outer:*")
		return env.do("POST", path+"/invoke", teamRequests[1].body)
	}
	for _, who := range []string{"bob", "carol", "dave"} {
		used := call(who, connection).Header().Get(AccessPointRequestIDHeader)
		if w := env.do("POST", "/ap/team-ap/usage/records/"+used+"/feedback", `{"score":-1}`); w.Code >= 300 {
			t.Fatal(w.Code, w.Body)
		}
	}
	if w := call("bob", connection); w.Code != http.StatusForbidden {
		t.Fatalf("after three negative judgements the connection answers %d %s", w.Code, w.Body)
	}
	const open, closed = http.StatusOK, http.StatusForbidden
	for _, step := range []struct {
		method, path, body string
		connection, shared int // the answers afterwards
	}{
		{"DELETE", shared, `{"all_versions":true}`, closed, open},
		{"POST", shared, "", closed, closed},
		{"DELETE", connection, "", open, closed},
		{"DELETE", shared, "", open, open},
		{"POST", connection, "", closed, closed},
		{"DELETE", connection, "", open, open},
	} {
		env.asUser("ops", []models.IAMRole{models.RoleDeployer}, nil)
		if w := env.do(step.method, step.path+"/quarantine", step.body); w.Code != http.StatusOK {
			t.Fatal(step, w.Code, w.Body)
		}
		if w := call("bob", connection); w.Code != step.connection {
			t.Errorf("%s %s %s: the connection answers %d %s", step.method, step.path, step.body, w.Code, w.Body)
		}
		if w := call("bob", shared); w.Code != step.shared {
			t.Errorf("%s %s %s: the shared agent answers %d %s", step.method, step.path, step.body, w.Code, w.Body)
		}
	}
}

// The classes in the records of agents and skills: failures of the agent or the skill, and
// those that say nothing about it, however many callers have them.
func TestOnlyFailuresOfAnAgentCountAgainstIt(t *testing.T) {
	failures := strings.Fields(`upstream_error timeout model_invocation_failed delegate_invocation_failed child_invocation_failed`)
	neutral := strings.Fields(`
		access_denied access_policy_denied access_policy_unavailable approval_invalid approval_required approval_unavailable
		client_disconnected client_error conflict delegated_oauth_required delegated_oauth_unavailable execution_admission_denied
		forbidden identity_error invalid_request invocation_failed model_not_found not_found rate_limited scope_denied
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

// A record names the agent's failure as one, and what AIPlex or a caller did wrong as
// something else, for a saved agent and for the shared agent that calls it.
func TestRecordsTellWhoFailed(t *testing.T) {
	const query = `{"operation":"query","payload":{"class_method":"query","input":{}}}`
	answer := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
	}
	for _, test := range []struct {
		name          string
		agent         http.HandlerFunc
		body          string
		arrange       func()
		helper, outer string
	}{
		{name: "server error", agent: answer(500), helper: "upstream_error", outer: "delegate_invocation_failed"},
		{name: "unavailable", agent: answer(503), helper: "upstream_error", outer: "delegate_invocation_failed"},
		{name: "connection lost", agent: dropConnection, helper: "upstream_error", outer: "delegate_invocation_failed"},
		{name: "answer cut", agent: cutAnswer, helper: "stream_aborted", outer: "delegate_invocation_failed"},
		{name: "refuses the input", agent: answer(400), helper: "invalid_request", outer: "invalid_request"},
		{name: "knows no such session", agent: answer(404), helper: "not_found", outer: "not_found"},
		{name: "refuses the credential of the connection", agent: answer(403), helper: "upstream_auth", outer: "upstream_auth"},
		{name: "operation that the agent does not have", agent: agentAnswers, body: `{"operation":"none","payload":{}}`, helper: "invocation_failed", outer: "invocation_failed"},
		{name: "no credential", agent: agentAnswers, arrange: func() { t.Setenv("TEST_AGENT_BEARER", "") }, helper: "invocation_failed", outer: "invocation_failed"},
	} {
		env := newTrustTeam(t, test.agent)
		if test.arrange != nil {
			test.arrange()
		}
		for name, want := range map[string]string{"helper": test.helper, "outer": test.outer} {
			w := env.do("POST", "/ap/team-ap/agents/"+name+"/invoke", cmp.Or(test.body, query))
			page, err := env.ledger.List(t.Context(), "tenant-a", usageledger.Query{Filter: usageledger.Filter{ResourceID: name}, Limit: 1})
			if err != nil || len(page.Records) == 0 || page.Records[0].ErrorClass != want {
				t.Errorf("%s: %s is not recorded as %q: %d %s\n%+v %v", test.name, name, want, w.Code, w.Body, page.Records, err)
			}
		}
	}
}

// countedBy220 tells whether a replica of version 2.2.0 counts a refusal against the agent
// whose version the record names. It locks that version after five callers. The classes are
// those of isCallerEligibilityDenial in its pkg/trust.
func countedBy220(r usageledger.Record) bool {
	known := []string{"unauthenticated", "unauthorized", "forbidden", "permission_denied", "action_denied", "caller_not_allowed", "share_access_denied",
		"trust_policy_denied", "caller_eligibility_denied", "rate_limited", "quota_exceeded", "budget_exceeded", "capacity_shed", "tool_policy_denied"}
	return r.Status == usageledger.StatusDenied && r.ResourceDigest != "" && r.HTTPStatus == http.StatusForbidden &&
		!strings.HasPrefix(r.ErrorClass, "quota_") && !slices.Contains(known, r.ErrorClass)
}

// An access policy refuses a caller the model of a shared agent. A replica of version 2.2.0
// does not count that against the agent. The record of the nested call says who refused.
func TestNestedRefusalDoesNotCountOn220(t *testing.T) {
	env := sharedAgent(t, sharedAgentKinds[1].spec, agentAnswers)
	policy, _ := json.Marshal(accesspolicy.Policy{
		ID: "no-model", Scope: accesspolicy.Scope{Kind: accesspolicy.ScopeTenant}, Planes: []string{accesspolicy.PlaneModel},
		Mode: accesspolicy.ModeEnforce, DefaultEffect: accesspolicy.EffectDeny,
	})
	if _, err := env.store.Put(t.Context(), resources.Record{TenantID: "tenant-a", Kind: AccessPolicyKind, ID: "no-model", Spec: policy}, 0); err != nil {
		t.Fatal(err)
	}
	if w := env.do("POST", "/ap/team-ap/agents/outer/invoke", sharedAgentKinds[1].input); w.Code != http.StatusForbidden {
		t.Fatal(w.Code, w.Body)
	}
	page, err := env.ledger.List(t.Context(), "tenant-a", usageledger.Query{})
	if err != nil || len(page.Records) != 2 {
		t.Fatal(page.Records, err)
	}
	for _, r := range page.Records {
		if r.Status != usageledger.StatusDenied || countedBy220(r) || r.Plane == usageledger.PlaneLLM && r.ErrorClass != "access_policy_denied" {
			t.Errorf("record %+v", r)
		}
	}
}
