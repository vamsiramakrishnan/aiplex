package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
)

// Intended authorization policy for every mounted route, written
// independently of the production rule list in route_policy.go. The test
// fails when a route is mounted without an entry here.
//
// Value: "<class>/<scope>"
//
//	class: public   no identity needed
//	       internal shared-secret callback; never reachable with a user identity
//	       auth     any verified identity (handler scopes data or checks grants)
//	       op       admin or deployer
//	       admin    admin only
//	       adjust   admin, named budget adjuster, or deployer for reads
//	scope: t        partitioned by the caller's tenant (another tenant's
//	                identity may call it and sees only its own tenant)
//	       g        deployment-wide state: refused to identities bound to
//	                another tenant
//
// A trailing "+grant" documents an additional handler-level action grant.
var intendedRoutePolicy = map[string]string{
	// SandboxPlex compute admission and lifecycle.
	"GET /api/v1/sandboxes/policy":      "op/t",
	"PUT /api/v1/sandboxes/policy":      "admin/t",
	"GET /api/v1/sandboxes/leases":      "op/t",
	"GET /api/v1/sandboxes/leases/{id}": "op/t",
	"POST /api/v1/sandboxes/admit":      "op/t",
	"POST /api/v1/sandboxes/reserve":    "op/t",
	"POST /api/v1/sandboxes/activate":   "op/t",
	"POST /api/v1/sandboxes/renew":      "op/t",
	"POST /api/v1/sandboxes/cancel":     "op/t",
	"POST /api/v1/sandboxes/settle":     "op/t",
	"POST /api/v1/sandboxes/reconcile":  "admin/t",

	// Health, login, metadata.
	"GET /healthz":                 "public/t",
	"GET /readyz":                  "public/t",
	"GET /auth/login":              "public/t",
	"GET /.well-known/aiplex-auth": "public/t",
	"GET /join":                    "public/t",
	"GET /join/*":                  "public/t",
	"GET /.well-known/oauth-protected-resource/ap/{apid}/mcp":              "public/t",
	"GET /.well-known/oauth-protected-resource/ap/{apid}/mcp/{connection}": "public/t",
	"GET /ap/{apid}/.well-known/oauth-protected-resource":                  "public/t",
	"GET /ap/{apid}/.well-known/oauth-protected-resource/mcp":              "public/t",
	"GET /ap/{apid}/.well-known/oauth-protected-resource/mcp/{connection}": "public/t",

	// Internal callbacks (bearer shared secrets).
	"POST /auth/token-hook":                       "internal/t",
	"POST /internal/tape/events":                  "internal/t",
	"POST /internal/policy-denials":               "internal/t",
	"POST /internal/projections/rebuild/{run_id}": "internal/t",
	"GET /metrics":                                "internal/t",

	// Envoy's identity-only check retains the original method and path suffix.
	"* /internal/envoy/authorize":   "auth/t",
	"* /internal/envoy/authorize/*": "auth/t",

	// Hydra consent and admin user scopes.
	"GET /auth/consent":               "auth/t",
	"POST /auth/consent":              "auth/t",
	"GET /auth/users/{userId}/scopes": "admin/g",
	"PUT /auth/users/{userId}/scopes": "admin/g",

	// Deployment-wide discovery and streams.
	"GET /events/stream":                               "op/g",
	"GET /v0.1/servers":                                "op/g",
	"GET /a2a/{instanceId}/.well-known/agent.json":     "auth/g",
	"GET /skills/{instanceId}/.well-known/skills.json": "auth/g",

	// Access-point client endpoints: admission is enforced by the handler.
	"POST /ap/{apid}/v1/completions":            "auth/t",
	"POST /ap/{apid}/v1/chat/completions":       "auth/t",
	"POST /ap/{apid}/v1/responses":              "auth/t",
	"GET /ap/{apid}/v1/responses":               "auth/t",
	"GET /ap/{apid}/v1/responses/{rid}":         "auth/t",
	"DELETE /ap/{apid}/v1/responses/{rid}":      "auth/t",
	"POST /ap/{apid}/v1/responses/{rid}/cancel": "auth/t",
	"POST /ap/{apid}/v1/messages":               "auth/t",
	"POST /ap/{apid}/anthropic/v1/messages":     "auth/t",
	"POST /ap/{apid}/v1/messages/count_tokens":  "auth/t",
	"POST /ap/{apid}/v1/embeddings":             "auth/t",
	"POST /ap/{apid}/v1/moderations":            "auth/t",
	"POST /ap/{apid}/v1/images/generations":     "auth/t",
	"POST /ap/{apid}/v1/images/edits":           "auth/t",
	"POST /ap/{apid}/v1/audio/speech":           "auth/t",
	"POST /ap/{apid}/v1/audio/transcriptions":   "auth/t",
	"POST /ap/{apid}/v1/audio/translations":     "auth/t",
	"GET /ap/{apid}/v1/models":                  "auth/t",
	"GET /ap/{apid}/v1/realtime":                "auth/t",
	"POST /ap/{apid}/v1beta/models/{target}":    "auth/t",
	"POST /ap/{apid}/v1beta1/projects/{gcpProject}/locations/{gcpLocation}/publishers/{gcpPublisher}/models/{target}": "auth/t",
	"POST /ap/{apid}/v1/projects/{gcpProject}/locations/{gcpLocation}/publishers/{gcpPublisher}/models/{target}":      "auth/t",
	"POST /ap/{apid}/{baicVersion:^v[0-9][A-Za-z0-9._-]{0,31}$}/projects/{gcpProject}/locations/{baicTarget}":         "auth/t",
	"GET /ap/{apid}/{baicVersion:^v[0-9][A-Za-z0-9._-]{0,31}$}/projects/{gcpProject}/locations/{baicTarget}":          "auth/t",
	"GET /ap/{apid}/{baicGlobalMethod:^v[0-9][A-Za-z0-9._-]{0,31}:fetchLicenses$}":                                    "auth/t",
	"POST /ap/{apid}/{v1betaMethod:^v[0-9][A-Za-z0-9._-]{0,31}:[A-Za-z0-9_]+$}":                                       "auth/t",
	"GET /ap/{apid}/v1beta/models":                                                    "auth/t",
	"POST /ap/{apid}/v1beta/cachedContents":                                           "auth/t",
	"GET /ap/{apid}/v1beta/cachedContents":                                            "auth/t",
	"GET /ap/{apid}/v1beta/cachedContents/{rid}":                                      "auth/t",
	"PATCH /ap/{apid}/v1beta/cachedContents/{rid}":                                    "auth/t",
	"DELETE /ap/{apid}/v1beta/cachedContents/{rid}":                                   "auth/t",
	"POST /ap/{apid}/v1beta/interactions":                                             "auth/t",
	"GET /ap/{apid}/v1beta/interactions/{rid}":                                        "auth/t",
	"DELETE /ap/{apid}/v1beta/interactions/{rid}":                                     "auth/t",
	"POST /ap/{apid}/v1beta/interactions/{rid}/cancel":                                "auth/t",
	"POST /ap/{apid}/model/{target}/converse":                                         "auth/t",
	"POST /ap/{apid}/model/{target}/converse-stream":                                  "auth/t",
	"POST /ap/{apid}/model/{target}/invoke":                                           "auth/t",
	"POST /ap/{apid}/model/{target}/invoke-with-response-stream":                      "auth/t",
	"POST /ap/{apid}/model/{arnPrefix}/{arnName}/converse":                            "auth/t",
	"POST /ap/{apid}/model/{arnPrefix}/{arnName}/converse-stream":                     "auth/t",
	"POST /ap/{apid}/model/{arnPrefix}/{arnName}/invoke":                              "auth/t",
	"POST /ap/{apid}/model/{arnPrefix}/{arnName}/invoke-with-response-stream":         "auth/t",
	"GET /ap/{apid}/ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent": "auth/t",
	// Azure OpenAI wire shapes of the same endpoints.
	"POST /ap/{apid}/openai/v1/chat/completions":                       "auth/t",
	"POST /ap/{apid}/openai/v1/responses":                              "auth/t",
	"GET /ap/{apid}/openai/v1/responses/{rid}":                         "auth/t",
	"DELETE /ap/{apid}/openai/v1/responses/{rid}":                      "auth/t",
	"POST /ap/{apid}/openai/v1/responses/{rid}/cancel":                 "auth/t",
	"POST /ap/{apid}/openai/v1/embeddings":                             "auth/t",
	"POST /ap/{apid}/openai/deployments/{deployment}/chat/completions": "auth/t",
	"POST /ap/{apid}/openai/deployments/{deployment}/embeddings":       "auth/t",
	"GET /ap/{apid}/v0.1/servers":                                      "auth/t",
	"GET /ap/{apid}/skills":                                            "auth/t",
	"POST /ap/{apid}/skills":                                           "auth/t",
	"GET /ap/{apid}/skills/{id}":                                       "auth/t",
	"POST /ap/{apid}/skills/{id}/versions":                             "auth/t",
	"PUT /ap/{apid}/skills/{id}/shares":                                "auth/t",
	"POST /ap/{apid}/skills/{id}/fork":                                 "auth/t",
	"GET /ap/{apid}/skills/{id}/trust":                                 "auth/t",
	"GET /ap/{apid}/skills/{id}/bundle":                                "auth/t",
	"GET /ap/{apid}/agents":                                            "auth/t",
	"POST /ap/{apid}/agents/shared":                                    "auth/t",
	"GET /ap/{apid}/agents/shared/{id}":                                "auth/t",
	"POST /ap/{apid}/agents/shared/{id}/versions":                      "auth/t",
	"PUT /ap/{apid}/agents/shared/{id}/shares":                         "auth/t",
	"POST /ap/{apid}/agents/shared/{id}/fork":                          "auth/t",
	"GET /ap/{apid}/agents/{agent}/trust":                              "auth/t",
	"POST /ap/{apid}/agents/{agent}/invoke":                            "auth/t",
	"GET /ap/{apid}/.well-known/agent.json":                            "auth/t",
	"POST /ap/{apid}/a2a/{agent}":                                      "auth/t",
	"GET /ap/{apid}/a2a/{agent}/.well-known/agent-card.json":           "auth/t",
	"GET /ap/{apid}/usage/records/{id}/feedback":                       "auth/t",
	"POST /ap/{apid}/usage/records/{id}/feedback":                      "auth/t",
	// MCP Streamable HTTP is mounted for every method.
	"* /ap/{apid}/mcp":                               "auth/t",
	"* /ap/{apid}/mcp/{connection}":                  "auth/t",
	"GET /ap/{apid}/memory/{namespace}/entries":      "auth/t",
	"GET /ap/{apid}/memory/{namespace}/entries/*":    "auth/t",
	"PUT /ap/{apid}/memory/{namespace}/entries/*":    "auth/t",
	"DELETE /ap/{apid}/memory/{namespace}/entries/*": "auth/t",
	"POST /ap/{apid}/memory/{namespace}/search":      "auth/t",

	// Self-service and static metadata.
	"GET /api/v1/iam/whoami":                     "auth/t",
	"GET /api/v1/iam/roles":                      "auth/t",
	"GET /api/v1/tenant":                         "auth/t",
	"GET /api/v1/alerts/event-types":             "auth/t",
	"GET /api/v1/integrations/mdm/catalog":       "auth/t",
	"GET /api/v1/modules":                        "auth/t",
	"GET /api/v1/modules/capabilities":           "auth/t",
	"GET /api/v1/agents/identity-presets":        "auth/t",
	"GET /api/v1/identity/user-provider-presets": "auth/t",
	"GET /api/v1/mcp/auth-types":                 "auth/t",
	"GET /api/v1/llm/operations":                 "auth/t",
	"GET /api/v1/clients/profiles":               "auth/t",

	// Multi-tenant directory (deployment-wide admin).
	"GET /api/v1/tenants":              "admin/g",
	"GET /api/v1/tenants/{id}":         "admin/g",
	"PUT /api/v1/tenants/{id}":         "admin/g",
	"DELETE /api/v1/tenants/{id}":      "admin/g",
	"GET /api/v1/tenants/{id}/summary": "admin/g",

	// Control-plane audit log, alerts, approvals, memory, attestations, integrations, and platform posture.
	"GET /api/v1/audit":                               "op/t",
	"GET /api/v1/audit/checkpoint":                    "op/t",
	"GET /api/v1/audit/export":                        "admin/t",
	"GET /api/v1/approvals":                           "auth/t",
	"GET /api/v1/approvals/{id}":                      "auth/t",
	"POST /api/v1/approvals/{id}/approve":             "auth/t",
	"POST /api/v1/approvals/{id}/deny":                "auth/t",
	"POST /api/v1/approvals/{id}/revoke":              "auth/t",
	"GET /api/v1/memory/namespaces":                   "auth/t",
	"POST /api/v1/memory/namespaces":                  "auth/t",
	"GET /api/v1/memory/namespaces/{id}":              "auth/t",
	"PUT /api/v1/memory/namespaces/{id}":              "auth/t",
	"DELETE /api/v1/memory/namespaces/{id}":           "auth/t",
	"PUT /api/v1/memory/namespaces/{id}/shares":       "auth/t",
	"GET /api/v1/memory/namespaces/{id}/entries":      "auth/t",
	"GET /api/v1/memory/namespaces/{id}/entries/*":    "auth/t",
	"PUT /api/v1/memory/namespaces/{id}/entries/*":    "auth/t",
	"DELETE /api/v1/memory/namespaces/{id}/entries/*": "auth/t",
	"POST /api/v1/memory/namespaces/{id}/search":      "auth/t",
	"POST /api/v1/attestations":                       "auth/t",
	"GET /api/v1/attestations":                        "auth/t",
	"GET /api/v1/attestations/{id}":                   "auth/t",
	"GET /api/v1/alerts/webhooks":                     "op/t",
	"GET /api/v1/alerts/webhooks/{id}":                "op/t",
	"PUT /api/v1/alerts/webhooks/{id}":                "admin/t",
	"DELETE /api/v1/alerts/webhooks/{id}":             "admin/t",
	"POST /api/v1/alerts/webhooks/{id}/test":          "admin/t",
	"POST /api/v1/integrations/mdm/render":            "op/t",
	"POST /api/v1/integrations/envoylite/render":      "op/t",
	"POST /api/v1/identity/discover":                  "op/t",
	"GET /api/v1/platform/posture":                    "op/g",

	// Access points: operators read the resource, others a filtered view.
	"GET /api/v1/access-points":                   "auth/t",
	"GET /api/v1/access-points/{id}":              "auth/t",
	"PUT /api/v1/access-points/{id}":              "admin/t",
	"DELETE /api/v1/access-points/{id}":           "admin/t",
	"POST /api/v1/access-points/{id}/quota-plan":  "admin/t",
	"GET /api/v1/quota/deployment-plan":           "admin/t",
	"POST /api/v1/access-points/{id}/simulate":    "admin/t",
	"GET /api/v1/access-points/{id}/routing":      "op/t",
	"POST /api/v1/access-points/{id}/cache/purge": "admin/t",

	// Adjusters only read named definitions and manage their adjustments.
	"GET /api/v1/budgets":                                                                  "op/t",
	"GET /api/v1/budgets/{id}":                                                             "adjust/t+grant",
	"PUT /api/v1/budgets/{id}":                                                             "admin/t",
	"DELETE /api/v1/budgets/{id}":                                                          "admin/t",
	"POST /api/v1/budgets/preview":                                                         "admin/t",
	"GET /api/v1/budgets/{id}/status":                                                      "auth/t",
	"GET /api/v1/budgets/{id}/adjustments":                                                 "adjust/t+grant",
	"PUT /api/v1/budgets/{id}/adjustments":                                                 "adjust/t+grant",
	"POST /api/v1/budgets/{id}/adjustments:bulk":                                           "adjust/t+grant",
	"DELETE /api/v1/budgets/{id}/adjustments/{adj_id}":                                     "adjust/t+grant",
	"DELETE /api/v1/budgets/{id}/adjustments/{adj_prefix}/{adj_digest}":                    "adjust/t+grant",
	"POST /api/v1/budgets/{id}/top-ups":                                                    "adjust/t+grant",
	"GET /api/v1/budgets/override-groups/{group}/adjustments":                              "op/t",
	"PUT /api/v1/budgets/override-groups/{group}/adjustments":                              "admin/t",
	"POST /api/v1/budgets/override-groups/{group}/adjustments:bulk":                        "admin/t",
	"DELETE /api/v1/budgets/override-groups/{group}/adjustments/{adj_id}":                  "admin/t",
	"DELETE /api/v1/budgets/override-groups/{group}/adjustments/{adj_prefix}/{adj_digest}": "admin/t",
	"POST /api/v1/budgets/override-groups/{group}/top-ups":                                 "admin/t",
	"GET /api/v1/me/budgets":                                                               "auth/t",
	"GET /api/v1/me/usage":                                                                 "auth/t",
	"GET /api/v1/me/top-up-requests":                                                       "auth/t",
	"POST /api/v1/me/top-up-requests":                                                      "auth/t",
	"GET /api/v1/top-up-requests":                                                          "auth/t",
	"GET /api/v1/top-up-requests/{id}":                                                     "auth/t",
	"POST /api/v1/top-up-requests/{id}/decide":                                             "auth/t",

	// Enforced egress callout API (tenant and principal verified from caller token).
	"POST /api/v1/egress/evaluate": "auth/t",
	"POST /api/v1/egress/settle":   "auth/t",

	// IdentityPlex delegated OAuth profiles & self-service authorization/session flows.
	"GET /api/v1/identity/oauth-profiles":                 "op/t",
	"GET /api/v1/identity/oauth-profiles/{id}":            "op/t",
	"PUT /api/v1/identity/oauth-profiles/{id}":            "admin/t",
	"DELETE /api/v1/identity/oauth-profiles/{id}":         "admin/t",
	"POST /api/v1/identity/oauth-profiles/{id}/authorize": "auth/t",
	"POST /api/v1/identity/oauth-profiles/{id}/callback":  "auth/t",
	"GET /api/v1/identity/oauth-profiles/{id}/status":     "auth/t",
	"DELETE /api/v1/identity/oauth-profiles/{id}/session": "auth/t",
	// Fleet rollouts: operators read, admins write and decide, any verified
	// caller may post a receipt (the handler checks the origin).
	"GET /api/v1/fleet/rings":                    "op/t",
	"GET /api/v1/fleet/rings/{id}":               "op/t",
	"PUT /api/v1/fleet/rings/{id}":               "admin/t",
	"DELETE /api/v1/fleet/rings/{id}":            "admin/t",
	"GET /api/v1/fleet/rollouts":                 "op/t",
	"GET /api/v1/fleet/rollouts/{id}":            "op/t",
	"PUT /api/v1/fleet/rollouts/{id}":            "admin/t",
	"DELETE /api/v1/fleet/rollouts/{id}":         "admin/t",
	"GET /api/v1/fleet/rollouts/{id}/status":     "op/t",
	"POST /api/v1/fleet/rollouts/{id}/decisions": "admin/t",
	"GET /api/v1/fleet/devices":                  "op/t",
	"POST /api/v1/fleet/devices":                 "admin/t",
	"GET /api/v1/fleet/devices/{id}":             "op/t",
	"PUT /api/v1/fleet/devices/{id}":             "admin/t",
	"DELETE /api/v1/fleet/devices/{id}":          "admin/t",
	"POST /api/v1/fleet/receipts":                "auth/t",

	// Usage ledger.
	"GET /api/v1/inspection/coverage":                  "auth/t",
	"GET /api/v1/inspection/preview":                   "op/t",
	"GET /api/v1/inspection/routes":                    "op/t",
	"GET /api/v1/usage/requests/{id}/explanation":      "auth/t",
	"GET /api/v1/usage/records":                        "auth/t",
	"GET /api/v1/usage/records/{id}":                   "auth/t",
	"GET /api/v1/usage/summary":                        "auth/t",
	"GET /api/v1/usage/export":                         "auth/t",
	"POST /api/v1/usage/productivity":                  "auth/t",
	"GET /api/v1/usage/discounts":                      "auth/t",
	"GET /api/v1/usage/discounts/{id}":                 "auth/t",
	"PUT /api/v1/usage/discounts/{id}":                 "admin/t",
	"DELETE /api/v1/usage/discounts/{id}":              "admin/t",
	"GET /api/v1/usage/licensed-seats":                 "admin/t",
	"PUT /api/v1/usage/licensed-seats":                 "admin/t",
	"GET /api/v1/usage/licensed-seats/{id}":            "admin/t",
	"PUT /api/v1/usage/licensed-seats/{id}":            "admin/t",
	"DELETE /api/v1/usage/licensed-seats/{id}":         "admin/t",
	"GET /api/v1/usage/licensed-roster":                "admin/t",
	"POST /api/v1/usage/licensed-roster:sync":          "admin/t",
	"DELETE /api/v1/usage/licensed-roster/{roster_id}": "admin/t",
	"GET /api/v1/marketplace":                          "auth/t",
	"GET /api/v1/marketplace/analytics":                "op/t",
	"GET /api/v1/usage/config":                         "auth/t",
	"POST /api/v1/usage/backfill":                      "admin/t",
	"GET /api/v1/usage/records/{id}/feedback":          "auth/t",
	"POST /api/v1/usage/records/{id}/feedback":         "auth/t",
	"POST /otlp/v1/logs":                               "auth/t",
	"POST /otlp/v1/metrics":                            "auth/t",
	"POST /otlp/v1/traces":                             "auth/t",
	"GET /api/v1/usage/prices":                         "op/t",
	"GET /api/v1/usage/prices/{id}":                    "op/t",
	"PUT /api/v1/usage/prices/{id}":                    "admin/t",
	"DELETE /api/v1/usage/prices/{id}":                 "admin/t",
	"GET /api/v1/usage/price-catalog":                  "op/t",
	"POST /api/v1/usage/price-catalog/import":          "admin/t",

	// Request-hook policies: operator only (they describe detection rules).
	"GET /api/v1/hooks/policies":            "op/t",
	"GET /api/v1/hooks/policies/{id}":       "op/t",
	"PUT /api/v1/hooks/policies/{id}":       "op/t",
	"DELETE /api/v1/hooks/policies/{id}":    "op/t",
	"POST /api/v1/hooks/policies/{id}/test": "op/t",

	// Access policies: operator only (prevent enumeration of group/rule criteria).
	"GET /api/v1/policies":            "op/t",
	"POST /api/v1/policies/explain":   "op/t",
	"POST /api/v1/policies/project":   "op/t",
	"GET /api/v1/policies/{id}":       "op/t",
	"PUT /api/v1/policies/{id}":       "op/t",
	"DELETE /api/v1/policies/{id}":    "op/t",
	"POST /api/v1/policies/{id}/test": "op/t",

	// Overview (usage roll-ups inside it are admin-only; see overview tests).
	"GET /api/v1/overview/subjects":             "op/t",
	"GET /api/v1/overview/subjects/{kind}":      "op/t",
	"GET /api/v1/overview/subjects/{kind}/{id}": "op/t",
	"GET /api/v1/overview/access-points":        "op/t",
	"GET /api/v1/overview/access-points/{id}":   "op/t",
	"GET /api/v1/overview/diagnostics":          "op/t",
	// Any verified caller; the handler answers only for an access point that
	// admits the caller (404 otherwise) and trims operator-only detail.
	"GET /api/v1/overview/access-points/{id}/connect": "auth/t",

	// LLMPlex.
	"GET /api/v1/llm/surfaces":               "op/t",
	"GET /api/v1/llm/surfaces/{id}":          "op/t",
	"PUT /api/v1/llm/surfaces/{id}":          "op/t",
	"DELETE /api/v1/llm/surfaces/{id}":       "op/t",
	"GET /api/v1/llm/surfaces/{id}/capacity": "admin/t",
	"GET /api/v1/llm/batches":                "admin/t",
	"* /api/v1/llm/native/{id}/*":            "auth/t+grant",
	"* /api/v1/llm/gateway/{id}/*":           "auth/t+grant",
	"GET /api/v1/llm/routes":                 "op/g",
	"GET /api/v1/llm/routes/{modelId}":       "op/g",
	"PUT /api/v1/llm/routes/{modelId}":       "op/g",
	"DELETE /api/v1/llm/routes/{modelId}":    "op/g",
	"GET /api/v1/llm/providers":              "op/g",
	"PUT /api/v1/llm/providers/{provider}":   "op/g",
	"GET /api/v1/llm/usage":                  "admin/g",
	"POST /api/v1/llm/usage":                 "admin/g",
	"GET /api/v1/llm/usage/summary":          "admin/g",

	// A2APlex.
	"GET /api/v1/a2a/connections":               "op/t",
	"GET /api/v1/a2a/connections/{id}":          "op/t",
	"PUT /api/v1/a2a/connections/{id}":          "op/t",
	"DELETE /api/v1/a2a/connections/{id}":       "op/t",
	"POST /api/v1/a2a/connections/{id}/invoke":  "auth/t+grant",
	"PUT /api/v1/a2a/connections/{id}/shares":   "op/t",
	"GET /api/v1/a2a/connections/{id}/trust":    "auth/t+grant",
	"GET /api/v1/a2a/shared":                    "auth/t",
	"POST /api/v1/a2a/shared":                   "auth/t",
	"GET /api/v1/a2a/shared/{id}":               "auth/t+grant",
	"POST /api/v1/a2a/shared/{id}/versions":     "auth/t+grant",
	"PUT /api/v1/a2a/shared/{id}/shares":        "auth/t+grant",
	"POST /api/v1/a2a/shared/{id}/fork":         "auth/t+grant",
	"GET /api/v1/a2a/shared/{id}/trust":         "auth/t+grant",
	"POST /api/v1/a2a/shared/{id}/attest":       "admin/t",
	"DELETE /api/v1/a2a/shared/{id}/attest":     "admin/t",
	"POST /api/v1/a2a/shared/{id}/quarantine":   "op/t",
	"DELETE /api/v1/a2a/shared/{id}/quarantine": "op/t",
	"POST /api/v1/a2a/shared/{id}/invoke":       "auth/t+grant",
	"GET /api/v1/a2a/agents":                    "op/g",
	"POST /api/v1/a2a/delegations":              "op/g",
	"GET /api/v1/a2a/delegations":               "op/g",
	"GET /api/v1/a2a/delegations/{id}":          "op/g",
	"PATCH /api/v1/a2a/delegations/{id}":        "op/g",
	"GET /api/v1/a2a/delegations/{id}/chain":    "op/g",

	"POST /api/v1/a2a/connections/{id}/quarantine":   "op/t",
	"DELETE /api/v1/a2a/connections/{id}/quarantine": "op/t",

	// MCPlex.
	"GET /api/v1/mcp/connections":                                "op/t",
	"GET /api/v1/mcp/connections/{id}":                           "op/t",
	"PUT /api/v1/mcp/connections/{id}":                           "op/t",
	"DELETE /api/v1/mcp/connections/{id}":                        "op/t",
	"POST /api/v1/mcp/connections/{id}/registration":             "op/t",
	"POST /api/v1/mcp/connections/{id}/invoke":                   "auth/t+grant",
	"POST /api/v1/mcp/connections/{id}/rules/test":               "op/t",
	"GET /api/v1/mcp/connections/{id}/schema-quarantine":         "op/t",
	"POST /api/v1/mcp/connections/{id}/schema-quarantine/accept": "admin/t",
	"GET /api/v1/mcp/connections/{id}/authorization":             "auth/t+grant",
	"POST /api/v1/mcp/connections/{id}/authorization":            "auth/t+grant",
	"DELETE /api/v1/mcp/connections/{id}/authorization":          "auth/t+grant",
	"POST /api/v1/mcp/connections/{id}/authorization/complete":   "auth/t+grant",

	// SkillsPlex.
	"GET /api/v1/skills/servers":                 "op/g",
	"GET /api/v1/skills/invocations":             "op/g",
	"POST /api/v1/skills/invocations":            "op/g",
	"GET /api/v1/skills":                         "auth/t",
	"POST /api/v1/skills":                        "auth/t",
	"GET /api/v1/skills/{id}":                    "auth/t+grant",
	"POST /api/v1/skills/{id}/versions":          "auth/t+grant",
	"GET /api/v1/skills/{id}/versions/{version}": "auth/t+grant",
	"PUT /api/v1/skills/{id}/shares":             "auth/t+grant",
	"POST /api/v1/skills/{id}/fork":              "auth/t+grant",
	"GET /api/v1/skills/{id}/trust":              "auth/t+grant",
	"POST /api/v1/skills/{id}/attest":            "admin/t",
	"DELETE /api/v1/skills/{id}/attest":          "admin/t",
	"POST /api/v1/skills/{id}/quarantine":        "op/t",
	"DELETE /api/v1/skills/{id}/quarantine":      "op/t",

	// ClientPlex.
	"GET /api/v1/clients/registrations":                    "op/t",
	"GET /api/v1/clients/registrations/{id}":               "op/t",
	"PUT /api/v1/clients/registrations/{id}":               "op/t",
	"DELETE /api/v1/clients/registrations/{id}":            "op/t",
	"POST /api/v1/clients/registrations/{id}/plan":         "op/t",
	"POST /api/v1/clients/registrations/{id}/verification": "op/t",
	"GET /api/v1/clients/destinations":                     "op/t",
	"GET /api/v1/clients/destinations/{id}":                "op/t",
	"PUT /api/v1/clients/destinations/{id}":                "op/t",
	"DELETE /api/v1/clients/destinations/{id}":             "op/t",

	// Networking and deployment.
	"GET /api/v1/network/deployment-providers/{provider}/bindings":                 "op/t",
	"POST /api/v1/network/deployment-providers/{provider}/bindings/{binding}/plan": "op/t+grant",
	"GET /api/v1/network/deployment-intents":                                       "op/t",
	"GET /api/v1/network/deployment-intents/{id}":                                  "op/t",
	"PUT /api/v1/network/deployment-intents/{id}":                                  "op/t",
	"DELETE /api/v1/network/deployment-intents/{id}":                               "op/t",
	"POST /api/v1/network/deployment-intents/{id}/plan":                            "op/t+grant",
	"GET /api/v1/network/plans":                                                    "op/t",
	"GET /api/v1/network/plans/{id}":                                               "op/t",
	"POST /api/v1/network/plans/{id}/approve":                                      "op/t+grant",
	"POST /api/v1/network/plans/{id}/execute":                                      "op/t+grant",
	"GET /api/v1/network/plans/{id}/receipt":                                       "op/t",
	"POST /api/v1/network/plans/{id}/observe":                                      "op/t+grant",
	"GET /api/v1/network/plans/{id}/observation":                                   "op/t",
	"GET /api/v1/network/profiles":                                                 "op/t",
	"GET /api/v1/network/profiles/{id}":                                            "op/t",
	"PUT /api/v1/network/profiles/{id}":                                            "op/t",
	"DELETE /api/v1/network/profiles/{id}":                                         "op/t",
	"POST /api/v1/network/profiles/{id}/plan":                                      "op/t",

	// QuotaPlex: role plus the aiplex:quota:<action> grant.
	"GET /api/v1/quota/organization/allocations/{tenant}": "admin/g+grant",
	"PUT /api/v1/quota/organization/allocations/{tenant}": "admin/g+grant",

	"GET /api/v1/quota/attempts/{id}":               "auth/t",
	"GET /api/v1/quota/policy":                      "op/t+grant",
	"POST /api/v1/quota/policy/validate":            "op/t+grant",
	"POST /api/v1/quota/preview":                    "op/t+grant",
	"GET /api/v1/quota/inventory":                   "op/t+grant",
	"GET /api/v1/quota/balances/{id}":               "op/t+grant",
	"POST /api/v1/quota/loans":                      "op/t+grant",
	"GET /api/v1/quota/loans/{id}":                  "op/t+grant",
	"POST /api/v1/quota/loans/{id}/return":          "op/t+grant",
	"GET /api/v1/quota/evidence/{id}":               "op/t+grant",
	"POST /api/v1/quota/reconciliations":            "op/t+grant",
	"GET /api/v1/quota/reconciliations/{id}":        "op/t+grant",
	"POST /api/v1/quota/reconciliations/{id}/apply": "op/t+grant",

	// Native governance (identity module).
	"GET /api/v1/iam/native/providers":           "op/t+grant",
	"GET /api/v1/iam/native/bindings":            "op/t+grant",
	"GET /api/v1/iam/native/bindings/{id}":       "op/t+grant",
	"PUT /api/v1/iam/native/bindings/{id}":       "admin/t",
	"DELETE /api/v1/iam/native/bindings/{id}":    "admin/t",
	"POST /api/v1/iam/native/bindings/{id}/read": "auth/t+grant",
	"POST /api/v1/iam/native/bindings/{id}/plan": "admin/t+grant",
	"GET /api/v1/iam/native/plans/{id}":          "op/t+grant",
	"POST /api/v1/iam/native/plans/{id}/apply":   "admin/t+grant",
	"GET /api/v1/iam/native/receipts/{id}":       "op/t+grant",

	// IAM (deployment-wide).
	"GET /api/v1/iam/role-bindings":         "admin/g",
	"POST /api/v1/iam/role-bindings":        "admin/g",
	"GET /api/v1/iam/role-bindings/{id}":    "admin/g",
	"PUT /api/v1/iam/role-bindings/{id}":    "admin/g",
	"DELETE /api/v1/iam/role-bindings/{id}": "admin/g",
	"GET /api/v1/setup/checks":              "admin/g",

	// Billing: the deployment's billing account and export (deployment-wide).
	"GET /api/v1/billing/config":               "admin/g",
	"GET /api/v1/billing/price-mapping":        "admin/g",
	"PUT /api/v1/billing/price-mapping":        "admin/g",
	"POST /api/v1/billing/price-mapping/draft": "admin/g",
	"POST /api/v1/billing/prices/plan":         "admin/g",
	"POST /api/v1/billing/prices/apply":        "admin/g",
	"POST /api/v1/billing/reconcile":           "admin/g",
	"POST /api/v1/iam/validate-principal":      "admin/g",

	// Agents registry and identity federation (tenant-scoped).
	"GET /api/v1/agents":                                              "op/t",
	"POST /api/v1/agents":                                             "op/t",
	"GET /api/v1/agents/{clientId}":                                   "op/t",
	"DELETE /api/v1/agents/{clientId}":                                "op/t",
	"GET /api/v1/agents/{clientId}/permissions":                       "op/t",
	"POST /api/v1/agents/identities/verify":                           "op/t",
	"GET /api/v1/agents/{clientId}/identities":                        "op/t",
	"GET /api/v1/agents/{clientId}/identities/{id}":                   "op/t",
	"PUT /api/v1/agents/{clientId}/identities/{id}":                   "admin/t",
	"DELETE /api/v1/agents/{clientId}/identities/{id}":                "admin/t",
	"POST /api/v1/agents/{clientId}/identities/{id}/plan":             "op/t",
	"POST /api/v1/identity/user-providers/verify":                     "op/g",
	"GET /api/v1/identity/user-providers":                             "op/g",
	"GET /api/v1/identity/user-providers/{id}":                        "op/g",
	"PUT /api/v1/identity/user-providers/{id}":                        "admin/g",
	"DELETE /api/v1/identity/user-providers/{id}":                     "admin/g",
	"POST /api/v1/identity/user-providers/{id}/plan":                  "op/g",
	"POST /api/v1/identity/user-providers/{id}/membership/invalidate": "admin/g",

	// Catalog, instances, dashboard, runs (deployment-wide).
	"GET /api/v1/catalog":                      "op/g",
	"GET /api/v1/catalog/{id}":                 "op/g",
	"GET /api/v1/instances":                    "op/g",
	"POST /api/v1/instances":                   "op/g",
	"GET /api/v1/instances/{id}":               "op/g",
	"DELETE /api/v1/instances/{id}":            "op/g",
	"GET /api/v1/instances/{id}/history":       "op/g",
	"GET /api/v1/dashboard/stats":              "admin/g",
	"GET /api/v1/dashboard/denials":            "admin/g",
	"POST /api/v1/dashboard/denials":           "admin/g",
	"GET /api/v1/runs":                         "op/g+grant",
	"GET /api/v1/runs/_health":                 "op/g+grant",
	"GET /api/v1/runs/{run_id}":                "op/g+grant",
	"GET /api/v1/runs/{run_id}/events":         "op/g+grant",
	"GET /api/v1/runs/{run_id}/effects":        "op/g+grant",
	"GET /api/v1/runs/{run_id}/obligations":    "op/g+grant",
	"GET /api/v1/runs/{run_id}/budgets":        "op/g+grant",
	"GET /api/v1/runs/{run_id}/operator-audit": "op/g+grant",
	"POST /api/v1/runs/{run_id}/redrive":       "op/g+grant",
	"POST /api/v1/runs/{run_id}/reconcile":     "op/g+grant",
	"POST /api/v1/runs/{run_id}/cancel":        "op/g+grant",
	"POST /api/v1/runs/{run_id}/signal":        "op/g+grant",
	"POST /api/v1/runs/{run_id}/compensate":    "op/g+grant",
	"POST /api/v1/runs/{run_id}/compact":       "op/g+grant",
}

