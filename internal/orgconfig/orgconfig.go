// Package orgconfig defines the declarative multi-tenant organization blueprint
// (`version: aiplex.org/v1`) that configures AIPlex tenants, domain mappings,
// federation posture, and multi-tenant Branchyard server/project configurations
// from one reviewed source of truth.
package orgconfig

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentfederation"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

// SchemaVersion is the supported declarative organization blueprint version.
const SchemaVersion = "aiplex.org/v1"

// DefaultBranchyardTagKeys are the verified and attribution tag keys used by
// Branchyard turns and Straitjacket runs.
var DefaultBranchyardTagKeys = []string{
	"by_branch",
	"by_turn",
	"by_harness",
	"by_dag",
	"by_skill_set",
	"by_skills",
	"sj_run",
}

// Manifest is the top-level multi-tenant organization configuration.
type Manifest struct {
	Version      string       `json:"version" yaml:"version"`
	Organization Organization `json:"organization" yaml:"organization"`
	Tenants      []Tenant     `json:"tenants" yaml:"tenants"`
}

// Organization holds deployment-wide settings shared across tenants.
type Organization struct {
	Name                  string             `json:"name" yaml:"name"`
	AIPlexURL             string             `json:"aiplex_url" yaml:"aiplex_url"`
	Audience              string             `json:"audience,omitempty" yaml:"audience,omitempty"`
	DefaultTagKeysAllowed []string           `json:"default_tag_keys_allowed,omitempty" yaml:"default_tag_keys_allowed,omitempty"`
	Branchyard            *BranchyardOrgSpec `json:"branchyard,omitempty" yaml:"branchyard,omitempty"`
}

// BranchyardOrgSpec defines the shared multi-tenant Branchyard server topology.
type BranchyardOrgSpec struct {
	ServerURL       string   `json:"server_url" yaml:"server_url"`
	Listen          string   `json:"listen,omitempty" yaml:"listen,omitempty"`
	Database        string   `json:"database,omitempty" yaml:"database,omitempty"`
	AllowProviders  []string `json:"allow_providers,omitempty" yaml:"allow_providers,omitempty"`
	AllowDelegation bool     `json:"allow_delegation,omitempty" yaml:"allow_delegation,omitempty"`
	Telemetry       bool     `json:"telemetry,omitempty" yaml:"telemetry,omitempty"`
}

// Tenant declares one AIPlex tenant, its access points, and its optional
// federated Branchyard tenant configuration.
type Tenant struct {
	ID               string                `json:"id" yaml:"id"`
	DisplayName      string                `json:"display_name,omitempty" yaml:"display_name,omitempty"`
	Description      string                `json:"description,omitempty" yaml:"description,omitempty"`
	Status           string                `json:"status,omitempty" yaml:"status,omitempty"`
	IsolationTier    string                `json:"isolation_tier,omitempty" yaml:"isolation_tier,omitempty"`
	AllowedDomains   []string              `json:"allowed_domains,omitempty" yaml:"allowed_domains,omitempty"`
	DefaultBudgetUSD string                `json:"default_budget_usd,omitempty" yaml:"default_budget_usd,omitempty"`
	ContactEmail     string                `json:"contact_email,omitempty" yaml:"contact_email,omitempty"`
	Tags             map[string]string     `json:"tags,omitempty" yaml:"tags,omitempty"`
	AccessPoints     []AccessPointSpec     `json:"access_points,omitempty" yaml:"access_points,omitempty"`
	AccessPolicies   []accesspolicy.Policy `json:"access_policies,omitempty" yaml:"access_policies,omitempty"`
	Branchyard       *BranchyardTenantSpec `json:"branchyard,omitempty" yaml:"branchyard,omitempty"`
}

// AccessPointSpec declares an access point and the model routes it serves.
type AccessPointSpec struct {
	ID     string      `json:"id" yaml:"id"`
	Models []ModelSpec `json:"models,omitempty" yaml:"models,omitempty"`
	Tools  []string    `json:"tools,omitempty" yaml:"tools,omitempty"`
}

