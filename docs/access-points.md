# Access points and the single pane

An access point is a tenant resource that gives a group of callers one stable URL,
`https://<aiplex>/ap/{id}/…`, in front of models, tools and skills. The URL is an
enforcement point. Before a request reaches a model or a tool, the access point checks
who the caller is, whether that kind of caller may use the access point, and whether
the caller is in its subjects. A QoS block ties the access point to QuotaPlex controls.
The single pane is the overview API and the `aiplex who` and `aiplex connect` commands,
which show every caller, what each can reach and why, and how to point a client at an
access point.
Quota controls are described in [managed QuotaPlex execution](quotaplex-integration.md).
Usage records carry `access_point_id` and `caller_kind`; see [usage ledger](usage-ledger.md).
Client profiles are described in [ClientPlex](clientplex.md).

## Create one with the CLI

`aiplex access-points create <id>` builds the access point from flags, so a reader does not need a
spec file for the common case. `--model name=surface[:native]` exposes a model of a saved model surface
under a client-facing name. `--tool <connection>` exposes every permitted tool of a tool connection, named
`<connection>__<tool>` to callers. Give at least one of them.

Who may call: with no `--allow-*` flag, every verified caller of the kinds in `--callers` (default
`user,agent,client`) is admitted. Otherwise a caller must match one of `--allow-users` (a subject, an email
the usage ledger knows, or a `principal-…` ID), `--allow-groups`, `--allow-agents` or `--allow-clients`.
On `aiplex dev`, a second caller from `aiplex dev token --user bob` has the email `bob@localhost`, so
`--allow-users bob@localhost` admits it. A caller that is not admitted gets `not found` from `aiplex connect team`.

`--allow-groups` names and `--allow-users` subjects are qualified with the identity provider you are signed in
with, and the output names it: `Allowed groups and users were resolved against your own identity provider <issuer>
(pool <pool>); use --group-provider <user-provider-id> for another.` A group matches on `{source, id}`, so a group
from one identity provider never matches a same-named group of another. To admit the groups or users of another
configured [user identity provider](user-identity-federation.md), add `--group-provider <user-provider-id>`: the
CLI reads the provider's `issuer` and `principal_pool` and qualifies every group and subject with them, as the
server does for a user that provider verified. A provider that does not exist is refused with exit code 4 before
anything is written. With `--group-provider`, give users by subject or `principal-…` ID; an email known to the usage
ledger cannot be tied to a provider, so any value containing `@` is refused, and a subject that contains `@` must be
given as its `principal-…` ID.

```sh
aiplex access-points create team --model mock-gpt=local-models --tool local-tools
aiplex access-points create ide --model gpt-4o-mini=openai --model claude=claude:claude-sonnet-4-5 --allow-groups eng
aiplex access-points create ci --model gpt-4o-mini=openai --callers agent --allow-agents ci-bot
aiplex access-points create bob-only --model mock-gpt=local-models --allow-users bob --update
aiplex access-points create entra-eng --model gpt-4o-mini=openai --allow-groups eng --group-provider entra
```

The output of the first command on `aiplex dev`, which has the `local-models` surface and the `local-tools`
connection seeded:

```text
Created access point team (revision 1): http://127.0.0.1:8080/ap/team

Next:
  aiplex connect team                 # client configuration
  aiplex access-points get team
```

