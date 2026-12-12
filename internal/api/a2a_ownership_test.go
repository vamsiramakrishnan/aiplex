package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/a2aprotocol"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/cloudagents"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type failingA2ABind struct {
	a2aprotocol.TaskOwnershipStore
	owners []a2aprotocol.TaskOwner
	err    error
}

func (s *failingA2ABind) Bind(_ context.Context, owner a2aprotocol.TaskOwner) error {
	s.owners = append(s.owners, owner)
	return s.err
}

func TestA2AGatewayOwnershipBeforeDispatch(t *testing.T) {
	for _, target := range []string{"direct", "shared"} {
		t.Run(target, func(t *testing.T) {
			fx := newA2ATestFixture(t, nil)
			uid := fx.asUser("alice", "", nil, nil, "a2a:agent:conn:*")
			fx.putAgentConn("conn", cloudagents.ProviderA2A, fx.upstream.URL, &AgentConnectionACL{
				Owner: sharing.Owner{PrincipalID: uid}, Visibility: sharing.VisibilityTenant,
			})
			caller := sharing.Caller{TenantID: fx.tenantID, PrincipalID: uid, CallerKind: CallerUser}
			if _, _, err := fx.connected.agentPlexService().Create(t.Context(), caller, agentplex.CreateInput{
				ID: "shared", Visibility: sharing.VisibilityTenant, Version: "v1",
				Spec: agentplex.AgentSpec{Name: "Shared", Instructions: "Answer", Model: "mock-gpt"},
			}); err != nil {
				t.Fatal(err)
			}
			fx.putAP(AccessPoint{
				ID: "test-ap", CallerKinds: []string{CallerUser}, Subjects: AccessPointSubjects{Principals: []string{uid}},
				Agents: []AccessPointAgent{{Name: "direct", ConnectionRef: "conn"}},
			})
			tasks := &failingA2ABind{TaskOwnershipStore: fx.tasks}
			fx.gateway.deps.Tasks = tasks
			fx.gateway.deps.ExecuteSharedAgent = func(http.ResponseWriter, *http.Request, string, sharing.Caller, string, []byte, *AccessPoint, *accessPointCall) {
				t.Error("shared agent executed without a task owner")
			}
			fx.gateway.deps.Token = func(context.Context, string, string) (string, error) {
				t.Error("credential requested without a task owner")
				return "", errors.New("unexpected token request")
			}
			path := "/ap/test-ap/a2a/" + target
			resource := "conn"
			if target == "shared" {
				resource = "shared"
			}
			for i, tc := range []struct {
				method, code string
				err          error
			}{
				{a2aprotocol.MethodTasksSend, "TASK_STORE_UNAVAILABLE", errors.New("private database details")},
				{a2aprotocol.MethodTasksSendSubscribe, "TASK_STORE_FULL", a2aprotocol.ErrTaskStoreFull},
			} {
				base := `{"jsonrpc":"2.0","id":"req-1","method":"` + tc.method + `","params":`
				rec := fx.do(http.MethodPost, path, base+`{}}`)
				if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_A2A_REQUEST") || len(tasks.owners) != i {
					t.Fatalf("missing task ID accepted: %d %s, owners=%v", rec.Code, rec.Body, tasks.owners)
				}
				tasks.err = tc.err
				rec = fx.do(http.MethodPost, path, base+`{"id":"task-1"}}`)
				if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), tc.code) || strings.Contains(rec.Body.String(), "private") {
					t.Fatalf("bind error: %d %s", rec.Code, rec.Body)
				}
				if len(tasks.owners) != i+1 || fx.calls.Load() != 0 {
					t.Fatalf("binds=%d upstream=%d", len(tasks.owners), fx.calls.Load())
				}
				owner := tasks.owners[i]
				if owner.TaskID != "task-1" || owner.PrincipalID != uid || owner.TenantID != fx.tenantID || owner.AccessPointID != "test-ap" || owner.ConnectionID != resource {
					t.Fatalf("wrong ownership coordinates: %+v", owner)
				}
			}
			fx.connected.Ledger.Flush()
			page, err := fx.ledger.List(t.Context(), fx.tenantID, usageledger.Query{})
			if err != nil || len(page.Records) != 2 {
				t.Fatalf("want one usage record per failed bind, got %d: %v", len(page.Records), err)
			}
			want := map[string]bool{"task_store_unavailable": true, "task_store_full": true}
			for _, r := range page.Records {
				if !want[r.ErrorClass] || r.HTTPStatus != 503 || !r.NotSent || r.QuotaAttemptID != "" || r.Cost.Basis != usageledger.BasisUnknown ||
					r.PrincipalID != uid || r.ResourceID != resource || r.Plane != usageledger.PlaneA2A || r.Requests != 1 {
					t.Fatalf("unexpected usage: %+v", r)
				}
				delete(want, r.ErrorClass)
			}
		})
	}
}
