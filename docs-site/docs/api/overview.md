---
title: API overview
description: Base paths, authentication, errors and the route groups of the AIPlex API.
---

# API overview

The AIPlex API is an HTTP/JSON service written in Go with the chi router. Management routes are under `/api/v1`. Client-facing routes (access-point model, MCP and skill endpoints, discovery) are at the server root.

## Authentication

Every `/api/v1` route requires a verified identity: a bearer token from a configured identity provider. Control-plane routes additionally require a role (for example admin for writes). In explicit development mode (`AIPLEX_DEV_MODE=true`, loopback listener only) requests proceed with development authentication.

```bash
curl -H "Authorization: Bearer $AIPLEX_TOKEN" https://aiplex.example.com/api/v1/instances
```

## Errors

Control-plane routes (`/api/v1/...`) answer an error as JSON:

```json
{
  "code": "PUBLIC_URL_REQUIRED",
  "message": "...",
  "request_id": "..."
}
```

`code` and `message` are present. `details`, `request_id` and `trace_id` appear when available. A few older routes answer some refusals in plain text without a code; the SDKs report those with the code `unknown`.

Under an access point (`/ap/{id}/...`), a refusal AIPlex produced carries its code in the `X-Aiplex-Error-Code` response header. Its body can be JSON, plain text or the error shape of the model or tool protocol. An error the provider produced and AIPlex relayed has no `X-Aiplex-Error-Code`.

Request IDs: `X-Aiplex-Request-Id` is on every managed dispatch response (under `/ap/{id}/`, `POST /api/v1/a2a/connections/{id}/invoke`, and native/shared dispatch routes) and is the `request_id` the usage ledger records. When an upstream provider or agent runtime sends `X-Request-Id`, AIPlex relays it as `X-Upstream-Request-Id` rather than overwriting `X-Aiplex-Request-Id`. `X-Request-Id` is on every response. `Retry-After` is sent with `429 RATE_LIMITED`, quota refusals that know when a window resets, and some `503` answers.

A length limit counts bytes of UTF-8 unless the page says characters in any script. The two differ only for text outside ASCII.

Updates to revisioned resources send the current revision in `If-Match`. A stale revision is rejected rather than overwritten, with the code `REVISION_CONFLICT`: status 409 for access points, budgets and the other revisioned resources, 412 for configuration objects, tenants and alert webhooks. A write without a revision is `428` with `REVISION_REQUIRED` or `PRECONDITION_REQUIRED`. Decide on the code, not the status. See [refusals in every client](/docs/library/control-plane-contract#refusals-in-every-client) for how the SDKs and the CLI classify these.

## Route groups

| Prefix | Purpose | Details |
| --- | --- | --- |
| `/healthz`, `/readyz` | Liveness and readiness | |
| `/api/v1/catalog`, `/api/v1/instances`, `/healthz` and others | Template catalog, deployed instances, probes, dashboard | [Platform](./platform.md) |
| `/api/v1/agents` | Agent registration and permissions | [Identity: agents](./identity-agents.md) |
| `/api/v1/usage` | Usage ledger records, summary, prices | [Usage](./usage.md) |
| `GET /api/v1/usage/requests/{id}/explanation` | Look up visible managed exchanges by request ID, including their inspection receipts | [Request evidence](../library/inspection-and-request-evidence.md#follow-a-managed-exchange) |
| `/api/v1/inspection` | Read adapter coverage or preview the effective policy for a stored route | [Route preview](../library/inspection-and-request-evidence.md#check-a-stored-route) |
| `/api/v1/fleet` | Manage rings and enrollments, record evidence, and decide whether to advance a rollout | [Routes and roles](../library/fleet-rollouts.md#routes) |
| `/api/v1/access-points` | Access point management | [Access points](./access-points.md) |
| `/api/v1/overview` | Single pane: callers, access points, connect | [Overview pane](./overview-pane.md) |
| `/api/v1/iam` | Roles, role bindings, principal validation, native governance | [IAM](./iam.md), [Identity: agents](./identity-agents.md) |
| `/api/v1/llm` | Model surfaces, routes, providers, usage, batches | [Model surfaces](./model-surfaces.md), [Model batches](./model-batches.md), [LLM routes](./llm-routes.md) |
| `/api/v1/mcp/connections` | Tool connections and OAuth | [MCP connections](./mcp-connections.md) |
| `/api/v1/a2a`, `/api/v1/skills` | Agent cards, delegations, skill servers, invocations | [A2A connections](./a2a-connections.md), [Skills](./skills.md) |
| `/api/v1/clients` | ClientPlex registrations, destinations and plans | [Clients](./clients.md) |
| `/api/v1/network` | Deployment intents, plans and profiles | [Network](./network.md) |
| `/api/v1/dashboard` | Stats and policy denials | |
| `/api/v1/runs` | Tape-backed run projection and operator actions | [Runs](./runs.md), [Durable runs](../guides/runs.md) |
| `/api/v1/modules` | Enabled modules and their contracts | |
| `/api/v1/quota` | QuotaPlex inspection and administration (opt-in) | [Quota](./quota.md) |
| `/auth/consent`, `/auth/token-hook` | Hydra consent and token hook webhooks | |
| `/events/stream` | Server-sent events for the Console | |
| `/v0.1/servers` | MCP registry listing (MCPlex) | |
| `/a2a/{instanceId}/.well-known/agent.json` | Agent Card (A2APlex) | |
| `/skills/{instanceId}/.well-known/skills.json` | Skills manifest (SkillsPlex) | |
| `/ap/{id}/…` | Access-point endpoints | [Access points](../library/access-points.md#routes) |

The Go, TypeScript, and Python [SDKs](../reference/sdk.mdx) wrap these routes.
