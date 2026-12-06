package apiserver

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
)

func TestCapabilityDiscoverySeparatesModulesBackendsAndSimulation(t *testing.T) {
	available := builtinModules(nil, nil, nil)
	registered := modules.NewRegistry()
	identity := &httpModule{descriptor: modules.Descriptor{Name: "identity", Version: "1.0.0", ContractVersion: "v1"}}
	for _, module := range []*httpModule{identity, available["llmplex"]} {
		if err := registered.Register(module); err != nil {
			t.Fatal(err)
		}
	}
	runtime := modules.NewRuntime(registered)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer runtime.Stop(context.Background())
	runs := api.NewRunsHandler(registry.NewMemoryStore()).WithTapeAdmin(api.UnavailableTapeAdmin{})
	handler := capabilityDiscovery(registered, runtime, available, deploy.NewNoOpK8sClient(), runs)
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest("GET", "/api/v1/modules/capabilities", nil))
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Code, w.Header())
	}
	var got modules.CapabilityList
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	byID := map[string]modules.CapabilityAvailability{}
	for _, item := range got.Capabilities {
		if _, duplicate := byID[item.ID]; duplicate {
			t.Fatal("duplicate capability", item.ID)
		}
		byID[item.ID] = item
	}
	for id, state := range map[string]string{"llmplex.manage": "ready", "mcplex.manage": "disabled", "quotaplex.quota.managed-model": "disabled", "deployment.instances": "simulated", "tape.actions": "unavailable"} {
		if byID[id].State != state {
			t.Fatalf("%s: %+v", id, byID[id])
		}
	}
	if byID["deployment.instances"].Ready || byID["tape.actions"].Ready {
		t.Fatal("optional backend incorrectly ready")
	}
	if err := runtime.Ready(context.Background()); err != nil {
		t.Fatalf("optional backend absence affected process readiness: %v", err)
	}
}