// ModelSpec declares one model served by an access point and the Branchyard wire API it speaks.
type ModelSpec struct {
	Name string `json:"name" yaml:"name"`
	API  string `json:"api" yaml:"api"`
}

// BranchyardTenantSpec binds an AIPlex tenant to a Branchyard tenant on the
// organization's multi-tenant Branchyard server.
type BranchyardTenantSpec struct {
	Tenant        string            `json:"tenant,omitempty" yaml:"tenant,omitempty"`
	AgentID       string            `json:"agent_id,omitempty" yaml:"agent_id,omitempty"`
	AccessPoint   string            `json:"access_point,omitempty" yaml:"access_point,omitempty"`
	ServerURL     string            `json:"server_url,omitempty" yaml:"server_url,omitempty"`
	Repos         []string          `json:"repos,omitempty" yaml:"repos,omitempty"`
	MaxRunning    *int              `json:"max_running,omitempty" yaml:"max_running,omitempty"`
	MaxBranches   *int              `json:"max_branches,omitempty" yaml:"max_branches,omitempty"`
	MaxCostUSD    *float64          `json:"max_cost_usd,omitempty" yaml:"max_cost_usd,omitempty"`
	Skills        *SkillsPolicySpec `json:"skills,omitempty" yaml:"skills,omitempty"`
	Telemetry     *bool             `json:"telemetry,omitempty" yaml:"telemetry,omitempty"`
}

// SkillsPolicySpec mirrors Branchyard's [skills] trust gate configuration.
type SkillsPolicySpec struct {
	MinTrustTier          string `json:"min_trust_tier,omitempty" yaml:"min_trust_tier,omitempty"`
	MinVerifiedUses       *int   `json:"min_verified_uses,omitempty" yaml:"min_verified_uses,omitempty"`
	MinDistinctPrincipals *int   `json:"min_distinct_principals,omitempty" yaml:"min_distinct_principals,omitempty"`
	RequireAttested       bool   `json:"require_attested,omitempty" yaml:"require_attested,omitempty"`
}

var validBranchyardAPIs = map[string]bool{
	"anthropic":             true,
	"openai":                true,
	"genai":                 true,
	"google-businessaicode": true,
}

var validTrustTiers = map[string]bool{
	"unverified": true,
	"emerging":   true,
	"trusted":    true,
	"verified":   true,
}

var apiOrder = []string{"anthropic", "openai", "genai", "google-businessaicode"}

// ToTenantSpec converts a manifest Tenant into a validated tenants.Spec.
func (t Tenant) ToTenantSpec() tenants.Spec {
	return tenants.Spec{
		ID:               t.ID,
		DisplayName:      t.DisplayName,
		Description:      t.Description,
		Status:           t.Status,
		IsolationTier:    t.IsolationTier,
		AllowedDomains:   append([]string(nil), t.AllowedDomains...),
		DefaultBudgetUSD: t.DefaultBudgetUSD,
		ContactEmail:     t.ContactEmail,
		Tags:             t.Tags,
	}
}

// EffectiveAudience returns the federation audience used for Branchyard turn tokens.
func (m *Manifest) EffectiveAudience() string {
	if m == nil {
		return ""
	}
	if aud := strings.TrimSpace(m.Organization.Audience); aud != "" {
		return aud
	}
	return strings.TrimRight(strings.TrimSpace(m.Organization.AIPlexURL), "/")
}

// EffectiveTagKeys returns the configured tag allowlist, defaulting to DefaultBranchyardTagKeys.
func (m *Manifest) EffectiveTagKeys() []string {
	if m != nil && len(m.Organization.DefaultTagKeysAllowed) > 0 {
		return append([]string(nil), m.Organization.DefaultTagKeysAllowed...)
	}
	return append([]string(nil), DefaultBranchyardTagKeys...)
}