// policyFor returns the intended policy for a walked route. "*" entries
// cover routes chi mounts for every method.
func policyFor(r mountedRoute) (string, bool) {
	if p, ok := intendedRoutePolicy[r.key()]; ok {
		return p, true
	}
	p, ok := intendedRoutePolicy["* "+r.Pattern]
	return p, ok
}

type routeExpectation struct {
	class  string
	tenant bool
}

func parsePolicy(t *testing.T, policy string) routeExpectation {
	t.Helper()
	policy = strings.TrimSuffix(policy, "+grant")
	class, scope, ok := strings.Cut(policy, "/")
	if !ok || (scope != "t" && scope != "g") {
		t.Fatalf("malformed policy %q", policy)
	}
	switch class {
	case "public", "internal", "auth", "op", "admin", "adjust":
	default:
		t.Fatalf("unknown policy class %q", class)
	}
	return routeExpectation{class: class, tenant: scope == "t"}
}

// allowedFor reports whether the caller passes the route's authorization
// layer under the intended policy.
func (e routeExpectation) allowedFor(c authzCaller, method string) bool {
	switch e.class {
	case "public":
		return true
	case "internal":
		return false
	}
	if c == callerAnonymous {
		return false
	}
	if c == callerForeign && !e.tenant {
		return false
	}
	switch e.class {
	case "auth":
		return true
	case "op":
		return c == callerAdmin || c == callerDeployer || c == callerForeign
	case "admin":
		return c == callerAdmin || c == callerForeign
	case "adjust":
		return c == callerAdmin || c == callerForeign || c == callerAdjuster ||
			(c == callerDeployer && (method == http.MethodGet || method == http.MethodHead))
	}
	return false
}

