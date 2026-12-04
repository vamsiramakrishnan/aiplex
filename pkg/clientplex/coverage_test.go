package clientplex

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestClientPlanDoesNotAttestToInstalledRoutingOrEnforcement(t *testing.T) {
	for _, profile := range []string{"antigravity", "antigravity-acp", "gemini-cli"} {
		t.Run(profile, func(t *testing.T) {
			r := gatewayRegistration()
			r.ProfileID, r.Protocol = profile, GenAI
			r.Managed = profile == "antigravity"
			p, err := BuildPlan(context.Background(), "tenant-a", r, destination(GenAI))
			if err != nil {
				t.Fatal(err)
			}
			if p.Coverage != (TrafficCoverage{ModelRouting: "gateway-plan", OtherTraffic: "outside-plan", ClientVerification: "not-observed", BypassEnforcement: "not-established"}) {
				t.Fatalf("generated plan presented as observed/enforced: %+v", p.Coverage)
			}
			data, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				Coverage TrafficCoverage `json:"coverage"`
			}
			if err := json.Unmarshal(data, &wire); err != nil || wire.Coverage != p.Coverage {
				t.Fatalf("coverage missing from public JSON: %v", err)
			}
			warnings := strings.Join(p.Warnings, "\n")
			for _, expected := range []string{"MCP connectivity", "model routing", "direct-provider bypass"} {
				if !strings.Contains(warnings, expected) {
					t.Errorf("missing coverage boundary %q", expected)
				}
			}
			if strings.HasPrefix(profile, "antigravity") {
				for _, expected := range []string{"replaces normal Google Account sign-in", "not an IAP credential", "does not establish seat entitlement", "PAYG"} {
					if !strings.Contains(warnings, expected) {
						t.Errorf("missing authentication/billing qualification %q", expected)
					}
				}
			}
		})
	}
}

func TestDirectAntigravityDoesNotGenerateGatewayOrBAICOverride(t *testing.T) {
	r := Registration{ID: "developer", ProfileID: "antigravity", Mode: "direct", Protocol: BusinessAICode, PrincipalBinding: "principal:developer", AuthMode: "adc", ProjectID: "example-project", Location: "us"}
	p, err := BuildPlan(context.Background(), "tenant-a", r, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Coverage.ModelRouting != "direct-provider" || p.Coverage.BypassEnforcement != "not-established" {
		t.Fatalf("direct plan claims interception: %+v", p.Coverage)
	}
	content := ""
	for _, a := range p.Artifacts {
		content += a.Content
	}
	for _, unsupported := range []string{"AGY_LLM_GATEWAY", "GOOGLE_GEMINI_BASE_URL", "CODE_ASSIST_ENDPOINT", "BUSINESSAICODE_BASE_URL"} {
		if strings.Contains(content, unsupported) {
			t.Errorf("direct sign-in changed by an endpoint override: %s", unsupported)
		}
	}
	if !strings.Contains(content, "GOOGLE_CLOUD_LOCATION=us") {
		t.Fatal("selected direct ADC region not passed to client")
	}
	if !strings.Contains(strings.Join(p.Warnings, "\n"), "outside AIPlex") {
		t.Fatal("direct traffic boundary missing")
	}
}