// EffectiveBranchyardTenant resolves the Branchyard tenant name for a manifest tenant.
func (t Tenant) EffectiveBranchyardTenant() string {
	if t.Branchyard != nil && strings.TrimSpace(t.Branchyard.Tenant) != "" {
		return strings.TrimSpace(t.Branchyard.Tenant)
	}
	return strings.TrimSpace(t.ID)
}

// EffectiveBranchyardAgentID resolves the AIPlex agent client ID for a Branchyard tenant.
func (t Tenant) EffectiveBranchyardAgentID() string {
	if t.Branchyard != nil && strings.TrimSpace(t.Branchyard.AgentID) != "" {
		return strings.TrimSpace(t.Branchyard.AgentID)
	}
	return t.EffectiveBranchyardTenant() + "-branchyard"
}

// EffectiveBranchyardServerURL resolves the Branchyard server issuer URL for a tenant.
func (m *Manifest) EffectiveBranchyardServerURL(t Tenant) string {
	if t.Branchyard != nil && strings.TrimSpace(t.Branchyard.ServerURL) != "" {
		return strings.TrimRight(strings.TrimSpace(t.Branchyard.ServerURL), "/")
	}
	if m.Organization.Branchyard != nil {
		return strings.TrimRight(strings.TrimSpace(m.Organization.Branchyard.ServerURL), "/")
	}
	return ""
}

// EffectiveAccessPoint selects the access point bound to a tenant's Branchyard config.
func (t Tenant) EffectiveAccessPoint() *AccessPointSpec {
	if len(t.AccessPoints) == 0 {
		return nil
	}
	want := ""
	if t.Branchyard != nil {
		want = strings.TrimSpace(t.Branchyard.AccessPoint)
	}
	if want == "" {
		return &t.AccessPoints[0]
	}
	for i := range t.AccessPoints {
		if t.AccessPoints[i].ID == want {
			return &t.AccessPoints[i]
		}
	}
	return nil
}