The access point is created new; an existing ID is refused. `--update` replaces the whole specification of an
existing one at its current revision, which the CLI reads for you, so a concurrent change is rejected rather than
overwritten. Models, tools, allowed callers and other settings you do not give again are removed, including QoS
classes and expose lists set with `apply -f`. `--callers` returns to its default (`user,agent,client`), and with no
`--allow-*` flag every verified caller of those kinds is admitted. The output then says `Replaced access point …`
instead of `Created access point …`, and a second line names the revision the write expected and whether it was
read or pinned. `--expected-revision N` with `--update` pins that revision instead of reading it, so the write is
refused (exit 5) if the access point is no longer at revision N; `--expected-revision 0` requires that it does not
exist, and a positive value without `--update` is refused before any request (exit 2). `-o json` prints the saved
record either way. `--name` sets the display name. QoS classes
and expose lists are not flags: use `aiplex access-points apply -f <file>` for them, and the
[specification](#specification) below for the fields.

## Specification

```json
{
  "id": "ide-platform-team",
  "display_name": "IDE – platform team",
  "caller_kinds": ["user", "client"],
  "subjects": {
    "groups": [{"source": "example-source", "id": "platform-eng"}],
    "principals": [],
    "agents": [],
    "client_registrations": []
  },
  "models": [
    {"name": "gemini-2.5-pro", "surface_ref": "vertex-global", "native_model": "gemini-2.5-pro"}
  ],
  "tools": [{"connection_ref": "github"}, {"connection_ref": "search", "expose": ["search*"]}],
  "skills": [{"instance_ref": "runbooks"}],
  "qos": {
    "class": "interactive",
    "weight": 4,
    "limits": {"requests_per_minute": 120, "tokens_per_minute": 400000, "concurrency": 8},
    "budget_refs": ["platform-monthly"]
  }
}
```

| Field | Rules |
| --- | --- |
| `id` | `[A-Za-z0-9._-]`, 1 to 128 characters, starting with a letter or digit. It must equal the resource ID. |
| `caller_kinds` | One to three of `agent`, `user`, `client`. Unknown kinds are rejected. |
| `subjects` | Narrows who may call. An empty block admits every caller of an allowed kind. See [admission](#admission). |
| `models[]` | `name` is the client-facing name, `surface_ref` a saved model surface, `native_model` the model the surface lists. Names are unique. An optional top-level `bridge` translates supported client/provider wire formats. Instead of `surface_ref`/`native_model`, a model can list `backends` (surface and native model pairs, with optional per-backend `bridge`, `weight`, and `priority`) and a `routing` block for retry, fallback, circuit breakers, cost-aware ordering, and `routing.affinity` (`mode: "prefix_hash"`, `max_prefix_bytes`); `cache` turns on the exact-match response cache. All backends must share a common effective client wire set after optional `bridge` translation. See [reliability and routing](reliability-and-routing.md) and [model surfaces](model-surfaces.md). |
| `tools[]` | `connection_ref` names a saved tool connection. `expose` is an optional list of tool names or prefixes ending in `*`. Omitted means every tool the connection permits. `rules` is an optional list of [policy rules](tool-policy-rules.md) for calls through this access point; they run in addition to the connection's own rules, so an access point can only add restrictions. Rules are compiled when the access point is saved. |
| `skills[]` | `instance_ref` names a deployed skill instance. Requires the `skillsplex` module. |
| `agents[]` | `name` is the client-facing agent name and `connection_ref` names a saved native cloud agent connection (`agent-connection`, including `google-gemini-enterprise` and Vertex Reasoning Engines). Requires the `a2aplex` module. |
| `project` | Optional label, `[A-Za-z0-9._-]` up to 128 characters, set by an administrator. A [tenant budget](budgets.md) may select it in `members.projects`. It is trusted because only an administrator can set it; it is never read from a request. |
| `qos` | `class` (lower-case, up to 63 characters), `weight`, `limits` (`requests_per_minute`, `tokens_per_minute`, `concurrency`) and `budget_refs`. Rendered into QuotaPlex controls. See [QoS and quota](#qos-and-quota). |
| `labels` | Up to 16 trusted experiment tags (`key: value`), stored as `tags` on every usage record of an exchange through this access point. Keys are `[a-z][a-z0-9_.-]{0,31}`; values up to 64 characters of `[A-Za-z0-9_.:/@+() -]`, not `(other)`. A caller can add tags only with the `X-AIPlex-Tags` header for keys the operator allowed (`AIPLEX_TAG_KEYS_ALLOWED`), and cannot override a label. Filter and group usage by tag: see the [usage ledger](usage-ledger.md#tags). Invalid labels are refused on save as `labels`. |

Unknown fields are rejected. The API returns a validation error for any reference that
does not resolve in the tenant.

## Routes

Management routes are under `/api/v1`. Reads follow resource revision semantics. Writes
need the admin role.

Reads depend on the caller. Admins and deployers read the full resource. Any other verified
caller reads only the access points that admit it, and gets a view with `id`, `display_name`
and `endpoints` (the client-facing URLs). That view has no subject lists and no model or tool
lists. An access point that does not admit the caller answers `404`, the same as a missing
one. The route classes are in [authorization](authorization.md).

| Route | Purpose |
| --- | --- |
| `GET /api/v1/access-points` | List access points. |
| `GET /api/v1/access-points/{id}` | One access point, with its revision. |
| `PUT /api/v1/access-points/{id}` | Create or replace. Updates send the current revision in `If-Match`. |
| `DELETE /api/v1/access-points/{id}` | Delete. |
| `POST /api/v1/access-points/{id}/quota-plan` | Render the QoS block as QuotaPlex controls for review. Admin only. Does not activate anything. |
| `POST /api/v1/access-points/{id}/simulate` | [Preview a model route](reliability-and-routing.md#preview-a-route-before-deployment) with the signed-in administrator’s grants and an optional draft policy. Names the error code a refused call would get. |
| `GET /api/v1/access-points/{id}/routing` | Live routing state of the routed models in the API process that answers: each backend's circuit breaker and last outcomes, and the response-cache occupancy. Admin or deployer. See [reliability and routing](reliability-and-routing.md). |
| `POST /api/v1/access-points/{id}/cache/purge` | Remove the access point's cached answers (or one model's, with `?model=`) in the API process that answers. Admin only. |
| `GET /api/v1/overview/subjects?kind=agent\|user\|client` | Callers of one kind, with identity source, last seen, access points and a usage roll-up. Admin or deployer. The usage roll-up, last-seen times and ledger-derived subjects are admin only. A deployer gets the rest with those fields reported as unavailable. |
| `GET /api/v1/overview/subjects/{kind}/{id}` | Effective access of one caller, with the reason for each grant. Also `GET /api/v1/overview/subjects/{kind}?id=…` for IDs that contain `/`. |
| `GET /api/v1/overview/access-points/{id}` | Callers, resources, QoS and live usage of one access point. Usage is admin only. |
| `GET /api/v1/overview/access-points` | List access points with their counts and quota coverage. Query: `limit` (1 to 200, default 50) and `cursor`. The response has `access_points` (each with `id`, `display_name`, `caller_kinds`, `qos_class`, `counts` of `models`, `tools` and `skills`, and `quota_coverage`), `next_cursor` when more pages exist, and `skipped_invalid` counting stored records that fail to decode. With QuotaPlex on, `quota_coverage` also names models, tool connections and agents that no quota binding covers; calls to them are refused. |
| `GET /api/v1/overview/access-points/{id}/connect?client=…` | Ready-to-paste configuration for one client profile. Defaults to `generic`. The response includes an `endpoints` array (see below). Any verified caller the access point admits may call it; operators get the full response and other callers a reduced one (see `aiplex connect` below). |

Client-facing routes are at the server root, not under `/api/v1`. They use the
caller's own bearer token. A request without a verified identity is refused.

| Path under `/ap/{id}` | Protocol | Where the model is |
| --- | --- | --- |
| `POST /v1/chat/completions` | OpenAI Chat Completions | Body. |
| `POST /v1/responses` | OpenAI Responses | Body. |
| `GET /v1/responses[?model={model}]` (WebSocket upgrade) | OpenAI Responses WebSocket | Per `response.create` frame (optional `?model=` selects the surface when several serve the wire). |
| `POST /v1/embeddings` | OpenAI Embeddings | Body. |
| `POST /v1/moderations` | OpenAI Moderations | Body. Without a model, the default moderation model routes the request. |
| `POST /v1/images/generations`, `POST /v1/images/edits` | OpenAI Images | Body. The `model` form field for `edits`. |
| `POST /v1/audio/transcriptions`, `POST /v1/audio/translations` | OpenAI Audio | Body. The `model` form field for multipart requests. |
| `POST /v1/audio/speech` | OpenAI Audio | Body. |
| `POST /v1/messages`, `POST /anthropic/v1/messages` | Anthropic Messages (1P, Vertex, Bedrock Mantle, Azure AI Foundry) | Body. |
| `POST /v1/messages/count_tokens` | Anthropic token counting | Body. |
| `POST /v1beta/models/{model}:{method}` | Google GenAI | Path. |
| `POST /v1beta:recordTelemetry` | Google GenAI / Antigravity telemetry ping | None. Verifies caller admission and bounded JSON (`<= 256 KiB`), answers `200 {}` with zero model quota draw. |
| `POST /v1beta/cachedContents`, `POST /v1beta/interactions` | Google GenAI (Developer API creations) | Body (`models/{model}`). |
| `GET /v1beta/cachedContents`, and `GET`, `PATCH` or `DELETE` on `/v1beta/cachedContents/{id}` | Google GenAI | No model. See [model-less operations](#model-less-operations). |
| `GET` or `DELETE` on `/v1beta/interactions/{id}`, `POST /v1beta/interactions/{id}/cancel` | Google GenAI | No model. See [model-less operations](#model-less-operations). |
| `GET` or `DELETE` on `/v1/responses/{id}`, `POST /v1/responses/{id}/cancel` | OpenAI Responses | No model. See [model-less operations](#model-less-operations). |
| `POST /model/{model}/converse` and `POST /model/{model}/converse-stream` | Bedrock Converse | Path. Model IDs may contain `:` or canonical Bedrock inference-profile / foundation-model ARNs. |
| `POST /model/{model}/invoke` and `POST /model/{model}/invoke-with-response-stream` | Bedrock InvokeModel | Path. Model IDs may contain `:` or canonical Bedrock inference-profile / foundation-model ARNs. |
| `GET /v1/realtime?model={model}` (WebSocket upgrade) | OpenAI Realtime | Query. See [WebSocket sessions](#websocket-sessions). |
| `GET /ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent?model={model}` (WebSocket upgrade) | Gemini Live (Vertex Live) | Query. See [WebSocket sessions](#websocket-sessions). |
| `GET /v1/models` | OpenAI-shaped list | Anthropic-shaped when the request carries `anthropic-version`. Only models the caller may use. |
| `GET /v1beta/models` | Google GenAI list | Only models reachable through that protocol. |
| `POST /mcp`, `DELETE /mcp` | MCP Streamable HTTP | Aggregates every exposed tool as `{connection}__{tool}`, runs `schema_pin` verification on `tools/list` (`TOOL_SCHEMA_DRIFT`), and manages durable `MCP-Session-Id` lifecycle (`DELETE` returns `204` when `ResourceSessionStore` is wired; omits header for stateless `405`). Primitive `resources/*` and `prompts/*` remain `METHOD_NOT_FOUND` on the aggregate route. See [aggregate tools/list](#aggregate-toolslist). |
| `POST /mcp/{connection}`, `DELETE /mcp/{connection}` | MCP Streamable HTTP | Single connection with original tool names, `schema_pin` verification (`TOOL_SCHEMA_DRIFT`), durable `MCP-Session-Id` (`ResourceSessionStore`, `DELETE` revocation), and governed `resources/list`, `resources/read`, `resources/templates/list`, `prompts/list`, and `prompts/get` primitives. |
| `GET /v0.1/servers` | MCP registry listing | For clients that take a catalog URL. Served in the MCP Registry response shape (`servers[]` of `{server, _meta}`, `metadata.count`; server.json schema 2025-12-11) next to the AIPlex catalog members (`templates`, `total`, `page`, `page_size`). See [MCP Registry import](mcp-registry-import.md#related-the-access-points-own-registry-shaped-listing). |
| `GET /skills`, `POST /skills`, `GET /skills/{id}/bundle`, `GET /skills/{id}/trust`, `POST /skills/{id}/versions`, `PUT /skills/{id}/shares`, `POST /skills/{id}/fork` | Skill manifests & shared bundles | Lists exposed deployed skill servers alongside `shared_skills[]` filtered by caller sharing grants, `min_skill_trust_tier` and `skill_rules`; pulls digest-verified `SKILL.md` bundles (`403 SHARE_ACCESS_DENIED` or `TRUST_POLICY_DENIED` when refused) and records `plane=skillsplex` usage. Requires `skillsplex`. |
| `GET /agents`, `POST /agents/{agent}/invoke`, `GET /agents/{agent}/trust`, `POST /agents/shared`, `POST /agents/shared/{id}/versions`, `PUT /agents/shared/{id}/shares`, `POST /agents/shared/{id}/fork` | Native cloud & shared agents | Lists and invokes exposed `agents[]` connections and visible `shared_agents[]` under access-point admission, `min_agent_trust_tier`, `agent_rules`, pinned skill trust gates, project/label attribution, and QuotaPlex budgets. Requires `a2aplex`. |
| `GET /.well-known/agent.json` | A2A Agent Card | Caller-filtered, secret-free `AgentCard` combining visible `shared_agents[]` and admitted `agents[]` on this access point (`url` points to `<PublicURL>/ap/{id}/a2a`; never exposes credentials, `identity_ref`, `secret_ref`, or upstream endpoints). Requires `a2aplex`. See [Open A2A protocol gateway](a2a-skills-audit.md#open-a2a-protocol-gateway-well-knownagentjson-and-a2aagent). |
| `GET /a2a/{agent}/.well-known/agent-card.json` | A2A 0.3 Agent Card of one agent | Secret-free 0.3.0 card for one visible agent; `url` points to `<PublicURL>/ap/{id}/a2a/{agent}`. Hidden, quarantined and unknown agents get the same `404 AGENT_NOT_FOUND`. Requires `a2aplex`. See [A2A 0.3 clients](a2a-skills-audit.md#a2a-03-clients). |
| `POST /a2a/{agent}` | Open A2A JSON-RPC 2.0 | Strict JSON-RPC 2.0 gateway (`message/send`, `message/stream` for A2A 0.3; `tasks/send`, `tasks/sendSubscribe` with bounded terminal-validated SSE, `tasks/get`, `tasks/cancel`) against `ProviderA2A` (`"a2a"`) connections or `SharedAgent` targets, enforcing `ResourceTaskStore` CAS ownership (`a2a-task-owner`), `AccessPolicy`, sharing grants, trust rules, and `a2a:agent:{id}:{op}` scopes. Requires `a2aplex`. |
| `GET /.well-known/oauth-protected-resource`, `…/mcp`, `…/mcp/{connection}` | RFC 9728 metadata | Public. Points at the operator's authorization server. |

Batch and file operations (`/v1/batches`, `/v1/files`, `/v1/messages/batches`,
`/v1beta/batches`) are not routed through access points. See
[model batches](model-batches.md#access-points).

Provider SDKs that send their key in `x-api-key`, `x-goog-api-key` or `api-key` are
accepted on the routes listed in [caller authentication](model-providers.md#caller-authentication).
The header value is the AIPlex token. A token in a URL query parameter is refused on these
routes with a `401` in the wire's own error shape.

The Azure OpenAI shapes below `/ap/{id}` are listed here. They map onto the OpenAI wires
and use the same admission, model resolution, quota and ledger path.

| Path under `/ap/{id}` | Protocol | Where the model is |
| --- | --- | --- |
| `POST /openai/v1/chat/completions` | Azure OpenAI Chat Completions | Body. |
| `POST /openai/v1/responses` | Azure OpenAI Responses | Body. |
| `GET` or `DELETE` on `/openai/v1/responses/{id}`, `POST /openai/v1/responses/{id}/cancel` | Azure OpenAI Responses | No model. See [model-less operations](#model-less-operations). |
| `POST /openai/v1/embeddings` | Azure OpenAI Embeddings | Body. |
| `POST /openai/deployments/{deployment}/chat/completions` | Azure OpenAI Chat Completions (deployment shape) | Path. See [Azure OpenAI paths](#azure-openai-paths). |
| `POST /openai/deployments/{deployment}/embeddings` | Azure OpenAI Embeddings (deployment shape) | Path. See [Azure OpenAI paths](#azure-openai-paths). |

The same metadata is also served at the root as `/.well-known/oauth-protected-resource/ap/{id}/mcp`
and `…/ap/{id}/mcp/{connection}`.

## How a caller is classified

The caller kind is derived from the verified identity. The request cannot set it.

| Kind | When |
| --- | --- |
| `agent` | The token carries a delegated actor (RFC 8693 `act`), or the principal is a workload identity rather than a workforce user. |
| `client` | The verified authorized party (`azp`) equals the ID of a ClientPlex registration in the tenant. |
| `user` | Otherwise. |

Precedence is `agent`, then `client`, then `user`. The client ID is resolved
separately, so an agent or user that presents a registered client is still attributed
to that client.

## Admission

Admission runs before any model or tool work.

1. `caller_kinds` must include the caller's kind.
2. Identity constraints (`principals`, `groups`, `agents`) are one constraint. Any one of
   them admits. Groups match on `{source, id}` against the verified group view. Missing
   or malformed groups never match.
3. `client_registrations` is a separate constraint. When it is set, the caller must
   present one of the listed registrations.
4. When both constraints in 2 and 3 are set, the caller must satisfy both.

An empty `subjects` block admits every caller of an allowed kind.

A client registration identified only by a public OAuth client ID is attribution, not a
security boundary. Any holder of a user token issued to that public client presents the
same authorized party.

## Model requests

The model name selects the route to a saved surface. The request is then handed to the
existing client facade and managed native handler, so credentials, quota admission and
the usage ledger are the ones already in place.

A model with `backends` (or a `routing` or `cache` block) goes through the router
described in [reliability and routing](reliability-and-routing.md): each attempt is one
pass through this same path for one backend, with that backend's grants, capacity
admission, quota lease and credential.

A model is reachable through a protocol when its surface speaks that protocol natively or when an opt-in cross-protocol `bridge` is configured on the model (`AccessPointModel.bridge`) or individually per routed backend (`backends[].bridge` — `genai-to-anthropic`, `openai-chat-to-anthropic`, `anthropic-to-openai-chat`, or `anthropic-to-genai`; see [model surfaces](model-surfaces.md)). A request that uses a wire protocol outside the model's effective client wire set returns `400 PROTOCOL_MISMATCH` in that protocol's own error shape, and the message lists the paths that do serve the model.

### Check a Business AI Code gateway alias

Use the exact model name the client sends. For example, if the client requests
`flash` and the surface `baic` serves experience `base-medium`, create the mapping
with `--model flash=baic:base-medium`. Set the quota binding's `model` to
`base-medium`. Set `model_version` to the provider's independently verified
`modelVersion` for that experience. Never infer it by stripping a suffix.

If the verified version is `base`, check the saved configuration before rollout.

```sh
aiplex access-points simulate ide --model flash --expect-baic-version base
```

This requires an administrator with `aiplex:quota:simulate`. The command succeeds
only when every backend passes the [route preview](reliability-and-routing.md#preview-a-route-before-deployment)
for both generate and stream-generate, and the bindings of both pin this version.
A missing client alias, missing binding, version mismatch or quarantine fails the
check. Without the flag, simulate checks the same bindings and limits but not the
version. The preview makes no provider call and reserves no quota. It checks the
saved pins against your evidence. Live provider behavior and the grants of other
users still need a separate test.

### Admission is not a grant

Admission lets a caller reach the access point. It does not let the caller use a model. A
caller with no operator role (an admin or deployer gets the grants with the role) also needs
its own grants, set by an operator:

| Grant | For |
| --- | --- |
| `llm:model:{model}` | The model, for example `llm:model:mock-gpt`. |
| `llm:surface:{surface}:*` | The model surface that serves it, for example `llm:surface:local-models:*`. A single operation can be granted instead of `*`. |

```sh
aiplex agents user-scopes get  <principal-id>
aiplex agents user-scopes set  <principal-id> --scopes llm:model:mock-gpt,llm:surface:local-models:*
```

`user-scopes set` replaces the caller's whole list, so include what `get` shows. Without
`--expected-revision` it is apply (see [naming](naming.md)): it reads the current list and its
revision, prints on stderr which grants the write removes and adds, then writes at that revision.
A grant another admin added or revoked after your `get` is therefore replaced as well. To write
only if the list is still the one `get` showed, pass the revision it printed:
`--expected-revision N` sends N, never reads a newer one, and a changed list is refused with exit
code 5 (`412 REVISION_CONFLICT`) and nothing written. The output says `Replaced grants` (or
`Created grants` when no list was stored). In the Go SDK, `SetUserScopes` is the apply form and
`SetUserScopesAtRevision` the pinned one.

Having only `llm:model:{model}` is not enough: the call is still refused. A caller that is admitted but
missing grants gets `403` in the wire's own error shape (`permission_error` on OpenAI-style
wires), and the message names every missing grant and the command above with the caller's
principal ID. A caller that is not admitted does not get that message: it gets the same answer
as before, which does not say whether the access point exists. `GET /v1/models` lists only models
the caller holds `llm:model:{model}` for and that are not unconditionally denied by [access policies](access-policies.md); it does not check the surface grant. The field `granted_protocols` of each model does: it names the protocols on which the caller also holds the grant of the surface operation that a call becomes, the streamed one if there is one. It is a statement about grants, not about budgets or the provider.

Access points also enforce the tenant, access-point, and surface [access-policy](access-policies.md) stack fail closed before quota or dispatch (`403 ACCESS_POLICY_DENIED`, or `503 ACCESS_POLICY_UNAVAILABLE` when policy state or required group membership cannot be verified). ClientPlex registrations can also reference an access point directly as `destination_ref` (`/ap/{id}`).

Other model errors:

| Status and code | Meaning |
| --- | --- |
| `403 permission_denied` | The caller is admitted but lacks a model, surface or agent grant. The message lists them. |
| `403 ACCESS_POLICY_DENIED` | A tenant, access-point, or model-surface `access-policy` rule denied the request. |
| `503 ACCESS_POLICY_UNAVAILABLE` | Access policies could not be read/evaluated, or verified group membership is unavailable for a group-targeted rule. |
| `404 MODEL_NOT_FOUND` | The model is not in the access point, or the caller may not use it. For a caller the access point admitted, the refusal is recorded in the usage ledger: status `error`, `error_class` `model_not_found`, operation `unknown-model`, the requested name as `model_id` (control characters dropped, at most 128 characters), no usage and no cost. A caller the access point does not admit, or that is not authenticated, gets its refusal with no ledger record, so strangers cannot fill the ledger. |
| `404 UNSUPPORTED_OPERATION` | A GenAI operation that the surface does not implement. |
| `503 SURFACE_UNAVAILABLE` | The surface cannot be resolved right now. |
| `503 QUOTA_COVERAGE_UNAVAILABLE` | No quota binding names this surface, model and operation, so nothing would meter the call. Add a binding for it to the [quota configuration](quotaplex-integration.md). |
| `503 QUOTA_CONFIGURATION_INACTIVE` | The binding exists but its policy is not active, or the binding is quarantined after an [overrun](quotaplex-integration.md#respond-to-an-overrun). With a `Retry-After`, a newer policy has replaced the one of this replica: the call was not sent, and a later try reaches a new replica. |
| `503 QUOTA_BOUNDS_UNAVAILABLE` | The binding's `provider_limits` are missing or expired, or they do not fit the request. AIPlex does not send a call whose largest cost it cannot state. |
| `503 QUOTA_TARGET_UNAVAILABLE` | The binding names another provider, billing project or region than the surface. |
| `503 QUOTA_ACCESS_POINT_UNCOVERED` | The access point has a `qos` block, but no quota control matches it. |
| `503 MODEL_ALIAS_UNSUPPORTED` | The client name differs from `native_model`, and the wire and surface cannot rewrite the name (see the aliasing table). |
| `404 MODULE_DISABLED` | The `llmplex` module is off. |
| `413 REQUEST_TOO_LARGE` | The body exceeds 8 MiB. |
| `400 QUOTA_UNBOUNDED_REQUEST` | The request has a part whose cost the [metering profile](model-metering-profiles.md) of the binding cannot limit, for example a server-side tool or no output limit. The message names it. |

Model aliasing is limited. The client name may differ from `native_model` only when the
access point can rewrite it. Each wire rewrites the name in one place:

| Wire | Alias allowed | How the name is rewritten |
| --- | --- | --- |
| GenAI (`:method` paths) | Yes | The path. |
| Bedrock Converse and InvokeModel | Yes | The path segment. |
| OpenAI Realtime | Yes | The `model` query parameter. |
| OpenAI Chat Completions, OpenAI Responses, OpenAI Embeddings, Anthropic Messages (JSON bodies) | Yes, when the surface protocol is one of: OpenAI Chat, OpenAI Responses, Anthropic Messages, OpenAI Embeddings, GenAI, Bedrock Converse, Bedrock InvokeModel, OpenAI Realtime | The body's `model` value only. Other body fields are not changed. |
| OpenAI Images and Audio (JSON bodies) | Yes, when the surface protocol is one of the list above, or an OpenAI Images or OpenAI Audio surface. Moderations surfaces are not. | The body's `model` value. |
| OpenAI Images and Audio (`multipart/form-data` bodies: image edits, audio transcriptions and translations) | Yes, on the same surfaces as the JSON bodies | The `model` form field only; see below. |
| Gemini Live (WebSocket) | No | Not rewritten. The request returns `503 MODEL_ALIAS_UNSUPPORTED`. |
| OpenAI Moderations | No | Not rewritten. |

The response keeps the provider's native model name in every case. The client sees its own name
only in the request.

Multipart rewriting. The access point has already read the whole request (at most 8 MiB, else
`413 REQUEST_TOO_LARGE`, whichever name is used) before it routes, and the rewrite is one forward
pass over that body that copies every byte through unchanged except the value of the `model`
field: file contents, file names, part content types, other fields, their order, the boundary,
the preamble and the epilogue. The rewriter keeps no part and no file; beyond the rewritten copy
of the request (about the size of the request, so the 8 MiB bound is the ceiling) it holds a
64 KiB read buffer, one part's header block (at most 16 KiB) and the model value (at most
1 KiB). It does not matter where the `model` field sits: a field that follows a file part is
rewritten the same way and nothing is re-read or held back to find it. The rewritten request has
the same `Content-Type` (so the same boundary) and a `Content-Length` equal to the new body.
The delegated request carries the native model, so grants, quota bindings, pricing, metering and
the ledger see the same request whether the client used the alias or the native name.

Strict multipart subset. Every `multipart/form-data` request on the image and audio routes, with
an alias or with the native name, is checked by the same parser before anything is forwarded (the
gateway runs it again on every upload it spools, so a surface called directly gets the same
answer). Providers parse the forwarded bytes with their own libraries, and libraries disagree
about the corners of the format; admission, grants and metering use the model this parser reads,
so only bodies that Go's `mime/multipart` and `python-multipart` (FastAPI, vLLM) read identically
are accepted. The `Content-Type` must be `multipart/form-data` with exactly one plain `boundary`
parameter and no other (no `boundary*`, no `charset`). The body must begin with the opening
delimiter (no preamble) and end with the closing delimiter, optionally followed by one CRLF (no
epilogue). Every part needs exactly one `Content-Disposition: form-data` with a plain `name` and,
for a file, a non-empty plain `filename`. Refused on every part, not only the model part: `name*`,
`filename*` without a plain `filename` beside it, continuations (`name*0`), duplicate or unknown
parameters, backslash escapes inside quoted values, folded headers, and a
`Content-Transfer-Encoding`. File names with non-ASCII characters are accepted when sent as raw
UTF-8 inside `filename="..."`, which is what Node's undici, `requests` with urllib3 2.x, curl and
Go's `mime/multipart` send (checked here for undici, requests 2.34 with urllib3 2.8, and curl
8.5; httpx, which the OpenAI Python SDK uses, was not installed to check). A client that sends
only the RFC 2231 form (`filename*=UTF-8''...` and no plain `filename`, as older urllib3 1.x did)
is refused with `400`: `filename*` is accepted only beside a plain `filename`, and `name*` never. A backslash anywhere in
a quoted parameter is refused, because accepting escapes is exactly where parsers disagree: a file
name that contains a backslash or a double quote (httpx writes `back\slash.wav` as
`filename="back\\slash.wav"`, Go writes a quote as `\"`) is refused with `400`; rename the file.
A request with more than one `Content-Type` header is refused, and exactly the validated
`Content-Type` is forwarded; the gateway sets `Content-Length` itself from the spooled body and
copies neither `Content-Length` nor `Transfer-Encoding` from the caller.

A multipart request is refused with `400 INVALID_REQUEST` and nothing is forwarded when: the
`Content-Type` has no boundary or a boundary over 70 characters; the body is truncated or has no
closing delimiter; a part header block is larger than 16 KiB, is not CRLF-terminated or lacks a
single `Content-Disposition: form-data` with a name; there is no `model` field or more than one
(even with the same value); the `model` part has a filename, a transfer encoding, a content type
other than `text/plain` (UTF-8), is empty, is longer than 1 KiB or spans more than one line; or the
standard multipart parser, which the upstream hop uses, does not read the same field. Other
spellings of the field (`Model`) are not the model field and are refused downstream. Line breaks
other than CRLF are not accepted.

Not covered: uploads over 8 MiB through an access point (they are refused, as before, though the
gateway itself accepts larger uploads on a surface called directly), and Bedrock and Realtime,
which rewrite the path or query. Rewriting was verified against local recording upstreams (unit, handler and end-to-end tests);
no live OpenAI or compatible service was called.

Two checks run when the access point is saved. An alias (a `name` that differs from
`native_model`) is refused with `400` on `models/{n}/name` unless the surface protocol allows
rewriting, as listed above. A model entry is also refused when its surface cannot serve the
native model.

### Path translation

Wire paths are the vendor-default paths. Some surfaces expose the same operation at another
path, and the access point translates the wire path to the path the surface's client facade
accepts:

| Surface | Wire | Translated path |
| --- | --- | --- |
| `azure-openai` | Chat Completions | `/openai/v1/chat/completions` when the surface installs `azure.v1.chat-completions`. Otherwise `/openai/deployments/{native model}/chat/completions` when it installs `azure.deployments.chat-completions`. |
| `azure-openai` | Responses | `/openai/v1/responses` when the surface installs `azure.v1.responses`. |
| `openai-compatible` | Chat Completions | `{base_path}/chat/completions`, with `base_path` defaulting to `/v1`. |

Every other surface and wire pair keeps the wire path. A wire that the surface does not
install is refused.

### Save-time rejection

An access point is rejected when a model entry can never be served. For each model entry,
the save requires all of the following:

- The surface's protocol is served by at least one access-point wire. Otherwise the save
  fails with `model surface … protocol … is not served by any access-point wire protocol`.
- At least one wire that reaches the surface passes the facade path check for the native
  model. Otherwise the save fails with `model surface … cannot serve native model …`. For
  example, an Azure surface that installs neither Chat Completions operation cannot be used
  with the Chat Completions wire.
- The native model is listed on the surface.
- A `name` that differs from `native_model` is allowed only on a surface whose body can be
  rewritten (see the aliasing table above).

### Azure OpenAI paths

The Azure OpenAI routes map to the access point's OpenAI wires. The `api-version` query
parameter is accepted and dropped. The surface pins its own version, so a caller cannot choose it.

- On the deployment shapes, the `{deployment}` path segment is the access point's model name.
  A `model` value in the JSON body must equal the deployment. Otherwise the request is refused
  with `400 INVALID_REQUEST`. If the body has no `model`, the native model name is added to it.
- On the `/openai/v1/...` shapes, the model comes from the body, as on `/v1/...`.
- The `api-key` header is accepted as the AIPlex token. An `Authorization` header that differs
  from it is refused with `401`. The two are never merged.

### Model-less operations

Some operations name no model. Their resource is addressed by ID (Responses retrieve, cancel
and delete; cached contents and interactions get, update, cancel and delete), or the
project-wide cached-content list is requested. The access point serves them by this rule:

1. Among the access point's surfaces that speak the wire and have installed the operation,
   an ID-addressed operation goes to the one surface through which the caller created the
   resource. The binding is resource ownership, the same one `previous_response_id` uses. If
   no surface owns the resource, the response is `404` in the caller's own error shape, the
   same as a resource that does not exist. If several surfaces own it, the response is `409`.
2. An operation with neither a model nor an ID (the cached-content list) is served only when
   exactly one surface qualifies. Otherwise the response is `400`, and the message names the
   ambiguity. The gateway also requires the explicit shared-listing grant.

Admission, native errors, quota and ledger dimensions, and the operation scope check are the
same as for every other access-point model request.

Model surface protocols map to wire protocols as follows: `openai-chat` to Chat
Completions, `openai-responses` to Responses, `anthropic-messages` to Messages (and token
counting), `google-genai` to GenAI, `bedrock-converse` to Bedrock Converse, `bedrock-invoke` to
Bedrock InvokeModel, `openai-realtime` to OpenAI Realtime, `openai-embeddings` to Embeddings,
`openai-moderations` to Moderations, `openai-images` to Images and `openai-audio` to Audio.
Gemini Live is served from `google-genai` surfaces.

A wire is reachable only through a surface that speaks its protocol. The model name is read
from the place shown in the route table above. A request that names no model where one is
required is refused.

Model names may contain letters, digits, `.`, `_`, `@`, `/`, `:` and `-`. The colon is
allowed because Bedrock model IDs use it.

**Model lists and connect output.** The `protocols` field of each model in `GET /v1/models` and
`GET /v1beta/models` lists only the wires that the access point serves for that model. The
`aiplex connect` output uses the same list. A wire that the surface's protocol could reach, but
that the surface does not install for the native model, is left out. Discovery therefore never
advertises an endpoint that refuses every request.

**Load failures.** The quota-plan, overview and connect routes answer for a saved access point
that cannot be read:

| Status and code | Meaning |
| --- | --- |
| `404 NOT_FOUND` | The access point does not exist. |
| `409 ACCESS_POINT_INVALID` | The stored record loads but does not validate. Re-save it. |
| `503 ACCESS_POINT_UNAVAILABLE` | The store failed. The access point may exist. Retry. |

**Validation errors.** A rejected save returns `400 INVALID_SPEC`. `details.field` names the
offending field as a slash-separated path, for example `models/1/surface_ref`, `caller_kinds/0`,
`qos/scope` or `subjects/principals`. The field is absent when the error has no field. A referenced
resource that cannot be read returns `503 RESOURCE_STORE_UNAVAILABLE`, not a field error.

## Tool requests

Each `tools/call` goes through the managed tool path: connection policy, the caller's
`mcp:tools:` grant, policy rules (the connection's, then the access point's), quota, the
upstream credential and the usage ledger. See
[tool connection auth](tool-connection-auth.md) and
[policy rules on tool calls](tool-policy-rules.md). In `enforce` mode, a tool whose schema drifted is refused until an administrator accepts a digest; see [schema drift quarantine](tool-connection-auth.md#schema-drift-quarantine).

The MCP endpoints accept `POST` for JSON-RPC 2.0 requests and, when durable session state (`ResourceSessionStore`, kind `mcp-session`, default 30m TTL, max 4096 sessions) is wired, accept `DELETE` with `MCP-Session-Id` to revoke the session (`204 No Content`). When no session store is configured and `MCP-Session-Id` is omitted, stateless `POST`-only behavior is preserved (other methods return `405`). The `POST` body must be `application/json`. Browser origins are checked against the public URL's own origin and against `CONSOLE_ORIGINS`. A value of `*` in `CONSOLE_ORIGINS` accepts any origin.

### Durable sessions (`MCP-Session-Id`), schema pinning (`schema_pin`), and primitives

- **Ownership-bound sessions (`ResourceSessionStore`)**: `initialize` mints an `MCP-Session-Id` bound to `(tenant_id, principal_id, actor_id, access_point_id, connection_id)` (`_aggregate` on `POST /mcp`). Subsequent requests verify ownership and touch TTL via optimistic CAS (`Touch`); cross-tenant, cross-principal, cross-actor, or cross-connection session reuse fails closed with `403 SESSION_FORBIDDEN`, expired sessions return `401 SESSION_EXPIRED`, and revoked or missing sessions return `404 SESSION_NOT_FOUND`.
- **Tool schema pinning (`tool-connection.schema_pin`)**: an optional `SchemaPinPolicy` (`mode`: `"enforce"` or `"audit"`, `pins`: up to 4096 `tool -> sha256:<64-hex>` digests of canonical `{name, description, inputSchema, annotations}`). When `"enforce"` is configured, any modified or unpinned tool returned by `tools/list` fails closed with `502 TOOL_SCHEMA_DRIFT` (`mode: "enforce"` requires a non-empty `pins` map). Both `"enforce"` and `"audit"` emit content-free `tool.schema_drift` alerts on mismatch.
- **Governed MCP primitives (`resources/*` and `prompts/*`)**: on single-connection endpoints (`POST /ap/{id}/mcp/{connection}` and `POST /api/v1/mcp/connections/{id}/invoke`), AIPlex supports `resources/list`, `resources/read`, `resources/templates/list`, `prompts/list`, and `prompts/get` (`MaxPrimitiveBodyBytes = 1 MiB`, duplicate JSON keys and batches rejected, `resources/read` URIs capped at `2048` bytes and blocked against `javascript:`/`vbscript:` schemes, userinfo, backslashes, and control characters). Every primitive request checks scopes (`mcp:resources:*`, `mcp:resources:list`, `mcp:resources:read`, `mcp:prompts:*`, `mcp:prompts:list`, `mcp:prompts:get`, or `mcp:tools:{allowed}` / `mcp:tools:*`), compiled `AccessPolicy`, QuotaPlex prepare/settle, and `UsageLedger` recording. Aggregate `POST /ap/{id}/mcp` leaves primitive methods returning `METHOD_NOT_FOUND`.

Protocol versions implemented:

| Version | Status |
| --- | --- |
| `2025-11-25` | Supported. The default for `initialize` when the client's version is not supported. |
| `2025-06-18` | Supported. |
| `2025-03-26` | Supported. Used when the `MCP-Protocol-Version` header is absent. |

- An `initialize` request with a version this endpoint does not support is answered
  with `2025-11-25`, the newest version supported here. The client decides whether to
  continue.
- A request whose `MCP-Protocol-Version` header names a version this endpoint does not
  support is rejected with HTTP 400. The JSON-RPC error lists the supported versions in
  its `data.supported` field. This is the fallback signal for clients that send a newer
  revision.

Tool endpoints return `404` when the `mcplex` module is off. A connection that the access
point does not expose returns a JSON-RPC error.

## WebSocket sessions

Two session endpoints are mounted under `/ap/{id}`. Both are GET upgrades:

- OpenAI Realtime: `GET /ap/{id}/v1/realtime?model={model}`.
- Gemini Live: `GET /ap/{id}/ws/google.cloud.aiplatform.v1.LlmBidiService/BidiGenerateContent?model={model}`.

Rules that the code enforces:

- The query must carry exactly one `model` parameter, and the upgrade must have an empty
  body. Otherwise the request fails before the upgrade with `400 INVALID_REQUEST`.
- Refusals before the upgrade (unknown model, protocol mismatch, missing quota controls) are
  ordinary HTTP errors in the endpoint's own error shape.
- The access point rewrites the query to the surface's native model name before the native
  gateway dials. For Gemini Live the native gateway requires the `setup` message's model to
  name the same model as the query, after model normalization. When `name` differs from
  `native_model`, `setup.model` must therefore be the native name.
- [Session metering](model-providers.md#websocket-sessions) admits one request and
  holds a concurrency permit per session by default. Token counts are advisory
  in this mode. With token metering configured, Gemini Live uses allowance
  windows and Realtime admits each response. See [voice setup](voice.md) for
  microphone input, playback and a session budget.

**Responses WebSocket mode is not routed through access points.** The `openai-responses`
wire has only `POST /v1/responses`, and no access-point route is registered for the
Responses WebSocket upgrade. The source comments give no reason. One likely reason, which is
an inference rather than a stated reason: access points select the model from the upgrade
request's `?model=`, while Responses WebSocket mode selects it per `response.create` event,
so an access point cannot pin the model at connect time. The native gateway still serves the
operation at `GET /api/v1/llm/gateway/{id}/v1/responses` for a surface, under the same
admission rules.

## Aggregate tools/list

`POST /mcp` answers `tools/list` with one page that aggregates every connection the access
point exposes. Each connection's own pages are followed within these bounds:

| Bound | Value |
| --- | --- |
| Upstream pages per connection | 20 |
| Tools across all connections | 2000. The check runs between pages, so the last page can pass the limit. Nothing already fetched is discarded. |
| Total time spent listing upstreams | 20 seconds |

A connection that fails, is denied or is unavailable at any page is omitted, and its error is
not relayed. A connection that a bound cuts short keeps the tools fetched so far. The result
then carries `_meta["io.aiplex/truncated"]`, a list of `{connection, reason}` entries. A
result with no truncation has no `_meta` member. The reasons are:

| Reason | Meaning |
| --- | --- |
| `page_limit` | The connection reached 20 pages. |
| `cursor_loop` | The upstream returned a cursor it had already returned. |
| `tool_limit` | The 2000-tool limit was reached. |
| `time_limit` | The 20-second limit was reached. |

A `tools/list` request on the aggregate that carries a `cursor` is refused. The aggregate
returns one page.

## QoS and quota

QuotaPlex stays the only limiter. An access point's QoS block is rendered into reviewable
QuotaPlex controls and is never enforced on its own.

```sh
aiplex access-points quota-plan ide-platform-team
```

The plan contains rate rules for `requests_per_minute` and `tokens_per_minute`, a
concurrency rule, the budget rules named in `budget_refs`, and a scheduler flow with the
QoS `weight`. Every control is scoped to this access point through `access_point_id`. Rate and
concurrency controls are also scoped to the caller's principal, unless `qos.scope` is
`access_point`. A plan includes `applied: false`. Apply it through the existing
QuotaPlex policy flow, not through this route. See [QuotaPlex administration](quotaplex-administration.md).

Notes from the rendering code:

- `qos.scope` chooses who shares the rate and concurrency limits. `principal` (the default) gives
  each caller principal its own allowance. `access_point` gives one pool shared by every caller of
  the access point. In either case the rules match this access point through `access_point_id`.
  Any other value is refused on save as `qos/scope`.
- `tokens_per_minute` admits on the bounded token exposure of a token meter. A model
  binding without that meter is denied.
- A QoS block with no limits and no matching quota control fails closed for requests.
- Re-rendering replaces this access point's earlier rate and concurrency rules.
- `budget_refs` select budgets that already exist in the active quota policy. They are the operator's
  QuotaPlex budget rules. [Tenant budgets](budgets.md) (team and project limits saved with
  `aiplex budgets`) are separate: they select an access point through their `members.access_points`
  or its `project`, need no `budget_refs`, and are enforced by QuotaPlex in the same admission.

**Fail-closed rule.** A request through an access point with a `qos` block is refused
when no active quota control matches the access point and the target:

- Quota admission refuses both model and tool requests with `503
  QUOTA_ACCESS_POINT_UNCOVERED` when a QoS block exists and no budget, rate or
  concurrency rule covers the access point.
- When QuotaPlex is not configured at all, model requests return `503
  QUOTA_UNAVAILABLE`. Tool requests return a JSON-RPC error with `data.reason` set to
  `quota_unavailable`.

## Enable

Access point routes are mounted with the API. Each part needs its module:

| Part | Requires |
| --- | --- |
| `/ap/{id}` model routes | `llmplex` (`AIPLEX_MODULES`) |
| `/ap/{id}/mcp` routes | `mcplex` |
| `/ap/{id}/skills` | `skillsplex` |
| QoS | QuotaPlex enabled with `AIPLEX_MODULES` including `quotaplex` and an operator quota file (`AIPLEX_QUOTA_FILE`), and an applied quota policy that covers the access point |
| `aiplex connect` and overview routes | `AIPLEX_PUBLIC_URL` set to the trusted HTTPS origin. `connect` returns `409 PUBLIC_URL_REQUIRED` otherwise. |

## The single pane

The connect response's `endpoints` array lists the Bedrock and WebSocket endpoints of the
wires the access point serves. Its `models` entries carry `protocols`, which lists only the
served wires (see [model lists and connect output](#model-requests)). Each entry has `protocol`, `transport` (`http`, `http-stream`
or `websocket`), `url` (with `{model}` where the model goes), `label`, `query` (the query
parameters the client must send, for the WebSocket entries `model`), and `models` (the
access point's model names that reach that protocol). The `wss://` or `ws://` scheme follows
the public URL's scheme. Responses WebSocket mode is not listed, because it is not routed
through access points.

`aiplex who` lists callers of one kind, or one caller in detail, with usage for a window
(24 hours by default):

```sh
aiplex who --kind agent
aiplex who user principal-ab12… --since 7d
aiplex who --kind client -o json
```

The tables show what the API knows and say what it does not. A `last_seen` of `null` is
"not found": the API found no record of the caller, which does not prove it never called
(the lookup is bounded). Without a ledger, or for a caller without the admin role (tenant-wide
usage is withheld), usage and last seen are "unknown". When the usage scan stops at its record
bound (`usage_truncated`), the figures cover the newest records only and are lower bounds,
and a caller with no records in the part scanned shows unknown usage, not the `0` the API
fills in. `-o json` prints the API's response unchanged.

`aiplex connect` prints configuration for a client profile:

```sh
aiplex connect ide-platform-team
aiplex connect ide-platform-team --client claude-code
aiplex connect ide-platform-team -o json
```

In the Console, operators can start from **Overview → Set up a client**.
The setup panel opens automatically when the selected window has no recorded
requests. Select an access point and check its quota coverage, then choose
**Choose client**. If there are no access points, an administrator can create
the first one from Overview.

To find a particular model or tool, open **Access points**. Operators can search by name, ID, model alias,
native model, surface, tool connection, skill instance or agent. The search includes
fallback backends. Choose **Connect** in a row or **Connect a client** on its detail
page. Select a client and choose **Show connection details**.

The Console asks the server for URLs and snippets. It never writes a workstation file.
To merge settings for Claude Code, Codex, Gemini CLI, Antigravity or Branchyard:

1. Sign in to the same deployment in your terminal. Choose project settings or a
   token helper where supported. Codex requires user settings. Branchyard defaults
   to an existing `./branchyard.toml`.
2. Copy **Preview changes** and run it to see the diff without writing files.
3. Review **Apply changes**, run it and confirm the diff. The CLI backs up the files
   before writing and never writes a token value. Follow any remaining steps it prints. Gemini CLI needs its
   environment variables to route model requests. Antigravity's write only adds
   the read-only AIPlex MCP server. Set up its model gateway separately.
4. Send a request from your client. For the default local mock stack, run
   `aiplex dev try` to send a test request through `local`.
5. On **Overview**, select the same access point and choose **Check latest request**.
   This reads the newest managed record visible to you in the selected time range.
   Compare its ID with the response header `X-Aiplex-Request-Id`. A different
   caller may have sent a more recent request. **View managed requests** opens
   **Usage** filtered to that access point, source and time range.

To inspect the latest backup for that client across scopes, run
`aiplex connect --undo --client <client> --dry-run`. Confirm the files and timestamp
before dropping `--dry-run` to restore them. See [Harness onboarding](harness-onboarding.md).

For a manual setup, choose `generic` or a specific profile. Search longer lists of
snippets by title, language or content. Replace URL placeholders such as
`?model={model}` with the name the access point exposes. Built-in options include
`generic` (the default), `branchyard`, `antigravity`, `antigravity-acp`, `antigravity-web`,
`codex`, `gemini-cli` and `claude-code`. If the protocol is incompatible, the server
returns `422 CLIENT_NOT_APPLICABLE`. An unknown profile returns `404 UNKNOWN_CLIENT`.

`claude-desktop` speaks the Claude apps gateway protocol, which signs in through a gateway
server rather than an access point. `--client claude-desktop` is therefore always refused with
`422 CLIENT_NOT_APPLICABLE`, and the message says to use `claude-code` for an access point.

Any verified caller that the access point admits can run `aiplex connect`. Operators (admins
and deployers) get the full response. Other callers get a reduced one: only the auth step and
`caller_kinds` for their own kind, and no notes that name internal resource IDs or the other
subjects the access point admits. A caller the access point does not admit gets `404`, the same
as for a missing access point.

The snippets read the bearer token from the `AIPLEX_TOKEN` environment variable. No
snippet contains a token or secret value. The caller still needs a token that the
access point admits.

`aiplex access-points` also has `list`, `get`, `create` (see [Create one with the CLI](#create-one-with-the-cli)),
`apply -f <file>` (JSON or YAML), and `delete <id>`. `apply` creates or replaces the access point from the full specification:
fields the file omits are removed, and the output says `Created` or `Replaced` and which revision the write expected.

The file may be the bare specification or the record that `access-points get -o yaml` (or `-o json`) prints. The
revision decides what a concurrent change does:

| File | Revision sent in `If-Match` | If the access point changed |
| --- | --- | --- |
| A record with `revision: N` | `N`, pinned. The current revision is not read. | Refused with exit 5, so a stale file does not replace the change. |
| A bare specification | The current revision, read just before the write. | Refused with exit 5 only if it changed between that read and the write. |
| Either, with `--expected-revision N` | `N`, pinned (`0` requires that it does not exist). | Refused with exit 5. |

`--expected-revision` and a record's revision must agree; if they differ the command exits 2 before sending
anything. After a conflict on a pinned revision the CLI does not suggest running the same command again, because it
would send the same revision: read the current record with `aiplex access-points get <id> -o yaml`, carry your edit
over, and apply that. Reapplying an older record exported from another deployment conflicts too; remove its
`revision` line to create it there.

## Response headers

A reverse proxy in front of an access point reads two response headers. Branchyard is one such
proxy: a separate product that runs coding agents on git branches and can use an access point as its
model backend (see [Branchyard](branchyard.md)). Both headers are added to the
response; no status, body or other header changes.

| Header | On | Value |
| --- | --- | --- |
| `X-Aiplex-Request-Id` | Every response from a route under `/ap/{id}/`: success or refusal, JSON or streamed, model routes, the model lists, the MCP routes and discovery, and the `101` of a WebSocket upgrade. | AIPlex's own request id. For a call that has a [usage ledger](usage-ledger.md) record it is that record's `request_id` (see below for which calls have one). `X-Request-Id` still carries the same id, except that on a model response the provider's own `X-Request-Id` replaces it, which is why this header exists. |
| `X-Aiplex-Error-Code` | A refusal that AIPlex itself produced, and never an error relayed from a provider. | AIPlex's code for the refusal, upper case: 1 to 64 characters of `A-Z 0-9 _`. |

Find the ledger record of a call with `aiplex usage records --request-id <X-Aiplex-Request-Id>`, or,
when the caller sent `X-Client-Request-Id`, with `--client-request-id` (see
[find the record of a call](usage-ledger.md#find-the-record-of-a-call)).

**Which responses have a ledger record.** A record is written once a managed handler has the call, under
the caller's verified tenant. Checked by a test (`TestWhichRefusalsHaveALedgerRecord`): these have one, a
success, `MODEL_NOT_FOUND`, a missing grant (`ACTION_DENIED`), a routed model's `PROTOCOL_MISMATCH` and `NO_BACKEND_AVAILABLE` (`TestNoBackendAvailableIsAIPlexsDecisionAndAProviderErrorIsNot`);
these have none, `UNAUTHENTICATED`, an unknown access point's `NOT_FOUND`, `CALLER_NOT_ALLOWED`, an
invalid body (`INVALID_REQUEST`), `REQUEST_TOO_LARGE`, the router's `NOT_FOUND` for a path it does not
serve, and `PROTOCOL_MISMATCH` for a model that is not routed. Read from the code, not tested: a provider error
relayed from the provider, a refusal by quota, capacity or a hook, and an MCP `tools/call` that reaches the managed
tool path have one; these have none: `TENANT_REQUIRED`, `ACCESS_POINT_UNAVAILABLE`,
`CALLER_UNAVAILABLE`, a refusal by a middleware (`RATE_LIMITED`, route policy, provider-key headers,
`IDENTITY_UNAVAILABLE`, `INTERNAL`), the router's `METHOD_NOT_ALLOWED`, `INVALID_PATH`, `MODULE_DISABLED`,
`UNSUPPORTED_OPERATION`, `QUOTA_UNAVAILABLE` for an access point with QoS and no quota, and the MCP
protocol errors. Searching the ledger for the request id of one of these finds nothing.

`X-Aiplex-Request-Id` is the id the caller chose with `X-Request-Id` when that is a valid id
(1 to 128 characters of `A-Z a-z 0-9 . _ : -`) and not of the generated form, otherwise
`req-<token>-<number>`: `<token>` is 16 random hexadecimal characters read once when the API process
starts and `<number>` counts requests in that process. Generated ids are therefore unique across
restarts and replicas. An id of the generated form sent by a caller is ignored and replaced, so a caller
cannot pass its own id off as one the server generated. A request id the caller chose can still match
several records if the caller reuses it; `X-Client-Request-Id` is the join key a caller controls.

**Reading `X-Aiplex-Error-Code`.** A response that carries it is AIPlex's decision (not
authenticated, not admitted, no grant, model not found, quota, no backend available, AIPlex's own
provider credential refused, and the other rows below). A response without it is the provider's answer
relayed unchanged, or a response that AIPlex did not mark. The body keeps the provider's error shape. The
code is set by the code that produces the refusal, which passes it along as a value; nothing reads it back
out of a message. A code that did not fit the header would be sent as `UNSPECIFIED` and logged as an
error, so a refusal AIPlex produced never goes without the header.

AIPlex does its own routing and retries across its backends, so its own `502`, `503` and `504` answers
(for example `UPSTREAM_UNAVAILABLE` when the provider could not be reached, or `UPSTREAM_TIMEOUT` when it
did not answer in time) carry the code and are final: a proxy that treats the header as final does not try
another backend for them.

**When the provider gave no complete answer.** If the caller has received nothing yet, the code names the
failure. The caller of a stream receives the status with the first event and not before, so this holds for
streams too. The message says whether the request was sent and, for a time limit, how long AIPlex waited.
`X-Should-Retry` tells an SDK that honors it whether it may repeat the call by itself:

| What happened | Status | Code | `X-Should-Retry` |
| --- | --- | --- | --- |
| No connection, or no finished TLS handshake, within the time limit | 504 | `UPSTREAM_TIMEOUT` | `true` |
| Connection refused, host name not found, or address refused by the endpoint policy | 502 | `UPSTREAM_UNAVAILABLE` | `true` |
| No response headers, or no end of the answer, within the time limit | 504 | `UPSTREAM_TIMEOUT` | `false` |
| Connection lost before the response headers | 502 | `UPSTREAM_UNAVAILABLE` | `false` |
| The answer broke off | 502 | `UPSTREAM_RESPONSE_INCOMPLETE` | `false` |
| Under quota, the first event of a stream was an error of the provider | 502 | `UPSTREAM_STREAM_ERROR` | `false` |
| The answer arrived and AIPlex cannot deliver it: a redirect, too large, invalid, not translatable for a bridged model, contradicting itself, ownership or batch not recorded | 502 | `UPSTREAM_REDIRECT_REFUSED`, `UPSTREAM_RESPONSE_TOO_LARGE`, `UPSTREAM_RESPONSE_INVALID`, `UPSTREAM_RESPONSE_UNACKNOWLEDGED`, `OWNERSHIP_UNAVAILABLE`, `BATCH_UNAVAILABLE` | `false` |
| The answer arrived and quota could not record its usage, or that its usage is unknown, or its resource id, or a quarantine | 503 | `QUOTA_USAGE_UNACKNOWLEDGED`, `QUOTA_RESOURCE_UNACKNOWLEDGED`, `QUOTA_UNKNOWN_UNACKNOWLEDGED`, `QUOTA_QUARANTINE_UNACKNOWLEDGED` | `false` |
| The answer arrived and quota refuses what it says, such as another model version or usage that contradicts itself | 502 | For example `QUOTA_MODEL_VERSION_MISMATCH`, `QUOTA_USAGE_INVALID` | `false` |

`true` means that no connection was obtained, so the provider never saw the request. For a routed model it
means that no attempt obtained one. With `false` a provider may have run the request or may still be running
it, and a repeat can run and be billed twice.
These answers have no `Retry-After`, because AIPlex does not know when the provider recovers. Under
[quota](quotaplex-integration.md) the caller gets the same answers: a settlement that fails can hold back a
complete answer, but it never replaces a failure. The time limits are listed in [time limits for upstream
calls](connected-plexes.md#time-limits-for-upstream-calls).

Over HTTP/1.1 a client has to keep its sending side open until it has the answer. AIPlex cannot tell a client
that closed only that side from one that has left. It stops the call, and the client gets a closed connection or
an error instead of the answer.

**When an answer breaks off after it has begun.** The status and the headers are sent by then, so the code
cannot go into a header any more. AIPlex does two things, so that a client does not take a part of an answer
for all of it:

1. It ends the body with an error event in the form of the caller's protocol, if that protocol has one. The
   event says what the table above says, and no `[DONE]`, `message_stop` or other regular end follows it.
2. It breaks the transfer. Over HTTP/1.1 the connection closes without the last chunk, over HTTP/2 the stream
   is reset. An HTTP library reports that as an error (Go's as `unexpected EOF`), also to a client that
   ignores the event. Over HTTP/1.0 every body ends with the connection, so a break looks like a regular end
   there and only the event remains. Let a reverse proxy in front of AIPlex use HTTP/1.1 or HTTP/2.

| The caller reads | The last event |
| --- | --- |
| Gemini generation | `data: {"error":{"code":502,"message":"...","status":"UNAVAILABLE","details":[...]}}`. The `reason` of the `ErrorInfo` detail is AIPlex's code. After a time limit, `code` is `504` and `status` is `DEADLINE_EXCEEDED`. |
| Google Interactions | `event: error` with `{"event_type":"error","error":{"code":"...","message":"..."}}` |
| OpenAI Chat and Completions, also of compatible servers; image, transcription and speech events | `data: {"error":{"type":"server_error","code":"...","message":"..."}}` |
| Responses | `event: error` with `{"type":"error","code":"...","message":"...","param":null,"error":{...}}` |
| Anthropic Messages, from any provider | `event: error` with `{"type":"error","error":{"type":"api_error","code":"...","message":"..."}}` |
| Bedrock event stream | A message with the headers `:message-type: error`, `:error-code` and `:error-message`, and no payload |
| A body that is no event stream (audio, files, batch results, custom predictions), and the answer of an agent | None. These bodies have no form for an error, so only the transfer breaks. |
| A WebSocket session | None. The close code is `1011` with the reason `UPSTREAM_RESPONSE_INCOMPLETE` if the provider's connection was lost without a close frame. |

The code is one of the table above. It is in lower case, except in the Gemini and Bedrock forms.

Which endings count as broken off:

- **Always:** a lost connection, a time limit of AIPlex, an event over the size bound, a Bedrock message that
  is cut or damaged, and a stream that names a new resource (such as a stored response) whose owner could not
  be recorded.
- **Under quota also:** a stream that ends without the last event of its protocol, an error event of the
  provider, and events or usage that contradict each other. The provider's error event is then the last event
  and reaches the caller unchanged. Some streams have no last event that AIPlex knows: speech, raw
  predictions of publishers other than Anthropic, and Bedrock `InvokeModelWithResponseStream` for other
  vendors' models. There AIPlex cannot tell an early end from a regular one, and a transfer that ends properly
  counts as complete.
- **Without quota** AIPlex relays what the provider sends, error events included. A transfer that ends properly
  stays one, with or without the last event, because a server that nobody meters may never send it.

A [bridged](model-surfaces.md#opt-in-cross-protocol-bridges-accesspointmodelbridge-and-backendsbridge) model
does the same in the caller's protocol: the event has the caller's shape and keeps the code of the provider or
of AIPlex. An event of the provider that cannot be read or translated ends the stream with the code
`bridge_error`. Types of events and of content that the bridge does not know are left out.

A complete answer without usage, or whose usage lacks a figure that quota needs, has not broken off. The
caller gets it, also under quota; see
[unknown usage](quotaplex-integration.md#acknowledgement-and-recovery).

Agent and A2A calls send the same header and the same kind of message when the agent gives no complete
answer, and the header with `false` also when AIPlex refuses the answer. A time limit is
`504 UPSTREAM_TIMEOUT` there too, an answer that quota holds back has the `QUOTA_*` code of the table, and
other failures keep the code of their route. If AIPlex gets no token for the agent, it sends nothing, and the
refusal has no `X-Should-Retry`. Tool calls report `dispatch`, as described in the *MCP tools* row below.

In an OpenAI-shaped body the `code` is the header's value in lower case for AIPlex's JSON refusals (the
gate, model lookup, router) and for hook, access policy, quota, capacity, delegated OAuth and upstream
refusals. An exhausted budget is `insufficient_quota`, the code OpenAI clients know. The body differs from the
header for the other refusals that the managed model path writes as plain text, such as a missing grant or an
unavailable credential: there the body's `code` is derived from the status (for example `permission_denied`,
`unavailable`) and the header is the only carrier of AIPlex's code.

The other wires carry AIPlex's code for hook ([request hooks](request-hooks.md#refusals)), access policy,
quota, capacity, delegated OAuth, rate limit, overload and upstream refusals, and no code for the rest.
Anthropic bodies have it as `error.code` in lower case. Gemini bodies have it as the `reason` of a
`google.rpc.ErrorInfo` detail, which repeats `X-Should-Retry` as `retryable` if the refusal has that header.
Bedrock bodies have it as `code` in lower case, except for capacity refusals.

Not covered. After an answer has begun the code header cannot be added, and the error event described above
takes its place. A WebSocket session after its upgrade carries no
header either, and a WebSocket handshake that AIPlex refuses does (`WEBSOCKET_HANDSHAKE_REFUSED`). Outside
the promise: `/ap` with no trailing part, a path with a doubled slash (`/ap//x`) and CORS preflight
answers, which the router or the CORS middleware answers without either header being added for the
refusal. `/ap/` itself (any method except preflight) is answered `NOT_FOUND` with both headers. The
well-known protected-resource aliases outside `/ap/` (`/.well-known/oauth-protected-resource/ap/...`)
carry neither header, on any answer; the same document under `/ap/{id}/.well-known/...` carries both. The
managed routes (`/api/v1/llm/native/...`, `/api/v1/llm/gateway/...` and `/api/v1/mcp/connections/...`) do
not set `X-Aiplex-Request-Id`; their refusals written by the managed model and tool paths (the plain-text,
hook, quota and upstream rows) carry `X-Aiplex-Error-Code` there too, while the JSON API errors of those
routes do not.

Not tested. Against a deployment with several replicas (the uniqueness of generated ids is by
construction and by a test of two middleware instances, not observed on two processes). Whether the
request id header is on a WebSocket upgrade through a real proxy (it is on the `101` of a direct
connection: `TestWebSocketUpgradeCarriesTheRequestIDs`). What the providers' official SDKs make of the error
events. Whether a load balancer or proxy in front of AIPlex passes on both the last event and the broken
transfer: tests cover direct HTTP/1.1 and HTTP/2 connections and the CLI's token proxy. If an intermediary
drops the event because the break follows it at once, the caller still sees a broken transfer.

### Refusals that carry `X-Aiplex-Error-Code`

| Where | Situation | Status | Header value |
| --- | --- | --- | --- |
| Server | A panic | 500 | `INTERNAL` |
| Server | Draining after `SIGTERM` (new metered admissions refused with `Retry-After` and retryable error) | 503 | `SERVER_DRAINING` |
| Server | Over the process-wide concurrency limit: the wait queue is full or the wait timed out (`Retry-After`, retryable error; see [high availability](high-availability.md#load-shedding)) | 503 | `SERVER_OVERLOADED` |
| Server | The request body did not arrive in time (retryable error, nothing was executed; see [request bodies](authorization.md#request-bodies)) | 408 | `REQUEST_BODY_TIMEOUT` |
| Provider-key headers | A credential in the URL query, or conflicting credentials (wire-shaped body) | 401 | `UNAUTHENTICATED` |
| Identity | Identity policy unavailable | 503 | `IDENTITY_UNAVAILABLE` |
| Development mode | A proxied request, non-loopback `Host`, or disallowed `Origin` with no identity | 403 | `PROXIED_DEVELOPMENT_REQUEST`, `DEV_HOST_REFUSED`, `DEV_ORIGIN_REFUSED` |
| Request target | The path or query does not decode to UTF-8 without NUL | 400 | `INVALID_REQUEST` |
| Rate limit | Over the [per-caller limit](high-availability.md#per-caller-rate-limits), or over the caller's share of the requests [in flight](high-availability.md#load-shedding) (`Retry-After`) | 429 | `RATE_LIMITED` |
| Route policy | No verified identity | 401 | `UNAUTHENTICATED` |
| Router | No route of the access point serves the path, or not the method | 404, 405 | `NOT_FOUND`, `METHOD_NOT_ALLOWED` |
| Gate (every route) | No verified identity; no tenant binding; access point missing; configuration or references unavailable; caller resolution unavailable; caller kind or identity not admitted | 401, 403, 404, 503 | `UNAUTHENTICATED`, `TENANT_REQUIRED`, `NOT_FOUND`, `ACCESS_POINT_UNAVAILABLE`, `CALLER_UNAVAILABLE`, `CALLER_NOT_ALLOWED` |
| Model routes | Module disabled; bad path; body over 8 MiB (also 1 MiB on model-less operations); body or model name invalid; unsupported operation | 404, 400, 413 | `MODULE_DISABLED`, `INVALID_PATH`, `REQUEST_TOO_LARGE`, `INVALID_REQUEST`, `UNSUPPORTED_OPERATION` |
| Model routes | Model not found (a ledger record is written) | 404 | `MODEL_NOT_FOUND` |
| Model routes | Wrong wire for the model's surface | 400 | `PROTOCOL_MISMATCH` |
| Model routes | Surface unavailable, unsupported or alias unsupported; QoS without quota | 503 | `SURFACE_UNAVAILABLE`, `SURFACE_UNSUPPORTED`, `MODEL_ALIAS_UNSUPPORTED`, `QUOTA_UNAVAILABLE` |
| Model routes | Model-less operation: ambiguous or unowned | 400, 404, 409 | `AMBIGUOUS_SURFACE`, `NOT_FOUND`, `AMBIGUOUS_RESOURCE` |
| Model routes | No backend could be asked: the [circuit breaker](reliability-and-routing.md#circuit-breakers) of every backend is open, also of a model's only backend, or a routed model's deadline passed (`Retry-After`; a ledger record is written) | 503 | `NO_BACKEND_AVAILABLE` |
| Managed model path | Missing grant: operation, shared listing (body code `permission_denied` with the missing grants named) | 403 | `ACTION_DENIED` |
| Managed model path | Unified access-policy denial (`access-policy`) or unverified group/store policy state | 403, 503 | `ACCESS_POLICY_DENIED`, `ACCESS_POLICY_UNAVAILABLE` |
| Managed model path | Model not on the surface's list; resource ownership; other denied resource or model; context mismatch | 403 | `MODEL_NOT_ALLOWED`, `RESOURCE_FORBIDDEN`, `FORBIDDEN` |
| Managed model path | Verified context missing; unsupported operation; invalid body, identifier or upstream request | 401, 404, 400 | `UNAUTHENTICATED`, `UNSUPPORTED_OPERATION`, `INVALID_REQUEST` |
| Managed model path | Request hook refused, could not decide, policies unavailable; backend body mismatch (body code in lower case) | 403, 503 | `HOOK_DENIED`, `HOOK_UNAVAILABLE`, `HOOK_POLICY_UNAVAILABLE`, `ROUTE_BODY_MISMATCH` |
| Managed model path | Quota admission refused or unavailable (budget, rate, concurrency, funding, coverage) | 429, 403, 409, 503 | `QUOTA_` plus the engine's reason, for example `QUOTA_BUDGET_EXHAUSTED`, `QUOTA_COVERAGE_UNAVAILABLE`; `QUOTA_UNAVAILABLE` when the quota store failed |
| Managed model path | Calls that share a budget waited too long for each other in the quota store. The call was not sent and can be repeated after `Retry-After` | 503 | `QUOTA_BUSY` |
| Managed model path | Provider capacity cooldown or shed | 429 | `CAPACITY_COOLDOWN`, `CAPACITY_SHED` |
| Managed model path | AIPlex's own provider credential was refused by the provider (body code `upstream_credential_rejected`) | 502 | `UPSTREAM_CREDENTIAL_REJECTED` |
| Model, tool and agent calls | The connection calls its provider as the user, and the user has to [sign in there](identityplex.md#recover-a-delegated-session) (`details.reason`, `details.authorize_path`) | 401 (`/ap/{id}/mcp`: 200) | `DELEGATED_OAUTH_REQUIRED` |
| Managed model path | Credential, network, live or execution control unavailable | 503 | `CREDENTIAL_UNAVAILABLE`, `NETWORK_PROFILE_UNAVAILABLE`, `CREDENTIAL_DESTINATION_DENIED`, `NETWORK_UNAVAILABLE`, `LIVE_UNAVAILABLE`, `EXECUTION_UNAVAILABLE`, `UPLOAD_UNAVAILABLE` |
| Managed model path | A time limit ended the call before the caller received anything | 504 | `UPSTREAM_TIMEOUT` |
| Managed model path | Provider unreachable, redirected, or its answer broken off, too large, invalid or not acknowledged; an error as the first event of a stream under quota; ownership or batch not recorded. A routed model whose held provider error is over the 1 MiB retained bound is also `UPSTREAM_RESPONSE_TOO_LARGE`, with the provider's status | 502 | `UPSTREAM_UNAVAILABLE`, `UPSTREAM_REDIRECT_REFUSED`, `UPSTREAM_RESPONSE_INCOMPLETE`, `UPSTREAM_RESPONSE_TOO_LARGE`, `UPSTREAM_RESPONSE_INVALID`, `UPSTREAM_RESPONSE_UNACKNOWLEDGED`, `UPSTREAM_STREAM_ERROR`, `OWNERSHIP_UNAVAILABLE`, `BATCH_UNAVAILABLE` |
| WebSocket | Handshake refused | 4xx | `WEBSOCKET_HANDSHAKE_REFUSED` |
| MCP | Not POST/DELETE; origin; content type; body too large; invalid JSON-RPC, id or version; module disabled; connection not exposed; schema pin drift; session error | 405, 403, 415, 413, 400, 401, 404, 502, 503 | `METHOD_NOT_ALLOWED`, `ORIGIN_NOT_ALLOWED`, `UNSUPPORTED_MEDIA_TYPE`, `REQUEST_TOO_LARGE`, `INVALID_REQUEST`, `UNSUPPORTED_PROTOCOL_VERSION`, `MODULE_DISABLED`, `NOT_FOUND`, `TOOL_SCHEMA_DRIFT`, `SESSION_FORBIDDEN`, `SESSION_EXPIRED`, `SESSION_NOT_FOUND`, `SESSION_UNAVAILABLE` |
| MCP (HTTP 200 JSON-RPC errors) | Unknown method (including `resources/*`/`prompts/*` on aggregate `/mcp`); invalid params; QoS without quota; listing unavailable | 200 | `METHOD_NOT_FOUND`, `INVALID_PARAMS`, `QUOTA_UNAVAILABLE`, `TOOL_LISTING_UNAVAILABLE` |
| MCP tools | A governed denial: grant, connection policy, tool policy, unified access policy, hook (the reason in upper case, for example `SCOPE`, `HOOK_DENIED`, `TOOL_POLICY_DENIED`, `ACCESS_POLICY_DENIED`, `TOOL_SCHEMA_QUARANTINED`) | 200, 403 | the denial's reason |
| MCP tools | Tool quota, configuration, schema quarantine unavailable, upstream unavailable, too slow or invalid, credential unavailable, bad request (an answer of the managed tool path that has no code of its own is `TOOL_CALL_FAILED`). Failed `tools/call` send and invalid-response errors, and answers that quota could not record, also report `dispatch` (`not_sent`, `unknown` with `may_still_be_running: true` and `automatic_retry: false` and no `Retry-After`, or `responded` with `automatic_retry: false`, and with `may_still_be_running: true` when the answer did not end within `max_duration_seconds`): top-level JSON fields on `POST /api/v1/mcp/connections/{id}/invoke` (`502`/`503`/`504`/status), and JSON-RPC `error.data` fields on `POST /ap/{id}/mcp` (`200`, with the status as `http_status`) | 200 (`/ap/{id}/mcp`), 502/503/504 (`/api/v1/mcp/connections/{id}/invoke`) | `QUOTA_*`, `TOOL_CONFIGURATION_UNAVAILABLE`, `TOOL_SCHEMA_QUARANTINE_UNAVAILABLE` (503), `UPSTREAM_TIMEOUT` (504), `UPSTREAM_UNAVAILABLE`, `UPSTREAM_RESPONSE_INVALID`, `UPSTREAM_SERVER_REQUEST_UNSUPPORTED` (502), `UPSTREAM_TASK_UNSUPPORTED` (502), `CREDENTIAL_UNAVAILABLE`, `INVALID_REQUEST`, `TOOL_CALL_FAILED` |
| Discovery, shared skills/agents & A2A gateway | `/v0.1/servers`, `/skills`, `/agents`, `/.well-known/agent.json` and `/a2a/{agent}` use the gate rows above, plus `MODULE_DISABLED`; shared skill bundle pulls and agent invocations return `403` or `503` when caller sharing grants (`SHARE_ACCESS_DENIED`), access-point trust / CEL rules (`TRUST_POLICY_DENIED`), or unified access policies (`ACCESS_POLICY_DENIED`, `ACCESS_POLICY_UNAVAILABLE`) refuse; A2A task ownership and JSON-RPC checks return `TASK_FORBIDDEN`, `TASK_NOT_FOUND`, `TASK_STORE_UNAVAILABLE`, `INVALID_A2A_REQUEST`, `A2A_STREAM_INVALID`, `CONTEXT_FORBIDDEN`, `CONTEXT_NOT_FOUND`, `CONTEXT_STORE_UNAVAILABLE`, `A2A_VERSION_NOT_SUPPORTED`, `A2A_INVALID_RESPONSE`, `AGENT_INVOKE_FAILED`; an agent that does not answer, or does not end its answer, within a time limit returns `UPSTREAM_TIMEOUT`; protected-resource metadata under `/ap/{id}/.well-known/...` with a bad id or no configuration returns `404` | 400, 403, 404, 502, 503, 504 | `SHARE_ACCESS_DENIED`, `TRUST_POLICY_DENIED`, `ACCESS_POLICY_DENIED`, `ACCESS_POLICY_UNAVAILABLE`, `TASK_FORBIDDEN`, `TASK_NOT_FOUND`, `TASK_STORE_UNAVAILABLE`, `INVALID_A2A_REQUEST`, `A2A_STREAM_INVALID`, `CONTEXT_FORBIDDEN`, `CONTEXT_NOT_FOUND`, `CONTEXT_STORE_UNAVAILABLE`, `A2A_VERSION_NOT_SUPPORTED`, `A2A_INVALID_RESPONSE`, `AGENT_INVOKE_FAILED`, `UPSTREAM_TIMEOUT`, `NOT_FOUND`, `NOT_CONFIGURED` |

The provider's own errors (the provider answered `400`, `429`, `500` and so on) are relayed as they
are and carry no code, including a plain-text provider error that AIPlex renders in the caller's
error shape. The provider's `Retry-After` and `X-Should-Retry` are relayed with them. An error whose text
breaks off is still that error: the caller gets the status and the part of the text that arrived. A routed
model that held a failure back and fell over to another backend sends only the answer that is finally
delivered, with that answer's header or none.

## Limits

- Cross-protocol translation is strictly opt-in (`AccessPointModel.bridge` or per-backend
  `backends[].bridge` for `genai-to-anthropic`, `openai-chat-to-anthropic`,
  `anthropic-to-openai-chat`, and `anthropic-to-genai`); models without a compatible
  bridge are reachable only through the wire protocols their surface speaks natively.
- Access points do not intercept traffic that bypasses them. Envoy routes, direct
  provider calls and other paths are unaffected.
- A client ID from a public OAuth client is attribution only. Do not use it as the sole
  control for a sensitive access point.
- Deployed skill servers are exposed as manifests through `/skills`, while content-addressed
  shared `SKILL.md` bundles are pulled through `/skills/{id}/bundle` (and never execute
  bundle scripts inside the AIPlex server).
- The `connect` output is built from the configured public URL. It does not check that
  the client can reach that URL.
- Overview data is read from the usage ledger and resource store. Its usage roll-ups are
  admin-only. A deployer gets the same configuration view with usage withheld. Roll-ups are only
  as complete as the ledger's records.
- Not supported: Google Agent Registry import, publish and Agent Gateway push-down.
- Responses WebSocket mode is not reachable through an access point (see
  [WebSocket sessions](#websocket-sessions)).
- Bedrock and WebSocket usage through an access point is advisory, the same as on the
  direct routes. Quota bounds the request count and rates, not tokens, for those paths.
- Bedrock InvokeModel bodies that are not Messages-shaped are not observed for usage. See
  [model providers](model-providers.md) and the
  [usage-format coverage matrix](reference/usage-formats/coverage.md).
- Batch and file operations are not routed. Batch usage is settled through the native route
  or the client facade. See [model batches](model-batches.md).
- The aggregate `tools/list` is bounded. It is not a complete listing when the result carries
  a truncation marker. See [aggregate tools/list](#aggregate-toolslist).
- Bounded protocol limits: durable MCP sessions cap at `4096` entries (`30m` default TTL),
  `schema_pin` caps at `4096` tool pins, `resources/read` URIs cap at `2048` bytes (no
  `javascript:`/`vbscript:`/userinfo), A2A `AgentCard` parsing caps at `256 KiB` / `64`
  skills, A2A JSON-RPC requests cap at `8 MiB` / JSON depth `64`, and `tasks/sendSubscribe`
  SSE streams cap at `8 MiB`, `4096` events, and `5m` (parsed with the shared WHATWG decoder in `pkg/sse`,
  so a lone CR ends a line as it does for clients). All MCP/A2A/bridged-routing tests ran against hermetic
  mocks in CI; live third-party MCP/A2A servers and vendor endpoints were not executed.
