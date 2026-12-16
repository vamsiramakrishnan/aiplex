package clientplex

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func gatewayRegistration() Registration {
	return Registration{ID: "developer", ProfileID: "codex", Mode: "gateway", Protocol: Responses, DestinationRef: "models", PrincipalBinding: "principal:developer", ModelID: "declared-model", AuthMode: "gateway-key", CredentialEnv: "AIPLEX_TOKEN", CredentialRef: "credentials/developer"}
}
func destination(protocol string) ResolverFunc {
	return func(_ context.Context, tenant, id string) (Destination, error) {
		if tenant != "tenant-a" || id != "models" {
			panic("untrusted destination lookup")
		}
		return Destination{ID: id, Provider: "gateway", Endpoint: "https://models.internal.example/v1", Protocols: []string{protocol}, Availability: "configured"}, nil
	}
}
func TestCodexRequiresResponsesAndPreservesCredentialReferences(t *testing.T) {
	r := gatewayRegistration()
	if _, e := BuildPlan(context.Background(), "tenant-a", r, destination(OpenAIChat)); e == nil {
		t.Fatal("chat-only gateway accepted for Codex")
	}
	p, e := BuildPlan(context.Background(), "tenant-a", r, destination(Responses))
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(p.Artifacts[0].Content, `wire_api = "responses"`) || len(p.CredentialBindings) != 1 || p.CredentialBindings[0].Reference != r.CredentialRef {
		t.Fatalf("wrong plan: %+v", p)
	}
	if strings.Contains(p.Artifacts[0].Content, r.CredentialRef) {
		t.Fatal("credential reference incorrectly embedded as secret")
	}
}
func TestCodexDirectGCPAndTokenHelperMutualExclusion(t *testing.T) {
	r := Registration{ID: "developer", ProfileID: "codex", Mode: "direct", Protocol: Responses, PrincipalBinding: "principal:developer", ProjectID: "example-project", Location: "global", AuthMode: "adc", CredentialFile: "/etc/adc.json"}
	p, e := BuildPlan(context.Background(), "tenant-a", r, nil)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(p.Artifacts[0].Content, `model_provider = "gcp"`) || !strings.Contains(p.Artifacts[0].Content, `credential_file = "/etc/adc.json"`) {
		t.Fatal(p.Artifacts)
	}
	r = gatewayRegistration()
	r.AuthMode = "token-helper"
	if e = r.Validate(); e == nil {
		t.Fatal("missing helper accepted")
	}
	r.TokenHelper = &TokenHelper{Command: "/usr/local/bin/token-helper", Args: []string{"--audience", "models"}}
	p, e = BuildPlan(context.Background(), "tenant-a", r, destination(Responses))
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(p.Artifacts[0].Content, "env_key") || strings.Contains(p.Artifacts[0].Content, "requires_openai_auth") {
		t.Fatal("helper combined with conflicting auth")
	}
}
func TestAntigravityACPCannotUseChatProtocol(t *testing.T) {
	r := gatewayRegistration()
	r.ProfileID = "antigravity-acp"
	r.Protocol = OpenAIChat
	if e := r.Validate(); e == nil {
		t.Fatal("ACP chat mode accepted")
	}
	r.ProfileID = "antigravity"
	p, e := BuildPlan(context.Background(), "tenant-a", r, destination(OpenAIChat))
	if e != nil {
		t.Fatal(e)
	}
	if len(p.PreserveHeaders) != 2 || p.CredentialBindings[0].Environment != "AIPLEX_TOKEN" || p.Artifacts[len(p.Artifacts)-1].Content != "export AGY_LLM_GATEWAY_API_KEY=\"$AIPLEX_TOKEN\"\n" {
		t.Fatal(p)
	}
	if !strings.Contains(strings.Join(p.Warnings, " "), "PAYG") {
		t.Fatal("billing distinction absent")
	}
	if strings.Contains(strings.Join(p.Warnings, " "), "antigravity-acp/settings.json") {
		t.Fatal("ACP-specific warning included on non-ACP antigravity plan")
	}
}
func TestAntigravityACPGatewayPlanAndSources(t *testing.T) {
	for _, id := range []string{"antigravity", "antigravity-acp"} {
		prof, err := FindProfile(id)
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(prof.Sources, " ")
		for _, src := range []string{
			"https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings",
			"https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/connect-enterprise-gateway",
		} {
			if !strings.Contains(joined, src) {
				t.Errorf("profile %s missing source %s: %v", id, src, prof.Sources)
			}
		}
	}
	r := gatewayRegistration()
	r.ProfileID = "antigravity-acp"
	r.Protocol = GenAI
	p, err := BuildPlan(context.Background(), "tenant-a", r, destination(GenAI))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Artifacts) != 4 ||
		p.Artifacts[0].Target != "Antigravity admin_settings.json (MDM)" ||
		p.Artifacts[1].Target != "~/.gemini/antigravity-acp/settings.json" ||
		!strings.Contains(p.Artifacts[1].Content, `"type": "gateway"`) ||
		p.Artifacts[2].Target != "workstation environment" ||
		p.Artifacts[2].Content != "AGY_LLM_GATEWAY_URL=https://models.internal.example/v1\n" ||
		p.Artifacts[3].Target != "workstation shell" {
		t.Fatalf("unexpected ACP artifacts: %+v", p.Artifacts)
	}
	warnings := strings.Join(p.Warnings, "\n")
	for _, want := range []string{
		"JetBrains IDEs and Zed",
		`{"auth": {"type": "gateway"}}`,
		"~/.gemini/antigravity-acp/settings.json",
		"AGY_LLM_GATEWAY_URL",
		"AGY_LLM_GATEWAY_API_KEY",
		"genai",
		"aiplatform.googleapis.com",
		"businessaicode.googleapis.com",
	} {
		if !strings.Contains(warnings, want) {
			t.Errorf("ACP gateway plan warnings missing %q:\n%s", want, warnings)
		}
	}
}
func TestClaudeDesktopUsesBootstrapNotMessagesEnvironment(t *testing.T) {
	r := Registration{ID: "desktop", ProfileID: "claude-desktop", Mode: "claude-apps-gateway", Protocol: ClaudeApps, PrincipalBinding: "principal:user", DestinationRef: "models", AuthMode: "oidc"}
	p, e := BuildPlan(context.Background(), "tenant-a", r, destination(ClaudeApps))
	if e != nil {
		t.Fatal(e)
	}
	var artifact map[string]any
	if e = json.Unmarshal([]byte(p.Artifacts[0].Content), &artifact); e != nil {
		t.Fatal(e)
	}
	if artifact["bootstrapUrl"] != "https://models.internal.example/v1/user/bootstrap" || artifact["env"] != nil {
		t.Fatal(artifact)
	}
}
func TestClaudeAppsNativeProtocolAndVertexBinding(t *testing.T) {
	r := Registration{ID: "cli", ProfileID: "claude-code", Mode: "claude-apps-gateway", Protocol: Messages, PrincipalBinding: "principal:user", DestinationRef: "models", AuthMode: "oidc"}
	if e := r.Validate(); e == nil {
		t.Fatal("native sign-in treated as generic messages")
	}
	r = gatewayRegistration()
	r.ProfileID = "claude-code"
	r.Protocol = VertexAnthropic
	resolver := ResolverFunc(func(context.Context, string, string) (Destination, error) {
		return Destination{ID: "models", Endpoint: "https://gateway.internal/vertex", Protocols: []string{VertexAnthropic}, ProjectID: "approved-project", Location: "us-east5"}, nil
	})
	r.ProjectID = "another-project"
	if _, e := BuildPlan(context.Background(), "tenant-a", r, resolver); e == nil {
		t.Fatal("destination project overridden")
	}
	r.ProjectID = ""
	if _, e := BuildPlan(context.Background(), "tenant-a", r, resolver); e != nil {
		t.Fatal(e)
	}
}
func TestMaliciousURLsAndConfigDataAreRejectedOrEscaped(t *testing.T) {
	r := gatewayRegistration()
	for _, endpoint := range []string{"http://gateway.example/v1", "https://user:secret@gateway.example/v1", "https://gateway.example/v1?key=secret", "https://gateway.example/a/../v1", "https://gateway.example/%2e%2e"} {
		resolver := ResolverFunc(func(context.Context, string, string) (Destination, error) {
			return Destination{ID: "models", Endpoint: endpoint, Protocols: []string{Responses}}, nil
		})
		if _, e := BuildPlan(context.Background(), "tenant-a", r, resolver); e == nil {
			t.Fatalf("unsafe endpoint accepted %q", endpoint)
		}
	}
	r.ModelID = "model\n[model_providers.evil]"
	if e := r.Validate(); e == nil {
		t.Fatal("newline model accepted")
	}
	r = gatewayRegistration()
	r.CredentialEnv = "TOKEN;curl"
	if e := r.Validate(); e == nil {
		t.Fatal("invalid env accepted")
	}
}
func TestProfilesAreImmutableCopies(t *testing.T) {
	p := Profiles()
	p[0].Protocols[0] = "evil"
	if Profiles()[0].Protocols[0] == "evil" {
		t.Fatal("shared profile mutated")
	}
}

