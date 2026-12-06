package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

func TestDeploymentK8sClientFollowsDevelopmentMode(t *testing.T) {
	for _, tc := range []struct {
		name        string
		development bool
		clusterHost string
	}{
		{name: "production outside cluster"},
		{name: "production in cluster", clusterHost: "192.0.2.10"},
		{name: "development outside cluster", development: true},
		{name: "development with inherited cluster environment", development: true, clusterHost: "192.0.2.10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KUBERNETES_SERVICE_HOST", tc.clusterHost)
			t.Setenv("KUBERNETES_SERVICE_PORT", "443")
			t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "missing-kubeconfig"))
			client := newDeploymentK8sClient(tc.development)
			if tc.development {
				if _, ok := client.(*deploy.NoOpK8sClient); !ok {
					t.Fatalf("development must use the no-op client, got %T", client)
				}
			} else if _, ok := client.(*deploy.LiveK8sClient); !ok {
				t.Fatalf("production must use the live client, got %T", client)
			}
		})
	}
}

func TestProductionDeployWithoutKubernetesFailsTruthfully(t *testing.T) {
	// No service-account discovery, local kubeconfig, or external cluster calls.
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "missing-kubeconfig"))
	s := newAuthzServer(t)
	ctx := context.Background()
	const templateID = "deploy-without-cluster"
	if err := s.store.PutTemplate(ctx, &models.Template{
		ID: templateID, Plane: models.PlaneMCPlex,
		Tools: []models.ToolInfo{{Name: "search"}},
	}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, authzRequest(http.MethodPost, "/api/v1/instances", "admin",
		`{"plane":"mcplex","template_id":"deploy-without-cluster"}`))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("deploy without Kubernetes returned %d, want 500: %s", w.Code, w.Body.String())
	}
	var response models.APIError
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Code != "DEPLOY_ERROR" {
		t.Fatalf("error code = %q, want DEPLOY_ERROR", response.Code)
	}
	instances, err := s.store.ListInstances(ctx, models.PlaneMCPlex)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 1 || instances[0].Status != models.StatusFailed {
		t.Fatalf("deployment must retain a failed instance, got %+v", instances)
	}
	history, err := s.store.ListHistory(ctx, instances[0].ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].Success {
		t.Fatalf("deployment history must record failure, got %+v", history)
	}
}
