package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/toolpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/trust"
)

func TestOverviewConnectSEP2640SkillsOnlyAP(t *testing.T) {
	f := newOverviewFixture(t)
	f.put(AccessPointKind, "skills-only", AccessPoint{
		ID:          "skills-only",
		CallerKinds: []string{CallerUser},
		Skills:      []AccessPointSkill{{InstanceRef: "skill-inst"}},
	})
	f.put(AccessPointKind, "skills-trust-only", AccessPoint{
		ID:                "skills-trust-only",
		CallerKinds:       []string{CallerUser},
		MinSkillTrustTier: trust.TierTrusted,
		SkillRules:        []toolpolicy.Rule{{ID: "allow-safe", Effect: toolpolicy.Allow, When: "true"}},
	})
	f.put(AccessPointKind, "claude-skills", AccessPoint{
		ID:                "claude-skills",
		CallerKinds:       []string{CallerUser},
		Models:            []AccessPointModel{{Name: "claude", SurfaceRef: "claude", NativeModel: "claude-sonnet-4-5"}},
		MinSkillTrustTier: trust.TierEmerging,
	})

	// 1. Skills-only AP (ap.Skills configured, no tools, no models).
	w := f.get("/api/v1/overview/access-points/skills-only/connect")
	if w.Code != http.StatusOK {
		t.Fatalf("GET skills-only/connect = %d %s", w.Code, w.Body.String())
	}
	var res OverviewConnect
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.MCPURL != "https://gateway.example/ap/skills-only/mcp" {
		t.Fatalf("skills-only MCPURL = %q, want https://gateway.example/ap/skills-only/mcp", res.MCPURL)
	}
	if res.MCPCatalogURL != "" {
		t.Fatalf("skills-only MCPCatalogURL = %q, want empty (no tools)", res.MCPCatalogURL)
	}
	if res.SkillsURL != "https://gateway.example/ap/skills-only/skills" {
		t.Fatalf("skills-only SkillsURL = %q, want https://gateway.example/ap/skills-only/skills", res.SkillsURL)
	}
	if res.Auth.ResourceMetadataURL != "https://gateway.example/.well-known/oauth-protected-resource/ap/skills-only/mcp" {
		t.Fatalf("skills-only Auth.ResourceMetadataURL = %q", res.Auth.ResourceMetadataURL)
	}
	var hasMCPConfig, hasCatalogCurl, hasSkillsCurl bool
	for _, s := range res.Snippets {
		if s.Title == "MCP client configuration (streamable HTTP)" && strings.Contains(s.Content, res.MCPURL) {
			hasMCPConfig = true
		}
		if s.Title == "curl: list the MCP server catalog" {
			hasCatalogCurl = true
		}
		if s.Title == "curl: list skills" && strings.Contains(s.Content, res.SkillsURL) {
			hasSkillsCurl = true
		}
	}
	if !hasMCPConfig || !hasSkillsCurl {
		t.Fatalf("missing expected MCP or skills snippet: %+v", res.Snippets)
	}
	if hasCatalogCurl {
		t.Fatalf("skills-only AP without tools must NOT emit MCP server catalog curl snippet: %+v", res.Snippets)
	}

	// 2. Skills-only AP via MinSkillTrustTier + SkillRules (empty ap.Skills).
	wTrust := f.get("/api/v1/overview/access-points/skills-trust-only/connect")
	if wTrust.Code != http.StatusOK {
		t.Fatalf("GET skills-trust-only/connect = %d %s", wTrust.Code, wTrust.Body.String())
	}
	var resTrust OverviewConnect
	if err := json.Unmarshal(wTrust.Body.Bytes(), &resTrust); err != nil {
		t.Fatal(err)
	}
	if resTrust.MCPURL != "https://gateway.example/ap/skills-trust-only/mcp" {
		t.Fatalf("skills-trust-only MCPURL = %q", resTrust.MCPURL)
	}
	if resTrust.Auth.ResourceMetadataURL != "https://gateway.example/.well-known/oauth-protected-resource/ap/skills-trust-only/mcp" {
		t.Fatalf("skills-trust-only ResourceMetadataURL = %q", resTrust.Auth.ResourceMetadataURL)
	}

	// 3. Model + skills AP (no tools) queried with ?client=claude-code receives MCPURL and MCP client snippet.
	wCC := f.get("/api/v1/overview/access-points/claude-skills/connect?client=claude-code")
	if wCC.Code != http.StatusOK {
		t.Fatalf("GET claude-skills/connect?client=claude-code = %d %s", wCC.Code, wCC.Body.String())
	}
	var resCC OverviewConnect
	if err := json.Unmarshal(wCC.Body.Bytes(), &resCC); err != nil {
		t.Fatal(err)
	}
	if resCC.MCPURL != "https://gateway.example/ap/claude-skills/mcp" || resCC.MCPCatalogURL != "" {
		t.Fatalf("claude-skills MCPURL=%q MCPCatalogURL=%q", resCC.MCPURL, resCC.MCPCatalogURL)
	}
	hasCCMCP := false
	for _, s := range resCC.Snippets {
		if s.Title == "MCP client configuration (streamable HTTP)" && strings.Contains(s.Content, resCC.MCPURL) {
			hasCCMCP = true
		}
		if s.Title == "curl: list the MCP server catalog" {
			t.Fatalf("unexpected catalog snippet without tools: %+v", s)
		}
	}
	if !hasCCMCP {
		t.Fatalf("expected MCP client configuration snippet for claude-code on skills-enabled AP: %+v", resCC.Snippets)
	}

	// 4. Negative control: chat-only (no tools, no skills) still omits MCPURL.
	chatOnly := f.json("/api/v1/overview/access-points/chat-only/connect")
	if _, ok := chatOnly["mcp_url"]; ok {
		t.Fatalf("chat-only must still omit mcp_url: %v", chatOnly)
	}

	// 5. Negative control: when skillsplex module is disabled, skills-only AP omits MCPURL and SkillsURL.
	f.h.EnabledModules = map[string]bool{"llmplex": true, "mcplex": true, "a2aplex": true, "skillsplex": false}
	defer func() { f.h.EnabledModules = nil }()
	disabled := f.json("/api/v1/overview/access-points/skills-only/connect")
	if _, ok := disabled["mcp_url"]; ok {
		t.Fatalf("expected mcp_url omitted when skillsplex disabled: %v", disabled)
	}
	if _, ok := disabled["skills_url"]; ok {
		t.Fatalf("expected skills_url omitted when skillsplex disabled: %v", disabled)
	}
}