func TestProfileRegistryIsPerCompositionAndDefensivelyCopied(t *testing.T) {
	registry := NewRegistry()
	profile := Profile{ID: "other-client", Name: "Other", Surface: "cli", Modes: []string{"gateway"}, Protocols: []string{Responses}}
	renderer := func(p *Plan, _ Registration, _ Destination) error {
		p.Artifacts = append(p.Artifacts, Artifact{Target: "other.conf", Format: "json", MergeStrategy: "reviewed-fragment", Content: `{}`})
		return nil
	}
	if e := registry.Register(profile, renderer); e != nil {
		t.Fatal(e)
	}
	profile.Protocols[0] = "evil"
	if registry.Profiles()[0].Protocols[0] != Responses {
		t.Fatal("profile mutated")
	}
	if e := registry.Register(profile, renderer); e == nil {
		t.Fatal("duplicate accepted")
	}
	r := gatewayRegistration()
	r.ProfileID = "other-client"
	p, e := registry.BuildPlan(context.Background(), "tenant-a", r, destination(Responses))
	if e != nil || p.Artifacts[0].Target != "other.conf" {
		t.Fatal(p, e)
	}
	if _, e = BuildPlan(context.Background(), "tenant-a", r, destination(Responses)); e == nil {
		t.Fatal("profile leaked across composition")
	}
}

