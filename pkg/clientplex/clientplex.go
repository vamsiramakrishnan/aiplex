// Package clientplex registers developer clients independently of model routing.
// Plans render reviewed configuration fragments; they never write workstation
// files, fetch credentials, execute helpers, or promise upstream model access.
package clientplex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

const (
	Kind            = "client-registration"
	GenAI           = "google-genai"
	BusinessAICode  = "google-businessaicode"
	CloudCodePA     = "google-cloudcode-pa"
	OpenAIChat      = "openai-chat"
	Responses       = "openai-responses"
	Messages        = "anthropic-messages"
	VertexAnthropic = "vertex-anthropic"
	ClaudeApps      = "claude-apps"
)

type Profile struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Surface   string   `json:"surface"`
	Modes     []string `json:"modes"`
	Protocols []string `json:"protocols"`
	Sources   []string `json:"sources"`
}

var builtin = []Profile{
	{"antigravity", "Antigravity App / CLI", "app-cli", []string{"direct", "gateway"}, []string{GenAI, BusinessAICode, CloudCodePA, OpenAIChat}, []string{"https://antigravity.google/docs/enterprise/", "https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings", "https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/deploy-enterprise-gateway", "https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/connect-enterprise-gateway"}},
	{"antigravity-acp", "Antigravity ACP", "acp", []string{"direct", "gateway"}, []string{GenAI, BusinessAICode, CloudCodePA}, []string{"https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings", "https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/deploy-enterprise-gateway", "https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools/connect-enterprise-gateway"}},
	{"antigravity-web", "Antigravity Web", "web", []string{"managed-egress", "gateway-bridge"}, []string{BusinessAICode, CloudCodePA, GenAI}, []string{"https://antigravity.google/docs/enterprise/", "https://docs.cloud.google.com/gemini/enterprise/docs/ai-developer-tools-settings", "https://chromeenterprise.google/policies/"}},
	{"codex", "Codex", "cli", []string{"direct", "gateway"}, []string{Responses}, []string{"https://learn.chatgpt.com/docs/config-file/config-advanced", "https://learn.chatgpt.com/docs/enterprise/connect-to-a-gateway"}},
	{"claude-code", "Claude Code", "cli", []string{"direct", "gateway", "claude-apps-gateway"}, []string{Messages, VertexAnthropic, ClaudeApps}, []string{"https://code.claude.com/docs/en/google-vertex-ai", "https://code.claude.com/docs/en/llm-gateway-connect", "https://code.claude.com/docs/en/claude-apps-gateway"}},
	{"gemini-cli", "Gemini CLI", "cli", []string{"gateway"}, []string{GenAI}, []string{"https://github.com/google-gemini/gemini-cli/blob/main/docs/get-started/configuration.md"}},
	{"claude-desktop", "Claude Desktop", "desktop", []string{"claude-apps-gateway"}, []string{ClaudeApps}, []string{"https://code.claude.com/docs/en/claude-apps-gateway"}},
}

func Profiles() []Profile                    { return defaultRegistry.Profiles() }
func FindProfile(id string) (Profile, error) { p, _, e := defaultRegistry.lookup(id); return p, e }

type TokenHelper struct {
	Command           string   `json:"command"`
	Args              []string `json:"args,omitempty"`
	TimeoutMS         int      `json:"timeout_ms,omitempty"`
	RefreshIntervalMS int      `json:"refresh_interval_ms,omitempty"`
}

type Registration struct {
	NetworkProfileRef string             `json:"network_profile_ref,omitempty"`
	GatewayServer     *GatewayServerSpec `json:"gateway_server,omitempty"`
	ID                string             `json:"id"`
	ProfileID         string             `json:"profile_id"`
	Mode              string             `json:"mode"`
	Protocol          string             `json:"protocol"`
	DestinationRef    string             `json:"destination_ref,omitempty"`
	PrincipalBinding  string             `json:"principal_binding"`
	ProjectID         string             `json:"project_id,omitempty"`
	Location          string             `json:"location,omitempty"`
	ModelID           string             `json:"model_id,omitempty"`
	AllowedModels     []string           `json:"allowed_models,omitempty"`
	FlashLiteModel    string             `json:"flash_lite_model,omitempty"`
	AuthMode          string             `json:"auth_mode"`
	CredentialEnv     string             `json:"credential_env,omitempty"`
	CredentialRef     string             `json:"credential_ref,omitempty"`
	CredentialFile    string             `json:"credential_file,omitempty"`
	TokenHelper       *TokenHelper       `json:"token_helper,omitempty"`
	Managed           bool               `json:"managed,omitempty"`
}