// concretePath fills route parameters with stable placeholder values.
func concretePath(pattern string) string {
	replacer := strings.NewReplacer(
		"{apid}", "ap-1", "{connection}", "conn-1", "{rid}", "resp-1", "{target}", "model-1",
		"{gcpProject}", "proj-1", "{gcpLocation}", "global", "{gcpPublisher}", "google",
		"{baicVersion:^v[0-9][A-Za-z0-9._-]{0,31}$}", "v1beta",
		"{baicTarget}", "global:fetchQuotaStatus",
		"{baicGlobalMethod:^v[0-9][A-Za-z0-9._-]{0,31}:fetchLicenses$}", "v1beta:fetchLicenses",
		"{v1betaMethod:^v[0-9][A-Za-z0-9._-]{0,31}:[A-Za-z0-9_]+$}", "v1beta:recordTelemetry",
		"{arnPrefix}", "arn:aws:bedrock:us-east-1:123456789012:inference-profile",
		"{arnName}", "us.anthropic.claude-sonnet-4-6-v1:0",
		"{agent}", "agent-1", "{version}", "v1",
		"{id}", "id-1", "{clientId}", "client-1", "{userId}", "principal-"+strings.Repeat("0", 64),
		"{namespace}", "dev-team-notes",
		"{kind}", "user", "{provider}", "provider-1", "{binding}", "binding-1", "{modelId}", "model-1",
		"{run_id}", "run-1", "{instanceId}", "instance-1", "{deployment}", "deployment-1",
		"{group}", "tier-group",
		"{adj_id}", "adj-1",
		"{adj_prefix}", "budget:id-1",
		"{adj_digest}", strings.Repeat("0", 64),
		"{roster_id}", "default",
	)
	path := replacer.Replace(pattern)
	if strings.HasSuffix(path, "/*") {
		path = strings.TrimSuffix(path, "*") + "v1/models"
	}
	return path
}