func TestCloudCodePAProtocolAndAntigravityDelegatedOAuth(t *testing.T) {
	if CloudCodePA != "google-cloudcode-pa" {
		t.Fatalf("CloudCodePA = %q, want google-cloudcode-pa", CloudCodePA)
	}
	for _, id := range []string{"antigravity", "antigravity-acp", "antigravity-web"} {
		prof, err := FindProfile(id)
		if err != nil {
			t.Fatalf("FindProfile(%q): %v", id, err)
		}
		hasCloudCode := false
		for _, proto := range prof.Protocols {
			if proto == CloudCodePA {
				hasCloudCode = true
				break
			}
		}
		if !hasCloudCode {
			t.Errorf("profile %s missing CloudCodePA protocol: %v", id, prof.Protocols)
		}
	}

	// CloudCodePA on antigravity and antigravity-acp works across CloudCodePA, BusinessAICode, and GenAI destinations.
	for _, profileID := range []string{"antigravity", "antigravity-acp"} {
		for _, destProto := range []string{CloudCodePA, BusinessAICode, GenAI} {
			r := gatewayRegistration()
			r.ProfileID = profileID
			r.Protocol = CloudCodePA
			r.AuthMode = "delegated-oauth"
			r.CredentialEnv = ""
			r.CredentialRef = "corp-oauth-profile"
			p, err := BuildPlan(context.Background(), "tenant-a", r, destination(destProto))
			if err != nil {
				t.Fatalf("BuildPlan(%s, CloudCodePA -> %s): %v", profileID, destProto, err)
			}
			if !strings.Contains(p.Artifacts[0].Content, `"wireProtocol": "genai"`) {
				t.Fatalf("expected genai wireProtocol for %s: %s", profileID, p.Artifacts[0].Content)
			}
			hasCloudCodeSvc := false
			for _, svc := range p.Services {
				if svc.Host == "cloudcode-pa.googleapis.com" {
					hasCloudCodeSvc = true
				}
			}
			if !hasCloudCodeSvc {
				t.Fatalf("expected cloudcode-pa.googleapis.com service endpoint for %s: %+v", profileID, p.Services)
			}
			warnings := strings.Join(p.Warnings, "\n")
			if profileID == "antigravity" && p.Artifacts[0].Target != "~/.gemini/config/config.json" {
				t.Fatal("gateway settings must target the Hub settings file")
			}
			if !strings.Contains(warnings, "aiplex doctor --voice") {
				t.Fatal("delegated OAuth must preserve the native voice warning")
			}
			if !strings.Contains(warnings, "aiplex identity connect <profile>") || !strings.Contains(warnings, "without requiring WIF") {
				t.Fatalf("expected delegated-oauth guidance without WIF in warnings:\n%s", warnings)
			}
			if len(p.Commands) == 0 || strings.Join(p.Commands[0], " ") != "aiplex identity connect corp-oauth-profile" {
				t.Fatalf("expected identity connect command, got %+v", p.Commands)
			}
		}
	}

	// delegated-oauth still requires credential_ref and is refused on non-Antigravity profiles.
	badOAuth := gatewayRegistration()
	badOAuth.ProfileID = "antigravity"
	badOAuth.Protocol = GenAI
	badOAuth.AuthMode = "delegated-oauth"
	badOAuth.CredentialEnv = ""
	badOAuth.CredentialRef = ""
	if err := badOAuth.Validate(); err == nil {
		t.Fatal("delegated-oauth accepted without credential_ref")
	}
	codexOAuth := gatewayRegistration()
	codexOAuth.AuthMode = "delegated-oauth"
	if err := codexOAuth.Validate(); err == nil {
		t.Fatal("delegated-oauth accepted on codex")
	}

	// Setting credential_env on Antigravity delegated-oauth emits a noEffect warning.
	withEnv := gatewayRegistration()
	withEnv.ProfileID = "antigravity"
	withEnv.Protocol = GenAI
	withEnv.AuthMode = "delegated-oauth"
	withEnv.CredentialRef = "corp-oauth"
	p, err := BuildPlan(context.Background(), "tenant-a", withEnv, destination(GenAI))
	if err != nil {
		t.Fatalf("delegated-oauth with credential_env refused: %v", err)
	}
	if !strings.Contains(strings.Join(p.Warnings, "\n"), "field credential_env has no effect") {
		t.Fatalf("expected credential_env noEffect warning, got %v", p.Warnings)
	}

	// Generic gateway auth_mode oidc must remain refused.
	genericOIDC := gatewayRegistration()
	genericOIDC.AuthMode = "oidc"
	if err := genericOIDC.Validate(); err == nil || !strings.Contains(err.Error(), "generic gateway auth_mode oidc needs an explicit supported auth adapter") {
		t.Fatalf("expected generic gateway oidc refusal, got %v", err)
	}
}

