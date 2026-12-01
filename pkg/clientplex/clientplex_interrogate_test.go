package clientplex

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestRepro_AntigravityACP_AllowsUnsupportedDirectWorkforceModeAndOmitsAuthGatewayArtifact(t *testing.T) {
	var failures []string

	// 1. Direct + workforce mode on antigravity-acp: ACP has no interactive WIF sign-in.
	directACP := Registration{
		ID:               "acp-direct",
		ProfileID:        "antigravity-acp",
		Mode:             "direct",
		Protocol:         GenAI,
		PrincipalBinding: "principal:dev",
		ProjectID:        "corp-project",
		Location:         "global",
		AuthMode:         "workforce",
	}
	if err := directACP.Validate(); err == nil {
		failures = append(failures, "antigravity-acp accepted Mode=\"direct\" + AuthMode=\"workforce\" despite ACP having no interactive WIF sign-in UI")
	}
	if _, err := BuildPlan(context.Background(), "tenant-a", directACP, nil); err == nil {
		failures = append(failures, "BuildPlan accepted Mode=\"direct\" + AuthMode=\"workforce\" on antigravity-acp")
	}

	// 2. Non-managed antigravity-acp gateway plan must include {"auth":{"type":"gateway"}}, ~/.gemini/antigravity-acp/settings.json, AGY_LLM_GATEWAY_URL, and AGY_LLM_GATEWAY_API_KEY.
	gwACP := Registration{
		ID:               "acp-gw",
		ProfileID:        "antigravity-acp",
		Mode:             "gateway",
		Protocol:         GenAI,
		DestinationRef:   "models",
		PrincipalBinding: "principal:dev",
		ModelID:          "gemini-2.5-pro",
		AuthMode:         "gateway-key",
		CredentialEnv:    "AIPLEX_TOKEN",
		CredentialRef:    "aiplex-access-token",
		Managed:          false,
	}
	plan, err := BuildPlan(context.Background(), "tenant-a", gwACP, destination(GenAI))
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	hasACPSettingsArtifact := false
	hasAuthTypeGateway := false
	hasGatewayURLEnv := false
	hasGatewayAPIKeyEnv := false
	for _, a := range plan.Artifacts {
		if strings.Contains(a.Target, "antigravity-acp/settings.json") {
			hasACPSettingsArtifact = true
		}
		var doc map[string]any
		if json.Unmarshal([]byte(a.Content), &doc) == nil {
			if authObj, ok := doc["auth"].(map[string]any); ok && authObj["type"] == "gateway" {
				hasAuthTypeGateway = true
			}
		}
		if strings.Contains(a.Content, "AGY_LLM_GATEWAY_URL") {
			hasGatewayURLEnv = true
		}
		if strings.Contains(a.Content, "AGY_LLM_GATEWAY_API_KEY") {
			hasGatewayAPIKeyEnv = true
		}
	}
	if !hasACPSettingsArtifact || !hasAuthTypeGateway || !hasGatewayURLEnv || !hasGatewayAPIKeyEnv {
		failures = append(failures, "antigravity-acp gateway plan Artifacts missing ~/.gemini/antigravity-acp/settings.json, {\"auth\":{\"type\":\"gateway\"}}, AGY_LLM_GATEWAY_URL, or AGY_LLM_GATEWAY_API_KEY")
	}
	if len(failures) > 0 {
		t.Fatalf("antigravity-acp ClientPlex failures:\n- %s", strings.Join(failures, "\n- "))
	}
}

func TestAntigravityBusinessAICodeProtocolAndDestinationSupport(t *testing.T) {
	destWithProtocols := func(protocols ...string) ResolverFunc {
		return func(_ context.Context, tenant, id string) (Destination, error) {
			return Destination{
				ID:           id,
				Provider:     "aiplex",
				Endpoint:     "https://aiplex.internal.example/ap/ide",
				Protocols:    protocols,
				Availability: "configured",
			}, nil
		}
	}

	for _, profileID := range []string{"antigravity", "antigravity-acp"} {
		for _, regProto := range []string{GenAI, BusinessAICode} {
			for _, destProtos := range [][]string{
				{BusinessAICode},
				{BusinessAICode, GenAI},
				{GenAI},
			} {
				r := Registration{
					ID:               "agy-baic",
					ProfileID:        profileID,
					Mode:             "gateway",
					Protocol:         regProto,
					DestinationRef:   "models",
					PrincipalBinding: "principal:dev",
					ModelID:          "gemini-2.5-pro",
					AuthMode:         "gateway-key",
					CredentialEnv:    "AIPLEX_TOKEN",
					CredentialRef:    "aiplex-access-token",
				}
				p, err := BuildPlan(context.Background(), "tenant-a", r, destWithProtocols(destProtos...))
				if err != nil {
					t.Fatalf("BuildPlan(%s, regProto=%s, destProtos=%v) failed: %v", profileID, regProto, destProtos, err)
				}
				if !strings.Contains(p.Artifacts[0].Content, `"wireProtocol": "genai"`) {
					t.Fatalf("expected genai wireProtocol in %s", p.Artifacts[0].Content)
				}
			}
		}
	}
}
