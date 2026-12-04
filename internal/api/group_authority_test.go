package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/sharing"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

func TestSharingToolRulesAndUsageUseSameVerifiedGroups(t *testing.T) {
	rules, err := toolpolicy.CompileCached([]toolpolicy.Rule{{ID: "admins", Effect: toolpolicy.Allow, When: "caller.groups_known && 'admins' in caller.groups"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*models.WIFIdentity)
		known  bool
	}{
		{name: "valid", known: true},
		{name: "modified public groups", change: func(id *models.WIFIdentity) { id.VerifiedEvidence.Groups = []string{"employees"} }},
		{name: "expired directory view", change: func(id *models.WIFIdentity) {
			id.VerifiedEvidence.GroupsObservedAt = time.Now().Add(-time.Hour)
			id.VerifiedEvidence.GroupsExpiresAt = time.Now().Add(-time.Minute)
		}},
		{name: "unavailable groups", change: func(id *models.WIFIdentity) { id.VerifiedEvidence.GroupsPresent = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := apUser("alice", "admins")
			id.VerifiedEvidence = &models.IdentityEvidence{Issuer: id.Provider, PoolID: id.PoolID, Subject: id.Subject, ExpiresAt: time.Now().Add(time.Hour), GroupsPresent: true, GroupsValid: true, Groups: []string{"admins"}}
			if tc.change != nil {
				tc.change(id)
			}
			ctx := context.WithValue(context.Background(), keyWIFIdentity, id)
			ctx = context.WithValue(ctx, keyWIFAccess, &models.ResolvedAccess{Identity: *id})
			r := httptest.NewRequest(http.MethodPost, "/api/v1/mcp/connections/tool/invoke", nil).WithContext(ctx)
			h := &ConnectedHandler{Store: resources.NewMemoryStore(), Ledger: usageledger.NewRecorder(usageledger.NewMemoryStore())}
			caller, err := h.sharingCaller(r, "tenant")
			if err != nil {
				t.Fatal(err)
			}
			qualified := auth.MembershipSource(id.Provider, id.PoolID) + ":admins"
			if caller.GroupsKnown != tc.known || sharing.CallerMatchesGroup(caller, qualified) != tc.known {
				t.Errorf("sharing authorization trusted rejected groups: %+v", caller)
			}
			policyCaller, err := h.toolPolicyCaller(ctx, "tenant")
			if err != nil {
				t.Fatal(err)
			}
			decision := rules.Evaluate(ctx, toolpolicy.Facts{Caller: policyCaller, ToolName: "search", ToolConnection: "tool", HasArgs: true, Args: map[string]any{}, Time: time.Now()})
			if policyCaller.GroupsKnown != tc.known || decision.Allowed != tc.known {
				t.Errorf("tool policy trusted rejected groups: caller=%+v decision=%+v", policyCaller, decision)
			}
			_, _, capture := h.beginUsage(httptest.NewRecorder(), r, "tenant", "mcplex", "tool")
			defer capture.span.End()
			if tc.known {
				if len(capture.record.CallerGroups) != 1 || capture.record.CallerGroups[0] != qualified {
					t.Errorf("valid group attribution missing: %v", capture.record.CallerGroups)
				}
			} else if capture.record.CallerGroups != nil {
				t.Errorf("unknown group view became ledger attribution: %v", capture.record.CallerGroups)
			}
		})
	}
}