func TestAntigravityWebManagedEgressAndGatewayBridge(t *testing.T) {
	prof, err := FindProfile("antigravity-web")
	if err != nil {
		t.Fatalf("FindProfile(antigravity-web): %v", err)
	}
	if prof.Surface != "web" || strings.Join(prof.Modes, ",") != "managed-egress,gateway-bridge" ||
		strings.Join(prof.Protocols, ",") != strings.Join([]string{BusinessAICode, CloudCodePA, GenAI}, ",") {
		t.Fatalf("unexpected antigravity-web profile: %+v", prof)
	}

	apResolver := ResolverFunc(func(_ context.Context, tenant, id string) (Destination, error) {
		return Destination{
			ID:           id,
			Provider:     "aiplex",
			Endpoint:     "https://aiplex.corp.example/ap/web-ap",
			Protocols:    []string{BusinessAICode, CloudCodePA, GenAI},
			Availability: "configured",
			ModelIDs:     []string{"gemini-2.5-flash", "gemini-2.5-pro"},
		}, nil
	})

	// 1. managed-egress with oidc and managed=true.
	egressReg := Registration{
		ID:               "agy-web-egress",
		ProfileID:        "antigravity-web",
		Mode:             "managed-egress",
		Protocol:         BusinessAICode,
		DestinationRef:   "web-ap",
		PrincipalBinding: "principal:web-users",
		AuthMode:         "oidc",
		Managed:          true,
		AllowedModels:    []string{"gemini-2.5-flash"},
		ProjectID:        "ignored-proj",
		Location:         "global",
		ModelID:          "gemini-2.5-flash",
		CredentialEnv:    "IGNORED_ENV",
		CredentialRef:    "credentials/ignored",
	}
	p, err := BuildPlan(context.Background(), "tenant-a", egressReg, apResolver)
	if err != nil {
		t.Fatalf("BuildPlan(antigravity-web managed-egress): %v", err)
	}
	if p.Coverage != (TrafficCoverage{ModelRouting: "gateway-plan", OtherTraffic: "outside-plan", ClientVerification: "not-observed", BypassEnforcement: "not-established"}) {
		t.Fatalf("unexpected coverage: %+v", p.Coverage)
	}
	if len(p.Artifacts) != 1 || p.Artifacts[0].Target != "chrome/managed-policy.json" {
		t.Fatalf("unexpected antigravity-web artifacts: %+v", p.Artifacts)
	}
	content := p.Artifacts[0].Content
	if strings.Contains(content, "credentials/ignored") {
		t.Fatal("credential reference leaked into managed browser policy")
	}
	var policy map[string]any
	if err := json.Unmarshal([]byte(content), &policy); err != nil {
		t.Fatalf("invalid chrome/managed-policy.json: %v", err)
	}
	if policy["ProxyMode"] != "pac_script" || policy["ProxyPacUrl"] != "https://aiplex.corp.example/api/v1/egress/proxy.pac" {
		t.Fatalf("unexpected proxy policy: %+v", policy)
	}
	extSettings := policy["ExtensionSettings"].(map[string]any)["<chrome-extension-id>"].(map[string]any)
	if extSettings["installation_mode"] != "force_installed" {
		t.Fatalf("expected force_installed when managed=true, got %+v", extSettings)
	}
	ms := extSettings["managed_storage"].(map[string]any)
	if ms["aiplex_base_url"] != "https://aiplex.corp.example/ap/web-ap" ||
		ms["access_point_id"] != "web-ap" ||
		ms["egress_callout_url"] != "https://aiplex.corp.example/api/v1/egress" ||
		ms["mode"] != "managed-egress" {
		t.Fatalf("unexpected managed_storage: %+v", ms)
	}

	svcHosts := map[string]bool{}
	for _, s := range p.Services {
		svcHosts[s.Host] = true
	}
	for _, wantHost := range []string{"antigravity.google", "businessaicode.googleapis.com", "cloudcode-pa.googleapis.com", "discoveryengine.googleapis.com", "aiplex.corp.example"} {
		if !svcHosts[wantHost] {
			t.Errorf("missing expected service endpoint %s in %+v", wantHost, p.Services)
		}
	}

	warnings := strings.Join(p.Warnings, "\n")
	for _, wantWarn := range []string{
		"gateway.enabled",
		"managed-egress",
		"gateway-bridge",
		"/api/v1/egress/evaluate",
		"field project_id has no effect",
		"field location has no effect",
		"field model_id has no effect",
		"field credential_env has no effect",
		"field credential_ref has no effect",
		"allowed_models is not enforced by the client configuration",
	} {
		if !strings.Contains(warnings, wantWarn) {
			t.Errorf("antigravity-web warnings missing %q:\n%s", wantWarn, warnings)
		}
	}

	// Managed=false changes installation_mode to allowed.
	egressUnmanaged := egressReg
	egressUnmanaged.Managed = false
	pUnmanaged, err := BuildPlan(context.Background(), "tenant-a", egressUnmanaged, apResolver)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pUnmanaged.Artifacts[0].Content, `"installation_mode": "allowed"`) {
		t.Fatalf("expected installation_mode allowed when managed=false: %s", pUnmanaged.Artifacts[0].Content)
	}

	// 2. managed-egress refuses gateway-key, direct mode, missing destination_ref.
	for name, mutate := range map[string]func(*Registration){
		"gateway-key in managed-egress": func(r *Registration) { r.AuthMode = "gateway-key"; r.CredentialEnv = "AIPLEX_TOKEN" },
		"direct mode":                   func(r *Registration) { r.Mode = "direct"; r.DestinationRef = "" },
		"missing destination_ref":       func(r *Registration) { r.DestinationRef = "" },
	} {
		bad := egressReg
		mutate(&bad)
		if err := bad.Validate(); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}

	// 3. gateway-bridge accepts oidc and gateway-key, refuses token-helper and delegated-oauth.
	bridgeKey := Registration{
		ID:               "agy-web-bridge",
		ProfileID:        "antigravity-web",
		Mode:             "gateway-bridge",
		Protocol:         GenAI,
		DestinationRef:   "web-ap",
		PrincipalBinding: "principal:web-users",
		AuthMode:         "gateway-key",
		CredentialEnv:    "AIPLEX_TOKEN",
		CredentialRef:    "credentials/web-bridge",
		Managed:          true,
	}
	bp, err := BuildPlan(context.Background(), "tenant-a", bridgeKey, apResolver)
	if err != nil {
		t.Fatalf("BuildPlan(gateway-bridge gateway-key): %v", err)
	}
	if len(bp.CredentialBindings) != 1 || bp.CredentialBindings[0].Environment != "AIPLEX_TOKEN" || bp.CredentialBindings[0].Reference != "credentials/web-bridge" {
		t.Fatalf("unexpected gateway-bridge credential bindings: %+v", bp.CredentialBindings)
	}
	if strings.Contains(bp.Artifacts[0].Content, "credentials/web-bridge") {
		t.Fatal("credential reference leaked into gateway-bridge artifact")
	}
	if !strings.Contains(bp.Artifacts[0].Content, `"mode": "gateway-bridge"`) {
		t.Fatalf("missing gateway-bridge mode in artifact: %s", bp.Artifacts[0].Content)
	}
	if strings.Contains(strings.Join(bp.Warnings, "\n"), "field credential_env has no effect") {
		t.Fatalf("gateway-key credential_env should not warn noEffect in gateway-bridge mode")
	}

	bridgeOIDC := bridgeKey
	bridgeOIDC.AuthMode = "oidc"
	bridgeOIDC.CredentialEnv = ""
	bridgeOIDC.CredentialRef = ""
	if err := bridgeOIDC.Validate(); err != nil {
		t.Fatalf("gateway-bridge with oidc rejected: %v", err)
	}

	for _, badAuth := range []string{"token-helper", "delegated-oauth", "adc"} {
		bad := bridgeKey
		bad.AuthMode = badAuth
		if badAuth == "token-helper" {
			bad.TokenHelper = &TokenHelper{Command: "/usr/local/bin/aiplex"}
		}
		if err := bad.Validate(); err == nil {
			t.Errorf("gateway-bridge accepted unsupported auth_mode %q", badAuth)
		}
	}

	// Verify BuildPlan via NewBuiltinRegistry() includes antigravity-web.
	if _, err := NewBuiltinRegistry().BuildPlan(context.Background(), "tenant-a", egressReg, apResolver); err != nil {
		t.Fatalf("NewBuiltinRegistry().BuildPlan(antigravity-web) failed: %v", err)
	}
}

