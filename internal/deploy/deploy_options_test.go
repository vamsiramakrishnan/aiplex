package deploy

import (
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
)

func TestDeployOptionsConfigureGatewayNamespaceIssuerAndWorkloadPort(t *testing.T) {
	opts := Options{
		GatewayNamespace: "edge-gateway",
		OAuthIssuer:      "https://idp.corp.example/realms/platform",
		ClusterDomain:    "corp.internal",
		WorkloadPort:     9090,
	}
	reg := NewBuiltinRouteRegistryWithOptions(opts)

	mcpInst := &models.Instance{ID: "mcp-github", Plane: models.PlaneMCPlex, Namespace: "mcplex"}
	mcpTmpl := &models.Template{ID: "github", Plane: models.PlaneMCPlex}
	mcpRoutes, err := reg.Generate(mcpInst, mcpTmpl, "corp-gw")
	if err != nil {
		t.Fatal(err)
	}
	if len(mcpRoutes) != 1 || !strings.Contains(mcpRoutes[0].YAML, "namespace: edge-gateway") || !strings.Contains(mcpRoutes[0].YAML, `issuer: "https://idp.corp.example/realms/platform"`) {
		t.Fatalf("unexpected MCP route YAML:\n%s", mcpRoutes[0].YAML)
	}

	a2aInst := &models.Instance{ID: "agent-triage", Plane: models.PlaneA2APlex, Namespace: "a2aplex"}
	a2aTmpl := &models.Template{ID: "triage", Plane: models.PlaneA2APlex}
	a2aRoutes, err := reg.Generate(a2aInst, a2aTmpl, "corp-gw")
	if err != nil {
		t.Fatal(err)
	}
	if len(a2aRoutes) != 1 || !strings.Contains(a2aRoutes[0].YAML, "namespace: edge-gateway") || !strings.Contains(a2aRoutes[0].YAML, "port: 9090") {
		t.Fatalf("unexpected A2A route YAML:\n%s", a2aRoutes[0].YAML)
	}

	llmInst := &models.Instance{ID: "llm-claude", Plane: models.PlaneLLMPlex, Namespace: "llmplex"}
	llmTmpl := &models.Template{ID: "claude", Plane: models.PlaneLLMPlex, Provider: "anthropic", ModelID: "claude-sonnet-4-5"}
	llmRoutes, err := reg.Generate(llmInst, llmTmpl, "corp-gw")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range llmRoutes {
		if m.Namespace != "edge-gateway" || !strings.Contains(m.YAML, "namespace: edge-gateway") {
			t.Fatalf("expected edge-gateway namespace on %s/%s:\n%s", m.Kind, m.Name, m.YAML)
		}
	}

	workloads := GenerateManifestsWithOptions(mcpInst, mcpTmpl, "spiffe.corp.example", opts)
	foundPort := false
	foundNetPol := false
	for _, m := range workloads {
		if m.Kind == "Deployment" && strings.Contains(m.YAML, "containerPort: 9090") {
			foundPort = true
		}
		if m.Kind == "NetworkPolicy" && strings.Contains(m.YAML, "kubernetes.io/metadata.name: edge-gateway") && strings.Contains(m.YAML, "port: 9090") {
			foundNetPol = true
		}
	}
	if !foundPort || !foundNetPol {
		t.Fatalf("expected custom workload port and gateway namespace in manifests: port=%v netpol=%v", foundPort, foundNetPol)
	}

	routeCfg := &models.LLMRouteConfig{
		ModelID: "claude-sonnet-4-5",
		Backends: []models.LLMBackend{
			{Provider: "anthropic", ModelID: "claude-sonnet-4-5", Weight: 100, Enabled: true},
		},
	}
	cfgManifests, err := GenerateRoutesWithFallbacksInNamespaceChecked(routeCfg, "corp-gw", "edge-gateway", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range cfgManifests {
		if m.Namespace != "edge-gateway" {
			t.Fatalf("expected edge-gateway namespace, got %q", m.Namespace)
		}
	}

	if opts.clusterDomain() != "corp.internal" {
		t.Fatalf("expected corp.internal cluster domain, got %q", opts.clusterDomain())
	}

	// Invalid gateway namespace or OAuth issuer with newline must fail closed.
	badNS := NewBuiltinRouteRegistryWithOptions(Options{GatewayNamespace: "Bad_Namespace!"})
	if _, err := badNS.Generate(mcpInst, mcpTmpl, "corp-gw"); err == nil {
		t.Fatal("expected invalid gateway namespace to fail")
	}
	badIssuer := NewBuiltinRouteRegistryWithOptions(Options{OAuthIssuer: "https://idp.example\ninjected: true"})
	if _, err := badIssuer.Generate(mcpInst, mcpTmpl, "corp-gw"); err == nil {
		t.Fatal("expected OAuth issuer with newline to fail")
	}
}