// Validate checks the entire organization manifest fail-closed and returns every problem found.
func Validate(m *Manifest) []string {
	var problems []string
	if m == nil {
		return []string{"manifest is empty"}
	}
	if strings.TrimSpace(m.Version) != SchemaVersion {
		problems = append(problems, fmt.Sprintf("version must be %q (got %q)", SchemaVersion, m.Version))
	}
	if strings.TrimSpace(m.Organization.Name) == "" {
		problems = append(problems, "organization.name is required")
	}
	if err := validateHTTPOrigin(m.Organization.AIPlexURL, "organization.aiplex_url"); err != nil {
		problems = append(problems, err.Error())
	}
	if m.Organization.Branchyard != nil && strings.TrimSpace(m.Organization.Branchyard.ServerURL) != "" {
		if err := validateHTTPOrigin(m.Organization.Branchyard.ServerURL, "organization.branchyard.server_url"); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if len(m.Tenants) == 0 {
		problems = append(problems, "tenants must list at least one tenant")
		return problems
	}

	seenTenants := map[string]bool{}
	seenDomains := map[string]string{}
	seenByBindings := map[string]string{}
	seenAgents := map[string]string{}

	for i, t := range m.Tenants {
		prefix := fmt.Sprintf("tenants[%d]", i)
		spec := t.ToTenantSpec()
		if err := spec.Validate(); err != nil {
			problems = append(problems, fmt.Sprintf("%s (%q): %v", prefix, t.ID, err))
			continue
		}
		if seenTenants[spec.ID] {
			problems = append(problems, fmt.Sprintf("%s: duplicate tenant id %q", prefix, spec.ID))
		}
		seenTenants[spec.ID] = true

		for _, domain := range spec.AllowedDomains {
			if prev, exists := seenDomains[domain]; exists && prev != spec.ID {
				problems = append(problems, fmt.Sprintf("%s (%s): allowed_domain %q is already assigned to tenant %q (ambiguous domain-to-tenant mapping)", prefix, spec.ID, domain, prev))
			}
			seenDomains[domain] = spec.ID
		}

		seenAP := map[string]bool{}
		for j, ap := range t.AccessPoints {
			apPrefix := fmt.Sprintf("%s (%s).access_points[%d]", prefix, spec.ID, j)
			apID := strings.TrimSpace(ap.ID)
			if apID == "" || strings.ContainsAny(apID, " /\\*?@:") {
				problems = append(problems, fmt.Sprintf("%s: invalid access point id %q", apPrefix, ap.ID))
			} else if seenAP[apID] {
				problems = append(problems, fmt.Sprintf("%s: duplicate access point id %q", apPrefix, apID))
			}
			seenAP[apID] = true
			for k, model := range ap.Models {
				if strings.TrimSpace(model.Name) == "" || strings.ContainsAny(model.Name, "*?") {
					problems = append(problems, fmt.Sprintf("%s.models[%d]: invalid model name %q", apPrefix, k, model.Name))
				}
				if !validBranchyardAPIs[model.API] {
					problems = append(problems, fmt.Sprintf("%s.models[%d]: unsupported Branchyard wire api %q (expected anthropic, openai, genai, or google-businessaicode)", apPrefix, k, model.API))
				}
			}
		}

		seenPolicies := map[string]bool{}
		for j, pol := range t.AccessPolicies {
			polPrefix := fmt.Sprintf("%s (%s).access_policies[%d]", prefix, spec.ID, j)
			if strings.TrimSpace(pol.ID) == "" {
				problems = append(problems, fmt.Sprintf("%s: policy id is required", polPrefix))
			} else if seenPolicies[pol.ID] {
				problems = append(problems, fmt.Sprintf("%s: duplicate policy id %q", polPrefix, pol.ID))
			} else {
				seenPolicies[pol.ID] = true
			}
			if _, err := accesspolicy.CompilePolicy(pol); err != nil {
				problems = append(problems, fmt.Sprintf("%s (%s): %v", polPrefix, pol.ID, err))
			}
			if pol.Scope.Kind == accesspolicy.ScopeAccessPoint && len(t.AccessPoints) > 0 && !seenAP[pol.Scope.ID] {
				problems = append(problems, fmt.Sprintf("%s (%s): scope.id %q is not declared in tenant's access_points", polPrefix, pol.ID, pol.Scope.ID))
			}
		}

		if t.Branchyard != nil {
			byPrefix := fmt.Sprintf("%s (%s).branchyard", prefix, spec.ID)
			byTenant := t.EffectiveBranchyardTenant()
			if !agentfederation.ValidBranchyardTenant(byTenant) {
				problems = append(problems, fmt.Sprintf("%s.tenant %q is not a valid federated Branchyard tenant name", byPrefix, byTenant))
			}
			serverURL := m.EffectiveBranchyardServerURL(t)
			if serverURL == "" {
				problems = append(problems, fmt.Sprintf("%s: server_url is required (set here or on organization.branchyard.server_url)", byPrefix))
			} else if err := validateHTTPOrigin(serverURL, byPrefix+".server_url"); err != nil {
				problems = append(problems, err.Error())
			} else {
				bindKey := serverURL + "\x00" + byTenant
				if prev, exists := seenByBindings[bindKey]; exists {
					problems = append(problems, fmt.Sprintf("%s: Branchyard (server=%s, tenant=%s) is already bound to AIPlex tenant %q (federated bindings must be unique across tenants)", byPrefix, serverURL, byTenant, prev))
				}
				seenByBindings[bindKey] = spec.ID
			}
			agentID := t.EffectiveBranchyardAgentID()
			if prev, exists := seenAgents[agentID]; exists {
				problems = append(problems, fmt.Sprintf("%s.agent_id %q is already used by tenant %q", byPrefix, agentID, prev))
			}
			seenAgents[agentID] = spec.ID
			if t.Branchyard.AccessPoint != "" && !seenAP[t.Branchyard.AccessPoint] {
				problems = append(problems, fmt.Sprintf("%s.access_point %q is not declared in tenant's access_points", byPrefix, t.Branchyard.AccessPoint))
			}
			if ap := t.EffectiveAccessPoint(); ap == nil || len(ap.Models) == 0 {
				problems = append(problems, fmt.Sprintf("%s: tenant must declare an access_point with at least one model to render Branchyard routes", byPrefix))
			}
			if t.Branchyard.Skills != nil {
				tier := strings.TrimSpace(t.Branchyard.Skills.MinTrustTier)
				if tier != "" && !validTrustTiers[tier] {
					problems = append(problems, fmt.Sprintf("%s.skills.min_trust_tier %q must be unverified, emerging, trusted, or verified", byPrefix, tier))
				}
			}
		}
	}

	return problems
}

func validateHTTPOrigin(raw, field string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("%s is required", field)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return fmt.Errorf("%s must be a clean http(s)://host[:port] URL (got %q)", field, raw)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("%s must not include a path (got %q)", field, raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%s must not include a query or fragment (got %q)", field, raw)
	}
	return nil
}

// DomainTenantMap renders the deterministic AIPLEX_DOMAIN_TENANT_MAP value
// derived from tenants[*].allowed_domains.
func DomainTenantMap(m *Manifest) string {
	type pair struct{ domain, tenant string }
	var pairs []pair
	for _, t := range m.Tenants {
		for _, d := range t.AllowedDomains {
			pairs = append(pairs, pair{domain: strings.ToLower(strings.TrimSpace(d)), tenant: t.ID})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].domain != pairs[j].domain {
			return pairs[i].domain < pairs[j].domain
		}
		return pairs[i].tenant < pairs[j].tenant
	})
	parts := make([]string, 0, len(pairs))
	for _, p := range pairs {
		parts = append(parts, p.domain+"="+p.tenant)
	}
	return strings.Join(parts, ",")
}