func TestAntigravityFlashLiteModelPinningAndRefusals(t *testing.T) {
	resolver := ResolverFunc(func(_ context.Context, tenant, id string) (Destination, error) {
		return Destination{
			ID:           id,
			Provider:     "gateway",
			Endpoint:     "https://aiplex.example.com/ap/eng-prod",
			Protocols:    []string{GenAI},
			ModelIDs:     []string{"gemini-2.5-pro", "gemini-2.5-flash-lite"},
			Availability: "configured",
		}, nil
	})

	for _, profile := range []string{"antigravity", "antigravity-acp"} {
		reg := Registration{
			ID:               profile + "-tier",
			ProfileID:        profile,
			Mode:             "gateway",
			Protocol:         GenAI,
			DestinationRef:   "models",
			PrincipalBinding: "principal:dev",
			ModelID:          "gemini-2.5-pro",
			AllowedModels:    []string{"gemini-2.5-pro"},
			FlashLiteModel:   "gemini-2.5-flash-lite",
			AuthMode:         "gateway-key",
			CredentialEnv:    "AIPLEX_TOKEN",
			CredentialRef:    "credentials/dev",
			Managed:          true,
		}
		plan, err := BuildPlan(context.Background(), "tenant-a", reg, resolver)
		if err != nil {
			t.Fatalf("BuildPlan(%s) error = %v", profile, err)
		}
		var adminJSON map[string]any
		var found bool
		for _, a := range plan.Artifacts {
			if a.Target == "Antigravity admin_settings.json (MDM)" {
				if err := json.Unmarshal([]byte(a.Content), &adminJSON); err != nil {
					t.Fatalf("unmarshal artifact: %v", err)
				}
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("%s missing Antigravity admin_settings.json artifact", profile)
		}
		models := adminJSON["models"].(map[string]any)
		tiers := models["tiers"].(map[string]any)
		if tiers["flashLite"] != "gemini-2.5-flash-lite" {
			t.Fatalf("%s tiers.flashLite = %v, want gemini-2.5-flash-lite", profile, tiers["flashLite"])
		}
		list := models["list"].([]any)
		if len(list) != 2 {
			t.Fatalf("%s models.list len = %d, want 2: %#v", profile, len(list), list)
		}

		// Deduplication when FlashLiteModel is already in AllowedModels.
		reg.AllowedModels = []string{"gemini-2.5-pro", "gemini-2.5-flash-lite"}
		dedupPlan, err := BuildPlan(context.Background(), "tenant-a", reg, resolver)
		if err != nil {
			t.Fatalf("BuildPlan(%s dedup) error = %v", profile, err)
		}
		for _, a := range dedupPlan.Artifacts {
			if a.Target == "Antigravity admin_settings.json (MDM)" {
				var doc map[string]any
				if err := json.Unmarshal([]byte(a.Content), &doc); err != nil {
					t.Fatal(err)
				}
				if gotLen := len(doc["models"].(map[string]any)["list"].([]any)); gotLen != 2 {
					t.Fatalf("%s deduplicated models.list len = %d, want 2", profile, gotLen)
				}
			}
		}
	}

	// Destination declaration must include FlashLiteModel when declared.
	undeclared := Registration{
		ID:               "ag-undeclared",
		ProfileID:        "antigravity",
		Mode:             "gateway",
		Protocol:         GenAI,
		DestinationRef:   "models",
		PrincipalBinding: "principal:dev",
		ModelID:          "gemini-2.5-pro",
		FlashLiteModel:   "gemini-2.5-flash",
		AuthMode:         "gateway-key",
		CredentialEnv:    "AIPLEX_TOKEN",
		CredentialRef:    "credentials/dev",
	}
	if _, err := BuildPlan(context.Background(), "tenant-a", undeclared, resolver); err == nil {
		t.Fatal("expected error when flash_lite_model is missing from destination ModelIDs")
	}

	// Refused in direct mode and on non-Antigravity / web profiles.
	refusedCases := []Registration{
		{
			ID:               "ag-direct",
			ProfileID:        "antigravity",
			Mode:             "direct",
			Protocol:         GenAI,
			PrincipalBinding: "principal:dev",
			ProjectID:        "proj-1",
			Location:         "us-central1",
			ModelID:          "gemini-2.5-pro",
			FlashLiteModel:   "gemini-2.5-flash-lite",
			AuthMode:         "adc",
		},
		{
			ID:               "ag-web",
			ProfileID:        "antigravity-web",
			Mode:             "gateway-bridge",
			Protocol:         GenAI,
			DestinationRef:   "models",
			PrincipalBinding: "principal:dev",
			FlashLiteModel:   "gemini-2.5-flash-lite",
			AuthMode:         "gateway-key",
			CredentialEnv:    "AIPLEX_TOKEN",
			CredentialRef:    "credentials/dev",
		},
		{
			ID:               "gemini-cli-tier",
			ProfileID:        "gemini-cli",
			Mode:             "gateway",
			Protocol:         GenAI,
			DestinationRef:   "models",
			PrincipalBinding: "principal:dev",
			ModelID:          "gemini-2.5-pro",
			FlashLiteModel:   "gemini-2.5-flash-lite",
			AuthMode:         "gateway-key",
			CredentialEnv:    "AIPLEX_TOKEN",
			CredentialRef:    "credentials/dev",
		},
		{
			ID:               "codex-tier",
			ProfileID:        "codex",
			Mode:             "gateway",
			Protocol:         Responses,
			DestinationRef:   "models",
			PrincipalBinding: "principal:dev",
			ModelID:          "gpt-5",
			FlashLiteModel:   "gemini-2.5-flash-lite",
			AuthMode:         "gateway-key",
			CredentialEnv:    "AIPLEX_TOKEN",
			CredentialRef:    "credentials/dev",
		},
	}
	for _, tc := range refusedCases {
		if _, err := BuildPlan(context.Background(), "tenant-a", tc, destination(tc.Protocol)); err == nil || !strings.Contains(err.Error(), "flash_lite_model") {
			t.Fatalf("case %s expected refusal mentioning flash_lite_model, got %v", tc.ID, err)
		}
	}

	// Unsafe identifier rejection.
	for _, badID := range []string{"bad model", "bad\nmodel", "../escape", strings.Repeat("a", 257)} {
		bad := undeclared
		bad.FlashLiteModel = badID
		if err := bad.Validate(); err == nil {
			t.Fatalf("expected Validate error for unsafe flash_lite_model %q", badID)
		}
	}
}
