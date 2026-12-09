package aiplex_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func TestClientPoliciesCRUDAndDryRun(t *testing.T) {
	ctx := context.Background()
	samplePolicy := accesspolicy.Policy{
		ID:     "deny-intern-opus",
		Scope:  accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes: []string{accesspolicy.PlaneModel},
		Mode:   accesspolicy.ModeEnforce,
		Rules: []accesspolicy.Rule{
			{
				ID:       "no-opus",
				Planes:   []string{accesspolicy.PlaneModel},
				Effect:   accesspolicy.EffectDeny,
				Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: "source-1111", ID: "interns"}}},
				Targets:  accesspolicy.TargetSpec{Models: []string{"claude-opus-*"}},
			},
		},
	}

	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+"|if="+r.Header.Get("If-Match"))
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/policies/":
			spec, _ := json.Marshal(samplePolicy)
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": samplePolicy.ID, "revision": 2, "spec": json.RawMessage(spec)}})
		case "GET /api/v1/policies/deny-intern-opus":
			spec, _ := json.Marshal(samplePolicy)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": samplePolicy.ID, "revision": 2, "spec": json.RawMessage(spec)})
		case "PUT /api/v1/policies/deny-intern-opus":
			spec, _ := json.Marshal(samplePolicy)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": samplePolicy.ID, "revision": 3, "spec": json.RawMessage(spec)})
		case "DELETE /api/v1/policies/deny-intern-opus":
			w.WriteHeader(http.StatusNoContent)
		case "POST /api/v1/policies/explain":
			_ = json.NewEncoder(w).Encode(accesspolicy.StackDecision{
				Allowed:  false,
				Decision: accesspolicy.DecisionDeny,
				PolicyID: samplePolicy.ID,
				RuleID:   "no-opus",
			})
		case "POST /api/v1/policies/project":
			_ = json.NewEncoder(w).Encode(accesspolicy.GroupProjection{
				Group:   accesspolicy.GroupRef{Source: "source-1111", ID: "interns"},
				Allowed: []accesspolicy.ProjectedModel{{Model: accesspolicy.ModelFacts{ID: "claude-sonnet-4-5", Alias: "claude-sonnet-4-5"}, Allowed: true}},
			})
		case "POST /api/v1/policies/deny-intern-opus/test":
			_ = json.NewEncoder(w).Encode(accesspolicy.Decision{
				Allowed:  false,
				Decision: accesspolicy.DecisionDeny,
				PolicyID: samplePolicy.ID,
				RuleID:   "no-opus",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := aiplex.NewClient(srv.URL)
	c.SetToken("test-token")

	list, err := c.ListPolicies(ctx)
	if err != nil || len(list) != 1 || list[0].ID != samplePolicy.ID || list[0].Revision != 2 {
		t.Fatalf("ListPolicies = (%+v, %v)", list, err)
	}
	got, err := c.GetPolicy(ctx, samplePolicy.ID)
	if err != nil || got.Revision != 2 || got.Policy.Rules[0].ID != "no-opus" {
		t.Fatalf("GetPolicy = (%+v, %v)", got, err)
	}
	saved, err := c.PutPolicy(ctx, samplePolicy, 2)
	if err != nil || saved.Revision != 3 {
		t.Fatalf("PutPolicy = (%+v, %v)", saved, err)
	}
	if err := c.DeletePolicy(ctx, samplePolicy.ID, 3); err != nil {
		t.Fatalf("DeletePolicy: %v", err)
	}
	exp, err := c.ExplainPolicy(ctx, aiplex.AccessPolicyExplainRequest{
		Input: accesspolicy.EvalInput{Plane: accesspolicy.PlaneModel},
	})
	if err != nil || exp.Allowed || exp.RuleID != "no-opus" {
		t.Fatalf("ExplainPolicy = (%+v, %v)", exp, err)
	}
	proj, err := c.ProjectPolicies(ctx, aiplex.AccessPolicyProjectRequest{
		AccessPointID: "eng-ap",
		Group:         accesspolicy.GroupRef{Source: "source-1111", ID: "interns"},
	})
	if err != nil || len(proj.Allowed) != 1 || proj.Allowed[0].Model.Alias != "claude-sonnet-4-5" {
		t.Fatalf("ProjectPolicies = (%+v, %v)", proj, err)
	}
	tested, err := c.TestPolicy(ctx, samplePolicy.ID, aiplex.AccessPolicyTestRequest{
		Input: accesspolicy.EvalInput{Plane: accesspolicy.PlaneModel},
	})
	if err != nil || tested.Allowed || tested.RuleID != "no-opus" {
		t.Fatalf("TestPolicy = (%+v, %v)", tested, err)
	}

	if calls[2] != "PUT /api/v1/policies/deny-intern-opus|if=2" || calls[3] != "DELETE /api/v1/policies/deny-intern-opus|if=3" {
		t.Fatalf("unexpected If-Match headers: %v", calls)
	}

	// Client-side validation rejects invalid inputs before sending HTTP calls.
	beforeCalls := len(calls)
	for _, err := range []error{
		func() error { _, e := c.PutPolicy(ctx, accesspolicy.Policy{ID: ""}, 0); return e }(),
		func() error {
			_, e := c.PutPolicy(ctx, accesspolicy.Policy{ID: "bad", Scope: accesspolicy.Scope{Kind: "bogus"}}, 0)
			return e
		}(),
		c.DeletePolicy(ctx, samplePolicy.ID, 0),
		func() error {
			_, e := c.ExplainPolicy(ctx, aiplex.AccessPolicyExplainRequest{Input: accesspolicy.EvalInput{Plane: "invalid"}})
			return e
		}(),
		func() error {
			_, e := c.ProjectPolicies(ctx, aiplex.AccessPolicyProjectRequest{AccessPointID: "", Group: accesspolicy.GroupRef{ID: "eng"}})
			return e
		}(),
		func() error {
			_, e := c.TestPolicy(ctx, "ok", aiplex.AccessPolicyTestRequest{Input: accesspolicy.EvalInput{Plane: "bad"}})
			return e
		}(),
	} {
		var inputErr *aiplex.InputError
		if !errors.As(err, &inputErr) || strings.TrimSpace(inputErr.Error()) == "" {
			t.Fatalf("expected *aiplex.InputError, got %T %v", err, err)
		}
	}
	if len(calls) != beforeCalls {
		t.Fatalf("invalid SDK inputs should fail before HTTP transport")
	}
}
