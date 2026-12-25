package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// While the owner of a task cannot be read, the gateway requests no credential and runs no
// shared agent.
func TestA2AGatewayOwnershipBeforeDispatch(t *testing.T) {
	for target, resource := range map[string]string{"helper": "conn", "relay": "relay"} {
		t.Run(target, func(t *testing.T) {
			fx := newWaysToAgentFixture(t)
			uid := fx.asUser("alice", "", nil, nil, "a2a:agent:conn:*")
			fx.connected.Store = failingStore{fx.connected.Store, "Get"}
			fx.gateway.deps.ExecuteSharedAgent = func(http.ResponseWriter, *http.Request, string, sharing.Caller, string, []byte, *AccessPoint, *accessPointCall) {
				t.Error("shared agent executed without a task owner")
			}
			fx.gateway.deps.Token = func(context.Context, string, string) (string, error) {
				t.Error("credential requested without a task owner")
				return "", errors.New("unexpected token request")
			}
			for _, method := range []string{a2aprotocol.MethodTasksSend, a2aprotocol.MethodTasksSendSubscribe} {
				base := `{"jsonrpc":"2.0","id":"req-1","method":"` + method + `","params":`
				rec := fx.do(http.MethodPost, "/ap/ap/a2a/"+target, base+`{}}`)
				if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_A2A_REQUEST") {
					t.Fatalf("missing task ID accepted: %d %s", rec.Code, rec.Body)
				}
				rec = fx.do(http.MethodPost, "/ap/ap/a2a/"+target, base+`{"id":"task-1"}}`)
				if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "TASK_STORE_UNAVAILABLE") || strings.Contains(rec.Body.String(), "private") {
					t.Fatalf("task without a readable owner: %d %s", rec.Code, rec.Body)
				}
			}
			records := fx.records()
			if len(records) != 2 || fx.calls.Load() != 0 {
				t.Fatalf("2 refused calls have %d usage records and reached the agent %d times", len(records), fx.calls.Load())
			}
			for _, r := range records {
				if r.ErrorClass != "task_store_unavailable" || r.HTTPStatus != 503 || !r.NotSent || r.QuotaAttemptID != "" || r.Cost.Basis != usageledger.BasisUnknown ||
					r.PrincipalID != uid || r.ResourceID != resource || r.Plane != usageledger.PlaneA2A || r.Requests != 1 {
					t.Fatalf("unexpected usage: %+v", r)
				}
			}
		})
	}
}

// waysToAgent are the requests that carry one A2A call to one agent. The access point "ap"
// names the connection "conn" "helper", the shared agent "relay" delegates to it, and
// "twin" is a second connection to the same address.
var waysToAgent = map[string]func(operation, payload string) (path, body string){
	"connection": func(operation, payload string) (string, string) {
		return "/api/v1/a2a/connections/conn/invoke", nativeInvocation(operation, payload)
	},
	"second connection": func(operation, payload string) (string, string) {
		return "/api/v1/a2a/connections/twin/invoke", nativeInvocation(operation, payload)
	},
	"access point": func(operation, payload string) (string, string) {
		return "/ap/ap/agents/helper/invoke", nativeInvocation(operation, payload)
	},
	"A2A route": func(_, payload string) (string, string) { return "/ap/ap/a2a/helper", payload },
	"shared agent": func(operation, payload string) (string, string) {
		return "/api/v1/a2a/shared/relay/invoke", nativeInvocation(operation, payload)
	},
}

func nativeInvocation(operation, payload string) string {
	return `{"operation":"` + operation + `","payload":` + payload + `}`
}

func newWaysToAgentFixture(t *testing.T) *a2aTestFixture {
	t.Helper()
	fx := newA2ATestFixture(t, nil)
	fx.connected.AccessPoint.Agents = nil // no registry limits what an agent does for a user
	owner := sharing.Caller{TenantID: fx.tenantID, PrincipalID: fx.asUser("owner", "", nil, nil), CallerKind: CallerUser}
	for id, endpoint := range map[string]string{"conn": fx.upstream.URL, "twin": fx.upstream.URL + "/"} {
		fx.putAgentConn(id, cloudagents.ProviderA2A, endpoint, &AgentConnectionACL{
			Owner: sharing.Owner{PrincipalID: owner.PrincipalID}, Visibility: sharing.VisibilityTenant,
		})
	}
	if _, _, err := fx.connected.agentPlexService().Create(t.Context(), owner, agentplex.CreateInput{
		ID: "relay", Visibility: sharing.VisibilityTenant, Version: "v1",
		Spec: agentplex.AgentSpec{Name: "Relay", DelegateConnectionID: "conn"},
	}); err != nil {
		t.Fatal(err)
	}
	fx.putAP(AccessPoint{ID: "ap", CallerKinds: []string{CallerUser, CallerAgent}, Agents: []AccessPointAgent{{Name: "helper", ConnectionRef: "conn"}}})
	return fx
}

