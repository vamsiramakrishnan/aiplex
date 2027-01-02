package apiserver

import (
	"errors"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
)

// Route authorization, by mounted pattern. Anything not listed here is
// RouteOperator (admin or deployer) and deployment-wide, so a new route is
// closed to ordinary callers and to other tenants until it is classified.
//
// Ordinary verified callers (no role, viewer, agent) may reach only what they
// need to use the product: their own identity, the access points that admit
// them, their own usage and quota attempts, the invocation routes (which check
// per-action grants) and static product metadata.
var routeRules = func() []api.RouteRule {
	var (
		get    = []string{http.MethodGet}
		post   = []string{http.MethodPost}
		writes = []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	)
	tenantRule := func(methods []string, pattern string, access api.RouteAccess) api.RouteRule {
		return api.RouteRule{Methods: methods, Pattern: pattern, Access: access, TenantScoped: true}
	}
	budgetRule := func(methods []string, pattern string, access api.RouteAccess) api.RouteRule {
		rule := tenantRule(methods, pattern, access)
		rule.AllowBudgetAdjuster = true
		return rule
	}
	tenantPrefix := func(methods []string, prefix string, access api.RouteAccess) api.RouteRule {
		return api.RouteRule{Methods: methods, Pattern: prefix, Prefix: true, Access: access, TenantScoped: true}
	}
	globalRule := func(methods []string, pattern string, access api.RouteAccess) api.RouteRule {
		return api.RouteRule{Methods: methods, Pattern: pattern, Access: access}
	}
	gateway := func(rule api.RouteRule) api.RouteRule {
		rule.Gateway = true
		return rule
	}
	return []api.RouteRule{
		// Process health and login redirect.
		tenantRule(get, "/healthz", api.RoutePublic),
		tenantRule(get, "/readyz", api.RoutePublic),
		tenantRule(get, "/auth/login", api.RoutePublic),
		// RFC 9728 protected-resource metadata and client ID metadata documents.
		tenantPrefix(get, "/.well-known/oauth-protected-resource/", api.RoutePublic),
		gateway(tenantPrefix(get, "/ap/{apid}/.well-known/oauth-protected-resource", api.RoutePublic)),
		tenantPrefix(nil, "/mcp/client-metadata/", api.RoutePublic),

		// Envoy HTTP ext_authz forwards the caller's identity credential. This
		// authenticates identity only; the suffix never grants execution access.
		gateway(tenantRule(nil, api.EnvoyAuthorizationPath, api.RouteAuthenticated)),
		gateway(tenantRule(nil, api.EnvoyAuthorizationPath+"/*", api.RouteAuthenticated)),
		// Shared-secret callbacks; each route group carries its own BearerToken guard.
		tenantRule(post, "/auth/token-hook", api.RouteInternal),
		gateway(tenantPrefix(post, "/internal/", api.RouteInternal)),
		// Prometheus scrape: the AIPLEX_METRICS_TOKEN bearer secret (503 when
		// unset), so an in-cluster scraper needs no AIPlex identity. Metrics
		// carry no principal, request or trace identifiers.
		tenantRule(get, "/metrics", api.RouteInternal),

		// Access points: the handler admits by caller kind and subjects.
		gateway(tenantPrefix(nil, "/ap/{apid}/", api.RouteAuthenticated)),

		// Console live updates: operators only, but every open tab holds its
		// stream, so it must not take an admin slot.
		gateway(globalRule(get, "/events/stream", api.RouteOperator)),

		// Hydra consent: the handler binds the consent subject to the caller.
		tenantRule([]string{http.MethodGet, http.MethodPost}, "/auth/consent", api.RouteAuthenticated),
		globalRule(nil, "/auth/users/{userId}/scopes", api.RouteAdmin),

		// Self-service reads and static product metadata.
		tenantRule(get, "/api/v1/iam/whoami", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/iam/roles", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/tenant", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/alerts/event-types", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/integrations/mdm/catalog", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/modules", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/inspection/preview", api.RouteOperator),
		tenantRule(get, "/api/v1/inspection/routes", api.RouteOperator),
		tenantRule(get, "/api/v1/inspection/coverage", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/modules/capabilities", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/agents/identity-presets", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/identity/user-provider-presets", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/mcp/auth-types", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/llm/operations", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/clients/profiles", api.RouteAuthenticated),
		// Access points: operators see the resource; others only the access
		// points that admit them, without subject lists (handler view).
		tenantRule(get, "/api/v1/access-points", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/access-points/{id}", api.RouteAuthenticated),
		tenantRule([]string{http.MethodPut, http.MethodDelete}, "/api/v1/access-points/{id}", api.RouteAdmin),
		tenantRule(post, "/api/v1/access-points/{id}/quota-plan", api.RouteAdmin),
		// Routing state (breakers, recent outcomes) names backends: operators
		// only. Purging the response cache: admins.
		tenantRule(get, "/api/v1/access-points/{id}/routing", api.RouteOperator),
		tenantRule(post, "/api/v1/access-points/{id}/simulate", api.RouteAdmin),
		tenantRule(post, "/api/v1/access-points/{id}/cache/purge", api.RouteAdmin),
		// The page behind a join link: static text, the same for everybody.
		tenantRule(get, "/join", api.RoutePublic),
		tenantRule(get, "/join/{id}", api.RoutePublic),
		// Public IdentityPlex login discovery metadata.
		tenantRule(get, "/.well-known/aiplex-auth", api.RoutePublic),

		// IdentityPlex delegated OAuth profile admin + self-service authorization/session flows.
		tenantRule(get, "/api/v1/identity/oauth-profiles", api.RouteOperator),
		tenantRule(get, "/api/v1/identity/oauth-profiles/{id}", api.RouteOperator),
		tenantRule([]string{http.MethodPut, http.MethodDelete}, "/api/v1/identity/oauth-profiles/{id}", api.RouteAdmin),
		tenantRule(post, "/api/v1/identity/oauth-profiles/{id}/authorize", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/identity/oauth-profiles/{id}/callback", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/identity/oauth-profiles/{id}/status", api.RouteAuthenticated),
		tenantRule([]string{http.MethodDelete}, "/api/v1/identity/oauth-profiles/{id}/session", api.RouteAuthenticated),

		// Adjusters can read one definition and manage its adjustments only
		// with the matching grant. Admins write and preview definitions. Any
		// verified caller may ask for the status of a budget; the handler
		// answers only a direct member (404 otherwise) with spent and
		// remaining, and gives operators the full view.
		budgetRule(get, "/api/v1/budgets/{id}", api.RouteOperator),
		tenantRule(get, "/api/v1/budgets/{id}/status", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/budgets/preview", api.RouteAdmin),
		tenantRule([]string{http.MethodPut, http.MethodDelete}, "/api/v1/budgets/{id}", api.RouteAdmin),
		budgetRule(get, "/api/v1/budgets/{id}/adjustments", api.RouteOperator),
		budgetRule([]string{http.MethodPut}, "/api/v1/budgets/{id}/adjustments", api.RouteAdmin),
		budgetRule(post, "/api/v1/budgets/{id}/adjustments:bulk", api.RouteAdmin),
		budgetRule([]string{http.MethodDelete}, "/api/v1/budgets/{id}/adjustments/{adj_id}", api.RouteAdmin),
		budgetRule([]string{http.MethodDelete}, "/api/v1/budgets/{id}/adjustments/{adj_prefix}/{adj_digest}", api.RouteAdmin),
		budgetRule(post, "/api/v1/budgets/{id}/top-ups", api.RouteAdmin),
		tenantRule(get, "/api/v1/budgets/override-groups/{group}/adjustments", api.RouteOperator),
		tenantRule([]string{http.MethodPut}, "/api/v1/budgets/override-groups/{group}/adjustments", api.RouteAdmin),
		tenantRule(post, "/api/v1/budgets/override-groups/{group}/adjustments:bulk", api.RouteAdmin),
		tenantRule([]string{http.MethodDelete}, "/api/v1/budgets/override-groups/{group}/adjustments/{adj_id}", api.RouteAdmin),
		tenantRule([]string{http.MethodDelete}, "/api/v1/budgets/override-groups/{group}/adjustments/{adj_prefix}/{adj_digest}", api.RouteAdmin),
		tenantRule(post, "/api/v1/budgets/override-groups/{group}/top-ups", api.RouteAdmin),

		// Self-service caller budget/usage views and top-up approval workflow.
		// Handlers strictly bind PrincipalID/TenantID from verified tokens and reject self-approval.
		tenantRule(get, "/api/v1/me/budgets", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/me/usage", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/me/top-up-requests", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/me/top-up-requests", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/top-up-requests", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/top-up-requests/{id}", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/top-up-requests/{id}/decide", api.RouteAuthenticated),

		// Compute admission is tenant-scoped. Only admins set policy or reconcile.
		tenantRule(get, "/api/v1/sandboxes/policy", api.RouteOperator),
		tenantRule([]string{http.MethodPut}, "/api/v1/sandboxes/policy", api.RouteAdmin),
		tenantRule(get, "/api/v1/sandboxes/leases", api.RouteOperator),
		tenantRule(get, "/api/v1/sandboxes/leases/{id}", api.RouteOperator),
		tenantRule(post, "/api/v1/sandboxes/admit", api.RouteOperator),
		tenantRule(post, "/api/v1/sandboxes/reserve", api.RouteOperator),
		tenantRule(post, "/api/v1/sandboxes/activate", api.RouteOperator),
		tenantRule(post, "/api/v1/sandboxes/renew", api.RouteOperator),
		tenantRule(post, "/api/v1/sandboxes/cancel", api.RouteOperator),
		tenantRule(post, "/api/v1/sandboxes/settle", api.RouteOperator),
		tenantRule(post, "/api/v1/sandboxes/reconcile", api.RouteAdmin),
		// Enforced egress callout API (tenant and principal come strictly from verified identity).
		gateway(tenantRule(post, "/api/v1/egress/evaluate", api.RouteAuthenticated)),
		gateway(tenantRule(post, "/api/v1/egress/settle", api.RouteAuthenticated)),
		// Fleet rollouts: operators read, admins write and decide. Receipts are
		// open to any verified caller; the handler checks the origin.
		tenantRule(post, "/api/v1/fleet/receipts", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/fleet/rollouts/{id}/decisions", api.RouteAdmin),
		tenantRule(post, "/api/v1/fleet/devices", api.RouteAdmin),
		tenantRule([]string{http.MethodPut, http.MethodDelete}, "/api/v1/fleet/rings/{id}", api.RouteAdmin),
		tenantRule([]string{http.MethodPut, http.MethodDelete}, "/api/v1/fleet/rollouts/{id}", api.RouteAdmin),
		tenantRule([]string{http.MethodPut, http.MethodDelete}, "/api/v1/fleet/devices/{id}", api.RouteAdmin),
		// Client configuration for an access point: operators read it in full;
		// any other verified caller only for an access point that admits it,
		// without operator-only detail (handler: OverviewHandler.ConnectForCaller).
		tenantRule(get, "/api/v1/overview/access-points/{id}/connect", api.RouteAuthenticated),
		// Usage: admins read the tenant; finops_viewer reads masked views/exports;
		// everyone else only their own records.
		tenantRule(get, "/api/v1/usage/requests/{id}/explanation", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/usage/records", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/usage/records/{id}", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/usage/summary", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/usage/export", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/usage/productivity", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/usage/discounts", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/usage/discounts/{id}", api.RouteAuthenticated),
		tenantRule([]string{http.MethodPut, http.MethodDelete}, "/api/v1/usage/discounts/{id}", api.RouteAdmin),
		tenantRule(get, "/api/v1/usage/licensed-seats", api.RouteAdmin),
		tenantRule([]string{http.MethodPut}, "/api/v1/usage/licensed-seats", api.RouteAdmin),
		tenantRule(get, "/api/v1/usage/licensed-seats/{id}", api.RouteAdmin),
		tenantRule([]string{http.MethodPut, http.MethodDelete}, "/api/v1/usage/licensed-seats/{id}", api.RouteAdmin),
		// Marketplace: catalog enforces caller sharing/policy and rejects include_unadmitted for non-operators;
		// tenant-wide analytics roll-up is operator-scoped.
		tenantRule(get, "/api/v1/marketplace", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/marketplace/analytics", api.RouteOperator),
		// Back-estimation rewrites unknown costs in the ledger: admins only.
		tenantRule(post, "/api/v1/usage/backfill", api.RouteAdmin),
		tenantRule(get, "/api/v1/usage/licensed-roster", api.RouteAdmin),
		tenantRule(post, "/api/v1/usage/licensed-roster:sync", api.RouteAdmin),
		tenantRule([]string{http.MethodDelete}, "/api/v1/usage/licensed-roster/{roster_id}", api.RouteAdmin),
		tenantRule(get, "/api/v1/usage/config", api.RouteAuthenticated),
		// Feedback: the record's own principal or actor, or an operator (the
		// handler checks which; an invisible record answers as missing).
		tenantRule(get, "/api/v1/usage/records/{id}/feedback", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/usage/records/{id}/feedback", api.RouteAuthenticated),
		tenantPrefix(writes, "/api/v1/usage/", api.RouteAdmin),
		// OTLP receiver: any verified caller in the tenant reports its own
		// telemetry. Records are attributed to the verified token's principal,
		// never to attributes in the payload.
		gateway(tenantRule(post, "/otlp/v1/logs", api.RouteAuthenticated)),
		gateway(tenantRule(post, "/otlp/v1/metrics", api.RouteAuthenticated)),
		gateway(tenantRule(post, "/otlp/v1/traces", api.RouteAuthenticated)),
		globalRule(nil, "/api/v1/quota/organization/allocations/{tenant}", api.RouteAdmin),
		// Renders and validates the tenant's next quota deployment; it never activates.
		tenantRule(get, "/api/v1/quota/deployment-plan", api.RouteAdmin),
		// Quota attempts: the caller's own, or the aiplex:quota:read grant.
		tenantRule(get, "/api/v1/quota/attempts/{id}", api.RouteAuthenticated),

		// Invocation: each handler checks its per-resource action grant before
		// any credential is used.
		gateway(tenantRule(nil, "/api/v1/llm/native/{id}/*", api.RouteAuthenticated)),
		gateway(tenantRule(nil, "/api/v1/llm/gateway/{id}/*", api.RouteAuthenticated)),
		gateway(tenantRule(post, "/api/v1/a2a/connections/{id}/invoke", api.RouteAuthenticated)),
		tenantRule(get, "/api/v1/a2a/connections/{id}/trust", api.RouteAuthenticated),
		tenantRule([]string{http.MethodPost, http.MethodDelete}, "/api/v1/a2a/connections/{id}/quarantine", api.RouteOperator),
		gateway(tenantRule(post, "/api/v1/mcp/connections/{id}/invoke", api.RouteAuthenticated)),
		// Policy-rule dry run: describes the connection's rules, so operators only.
		tenantRule(post, "/api/v1/mcp/connections/{id}/rules/test", api.RouteOperator),
		// Schema drift quarantine: operators read it, only admins accept a new digest.
		tenantRule(get, "/api/v1/mcp/connections/{id}/schema-quarantine", api.RouteOperator),
		tenantRule(post, "/api/v1/mcp/connections/{id}/schema-quarantine/accept", api.RouteAdmin),
		tenantRule([]string{http.MethodGet, http.MethodPost, http.MethodDelete}, "/api/v1/mcp/connections/{id}/authorization", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/mcp/connections/{id}/authorization/complete", api.RouteAuthenticated),
		gateway(tenantRule(post, "/api/v1/iam/native/bindings/{id}/read", api.RouteAuthenticated)),

		// SkillsPlex shared skills and AgentPlex shared agents: tenant-scoped,
		// with handler-enforced ownership/sharing grants and admin/operator trust governance.
		tenantRule([]string{http.MethodPost, http.MethodDelete}, "/api/v1/skills/{id}/attest", api.RouteAdmin),
		tenantRule([]string{http.MethodPost, http.MethodDelete}, "/api/v1/skills/{id}/quarantine", api.RouteOperator),
		tenantRule([]string{http.MethodGet, http.MethodPost}, "/api/v1/skills", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/skills/{id}", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/skills/{id}/versions", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/skills/{id}/versions/{version}", api.RouteAuthenticated),
		tenantRule([]string{http.MethodPut}, "/api/v1/skills/{id}/shares", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/skills/{id}/fork", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/skills/{id}/trust", api.RouteAuthenticated),

		tenantRule([]string{http.MethodPost, http.MethodDelete}, "/api/v1/a2a/shared/{id}/attest", api.RouteAdmin),
		tenantRule([]string{http.MethodPost, http.MethodDelete}, "/api/v1/a2a/shared/{id}/quarantine", api.RouteOperator),
		tenantRule([]string{http.MethodGet, http.MethodPost}, "/api/v1/a2a/shared", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/a2a/shared/{id}", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/a2a/shared/{id}/versions", api.RouteAuthenticated),
		tenantRule([]string{http.MethodPut}, "/api/v1/a2a/shared/{id}/shares", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/a2a/shared/{id}/fork", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/a2a/shared/{id}/trust", api.RouteAuthenticated),
		gateway(tenantRule(post, "/api/v1/a2a/shared/{id}/invoke", api.RouteAuthenticated)),

		// Tenant-wide administrative reads and writes.
		tenantRule(get, "/api/v1/llm/batches", api.RouteAdmin),
		tenantRule(get, "/api/v1/llm/surfaces/{id}/capacity", api.RouteAdmin),
		tenantPrefix(writes, "/api/v1/iam/native/", api.RouteAdmin),
		tenantRule(get, "/api/v1/audit/export", api.RouteAdmin),
		tenantRule(get, "/api/v1/audit/checkpoint", api.RouteOperator),
		tenantRule(get, "/api/v1/audit", api.RouteOperator),
		// JIT step-up approvals: handlers enforce owner/approver/operator authorization and block self-approval.
		tenantRule(get, "/api/v1/approvals", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/approvals/{id}", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/approvals/{id}/approve", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/approvals/{id}/deny", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/approvals/{id}/revoke", api.RouteAuthenticated),
		// Governed MemPlex namespaces & entries: handlers enforce pkg/sharing ACLs and access policies.
		tenantRule([]string{http.MethodGet, http.MethodPost}, "/api/v1/memory/namespaces", api.RouteAuthenticated),
		tenantRule([]string{http.MethodGet, http.MethodPut, http.MethodDelete}, "/api/v1/memory/namespaces/{id}", api.RouteAuthenticated),
		tenantRule([]string{http.MethodPut}, "/api/v1/memory/namespaces/{id}/shares", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/memory/namespaces/{id}/entries", api.RouteAuthenticated),
		tenantRule(post, "/api/v1/memory/namespaces/{id}/search", api.RouteAuthenticated),
		tenantRule([]string{http.MethodGet, http.MethodPut, http.MethodDelete}, "/api/v1/memory/namespaces/{id}/entries/*", api.RouteAuthenticated),
		// Workspace snapshot & sandbox posture attestations: handlers enforce caller/operator visibility.
		tenantRule([]string{http.MethodGet, http.MethodPost}, "/api/v1/attestations", api.RouteAuthenticated),
		tenantRule(get, "/api/v1/attestations/{id}", api.RouteAuthenticated),
		tenantPrefix(writes, "/api/v1/alerts/", api.RouteAdmin),
		tenantPrefix(nil, "/api/v1/alerts/", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/integrations/", api.RouteOperator),
		tenantRule(post, "/api/v1/identity/discover", api.RouteOperator),
		globalRule(get, "/api/v1/platform/posture", api.RouteOperator),

		// Tenant-partitioned configuration: admin or deployer (the default
		// access), plus each handler's own action grants.
		tenantRule(get, "/api/v1/agents", api.RouteOperator),
		tenantRule(post, "/api/v1/agents", api.RouteOperator),
		tenantRule(get, "/api/v1/agents/{clientId}", api.RouteOperator),
		tenantRule([]string{http.MethodDelete}, "/api/v1/agents/{clientId}", api.RouteOperator),
		tenantRule(get, "/api/v1/agents/{clientId}/permissions", api.RouteOperator),
		tenantRule(post, "/api/v1/agents/identities/verify", api.RouteOperator),
		tenantRule(get, "/api/v1/agents/{clientId}/identities", api.RouteOperator),
		tenantRule(get, "/api/v1/agents/{clientId}/identities/{id}", api.RouteOperator),
		tenantRule([]string{http.MethodPut, http.MethodDelete}, "/api/v1/agents/{clientId}/identities/{id}", api.RouteAdmin),
		tenantRule(post, "/api/v1/agents/{clientId}/identities/{id}/plan", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/access-points", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/budgets", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/fleet", api.RouteOperator),
		tenantRule(get, "/api/v1/overview/diagnostics", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/overview/", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/usage/", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/llm/surfaces", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/a2a/connections", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/mcp/", api.RouteOperator),
		tenantRule(post, "/api/v1/clients/registrations/{id}/verification", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/clients/", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/network/", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/quota/", api.RouteOperator),
		// Request-hook policies: operators read, write and dry-run them.
		// Callers never read them: a policy names detection rules, patterns
		// and sidecar endpoints, which would help a caller shape content to
		// evade it. A caller learns of a policy only from a refusal's safe
		// public message.
		tenantPrefix(nil, "/api/v1/hooks/", api.RouteOperator),
		tenantRule(nil, "/api/v1/policies", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/policies/", api.RouteOperator),
		tenantPrefix(nil, "/api/v1/iam/native/", api.RouteOperator),

		// Deployment-wide administration (refused to other tenants).
		{Pattern: "/api/v1/tenants", Prefix: true, Access: api.RouteAdmin},
		globalRule(nil, "/api/v1/iam/role-bindings", api.RouteAdmin),
		globalRule(nil, "/api/v1/iam/role-bindings/{id}", api.RouteAdmin),
		globalRule(post, "/api/v1/iam/validate-principal", api.RouteAdmin),
		// Setup checks list deployment-wide role bindings and identity sources.
		globalRule(get, "/api/v1/setup/checks", api.RouteAdmin),
		// Billing reads the deployment's billing account and Cloud Billing
		// export with the server's Google identity, so it is refused to
		// identities bound to another tenant. Price routes write the caller's
		// tenant's mapping and model prices.
		globalRule(get, "/api/v1/billing/config", api.RouteAdmin),
		globalRule([]string{http.MethodGet, http.MethodPut}, "/api/v1/billing/price-mapping", api.RouteAdmin),
		globalRule(post, "/api/v1/billing/price-mapping/draft", api.RouteAdmin),
		globalRule(post, "/api/v1/billing/prices/plan", api.RouteAdmin),
		globalRule(post, "/api/v1/billing/prices/apply", api.RouteAdmin),
		globalRule(post, "/api/v1/billing/reconcile", api.RouteAdmin),
		{Pattern: "/api/v1/dashboard/", Prefix: true, Access: api.RouteAdmin},
		{Pattern: "/api/v1/llm/usage", Prefix: true, Access: api.RouteAdmin},
		{Pattern: "/api/v1/identity/user-providers/{id}", Methods: []string{http.MethodPut, http.MethodDelete}, Access: api.RouteAdmin},
		{Pattern: "/api/v1/identity/user-providers/{id}/membership/invalidate", Access: api.RouteAdmin},
		globalRule(get, "/api/v1/identity/user-providers", api.RouteOperator),
		globalRule(post, "/api/v1/identity/user-providers/verify", api.RouteOperator),
		globalRule(get, "/api/v1/identity/user-providers/{id}", api.RouteOperator),
		globalRule(post, "/api/v1/identity/user-providers/{id}/plan", api.RouteOperator),
		globalRule([]string{http.MethodGet, http.MethodPost}, "/api/v1/skills/invocations", api.RouteOperator),
		globalRule([]string{http.MethodGet, http.MethodPost}, "/api/v1/a2a/delegations", api.RouteOperator),
		{Pattern: "/api/v1/a2a/delegations/", Prefix: true, Access: api.RouteOperator},
		globalRule(get, "/api/v1/runs", api.RouteOperator),
		globalRule(get, "/api/v1/runs/_health", api.RouteOperator),
		{Pattern: "/api/v1/runs/", Prefix: true, Access: api.RouteOperator},
		// Per-instance discovery documents a caller needs before invoking an
		// agent or skill server.
		globalRule(get, "/a2a/{instanceId}/.well-known/agent.json", api.RouteAuthenticated),
		globalRule(get, "/skills/{instanceId}/.well-known/skills.json", api.RouteAuthenticated),
	}
}()

// deploymentScope reports whether a verified caller may act on
// deployment-wide state. The same verified selection policy used by execution
// applies to domain mappings as well as explicit grants.
func deploymentScope(cfg *config.Config) func(*http.Request) bool {
	home := cfg.TenantID
	if home == "" && cfg.DevelopmentMode {
		home = "development"
	}
	return func(r *http.Request) bool {
		access := api.GetWIFAccess(r.Context())
		if access == nil {
			return cfg.DevelopmentMode
		}
		binding, err := api.TenantBindingFromContext(r.Context())
		if errors.Is(err, auth.ErrTenantRequired) {
			// A deployment without a home may still be administered by a
			// verified, otherwise authorized deployment principal.
			return home == ""
		}
		return err == nil && home != "" && binding.ID == home
	}
}

func routePolicy(cfg *config.Config) api.RoutePolicyConfig {
	return api.RoutePolicyConfig{Rules: routeRules, Development: cfg.DevelopmentMode, DeploymentScoped: deploymentScope(cfg)}
}
