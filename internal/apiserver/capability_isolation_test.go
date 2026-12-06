package apiserver

import (
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
	"google.golang.org/grpc"
)

type deadlineKubernetesProbe struct{ deploy.NoOpK8sClient }

func (deadlineKubernetesProbe) Availability(ctx context.Context) modules.CapabilityAvailability {
	<-ctx.Done()
	return modules.CapabilityAvailability{Enabled: true, Configured: true, ReasonCode: "kubernetes_unavailable"}.Normalize()
}

func TestCapabilityDiscoverySlowKubernetesDoesNotDisableHealthyTape(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	t.Setenv("TAPE_URL", "tape://"+listener.Addr().String())
	admin, configured := api.NewGRPCTapeAdmin()
	if !configured {
		t.Fatal("local Tape configuration was not accepted")
	}
	t.Cleanup(func() { _ = admin.Close() })
	warmup, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if availability := admin.Availability(warmup); !availability.Ready {
		t.Fatalf("local Tape transport did not become ready: %+v", availability)
	}
	registered := modules.NewRegistry()
	runtime := modules.NewRuntime(registered)
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Stop(context.Background()) })
	runs := api.NewRunsHandler(registry.NewMemoryStore()).WithTapeAdmin(admin)
	handler := capabilityDiscovery(registered, runtime, map[string]*httpModule{}, &deadlineKubernetesProbe{}, runs)
	ctx, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer stop()
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest("GET", "/api/v1/modules/capabilities", nil).WithContext(ctx))
	var result modules.CapabilityList
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	byID := map[string]modules.CapabilityAvailability{}
	for _, capability := range result.Capabilities {
		byID[capability.ID] = capability
	}
	if byID["deployment.instances"].Ready {
		t.Fatal("unresponsive Kubernetes reported ready")
	}
	if tape := byID["tape.actions"]; !tape.Ready || tape.State != "ready" {
		t.Fatalf("unrelated Kubernetes deadline disabled healthy Tape: %+v", tape)
	}
}