// callAs sends one call for a task on one of the ways. The caller, a user or
// "user/agent that acts for the user", has the grants for the connections.
func (fx *a2aTestFixture) callAs(caller, way, operation, task string) *httptest.ResponseRecorder {
	fx.t.Helper()
	user, actor, _ := strings.Cut(caller, "/")
	fx.asUser(user, actor, nil, nil, "a2a:agent:conn:*", "a2a:agent:twin:*")
	method, _ := cloudagents.A2AExpectedRPCMethod(operation)
	path, body := waysToAgent[way](operation, `{"jsonrpc":"2.0","id":"req-1","method":"`+method+`","params":{"id":"`+task+`"}}`)
	return fx.do(http.MethodPost, path, body)
}

// A task belongs to the caller who started it, on whichever way the task was started
// and on whichever way somebody else asks for it. The agent sees none of those calls, and
// each refusal is one alert.
func TestTaskBelongsToItsFirstCallerOnEveryWay(t *testing.T) {
	fx := newWaysToAgentFixture(t)
	fx.upstreamFn = func(w http.ResponseWriter, r *http.Request) { // an agent that is written in Go
		var call struct{ Params struct{ ID string } }
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			t.Error(err)
		}
		JSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": "req-1", "result": map[string]any{"id": call.Params.ID}})
	}
	if rec := fx.callAs("bob", "connection", "send", "bobs"); rec.Code != http.StatusOK {
		t.Fatalf("bob starts a task: %d %s", rec.Code, rec.Body)
	}
	for first := range waysToAgent {
		for second := range waysToAgent {
			task := strings.ReplaceAll(first+"."+second, " ", "-")
			if rec := fx.callAs("alice", first, "send", task); rec.Code != http.StatusOK {
				t.Fatalf("%s: alice starts a task: %d %s", first, rec.Code, rec.Body)
			}
			before, alerted := fx.calls.Load(), len(fx.alerts.Events())
			for _, other := range []string{"bob", "alice/assistant"} {
				for _, operation := range []string{"send", "send-subscribe", "get", "cancel"} {
					if rec := fx.callAs(other, second, operation, task); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"TASK_FORBIDDEN"`) {
						t.Errorf("%s, then %s: %s gets %d %s for %s of alice's task", first, second, other, rec.Code, rec.Body, operation)
					}
				}
			}
			alerts := fx.alerts.Events()[alerted:]
			for _, alert := range alerts {
				if alert.ResourceKind != "a2a-task" || alert.Reason != "task_forbidden" {
					t.Errorf("%s: alert %+v", second, alert)
				}
			}
			if len(alerts) != 8 {
				t.Errorf("%s: 8 refused calls have %d alerts", second, len(alerts))
			}
			if rec := fx.callAs("bob", second, "get", `bobs","ID":"`+task); rec.Code != http.StatusBadRequest {
				t.Errorf("%s: bob asks for his task and, as \"ID\", for alice's: %d %s", second, rec.Code, rec.Body)
			}
			if rec := fx.callAs("bob", second, "get", "unknown"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"TASK_NOT_FOUND"`) {
				t.Errorf("%s: a task that nobody started: %d %s", second, rec.Code, rec.Body)
			}
			if got := fx.calls.Load(); got != before {
				t.Errorf("%s, then %s: the agent got %d calls of others", first, second, got-before)
			}
			if rec := fx.callAs("alice", second, "get", task); rec.Code != http.StatusOK {
				t.Errorf("%s, then %s: alice reads the task: %d %s", first, second, rec.Code, rec.Body)
			}
		}
	}
	if record := slices.IndexFunc(fx.records(), countedBy220); record >= 0 {
		t.Errorf("a replica of version 2.2.0 counts the refusal against the agent: %+v", fx.records()[record])
	}
}