// RenderedBranchyard bundles the multi-tenant files generated from an org manifest.
type RenderedBranchyard struct {
	ServerJSON   []byte
	AIPlexEnvSH  string
	TenantTOMLs  map[string]string
	SetupScript  string
}

// RenderBranchyard produces a multi-tenant Branchyard server.json (using
// per-tenant `models` with `auth = "turn-token"` and per-tenant `skills` trust
// policies), per-tenant developer branchyard.toml templates, and the companion
// AIPlex multi-tenant environment and federation bootstrap commands.
func RenderBranchyard(m *Manifest) (*RenderedBranchyard, error) {
	if problems := Validate(m); len(problems) > 0 {
		return nil, fmt.Errorf("invalid org manifest: %s", strings.Join(problems, "; "))
	}
	baseURL := strings.TrimRight(strings.TrimSpace(m.Organization.AIPlexURL), "/")
	audience := m.EffectiveAudience()

	listen := "0.0.0.0:8421"
	var serverURL, database string
	var allowProviders []string
	allowDelegation := false
	orgTelemetry := true
	if m.Organization.Branchyard != nil {
		if m.Organization.Branchyard.Listen != "" {
			listen = m.Organization.Branchyard.Listen
		}
		serverURL = strings.TrimRight(strings.TrimSpace(m.Organization.Branchyard.ServerURL), "/")
		database = strings.TrimSpace(m.Organization.Branchyard.Database)
		allowProviders = append([]string(nil), m.Organization.Branchyard.AllowProviders...)
		allowDelegation = m.Organization.Branchyard.AllowDelegation
		orgTelemetry = m.Organization.Branchyard.Telemetry
	}

	serverCfg := map[string]any{
		"listen":           listen,
		"allow_delegation": allowDelegation,
	}
	if serverURL != "" {
		serverCfg["public_url"] = serverURL
	}
	if database != "" {
		serverCfg["database"] = database
	}
	if len(allowProviders) > 0 {
		serverCfg["allow_providers"] = allowProviders
	}

	repos := map[string]string{}
	tenantPolicies := map[string]any{}
	tenantTOMLs := map[string]string{}
	var setupLines []string
	setupLines = append(setupLines,
		"#!/usr/bin/env bash",
		"set -euo pipefail",
		"# Bootstrap multi-tenant AIPlex federation for Branchyard.",
		"# Run each tenant block with a verified admin token for that AIPlex tenant.",
		"",
	)

	for _, t := range m.Tenants {
		if t.Branchyard == nil {
			continue
		}
		ap := t.EffectiveAccessPoint()
		if ap == nil {
			continue
		}
		byTenant := t.EffectiveBranchyardTenant()
		agentID := t.EffectiveBranchyardAgentID()
		tServerURL := m.EffectiveBranchyardServerURL(t)
		telemetry := orgTelemetry
		if t.Branchyard.Telemetry != nil {
			telemetry = *t.Branchyard.Telemetry
		}

		for _, r := range t.Branchyard.Repos {
			if _, ok := repos[r]; !ok {
				repos[r] = "/srv/repos/" + r
			}
		}

		// Build per-tenant models config for server.json (auth = "turn-token").
		apURL := baseURL + "/ap/" + ap.ID
		backends, routes, firstBackend := buildServerModels(ap.ID, apURL, audience, ap.Models)
		modelsMap := map[string]any{
			"allow":    []string{"*"},
			"backends": backends,
			"routes":   routes,
		}
		if telemetry && firstBackend != "" {
			modelsMap["telemetry"] = map[string]any{
				"backend":  firstBackend,
				"protocol": "http/protobuf",
			}
		}

		policy := map[string]any{
			"models": modelsMap,
		}
		if len(t.Branchyard.Repos) > 0 {
			policy["repos"] = t.Branchyard.Repos
		}
		if t.Branchyard.MaxRunning != nil {
			policy["max_running"] = *t.Branchyard.MaxRunning
		}
		if t.Branchyard.MaxBranches != nil {
			policy["max_branches"] = *t.Branchyard.MaxBranches
		}
		if t.Branchyard.MaxCostUSD != nil {
			policy["max_cost_usd"] = *t.Branchyard.MaxCostUSD
		}
		if t.Branchyard.Skills != nil || firstBackend != "" {
			skillsMap := map[string]any{}
			if firstBackend != "" {
				skillsMap["backend"] = firstBackend
			}
			if t.Branchyard.Skills != nil {
				if t.Branchyard.Skills.MinTrustTier != "" {
					skillsMap["min_trust_tier"] = t.Branchyard.Skills.MinTrustTier
				}
				if t.Branchyard.Skills.MinVerifiedUses != nil {
					skillsMap["min_verified_uses"] = *t.Branchyard.Skills.MinVerifiedUses
				}
				if t.Branchyard.Skills.MinDistinctPrincipals != nil {
					skillsMap["min_distinct_principals"] = *t.Branchyard.Skills.MinDistinctPrincipals
				}
				if t.Branchyard.Skills.RequireAttested {
					skillsMap["require_attested"] = true
				}
			}
			policy["skills"] = skillsMap
		}
		tenantPolicies[byTenant] = policy

		// Render developer branchyard.toml template (token-proxy + telemetry + skills).
		tenantTOMLs[t.ID] = renderDeveloperTOML(t, ap, apURL, telemetry)

		// Emit exact AIPlex commands to bind this tenant's Branchyard agent.
		setupLines = append(setupLines,
			fmt.Sprintf("# --- Tenant: %s (Branchyard tenant: %s) ---", t.ID, byTenant),
			fmt.Sprintf("aiplex agents register %s --name %q", agentID, "Branchyard: "+byTenant),
			fmt.Sprintf("aiplex agents identity bind %s branchyard --preset branchyard \\", agentID),
			fmt.Sprintf("  --input server=%s \\", tServerURL),
			fmt.Sprintf("  --input tenant=%s \\", byTenant),
			fmt.Sprintf("  --input audience=%s", audience),
			fmt.Sprintf("aiplex agents identity plan %s branchyard", agentID),
			"",
		)
	}

	serverCfg["repos"] = repos
	serverCfg["tenants"] = tenantPolicies
	serverBytes, err := json.MarshalIndent(serverCfg, "", "  ")
	if err != nil {
		return nil, err
	}
	serverBytes = append(serverBytes, '\n')

	var envLines []string
	envLines = append(envLines,
		"# Multi-tenant AIPlex server environment (non-secret configuration)",
		fmt.Sprintf("export AIPLEX_PUBLIC_URL=%q", baseURL),
		"export AIPLEX_REQUIRE_REGISTERED_TENANT=true",
		"export AIPLEX_AGENT_FEDERATION=multi-tenant",
		"export AIPLEX_USER_FEDERATION=multi-tenant",
		fmt.Sprintf("export AIPLEX_AGENT_FEDERATION_AUDIENCE=%q", audience),
		fmt.Sprintf("export AIPLEX_TAG_KEYS_ALLOWED=%q", strings.Join(m.EffectiveTagKeys(), ",")),
	)
	if domMap := DomainTenantMap(m); domMap != "" {
		envLines = append(envLines, fmt.Sprintf("export AIPLEX_DOMAIN_TENANT_MAP=%q", domMap))
	}

	return &RenderedBranchyard{
		ServerJSON:  serverBytes,
		AIPlexEnvSH: strings.Join(envLines, "\n") + "\n",
		TenantTOMLs: tenantTOMLs,
		SetupScript: strings.Join(setupLines, "\n"),
	}, nil
}

