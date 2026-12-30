package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

// verifiedPlanFixture has one verification of "dev" stored through Verify.
func verifiedPlanFixture(t *testing.T, edit func(*usageledger.Record)) *verificationFixture {
	t.Helper()
	f := newVerificationFixture(t, clientTestBody)
	f.append(t, "req-1", edit)
	if w := f.verify(verificationBody("req-1", 1)); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	return f
}

func (f *verificationFixture) plan(t *testing.T, body string) clientplex.Plan {
	t.Helper()
	w := httptest.NewRecorder()
	f.handler.Plan(w, clientTestRequest(http.MethodPost, body, ""))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	var plan clientplex.Plan
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	return plan
}

func assertPlanUnverified(t *testing.T, plan clientplex.Plan) {
	t.Helper()
	if plan.SupportStatus != "configured-unverified" || plan.Coverage.ClientVerification != "not-observed" {
		t.Fatalf("support_status = %q, client_verification = %q", plan.SupportStatus, plan.Coverage.ClientVerification)
	}
}

func TestClientPlanVerifiedAfterVerification(t *testing.T) {
	plan := verifiedPlanFixture(t, nil).plan(t, "")
	if plan.SupportStatus != "verified" || plan.Coverage.ClientVerification != "observed" {
		t.Fatalf("support_status = %q, client_verification = %q", plan.SupportStatus, plan.Coverage.ClientVerification)
	}
	if plan.Verification == nil || plan.Verification.RequestID != "req-1" {
		t.Fatalf("verification = %+v", plan.Verification)
	}
}

func TestClientPlanUnverifiedAfterRegistrationPut(t *testing.T) {
	f := verifiedPlanFixture(t, nil)
	w := httptest.NewRecorder()
	f.handler.Put(w, clientTestRequest(http.MethodPut, clientTestBody, `"1"`))
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	assertPlanUnverified(t, f.plan(t, ""))
}

func TestClientPlanUnverifiedAfterAccessPointChange(t *testing.T) {
	f := verifiedPlanFixture(t, nil)
	if _, err := f.store.Put(context.Background(), resources.Record{TenantID: "a", Kind: AccessPointKind, ID: "models", Spec: json.RawMessage(`{}`)}, 1); err != nil {
		t.Fatal(err)
	}
	assertPlanUnverified(t, f.plan(t, ""))
}

func TestClientPlanUnverifiedAfterAccessPointDelete(t *testing.T) {
	f := verifiedPlanFixture(t, nil)
	if err := f.store.Delete(context.Background(), "a", AccessPointKind, "models", 1); err != nil {
		t.Fatal(err)
	}
	assertPlanUnverified(t, f.plan(t, ""))
}

func TestClientPlanFailedVerificationStaysUnverified(t *testing.T) {
	plan := verifiedPlanFixture(t, func(r *usageledger.Record) { r.ClientID = "other" }).plan(t, "")
	assertPlanUnverified(t, plan)
	if plan.Verification == nil || plan.Verification.Status != clientplex.VerificationFailed {
		t.Fatalf("verification = %+v", plan.Verification)
	}
}

// projectingResolver allows the registered model for any group.
type projectingResolver struct{ clientplex.DestinationResolver }

func (projectingResolver) ProjectAccessPointForGroup(_ context.Context, _, _ string, group accesspolicy.GroupRef, _ time.Time) (accesspolicy.GroupProjection, error) {
	return accesspolicy.GroupProjection{Group: group, Allowed: []accesspolicy.ProjectedModel{
		{Model: accesspolicy.ModelFacts{ID: "model-declaration"}, Allowed: true},
	}}, nil
}

func TestClientPlanGroupProjectionStaysUnverified(t *testing.T) {
	f := verifiedPlanFixture(t, nil)
	f.handler.destinations = projectingResolver{f.handler.destinations}
	plan := f.plan(t, `{"group":{"id":"eng"}}`)
	assertPlanUnverified(t, plan)
	if plan.Verification != nil {
		t.Fatalf("verification = %+v", plan.Verification)
	}
}

type failingVerificationStore struct{ resources.Store }

func (s failingVerificationStore) Get(ctx context.Context, tenant, kind, id string) (resources.Record, error) {
	if kind == clientplex.VerificationKind {
		return resources.Record{}, errors.New("store down")
	}
	return s.Store.Get(ctx, tenant, kind, id)
}

func TestClientPlanVerificationStoreErrorStaysUnverified(t *testing.T) {
	f := verifiedPlanFixture(t, nil)
	f.handler.store = failingVerificationStore{f.store}
	plan := f.plan(t, "")
	assertPlanUnverified(t, plan)
	if !slices.Contains(plan.Warnings, "verification status unavailable") {
		t.Fatal("warnings", plan.Warnings)
	}
}