// Only a call that goes to the agent takes a task ID. AIPlex has no credential for the
// first call here.
func TestRefusedCallTakesNoTask(t *testing.T) {
	fx := newWaysToAgentFixture(t)
	secret := os.Getenv("TEST_A2A_SECRET")
	for way := range waysToAgent {
		task := strings.ReplaceAll(way, " ", "-")
		t.Setenv("TEST_A2A_SECRET", "")
		if rec := fx.callAs("alice", way, "send", task); rec.Code == http.StatusOK {
			t.Fatalf("%s: a call without a credential: %d %s", way, rec.Code, rec.Body)
		}
		t.Setenv("TEST_A2A_SECRET", secret)
		if rec := fx.callAs("bob", way, "send", task); rec.Code != http.StatusOK {
			t.Errorf("%s: bob starts a task that alice could not start: %d %s", way, rec.Code, rec.Body)
		}
	}
}

// On the A2A route a shared agent has tasks of its own. A run that fails takes none. Bob
// starts the task while alice's second run is under way and has the first answer, so the
// task is his, and alice is told not to repeat her run.
func TestSharedAgentTaskGoesToTheFirstAnswer(t *testing.T) {
	fx := newWaysToAgentFixture(t)
	send := func(caller string) *httptest.ResponseRecorder {
		fx.asUser(caller, "", nil, nil, "a2a:agent:conn:*")
		return fx.do(http.MethodPost, "/ap/ap/a2a/relay", `{"jsonrpc":"2.0","id":"req-1","method":"tasks/send","params":{"id":"task-1"}}`)
	}
	run := 0
	fx.gateway.deps.ExecuteSharedAgent = func(w http.ResponseWriter, r *http.Request, _ string, _ sharing.Caller, _ string, _ []byte, _ *AccessPoint, _ *accessPointCall) {
		switch run++; run {
		case 1:
			Error(w, r, http.StatusBadGateway, "AGENT_INVOKE_FAILED", "no answer")
			return
		case 2:
			if rec := send("bob"); rec.Code != http.StatusOK {
				t.Errorf("bob starts the task: %d %s", rec.Code, rec.Body)
			}
		}
		JSON(w, http.StatusOK, map[string]any{})
	}
	if rec := send("alice"); rec.Code != http.StatusBadGateway {
		t.Fatalf("alice's first run: %d %s", rec.Code, rec.Body)
	}
	if rec := send("alice"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"TASK_FORBIDDEN"`) || rec.Header().Get("X-Should-Retry") != "false" {
		t.Errorf("alice's second run: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
}

// Without its owner a task is not sent to the agent, and nothing of the store's error
// reaches the caller.
func TestTaskOwnerThatCannotBeStored(t *testing.T) {
	for _, operation := range []string{"Get", "Put"} {
		fx := newWaysToAgentFixture(t)
		fx.connected.Store = failingStore{fx.connected.Store, operation}
		for way := range waysToAgent {
			rec := fx.callAs("alice", way, "send", "task-1")
			if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"TASK_STORE_UNAVAILABLE"`) || strings.Contains(rec.Body.String(), "private") {
				t.Errorf("%s fails, %s: %d %s", operation, way, rec.Code, rec.Body)
			}
		}
		if fx.calls.Load() != 0 || fx.lastToken != "" {
			t.Errorf("%s fails: the agent got %d calls", operation, fx.calls.Load())
		}
		for _, record := range fx.records() {
			if record.ResourceID != "relay" && (record.ErrorClass != "task_store_unavailable" || !record.NotSent) {
				t.Errorf("%s fails: record %+v", operation, record)
			}
		}
	}
}

// failingStore fails one operation, "Get" or "Put", for the owners of tasks.
type failingStore struct {
	resources.Store
	operation string
}

func (s failingStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if kind == a2aprotocol.KindTaskOwner && s.operation == "Get" {
		return resources.Record{}, errors.New("private database details")
	}
	return s.Store.Get(ctx, tenant, kind, id)
}

func (s failingStore) Put(ctx context.Context, rec resources.Record, revision uint64) (resources.Record, error) {
	if rec.Kind == a2aprotocol.KindTaskOwner && s.operation == "Put" {
		return resources.Record{}, errors.New("private database details")
	}
	return s.Store.Put(ctx, rec, revision)
}