func buildServerModels(apID, apURL, audience string, models []ModelSpec) (map[string]any, []map[string]any, string) {
	have := map[string]bool{}
	for _, model := range models {
		have[model.API] = true
	}
	backends := map[string]any{}
	firstBackend := ""
	for _, api := range apiOrder {
		if !have[api] {
			continue
		}
		name := "aiplex-" + apID + "-" + api
		if firstBackend == "" {
			firstBackend = name
		}
		backends[name] = map[string]any{
			"api":           api,
			"url":           apURL,
			"auth":          "turn-token",
			"audience":      audience,
			"control_plane": "aiplex",
		}
	}
	routes := make([]map[string]any, 0, len(models))
	for _, model := range models {
		routes = append(routes, map[string]any{
			"model":    model.Name,
			"backends": []string{"aiplex-" + apID + "-" + model.API},
		})
	}
	return backends, routes, firstBackend
}

func renderDeveloperTOML(t Tenant, ap *AccessPointSpec, apURL string, telemetry bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Branchyard project configuration for AIPlex tenant %q (access point %q)\n", t.ID, ap.ID)
	b.WriteString("# Generated by `aiplex org render-branchyard`.\n\n")
	b.WriteString("[models]\nallow = [\"*\"]\n\n")
	have := map[string]bool{}
	for _, m := range ap.Models {
		have[m.API] = true
	}
	firstBackend := ""
	for _, api := range apiOrder {
		if !have[api] {
			continue
		}
		name := "aiplex-" + ap.ID + "-" + api
		if firstBackend == "" {
			firstBackend = name
		}
		fmt.Fprintf(&b, "[models.backends.%s]\n", name)
		fmt.Fprintf(&b, "api = %q\n", api)
		fmt.Fprintf(&b, "url = %q\n", apURL)
		b.WriteString("auth = \"token-proxy\"\n")
		fmt.Fprintf(&b, "token_proxy = { access_point = %q }\n", ap.ID)
		b.WriteString("control_plane = \"aiplex\"\n\n")
	}
	if telemetry && firstBackend != "" {
		b.WriteString("[models.telemetry]\n")
		fmt.Fprintf(&b, "backend = %q\n", firstBackend)
		b.WriteString("protocol = \"http/protobuf\"\n\n")
	}
	for _, m := range ap.Models {
		b.WriteString("[[models.routes]]\n")
		fmt.Fprintf(&b, "model = %q\n", m.Name)
		fmt.Fprintf(&b, "backends = [%q]\n\n", "aiplex-"+ap.ID+"-"+m.API)
	}
	if firstBackend != "" {
		b.WriteString("[skills]\n")
		fmt.Fprintf(&b, "backend = %q\n", firstBackend)
		if t.Branchyard != nil && t.Branchyard.Skills != nil {
			if t.Branchyard.Skills.MinTrustTier != "" {
				fmt.Fprintf(&b, "min_trust_tier = %q\n", t.Branchyard.Skills.MinTrustTier)
			}
			if t.Branchyard.Skills.MinVerifiedUses != nil {
				fmt.Fprintf(&b, "min_verified_uses = %d\n", *t.Branchyard.Skills.MinVerifiedUses)
			}
			if t.Branchyard.Skills.MinDistinctPrincipals != nil {
				fmt.Fprintf(&b, "min_distinct_principals = %d\n", *t.Branchyard.Skills.MinDistinctPrincipals)
			}
			if t.Branchyard.Skills.RequireAttested {
				b.WriteString("require_attested = true\n")
			}
		}
	}
	return b.String()
}