// authzErrorCode extracts the API error code, if the body is one.
func authzErrorCode(body []byte) string {
	var e struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &e)
	return e.Code
}

// policyDenial reports whether a response is the authorization layer
// refusing the caller (as opposed to a handler-level validation, grant or
// not-found outcome, which is acceptable for an allowed caller).
func policyDenial(status int, code string) bool {
	switch {
	case status == http.StatusUnauthorized:
		return true
	case status == http.StatusForbidden:
		switch code {
		case "ROLE_REQUIRED", "DEPLOYMENT_SCOPE_REQUIRED", "FORBIDDEN", "ADMIN_REQUIRED", "RESOURCE_FORBIDDEN":
			return true
		}
	}
	return false
}

func TestEveryMountedRouteHasAnIntendedPolicy(t *testing.T) {
	s := newAuthzServer(t)
	var missing []string
	for _, r := range walkRoutes(t, s.handler) {
		policy, ok := policyFor(r)
		if !ok {
			missing = append(missing, r.key())
			continue
		}
		parsePolicy(t, policy)
	}
	if len(missing) > 0 {
		t.Fatalf("routes mounted without an entry in intendedRoutePolicy:\n  %s", strings.Join(missing, "\n  "))
	}
}

// TestRouteAuthorizationMatrix sends every mounted route a request as each
// caller and checks the authorization outcome against intendedRoutePolicy.
func TestRouteAuthorizationMatrix(t *testing.T) {
	routes := walkRoutes(t, newAuthzServer(t).handler)
	type failure struct{ route, caller, detail string }
	var failures []failure
	for _, caller := range authzCallers {
		// The in-process limiter allows 200 requests per caller per minute.
		for start := 0; start < len(routes); start += 150 {
			end := min(start+150, len(routes))
			s := newAuthzServer(t)
			for _, route := range routes[start:end] {
				if route.Method == http.MethodConnect || route.Method == http.MethodTrace || route.Method == http.MethodOptions {
					continue // CORS short-circuits OPTIONS; CONNECT/TRACE only exist on catch-all mounts
				}
				policy, ok := policyFor(route)
				if !ok {
					continue // reported by TestEveryMountedRouteHasAnIntendedPolicy
				}
				want := parsePolicy(t, policy)
				token := ""
				if caller != callerAnonymous {
					token = string(caller)
				}
				body := ""
				if route.Method != http.MethodGet && route.Method != http.MethodHead && route.Method != http.MethodDelete {
					body = "{}"
				}
				timeout := 2 * time.Second
				if route.Pattern == "/events/stream" {
					timeout = 200 * time.Millisecond
				}
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				req := authzRequest(route.Method, concretePath(route.Pattern), token, body).WithContext(ctx)
				if route.Method == http.MethodPut || route.Method == http.MethodDelete {
					req.Header.Set("If-Match", `"1"`)
				}
				rec := httptest.NewRecorder()
				s.handler.ServeHTTP(rec, req)
				cancel()
				code := authzErrorCode(rec.Body.Bytes())
				allowed := want.allowedFor(caller, route.Method)
				switch {
				case want.class == "internal":
					if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusServiceUnavailable {
						failures = append(failures, failure{route.key(), string(caller), fmt.Sprintf("internal route answered %d %s without its shared secret", rec.Code, code)})
					}
				case allowed && policyDenial(rec.Code, code):
					failures = append(failures, failure{route.key(), string(caller), fmt.Sprintf("want allowed (%s), got %d %s", policy, rec.Code, code)})
				case !allowed && caller == callerAnonymous && rec.Code != http.StatusUnauthorized:
					failures = append(failures, failure{route.key(), string(caller), fmt.Sprintf("want 401 (%s), got %d %s", policy, rec.Code, code)})
				case !allowed && caller != callerAnonymous && rec.Code != http.StatusForbidden:
					failures = append(failures, failure{route.key(), string(caller), fmt.Sprintf("want 403 (%s), got %d %s", policy, rec.Code, code)})
				}
			}
		}
	}
	sort.Slice(failures, func(i, j int) bool {
		if failures[i].route != failures[j].route {
			return failures[i].route < failures[j].route
		}
		return failures[i].caller < failures[j].caller
	})
	for _, f := range failures {
		t.Errorf("%-60s %-14s %s", f.route, f.caller, f.detail)
	}
}

// The accept handler also checks for an administrator, so the matrix cannot see
// a weakened route rule. Check the rules themselves.
func TestSchemaQuarantineRouteRules(t *testing.T) {
	cfg := api.RoutePolicyConfig{Rules: routeRules}
	const route = "/api/v1/mcp/connections/{id}/schema-quarantine"
	if got := cfg.Lookup(http.MethodGet, route).Access; got != api.RouteOperator {
		t.Errorf("GET rule = %s, want %s", got, api.RouteOperator)
	}
	if got := cfg.Lookup(http.MethodPost, route+"/accept").Access; got != api.RouteAdmin {
		t.Errorf("accept rule = %s, want %s", got, api.RouteAdmin)
	}
}
