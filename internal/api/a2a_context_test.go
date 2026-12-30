package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func contextAction(principal, actor, operation string, dispatch bool) cloudagents.Action {
	return cloudagents.Action{
		Context:      contracts.RequestContext{TenantID: "tenant-a", PrincipalID: principal, ActorID: actor},
		ConnectionID: "conn", Operation: operation, Dispatch: dispatch,
	}
}

func wantStatus(t *testing.T, err error, status int, code string) {
	t.Helper()
	var failure *execution.StatusError
	if !errors.As(err, &failure) || failure.Status != status || failure.Code != code {
		t.Errorf("want %d %s, got %v", status, code, err)
	}
}

// A context belongs to the caller who first sent it to the agent. A call that does not go
// to the agent takes none.
func TestContextBelongsToItsFirstCaller(t *testing.T) {
	fx := newA2ATestFixture(t, nil)
	h := fx.connected
	check := func(principal, actor, operation string, dispatch bool, id string) error {
		return h.checkAgentContext(t.Context(), contextAction(principal, actor, operation, dispatch), id, "https://agent.example")
	}
	send, stream := cloudagents.A2AOperationSend, cloudagents.A2AOperationSendSubscribe
	if err := check("alice", "", send, true, ""); err != nil {
		t.Fatalf("no context: %v", err)
	}
	if err := check("alice", "", send, true, "ctx-1"); err != nil {
		t.Fatalf("alice starts a context: %v", err)
	}
	for _, dispatch := range []bool{false, true} {
		wantStatus(t, check("bob", "", send, dispatch, "ctx-1"), http.StatusForbidden, "CONTEXT_FORBIDDEN")
		wantStatus(t, check("bob", "", stream, dispatch, "ctx-1"), http.StatusForbidden, "CONTEXT_FORBIDDEN")
	}
	wantStatus(t, check("alice", "assistant", send, true, "ctx-1"), http.StatusForbidden, "CONTEXT_FORBIDDEN")
	if err := check("alice", "", send, true, "ctx-1"); err != nil {
		t.Errorf("alice continues her context: %v", err)
	}
	if err := check("bob", "", send, false, "ctx-2"); err != nil {
		t.Errorf("an unknown context before dispatch: %v", err)
	}
	wantStatus(t, check("bob", "", cloudagents.A2AOperationGet, true, "ctx-2"), http.StatusNotFound, "CONTEXT_NOT_FOUND")
	if err := check("alice", "", send, true, "ctx-2"); err != nil {
		t.Errorf("a call before dispatch took the context: %v", err)
	}
	wantStatus(t, check("bob", "", send, true, "ctx-2"), http.StatusForbidden, "CONTEXT_FORBIDDEN")
	// The ID of a task is not the ID of a context.
	task := contextAction("bob", "", send, true)
	task.TaskID = "ctx-1"
	if err := h.checkAgentTask(t.Context(), task, "https://agent.example"); err != nil {
		t.Errorf("a task with the ID of a context: %v", err)
	}
}

// failingContexts fails one operation, "Get" or "Put", for the owners of contexts.
type failingContexts struct {
	resources.Store
	operation string
}

func (s failingContexts) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if kind == a2aprotocol.KindContextOwner && s.operation == "Get" {
		return resources.Record{}, errors.New("private database details")
	}
	return s.Store.Get(ctx, tenant, kind, id)
}

func (s failingContexts) Put(ctx context.Context, rec resources.Record, revision uint64) (resources.Record, error) {
	if rec.Kind == a2aprotocol.KindContextOwner && s.operation == "Put" {
		return resources.Record{}, errors.New("private database details")
	}
	return s.Store.Put(ctx, rec, revision)
}

func TestContextOwnerThatCannotBeStored(t *testing.T) {
	for _, operation := range []string{"Get", "Put"} {
		fx := newA2ATestFixture(t, nil)
		fx.connected.Store = failingContexts{fx.connected.Store, operation}
		err := fx.connected.checkAgentContext(t.Context(), contextAction("alice", "", cloudagents.A2AOperationSend, true), "ctx-1", "")
		wantStatus(t, err, http.StatusServiceUnavailable, "CONTEXT_STORE_UNAVAILABLE")
		if err != nil && strings.Contains(err.Error(), "private") {
			t.Errorf("%s fails: the store's error reaches the caller: %v", operation, err)
		}
	}
}

// Like a task refusal, a context refusal is one alert, and its record names no resource
// digest, so that a replica of version 2.2.0 does not count it against the agent.
func TestContextBelongsRefusalIsNotCountedAgainstTheAgent(t *testing.T) {
	fx := newA2ATestFixture(t, nil)
	send := cloudagents.A2AOperationSend
	if err := fx.connected.checkAgentContext(t.Context(), contextAction("alice", "", send, true), "ctx-1", ""); err != nil {
		t.Fatal(err)
	}
	err := fx.connected.checkAgentContext(t.Context(), contextAction("bob", "", send, false), "ctx-1", "")
	alerted := len(fx.alerts.Events())
	w, r, usage := fx.connected.beginUsage(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), fx.tenantID, usageledger.PlaneA2A, "conn")
	usage.set(func(rec *usageledger.Record) { rec.ResourceDigest = "digest" })
	fx.gateway.writeAgentPolicyOrExecutionError(w, r, fx.tenantID, "a2a-connection", "conn", err, usage)
	usage.finish()
	if got := len(fx.alerts.Events()); got != alerted || alerted != 1 {
		t.Errorf("1 refusal has %d alerts, then %d", alerted, got)
	}
	records := fx.records()
	if len(records) != 1 || records[0].ErrorClass != "context_forbidden" || records[0].ResourceDigest != "" {
		t.Errorf("records: %+v", records)
	}
}
