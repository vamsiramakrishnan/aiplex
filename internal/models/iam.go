package models

import "time"

// IAMRole defines a named role within AIPlex with a set of default scopes
// and permissions. Roles map to groups from WIF identity providers.
type IAMRole string

const (
	RoleAdmin          IAMRole = "admin"
	RoleDeployer       IAMRole = "deployer"
	RoleViewer         IAMRole = "viewer"
	RoleFinOpsViewer   IAMRole = "finops_viewer"
	RoleBudgetAdjuster IAMRole = "budget_adjuster"
	RoleAgent          IAMRole = "agent" // for machine identities (WIF workload)
)

// RoleBinding maps an external identity group (from WIF) to an AIPlex role
// and a set of default scopes (Dimension B ceiling).
type RoleBinding struct {
	Revision    int64     `json:"revision"`
	Provider    string    `json:"provider,omitempty"` // Optional issuer restriction for this binding.
	PoolID      string    `json:"pool_id,omitempty"`  // Optional pool restriction for this binding.
	ID          string    `json:"id"`
	Group       string    `json:"group"`  // IdP group name (e.g. "aiplex-admins")
	Role        IAMRole   `json:"role"`   // AIPlex role
	Scopes      []string  `json:"scopes"` // Default Dimension B scopes for this group
	Description string    `json:"description,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	CreatedBy   string    `json:"created_by"`
}

// WIFIdentity represents a resolved identity from a WIF token.
type WIFIdentity struct {
	// VerifiedEvidence is populated only after a configured verifier accepts
	// the credential. It is not accepted from or exposed as an identity JSON field.
	VerifiedEvidence *IdentityEvidence `json:"-"`
	// GroupsKnown is true when group membership was verified from token or
	// directory claims; never accepted from untrusted JSON.
	GroupsKnown bool `json:"-"`
	// GroupsKnownOutput exposes the verified group-knowledge flag in
	// /api/v1/iam/whoami responses without trusting JSON input.
	GroupsKnownOutput *bool    `json:"groups_known,omitempty"`
	ActorID           string   `json:"actor_id,omitempty"`
	ActorSubject      string   `json:"actor_subject,omitempty"`
	AuthorizedParty   string   `json:"authorized_party,omitempty"`
	PrincipalID       string   `json:"principal_id"` // Canonical immutable identity; never an email.
	Subject           string   `json:"subject"`      // google.subject
	Email             string   `json:"email"`        // attribute.email
	DisplayName       string   `json:"display_name"` // google.display_name
	Groups            []string `json:"groups"`       // google.groups
	Domain            string   `json:"domain"`       // attribute.domain (e.g. hd claim)
	Provider          string   `json:"provider"`     // which WIF provider authenticated this user
	PoolID            string   `json:"pool_id"`      // workforce or workload pool ID
	IsWorkforce       bool     `json:"is_workforce"` // true = human user, false = machine agent
	// FederatedTenantID records the verified tenant owning the federation
	// provider or agent binding that authenticated this identity. Never
	// accepted from or serialized as untrusted JSON.
	FederatedTenantID string `json:"-"`
	// TrustedTags are cryptographically verified attribution tags extracted by
	// a configured verifier (such as Branchyard turn claims). Never populated
	// from untrusted request headers.
	TrustedTags map[string]string `json:"trusted_tags,omitempty"`
	// ReservedTagKeys lists tag keys owned by this verified identity's issuer
	// (such as Branchyard by_branch, by_turn, by_tenant). Untrusted caller
	// headers can never populate or override these keys, even when omitted from
	// the token.
	ReservedTagKeys []string `json:"-"`
	// AccessLevels carries verified BeyondCorp / Context-Aware Access levels
	// from Google Cloud IAP (google.access_levels).
	AccessLevels []string `json:"access_levels,omitempty"`
}

// PlatformPosture summarizes deployment-level storage, observability, and
// edge-identity capabilities returned by /api/v1/iam/whoami for the Console.
type PlatformPosture struct {
	StorageBackend      string `json:"storage_backend"`
	IAPEnabled          bool   `json:"iap_enabled"`
	OTelTracesExported  bool   `json:"otel_traces_exported"`
	OTelMetricsExported bool   `json:"otel_metrics_exported"`
	OTelLogsExported    bool   `json:"otel_logs_exported"`
	DevelopmentMode     bool   `json:"development_mode"`
	// RoleBindingPinsRequired is true when a group role binding without both a
	// provider and a pool ID matches nobody (several identity sources or
	// identity federation configured).
	RoleBindingPinsRequired bool `json:"role_binding_pins_required"`
}

// HasKnownGroups reports whether the identity's group membership was verified.
// When VerifiedEvidence is present, both GroupsPresent and GroupsValid are required;
// otherwise GroupsKnown or an explicit non-nil Groups slice establishes membership.
func (i *WIFIdentity) HasKnownGroups() bool {
	if i == nil {
		return false
	}
	if i.VerifiedEvidence != nil {
		return i.VerifiedEvidence.GroupsPresent && i.VerifiedEvidence.GroupsValid
	}
	return i.GroupsKnown || i.Groups != nil
}

// IdentityEvidence preserves the signed lifetime and group-view facts needed by
// controls that require bounded membership freshness. Missing evidence does not
// invalidate ordinary authentication; protected controls must fail closed or
// use an explicitly configured authoritative resolver.
type IdentityEvidence struct {
	Issuer              string
	PoolID              string
	Subject             string
	ActorSubject        string
	IssuedAt            time.Time
	ExpiresAt           time.Time
	CredentialExpiresAt time.Time
	LifetimeValid       bool
	GroupsPresent       bool
	GroupsValid         bool
	GroupsSource        string
	Groups              []string
	// GroupsObservedAt and GroupsExpiresAt bound a group view resolved from a
	// directory after authentication (zero when groups came from the token).
	// Membership snapshots never outlive them.
	GroupsObservedAt time.Time
	GroupsExpiresAt  time.Time
	// FederatedAgent records that this identity was verified through AIPlex's
	// own AgentFederation binding registry for FederatedTenant. Only populated
	// from unforgeable in-process federation evidence; never from external claims.
	FederatedAgent     bool
	FederatedTenant    string
	FederatedBindingID string
	// FederatedClientID is the agent registration's client ID the binding
	// belongs to; it equals the verified authorized party.
	FederatedClientID string
}

// ResolvedAccess is the result of resolving a WIF identity against role bindings.
// It contains the effective AIPlex roles and merged Dimension B scopes.
type ResolvedAccess struct {
	// Only verified, pinned budget_adjuster bindings contribute these grants.
	BudgetAdjustmentScopes []string         `json:"-"`
	ConfigurationRevision  int64            `json:"configuration_revision,omitempty"`
	Identity               WIFIdentity      `json:"identity"`
	Roles                  []IAMRole        `json:"roles"`
	Scopes                 []string         `json:"scopes"` // effective union, evaluated for this request
	GroupScopes            []string         `json:"group_scopes,omitempty"`
	ManualScopes           []string         `json:"manual_scopes,omitempty"`
	MatchedBindings        []string         `json:"matched_bindings,omitempty"`
	TenantID               string           `json:"tenant_id,omitempty"`
	TenantUnresolvedReason string           `json:"tenant_unresolved_reason,omitempty"`
	HomeTenant             string           `json:"home_tenant,omitempty"`
	TokenExpiresAt         *time.Time       `json:"token_expires_at,omitempty"`
	DeploymentScoped       bool             `json:"deployment_scoped"`
	TenancyMode            string           `json:"tenancy_mode,omitempty"`
	Platform               *PlatformPosture `json:"platform,omitempty"`
}

// DefaultRoleScopes defines the built-in scope patterns per role.
// These are used when a RoleBinding doesn't specify explicit scopes.
var DefaultRoleScopes = map[IAMRole][]string{
	RoleAdmin: {
		"mcp:tools:*",
		"mcp:server:*",
		"a2a:task:*",
		"a2a:agent:*",
		"llm:model:*",
		"llm:capability:*",
		"skill:invoke:*",
		"skill:bundle:*",
		"skill:*",
	},
	RoleDeployer: {
		"mcp:tools:*",
		"mcp:server:*",
		"a2a:task:*",
		"a2a:agent:*",
		"llm:model:*",
		"skill:invoke:*",
		"skill:bundle:*",
		"skill:*",
	},
	RoleViewer: {
		// Viewers can list/read but not execute — enforced at API level.
		// No tool/task/model execution scopes granted.
	},
	RoleBudgetAdjuster: {}, // Requires explicit, tenant-qualified budget grants.
	RoleFinOpsViewer:   {
		// FinOps viewers read redacted/aggregated spend and usage analytics — enforced at API level.
		// No tool/task/model execution scopes granted.
	},
	RoleAgent: {
		// Agent scopes are set per-agent at registration (Dimension A).
	},
}
