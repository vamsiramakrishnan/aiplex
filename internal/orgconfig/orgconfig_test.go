package orgconfig

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestStarterYAMLValidatesAndRendersMultiTenantBranchyard(t *testing.T) {
	raw := StarterYAML("acme", "https://aiplex.acme.example", "https://branchyard.acme.example")
	var m Manifest
	if err := yaml.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("unmarshal starter yaml: %v", err)
	}
	if problems := Validate(&m); len(problems) > 0 {
		t.Fatalf("starter yaml invalid: %v", problems)
	}
	if got := DomainTenantMap(&m); got != "platform.example.com=platform,product.example.com=product" {
		t.Fatalf("DomainTenantMap = %q", got)
	}
	rendered, err := RenderBranchyard(&m)
	if err != nil {
		t.Fatalf("RenderBranchyard: %v", err)
	}
	var server map[string]any
	if err := json.Unmarshal(rendered.ServerJSON, &server); err != nil {
		t.Fatalf("invalid server.json: %v", err)
	}
	if server["public_url"] != "https://branchyard.acme.example" {
		t.Fatalf("public_url = %v", server["public_url"])
	}
	tenantsMap, _ := server["tenants"].(map[string]any)
	if len(tenantsMap) != 2 {
		t.Fatalf("expected 2 tenants in server.json, got %d", len(tenantsMap))
	}
	for _, id := range []string{"platform", "product"} {
		tp, _ := tenantsMap[id].(map[string]any)
		if tp == nil || tp["models"] == nil || tp["skills"] == nil {
			t.Fatalf("tenant %s missing models or skills: %+v", id, tp)
		}
		tomlText := rendered.TenantTOMLs[id]
		for _, want := range []string{`control_plane = "aiplex"`, `auth = "token-proxy"`, `allow = ["*"]`, `[models.telemetry]`, `[skills]`} {
			if !strings.Contains(tomlText, want) {
				t.Errorf("tenant %s TOML missing %q:\n%s", id, want, tomlText)
			}
		}
	}
	for _, want := range []string{
		`AIPLEX_AGENT_FEDERATION=multi-tenant`,
		`AIPLEX_USER_FEDERATION=multi-tenant`,
		`AIPLEX_REQUIRE_REGISTERED_TENANT=true`,
		`AIPLEX_TAG_KEYS_ALLOWED="by_branch,by_turn,by_harness,by_dag,by_skill_set,by_skills,sj_run"`,
		`AIPLEX_DOMAIN_TENANT_MAP="platform.example.com=platform,product.example.com=product"`,
	} {
		if !strings.Contains(rendered.AIPlexEnvSH, want) {
			t.Errorf("aiplex-env.sh missing %q:\n%s", want, rendered.AIPlexEnvSH)
		}
	}
	for _, want := range []string{
		`aiplex agents identity bind platform-branchyard branchyard --preset branchyard`,
		`aiplex agents identity bind product-branchyard branchyard --preset branchyard`,
	} {
		if !strings.Contains(rendered.SetupScript, want) {
			t.Errorf("bootstrap script missing %q:\n%s", want, rendered.SetupScript)
		}
	}
}

func TestValidateRejectsCrossTenantCollisionsAndInvalidFields(t *testing.T) {
	m := &Manifest{
		Version: SchemaVersion,
		Organization: Organization{
			Name:      "acme",
			AIPlexURL: "https://aiplex.acme.example",
			Branchyard: &BranchyardOrgSpec{
				ServerURL: "https://by.acme.example",
			},
		},
		Tenants: []Tenant{
			{
				ID:             "team-a",
				AllowedDomains: []string{"shared.example.com"},
				AccessPoints: []AccessPointSpec{{
					ID:     "ap-a",
					Models: []ModelSpec{{Name: "claude-sonnet", API: "anthropic"}},
				}},
				Branchyard: &BranchyardTenantSpec{
					Tenant:  "shared-by-tenant",
					AgentID: "same-agent",
					Skills:  &SkillsPolicySpec{MinTrustTier: "quarantined"},
				},
			},
			{
				ID:             "team-b",
				AllowedDomains: []string{"shared.example.com"},
				AccessPoints: []AccessPointSpec{{
					ID:     "ap-b",
					Models: []ModelSpec{{Name: "gpt-5", API: "unknown-wire"}},
				}},
				Branchyard: &BranchyardTenantSpec{
					Tenant:  "shared-by-tenant",
					AgentID: "same-agent",
				},
			},
		},
	}
	problems := Validate(m)
	joined := strings.Join(problems, "\n")
	for _, want := range []string{
		"ambiguous domain-to-tenant mapping",
		"federated bindings must be unique across tenants",
		"already used by tenant",
		"unsupported Branchyard wire api",
		"min_trust_tier",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected validation problem containing %q, got:\n%s", want, joined)
		}
	}
}