// StarterYAML returns a clean, commented multi-tenant aiplex.org/v1 starter manifest.
func StarterYAML(orgName, aiplexURL, branchyardURL string) string {
	if strings.TrimSpace(orgName) == "" {
		orgName = "acme"
	}
	if strings.TrimSpace(aiplexURL) == "" {
		aiplexURL = "https://aiplex.example.com"
	}
	if strings.TrimSpace(branchyardURL) == "" {
		branchyardURL = "https://branchyard.example.com"
	}
	return fmt.Sprintf(`version: %s
organization:
  name: %s
  aiplex_url: %s
  default_tag_keys_allowed:
    - by_branch
    - by_turn
    - by_harness
    - by_dag
    - by_skill_set
    - by_skills
    - sj_run
  branchyard:
    server_url: %s
    listen: 0.0.0.0:8421
    telemetry: true
tenants:
  - id: platform
    display_name: Platform Engineering
    status: active
    isolation_tier: shared
    allowed_domains:
      - platform.example.com
    default_budget_usd: "500"
    access_points:
      - id: platform-ide
        models:
          - name: claude-sonnet-4-5
            api: anthropic
          - name: gpt-5
            api: openai
          - name: gemini-2.5-pro
            api: genai
    branchyard:
      tenant: platform
      agent_id: platform-branchyard
      repos:
        - core-platform
      max_running: 8
      max_branches: 40
      max_cost_usd: 250
      skills:
        min_trust_tier: trusted
        require_attested: true
  - id: product
    display_name: Product Engineering
    status: active
    isolation_tier: shared
    allowed_domains:
      - product.example.com
    default_budget_usd: "1000"
    access_points:
      - id: product-ide
        models:
          - name: claude-sonnet-4-5
            api: anthropic
          - name: gemini-2.5-pro
            api: genai
    branchyard:
      tenant: product
      agent_id: product-branchyard
      repos:
        - web-app
      max_running: 12
      max_branches: 60
      max_cost_usd: 500
      skills:
        min_trust_tier: emerging
`, SchemaVersion, orgName, strings.TrimRight(aiplexURL, "/"), strings.TrimRight(branchyardURL, "/"))
}
