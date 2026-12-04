package api_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

type failingApplyK8s struct{}

func (failingApplyK8s) Apply(context.Context, deploy.Manifest) error                 { return context.DeadlineExceeded }
func (failingApplyK8s) Delete(context.Context, string, string, string, string) error { return nil }

func deployErrorBody(t *testing.T, templateID string) (int, models.APIError, *registry.MemoryStore) {
	t.Helper()
	store := registry.NewMemoryStore()
	if err := store.PutTemplate(context.Background(), &models.Template{ID: "kb", Plane: models.PlaneMCPlex, Tools: []models.ToolInfo{{Name: "search"}}}); err != nil {
		t.Fatal(err)
	}
	h := api.NewInstanceHandler(store, deploy.NewEngineWithK8s(store, failingApplyK8s{}, "test.local", "gateway"))
	req := httptest.NewRequest("POST", "/api/v1/instances", strings.NewReader(`{"plane":"mcplex","template_id":"`+templateID+`"}`))
	w := httptest.NewRecorder()
	h.Deploy(w, req)
	var body models.APIError
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return w.Code, body, store
}

func TestDeployErrorIncludesInstanceIDWhenFailedInstanceStored(t *testing.T) {
	code, body, store := deployErrorBody(t, "kb")
	if code != 500 || body.Code != "DEPLOY_ERROR" {
		t.Fatalf("status or code changed: %d %+v", code, body)
	}
	id, _ := body.Details["instance_id"].(string)
	if inst, err := store.GetInstance(context.Background(), id); err != nil || inst.Status != models.StatusFailed {
		t.Fatalf("details.instance_id %q is not a stored failed instance: %v", id, err)
	}
}

func TestDeployErrorBeforePersistenceHasNoDetails(t *testing.T) {
	code, body, _ := deployErrorBody(t, "missing")
	if code != 500 || body.Code != "DEPLOY_ERROR" || body.Details != nil {
		t.Fatalf("unexpected: %d %+v", code, body)
	}
}
