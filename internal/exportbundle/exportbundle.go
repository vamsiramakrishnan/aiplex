// Package exportbundle says what a bundle written by "aiplex export" holds and
// what it leaves out. The command, its guide and a test over the API's routes
// all use these lists.
package exportbundle

// Sections are the lists of a bundle, by JSON field. A bundle has every one of
// them, empty or not, or names it in skipped_sections.
var Sections = []string{
	"network_profiles",
	"oauth_profiles",
	"model_surfaces",
	"tool_connections",
	"agent_connections",
	"client_destinations",
	"agent_bindings",
	"access_points",
	"client_registrations",
	"deployment_intents",
	"budgets",
	"model_prices",
	"contract_discounts",
	"licensed_seats",
	"access_policies",
	"hook_policies",
	"alert_webhooks",
	"role_bindings",
}

// Omission is something AIPlex stores that no bundle holds.
type Omission struct{ Name, Reason string }

// String is the entry in skipped_sections.
func (o Omission) String() string { return o.Name + ": " + o.Reason }

// Omissions are in no bundle.
var Omissions = []Omission{
	{"agents", "agent registrations and identities belong to one deployment. Register them again: aiplex agents register <client-id> --name <name>"},
	{"budget_adjustments", "overrides, granted top-ups and top-up requests. A grant imported twice would be credited twice. Read them: aiplex budgets adjustments list <budget-id>"},
	{"credentials", "secret values and people's sign-ins. The bundle holds references to secrets"},
	{"deployments", "instances, plans, approvals and delegations describe what runs now"},
	{"fleet", "rings, rollouts and enrolled devices. Read them: aiplex fleet"},
	{"licensed_rosters", "rosters synced from a seat source. Sync them again"},
	{"llm_routes", "model providers and routes apply to every tenant. Read them: aiplex llm routes"},
	{"price_mapping", "the reviewed SKU mapping of price sync. Read it with GET /api/v1/billing/price-mapping and save it with PUT in the new deployment"},
	{"organization_allocations", "one tenant's share of the organization's quota. Read it: aiplex quota organization get <tenant>"},
	{"records", "usage, audit events, quota counters, runs and batches. Copy them with the database: aiplex db migrate"},
	{"sandbox_policy", "sandbox limits of the tenant. Read it: aiplex sandboxes policy get"},
	{"sharing", "who may use a connection, skill, shared agent or memory. Imported connections stay private until they are shared again"},
	{"skills_agents_memory", "published skills, shared agents, memory, attestations and quarantines. Publish, attest and quarantine again"},
	{"tenants", "the tenant directory applies to the whole deployment. Read it: aiplex tenants list"},
	{"user_identity_providers", "apply to every tenant. Read them: aiplex identity user-providers list"},
	{"user_scopes", "apply to every tenant. Read them: aiplex agents user-scopes get <principal-id>"},
}