type Destination struct {
	ID           string   `json:"id"`
	Provider     string   `json:"provider"`
	Endpoint     string   `json:"endpoint"`
	Protocols    []string `json:"protocols"`
	ProjectID    string   `json:"project_id,omitempty"`
	Location     string   `json:"location,omitempty"`
	Availability string   `json:"availability"` // configured, unverified, unavailable
	ModelIDs     []string `json:"model_ids,omitempty"`
}
type DestinationResolver interface {
	ResolveDestination(context.Context, string, string) (Destination, error)
}
type ResolverFunc func(context.Context, string, string) (Destination, error)

func (f ResolverFunc) ResolveDestination(ctx context.Context, tenant, ref string) (Destination, error) {
	return f(ctx, tenant, ref)
}

var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
var projectPattern = regexp.MustCompile(`^(?:[a-z][a-z0-9-]{3,61}[a-z0-9]|[0-9]{6,20})$`)
var locationPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
var envPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,127}$`)

func (r Registration) Validate() error {
	p, e := FindProfile(r.ProfileID)
	if e != nil {
		return e
	}
	return r.validateProfile(p)
}
func (r Registration) validateProfile(p Profile) error {
	if !idPattern.MatchString(r.ID) || r.PrincipalBinding == "" || len(r.PrincipalBinding) > 1024 {
		return fmt.Errorf("valid registration id and principal_binding required")
	}
	if r.NetworkProfileRef != "" && !idPattern.MatchString(r.NetworkProfileRef) {
		return fmt.Errorf("invalid network profile reference")
	}
	if !slices.Contains(p.Modes, r.Mode) || !slices.Contains(p.Protocols, r.Protocol) {
		return fmt.Errorf("client profile %s does not support mode %s and protocol %s", p.ID, r.Mode, r.Protocol)
	}
	if r.Mode == "claude-apps-gateway" && r.Protocol != ClaudeApps {
		return fmt.Errorf("Claude apps gateway requires its native protocol")
	}
	if r.Mode != "claude-apps-gateway" && r.Protocol == ClaudeApps {
		return fmt.Errorf("native Claude apps protocol requires managed gateway sign-in")
	}
	if r.Mode == "direct" {
		if strings.HasPrefix(r.ProfileID, "antigravity") && r.Protocol != GenAI && r.Protocol != BusinessAICode && r.Protocol != CloudCodePA {
			return fmt.Errorf("Antigravity direct mode uses the Google GenAI client flow")
		}
		if r.DestinationRef != "" {
			return fmt.Errorf("direct mode does not select a gateway destination")
		}
		if !projectPattern.MatchString(r.ProjectID) || !locationPattern.MatchString(r.Location) {
			return fmt.Errorf("direct Google Cloud mode requires valid project_id and location")
		}
		if r.ProfileID == "antigravity-acp" && r.AuthMode == "workforce" {
			return fmt.Errorf("antigravity-acp has no interactive workforce sign-in UI in direct mode; use auth_mode adc, or use gateway mode through AIPlex")
		}
		if r.AuthMode != "adc" && !(r.ProfileID == "antigravity" && r.AuthMode == "workforce") {
			return fmt.Errorf("direct mode requires ADC or supported workforce sign-in")
		}
		if r.ProfileID == "claude-code" && r.Protocol != VertexAnthropic {
			return fmt.Errorf("direct Claude Code uses Vertex Anthropic protocol")
		}
	} else {
		if !idPattern.MatchString(r.DestinationRef) {
			return fmt.Errorf("gateway destination reference required")
		}
		if r.ProfileID == "gemini-cli" {
			switch r.AuthMode {
			case "gateway-key":
			case "token-helper":
				return fmt.Errorf("Gemini CLI has no credential helper setting, so auth_mode token-helper is not available for gemini-cli")
			default:
				return fmt.Errorf("Gemini CLI supports auth_mode gateway-key only, not %q", r.AuthMode)
			}
		}
		switch r.AuthMode {
		case "gateway-key", "token-helper", "oidc", "delegated-oauth":
		default:
			return fmt.Errorf("unsupported gateway auth_mode %q", r.AuthMode)
		}
		if r.Mode == "claude-apps-gateway" && r.AuthMode != "oidc" {
			return fmt.Errorf("Claude apps gateway requires browser OIDC sign-in")
		}
		if r.Mode == "gateway" && r.AuthMode == "oidc" {
			return fmt.Errorf("generic gateway auth_mode oidc needs an explicit supported auth adapter")
		}
		if r.ProfileID == "antigravity-web" {
			switch r.Mode {
			case "managed-egress":
				if r.AuthMode != "oidc" {
					return fmt.Errorf("antigravity-web managed-egress mode requires auth_mode oidc")
				}
			case "gateway-bridge":
				if r.AuthMode != "oidc" && r.AuthMode != "gateway-key" {
					return fmt.Errorf("antigravity-web gateway-bridge mode requires auth_mode oidc or gateway-key")
				}
			}
		} else if strings.HasPrefix(r.ProfileID, "antigravity") {
			if r.AuthMode != "gateway-key" && r.AuthMode != "delegated-oauth" {
				return fmt.Errorf("Antigravity gateway mode requires auth_mode gateway-key or delegated-oauth")
			}
			if r.AuthMode == "delegated-oauth" && (strings.TrimSpace(r.CredentialRef) == "" || len(r.CredentialRef) > 256 || strings.ContainsAny(r.CredentialRef, " \t\r\n\x00")) {
				return fmt.Errorf("Antigravity delegated-oauth requires a valid opaque credential_ref referencing an OAuth profile")
			}
		} else if r.AuthMode == "delegated-oauth" {
			return fmt.Errorf("delegated-oauth auth_mode is supported only for Antigravity gateway mode")
		}
		if r.AuthMode == "gateway-key" && (!envPattern.MatchString(r.CredentialEnv) || r.CredentialRef == "") {
			return fmt.Errorf("gateway key needs credential_env and an opaque credential_ref")
		}
		if r.AuthMode == "token-helper" {
			if e := r.validateTokenHelperClient(); e != nil {
				return e
			}
		}
	}
	if e := r.fieldEffects().refusal(); e != nil {
		return e
	}
	if r.TokenHelper != nil {
		if r.AuthMode != "token-helper" || !strings.HasPrefix(r.TokenHelper.Command, "/") || strings.ContainsAny(r.TokenHelper.Command, "\x00\r\n") || r.TokenHelper.TimeoutMS < 0 || r.TokenHelper.TimeoutMS > 30000 || r.TokenHelper.RefreshIntervalMS < 0 {
			return fmt.Errorf("token helper requires a configured absolute executable and bounded timing")
		}
		if len(r.TokenHelper.Args) > 32 {
			return fmt.Errorf("too many token helper arguments")
		}
		for _, arg := range r.TokenHelper.Args {
			if len(arg) > 2048 || strings.ContainsRune(arg, '\x00') {
				return fmt.Errorf("invalid token helper argument")
			}
		}
	}
	if r.GatewayServer != nil {
		if r.Mode != "claude-apps-gateway" {
			return fmt.Errorf("gateway server config requires native Claude apps gateway mode")
		}
		if e := r.GatewayServer.Validate(); e != nil {
			return e
		}
	}
	if r.CredentialFile != "" && (r.ProfileID != "codex" || r.Mode != "direct" || !strings.HasPrefix(r.CredentialFile, "/") || strings.ContainsAny(r.CredentialFile, "\x00\r\n")) {
		return fmt.Errorf("credential_file is supported only as an absolute Codex ADC path")
	}
	if len(r.AllowedModels) > 100 {
		return fmt.Errorf("too many models")
	}
	seen := map[string]bool{}
	for _, model := range r.AllowedModels {
		if model == "" || len(model) > 256 || strings.ContainsAny(model, "\r\n\x00") || seen[model] {
			return fmt.Errorf("invalid or duplicate model identifier")
		}
		seen[model] = true
	}
	if len(r.ModelID) > 256 || strings.ContainsAny(r.ModelID, "\r\n\x00") {
		return fmt.Errorf("invalid model identifier")
	}
	if r.FlashLiteModel != "" && !isSafeModelIdentifier(r.FlashLiteModel) {
		return fmt.Errorf("invalid flash_lite_model identifier")
	}

	return nil
}

func isSafeModelIdentifier(id string) bool {
	if id == "" || len(id) > 256 || strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if isAlphaNum {
			continue
		}
		switch c {
		case '.', '_', '-', ':', '/', '@', '+':
		default:
			return false
		}
	}
	return true
}

// validateTokenHelperClient checks that the profile can run a credential helper
// and that every helper field is one the profile renders.
func (r Registration) validateTokenHelperClient() error {
	switch r.ProfileID {
	case "codex":
		if r.CredentialRef == "" || r.TokenHelper == nil {
			return fmt.Errorf("token-helper for Codex needs token_helper and an opaque credential reference")
		}
	case "claude-code":
		// apiKeyHelper is one command line: it has no timeout or refresh
		// setting here, and the helper (not a reference) holds the credential,
		// so a field the plan could not carry is refused instead of ignored.
		if r.TokenHelper == nil {
			return fmt.Errorf("token-helper for Claude Code needs token_helper")
		}
		if r.Protocol != Messages {
			return fmt.Errorf("Claude Code runs apiKeyHelper only for the Anthropic Messages protocol")
		}
		if r.CredentialRef != "" {
			return fmt.Errorf("token-helper for Claude Code takes no credential_ref: the helper supplies the credential")
		}
		if r.TokenHelper.TimeoutMS != 0 || r.TokenHelper.RefreshIntervalMS != 0 {
			return fmt.Errorf("Claude Code's apiKeyHelper has no timeout_ms or refresh_interval_ms setting; leave them unset")
		}
	case "gemini-cli":
		return fmt.Errorf("Gemini CLI has no credential helper setting, so token-helper is not available for gemini-cli")
	default:
		return fmt.Errorf("token-helper is supported for Codex and Claude Code only")
	}
	return nil
}

type ServiceEndpoint struct {
	Host     string `json:"host"`
	Purpose  string `json:"purpose"`
	Required bool   `json:"required"`
}
type Artifact struct {
	Target        string `json:"target"`
	Format        string `json:"format"`
	MergeStrategy string `json:"merge_strategy"`
	Content       string `json:"content"`
}
type CredentialBinding struct {
	Reference   string `json:"reference"`
	Environment string `json:"environment"`
}

// TrafficCoverage describes the scope of a configuration plan. Its states are
// declarations about the generated artifacts, never a connection, inspection or
// network-enforcement attestation about a developer's installed client.
type TrafficCoverage struct {
	ModelRouting       string `json:"model_routing"`       // gateway-plan or direct-provider
	OtherTraffic       string `json:"other_traffic"`       // outside-plan
	ClientVerification string `json:"client_verification"` // not-observed or observed
	BypassEnforcement  string `json:"bypass_enforcement"`  // not-established
}

type Plan struct {
	NetworkProfileRef   string              `json:"network_profile_ref,omitempty"`
	Commands            [][]string          `json:"commands,omitempty"`
	VersionRequirements []string            `json:"version_requirements,omitempty"`
	CredentialBindings  []CredentialBinding `json:"credential_bindings,omitempty"`
	Version             string              `json:"version"`
	RegistrationID      string              `json:"registration_id"`
	ProfileID           string              `json:"profile_id"`
	SupportStatus       string              `json:"support_status"`
	Coverage            TrafficCoverage     `json:"coverage"`
	Artifacts           []Artifact          `json:"artifacts"`
	Services            []ServiceEndpoint   `json:"services"`
	PreserveHeaders     []string            `json:"preserve_headers,omitempty"`
	Warnings            []string            `json:"warnings"`
	Sources             []string            `json:"sources"`
	Verification        *Verification       `json:"verification,omitempty"`
}

func BuildPlan(ctx context.Context, tenant string, r Registration, resolver DestinationResolver) (Plan, error) {
	return defaultRegistry.BuildPlan(ctx, tenant, r, resolver)
}
func buildPlan(ctx context.Context, tenant string, r Registration, resolver DestinationResolver, profile Profile, renderer Renderer) (Plan, error) {
	if tenant == "" {
		return Plan{}, fmt.Errorf("trusted tenant required")
	}
	if e := r.validateProfile(profile); e != nil {
		return Plan{}, e
	}
	p := Plan{NetworkProfileRef: r.NetworkProfileRef, Version: "v1", RegistrationID: r.ID, ProfileID: r.ProfileID, SupportStatus: "configured-unverified", Sources: profile.Sources, Warnings: []string{"Configuration plan only; upstream model availability, IAM, billing, and installed client version require verification.", "Merge reviewed fragments into existing configuration; no workstation files or cloud resources were modified.", "This plan covers the selected model route. MCP connectivity, reported telemetry, and generated settings do not prove model routing, mandatory inspection, or prevention of direct-provider bypass."}, Coverage: TrafficCoverage{ModelRouting: "gateway-plan", OtherTraffic: "outside-plan", ClientVerification: "not-observed", BypassEnforcement: "not-established"}}
	if r.Mode == "direct" {
		p.Coverage.ModelRouting = "direct-provider"
	}
	var d Destination
	if r.Mode != "direct" {
		if resolver == nil {
			return Plan{}, fmt.Errorf("trusted destination resolver required")
		}
		var e error
		d, e = resolver.ResolveDestination(ctx, tenant, r.DestinationRef)
		if e != nil {
			return Plan{}, fmt.Errorf("resolve destination: %w", e)
		}
		if d.ID != r.DestinationRef || !protocolSupported(r, d.Protocols) {
			return Plan{}, fmt.Errorf("destination does not advertise required native protocol %s", r.Protocol)
		}
		if r.Protocol == VertexAnthropic {
			project, location := r.ProjectID, r.Location
			if project == "" {
				project = d.ProjectID
			}
			if location == "" {
				location = d.Location
			}
			if !projectPattern.MatchString(project) || !locationPattern.MatchString(location) {
				return Plan{}, fmt.Errorf("Vertex gateway requires valid configured project and location")
			}
			if (d.ProjectID != "" && project != d.ProjectID) || (d.Location != "" && location != d.Location) {
				return Plan{}, fmt.Errorf("registration cannot override the destination project or location")
			}
		}
		if !slices.Contains([]string{"", "configured", "unverified", "unavailable"}, d.Availability) {
			return Plan{}, fmt.Errorf("invalid destination availability declaration")
		}
		if d.Availability == "unavailable" {
			return Plan{}, fmt.Errorf("destination unavailable")
		}
		endpoint, e := destinationEndpoint(d.Endpoint)
		if e != nil {
			return Plan{}, e
		}
		p.Services = append(p.Services, ServiceEndpoint{endpoint.Hostname(), "gateway", true})
		if len(d.ModelIDs) > 0 {
			modelsToCheck := append(slices.Clone(r.AllowedModels), r.ModelID, r.FlashLiteModel)
			for _, model := range modelsToCheck {
				if model != "" && !slices.Contains(d.ModelIDs, model) {
					return Plan{}, fmt.Errorf("model %s not in destination declaration", model)
				}
			}
		}
		p.Warnings = append(p.Warnings, "Destination is declared but upstream availability has not been verified.")
		if d.Provider == "aiplex" {
			p.Warnings = append(p.Warnings, "Credentials for this AIPlex facade must satisfy its configured JWT or native Agent Identity verifier. Client registration does not issue opaque gateway API keys; use an accepted, refreshable bearer credential.")
		}
	}
	if e := renderer(&p, r, d); e != nil {
		return Plan{}, e
	}
	p.Warnings = append(p.Warnings, r.fieldEffects().warnings(r)...)

	if r.GatewayServer != nil {
		if strings.TrimSuffix(r.GatewayServer.PublicURL, "/") != strings.TrimSuffix(d.Endpoint, "/") {
			return Plan{}, fmt.Errorf("gateway server public_url must match registered destination")
		}
		server, e := RenderClaudeGateway(*r.GatewayServer)
		if e != nil {
			return Plan{}, e
		}
		p.Artifacts = append(p.Artifacts, server.Artifact)
		p.Commands = append(p.Commands, slices.Clone(server.Command))
		p.CredentialBindings = append(p.CredentialBindings, server.CredentialBindings...)
		p.Services = append(p.Services, server.Services...)
		p.Warnings = append(p.Warnings, server.Warnings...)
		p.Sources = append(p.Sources, server.Sources...)
	}
	if r.Mode == "direct" {
		p.Services = append(p.Services, ServiceEndpoint{"sts.googleapis.com", "external-account federation when configured", false}, ServiceEndpoint{"iamcredentials.googleapis.com", "service-account impersonation when configured", false})
	}
	return p, nil
}

// destinationEndpoint is secureEndpoint, except that a plain-HTTP loopback
// gateway (127.0.0.1, localhost or ::1) is accepted so a local development
// stack can render client configuration. Nothing leaves the machine over it.
func destinationEndpoint(raw string) (*url.URL, error) {
	if u, e := url.Parse(raw); e == nil && u.Scheme == "http" {
		switch strings.ToLower(u.Hostname()) {
		case "127.0.0.1", "localhost", "::1":
			u2 := *u
			u2.Scheme = "https"
			if _, e := secureEndpoint(u2.String()); e != nil {
				return nil, fmt.Errorf("destination requires a URL without credentials, query or fragment")
			}
			return u, nil
		}
	}
	return secureEndpoint(raw)
}

func secureEndpoint(raw string) (*url.URL, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("destination requires HTTPS URL without credentials, query or fragment")
	}
	if strings.Contains(u.EscapedPath(), "%") || path.Clean(u.Path) != u.Path && u.Path != "" {
		return nil, fmt.Errorf("destination path is not canonical")
	}

	return u, nil
}
func addJSON(p *Plan, target string, value any) {
	b, _ := json.MarshalIndent(value, "", "  ")
	p.Artifacts = append(p.Artifacts, Artifact{target, "json", "reviewed-fragment", string(b) + "\n"})
}
func q(s string) string { b, _ := json.Marshal(s); return string(b) }
func modelList(r Registration) []map[string]string {
	models := slices.Clone(r.AllowedModels)
	if r.ModelID != "" && !slices.Contains(models, r.ModelID) {
		models = append(models, r.ModelID)
	}
	if r.FlashLiteModel != "" && !slices.Contains(models, r.FlashLiteModel) {
		models = append(models, r.FlashLiteModel)
	}
	out := make([]map[string]string, 0, len(models))
	for _, m := range models {
		out = append(out, map[string]string{"modelId": m})
	}
	return out
}
func protocolSupported(r Registration, destProtocols []string) bool {
	if slices.Contains(destProtocols, r.Protocol) {
		return true
	}
	if strings.HasPrefix(r.ProfileID, "antigravity") && (r.Protocol == GenAI || r.Protocol == BusinessAICode || r.Protocol == CloudCodePA) {
		return slices.Contains(destProtocols, GenAI) || slices.Contains(destProtocols, BusinessAICode) || slices.Contains(destProtocols, CloudCodePA)
	}
	return false
}
func googleModelHost(location string) string {
	if location == "global" {
		return "aiplatform.googleapis.com"
	}
	if location == "us" || location == "eu" {
		return "aiplatform." + location + ".rep.googleapis.com"
	}
	return location + "-aiplatform.googleapis.com"
}
